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

func TestServerHostSingleSourceSnapshotLiveMergeAndExport(t *testing.T) {
	tempDir := t.TempDir()
	svc, err := New(Options{
		TempDir:       tempDir,
		FlushDebounce: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(svc.Close)

	zeroSeq := 0
	var (
		hostMu        sync.Mutex
		hostBySession = map[string][]pluginapi.TelemetryEvent{
			"s-active": {
				{
					Seq: 1, RecordSeq: &zeroSeq, SessionID: "s-active", EngineID: "plume.default-harness",
					At: 1700000001000, Turn: 1, Source: pluginapi.TelemetrySourceUser, Status: pluginapi.TelemetryStatusDone,
					Summary: "run tests", Input: "go test ./...",
				},
				{
					Seq: 2, SessionID: "s-active", EngineID: "plume.default-harness",
					At: 1700000001100, Turn: 1, Source: pluginapi.TelemetrySourceRequest, Status: pluginapi.TelemetryStatusDone,
					Summary: "request step 1 -> tool_use", RequestID: "req-1",
					Provider: "anthropic", Model: "claude-test",
					StartedAt: 1700000001050, FinishedAt: 1700000001100, DurationMs: 50,
					Usage:   &pluginapi.TelemetryUsage{Input: 100, Output: 40, CostUSD: 0.01},
					Request: &pluginapi.TelemetryRequestMeta{MessageCount: 1, ToolCount: 2, ToolNames: []string{"read", "bash"}, StopReason: "tool_use"},
				},
				{
					Seq: 3, SessionID: "s-active", EngineID: "plume.default-harness",
					At: 1700000001200, Turn: 1, Source: pluginapi.TelemetrySourceToolCall, Status: pluginapi.TelemetryStatusRunning,
					Summary: "tool bash", ToolName: "bash", CallID: "call-1", RequestID: "req-1",
					Input: `{"command":"go test"}`, StartedAt: 1700000001200,
				},
				{
					Seq: 4, SessionID: "s-active", EngineID: "plume.default-harness",
					At: 1700000001250, Turn: 1, Source: pluginapi.TelemetrySourceHook, Status: pluginapi.TelemetryStatusDone,
					Summary: "hook tool.execute (1 layer)", CallID: "call-1",
					HookTrace: &pluginapi.TelemetryHookTrace{
						Hook:   "tool.execute",
						Inner:  "ran",
						Layers: []pluginapi.TelemetryHookPass{{Plugin: "com.plumeai.hooks", Outcome: "next"}},
					},
				},
			},
		}
		exportMu     sync.Mutex
		savedContent string
		savedReq     pluginsdk.FileSaveAsRequest
	)

	h := plugintest.New(t, svc.Server(),
		plugintest.WithAllCapabilities(),
		plugintest.WithSessionID("s-active"),
		plugintest.WithSessions(
			pluginsdk.SessionSummary{ID: "s-active", Title: "Active Session", HarnessID: "plume.default-harness"},
		),
		plugintest.WithCapabilityHandler(pluginapi.CapTelemetryObserve, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			if req.Action != "list" {
				return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "unsupported action")
			}
			var in hostTelemetryListReq
			if err := json.Unmarshal(req.Payload, &in); err != nil {
				return pluginapi.CapabilityResult{}, err
			}
			hostMu.Lock()
			list, ok := hostBySession[in.SessionID]
			cp := append([]pluginapi.TelemetryEvent(nil), list...)
			hostMu.Unlock()
			if !ok {
				return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeNotFound, "session not found")
			}
			limit := in.Limit
			if limit <= 0 || limit > 2 {
				limit = 2 // 强制多页拉取，验证前端与后端分页合批。
			}
			start := min(in.Offset, len(cp))
			end := min(start+limit, len(cp))
			return pluginapi.CapabilityResult{
				Data: mustJSON(t, hostTelemetryListResp{
					SessionID:  in.SessionID,
					EngineID:   "plume.default-harness",
					Total:      len(cp),
					Offset:     start,
					NextOffset: end,
					HasMore:    end < len(cp),
					Entries:    cp[start:end],
				}),
			}, nil
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapFilesExport, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			var in pluginsdk.FileSaveAsRequest
			if err := json.Unmarshal(req.Payload, &in); err != nil {
				return pluginapi.CapabilityResult{}, err
			}
			raw, err := os.ReadFile(in.SourcePath)
			if err != nil {
				return pluginapi.CapabilityResult{}, err
			}
			if !strings.HasPrefix(filepath.Clean(in.SourcePath), filepath.Clean(tempDir)) {
				return pluginapi.CapabilityResult{}, fmt.Errorf("sourcePath %q outside tempDir", in.SourcePath)
			}
			exportMu.Lock()
			savedReq = in
			savedContent = string(raw)
			exportMu.Unlock()
			return pluginapi.CapabilityResult{
				Data: mustJSON(t, pluginsdk.FileSaveAsResult{Path: "/exported/" + in.Filename, Size: int64(len(raw))}),
			}, nil
		}),
	)

	// 1. 挂载面板后拉取多页宿主快照，验证自动合并 hook 到 tool-call。
	if err := h.MountUI(pluginapi.UIMountRequest{SurfaceID: "trace-surf", SlotID: PanelSlotID, Kind: pluginapi.UISlotPanel, MountSeq: 1}); err != nil {
		t.Fatalf("MountUI: %v", err)
	}
	res, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "trace-surf",
		SessionID: "s-active",
		Method:    rpcMethodSnapshot,
		Args:      mustJSON(t, snapshotRPCArgs{SessionID: "s-active"}),
	})
	if err != nil {
		t.Fatalf("trace.snapshot: %v", err)
	}
	var snap snapshotRPCResult
	if err := json.Unmarshal(res.Result, &snap); err != nil {
		t.Fatalf("unmarshal snap: %v", err)
	}
	if snap.Total != 3 || snap.EngineID != "plume.default-harness" || snap.SessionTitle != "Active Session" {
		t.Fatalf("unexpected initial snapshot: %+v", snap)
	}
	if snap.Entries[0].RecordSeq == nil || *snap.Entries[0].RecordSeq != 0 {
		t.Fatalf("expected RecordSeq=0 preserved on TraceEntry, got %+v", snap.Entries[0].RecordSeq)
	}
	if len(snap.Entries[2].Hooks) != 1 || snap.Entries[2].Hooks[0].Hook != "tool.execute" {
		t.Fatalf("expected hook attached to tool-call, got %+v", snap.Entries[2])
	}

	// 2. 收到尚未落盘的 v2.13 瘦身 live tool-result（清空 Input/Output）后，节流推送刷新并在快照中实时合并（不覆盖已落盘 Input/Output）。
	liveResEv := pluginapi.TelemetryEvent{
		Seq: 10, SessionID: "s-active", EngineID: "plume.default-harness",
		At: 1700000001450, Turn: 1, Source: pluginapi.TelemetrySourceToolResult, Status: pluginapi.TelemetryStatusDone,
		Summary: "bash ok", ToolName: "bash", CallID: "call-1",
		StartedAt: 1700000001200, FinishedAt: 1700000001450, DurationMs: 250,
	}
	if err := h.EmitHook(pluginapi.HookEvent{
		Name:      pluginapi.EventTelemetry,
		EventID:   "ev-live-tool-res",
		SessionID: "s-active",
		Payload:   mustJSON(t, liveResEv),
	}); err != nil {
		t.Fatalf("EmitHook live tool-result: %v", err)
	}
	waitPublishedEvent(t, h, uiEventTraceUpdated, 1)

	res2, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "trace-surf",
		Method:    rpcMethodSnapshot,
		Args:      mustJSON(t, snapshotRPCArgs{SessionID: "s-active"}),
	})
	if err != nil {
		t.Fatalf("trace.snapshot after live: %v", err)
	}
	var snap2 snapshotRPCResult
	_ = json.Unmarshal(res2.Result, &snap2)
	if snap2.Total != 4 || snap2.Entries[2].Status != pluginapi.TelemetryStatusDone || snap2.Entries[2].DurationMs != 250 || snap2.Entries[2].Input != `{"command":"go test"}` {
		t.Fatalf("expected slimmed live tool-result merged without wiping committed Input, got %+v", snap2.Entries)
	}

	// 3. 回合终态 lifecycle 到达时清空在途缓存，以宿主 sessions.db 完整落盘真相（含完整 Output）为准。
	committedResEv := liveResEv
	committedResEv.Output = "PASS"
	hostMu.Lock()
	hostBySession["s-active"] = append(hostBySession["s-active"], committedResEv)
	hostMu.Unlock()
	if err := h.EmitHook(pluginapi.HookEvent{
		Name:      pluginapi.EventTelemetry,
		EventID:   "ev-turn-end",
		SessionID: "s-active",
		Payload: mustJSON(t, pluginapi.TelemetryEvent{
			Seq: 11, SessionID: "s-active", EngineID: "plume.default-harness",
			At: 1700000001500, Turn: 1, Source: pluginapi.TelemetrySourceLifecycle, Status: pluginapi.TelemetryStatusDone,
			Summary: "turn end: done",
		}),
	}); err != nil {
		t.Fatalf("EmitHook turn end: %v", err)
	}
	waitPublishedEvent(t, h, uiEventTraceUpdated, 2)
	svc.mu.Lock()
	liveRemaining := len(svc.liveEvents["s-active"])
	svc.mu.Unlock()
	if liveRemaining != 0 {
		t.Fatalf("turn end must clear ephemeral live buffer, got %d", liveRemaining)
	}

	// 4. 截断与删除事件立即清空在途缓存并触发 UI 刷新；未知会话安全返回空数组。
	if err := h.EmitHook(pluginapi.HookEvent{
		Name:      pluginapi.EventSessionTruncated,
		EventID:   "ev-trunc",
		SessionID: "s-active",
		Payload:   mustJSON(t, pluginapi.SessionTruncatedPayload{CutoffMs: 1700000001200}),
	}); err != nil {
		t.Fatalf("EmitHook session.truncated: %v", err)
	}
	waitPublishedEvent(t, h, uiEventTraceUpdated, 3)

	if err := h.EmitHook(pluginapi.HookEvent{
		Name:      pluginapi.EventSessionDeleted,
		EventID:   "ev-del",
		SessionID: "s-missing",
	}); err != nil {
		t.Fatalf("EmitHook session.deleted: %v", err)
	}
	waitPublishedEvent(t, h, uiEventTraceUpdated, 4)

	missRes, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "trace-surf",
		Method:    rpcMethodSnapshot,
		Args:      mustJSON(t, snapshotRPCArgs{SessionID: "s-missing"}),
	})
	if err != nil {
		t.Fatalf("snapshot missing session: %v", err)
	}
	var missSnap snapshotRPCResult
	_ = json.Unmarshal(missRes.Result, &missSnap)
	if missSnap.Total != 0 || len(missSnap.Entries) != 0 {
		t.Fatalf("missing session must return empty entries, got %+v", missSnap)
	}

	// 5. 异步脱敏导出并验证临时文件清理。
	expRes, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "trace-surf",
		SessionID: "s-active",
		Method:    rpcMethodExport,
		Args:      mustJSON(t, map[string]any{"sessionId": "s-active", "format": "json", "gestureToken": "tok-1"}),
	})
	if err != nil {
		t.Fatalf("trace.export: %v", err)
	}
	var expAck struct {
		Pending bool `json:"pending"`
		Count   int  `json:"count"`
	}
	_ = json.Unmarshal(expRes.Result, &expAck)
	if !expAck.Pending || expAck.Count != 4 {
		t.Fatalf("unexpected export ack: %+v", expAck)
	}
	waitPublishedEvent(t, h, uiEventTraceExportResult, 1)
	exportMu.Lock()
	gotPath, gotContent := savedReq.SourcePath, savedContent
	exportMu.Unlock()
	if gotPath == "" || !strings.Contains(gotContent, "run tests") {
		t.Fatalf("unexpected export saved payload: path=%q len=%d", gotPath, len(gotContent))
	}
	waitTempRemoved(t, gotPath)

	// 6. 卸载全部面板后清空在途缓存。
	if err := h.UnmountUI(pluginapi.UIUnmountBody{SurfaceID: "trace-surf", MountSeq: 1}); err != nil {
		t.Fatalf("UnmountUI: %v", err)
	}
}

func TestManifestV212AndNoSubagentSourceInUI(t *testing.T) {
	pluginDir := filepath.Join("..", "..")
	raw, err := os.ReadFile(filepath.Join(pluginDir, "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	m, err := pluginapi.ParseManifest(raw)
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if m.ID != PluginID || m.Version != DefaultVersion || m.API != pluginapi.V2_13Range {
		t.Fatalf("unexpected manifest identity: id=%q ver=%q api=%+v", m.ID, m.Version, m.API)
	}
	uiRaw, err := os.ReadFile(filepath.Join(pluginDir, "ui", "i18n.ts"))
	if err != nil {
		t.Fatalf("read ui/i18n.ts: %v", err)
	}
	if strings.Contains(string(uiRaw), "subagent") || strings.Contains(string(uiRaw), "Subagent") {
		t.Fatalf("ui/i18n.ts must not retain retired subagent telemetry source")
	}
}
