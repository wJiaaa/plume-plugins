package plugin

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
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
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func TestManifestMatchesCompiledIdentityAndCapabilities(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	m, err := pluginapi.ParseManifest(raw)
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if m.ID != PluginID || m.Version != PluginVersion {
		t.Fatalf("identity mismatch: manifest=(%s,%s) code=(%s,%s)", m.ID, m.Version, PluginID, PluginVersion)
	}
	wantAPI := pluginapi.VersionRange{Major: 2, MinMinor: 3, MaxMinor: 3}
	if m.API != wantAPI {
		t.Fatalf("api range mismatch: manifest=%+v want=%+v", m.API, wantAPI)
	}
	if m.Execution != pluginapi.ExecutionDirect {
		t.Fatalf("expected execution=%q, got %q", pluginapi.ExecutionDirect, m.Execution)
	}
	for _, capDecl := range m.Capabilities {
		if capDecl.Name == "process.stdio" {
			t.Fatal("v2.3 direct execution plugin must not declare process.stdio capability")
		}
	}
	if len(m.Engines) != 1 || m.Engines[0].ID != EngineID {
		t.Fatalf("unexpected engines declaration: %+v", m.Engines)
	}
	caps := m.Engines[0].Capabilities
	if !caps.Compact || !caps.AutoTitle || !caps.OneshotText || !caps.Revert || !caps.Fork || !caps.Steer || !caps.MCPBridge || !caps.CWDCommands {
		t.Fatalf("expected full Pi v2.3 capabilities declared, got %+v", caps)
	}
	if caps.ApprovalGranularity != pluginapi.EngineApprovalStep {
		t.Fatalf("expected step approval granularity, got %q", caps.ApprovalGranularity)
	}
}

func TestNativeSettingsDocumentValidInChineseAndEnglish(t *testing.T) {
	ver := "1.8.0"
	snap := SettingsSnapshot{
		CLI: engine.CLIInfo{Found: true, Path: "/usr/local/bin/pi", Version: &ver},
		PoolStatus: host.Status{
			ActiveProcesses: 2,
			BridgePath:      "/tmp/plume-pi-bridge.mjs",
		},
		ActiveTurns: 1,
		Settings:    protocol.DefaultPluginSettings(),
		Form:        DraftFromSettings(protocol.DefaultPluginSettings()),
		Models: []pluginapi.EngineModel{
			{
				EngineID:         EngineID,
				ModelID:          "anthropic/claude-sonnet-4-5",
				Name:             "Claude Sonnet 4.5 (anthropic)",
				ContextWindow:    200000,
				SupportsThinking: true,
				ThinkingOptions:  engine.BuildThinkingOptions(true),
			},
		},
	}

	for _, locale := range []string{"zh-CN", "en-US"} {
		snap.Locale = locale
		doc := BuildNativeSettingsDocument(snap)
		if err := doc.Validate(); err != nil {
			t.Fatalf("BuildNativeSettingsDocument(%s) invalid: %v", locale, err)
		}
		rawDoc, err := json.Marshal(doc)
		if err != nil {
			t.Fatalf("marshal doc(%s): %v", locale, err)
		}
		if _, err := uischema.DecodeDocument(rawDoc); err != nil {
			t.Fatalf("DecodeDocument(%s) failed: %v", locale, err)
		}
		if doc.ID != NativeSettingsID || doc.Icon != "terminal" {
			t.Fatalf("unexpected doc metadata: id=%q icon=%q", doc.ID, doc.Icon)
		}
		docStr := string(rawDoc)
		if strings.Contains(docStr, "sandbox_mode") || strings.Contains(docStr, "enable_bridge") {
			t.Fatalf("v2.3 settings document must not expose sandbox_mode or enable_bridge: %s", docStr)
		}
		if !strings.Contains(docStr, ControlProjectTrust) || !strings.Contains(docStr, ControlLoadUserExtensions) {
			t.Fatalf("settings document must keep project_trust and load_user_extensions: %s", docStr)
		}
	}

	// 桥接加载失败时诊断项应显式提示回合已阻断而非降级纯 RPC。
	snap.Locale = "en-US"
	snap.PoolStatus.BridgeError = "disk full"
	errDoc, _ := json.Marshal(BuildNativeSettingsDocument(snap))
	if !strings.Contains(string(errDoc), "turns blocked") {
		t.Fatalf("expected fail-closed bridge error text, got: %s", string(errDoc))
	}
}

