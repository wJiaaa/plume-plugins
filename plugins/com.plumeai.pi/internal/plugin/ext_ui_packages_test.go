package plugin

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/bridge"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/engine"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/host"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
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
	t.Fatalf("timed out after %v waiting for: %s", timeout, desc)
}

func TestNativeSettingsDocumentWithPackagesAndPendingConfirmValid(t *testing.T) {
	ver := "1.8.0"
	models := make([]pluginapi.EngineModel, 0, 20)
	for i := 0; i < 20; i++ {
		models = append(models, pluginapi.EngineModel{
			EngineID:         EngineID,
			ModelID:          fmt.Sprintf("anthropic/model-%d", i),
			Name:             fmt.Sprintf("Model %d", i),
			ContextWindow:    200000,
			SupportsThinking: true,
			ThinkingOptions:  engine.BuildThinkingOptions(true),
		})
	}
	pkgs := make([]engine.PiPackage, 0, 10)
	for i := 0; i < 9; i++ {
		pkgs = append(pkgs, engine.PiPackage{
			Source:       fmt.Sprintf("npm:@acme/pi-ext-%d", i),
			Scope:        "user",
			ResolvedPath: fmt.Sprintf("/home/.pi/agent/node_modules/@acme/pi-ext-%d", i),
		})
	}
	pkgs = append(pkgs, engine.PiPackage{
		Source:       "./.pi/local-ext",
		Scope:        "project",
		ResolvedPath: "/workspace/.pi/local-ext",
	})

	form := DraftFromSettings(protocol.DefaultPluginSettings())
	form.OverridePathErr = "invalid path"
	form.ExtraArgsErr = "invalid flag"
	form.FeedbackTone = uischema.ToneDanger
	form.FeedbackMessage = "validation error"

	snap := SettingsSnapshot{
		CLI:             engine.CLIInfo{Found: true, Path: "/usr/local/bin/pi", Version: &ver},
		PoolStatus:      host.Status{ActiveProcesses: 1},
		Settings:        protocol.DefaultPluginSettings(),
		Form:            form,
		Models:          models,
		ModelsError:     "temporary model error",
		RuntimeError:    "temporary runtime error",
		Packages:        pkgs,
		PackagesLoaded:  true,
		PackagesError:   "temporary pkg list warning",
		PkgSourceInput:  "npm:@acme/new-ext",
		PkgSourceErr:    "bad source",
		PkgFeedbackTone: uischema.ToneSuccess,
		PkgFeedbackMsg:  "installed ok",
		PendingPkgOp:    &PendingPackageOp{Kind: pendingPkgKindInstall, Source: "npm:@acme/new-ext"},
	}

	for _, locale := range []string{"zh-CN", "en-US"} {
		snap.Locale = locale
		doc := BuildNativeSettingsDocument(snap)
		if err := doc.Validate(); err != nil {
			t.Fatalf("locale %s doc.Validate failed: %v", locale, err)
		}
		raw, err := json.Marshal(doc)
		if err != nil {
			t.Fatalf("locale %s marshal failed: %v", locale, err)
		}
		decoded, err := uischema.DecodeDocument(raw)
		if err != nil {
			t.Fatalf("locale %s DecodeDocument failed: %v", locale, err)
		}
		if len(decoded.Nodes) == 0 {
			t.Fatalf("locale %s decoded document has no nodes", locale)
		}
	}
}

