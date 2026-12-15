package plugin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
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
	"github.com/wJiaaa/plume/pkg/pluginsdk"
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
	if len(m.Engines) != 1 || m.Engines[0].ID != EngineID {
		t.Fatalf("unexpected engines declaration: %+v", m.Engines)
	}
	caps := m.Engines[0].Capabilities
	if !caps.Compact || !caps.AutoTitle || !caps.OneshotText || !caps.Revert || !caps.Fork || !caps.Steer || !caps.MCPBridge || !caps.CWDCommands {
		t.Fatalf("expected full Pi v2.2 capabilities declared, got %+v", caps)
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
	}
}

type harnessFakePiStdio struct {
	mu       sync.Mutex
	nextProc int
	handlers map[string]func(pluginapi.ProcessStdioEvent)
}

func newHarnessFakePiStdio() *harnessFakePiStdio {
	return &harnessFakePiStdio{handlers: make(map[string]func(pluginapi.ProcessStdioEvent))}
}

func (f *harnessFakePiStdio) Resolve(context.Context, pluginsdk.ProcessResolveRequest) (enginekit.ResolveResult, error) {
	return enginekit.ResolveResult{Found: true, Path: "/usr/local/bin/pi", Fingerprint: "fp-harness"}, nil
}

func (f *harnessFakePiStdio) Spawn(_ context.Context, req pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
	f.mu.Lock()
	f.nextProc++
	pid := fmt.Sprintf("hp-%d", f.nextProc)
	f.mu.Unlock()
	if len(req.Args) == 1 && req.Args[0] == "--version" {
		go func() {
			time.Sleep(5 * time.Millisecond)
			f.emitStdout(pid, "1.8.0\n")
			f.emit(pluginapi.ProcessStdioEvent{ProcID: pid, Kind: "exit", ExitCode: 0})
		}()
	} else if len(req.Args) > 0 && req.Args[0] == "list" {
		go func() {
			time.Sleep(5 * time.Millisecond)
			f.emitStdout(pid, "User packages:\n  None\n")
			f.emit(pluginapi.ProcessStdioEvent{ProcID: pid, Kind: "exit", ExitCode: 0})
		}()
	}
	return pluginsdk.ProcessSpawnResult{ProcID: pid, PID: 3000 + f.nextProc, ResolvedCWD: req.CWD}, nil
}

func (f *harnessFakePiStdio) Write(_ context.Context, procID string, data []byte) (pluginsdk.ProcessWriteResult, error) {
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var msg map[string]any
		if json.Unmarshal([]byte(line), &msg) != nil {
			continue
		}
		go f.reply(procID, msg)
	}
	return pluginsdk.ProcessWriteResult{BytesWritten: len(data)}, nil
}

func (f *harnessFakePiStdio) CloseStdin(context.Context, string) error { return nil }
func (f *harnessFakePiStdio) Kill(_ context.Context, procID string, _ bool) (pluginsdk.ProcessKillResult, error) {
	f.emit(pluginapi.ProcessStdioEvent{ProcID: procID, Kind: "exit", ExitCode: 0})
	return pluginsdk.ProcessKillResult{OK: true, Exited: true}, nil
}
func (f *harnessFakePiStdio) OnEvent(procID string, fn func(pluginapi.ProcessStdioEvent)) func() {
	f.mu.Lock()
	f.handlers[procID] = fn
	f.mu.Unlock()
	return func() {
		f.mu.Lock()
		delete(f.handlers, procID)
		f.mu.Unlock()
	}
}
func (f *harnessFakePiStdio) emit(ev pluginapi.ProcessStdioEvent) {
	f.mu.Lock()
	h := f.handlers[ev.ProcID]
	f.mu.Unlock()
	if h != nil {
		h(ev)
	}
}
func (f *harnessFakePiStdio) emitStdout(procID, s string) {
	f.emit(pluginapi.ProcessStdioEvent{
		ProcID:     procID,
		Kind:       "stdout",
		DataBase64: base64.StdEncoding.EncodeToString([]byte(s)),
	})
}
func (f *harnessFakePiStdio) sendJSON(procID string, v any) {
	raw, _ := json.Marshal(v)
	f.emitStdout(procID, string(raw)+"\n")
}
func (f *harnessFakePiStdio) reply(procID string, msg map[string]any) {
	typ, _ := msg["type"].(string)
	id, _ := msg["id"].(string)
	okResp := func(data any) {
		f.sendJSON(procID, map[string]any{"id": id, "type": "response", "command": typ, "success": true, "data": data})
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
			f.sendJSON(procID, map[string]any{
				"type": "extension_ui_request", "id": "st-1", "method": "setStatus",
				"statusKey": bridge.StatusAckKey, "statusText": string(ack),
			})
			okResp(map[string]any{"disposition": "handled"})
			return
		}
		okResp(map[string]any{"disposition": "started"})
		f.sendJSON(procID, map[string]any{"type": "turn_start"})
		f.sendJSON(procID, map[string]any{"type": "message_start", "message": map[string]any{"role": "assistant"}})
		f.sendJSON(procID, map[string]any{"type": "message_update", "assistantMessageEvent": map[string]any{"type": "text_delta", "contentIndex": 0, "delta": "pong"}})
		f.sendJSON(procID, map[string]any{"type": "message_end", "message": map[string]any{"role": "assistant", "usage": map[string]any{"input": 50, "output": 10}}})
		f.sendJSON(procID, map[string]any{"type": "agent_settled", "aborted": false})
	}
}

func TestPluginHarnessModelsTurnUIAndStateSync(t *testing.T) {
	p, err := New(Options{
		ProcessStdio:       newHarnessFakePiStdio(),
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
			ControlSandboxMode:        "none",
			ControlProjectTrust:       "saved",
			ControlEnableBridge:       true,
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
