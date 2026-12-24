package screenshot

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func okCap(v any) (pluginapi.CapabilityResult, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return pluginapi.CapabilityResult{}, err
	}
	return pluginapi.CapabilityResult{Data: raw}, nil
}

func invokeShortcutCallback(h *plugintest.Harness, eventID string, ev pluginapi.ShortcutTriggeredEvent) error {
	raw, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	return h.InvokeHostCallback(context.Background(), pluginapi.HostCallbackRequest{
		Name:    pluginapi.CallbackShortcutTriggered,
		EventID: eventID,
		Payload: raw,
	})
}

func TestSettingsNormalizationAndFormatting(t *testing.T) {
	t.Parallel()

	if got := NormalizeShortcut("  option + shift + a "); got != "Alt+Shift+A" {
		t.Fatalf("NormalizeShortcut = %q, want Alt+Shift+A", got)
	}
	if got := FormatShortcutLabel("Alt+A", "darwin"); got != "⌥ A" {
		t.Fatalf("darwin Alt+A = %q, want ⌥ A", got)
	}
	if got := FormatShortcutLabel("CmdOrCtrl+Shift+A", "windows"); got != "Ctrl+Shift+A" {
		t.Fatalf("windows CmdOrCtrl+Shift+A = %q, want Ctrl+Shift+A", got)
	}
	fixed := time.Date(2026, 12, 7, 15, 4, 5, 0, time.UTC)
	if got := BuildExportFilename(fixed); got != "Plume-Screenshot-20261207-150405.png" {
		t.Fatalf("BuildExportFilename = %q", got)
	}
}