type fakePipeProc struct {
	pid         int
	resolvedCWD string
	stdinR      *io.PipeReader
	stdinW      *io.PipeWriter
	stdoutR     *io.PipeReader
	stdoutW     *io.PipeWriter
	stderrR     *io.PipeReader
	stderrW     *io.PipeWriter

	outMu    sync.Mutex
	exitOnce sync.Once
	exitDone chan struct{}
	exitErr  error
}

var _ enginekit.Process = (*fakePipeProc)(nil)

func newFakePipeProc(pid int, cwd string, onLine func(proc *fakePipeProc, line string)) *fakePipeProc {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	p := &fakePipeProc{
		pid:         pid,
		resolvedCWD: cwd,
		stdinR:      inR,
		stdinW:      inW,
		stdoutR:     outR,
		stdoutW:     outW,
		stderrR:     errR,
		stderrW:     errW,
		exitDone:    make(chan struct{}),
	}
	go func() {
		sc := bufio.NewScanner(inR)
		sc.Buffer(make([]byte, 4096), 1024*1024)
		for sc.Scan() {
			if onLine != nil {
				onLine(p, sc.Text())
			}
		}
	}()
	return p
}

func (p *fakePipeProc) Stdin() io.WriteCloser { return p.stdinW }
func (p *fakePipeProc) Stdout() io.ReadCloser { return p.stdoutR }
func (p *fakePipeProc) Stderr() io.ReadCloser { return p.stderrR }
func (p *fakePipeProc) PID() int              { return p.pid }
func (p *fakePipeProc) ResolvedCWD() string   { return p.resolvedCWD }
func (p *fakePipeProc) TempDir() string       { return "" }
func (p *fakePipeProc) CloseStdin() error     { return p.stdinW.Close() }
func (p *fakePipeProc) Wait() error           { <-p.exitDone; return p.exitErr }
func (p *fakePipeProc) Terminate(time.Duration) error {
	p.finish(nil)
	return nil
}
func (p *fakePipeProc) Kill() error {
	p.finish(nil)
	return nil
}

func (p *fakePipeProc) writeStdout(s string) {
	p.outMu.Lock()
	defer p.outMu.Unlock()
	_, _ = p.stdoutW.Write([]byte(s))
}

func (p *fakePipeProc) sendJSON(v any) {
	raw, _ := json.Marshal(v)
	p.writeStdout(string(raw) + "\n")
}

func (p *fakePipeProc) finish(err error) {
	p.exitOnce.Do(func() {
		p.exitErr = err
		_ = p.stdoutW.Close()
		_ = p.stderrW.Close()
		_ = p.stdinW.Close()
		_ = p.stdinR.Close()
		close(p.exitDone)
	})
}

type pluginFakePiRuntime struct {
	mu          sync.Mutex
	nextProc    int
	packages    []string
	spawnedCmds [][]string
	emitExtUI   bool
}

func newPluginFakePiRuntime(initialPackages ...string) *pluginFakePiRuntime {
	return &pluginFakePiRuntime{
		packages: append([]string(nil), initialPackages...),
	}
}

func (f *pluginFakePiRuntime) ResolveBinary(context.Context, enginekit.ResolveBinarySpec) (enginekit.ResolveResult, error) {
	return enginekit.ResolveResult{Found: true, Path: "/usr/local/bin/pi", Fingerprint: "fp-harness"}, nil
}

