package trace

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal json: %v", err)
	}
	return raw
}

func waitPublishedCount(t *testing.T, h *plugintest.Harness, want int) []pluginapi.UIPublishBody {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		pubs := h.PublishedUIs()
		if len(pubs) >= want {
			return pubs
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d ui.publish events, got %d", want, len(h.PublishedUIs()))
	return nil
}

func waitPublishedEvent(t *testing.T, h *plugintest.Harness, eventName string, wantCount int) []pluginapi.UIPublishBody {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var matched []pluginapi.UIPublishBody
		for _, pub := range h.PublishedUIs() {
			if pub.Event == eventName {
				matched = append(matched, pub)
			}
		}
		if len(matched) >= wantCount {
			return matched
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d ui.publish %q events", wantCount, eventName)
	return nil
}

func waitTempRemoved(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("expected export temp file %q removed after save_as", path)
}

func TestServerTelemetryLifecycleAndSnapshot(t *testing.T) {
	dataDir := t.TempDir()
	tempDir := t.TempDir()
	svc, err := New(Options{
		DataDir:       dataDir,
		TempDir:       tempDir,
		FlushDebounce: 25 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(svc.Close)

	var (
		exportMu     sync.Mutex
		savedContent string
		savedReq     pluginsdk.FileSaveAsRequest
	)

	h := plugintest.New(t, svc.Server(),
		plugintest.WithAllCapabilities(),
		plugintest.WithSessionID("s-active"),
		plugintest.WithSessions(
			pluginsdk.SessionSummary{ID: "s-active", Title: "Active Session", HarnessID: "plume.default-harness"},
			pluginsdk.SessionSummary{ID: "s-other", Title: "Codex Session", HarnessID: "com.plumeai.codex"},
		),
		plugintest.WithCapabilityHandler(pluginapi.CapFilesExport, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			if req.Action != "save_as" {
				return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeUnsupported, "unexpected action")
			}
			var in pluginsdk.FileSaveAsRequest
			if err := json.Unmarshal(req.Payload, &in); err != nil {
				return pluginapi.CapabilityResult{}, err
			}
			raw, err := os.ReadFile(in.SourcePath)
			if err != nil {
				return pluginapi.CapabilityResult{}, err
			}
			if !strings.HasPrefix(filepath.Clean(in.SourcePath), filepath.Clean(tempDir)) {
				return pluginapi.CapabilityResult{}, fmt.Errorf("sourcePath %q outside tempDir %q", in.SourcePath, tempDir)
			}
			exportMu.Lock()
			savedReq = in
			savedContent = string(raw)
			exportMu.Unlock()
			out := mustJSON(t, pluginsdk.FileSaveAsResult{
				Path: "/exported/" + in.Filename,
				Size: int64(len(raw)),
			})
			return pluginapi.CapabilityResult{Data: out}, nil
		}),
	)

	// 1. 挂载面板表面。
	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: "surf-trace-1",
		SlotID:    PanelSlotID,
		Kind:      pluginapi.UISlotPanel,
		SessionID: "s-active",
		MountSeq:  1,
	}); err != nil {
		t.Fatalf("mount ui: %v", err)
	}

	// 2. 投递两条遥测事件（含跳号 1 -> 3 与敏感凭据，检验脱敏导出与丢帧统计）。
	ev1 := pluginapi.TelemetryEvent{
		Seq: 1, SessionID: "s-active", EngineID: "plume.default-harness", At: 1000,
		Source: pluginapi.TelemetrySourceUser, Status: pluginapi.TelemetryStatusDone,
		Summary: "check api key", Input: "Authorization: Bearer supersecretTOKEN999",
	}
	ev3 := pluginapi.TelemetryEvent{
		Seq: 3, SessionID: "s-active", EngineID: "plume.default-harness", At: 2000,
		Source: pluginapi.TelemetrySourceRequest, Status: pluginapi.TelemetryStatusDone,
		Summary: "model call", RequestID: "r1", Provider: "openai", Model: "gpt-5",
		StartedAt: 1500, FinishedAt: 2000, DurationMs: 500,
		Usage: &pluginapi.TelemetryUsage{Input: 200, Output: 100, CostUSD: 0.02},
		Request: &pluginapi.TelemetryRequestMeta{
			MessageCount: 2, ToolCount: 1, ToolNames: []string{"bash"}, StopReason: "stop",
		},
	}
	if err := h.DeliverHookEvent(pluginapi.HookEvent{Name: pluginapi.EventTelemetry, SessionID: "s-active", Payload: mustJSON(t, ev1)}); err != nil {
		t.Fatalf("deliver ev1: %v", err)
	}
	if err := h.DeliverHookEvent(pluginapi.HookEvent{Name: pluginapi.EventTelemetry, SessionID: "s-active", Payload: mustJSON(t, ev3)}); err != nil {
		t.Fatalf("deliver ev3: %v", err)
	}

	// 节流窗口结束后应收到 trace.updated 推送。
	pubs := waitPublishedCount(t, h, 1)
	if pubs[0].Event != uiEventTraceUpdated || pubs[0].SurfaceID != "surf-trace-1" {
		t.Fatalf("unexpected ui.publish: %+v", pubs[0])
	}

	// 3. 调用 trace.snapshot 校验聚合条目、标题、引擎与丢帧数。
	resp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "surf-trace-1",
		Method:    rpcMethodSnapshot,
		SessionID: "s-active",
		Args:      mustJSON(t, map[string]any{"sessionId": "s-active"}),
	})
	if err != nil {
		t.Fatalf("snapshot rpc: %v", err)
	}
	var snap snapshotRPCResult
	if err := json.Unmarshal(resp.Result, &snap); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if snap.SessionID != "s-active" || snap.SessionTitle != "Active Session" || snap.DroppedCount != 1 || len(snap.Entries) != 2 || snap.FromHistory {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}

	// 4. 调用 trace.export：无手势令牌必拒，带手势令牌异步导出脱敏 Markdown、推送 trace.exportResult 且清理临时文件。
	if _, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "surf-trace-1",
		Method:    rpcMethodExport,
		SessionID: "s-active",
		Args:      mustJSON(t, map[string]any{"sessionId": "s-active", "format": "md"}),
	}); err == nil {
		t.Fatal("expected trace.export without gestureToken to fail")
	}
	expResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "surf-trace-1",
		Method:    rpcMethodExport,
		SessionID: "s-active",
		Args:      mustJSON(t, map[string]any{"sessionId": "s-active", "format": "md", "gestureToken": "tok-exp-1"}),
	})
	if err != nil {
		t.Fatalf("export rpc: %v", err)
	}
	var expAck struct {
		Pending  bool   `json:"pending"`
		ExportID string `json:"exportId"`
		Format   string `json:"format"`
		Count    int    `json:"count"`
	}
	if err := json.Unmarshal(expResp.Result, &expAck); err != nil {
		t.Fatalf("decode export ack: %v", err)
	}
	if !expAck.Pending || expAck.ExportID == "" || expAck.Format != "md" || expAck.Count != 2 {
		t.Fatalf("unexpected export ack: %+v", expAck)
	}
	expPubs := waitPublishedEvent(t, h, uiEventTraceExportResult, 1)
	var expOut struct {
		ExportID  string `json:"exportId"`
		Format    string `json:"format"`
		Count     int    `json:"count"`
		Path      string `json:"path"`
		Cancelled bool   `json:"cancelled"`
		Error     string `json:"error"`
	}
	if err := json.Unmarshal(expPubs[0].Payload, &expOut); err != nil {
		t.Fatalf("decode exportResult event: %v", err)
	}
	if expOut.ExportID != expAck.ExportID || expOut.Format != "md" || expOut.Count != 2 || expOut.Cancelled || expOut.Error != "" {
		t.Fatalf("unexpected exportResult event: %+v", expOut)
	}
	exportMu.Lock()
	gotReq := savedReq
	gotContent := savedContent
	exportMu.Unlock()
	if gotReq.GestureToken != "tok-exp-1" || gotReq.Filename != "trajectory.md" {
		t.Fatalf("unexpected save_as req: %+v", gotReq)
	}
	if strings.Contains(gotContent, "supersecretTOKEN999") || !strings.Contains(gotContent, "[secret]") {
		t.Fatalf("exported markdown must redact secrets, got: %s", gotContent)
	}
	waitTempRemoved(t, gotReq.SourcePath)

	// 按 entryIds 导出当前筛选子集为 JSON，验证仅导出命中的单条记录且二次脱敏。
	expFilteredResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "surf-trace-1",
		Method:    rpcMethodExport,
		SessionID: "s-active",
		Args: mustJSON(t, map[string]any{
			"sessionId":    "s-active",
			"format":       "json",
			"entryIds":     []string{snap.Entries[0].ID},
			"gestureToken": "tok-exp-2",
		}),
	})
	if err != nil {
		t.Fatalf("filtered export rpc: %v", err)
	}
	var expFilteredAck struct {
		Pending bool   `json:"pending"`
		Format  string `json:"format"`
		Count   int    `json:"count"`
	}
	_ = json.Unmarshal(expFilteredResp.Result, &expFilteredAck)
	if !expFilteredAck.Pending || expFilteredAck.Format != "json" || expFilteredAck.Count != 1 {
		t.Fatalf("expected filtered json export pending count=1, got %+v", expFilteredAck)
	}
	expPubs2 := waitPublishedEvent(t, h, uiEventTraceExportResult, 2)
	var expFilteredOut struct {
		Format string `json:"format"`
		Count  int    `json:"count"`
		Error  string `json:"error"`
	}
	_ = json.Unmarshal(expPubs2[1].Payload, &expFilteredOut)
	if expFilteredOut.Format != "json" || expFilteredOut.Count != 1 || expFilteredOut.Error != "" {
		t.Fatalf("expected filtered json exportResult count=1, got %+v", expFilteredOut)
	}
	exportMu.Lock()
	filteredContent := savedContent
	filteredTmpPath := savedReq.SourcePath
	exportMu.Unlock()
	if strings.Contains(filteredContent, "supersecretTOKEN999") || !strings.Contains(filteredContent, "[secret]") {
		t.Fatalf("exported json must redact secrets, got: %s", filteredContent)
	}
	waitTempRemoved(t, filteredTmpPath)

	// 5. session.truncated 截断 At >= 1500（移除 ev3，仅保留 ev1）。
	if err := h.DeliverHookEvent(pluginapi.HookEvent{
		Name:      pluginapi.EventSessionTruncated,
		SessionID: "s-active",
		Payload:   mustJSON(t, pluginapi.SessionTruncatedPayload{CutoffMs: 1500}),
	}); err != nil {
		t.Fatalf("deliver session.truncated: %v", err)
	}
	trResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "surf-trace-1",
		Method:    rpcMethodSnapshot,
		SessionID: "s-active",
		Args:      mustJSON(t, map[string]any{"sessionId": "s-active"}),
	})
	if err != nil {
		t.Fatalf("snapshot after truncate: %v", err)
	}
	var trSnap snapshotRPCResult
	_ = json.Unmarshal(trResp.Result, &trSnap)
	if len(trSnap.Entries) != 1 || trSnap.Entries[0].Seq != 1 {
		t.Fatalf("expected 1 entry after truncate, got %+v", trSnap.Entries)
	}

	// 7. session.deleted 清空本地记录。
	if err := h.DeliverHookEvent(pluginapi.HookEvent{
		Name:      pluginapi.EventSessionDeleted,
		SessionID: "s-active",
		Payload:   json.RawMessage(`{}`),
	}); err != nil {
		t.Fatalf("deliver session.deleted: %v", err)
	}
	delResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "surf-trace-1",
		Method:    rpcMethodSnapshot,
		SessionID: "s-active",
		Args:      mustJSON(t, map[string]any{"sessionId": "s-active"}),
	})
	if err != nil {
		t.Fatalf("snapshot after delete: %v", err)
	}
	var delSnap snapshotRPCResult
	_ = json.Unmarshal(delResp.Result, &delSnap)
	if len(delSnap.Entries) != 0 {
		t.Fatalf("expected empty entries after delete, got %d", len(delSnap.Entries))
	}
}

