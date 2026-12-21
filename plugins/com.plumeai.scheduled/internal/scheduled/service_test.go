// service_test.go 使用 plugintest 端到端验证 com.plumeai.scheduled 纯通用原语链路：
// store 持久化、alarms.manage 同步与触发、sessions.read/write 创建归属会话与失败回滚、ui.notifications 通知同步及声明式独立页交互。
package scheduled

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func TestScheduledPluginGenericPrimitivesLifecycle(t *testing.T) {
	baseNow := time.Date(2026, 6, 10, 8, 30, 0, 0, time.Local)
	svc, err := New(Options{Clock: func() time.Time { return baseNow }})
	if err != nil {
		t.Fatalf("New service: %v", err)
	}

	var mu sync.Mutex
	store := map[string]json.RawMessage{}
	alarms := map[string]pluginapi.AlarmRecord{}
	notifs := map[string]pluginapi.NotificationSpec{}
	sessions := map[string]map[string]any{}
	sendShouldFail := false
	nextSessSeq := 0

	h := plugintest.New(t, svc.Server(),
		plugintest.WithCapabilities(
			pluginapi.CapStoreRead,
			pluginapi.CapStoreWrite,
			pluginapi.CapAlarmsManage,
			pluginapi.CapUINotifications,
			pluginapi.CapSessionsRead,
			pluginapi.CapSessionsWrite,
			pluginapi.CapUIPublish,
			pluginapi.CapUIHostAction,
		),
		plugintest.WithCapabilityHandler(pluginapi.CapStoreRead, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			var in struct{ Key string }
			_ = json.Unmarshal(req.Payload, &in)
			mu.Lock()
			raw, ok := store[in.Key]
			mu.Unlock()
			b, _ := json.Marshal(map[string]any{"found": ok, "value": raw})
			return pluginapi.CapabilityResult{Data: b}, nil
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapStoreWrite, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			var in struct {
				Key   string          `json:"key"`
				Value json.RawMessage `json:"value"`
			}
			_ = json.Unmarshal(req.Payload, &in)
			mu.Lock()
			store[in.Key] = append(json.RawMessage(nil), in.Value...)
			mu.Unlock()
			return pluginapi.CapabilityResult{Data: json.RawMessage(`{"ok":true}`)}, nil
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapAlarmsManage, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			mu.Lock()
			defer mu.Unlock()
			switch req.Action {
			case pluginapi.AlarmActionSet:
				var in pluginapi.AlarmSetRequest
				_ = json.Unmarshal(req.Payload, &in)
				rec := pluginapi.AlarmRecord{AlarmSpec: in.Alarm, NextRunAtUnixMs: baseNow.Add(30 * time.Minute).UnixMilli()}
				alarms[in.Alarm.ID] = rec
				b, _ := json.Marshal(pluginapi.AlarmSetResponse{Alarm: rec, ServerNowUnixMs: baseNow.UnixMilli()})
				return pluginapi.CapabilityResult{Data: b}, nil
			case pluginapi.AlarmActionGet:
				var in pluginapi.AlarmGetRequest
				_ = json.Unmarshal(req.Payload, &in)
				rec, ok := alarms[in.ID]
				var ptr *pluginapi.AlarmRecord
				if ok {
					cp := rec
					ptr = &cp
				}
				b, _ := json.Marshal(pluginapi.AlarmGetResponse{Found: ok, Alarm: ptr, ServerNowUnixMs: baseNow.UnixMilli()})
				return pluginapi.CapabilityResult{Data: b}, nil
			case pluginapi.AlarmActionList:
				list := make([]pluginapi.AlarmRecord, 0, len(alarms))
				for _, rec := range alarms {
					list = append(list, rec)
				}
				b, _ := json.Marshal(pluginapi.AlarmListResponse{Alarms: list, ServerNowUnixMs: baseNow.UnixMilli()})
				return pluginapi.CapabilityResult{Data: b}, nil
			case pluginapi.AlarmActionClear:
				var in pluginapi.AlarmClearRequest
				_ = json.Unmarshal(req.Payload, &in)
				removed := 0
				if in.All {
					removed = len(alarms)
					alarms = map[string]pluginapi.AlarmRecord{}
				} else if _, ok := alarms[in.ID]; ok {
					delete(alarms, in.ID)
					removed = 1
				}
				b, _ := json.Marshal(pluginapi.AlarmClearResponse{OK: true, Removed: removed})
				return pluginapi.CapabilityResult{Data: b}, nil
			}
			return pluginapi.CapabilityResult{}, errors.New("unexpected alarm action")
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapUINotifications, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			mu.Lock()
			defer mu.Unlock()
			switch req.Action {
			case pluginapi.NotificationActionUpsert:
				var in pluginapi.NotificationUpsertRequest
				_ = json.Unmarshal(req.Payload, &in)
				notifs[in.Notification.ID] = in.Notification
				b, _ := json.Marshal(pluginapi.NotificationUpsertResponse{Notification: in.Notification})
				return pluginapi.CapabilityResult{Data: b}, nil
			case pluginapi.NotificationActionRemove:
				var in pluginapi.NotificationRemoveRequest
				_ = json.Unmarshal(req.Payload, &in)
				delete(notifs, in.ID)
				b, _ := json.Marshal(pluginapi.NotificationRemoveResponse{OK: true, Removed: 1})
				return pluginapi.CapabilityResult{Data: b}, nil
			case pluginapi.NotificationActionList:
				list := make([]pluginapi.NotificationSpec, 0, len(notifs))
				for _, n := range notifs {
					list = append(list, n)
				}
				b, _ := json.Marshal(pluginapi.NotificationListResponse{Notifications: list})
				return pluginapi.CapabilityResult{Data: b}, nil
			case pluginapi.NotificationActionClear:
				removed := len(notifs)
				notifs = map[string]pluginapi.NotificationSpec{}
				b, _ := json.Marshal(pluginapi.NotificationClearResponse{OK: true, Removed: removed})
				return pluginapi.CapabilityResult{Data: b}, nil
			}
			return pluginapi.CapabilityResult{}, errors.New("unexpected notif action")
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsRead, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			mu.Lock()
			defer mu.Unlock()
			switch req.Action {
			case "active":
				b, _ := json.Marshal(pluginapi.ActiveSessionContext{
					SessionID: "active-1", ProjectID: "proj-1", CWD: "/work/demo", Model: "gpt-5", HarnessID: "native",
				})
				return pluginapi.CapabilityResult{Data: b}, nil
			case "get":
				var in struct{ SessionID string }
				_ = json.Unmarshal(req.Payload, &in)
				sObj, ok := sessions[in.SessionID]
				if !ok {
					return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeNotFound, "not found")
				}
				b, _ := json.Marshal(map[string]any{"session": sObj})
				return pluginapi.CapabilityResult{Data: b}, nil
			}
			return pluginapi.CapabilityResult{Data: json.RawMessage(`{}`)}, nil
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsWrite, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			mu.Lock()
			defer mu.Unlock()
			switch req.Action {
			case "create":
				var in struct {
					Title     string `json:"title"`
					ProjectID string `json:"projectId"`
					CWD       string `json:"cwd"`
					Owned     bool   `json:"owned"`
				}
				_ = json.Unmarshal(req.Payload, &in)
				if in.Owned {
					t.Errorf("scheduled session must be user-visible top-level session (owned=false)")
				}
				nextSessSeq++
				sid := "sched-sess-" + string(rune('0'+nextSessSeq))
				sessions[sid] = map[string]any{
					"id": sid, "title": in.Title, "projectId": in.ProjectID, "cwd": in.CWD, "running": true,
				}
				b, _ := json.Marshal(map[string]any{"session": sessions[sid]})
				return pluginapi.CapabilityResult{Data: b}, nil
			case "send":
				if sendShouldFail {
					return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeHandlerError, "no model available")
				}
				return pluginapi.CapabilityResult{Data: json.RawMessage(`{"ok":true,"turnId":"turn-1"}`)}, nil
			case "delete":
				var in struct{ SessionID string }
				_ = json.Unmarshal(req.Payload, &in)
				delete(sessions, in.SessionID)
				return pluginapi.CapabilityResult{Data: json.RawMessage(`{"ok":true}`)}, nil
			}
			return pluginapi.CapabilityResult{Data: json.RawMessage(`{}`)}, nil
		}),
	)

	// 1. 挂载独立页并点击「+」新建任务：验证捕获当前激活工作区、落盘 store、并注册通用闹钟。
	if err := h.MountUI(pluginapi.UIMountRequest{
		Kind:      pluginapi.UISlotPage,
		SurfaceID: RailPageID,
		SlotID:    RailPageID,
		MountSeq:  1,
		Context:   json.RawMessage(`{"shown":true}`),
	}); err != nil {
		t.Fatalf("MountUI page: %v", err)
	}
	newEvRaw, _ := json.Marshal(uischema.ActionEvent{
		ActionID:   pageActionNew,
		Slot:       uischema.SlotPage,
		DocumentID: RailPageID,
		Revision:   1,
	})
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: RailPageID,
		SlotID:    RailPageID,
		ActionID:  pageActionNew,
		Payload:   newEvRaw,
	}); err != nil {
		t.Fatalf("page_new action: %v", err)
	}
	mu.Lock()
	if len(alarms) != 1 {
		t.Fatalf("expected 1 registered alarm after create, got %d", len(alarms))
	}
	var alarmID string
	var alarmPayload json.RawMessage
	for id, rec := range alarms {
		alarmID = id
		alarmPayload = rec.Payload
	}
	mu.Unlock()

	// 2. 触发 alarm.fired：应创建归属会话并发送提示词。
	firedBody, _ := json.Marshal(pluginapi.AlarmFiredPayload{
		AlarmID:            alarmID,
		ScheduledForUnixMs: baseNow.UnixMilli(),
		FiredAtUnixMs:      baseNow.UnixMilli(),
		Payload:            alarmPayload,
	})
	if err := h.DeliverHookEvent(pluginapi.HookEvent{
		Name:    pluginapi.EventAlarmFired,
		EventID: "ev-alarm-1",
		Payload: firedBody,
	}); err != nil {
		t.Fatalf("DeliverHookEvent(alarm.fired): %v", err)
	}
	mu.Lock()
	if len(sessions) != 1 {
		t.Fatalf("expected 1 running session after alarm fire, got %d", len(sessions))
	}
	var createdSID string
	for sid := range sessions {
		createdSID = sid
	}
	mu.Unlock()

	// 3. 再次触发同一闹钟而上次会话仍在运行：单飞跳过，不新建第 2 条会话。
	if err := h.DeliverHookEvent(pluginapi.HookEvent{
		Name:    pluginapi.EventAlarmFired,
		EventID: "ev-alarm-2",
		Payload: firedBody,
	}); err != nil {
		t.Fatalf("DeliverHookEvent overlap: %v", err)
	}
	mu.Lock()
	if len(sessions) != 1 {
		t.Fatalf("overlapping alarm must be skipped while previous session is running, got %d sessions", len(sessions))
	}
	sessions[createdSID]["running"] = false
	mu.Unlock()

	// 4. 回合失败事件：应向 ui.notifications 发布未读失败通知。
	if err := h.DeliverHookEvent(pluginapi.HookEvent{
		Name:      pluginapi.EventTurnFinished,
		EventID:   "ev-turn-1",
		SessionID: createdSID,
		TurnID:    "turn-1",
		Outcome:   pluginapi.OutcomeFailed,
		Error:     "rate limit exceeded",
	}); err != nil {
		t.Fatalf("DeliverHookEvent(turn.finished): %v", err)
	}
	mu.Lock()
	if len(notifs) != 1 {
		t.Fatalf("expected 1 failure notification after failed turn, got %d", len(notifs))
	}
	var notif pluginapi.NotificationSpec
	for _, n := range notifs {
		notif = n
	}
	mu.Unlock()
	if !notif.Unread || notif.Tone != pluginapi.NotificationToneDanger || !strings.EqualFold(notif.SessionID, createdSID) {
		t.Fatalf("unexpected notification spec: %+v", notif)
	}

	// 5. 打开对应会话自动标已读并移除通知。
	if err := h.DeliverHookEvent(pluginapi.HookEvent{
		Name:      pluginapi.EventSessionOpened,
		EventID:   "ev-open-1",
		SessionID: createdSID,
	}); err != nil {
		t.Fatalf("DeliverHookEvent(session.opened): %v", err)
	}
	mu.Lock()
	if len(notifs) != 0 {
		t.Fatalf("expected failure notification cleared after opening session, got %d", len(notifs))
	}
	// 6. 模拟发送失败时回滚删掉空会话并重新产生失败通知。
	sendShouldFail = true
	mu.Unlock()
	if err := h.DeliverHookEvent(pluginapi.HookEvent{
		Name:    pluginapi.EventAlarmFired,
		EventID: "ev-alarm-3",
		Payload: firedBody,
	}); err != nil {
		t.Fatalf("DeliverHookEvent(send failure): %v", err)
	}
	mu.Lock()
	if len(sessions) != 1 || len(notifs) != 1 {
		t.Fatalf("expected failed send to rollback orphan session and raise notification: sessions=%d notifs=%d", len(sessions), len(notifs))
	}
	mu.Unlock()
}

func TestManifestValidatesAgainstV28(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	m, err := pluginapi.ParseManifest(raw)
	if err != nil {
		t.Fatalf("ParseManifest failed: %v", err)
	}
	if m.ID != PluginID {
		t.Fatalf("manifest id = %q, want %q", m.ID, PluginID)
	}
	if m.Activation.Mode != pluginapi.ActivationOnDemand {
		t.Fatalf("activation mode = %q, want %q", m.Activation.Mode, pluginapi.ActivationOnDemand)
	}
}