func TestExtensionStatusWidgetSessionScopedAndHookCleanup(t *testing.T) {
	fake := newPluginFakePiRuntime("npm:@acme/existing")
	fake.emitExtUI = true
	zero := time.Duration(0)
	p, err := New(Options{
		Spawn:              fake.Spawn,
		ResolveBinary:      fake.ResolveBinary,
		BridgeDir:          t.TempDir(),
		DisableIdleTimeout: true,
		ExtUIDebounce:      &zero,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer p.Shutdown("test_done")

	h := plugintest.New(t, p.Server())
	res, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID:  EngineID,
		SessionID: "sess-ext-1",
		Text:      "hello",
		CWD:       t.TempDir(),
	})
	if err != nil || res.StopReason != "done" {
		t.Fatalf("RunEngineTurn failed: res=%+v err=%v", res, err)
	}

	wantStatusSurf := SessionSurfaceID("sess-ext-1", ExtStatusSlotID)
	wantWidgetSurf := SessionSurfaceID("sess-ext-1", ExtWidgetSlotID)

	waitUntil(t, 2*time.Second, "session-scoped status and widget publishes", func() bool {
		var sawStatus, sawWidget bool
		for _, pub := range h.PublishedUIs() {
			if pub.SurfaceID == wantStatusSurf {
				sawStatus = true
			}
			if pub.SurfaceID == wantWidgetSurf {
				sawWidget = true
			}
		}
		return sawStatus && sawWidget
	})

	// 校验已发布文档可通过严格 uischema.DecodeDocument，且绝不泄露内部 __plume_bridge_ack 键。
	for _, pub := range h.PublishedUIs() {
		if pub.SurfaceID != wantStatusSurf && pub.SurfaceID != wantWidgetSurf {
			continue
		}
		doc, decErr := uischema.DecodeDocument(pub.Document)
		if decErr != nil {
			t.Fatalf("DecodeDocument(%s) failed: %v", pub.SurfaceID, decErr)
		}
		raw := string(pub.Document)
		if strings.Contains(raw, bridge.StatusAckKey) {
			t.Fatalf("internal bridge status key leaked into %s: %s", pub.SurfaceID, raw)
		}
		if pub.SurfaceID == wantStatusSurf && !strings.Contains(raw, "git-guard: clean") {
			t.Fatalf("expected git-guard status chip in %s, got %s", pub.SurfaceID, raw)
		}
		if pub.SurfaceID == wantWidgetSurf && (doc.Slot != uischema.SlotComposerAbove || !strings.Contains(raw, "researcher: done")) {
			t.Fatalf("expected subagents widget in %s, got %s", pub.SurfaceID, raw)
		}
	}

	// 触发 session.deleted 钩子后应立即发布 Disabled=true 文档清空两个槽位。
	if err := h.EmitHook(pluginapi.HookEvent{
		Name:      pluginapi.EventSessionDeleted,
		EventID:   "ev-del-1",
		SessionID: "sess-ext-1",
	}); err != nil {
		t.Fatalf("EmitHook(session.deleted): %v", err)
	}

	waitUntil(t, 2*time.Second, "disabled clear publish on session.deleted", func() bool {
		var clearedStatus, clearedWidget bool
		for _, pub := range h.PublishedUIs() {
			doc, err := uischema.DecodeDocument(pub.Document)
			if err != nil {
				continue
			}
			if pub.SurfaceID == wantStatusSurf && doc.Disabled && len(doc.Nodes) == 0 {
				clearedStatus = true
			}
			if pub.SurfaceID == wantWidgetSurf && doc.Disabled && len(doc.Nodes) == 0 {
				clearedWidget = true
			}
		}
		return clearedStatus && clearedWidget
	})

	// 另验证 session.closed 钩子（携带非空 SessionID）同样按 v2.12 规范清理该会话扩展槽位。
	res2, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID:  EngineID,
		SessionID: "sess-ext-2",
		Text:      "hello again",
		CWD:       t.TempDir(),
	})
	if err != nil || res2.StopReason != "done" {
		t.Fatalf("second RunEngineTurn failed: res=%+v err=%v", res2, err)
	}
	wantStatusSurf2 := SessionSurfaceID("sess-ext-2", ExtStatusSlotID)
	wantWidgetSurf2 := SessionSurfaceID("sess-ext-2", ExtWidgetSlotID)
	waitUntil(t, 2*time.Second, "second session status and widget publishes", func() bool {
		var sawStatus, sawWidget bool
		for _, pub := range h.PublishedUIs() {
			if pub.SurfaceID == wantStatusSurf2 {
				sawStatus = true
			}
			if pub.SurfaceID == wantWidgetSurf2 {
				sawWidget = true
			}
		}
		return sawStatus && sawWidget
	})
	if err := h.EmitHook(pluginapi.HookEvent{
		Name:      pluginapi.EventSessionClosed,
		EventID:   "ev-close-1",
		SessionID: "sess-ext-2",
	}); err != nil {
		t.Fatalf("EmitHook(session.closed): %v", err)
	}
	waitUntil(t, 2*time.Second, "disabled clear publish on session.closed", func() bool {
		var clearedStatus, clearedWidget bool
		for _, pub := range h.PublishedUIs() {
			doc, err := uischema.DecodeDocument(pub.Document)
			if err != nil {
				continue
			}
			if pub.SurfaceID == wantStatusSurf2 && doc.Disabled && len(doc.Nodes) == 0 {
				clearedStatus = true
			}
			if pub.SurfaceID == wantWidgetSurf2 && doc.Disabled && len(doc.Nodes) == 0 {
				clearedWidget = true
			}
		}
		return clearedStatus && clearedWidget
	})
}