func TestServerHistoryFallbackAndLargeSnapshotPagination(t *testing.T) {
	svc, err := New(Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(svc.Close)

	// 构造跨两页的历史会话消息，测试 sessions.read/messages 分页还原。
	page0Msgs := []json.RawMessage{
		mustJSON(t, map[string]any{
			"role":      "user",
			"timestamp": 1000,
			"content":   []map[string]any{{"type": "text", "text": "inspect repo"}},
		}),
		mustJSON(t, map[string]any{
			"role":       "assistant",
			"timestamp":  1500,
			"startedAt":  1100,
			"finishedAt": 1500,
			"provider":   "anthropic",
			"model":      "claude-sonnet",
			"stopReason": "tool_use",
			"usage":      map[string]any{"input": 50, "output": 30},
			"content": []map[string]any{
				{"type": "thinking", "thinking": "let me check files"},
				{"type": "tool_use", "id": "call-h1", "name": "read", "input": map[string]any{"path": "README.md"}},
			},
		}),
	}
	page1Msgs := []json.RawMessage{
		mustJSON(t, map[string]any{
			"role":      "user",
			"timestamp": 1700,
			"content": []map[string]any{
				{"type": "tool_result", "toolUseId": "call-h1", "name": "read", "content": "# Hello", "durationMs": 120},
			},
		}),
		mustJSON(t, map[string]any{
			"role":       "assistant",
			"timestamp":  2100,
			"startedAt":  1800,
			"finishedAt": 2100,
			"stopReason": "stop",
			"content":    []map[string]any{{"type": "text", "text": "done reading"}},
		}),
	}

	h := plugintest.New(t, svc.Server(),
		plugintest.WithAllCapabilities(),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsRead, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			switch req.Action {
			case "get":
				return pluginapi.CapabilityResult{
					Data: mustJSON(t, map[string]any{
						"session": pluginsdk.SessionSummary{ID: "s-hist", Title: "Legacy Session"},
					}),
				}, nil
			case "messages":
				var in struct {
					SessionID string `json:"sessionId"`
					Offset    int    `json:"offset"`
				}
				_ = json.Unmarshal(req.Payload, &in)
				if in.SessionID != "s-hist" {
					return pluginapi.CapabilityResult{
						Data: mustJSON(t, pluginsdk.SessionMessagesPage{SessionID: in.SessionID, Messages: []json.RawMessage{}}),
					}, nil
				}
				if in.Offset == 0 {
					return pluginapi.CapabilityResult{
						Data: mustJSON(t, pluginsdk.SessionMessagesPage{
							SessionID: "s-hist", Messages: page0Msgs, Total: 4, Limit: 2, Offset: 0, HasMore: true,
						}),
					}, nil
				}
				return pluginapi.CapabilityResult{
					Data: mustJSON(t, pluginsdk.SessionMessagesPage{
						SessionID: "s-hist", Messages: page1Msgs, Total: 4, Limit: 2, Offset: 2, HasMore: false,
					}),
				}, nil
			default:
				return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeUnsupported, "unsupported")
			}
		}),
	)

	resp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "surf-hist",
		Method:    rpcMethodSnapshot,
		SessionID: "s-hist",
		Args:      mustJSON(t, map[string]any{"sessionId": "s-hist"}),
	})
	if err != nil {
		t.Fatalf("history snapshot rpc: %v", err)
	}
	var histSnap snapshotRPCResult
	if err := json.Unmarshal(resp.Result, &histSnap); err != nil {
		t.Fatalf("decode history snap: %v", err)
	}
	if !histSnap.FromHistory || histSnap.SessionTitle != "Legacy Session" {
		t.Fatalf("expected fromHistory=true & title, got %+v", histSnap)
	}
	// 预期还原 7 条：user, request(step 1), thinking, tool-call, tool-result, request(step 2), assistant。
	if len(histSnap.Entries) != 7 {
		t.Fatalf("expected 7 restored history entries, got %d: %+v", len(histSnap.Entries), histSnap.Entries)
	}
	reqStep1 := histSnap.Entries[1]
	if reqStep1.Source != pluginapi.TelemetrySourceRequest || reqStep1.Usage == nil || reqStep1.Usage.Input != 50 || reqStep1.Request == nil || reqStep1.Request.StopReason != "tool_use" {
		t.Fatalf("expected restored request step 1 with usage & stopReason, got %+v", reqStep1)
	}
	if histSnap.Entries[5].Source != pluginapi.TelemetrySourceRequest || histSnap.Entries[5].DurationMs != 300 {
		t.Fatalf("expected restored request step 2 with 300ms duration, got %+v", histSnap.Entries[5])
	}

	// 大载荷会话分页验证：写入 40 条每条 ~12 KiB 输出（总计 ~480 KiB > 256 KiB），确保分页完整拉取且每页严格 <= 256 KiB。
	chunk12k := strings.Repeat("A", 12*1024)
	for i := int64(1); i <= 40; i++ {
		ev := makeTestEvent("s-huge", i, 1000+i*10, pluginapi.TelemetrySourceAssistant, fmt.Sprintf("reply-%d", i))
		ev.Output = chunk12k
		if _, err := svc.Store().Append(ev); err != nil {
			t.Fatalf("append huge %d: %v", i, err)
		}
	}

	var collected []TraceEntry
	offset := 0
	pages := 0
	for {
		r, err := h.CallUIRPC(pluginapi.UIRPCRequest{
			SurfaceID: "surf-huge",
			Method:    rpcMethodSnapshot,
			SessionID: "s-huge",
			Args:      mustJSON(t, map[string]any{"sessionId": "s-huge", "offset": offset}),
		})
		if err != nil {
			t.Fatalf("huge snapshot page %d: %v", pages, err)
		}
		if len(r.Result) > pluginapi.MaxPayloadBytes {
			t.Fatalf("page %d exceeded 256 KiB payload limit: %d bytes", pages, len(r.Result))
		}
		var page snapshotRPCResult
		if err := json.Unmarshal(r.Result, &page); err != nil {
			t.Fatalf("decode huge page: %v", err)
		}
		pages++
		collected = append(collected, page.Entries...)
		if !page.HasMore {
			break
		}
		if page.NextOffset <= offset {
			t.Fatalf("pagination did not advance: offset=%d nextOffset=%d", offset, page.NextOffset)
		}
		offset = page.NextOffset
	}
	if pages < 2 || len(collected) != 40 {
		t.Fatalf("expected >= 2 pages and 40 total entries, got pages=%d len=%d", pages, len(collected))
	}
}