func TestPluginEndToEndCaptureAndTSXSettingsRPCFlow(t *testing.T) {
	var (
		mu              sync.Mutex
		regAccelerators []string
		clipText        []string
		clipImages      []string
		exports         []pluginsdk.FileExportRequest
		pins            []pluginsdk.ScreenPinOpenRequest
		overlayToasts   []pluginsdk.OverlayToastRequest
		hostActions     []uischema.HostAction
		permGranted     = true
		nextCapture     = pluginsdk.ScreenCaptureResult{
			Action:       "copy",
			MediaRef:     "media://_screencap/shot1.png",
			Width:        320,
			Height:       200,
			Bounds:       &pluginsdk.ScreenRect{X: 100, Y: 80, W: 320, H: 200},
			GestureToken: "cap:1",
		}
	)

	p, err := New(Options{
		GOOS:  "darwin",
		NowFn: func() time.Time { return time.Date(2026, 12, 7, 10, 20, 30, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("New plugin: %v", err)
	}

	h := plugintest.New(t, p.Server(),
		plugintest.WithAllCapabilities(),
		plugintest.WithCapabilityHandler(pluginapi.CapGlobalShortcut, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			mu.Lock()
			defer mu.Unlock()
			switch req.Action {
			case "register":
				var in pluginsdk.ShortcutRegisterRequest
				_ = json.Unmarshal(req.Payload, &in)
				regAccelerators = append(regAccelerators, in.Accelerator)
				return okCap(pluginsdk.ShortcutStatusResult{Registered: true, Accelerator: in.Accelerator})
			case "unregister":
				regAccelerators = append(regAccelerators, "")
				return okCap(map[string]any{"ok": true})
			default:
				return okCap(pluginsdk.ShortcutStatusResult{Registered: true})
			}
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapScreenCapture, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			mu.Lock()
			defer mu.Unlock()
			switch req.Action {
			case "permission_check":
				return okCap(pluginsdk.ScreenPermissionResult{Granted: permGranted, Platform: "darwin"})
			case "permission_guide":
				permGranted = true
				return okCap(pluginsdk.ScreenPermissionResult{Granted: true, Platform: "darwin"})
			case "interactive":
				return okCap(nextCapture)
			case "toast":
				var in pluginsdk.OverlayToastRequest
				_ = json.Unmarshal(req.Payload, &in)
				overlayToasts = append(overlayToasts, in)
				return okCap(map[string]any{"ok": true})
			default:
				return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeUnsupported, req.Action)
			}
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapScreenPin, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			mu.Lock()
			defer mu.Unlock()
			var in pluginsdk.ScreenPinOpenRequest
			_ = json.Unmarshal(req.Payload, &in)
			pins = append(pins, in)
			return okCap(pluginsdk.ScreenPinOpenResult{PinID: "pin-1"})
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapClipboardWrite, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			mu.Lock()
			defer mu.Unlock()
			var in map[string]string
			_ = json.Unmarshal(req.Payload, &in)
			if req.Action == "text" {
				clipText = append(clipText, in["text"])
			} else if req.Action == "image" {
				clipImages = append(clipImages, in["mediaRef"])
			}
			return okCap(map[string]any{"ok": true})
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapFilesExport, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			mu.Lock()
			defer mu.Unlock()
			var in pluginsdk.FileExportRequest
			_ = json.Unmarshal(req.Payload, &in)
			exports = append(exports, in)
			return okCap(pluginsdk.FileExportResult{Path: "/tmp/plume-demo-desktop/" + in.Filename, Size: 128})
		}),
		plugintest.WithHostActionHandler(func(_ context.Context, act uischema.HostAction) (json.RawMessage, error) {
			mu.Lock()
			defer mu.Unlock()
			hostActions = append(hostActions, act)
			return json.RawMessage(`{"ok":true}`), nil
		}),
	)

	// 1. 启动自动注册默认热键 Alt+A 并仅发布 composer_item（不再发布旧声明式 native_settings）。
	waitUntil(t, 2*time.Second, "startup registration & composer publish", func() bool {
		hasComposer := false
		for _, pub := range h.PublishedUIs() {
			if len(pub.Document) > 0 {
				if doc, derr := uischema.DecodeDocument(pub.Document); derr == nil {
					if doc.Slot == uischema.SlotNativeSettings {
						t.Errorf("迁移为 TSX 后不应再发布声明式 native_settings 文档")
					}
					if doc.ID == ComposerSlotID {
						hasComposer = true
					}
				}
			}
		}
		mu.Lock()
		defer mu.Unlock()
		return len(regAccelerators) > 0 && hasComposer
	})
	mu.Lock()
	if regAccelerators[0] != DefaultShortcut {
		t.Fatalf("startup shortcut = %q, want %q", regAccelerators[0], DefaultShortcut)
	}
	mu.Unlock()

	// 2. 挂载 TSX 设置表面并经 screenshot.state / screenshot.update RPC 读写配置，同时推送 screenshot.updated 事件。
	const tsxSurfaceID = "ext:com.plumeai.screenshot:settings"
	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: tsxSurfaceID,
		SlotID:    SettingsSlotID,
		Kind:      pluginapi.UISlotSettings,
		MountSeq:  7,
	}); err != nil {
		t.Fatalf("MountUI(settings): %v", err)
	}
	stateResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: tsxSurfaceID,
		Method:    "screenshot.state",
	})
	if err != nil {
		t.Fatalf("screenshot.state failed: %v", err)
	}
	var snap stateSnapshot
	if err := json.Unmarshal(stateResp.Result, &snap); err != nil {
		t.Fatalf("unmarshal screenshot.state: %v", err)
	}
	if !snap.Settings.Enabled || snap.Settings.ActiveShortcut != DefaultShortcut || !snap.Permission.Granted {
		t.Fatalf("unexpected initial snapshot: %+v", snap)
	}

	updResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: tsxSurfaceID,
		Method:    "screenshot.update",
		Args:      json.RawMessage(`{"insertIntoComposer":true,"saveDir":"/tmp/plume-demo-shots"}`),
	})
	if err != nil {
		t.Fatalf("screenshot.update failed: %v", err)
	}
	if err := json.Unmarshal(updResp.Result, &snap); err != nil {
		t.Fatalf("unmarshal screenshot.update: %v", err)
	}
	if !snap.Settings.InsertIntoComposer || snap.Settings.SaveDir != "/tmp/plume-demo-shots" || !snap.Settings.AutoSave {
		t.Fatalf("unexpected updated snapshot: %+v", snap)
	}
	waitUntil(t, 2*time.Second, "screenshot.updated event pushed to mounted TSX surface", func() bool {
		for _, pub := range h.PublishedUIs() {
			if pub.SurfaceID == tsxSurfaceID && pub.Event == uiEventUpdated && pub.MountSeq == 7 {
				return true
			}
		}
		return false
	})

	// 3. 全局热键触发 -> copy 分发至剪贴板 + 自动保存目录 + 自动插入输入框 + 桌面浮卡。
	if err := invokeShortcutCallback(h, "cb-hk-copy", pluginapi.ShortcutTriggeredEvent{
		ID: ShortcutID, Accelerator: DefaultShortcut, GestureToken: "hk:1",
	}); err != nil {
		t.Fatalf("InvokeHostCallback(shortcut.triggered): %v", err)
	}
	waitUntil(t, 2*time.Second, "copy delivery", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(clipImages) == 1 && len(exports) == 1 && len(overlayToasts) == 1 && !p.capturing.Load()
	})
	mu.Lock()
	if exports[0].Dir != "/tmp/plume-demo-shots" {
		t.Fatalf("auto-save export dir = %q, want /tmp/plume-demo-shots", exports[0].Dir)
	}
	foundDraft := false
	for _, ha := range hostActions {
		if ha.Kind == uischema.HostActionDraftInSession {
			foundDraft = true
		}
	}
	mu.Unlock()
	if !foundDraft {
		t.Fatalf("expected HostActionDraftInSession when InsertIntoComposer is enabled")
	}

	// 4. 测试保存、取色与钉图动作分发。
	mu.Lock()
	nextCapture = pluginsdk.ScreenCaptureResult{Action: "save", MediaRef: "media://_screencap/dl.png"}
	mu.Unlock()
	if err := invokeShortcutCallback(h, "cb-hk-save", pluginapi.ShortcutTriggeredEvent{ID: ShortcutID}); err != nil {
		t.Fatalf("InvokeHostCallback(shortcut.triggered save): %v", err)
	}
	waitUntil(t, 2*time.Second, "save export", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(exports) == 2 && len(clipImages) == 2 && len(overlayToasts) == 2 && !p.capturing.Load()
	})

	mu.Lock()
	nextCapture = pluginsdk.ScreenCaptureResult{Action: "color", ColorHex: "#1A2B3C"}
	mu.Unlock()
	if err := invokeShortcutCallback(h, "cb-hk-color", pluginapi.ShortcutTriggeredEvent{ID: ShortcutID}); err != nil {
		t.Fatalf("InvokeHostCallback(shortcut.triggered color): %v", err)
	}
	waitUntil(t, 2*time.Second, "color clipboard", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(clipText) == 1 && clipText[0] == "#1A2B3C" && len(overlayToasts) == 3 && !p.capturing.Load()
	})

	mu.Lock()
	nextCapture = pluginsdk.ScreenCaptureResult{
		Action: "pin", MediaRef: "media://_screencap/pin.png",
		Bounds: &pluginsdk.ScreenRect{X: 12, Y: 34, W: 400, H: 300},
	}
	mu.Unlock()
	if err := invokeShortcutCallback(h, "cb-hk-pin", pluginapi.ShortcutTriggeredEvent{ID: ShortcutID}); err != nil {
		t.Fatalf("InvokeHostCallback(shortcut.triggered pin): %v", err)
	}
	waitUntil(t, 2*time.Second, "pin open", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(pins) == 1 && pins[0].X == 12 && pins[0].Width == 400 && !p.capturing.Load()
	})

	// 5. 经 RPC 关闭输入框快捷按钮 -> composer_item 以 Disabled=true 隐藏态发布。
	if _, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: tsxSurfaceID,
		Method:    "screenshot.update",
		Args:      json.RawMessage(`{"showInComposer":false}`),
	}); err != nil {
		t.Fatalf("screenshot.update showInComposer: %v", err)
	}
	waitUntil(t, 2*time.Second, "composer_item hidden", func() bool {
		pubs := h.PublishedUIs()
		for i := len(pubs) - 1; i >= 0; i-- {
			if pubs[i].SurfaceID == ComposerSlotID && len(pubs[i].Document) > 0 {
				doc, derr := uischema.DecodeDocument(pubs[i].Document)
				return derr == nil && doc.Disabled
			}
		}
		return false
	})

	// 6. 恢复默认与卸载表面清理。
	if _, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: tsxSurfaceID,
		Method:    "screenshot.reset",
	}); err != nil {
		t.Fatalf("screenshot.reset failed: %v", err)
	}
	if err := h.UnmountUI(pluginapi.UIUnmountBody{SurfaceID: tsxSurfaceID}); err != nil {
		t.Fatalf("UnmountUI failed: %v", err)
	}
	p.mu.Lock()
	remaining := len(p.mountedSurfaces)
	p.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("UnmountUI 应清理已挂载表面，剩余 %d", remaining)
	}
}

