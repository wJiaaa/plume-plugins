// actions_test.go 验证 image.action 全部 5 类生图卡片受控交互 RPC 动作（copy / attach / save_as / reveal / open_tab）、
// 手势令牌校验、不安全 mediaRef 拦截、保存取消分支与并发安全边界。
package image

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func callImageActionRPC(t *testing.T, h *plugintest.Harness, surfaceID, sessionID string, req ActionRequest) (ActionResponse, error) {
	t.Helper()
	rawArgs, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal image.action args: %v", err)
	}
	resp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: surfaceID,
		SessionID: sessionID,
		Method:    RPCMethodAction,
		Args:      rawArgs,
	})
	if err != nil {
		return ActionResponse{}, err
	}
	var out ActionResponse
	if err := json.Unmarshal(resp.Result, &out); err != nil {
		t.Fatalf("unmarshal image.action result (%s): %v", string(resp.Result), err)
	}
	return out, nil
}

func TestImageCardActionsAndGestureEnforcement(t *testing.T) {
	var (
		mu          sync.Mutex
		copiedRefs  []string
		hostActions []uischema.HostAction
		cancelSave  bool
	)

	srv, _ := NewServer(pluginapi.Identity{})
	h := plugintest.New(t, srv,
		plugintest.WithSessionID("s-card"),
		plugintest.WithCapabilities(allImageCapabilities()...),
		plugintest.WithCapabilityHandler(pluginapi.CapClipboardWrite, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			var in struct {
				MediaRef string `json:"mediaRef"`
			}
			_ = json.Unmarshal(req.Payload, &in)
			mu.Lock()
			copiedRefs = append(copiedRefs, in.MediaRef)
			mu.Unlock()
			return pluginapi.CapabilityResult{Data: json.RawMessage(`{"ok":true}`)}, nil
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapFilesExport, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			switch req.Action {
			case "save_as":
				mu.Lock()
				canceled := cancelSave
				mu.Unlock()
				if canceled {
					return pluginapi.CapabilityResult{Data: json.RawMessage(`{"cancelled":true}`)}, nil
				}
				return pluginapi.CapabilityResult{Data: json.RawMessage(`{"path":"/exports/shot-1.png","cancelled":false}`)}, nil
			case pluginapi.FilesExportActionReveal:
				return pluginapi.CapabilityResult{Data: json.RawMessage(`{"ok":true}`)}, nil
			default:
				return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "unexpected files.export action")
			}
		}),
		plugintest.WithHostActionHandler(func(_ context.Context, act uischema.HostAction) (json.RawMessage, error) {
			mu.Lock()
			hostActions = append(hostActions, act)
			mu.Unlock()
			return json.RawMessage(`{"ok":true}`), nil
		}),
	)

	const surfID = "ext:com.plumeai.image:image-card:call-1"
	const mediaRef = "media://s-card/shot-1.png"

	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: surfID,
		SlotID:    ToolCardSlotID,
		Kind:      pluginapi.UISlotToolCard,
		MountSeq:  1,
	}); err != nil {
		t.Fatalf("MountUI failed: %v", err)
	}

	// 1. copy
	copyRes, err := callImageActionRPC(t, h, surfID, "s-card", ActionRequest{
		Action:   ActionCopy,
		MediaRef: mediaRef,
	})
	if err != nil || !copyRes.OK || copyRes.Status != "copied" {
		t.Fatalf("copy failed: err=%v res=%+v", err, copyRes)
	}
	mu.Lock()
	gotCopied := append([]string(nil), copiedRefs...)
	mu.Unlock()
	if !slices.Equal(gotCopied, []string{mediaRef}) {
		t.Fatalf("unexpected copied refs: %+v", gotCopied)
	}

	// 2. attach（缺失手势令牌必须拒绝；合法令牌走 draftInSession 且不抢跳会话）
	if _, err := callImageActionRPC(t, h, surfID, "s-card", ActionRequest{
		Action:   ActionAttach,
		MediaRef: mediaRef,
	}); !isPluginErrCode(err, pluginapi.CodePermissionDenied) {
		t.Fatalf("attach without gestureToken must fail with permission_denied, got %v", err)
	}
	attRes, err := callImageActionRPC(t, h, surfID, "s-card", ActionRequest{
		Action:       ActionAttach,
		MediaRef:     mediaRef,
		GestureToken: "tok-attach",
	})
	if err != nil || !attRes.OK || attRes.Status != "attached" || attRes.SessionID != "s-card" {
		t.Fatalf("attach failed: err=%v res=%+v", err, attRes)
	}
	mu.Lock()
	lastAct := hostActions[len(hostActions)-1]
	mu.Unlock()
	if lastAct.Kind != uischema.HostActionDraftInSession || lastAct.Target != "s-card" || lastAct.Payload["append"] != true {
		t.Fatalf("unexpected attach HostAction: %+v", lastAct)
	}
	refsAny, _ := lastAct.Payload["attachMediaRefs"].([]any)
	if len(refsAny) != 1 || refsAny[0] != mediaRef {
		t.Fatalf("expected attachMediaRefs=[%s], got %+v", mediaRef, lastAct.Payload)
	}

	// 3. save_as（缺失手势令牌拒绝；成功保存返回路径；取消保存返回 canceled）
	if _, err := callImageActionRPC(t, h, surfID, "s-card", ActionRequest{
		Action:   ActionSaveAs,
		MediaRef: mediaRef,
	}); !isPluginErrCode(err, pluginapi.CodePermissionDenied) {
		t.Fatalf("save_as without gestureToken must fail with permission_denied, got %v", err)
	}
	saveRes, err := callImageActionRPC(t, h, surfID, "s-card", ActionRequest{
		Action:       ActionSaveAs,
		MediaRef:     mediaRef,
		GestureToken: "tok-save",
	})
	if err != nil || !saveRes.OK || saveRes.Status != "saved" || saveRes.Path != "/exports/shot-1.png" {
		t.Fatalf("save_as failed: err=%v res=%+v", err, saveRes)
	}
	mu.Lock()
	cancelSave = true
	mu.Unlock()
	cancelRes, err := callImageActionRPC(t, h, surfID, "s-card", ActionRequest{
		Action:       ActionSaveAs,
		MediaRef:     mediaRef,
		GestureToken: "tok-save-cancel",
	})
	if err != nil || !cancelRes.OK || cancelRes.Status != "canceled" {
		t.Fatalf("save_as canceled branch failed: err=%v res=%+v", err, cancelRes)
	}

	// 4. reveal（缺失手势令牌拒绝；合法令牌放行）
	if _, err := callImageActionRPC(t, h, surfID, "s-card", ActionRequest{
		Action:   ActionReveal,
		MediaRef: mediaRef,
	}); !isPluginErrCode(err, pluginapi.CodePermissionDenied) {
		t.Fatalf("reveal without gestureToken must fail with permission_denied, got %v", err)
	}
	revRes, err := callImageActionRPC(t, h, surfID, "s-card", ActionRequest{
		Action:       ActionReveal,
		MediaRef:     mediaRef,
		GestureToken: "tok-reveal",
	})
	if err != nil || !revRes.OK || revRes.Status != "revealed" {
		t.Fatalf("reveal failed: err=%v res=%+v", err, revRes)
	}

	// 5. open_tab（缺失手势令牌拒绝；合法令牌触发 HostActionOpenPanel:file_preview）
	if _, err := callImageActionRPC(t, h, surfID, "s-card", ActionRequest{
		Action:   ActionOpenTab,
		MediaRef: mediaRef,
	}); !isPluginErrCode(err, pluginapi.CodePermissionDenied) {
		t.Fatalf("open_tab without gestureToken must fail with permission_denied, got %v", err)
	}
	tabRes, err := callImageActionRPC(t, h, surfID, "s-card", ActionRequest{
		Action:       ActionOpenTab,
		MediaRef:     mediaRef,
		GestureToken: "tok-tab",
	})
	if err != nil || !tabRes.OK || tabRes.Status != "opened" {
		t.Fatalf("open_tab failed: err=%v res=%+v", err, tabRes)
	}
	mu.Lock()
	lastAct = hostActions[len(hostActions)-1]
	mu.Unlock()
	if lastAct.Kind != uischema.HostActionOpenPanel ||
		lastAct.Target != filePreviewPanelTarget ||
		lastAct.Payload["path"] != mediaRef ||
		lastAct.Payload["sessionId"] != "s-card" {
		t.Fatalf("unexpected open_tab HostAction: %+v", lastAct)
	}

	// 6. 非法 mediaRef 与未知动作必须返回 CodeInvalidArgument。
	for _, action := range []string{ActionCopy, ActionAttach, ActionSaveAs, ActionReveal, ActionOpenTab} {
		if _, err := callImageActionRPC(t, h, surfID, "s-card", ActionRequest{
			Action:       action,
			MediaRef:     "../etc/passwd",
			GestureToken: "tok-bad",
		}); !isPluginErrCode(err, pluginapi.CodeInvalidArgument) {
			t.Fatalf("action %q with unsafe mediaRef must fail with invalid_argument, got %v", action, err)
		}
	}
	if _, err := callImageActionRPC(t, h, surfID, "s-card", ActionRequest{
		Action:   "delete_all",
		MediaRef: mediaRef,
	}); !isPluginErrCode(err, pluginapi.CodeInvalidArgument) {
		t.Fatalf("unsupported action must fail with invalid_argument, got %v", err)
	}
}