func TestServerAsyncExportLongDialog(t *testing.T) {
	tempDir := t.TempDir()
	svc, err := New(Options{
		DataDir: t.TempDir(),
		TempDir: tempDir,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(svc.Close)

	if _, err := svc.Store().Append(makeTestEvent("s-active", 1, 1000, pluginapi.TelemetrySourceUser, "long-dialog")); err != nil {
		t.Fatalf("append active: %v", err)
	}

	dialogEntered := make(chan string, 1)
	releaseDialog := make(chan struct{})
	var gotBudget time.Duration

	h := plugintest.New(t, svc.Server(),
		plugintest.WithAllCapabilities(),
		plugintest.WithSessionID("s-active"),
		plugintest.WithSessions(
			pluginsdk.SessionSummary{ID: "s-active", Title: "Active"},
			pluginsdk.SessionSummary{ID: "s-other", Title: "Other"},
		),
		plugintest.WithCapabilityHandler(pluginapi.CapFilesExport, func(ctx context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			if dl, ok := ctx.Deadline(); ok {
				gotBudget = time.Until(dl)
			}
			var in pluginsdk.FileSaveAsRequest
			if err := json.Unmarshal(req.Payload, &in); err != nil {
				return pluginapi.CapabilityResult{}, err
			}
			dialogEntered <- in.SourcePath
			// 模拟用户在系统保存对话框停留等待，直到测试释放后才确认保存。
			select {
			case <-releaseDialog:
			case <-ctx.Done():
				return pluginapi.CapabilityResult{}, ctx.Err()
			}
			raw, err := os.ReadFile(in.SourcePath)
			if err != nil {
				return pluginapi.CapabilityResult{}, err
			}
			return pluginapi.CapabilityResult{
				Data: mustJSON(t, pluginsdk.FileSaveAsResult{Path: "/saved/" + in.Filename, Size: int64(len(raw))}),
			}, nil
		}),
	)

	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: "surf-exp",
		SlotID:    PanelSlotID,
		Kind:      pluginapi.UISlotPanel,
		SessionID: "s-active",
		MountSeq:  2,
	}); err != nil {
		t.Fatalf("mount ui: %v", err)
	}

	// 1. trace.export 立即返回 pending，同时 save_as 持有长超时预算且在对话框停留期间不提前删除临时文件。
	resp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "surf-exp",
		Method:    rpcMethodExport,
		SessionID: "s-active",
		Args:      mustJSON(t, map[string]any{"sessionId": "s-active", "format": "json", "gestureToken": "tok-long"}),
	})
	if err != nil {
		t.Fatalf("export rpc: %v", err)
	}
	var ack struct {
		Pending  bool   `json:"pending"`
		ExportID string `json:"exportId"`
	}
	_ = json.Unmarshal(resp.Result, &ack)
	if !ack.Pending || ack.ExportID == "" {
		t.Fatalf("expected immediate pending ack, got %s", string(resp.Result))
	}

	var tmpPath string
	select {
	case tmpPath = <-dialogEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for save_as dialog invocation")
	}
	if gotBudget < 20*time.Minute {
		close(releaseDialog)
		t.Fatalf("save_as must carry long human-dialog timeout budget (~30m), got %v", gotBudget)
	}
	if _, statErr := os.Stat(tmpPath); statErr != nil {
		close(releaseDialog)
		t.Fatalf("temp file must remain alive while user is in save dialog: %v", statErr)
	}

	close(releaseDialog)
	pubs := waitPublishedEvent(t, h, uiEventTraceExportResult, 1)
	var result struct {
		ExportID  string `json:"exportId"`
		Path      string `json:"path"`
		Cancelled bool   `json:"cancelled"`
		Error     string `json:"error"`
	}
	_ = json.Unmarshal(pubs[0].Payload, &result)
	if result.ExportID != ack.ExportID || result.Path != "/saved/trajectory.json" || result.Cancelled || result.Error != "" {
		t.Fatalf("unexpected async exportResult: %+v", result)
	}
	waitTempRemoved(t, tmpPath)
}