func TestShortcutConflictDedupAndPermissionDeniedGuide(t *testing.T) {
	var (
		mu           sync.Mutex
		guideCalls   int
		captureCalls int
		notifyCount  int
	)
	p, err := New(Options{GOOS: "darwin"})
	if err != nil {
		t.Fatal(err)
	}
	h := plugintest.New(t, p.Server(),
		plugintest.WithAllCapabilities(),
		plugintest.WithCapabilityHandler(pluginapi.CapGlobalShortcut, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			return okCap(pluginsdk.ShortcutStatusResult{
				Registered: false, Conflict: true, Accelerator: DefaultShortcut, Message: "hotkey already registered",
			})
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapScreenCapture, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			mu.Lock()
			defer mu.Unlock()
			switch req.Action {
			case "permission_check":
				return okCap(pluginsdk.ScreenPermissionResult{Granted: false, Platform: "darwin", GuideText: "open system settings"})
			case "permission_guide":
				guideCalls++
				return okCap(pluginsdk.ScreenPermissionResult{Granted: false, Platform: "darwin"})
			case "interactive":
				captureCalls++
				return okCap(pluginsdk.ScreenCaptureResult{Action: "cancel"})
			default:
				return okCap(map[string]any{"ok": true})
			}
		}),
		plugintest.WithHostActionHandler(func(_ context.Context, act uischema.HostAction) (json.RawMessage, error) {
			if act.Kind == uischema.HostActionNotify {
				mu.Lock()
				notifyCount++
				mu.Unlock()
			}
			return json.RawMessage(`{"ok":true}`), nil
		}),
	)

	// 首次启动冲突应触发 1 次通知并持久化 ConflictNotified=true。
	waitUntil(t, 2*time.Second, "first conflict toast", func() bool {
		mu.Lock()
		n := notifyCount
		mu.Unlock()
		p.mu.Lock()
		notified := p.cfg.ConflictNotified
		p.mu.Unlock()
		return n >= 1 && notified
	})

	// 无录屏权限时触发截屏应调用 permission_guide 而非启动 interactive。
	if err := invokeShortcutCallback(h, "cb-hk-denied", pluginapi.ShortcutTriggeredEvent{ID: ShortcutID}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 2*time.Second, "permission guide invoked", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return guideCalls == 1
	})
	mu.Lock()
	if captureCalls != 0 {
		t.Fatalf("interactive capture must not run without screen recording permission, got %d", captureCalls)
	}
	mu.Unlock()
}