func (f *pluginFakePiRuntime) Spawn(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
	f.mu.Lock()
	f.nextProc++
	pid := 3000 + f.nextProc
	argsCopy := append([]string(nil), spec.Args...)
	f.spawnedCmds = append(f.spawnedCmds, argsCopy)
	f.mu.Unlock()

	proc := newFakePipeProc(pid, spec.CWD, func(p *fakePipeProc, line string) {
		var msg map[string]any
		if json.Unmarshal([]byte(strings.TrimSpace(line)), &msg) != nil {
			return
		}
		go f.replyRPC(p, msg)
	})

	if len(argsCopy) > 0 {
		switch argsCopy[0] {
		case "--version":
			go func() {
				proc.writeStdout("1.8.0\n")
				proc.finish(nil)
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
				proc.writeStdout(sb.String())
				proc.finish(nil)
			}()
		case "install":
			go func() {
				if len(argsCopy) >= 2 {
					f.mu.Lock()
					f.packages = append(f.packages, argsCopy[1])
					f.mu.Unlock()
				}
				proc.writeStdout("Installed\n")
				proc.finish(nil)
			}()
		case "remove":
			go func() {
				if len(argsCopy) >= 2 {
					f.mu.Lock()
					filtered := f.packages[:0]
					for _, src := range f.packages {
						if src != argsCopy[1] {
							filtered = append(filtered, src)
						}
					}
					f.packages = filtered
					f.mu.Unlock()
				}
				proc.writeStdout("Removed\n")
				proc.finish(nil)
			}()
		case "update":
			go func() {
				proc.writeStdout("Updated all\n")
				proc.finish(nil)
			}()
		}
	}
	return proc, nil
}

func (f *pluginFakePiRuntime) replyRPC(proc *fakePipeProc, msg map[string]any) {
	typ, _ := msg["type"].(string)
	id, _ := msg["id"].(string)
	okResp := func(data any) {
		proc.sendJSON(map[string]any{"id": id, "type": "response", "command": typ, "success": true, "data": data})
	}
	switch typ {
	case protocol.CmdGetState:
		okResp(map[string]any{"sessionId": "pi-s1", "sessionFile": "/tmp/pi-s1.jsonl", "thinkingLevel": "medium"})
	case protocol.CmdGetAvailableModels:
		okResp(map[string]any{"models": []map[string]any{
			{"id": "claude-sonnet-4-5", "name": "Claude Sonnet 4.5", "provider": "anthropic", "reasoning": true, "input": []string{"text", "image"}, "contextWindow": 200000, "maxTokens": 16384},
		}})
	case protocol.CmdGetCommands:
		okResp(map[string]any{"commands": []map[string]any{{"name": "review", "description": "Review code", "source": "prompt"}}})
	case protocol.CmdSetModel:
		okResp(map[string]any{"id": msg["modelId"], "provider": msg["provider"], "contextWindow": 200000})
	case protocol.CmdSetThinkingLevel:
		okResp(map[string]any{})
	case protocol.CmdGetSessionStats:
		okResp(map[string]any{"contextUsage": map[string]any{"tokens": 1200, "contextWindow": 200000}})
	case protocol.CmdGetForkMessages:
		okResp(map[string]any{"messages": []map[string]any{{"entryId": "e1", "text": "ping"}}})
	case protocol.CmdPrompt:
		text, _ := msg["message"].(string)
		if strings.HasPrefix(text, "/__plume_sync ") {
			rawJSON, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(strings.TrimPrefix(text, "/__plume_sync ")))
			var sp bridge.SyncPayload
			_ = json.Unmarshal(rawJSON, &sp)
			ack, _ := json.Marshal(bridge.Ack{Op: "sync", ReqID: sp.ReqID, OK: true, MCPSupported: true})
			proc.sendJSON(map[string]any{
				"type": "extension_ui_request", "id": "st-1", "method": "setStatus",
				"statusKey": bridge.StatusAckKey, "statusText": string(ack),
			})
			okResp(map[string]any{"disposition": "handled"})
			return
		}
		okResp(map[string]any{"disposition": "started"})
		proc.sendJSON(map[string]any{"type": "turn_start"})
		if f.emitExtUI {
			proc.sendJSON(map[string]any{
				"type": "extension_ui_request", "id": "st-user", "method": "setStatus",
				"statusKey": "git-guard", "statusText": "clean",
			})
			proc.sendJSON(map[string]any{
				"type": "extension_ui_request", "id": "wd-user", "method": "setWidget",
				"widgetKey": "subagents", "widgetLines": []string{"researcher: done", "reviewer: idle"},
				"widgetPlacement": "aboveEditor",
			})
		}
		proc.sendJSON(map[string]any{"type": "message_start", "message": map[string]any{"role": "assistant"}})
		proc.sendJSON(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]any{"type": "text_delta", "contentIndex": 0, "delta": "pong"}})
		proc.sendJSON(map[string]any{"type": "message_end", "message": map[string]any{"role": "assistant", "usage": map[string]any{"input": 50, "output": 10}}})
		proc.sendJSON(map[string]any{"type": "agent_settled", "aborted": false})
	}
}

