// auto_mark_read_test.go 验证自动标已读配置项的默认值、双语设置页渲染、热切换不重启以及端到端已读回执接线。
package plugin

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/engine"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func TestAutoMarkReadSettingDefaultUIToggleAndEndToEnd(t *testing.T) {
	// 1. 验证中英文设置页均渲染 ControlAutoMarkRead 开关，且文案不串语言。
	zhDoc := BuildNativeSettingsDocument(SettingsSnapshot{
		Locale: "zh-CN",
		Form:   DraftFromSettings(protocol.PluginSettings{DefaultEffort: "auto", AutoMarkRead: true}),
	})
	zhRaw, _ := json.Marshal(zhDoc)
	if !strings.Contains(string(zhRaw), ControlAutoMarkRead) || !strings.Contains(string(zhRaw), "自动标记为已读") {
		t.Fatalf("expected zh-CN auto_mark_read control, got %s", string(zhRaw))
	}
	enDoc := BuildNativeSettingsDocument(SettingsSnapshot{
		Locale: "en-US",
		Form:   DraftFromSettings(protocol.PluginSettings{DefaultEffort: "auto", AutoMarkRead: false}),
	})
	enRaw, _ := json.Marshal(enDoc)
	if !strings.Contains(string(enRaw), ControlAutoMarkRead) || !strings.Contains(string(enRaw), "Auto-mark threads as read") {
		t.Fatalf("expected en-US auto_mark_read control, got %s", string(enRaw))
	}

	// 2. 端到端验证：默认开启自动标已读；通过设置页热关闭后不重启服务且停止发回执；重新开启后恢复。
	rt := newFakeCodexRuntime()
	var (
		mu          sync.Mutex
		readUpdates []string
	)
	rt.onFrame = func(procID, method string, id any, params map[string]any) bool {
		switch method {
		case protocol.MethodTurnStart:
			rt.mu.Lock()
			rt.nextTurn++
			ctid := "ct-" + string(rune('0'+rt.nextTurn))
			rev := "rev-" + ctid
			rt.mu.Unlock()
			rt.emitJSON(procID, map[string]any{"id": id, "result": map[string]any{"turn": map[string]any{"id": ctid}}})
			rt.emitJSON(procID, map[string]any{"method": "turn/started", "params": map[string]any{"threadId": "thr-e2e", "turn": map[string]any{"id": ctid}}})
			rt.emitJSON(procID, map[string]any{"method": "item/agentMessage/delta", "params": map[string]any{"threadId": "thr-e2e", "turnId": ctid, "itemId": "m-" + ctid, "delta": "ok"}})
			rt.emitJSON(procID, map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": "thr-e2e", "turn": map[string]any{"id": ctid, "status": "completed"}}})
			rt.emitJSON(procID, map[string]any{
				"method": protocol.MethodThreadReadStateChanged,
				"params": map[string]any{
					"threadId": "thr-e2e",
					"readState": map[string]any{
						"firstUnread": map[string]any{"type": "turn", "turnId": ctid},
						"revision":    rev,
					},
				},
			})
			return true
		case protocol.MethodThreadReadStateUpdate:
			rev, _ := params["expectedRevision"].(string)
			mu.Lock()
			readUpdates = append(readUpdates, rev)
			mu.Unlock()
			rt.emitJSON(procID, map[string]any{
				"id":     id,
				"result": map[string]any{"readState": map[string]any{"firstUnread": nil, "revision": rev + "-read"}},
			})
			return true
		}
		return false
	}

	p, err := New(Options{ResolveBinary: rt.Resolve, SpawnProcess: rt.Spawn, DisableIdleTimeout: true})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Shutdown("test_done")

	h := plugintest.New(t, p.Server(), plugintest.WithAllCapabilities())

	// 挂载设置页，确认默认草稿中 AutoMarkRead 为 true。
	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: NativeSettingsID,
		SlotID:    NativeSettingsID,
		Kind:      pluginapi.UISlotKind(uischema.SlotNativeSettings),
	}); err != nil {
		t.Fatal(err)
	}
	settingsDoc, rev := latestPublishedDoc(t, h, NativeSettingsID)

	// 第 1 回合（未显式落盘，默认开启）：应自动上报 rev-ct-1 已读。
	res, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		TurnID: "t1", SessionID: "s1", EngineID: EngineID, ModelID: "gpt-5-codex", Text: "first", CWD: "/ws",
	})
	if err != nil || res.StopReason != "done" {
		t.Fatalf("turn 1 failed: res=%+v err=%v", res, err)
	}
	waitUpdates := func(want int) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			n := len(readUpdates)
			mu.Unlock()
			if n == want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		mu.Lock()
		defer mu.Unlock()
		t.Fatalf("expected %d readState updates, got %v", want, readUpdates)
	}
	waitUpdates(1)
	procBeforeToggle := ""
	if st := p.hostPool.GetStatus(); st.ProcID != nil {
		procBeforeToggle = *st.ProcID
	}
	if procBeforeToggle == "" {
		t.Fatal("expected running app-server procID after turn 1")
	}

	// 通过原生设置页关闭自动标已读：落盘 codex.autoMarkRead=false 且不得重启共享 app-server。
	disableEv := uischema.ActionEvent{
		DocumentID: NativeSettingsID,
		Slot:       uischema.SlotNativeSettings,
		Revision:   rev,
		ActionID:   ActionSaveSettings,
		Values: map[string]json.RawMessage{
			ControlOverridePath:  json.RawMessage(`""`),
			ControlDefaultEffort: json.RawMessage(`"auto"`),
			ControlFastMode:      json.RawMessage(`false`),
			ControlAutoMarkRead:  json.RawMessage(`false`),
			ControlExtraArgs:     json.RawMessage(`""`),
		},
	}
	if err := uischema.ValidateAction(settingsDoc, disableEv); err != nil {
		t.Fatalf("ValidateAction(disableEv) failed: %v", err)
	}
	rawDisable, _ := json.Marshal(disableEv)
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: NativeSettingsID,
		SlotID:    string(uischema.SlotNativeSettings),
		ActionID:  ActionSaveSettings,
		Payload:   rawDisable,
	}); err != nil {
		t.Fatal(err)
	}
	if rawVal, ok := h.SettingValue(engine.SettingsKeyAutoMarkRead); !ok || string(rawVal) != "false" {
		t.Fatalf("expected codex.autoMarkRead=false persisted, got %s (ok=%v)", rawVal, ok)
	}
	procAfterToggle := ""
	if st := p.hostPool.GetStatus(); st.ProcID != nil {
		procAfterToggle = *st.ProcID
	}
	if procAfterToggle != procBeforeToggle {
		t.Fatalf("toggling autoMarkRead must not restart app-server: before=%q after=%q", procBeforeToggle, procAfterToggle)
	}

	// 第 2 回合（已关闭）：不得再发送 thread/readState/update。
	res, _, err = h.RunEngineTurn(pluginapi.EngineTurnRequest{
		TurnID: "t2", SessionID: "s1", EngineID: EngineID, ModelID: "gpt-5-codex", Text: "second", CWD: "/ws",
	})
	if err != nil || res.StopReason != "done" {
		t.Fatalf("turn 2 failed: res=%+v err=%v", res, err)
	}
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	if len(readUpdates) != 1 {
		mu.Unlock()
		t.Fatalf("expected no readState update while autoMarkRead=false, got %v", readUpdates)
	}
	mu.Unlock()

	// 重新开启自动标已读并跑第 3 回合：应恢复上报 rev-ct-3。
	settingsDoc, rev = latestPublishedDoc(t, h, NativeSettingsID)
	enableEv := uischema.ActionEvent{
		DocumentID: NativeSettingsID,
		Slot:       uischema.SlotNativeSettings,
		Revision:   rev,
		ActionID:   ActionSaveSettings,
		Values: map[string]json.RawMessage{
			ControlOverridePath:  json.RawMessage(`""`),
			ControlDefaultEffort: json.RawMessage(`"auto"`),
			ControlFastMode:      json.RawMessage(`false`),
			ControlAutoMarkRead:  json.RawMessage(`true`),
			ControlExtraArgs:     json.RawMessage(`""`),
		},
	}
	if err := uischema.ValidateAction(settingsDoc, enableEv); err != nil {
		t.Fatalf("ValidateAction(enableEv) failed: %v", err)
	}
	rawEnable, _ := json.Marshal(enableEv)
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: NativeSettingsID,
		SlotID:    string(uischema.SlotNativeSettings),
		ActionID:  ActionSaveSettings,
		Payload:   rawEnable,
	}); err != nil {
		t.Fatal(err)
	}
	res, _, err = h.RunEngineTurn(pluginapi.EngineTurnRequest{
		TurnID: "t3", SessionID: "s1", EngineID: EngineID, ModelID: "gpt-5-codex", Text: "third", CWD: "/ws",
	})
	if err != nil || res.StopReason != "done" {
		t.Fatalf("turn 3 failed: res=%+v err=%v", res, err)
	}
	waitUpdates(2)
	mu.Lock()
	defer mu.Unlock()
	if readUpdates[0] != "rev-ct-1" || readUpdates[1] != "rev-ct-3" {
		t.Fatalf("unexpected readState update sequence: %v", readUpdates)
	}
}