func TestPluginManifestTSXSlotAndRPCCaptureSurvivesCancel(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	manifest, err := pluginapi.ParseManifest(raw)
	if err != nil {
		t.Fatalf("parse manifest.json: %v", err)
	}

	foundTSXSettings := false
	for _, slot := range manifest.UISlots {
		if slot.Kind == pluginapi.UISlotNativeSettings {
			t.Fatal("manifest.json 不应再声明已清退的 native_settings 槽位")
		}
		if slot.Kind == pluginapi.UISlotSettings && slot.Presentation == pluginapi.PresentationTSX && slot.Entry == "ui/ScreenshotSettings.tsx" {
			foundTSXSettings = true
		}
	}
	if !foundTSXSettings {
		t.Fatalf("manifest.json 应声明 presentation=tsx 的 settings 槽位，got=%+v", manifest.UISlots)
	}

	rpcReturned := make(chan struct{})
	captureDone := make(chan error, 1)
	p, err := New(Options{GOOS: "darwin"})
	if err != nil {
		t.Fatalf("New plugin: %v", err)
	}
	h := plugintest.New(t, p.Server(),
		plugintest.WithAllCapabilities(),
		plugintest.WithCapabilityHandler(pluginapi.CapGlobalShortcut, func(_ context.Context, _ pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			return okCap(pluginsdk.ShortcutStatusResult{Registered: true, Accelerator: DefaultShortcut})
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapScreenCapture, func(ctx context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			switch req.Action {
			case "permission_check":
				return okCap(pluginsdk.ScreenPermissionResult{Granted: true, Platform: "darwin"})
			case "interactive":
				<-rpcReturned
				select {
				case <-ctx.Done():
					captureDone <- ctx.Err()
					return pluginapi.CapabilityResult{}, ctx.Err()
				case <-time.After(30 * time.Millisecond):
					captureDone <- nil
					return okCap(pluginsdk.ScreenCaptureResult{Action: "cancel"})
				}
			default:
				return okCap(map[string]any{"ok": true})
			}
		}),
	)

	if got := h.Hello().PluginVersion; got != manifest.Version {
		t.Fatalf("Hello.PluginVersion = %q, want manifest.json version %q", got, manifest.Version)
	}

	if _, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "ext:com.plumeai.screenshot:settings",
		Method:    "screenshot.trigger",
		Args:      json.RawMessage(`{"gestureToken":"tok-1"}`),
	}); err != nil {
		t.Fatalf("screenshot.trigger rpc failed: %v", err)
	}
	close(rpcReturned)

	select {
	case err := <-captureDone:
		if err != nil {
			t.Fatalf("screenshot.trigger capture context was cancelled after RPC return: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for screenshot.trigger interactive capture")
	}
}