func TestServerAsyncTelemetryBurstOrderAndZeroFalseDrop(t *testing.T) {
	svc, err := New(Options{
		DataDir:       t.TempDir(),
		FlushDebounce: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(svc.Close)

	h := plugintest.New(t, svc.Server(), plugintest.WithAllCapabilities())

	const total = 20
	bigSys := strings.Repeat("S", 4096)
	for seq := int64(1); seq <= total; seq++ {
		ev := pluginapi.TelemetryEvent{
			Seq:       seq,
			SessionID: "s-burst",
			EngineID:  "plume.default-harness",
			At:        1000 + seq,
			Turn:      1,
			Source:    pluginapi.TelemetrySourceRequest,
			Status:    pluginapi.TelemetryStatusDone,
			Summary:   fmt.Sprintf("ev-%d", seq),
		}
		switch seq {
		case 1:
			ev.Source = pluginapi.TelemetrySourceLifecycle
			ev.Summary = "turn start"
		case 2:
			ev.Source = pluginapi.TelemetrySourceUser
			ev.Summary = "user message"
		case 3:
			ev.Source = pluginapi.TelemetrySourceSystem
			ev.Input = bigSys
		case 5, 10:
			ev.Turn = 0
			ev.Source = pluginapi.TelemetrySourceToolCall
			ev.CallID = fmt.Sprintf("call-%d", seq)
		case 6, 11:
			ev.Turn = 0
			ev.Source = pluginapi.TelemetrySourceToolResult
			ev.CallID = fmt.Sprintf("call-%d", seq-1)
		case total:
			ev.Turn = 0
			ev.Source = pluginapi.TelemetrySourceLifecycle
			ev.Summary = "turn end: done"
		}
		if err := h.EmitHook(pluginapi.HookEvent{
			Name:      pluginapi.EventTelemetry,
			SessionID: "s-burst",
			Payload:   mustJSON(t, ev),
		}); err != nil {
			t.Fatalf("emit telemetry %d: %v", seq, err)
		}
	}

	deadline := time.Now().Add(3 * time.Second)
	var snap snapshotRPCResult
	for time.Now().Before(deadline) {
		resp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
			SurfaceID: "surf-burst",
			Method:    rpcMethodSnapshot,
			SessionID: "s-burst",
			Args:      mustJSON(t, map[string]any{"sessionId": "s-burst"}),
		})
		if err == nil && json.Unmarshal(resp.Result, &snap) == nil && snap.Total >= total {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if snap.Total != total || len(snap.Entries) != total {
		t.Fatalf("expected %d entries from async burst, got total=%d len=%d sdkDropped=%d",
			total, snap.Total, len(snap.Entries), svc.Server().DroppedEvents())
	}
	if snap.DroppedCount != 0 {
		t.Fatalf("expected droppedCount=0 under async burst, got %d", snap.DroppedCount)
	}
	for i, ent := range snap.Entries {
		if ent.Seq != int64(i+1) {
			t.Fatalf("entry[%d] seq=%d want=%d", i, ent.Seq, i+1)
		}
		if ent.Turn != 1 {
			t.Fatalf("entry[%d] (%s) turn=%d want=1", i, ent.Source, ent.Turn)
		}
	}
}