func (f *pluginFakePiRuntime) countCmd(subcmd string) int {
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

func TestPluginHarnessModelsTurnUIAndStateSync(t *testing.T) {
	rt := newPluginFakePiRuntime()
	p, err := New(Options{
		Spawn:              rt.Spawn,
		ResolveBinary:      rt.ResolveBinary,
		BridgeDir:          t.TempDir(),
		DisableIdleTimeout: true,
	})
	if err != nil {
		t.Fatalf("plugin.New: %v", err)
	}
	defer p.Shutdown("test_done")

	h := plugintest.New(t, p.Server())

	modelsResp, err := h.ListEngineModels(EngineID)
	if err != nil || len(modelsResp.Models) != 1 || modelsResp.Models[0].ModelID != "anthropic/claude-sonnet-4-5" {
		t.Fatalf("ListEngineModels failed: resp=%+v err=%v", modelsResp, err)
	}
	if len(modelsResp.Commands) != 1 || modelsResp.Commands[0].Name != "review" {
		t.Fatalf("unexpected commands: %+v", modelsResp.Commands)
	}

	turnRes, turnEvents, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID: EngineID,
		ModelID:  "anthropic/claude-sonnet-4-5",
		Text:     "ping",
		CWD:      t.TempDir(),
	})
	if err != nil || turnRes.StopReason != "done" || turnRes.Text != "pong" {
		t.Fatalf("RunEngineTurn failed: res=%+v err=%v", turnRes, err)
	}
	if len(turnEvents) == 0 {
		t.Fatal("expected streaming events from RunEngineTurn")
	}

	if err := h.MountUI(pluginapi.UIMountRequest{
		Kind:      pluginapi.UISlotKind(uischema.SlotNativeSettings),
		SlotID:    NativeSettingsID,
		SurfaceID: NativeSettingsID,
	}); err != nil {
		t.Fatalf("MountUI: %v", err)
	}

	badPayload, _ := json.Marshal(map[string]any{
		"actionId": ActionSaveSettings,
		"values":   map[string]any{ControlOverridePath: "relative/pi"},
	})
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SlotID:    NativeSettingsID,
		SurfaceID: NativeSettingsID,
		ActionID:  ActionSaveSettings,
		Payload:   badPayload,
	}); err != nil {
		t.Fatalf("TriggerUIAction(invalid): %v", err)
	}

	okPayload, _ := json.Marshal(map[string]any{
		"actionId": ActionSaveSettings,
		"values": map[string]any{
			ControlDefaultThinking:    "high",
			ControlProjectTrust:       "saved",
			ControlLoadUserExtensions: false,
			ControlOverridePath:       "/usr/local/bin/pi",
			ControlExtraArgs:          "--offline",
		},
	})
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SlotID:    NativeSettingsID,
		SurfaceID: NativeSettingsID,
		ActionID:  ActionSaveSettings,
		Payload:   okPayload,
	}); err != nil {
		t.Fatalf("TriggerUIAction(valid): %v", err)
	}

	if err := h.EmitStateSync(pluginapi.StateSyncBody{
		Scope:     "sessionStore",
		SessionID: "test-session",
		Data:      json.RawMessage(`{"key":""}`),
	}); err != nil {
		t.Fatalf("EmitStateSync: %v", err)
	}

	if err := h.UnmountUI(pluginapi.UIUnmountBody{SurfaceID: NativeSettingsID}); err != nil {
		t.Fatalf("UnmountUI: %v", err)
	}
}
