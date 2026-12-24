// service_test.go 使用 plugintest 端到端验证 com.plumeai.scheduled 纯通用原语链路：
// store 持久化、alarms.manage 同步与触发、sessions.read/write 创建归属会话与失败回滚、ui.notifications 通知同步、
// 原生 TSX 独立页 UI RPC / scheduled.updated 实时推送以及清单 uiAssets 完整性校验。
package scheduled

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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

func TestScheduledPluginTSXRPCAndLifecycle(t *testing.T) {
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
	var openedSessionID string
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
		plugintest.WithHostActionHandler(func(_ context.Context, act uischema.HostAction) (json.RawMessage, error) {
			if act.Kind == uischema.HostActionOpenSession {
				mu.Lock()
				openedSessionID = act.Target
				mu.Unlock()
			}
			return json.RawMessage(`{"ok":true}`), nil
		}),
	)

	// 1. 挂载 TSX 独立页并通过 scheduled.create 新建任务：验证捕获激活工作区、落盘 store、注册闹钟与实时事件推送。
	if err := h.MountUI(pluginapi.UIMountRequest{
		Kind:      pluginapi.UISlotPage,
		SurfaceID: RailPageID,
		SlotID:    RailPageID,
		MountSeq:  1,
		Context:   json.RawMessage(`{"shown":true}`),
	}); err != nil {
		t.Fatalf("MountUI page: %v", err)
	}
	createResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: RailPageID,
		Method:    "scheduled.create",
		Args:      json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatalf("scheduled.create: %v", err)
	}
	var createOut struct {
		CreatedID string            `json:"createdId"`
		Snapshot  ScheduledSnapshot `json:"snapshot"`
	}
	if err := json.Unmarshal(createResp.Result, &createOut); err != nil {
		t.Fatalf("unmarshal create result: %v", err)
	}
	if createOut.CreatedID == "" || len(createOut.Snapshot.Tasks) != 1 || createOut.Snapshot.Tasks[0].CWD != "/work/demo" {
		t.Fatalf("unexpected create result: %+v", createOut)
	}
	taskID := createOut.CreatedID

	// 2. 通过 scheduled.update 修改名称、切为 interval 45 分钟，并校验非法空名称被拒绝。
	if _, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: RailPageID,
		Method:    "scheduled.update",
		Args:      json.RawMessage(`{"id":"` + taskID + `","name":"   "}`),
	}); err == nil {
		t.Fatal("expected empty task name rejected")
	}
	updResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: RailPageID,
		Method:    "scheduled.update",
		Args:      json.RawMessage(`{"id":"` + taskID + `","name":"每日体检","kind":"interval","intervalMinutes":45}`),
	})
	if err != nil {
		t.Fatalf("scheduled.update: %v", err)
	}
	var updSnap ScheduledSnapshot
	if err := json.Unmarshal(updResp.Result, &updSnap); err != nil {
		t.Fatalf("unmarshal update snap: %v", err)
	}
	if updSnap.Tasks[0].Name != "每日体检" || updSnap.Tasks[0].Kind != taskKindInterval || updSnap.Tasks[0].IntervalMinutes != 45 {
		t.Fatalf("unexpected updated task: %+v", updSnap.Tasks[0])
	}

	mu.Lock()
	if len(alarms) != 1 {
		t.Fatalf("expected 1 registered alarm after create/update, got %d", len(alarms))
	}
	var alarmID string
	var alarmPayload json.RawMessage
	for id, rec := range alarms {
		alarmID = id
		alarmPayload = rec.Payload
	}
	mu.Unlock()

	// 3. 触发 alarm.fired（host.callback）：应创建归属会话、发送提示词并向已挂载 TSX 页面推送 scheduled.updated。
	firedBody, _ := json.Marshal(pluginapi.AlarmFiredPayload{
		AlarmID:            alarmID,
		ScheduledForUnixMs: baseNow.UnixMilli(),
		FiredAtUnixMs:      baseNow.UnixMilli(),
		Payload:            alarmPayload,
	})
	if err := h.InvokeHostCallback(context.Background(), pluginapi.HostCallbackRequest{
		Name:    pluginapi.CallbackAlarmFired,
		EventID: "cb-alarm-1",
		Payload: firedBody,
	}); err != nil {
		t.Fatalf("InvokeHostCallback(alarm.fired): %v", err)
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

	// 4. 再次触发同一闹钟而上次会话仍在运行：单飞跳过，不新建第 2 条会话。
	if err := h.InvokeHostCallback(context.Background(), pluginapi.HostCallbackRequest{
		Name:    pluginapi.CallbackAlarmFired,
		EventID: "cb-alarm-2",
		Payload: firedBody,
	}); err != nil {
		t.Fatalf("InvokeHostCallback overlap: %v", err)
	}
	mu.Lock()
	if len(sessions) != 1 {
		t.Fatalf("overlapping alarm must be skipped while previous session is running, got %d sessions", len(sessions))
	}
	sessions[createdSID]["running"] = false
	mu.Unlock()

	// 5. 回合失败事件（hook.event 纯 notify）：应向 ui.notifications 发布未读失败通知。
	if err := h.EmitHook(pluginapi.HookEvent{
		Name:      pluginapi.EventTurnFinished,
		EventID:   "ev-turn-1",
		SessionID: createdSID,
		TurnID:    "turn-1",
		Outcome:   pluginapi.OutcomeFailed,
		Error:     "rate limit exceeded",
	}); err != nil {
		t.Fatalf("EmitHook(turn.finished): %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		nCount := len(notifs)
		mu.Unlock()
		if nCount >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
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

	// 6. scheduled.openSession 无手势令牌须拒绝，携带有效手势令牌应标记已读并跳转会话。
	if _, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: RailPageID,
		Method:    "scheduled.openSession",
		Args:      json.RawMessage(`{"id":"` + taskID + `"}`),
	}); err == nil {
		t.Fatal("expected openSession without gestureToken rejected")
	}
	if _, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: RailPageID,
		Method:    "scheduled.openSession",
		Args:      json.RawMessage(`{"id":"` + taskID + `","gestureToken":"tok-99"}`),
	}); err != nil {
		t.Fatalf("scheduled.openSession with gestureToken: %v", err)
	}
	mu.Lock()
	if openedSessionID != createdSID || len(notifs) != 0 {
		t.Fatalf("expected session opened (%q want %q) and notif cleared (%d)", openedSessionID, createdSID, len(notifs))
	}
	// 7. 模拟发送失败时回滚删掉空会话并重新产生失败通知。
	sendShouldFail = true
	mu.Unlock()
	if err := h.InvokeHostCallback(context.Background(), pluginapi.HostCallbackRequest{
		Name:    pluginapi.CallbackAlarmFired,
		EventID: "cb-alarm-3",
		Payload: firedBody,
	}); err != nil {
		t.Fatalf("InvokeHostCallback(send failure): %v", err)
	}
	eventCount := 0
	for _, pub := range h.PublishedUIs() {
		if pub.Event == uiEventScheduledUpdated {
			eventCount++
		}
	}
	mu.Lock()
	if len(sessions) != 1 || len(notifs) != 1 || eventCount == 0 {
		t.Fatalf("expected failed send rollback + notif + scheduled.updated push: sessions=%d notifs=%d events=%d",
			len(sessions), len(notifs), eventCount)
	}
	mu.Unlock()

	// 8. scheduled.delete 应清掉闹钟、通知与任务列表。
	delResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: RailPageID,
		Method:    "scheduled.delete",
		Args:      json.RawMessage(`{"id":"` + taskID + `"}`),
	})
	if err != nil {
		t.Fatalf("scheduled.delete: %v", err)
	}
	var delSnap ScheduledSnapshot
	if err := json.Unmarshal(delResp.Result, &delSnap); err != nil {
		t.Fatalf("unmarshal delete snap: %v", err)
	}
	if len(delSnap.Tasks) != 0 {
		t.Fatalf("expected 0 tasks after delete, got %d", len(delSnap.Tasks))
	}
	mu.Lock()
	if len(alarms) != 0 || len(notifs) != 0 {
		t.Fatalf("expected alarms=%d notifs=%d cleared after delete", len(alarms), len(notifs))
	}
	mu.Unlock()
}