func TestImageCardActionsConcurrentRace(t *testing.T) {
	srv, _ := NewServer(pluginapi.Identity{})
	h := plugintest.New(t, srv,
		plugintest.WithSessionID("s-race"),
		plugintest.WithCapabilities(allImageCapabilities()...),
		plugintest.WithCapabilityHandler(pluginapi.CapClipboardWrite, func(_ context.Context, _ pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			return pluginapi.CapabilityResult{Data: json.RawMessage(`{"ok":true}`)}, nil
		}),
		plugintest.WithHostActionHandler(func(_ context.Context, _ uischema.HostAction) (json.RawMessage, error) {
			return json.RawMessage(`{"ok":true}`), nil
		}),
	)

	const surfID = "ext:com.plumeai.image:image-card:race"
	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: surfID,
		SlotID:    ToolCardSlotID,
		Kind:      pluginapi.UISlotToolCard,
		MountSeq:  1,
	}); err != nil {
		t.Fatalf("MountUI failed: %v", err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := 0; i < 2; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 4; j++ {
				if _, err := callImageActionRPC(t, h, surfID, "s-race", ActionRequest{
					Action:   ActionCopy,
					MediaRef: "media://s-race/pic.png",
				}); err != nil {
					errs <- err
					return
				}
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 4; j++ {
				if _, err := callImageActionRPC(t, h, surfID, "s-race", ActionRequest{
					Action:       ActionOpenTab,
					MediaRef:     "media://s-race/pic.png",
					GestureToken: "tok-race",
				}); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent image.action failed: %v", err)
	}
}

func isPluginErrCode(err error, want pluginapi.Code) bool {
	var perr *pluginapi.Error
	return errors.As(err, &perr) && perr.Code == want
}
