package plugin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/bridge"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/engine"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/host"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/protocol"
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

type tier2FakePiStdio struct {
	mu          sync.Mutex
	nextProc    int
	handlers    map[string]func(pluginapi.ProcessStdioEvent)
	packages    []string
	spawnedCmds [][]string
	emitExtUI   bool
}

func newTier2FakePiStdio() *tier2FakePiStdio {
	return &tier2FakePiStdio{
		handlers: make(map[string]func(pluginapi.ProcessStdioEvent)),
		packages: []string{"npm:@acme/existing"},
	}
}

func (f *tier2FakePiStdio) Resolve(context.Context, pluginsdk.ProcessResolveRequest) (enginekit.ResolveResult, error) {
	return enginekit.ResolveResult{Found: true, Path: "/usr/local/bin/pi", Fingerprint: "fp-tier2"}, nil
}

func (f *tier2FakePiStdio) Spawn(_ context.Context, req pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
	f.mu.Lock()
	f.nextProc++
	pid := fmt.Sprintf("t2p-%d", f.nextProc)
	f.spawnedCmds = append(f.spawnedCmds, append([]string(nil), req.Args...))
	f.mu.Unlock()
	return pluginsdk.ProcessSpawnResult{ProcID: pid, PID: 5000 + f.nextProc, ResolvedCWD: req.CWD}, nil
}

func (f *tier2FakePiStdio) OnEvent(procID string, fn func(pluginapi.ProcessStdioEvent)) func() {
	f.mu.Lock()
	f.handlers[procID] = fn
	var args []string
	if len(f.spawnedCmds) > 0 {
		args = f.spawnedCmds[len(f.spawnedCmds)-1]
	}
	f.mu.Unlock()

	if len(args) > 0 {
		switch args[0] {
		case "--version":
			go func() {
				f.emitStdout(procID, "1.8.0\n")
				f.emit(pluginapi.ProcessStdioEvent{ProcID: procID, Kind: "exit", ExitCode: 0})
			}()
		case "list":
			go func() {
				f.mu.Lock()
				listCopy := append([]string(nil), f.packages...)
				f.mu.Unlock()
				var sb strings.Builder
				sb.WriteString("User packages:\n")
				if len(listCopy) == 0 {
					sb.WriteString("  None\n")
				} else {
					for _, src := range listCopy {
						sb.WriteString("  " + src + "\n")
						sb.WriteString("    /home/.pi/agent/packages/" + src + "\n")
					}
				}
				f.emitStdout(procID, sb.String())
				f.emit(pluginapi.ProcessStdioEvent{ProcID: procID, Kind: "exit", ExitCode: 0})
			}()
		case "install":
			go func() {
				if len(args) >= 2 {
					f.mu.Lock()
					f.packages = append(f.packages, args[1])
					f.mu.Unlock()
				}
				f.emitStdout(procID, "Installed\n")
				f.emit(pluginapi.ProcessStdioEvent{ProcID: procID, Kind: "exit", ExitCode: 0})
			}()
		case "remove":
			go func() {
				if len(args) >= 2 {
					f.mu.Lock()
					filtered := f.packages[:0]
					for _, src := range f.packages {
						if src != args[1] {
							filtered = append(filtered, src)
						}
					}
					f.packages = filtered
					f.mu.Unlock()
				}
				f.emitStdout(procID, "Removed\n")
				f.emit(pluginapi.ProcessStdioEvent{ProcID: procID, Kind: "exit", ExitCode: 0})
			}()
		case "update":
			go func() {
				f.emitStdout(procID, "Updated all\n")
				f.emit(pluginapi.ProcessStdioEvent{ProcID: procID, Kind: "exit", ExitCode: 0})
			}()
		}
	}

	return func() {
		f.mu.Lock()
		delete(f.handlers, procID)
		f.mu.Unlock()
	}
}

func (f *tier2FakePiStdio) Write(_ context.Context, procID string, data []byte) (pluginsdk.ProcessWriteResult, error) {
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var msg map[string]any
		if json.Unmarshal([]byte(line), &msg) != nil {
			continue
		}
		go f.replyRPC(procID, msg)
	}
	return pluginsdk.ProcessWriteResult{BytesWritten: len(data)}, nil
}
func (f *tier2FakePiStdio) CloseStdin(context.Context, string) error { return nil }
func (f *tier2FakePiStdio) Kill(_ context.Context, procID string, _ bool) (pluginsdk.ProcessKillResult, error) {
	f.emit(pluginapi.ProcessStdioEvent{ProcID: procID, Kind: "exit", ExitCode: 0})
	return pluginsdk.ProcessKillResult{OK: true, Exited: true}, nil
}
func (f *tier2FakePiStdio) emit(ev pluginapi.ProcessStdioEvent) {
	f.mu.Lock()
	h := f.handlers[ev.ProcID]
	f.mu.Unlock()
	if h != nil {
		h(ev)
	}
}
func (f *tier2FakePiStdio) emitStdout(procID, s string) {
	f.emit(pluginapi.ProcessStdioEvent{
		ProcID:     procID,
		Kind:       "stdout",
		DataBase64: base64.StdEncoding.EncodeToString([]byte(s)),
	})
}
func (f *tier2FakePiStdio) sendJSON(procID string, v any) {
	raw, _ := json.Marshal(v)
	f.emitStdout(procID, string(raw)+"\n")
}