func TestManifestTSXStructureAndUIAssetsDigest(t *testing.T) {
	pluginDir := filepath.Join("..", "..")
	raw, err := os.ReadFile(filepath.Join(pluginDir, "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	var m struct {
		ManifestVersion int    `json:"manifestVersion"`
		ID              string `json:"id"`
		Version         string `json:"version"`
		Activation      struct {
			Mode string `json:"mode"`
		} `json:"activation"`
		UIAssets []struct {
			Path   string `json:"path"`
			SHA256 string `json:"sha256"`
			Size   int64  `json:"size"`
		} `json:"uiAssets"`
		UISlots []struct {
			Kind         string `json:"kind"`
			ID           string `json:"id"`
			Presentation string `json:"presentation"`
			Entry        string `json:"entry"`
		} `json:"uiSlots"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal manifest.json: %v", err)
	}
	if m.ManifestVersion != 2 || m.ID != PluginID || m.Version != DefaultVersion {
		t.Fatalf("unexpected manifest identity: v=%d id=%q ver=%q", m.ManifestVersion, m.ID, m.Version)
	}
	if m.Activation.Mode != string(pluginapi.ActivationOnDemand) {
		t.Fatalf("activation mode = %q, want %q", m.Activation.Mode, pluginapi.ActivationOnDemand)
	}

	var foundTSXPage, foundSettings, foundAlert bool
	for _, sl := range m.UISlots {
		switch {
		case sl.Kind == string(pluginapi.UISlotPage) && sl.ID == RailPageID:
			foundTSXPage = sl.Presentation == "tsx" && sl.Entry == "ui/ScheduledPage.tsx"
		case sl.Kind == string(pluginapi.UISlotNativeSettings) && sl.ID == SettingsSlotID:
			foundSettings = true
		case sl.Kind == string(pluginapi.UISlotComposerAbove) && sl.ID == AlertSlotID:
			foundAlert = true
		}
	}
	if !foundTSXPage || !foundSettings || !foundAlert {
		t.Fatalf("missing expected slots: page=%v settings=%v alert=%v", foundTSXPage, foundSettings, foundAlert)
	}

	if len(m.UIAssets) == 0 {
		t.Fatal("expected non-empty uiAssets for TSX page")
	}
	seen := make(map[string]bool, len(m.UIAssets))
	for _, asset := range m.UIAssets {
		seen[asset.Path] = true
		data, err := os.ReadFile(filepath.Join(pluginDir, filepath.FromSlash(asset.Path)))
		if err != nil {
			t.Fatalf("read uiAsset %s: %v", asset.Path, err)
		}
		if int64(len(data)) != asset.Size {
			t.Fatalf("uiAsset %s size=%d, manifest=%d", asset.Path, len(data), asset.Size)
		}
		sum := sha256.Sum256(data)
		gotHex := hex.EncodeToString(sum[:])
		if gotHex != asset.SHA256 {
			t.Fatalf("uiAsset %s sha256=%s, manifest=%s", asset.Path, gotHex, asset.SHA256)
		}
	}
	if !seen["ui/ScheduledPage.tsx"] {
		t.Fatal("manifest uiAssets missing entry ui/ScheduledPage.tsx")
	}
}
