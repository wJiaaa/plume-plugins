// usage_sync_test.go 验证纯手动配额查询契约：
// 挂载 rail_meter/native_settings 与回合结束时绝对零自动刷配额请求，仅用户手动点击刷新或调用 ui.rpc queryUsage 时才触发查询。
package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/ui"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func waitCondition(t *testing.T, timeout time.Duration, cond func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", desc)
}

func TestQuotaManualOnlyZeroAutoSpawnOnMountAndTurnEnd(t *testing.T) {
	workDir := t.TempDir()
	var (
		mu           sync.Mutex
		bufs         = make(map[string]*bytes.Buffer)
		seq          atomic.Int32
		versionCalls atomic.Int32
		usageCalls   atomic.Int32
		h            *plugintest.Harness
	)
	usagePayload := `{"status":"SUCCESS","num_turns":0,"command":{"data":{"groups":[{"name":"Gemini","buckets":[{"id":"b5h","window":"5h","remaining_fraction":0.88}]}]}}}`

	srv, plug, err := NewServer(Options{
		IdleTimeout:  time.Minute,
		UsageTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()

	emit := func(procID string, v any) {
		raw, _ := json.Marshal(v)
		raw = append(raw, '\n')
		_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{
			ProcID:     procID,
			Kind:       "stdout",
			DataBase64: base64.StdEncoding.EncodeToString(raw),
		})
	}

	h = plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithCWD(workDir),
		plugintest.WithSessionID("sess-quota-manual"),
		plugintest.WithTimeout(8*time.Second),
		plugintest.WithProcessStdioHandler(func(_ context.Context, op string, raw json.RawMessage) (json.RawMessage, error) {
			marshal := func(v any) (json.RawMessage, error) {
				b, err := json.Marshal(v)
				return b, err
			}
			switch op {
			case "resolve":
				return marshal(map[string]any{"found": true, "path": "/bin/agy", "fingerprint": "fp-manual", "platform": "darwin"})
			case "spawn":
				var req pluginsdk.ProcessSpawnRequest
				_ = json.Unmarshal(raw, &req)
				id := fmt.Sprintf("pm-%d", seq.Add(1))
				mu.Lock()
				bufs[id] = &bytes.Buffer{}
				mu.Unlock()
				if len(req.Args) == 1 && req.Args[0] == "--version" {
					versionCalls.Add(1)
					go func() {
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "stdout", DataBase64: base64.StdEncoding.EncodeToString([]byte("agy 1.5.25\n"))})
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "exit", ExitCode: 0})
					}()
				} else if len(req.Args) >= 1 && req.Args[0] == "usage" {
					usageCalls.Add(1)
					go func() {
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "stdout", DataBase64: base64.StdEncoding.EncodeToString([]byte(usagePayload))})
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "exit", ExitCode: 0})
					}()
				}
				return marshal(pluginsdk.ProcessSpawnResult{ProcID: id, PID: int(seq.Load()), ResolvedCWD: workDir})
			case "write":
				var req struct {
					ProcID     string `json:"procId"`
					DataBase64 string `json:"dataBase64"`
				}
				_ = json.Unmarshal(raw, &req)
				data, _ := base64.StdEncoding.DecodeString(req.DataBase64)
				mu.Lock()
				buf := bufs[req.ProcID]
				buf.Write(data)
				var lines [][]byte
				for {
					idx := bytes.IndexByte(buf.Bytes(), '\n')
					if idx < 0 {
						break
					}
					lines = append(lines, append([]byte(nil), buf.Bytes()[:idx]...))
					buf.Next(idx + 1)
				}
				mu.Unlock()
				for _, line := range lines {
					var msg map[string]any
					if json.Unmarshal(line, &msg) != nil {
						continue
					}
					rid := msg["id"]
					params, _ := msg["params"].(map[string]any)
					switch msg["method"] {
					case "initialize":
						go emit(req.ProcID, map[string]any{
							"jsonrpc": "2.0", "id": rid,
							"result": map[string]any{
								"protocolVersion":   1,
								"agentCapabilities": map[string]any{"sessionCapabilities": map[string]any{"resume": map[string]any{}}},
							},
						})
					case "session/new":
						go emit(req.ProcID, map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"sessionId": "nat-quota-1"}})
					case "session/resume":
						go emit(req.ProcID, map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"sessionId": params["sessionId"]}})
					case "session/prompt":
						// 若误走旧版 /usage fallback 也要计数并暴露回归。
						if rawBlocks, ok := params["prompt"].([]any); ok {
							for _, b := range rawBlocks {
								if bm, ok := b.(map[string]any); ok && strings.TrimSpace(fmt.Sprint(bm["text"])) == "/usage" {
									usageCalls.Add(1)
								}
							}
						}
						go func(rpcID any) {
							emit(req.ProcID, map[string]any{
								"jsonrpc": "2.0",
								"method":  "session/update",
								"params": map[string]any{
									"sessionId": "nat-quota-1",
									"update":    map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"text": "turn ok"}},
								},
							})
							emit(req.ProcID, map[string]any{"jsonrpc": "2.0", "id": rpcID, "result": map[string]any{"stopReason": "end_turn"}})
						}(rid)
					}
				}
				return marshal(pluginsdk.ProcessWriteResult{BytesWritten: len(data)})
			case "kill":
				return marshal(pluginsdk.ProcessKillResult{OK: true, Exited: true})
			default:
				return marshal(map[string]any{"ok": true})
			}
		}),
	)

	// 1. 挂载 rail_meter 与 native_settings 后，允许探测 CLI 版本，但绝不自动发起任何配额查询。
	if err := h.MountUI(pluginapi.UIMountRequest{SurfaceID: ui.RailMeterSlotID, SlotID: ui.RailMeterSlotID, Kind: pluginapi.UISlotRailMeter}); err != nil {
		t.Fatalf("MountUI rail_meter: %v", err)
	}
	if err := h.MountUI(pluginapi.UIMountRequest{SurfaceID: ui.SettingsSlotID, SlotID: ui.SettingsSlotID, Kind: pluginapi.UISlotNativeSettings}); err != nil {
		t.Fatalf("MountUI native_settings: %v", err)
	}
	waitCondition(t, 2*time.Second, func() bool {
		plug.mu.Lock()
		done := plug.cachedCLI != nil
		plug.mu.Unlock()
		return done && versionCalls.Load() >= 1
	}, "initial CLI probe finished")
	time.Sleep(60 * time.Millisecond)
	if got := usageCalls.Load(); got != 0 {
		t.Fatalf("mounting rail_meter/native_settings must trigger 0 auto usage queries, got %d", got)
	}

	// 2. 连续完成 2 轮普通对话，回合结束绝不能触发任何后台自动刷配额请求。
	for i := 1; i <= 2; i++ {
		res, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
			EngineID:  "antigravity",
			SessionID: "sess-quota-manual",
			TurnID:    fmt.Sprintf("turn-q-%d", i),
			CWD:       workDir,
			Text:      fmt.Sprintf("hello %d", i),
		})
		if err != nil || res.StopReason != "done" {
			t.Fatalf("turn %d failed: err=%v res=%+v", i, err, res)
		}
	}
	time.Sleep(60 * time.Millisecond)
	if got := usageCalls.Load(); got != 0 {
		t.Fatalf("turn completion must trigger 0 auto usage queries, got %d", got)
	}

	// 3. 仅当用户手动点击 rail_meter 刷新按钮时，才执行配额查询并更新环形配额文档。
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: ui.RailMeterSlotID,
		SlotID:    ui.RailMeterSlotID,
		ActionID:  ui.RailMeterRefreshActionID,
	}); err != nil {
		t.Fatalf("TriggerUIAction rail_meter refresh: %v", err)
	}
	waitCondition(t, 2*time.Second, func() bool {
		plug.mu.Lock()
		ok := usageCalls.Load() == 1 && !plug.usageLoading && plug.lastUsage != nil
		plug.mu.Unlock()
		if !ok {
			return false
		}
		pubs := h.PublishedUIs()
		for i := len(pubs) - 1; i >= 0; i-- {
			if pubs[i].SurfaceID == ui.RailMeterSlotID && strings.Contains(string(pubs[i].Document), "88%") {
				return true
			}
		}
		return false
	}, "manual rail_meter refresh published 88%")

	pubs := h.PublishedUIs()
	foundValidRail := false
	for i := len(pubs) - 1; i >= 0; i-- {
		if pubs[i].SurfaceID != ui.RailMeterSlotID {
			continue
		}
		if _, err := uischema.DecodeDocument(pubs[i].Document); err != nil {
			t.Fatalf("invalid rail_meter doc: %v", err)
		}
		if strings.Contains(string(pubs[i].Document), "88%") {
			foundValidRail = true
			break
		}
	}
	if !foundValidRail {
		t.Fatalf("expected manual refresh to publish rail_meter with 88%%")
	}

	// 4. 即使已有快照已过期 1 小时，后续新回合结束仍绝对零自动刷配额。
	plug.mu.Lock()
	plug.lastUsage.FetchedAtMs = time.Now().Add(-time.Hour).UnixMilli()
	plug.mu.Unlock()
	res3, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID:  "antigravity",
		SessionID: "sess-quota-manual",
		TurnID:    "turn-q-3",
		CWD:       workDir,
		Text:      "after stale snapshot",
	})
	if err != nil || res3.StopReason != "done" {
		t.Fatalf("turn 3 failed: err=%v res=%+v", err, res3)
	}
	time.Sleep(60 * time.Millisecond)
	if got := usageCalls.Load(); got != 1 {
		t.Fatalf("turn completion after stale quota snapshot must trigger 0 auto usage queries, got %d", got)
	}

	// 5. 设置页手动查询与 ui.rpc queryUsage 均按需触发查询。
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: ui.SettingsSlotID,
		SlotID:    ui.SettingsSlotID,
		ActionID:  ui.ActionQueryUsage,
	}); err != nil {
		t.Fatalf("TriggerUIAction ActionQueryUsage: %v", err)
	}
	waitCondition(t, 2*time.Second, func() bool {
		plug.mu.Lock()
		ok := usageCalls.Load() == 2 && !plug.usageLoading
		plug.mu.Unlock()
		return ok
	}, "manual settings ActionQueryUsage completed")

	rpcResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{SurfaceID: ui.SettingsSlotID, Method: "queryUsage"})
	if err != nil {
		t.Fatalf("ui.rpc queryUsage: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(rpcResp.Result, &out); err != nil || out["ok"] != true {
		t.Fatalf("expected ui.rpc queryUsage ok=true, got %+v err=%v", out, err)
	}
	if got := usageCalls.Load(); got != 3 {
		t.Fatalf("expected 3 total manual usage queries, got %d", got)
	}
}