func (f *tier2FakePiStdio) replyRPC(procID string, msg map[string]any) {
	typ, _ := msg["type"].(string)
	id, _ := msg["id"].(string)
	okResp := func(data any) {
		f.sendJSON(procID, map[string]any{"id": id, "type": "response", "command": typ, "success": true, "data": data})
	}
	switch typ {
	case protocol.CmdGetState:
		okResp(map[string]any{"sessionId": "pi-s1", "sessionFile": "/tmp/pi-s1.jsonl"})
	case protocol.CmdSetModel, protocol.CmdSetThinkingLevel:
		okResp(map[string]any{})
	case protocol.CmdGetSessionStats:
		okResp(map[string]any{})
	case protocol.CmdGetForkMessages:
		okResp(map[string]any{"messages": []any{}})
	case protocol.CmdPrompt:
		text, _ := msg["message"].(string)
		if strings.HasPrefix(text, "/__plume_sync ") {
			rawJSON, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(strings.TrimPrefix(text, "/__plume_sync ")))
			var sp bridge.SyncPayload
			_ = json.Unmarshal(rawJSON, &sp)
			ack, _ := json.Marshal(bridge.Ack{Op: "sync", ReqID: sp.ReqID, OK: true, MCPSupported: true})
			f.sendJSON(procID, map[string]any{
				"type": "extension_ui_request", "id": "ack-1", "method": "setStatus",
				"statusKey": bridge.StatusAckKey, "statusText": string(ack),
			})
			okResp(map[string]any{"disposition": "handled"})
			return
		}
		okResp(map[string]any{"disposition": "started"})
		f.sendJSON(procID, map[string]any{"type": "turn_start"})
		if f.emitExtUI {
			f.sendJSON(procID, map[string]any{
				"type": "extension_ui_request", "id": "st-user", "method": "setStatus",
				"statusKey": "git-guard", "statusText": "clean",
			})
			f.sendJSON(procID, map[string]any{
				"type": "extension_ui_request", "id": "wd-user", "method": "setWidget",
				"widgetKey": "subagents", "widgetLines": []string{"researcher: done", "reviewer: idle"},
				"widgetPlacement": "aboveEditor",
			})
		}
		f.sendJSON(procID, map[string]any{"type": "message_start", "message": map[string]any{"role": "assistant"}})
		f.sendJSON(procID, map[string]any{"type": "message_update", "assistantMessageEvent": map[string]any{"type": "text_delta", "contentIndex": 0, "delta": "ok"}})
		f.sendJSON(procID, map[string]any{"type": "message_end", "message": map[string]any{"role": "assistant"}})
		f.sendJSON(procID, map[string]any{"type": "agent_settled", "aborted": false})
	}
}

func (f *tier2FakePiStdio) countCmd(subcmd string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, args := range f.spawnedCmds {
		if len(args) > 0 && args[0] == subcmd {
			n++
		}
	}
	return n
}

func TestExtensionStatusWidgetSessionScopedAndHookCleanup(t *testing.T) {
	fake := newTier2FakePiStdio()
	fake.emitExtUI = true
	zero := time.Duration(0)
	p, err := New(Options{
		ProcessStdio:       fake,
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
	fake := newTier2FakePiStdio()
	zero := time.Duration(0)
	p, err := New(Options{
		ProcessStdio:       fake,
		BridgeDir:          t.TempDir(),
		DisableIdleTimeout: true,
		ExtUIDebounce:      &zero,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer p.Shutdown("test_done")

	h := plugintest.New(t, p.Server())
	// 挂载一下以绑定 Host，并等后台初始化完成避免关闭时打印多余警告。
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
	fake := newTier2FakePiStdio()
	zero := time.Duration(0)
	p, err := New(Options{
		ProcessStdio:       fake,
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

	// 挂载后应自动探测 CLI 并加载初始包列表。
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
		if fake.countCmd("install") != 1 {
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