func makeActionPayload(t *testing.T, actionID string, values map[string]any) json.RawMessage {
	t.Helper()
	if values == nil {
		values = map[string]any{}
	}
	raw, err := json.Marshal(map[string]any{
		"documentId": NativeSettingsID,
		"slot":       string(uischema.SlotNativeSettings),
		"revision":   1,
		"actionId":   actionID,
		"values":     values,
	})
	if err != nil {
		t.Fatalf("marshal action payload: %v", err)
	}
	return raw
}

func TestExtUIStateManagerLRUEvictionCapsQuota(t *testing.T) {
	fake := newPluginFakePiRuntime("npm:@acme/existing")
	zero := time.Duration(0)
	p, err := New(Options{
		Spawn:              fake.Spawn,
		ResolveBinary:      fake.ResolveBinary,
		BridgeDir:          t.TempDir(),
		DisableIdleTimeout: true,
		ExtUIDebounce:      &zero,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer p.Shutdown("test_done")

	h := plugintest.New(t, p.Server())
	if err := h.MountUI(pluginapi.UIMountRequest{
		Kind:      pluginapi.UISlotKind(uischema.SlotNativeSettings),
		SlotID:    NativeSettingsID,
		SurfaceID: NativeSettingsID,
	}); err != nil {
		t.Fatalf("MountUI: %v", err)
	}
	waitUntil(t, 2*time.Second, "initial settings probe finished", func() bool {
		return fake.countCmd("list") >= 1
	})

	for i := 1; i <= maxTrackedExtSessions+1; i++ {
		p.extUI.SetStatus(fmt.Sprintf("sess-%d", i), "mode", fmt.Sprintf("v%d", i))
	}

	evictedSurf := SessionSurfaceID("sess-1", ExtStatusSlotID)
	waitUntil(t, 2*time.Second, "oldest session sess-1 evicted with Disabled clear", func() bool {
		var cleared bool
		for _, pub := range h.PublishedUIs() {
			if pub.SurfaceID != evictedSurf {
				continue
			}
			doc, err := uischema.DecodeDocument(pub.Document)
			if err == nil && doc.Disabled && len(doc.Nodes) == 0 {
				cleared = true
			}
		}
		return cleared
	})
}

func TestSettingsPackagesTwoStepInstallRemoveAndUpdate(t *testing.T) {
	fake := newPluginFakePiRuntime("npm:@acme/existing")
	zero := time.Duration(0)
	p, err := New(Options{
		Spawn:              fake.Spawn,
		ResolveBinary:      fake.ResolveBinary,
		BridgeDir:          t.TempDir(),
		DisableIdleTimeout: true,
		ExtUIDebounce:      &zero,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer p.Shutdown("test_done")

	h := plugintest.New(t, p.Server())
	if err := h.MountUI(pluginapi.UIMountRequest{
		Kind:      pluginapi.UISlotKind(uischema.SlotNativeSettings),
		SlotID:    NativeSettingsID,
		SurfaceID: NativeSettingsID,
	}); err != nil {
		t.Fatalf("MountUI: %v", err)
	}

	waitUntil(t, 2*time.Second, "initial package list rendered in settings", func() bool {
		pubs := h.PublishedUIs()
		if len(pubs) == 0 {
			return false
		}
		return strings.Contains(string(pubs[len(pubs)-1].Document), "npm:@acme/existing")
	})

	// 1. 非法包来源不应进入待确认态，也不应触发 pi install。
	badInstall := makeActionPayload(t, ActionInstallPackage, map[string]any{ControlPackageSource: "--approve"})
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SlotID: NativeSettingsID, SurfaceID: NativeSettingsID, ActionID: ActionInstallPackage, Payload: badInstall,
	}); err != nil {
		t.Fatalf("TriggerUIAction(bad install): %v", err)
	}
	if fake.countCmd("install") != 0 {
		t.Fatalf("invalid package source must not spawn pi install")
	}

	// 2. 合法包来源点击「安装包」只进入二次确认态，仍不应触发 pi install。
	reqInstall := makeActionPayload(t, ActionInstallPackage, map[string]any{ControlPackageSource: "npm:@acme/new-ext"})
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SlotID: NativeSettingsID, SurfaceID: NativeSettingsID, ActionID: ActionInstallPackage, Payload: reqInstall,
	}); err != nil {
		t.Fatalf("TriggerUIAction(request install): %v", err)
	}
	if fake.countCmd("install") != 0 {
		t.Fatalf("install button must require two-step confirmation before spawning pi install")
	}
	waitUntil(t, 2*time.Second, "pending install confirm callout rendered", func() bool {
		pubs := h.PublishedUIs()
		return len(pubs) > 0 && strings.Contains(string(pubs[len(pubs)-1].Document), ActionConfirmPackageOp)
	})

	// 3. 点击「确认安装」真正执行 pi install、刷新列表并推送 provider.changed。
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SlotID: NativeSettingsID, SurfaceID: NativeSettingsID, ActionID: ActionConfirmPackageOp,
		Payload: makeActionPayload(t, ActionConfirmPackageOp, nil),
	}); err != nil {
		t.Fatalf("TriggerUIAction(confirm install): %v", err)
	}
	waitUntil(t, 2*time.Second, "install finished and new package listed", func() bool {
		if fake.countCmd("install") != 1 || p.isPkgOpRunning() {
			return false
		}
		pubs := h.PublishedUIs()
		return len(pubs) > 0 && strings.Contains(string(pubs[len(pubs)-1].Document), "npm:@acme/new-ext") &&
			!strings.Contains(string(pubs[len(pubs)-1].Document), ActionConfirmPackageOp)
	})
	if len(h.ProviderChanges()) == 0 {
		t.Fatal("expected provider.changed notification after package install")
	}

	// 4. 点击第一条包的移除按钮 -> 二次确认 -> 确认移除。
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SlotID: NativeSettingsID, SurfaceID: NativeSettingsID, ActionID: ActionRemovePackagePrefix + "0",
		Payload: makeActionPayload(t, ActionRemovePackagePrefix+"0", nil),
	}); err != nil {
		t.Fatalf("TriggerUIAction(request remove): %v", err)
	}
	if fake.countCmd("remove") != 0 {
		t.Fatal("remove button must require confirmation")
	}
	waitUntil(t, 2*time.Second, "pending remove confirm callout rendered", func() bool {
		pubs := h.PublishedUIs()
		return len(pubs) > 0 && strings.Contains(string(pubs[len(pubs)-1].Document), ActionConfirmPackageOp)
	})
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SlotID: NativeSettingsID, SurfaceID: NativeSettingsID, ActionID: ActionConfirmPackageOp,
		Payload: makeActionPayload(t, ActionConfirmPackageOp, nil),
	}); err != nil {
		t.Fatalf("TriggerUIAction(confirm remove): %v", err)
	}
	waitUntil(t, 2*time.Second, "remove finished", func() bool {
		return fake.countCmd("remove") == 1 && !p.isPkgOpRunning()
	})

	// 5. 点击「全部更新」。
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SlotID: NativeSettingsID, SurfaceID: NativeSettingsID, ActionID: ActionUpdatePackages,
		Payload: makeActionPayload(t, ActionUpdatePackages, nil),
	}); err != nil {
		t.Fatalf("TriggerUIAction(update): %v", err)
	}
	waitUntil(t, 2*time.Second, "update finished", func() bool {
		return fake.countCmd("update") == 1 && !p.isPkgOpRunning()
	})
}

func (p *Plugin) isPkgOpRunning() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pkgOpRunning
}