func TestQuotaManualRefreshErrorSurfacesAndRecoversOnlyOnManualClick(t *testing.T) {
	var (
		seq        atomic.Int32
		usageCalls atomic.Int32
		mode       atomic.Int32 // 0=429 error, 1=success
		h          *plugintest.Harness
	)
	okPayload := `{"status":"SUCCESS","num_turns":0,"command":{"data":{"groups":[{"name":"Gemini","buckets":[{"id":"b5h","window":"5h","remaining_fraction":0.91}]}]}}}`

	srv, plug, err := NewServer(Options{UsageTimeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()

	h = plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithTimeout(5*time.Second),
		plugintest.WithProcessStdioHandler(func(_ context.Context, op string, raw json.RawMessage) (json.RawMessage, error) {
			marshal := func(v any) (json.RawMessage, error) {
				b, err := json.Marshal(v)
				return b, err
			}
			switch op {
			case "resolve":
				return marshal(map[string]any{"found": true, "path": "/bin/agy", "fingerprint": "fp-err", "platform": "darwin"})
			case "spawn":
				var req pluginsdk.ProcessSpawnRequest
				_ = json.Unmarshal(raw, &req)
				id := fmt.Sprintf("pe-%d", seq.Add(1))
				if len(req.Args) == 1 && req.Args[0] == "--version" {
					go func() {
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "stdout", DataBase64: base64.StdEncoding.EncodeToString([]byte("agy 1.5.25\n"))})
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "exit", ExitCode: 0})
					}()
				} else if len(req.Args) >= 1 && req.Args[0] == "usage" {
					usageCalls.Add(1)
					cur := mode.Load()
					go func() {
						if cur == 0 {
							_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "stderr", DataBase64: base64.StdEncoding.EncodeToString([]byte("AGY_ERROR: {\"status\":\"RESOURCE_EXHAUSTED\",\"error_code\":429}"))})
							_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "exit", ExitCode: 1})
							return
						}
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "stdout", DataBase64: base64.StdEncoding.EncodeToString([]byte(okPayload))})
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "exit", ExitCode: 0})
					}()
				}
				return marshal(pluginsdk.ProcessSpawnResult{ProcID: id, PID: 1, ResolvedCWD: "/tmp"})
			case "kill":
				return marshal(pluginsdk.ProcessKillResult{OK: true, Exited: true})
			default:
				return marshal(map[string]any{"ok": true})
			}
		}),
	)

	if err := h.MountUI(pluginapi.UIMountRequest{SurfaceID: ui.RailMeterSlotID, SlotID: ui.RailMeterSlotID, Kind: pluginapi.UISlotRailMeter}); err != nil {
		t.Fatalf("MountUI: %v", err)
	}
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{SurfaceID: ui.RailMeterSlotID, SlotID: ui.RailMeterSlotID, ActionID: ui.RailMeterRefreshActionID}); err != nil {
		t.Fatalf("TriggerUIAction fail refresh: %v", err)
	}
	waitCondition(t, 2*time.Second, func() bool {
		plug.mu.Lock()
		ok := usageCalls.Load() == 1 && !plug.usageLoading && plug.usageError != ""
		plug.mu.Unlock()
		return ok
	}, "manual refresh surfaced 429 error")

	// 即使切回成功模式并等待，绝不自动重试；仅再次手动点击刷新后恢复。
	mode.Store(1)
	time.Sleep(80 * time.Millisecond)
	if got := usageCalls.Load(); got != 1 {
		t.Fatalf("failed manual refresh must never schedule automatic retry, got %d calls", got)
	}

	if err := h.TriggerUIAction(pluginapi.UIActionRequest{SurfaceID: ui.RailMeterSlotID, SlotID: ui.RailMeterSlotID, ActionID: ui.RailMeterRefreshActionID}); err != nil {
		t.Fatalf("TriggerUIAction recovery refresh: %v", err)
	}
	waitCondition(t, 2*time.Second, func() bool {
		plug.mu.Lock()
		ok := usageCalls.Load() == 2 && !plug.usageLoading && plug.lastUsage != nil && plug.usageError == ""
		plug.mu.Unlock()
		return ok
	}, "second manual refresh recovered quota")
}
