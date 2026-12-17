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

func TestPluginEndToEndCaptureAndSettingsFlow(t *testing.T) {
	var (
		mu              sync.Mutex
		regAccelerators []string
		clipText        []string
		clipImages      []string
		exports         []pluginsdk.FileExportRequest
		pins            []pluginsdk.ScreenPinOpenRequest
		overlayToasts   []pluginsdk.OverlayToastRequest
		hostActions     []uischema.HostAction
		publishedDocs   = map[string]uischema.Document{}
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
			return okCap(pluginsdk.FileExportResult{Path: "/Users/demo/Desktop/" + in.Filename, Size: 128})
		}),
		plugintest.WithHostActionHandler(func(_ context.Context, act uischema.HostAction) (json.RawMessage, error) {
			mu.Lock()
			defer mu.Unlock()
			hostActions = append(hostActions, act)
			if act.Kind == uischema.HostActionPickDirectory {
				return json.RawMessage(`{"path":"/Users/demo/Shots","cancelled":false}`), nil
			}
			return json.RawMessage(`{"ok":true}`), nil
		}),
	)

	// 1. 启动自动注册默认热键 Alt+A 并发布 composer_item 与 native_settings。
	waitUntil(t, 2*time.Second, "startup registration & publish", func() bool {
		for _, pub := range h.PublishedUIs() {
			if len(pub.Document) > 0 {
				if doc, derr := uischema.DecodeDocument(pub.Document); derr == nil {
					mu.Lock()
					publishedDocs[doc.ID] = doc
					mu.Unlock()
				}
			}
		}
		mu.Lock()
		defer mu.Unlock()
		return len(regAccelerators) > 0 && publishedDocs[ComposerSlotID].ID == ComposerSlotID && publishedDocs[SettingsSlotID].ID == SettingsSlotID
	})
	mu.Lock()
	if regAccelerators[0] != DefaultShortcut {
		t.Fatalf("startup shortcut = %q, want %q", regAccelerators[0], DefaultShortcut)
	}
	if publishedDocs[ComposerSlotID].Icon != "camera" || publishedDocs[ComposerSlotID].Disabled {
		t.Fatalf("unexpected initial composer_item: %+v", publishedDocs[ComposerSlotID])
	}
	mu.Unlock()

	// 2. 开启自动插入并选择保存目录。
	sendAction := func(actionID string, vals map[string]any, gesture string) {
		t.Helper()
		rawVals := make(map[string]json.RawMessage, len(vals))
		for k, v := range vals {
			b, _ := json.Marshal(v)
			rawVals[k] = b
		}
		evRaw, _ := json.Marshal(uischema.ActionEvent{
			DocumentID: SettingsSlotID, Slot: uischema.SlotNativeSettings,
			Revision: 1, ActionID: actionID, Values: rawVals, GestureToken: gesture,
		})
		if err := h.TriggerUIAction(pluginapi.UIActionRequest{
			SurfaceID: SettingsSlotID, SlotID: string(uischema.SlotNativeSettings),
			ActionID: actionID, Payload: evRaw,
		}); err != nil {
			t.Fatalf("TriggerUIAction(%s): %v", actionID, err)
		}
	}
	sendAction("insert_into_composer", map[string]any{"insert_into_composer": true}, "")
	sendAction("pick_save_dir", nil, "ui:1:1")
	waitUntil(t, 2*time.Second, "pick_save_dir persisted", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.cfg.SaveDir == "/Users/demo/Shots" && p.cfg.InsertIntoComposer
	})

	// 3. 全局热键触发 -> copy 分发至剪贴板 + 自动保存目录 + 自动插入输入框 + 桌面浮卡。
	if err := h.EmitShortcutTriggered(pluginapi.ShortcutTriggeredEvent{
		ID: ShortcutID, Accelerator: DefaultShortcut, GestureToken: "hk:1",
	}); err != nil {
		t.Fatalf("EmitShortcutTriggered: %v", err)
	}
	waitUntil(t, 2*time.Second, "copy delivery", func() bool {
		mu.Lock()
		defer mu.Unlock()
		// 因为 runCapture 在 ShowOverlayToast 返回后才释放 capturing 锁，须等锁释放再触发下一次热键。
		return len(clipImages) == 1 && len(exports) == 1 && len(overlayToasts) == 1 && !p.capturing.Load()
	})
	mu.Lock()
	if exports[0].Dir != "/Users/demo/Shots" {
		t.Fatalf("auto-save export dir = %q, want /Users/demo/Shots", exports[0].Dir)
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
	if err := h.EmitShortcutTriggered(pluginapi.ShortcutTriggeredEvent{ID: ShortcutID}); err != nil {
		t.Fatalf("EmitShortcutTriggered save: %v", err)
	}
	waitUntil(t, 2*time.Second, "save export", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(exports) == 2 && len(clipImages) == 2 && len(overlayToasts) == 2 && !p.capturing.Load()
	})

	mu.Lock()
	nextCapture = pluginsdk.ScreenCaptureResult{Action: "color", ColorHex: "#1A2B3C"}
	mu.Unlock()
	if err := h.EmitShortcutTriggered(pluginapi.ShortcutTriggeredEvent{ID: ShortcutID}); err != nil {
		t.Fatalf("EmitShortcutTriggered color: %v", err)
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
	if err := h.EmitShortcutTriggered(pluginapi.ShortcutTriggeredEvent{ID: ShortcutID}); err != nil {
		t.Fatalf("EmitShortcutTriggered pin: %v", err)
	}
	waitUntil(t, 2*time.Second, "pin open", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(pins) == 1 && pins[0].X == 12 && pins[0].Width == 400 && !p.capturing.Load()
	})

	// 5. 关闭输入框快捷按钮 -> composer_item 以 Disabled=true 隐藏态发布。
	sendAction("show_in_composer", map[string]any{"show_in_composer": false}, "")
	waitUntil(t, 2*time.Second, "composer_item hidden", func() bool {
		pubs := h.PublishedUIs()
		for i := len(pubs) - 1; i >= 0; i-- {
			if pubs[i].SurfaceID == ComposerSlotID {
				doc, derr := uischema.DecodeDocument(pubs[i].Document)
				return derr == nil && doc.Disabled
			}
		}
		return false
	})

	// 6. 切换至英文 locale -> 设置文档标题切换为 Screenshot。
	if err := h.EmitStateSync(pluginapi.StateSyncBody{
		Scope:    pluginapi.StateScopeLocale,
		Revision: 1,
		Data:     json.RawMessage(`{"locale":"en"}`),
	}); err != nil {
		t.Fatalf("EmitStateSync(locale=en): %v", err)
	}
	waitUntil(t, 2*time.Second, "english settings title", func() bool {
		pubs := h.PublishedUIs()
		for i := len(pubs) - 1; i >= 0; i-- {
			if pubs[i].SurfaceID == SettingsSlotID {
				doc, derr := uischema.DecodeDocument(pubs[i].Document)
				return derr == nil && doc.Title == "Screenshot"
			}
		}
		return false
	})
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
	if err := h.EmitShortcutTriggered(pluginapi.ShortcutTriggeredEvent{ID: ShortcutID}); err != nil {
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

func TestPluginHandshakeVersionMatchesManifestAndSlotInvokeSurvivesRPCCancel(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	manifest, err := pluginapi.ParseManifest(raw)
	if err != nil {
		t.Fatalf("parse manifest.json: %v", err)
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

	if _, err := h.CallUIRPC(pluginapi.UIRPCRequest{SurfaceID: ComposerSlotID, Method: "slot.invoke"}); err != nil {
		t.Fatalf("slot.invoke rpc failed: %v", err)
	}
	close(rpcReturned)

	select {
	case err := <-captureDone:
		if err != nil {
			t.Fatalf("slot.invoke capture context was cancelled after RPC return: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for slot.invoke interactive capture")
	}
}
