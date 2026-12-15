package engine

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
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/host"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func TestEvaluateToolApprovalSecurityMatrix(t *testing.T) {
	ws := t.TempDir()
	base := ApprovalPolicyContext{
		CWD:           ws,
		ProtectedDirs: []string{"/var/plume-data"},
	}

	// 1. readOnly 下严禁写/命令工具
	ro := base
	ro.ReadOnly = true
	ro.PermissionMode = "full"
	if dec := EvaluateToolApproval(bridge.ApprovalRequest{ToolName: "bash", Input: map[string]any{"command": "echo hi"}}, ro); dec.Action != "deny" {
		t.Fatalf("readOnly must deny bash even in full mode, got %+v", dec)
	}
	if dec := EvaluateToolApproval(bridge.ApprovalRequest{ToolName: "read", Input: map[string]any{"path": "main.go"}}, ro); dec.Action != "allow" {
		t.Fatalf("readOnly should allow safe workspace read, got %+v", dec)
	}

	// 2. full 模式下普通写放行，但敏感路径绝不自动放行
	full := base
	full.PermissionMode = "full"
	if dec := EvaluateToolApproval(bridge.ApprovalRequest{ToolName: "bash", Input: map[string]any{"command": "go test ./..."}}, full); dec.Action != "allow" {
		t.Fatalf("full mode should allow non-sensitive bash, got %+v", dec)
	}
	for _, sensPath := range []string{"~/.ssh/id_rsa", "~/.pi/agent/auth.json", ".env", "/var/plume-data/db.sqlite"} {
		dec := EvaluateToolApproval(bridge.ApprovalRequest{ToolName: "read", Input: map[string]any{"path": sensPath}}, full)
		if dec.Action != "ask" || dec.Risk != "high" {
			t.Fatalf("sensitive path %q must require high-risk approval even in full mode, got %+v", sensPath, dec)
		}
	}

	// 3. auto 模式：工作区内 edit 自动放行，工作区外和 bash 要求审批
	auto := base
	auto.PermissionMode = "auto"
	if dec := EvaluateToolApproval(bridge.ApprovalRequest{ToolName: "edit", Input: map[string]any{"path": "pkg/a.go"}}, auto); dec.Action != "allow" {
		t.Fatalf("auto mode should allow workspace edit, got %+v", dec)
	}
	if dec := EvaluateToolApproval(bridge.ApprovalRequest{ToolName: "edit", Input: map[string]any{"path": "/etc/hosts"}}, auto); dec.Action != "ask" {
		t.Fatalf("auto mode must ask for outside-workspace edit, got %+v", dec)
	}
	if dec := EvaluateToolApproval(bridge.ApprovalRequest{ToolName: "bash", Input: map[string]any{"command": "rm -rf build"}}, auto); dec.Action != "ask" {
		t.Fatalf("auto mode must ask for bash, got %+v", dec)
	}

	// 4. 宿主回环 MCP 桥工具在 ask/readOnly 下均直接委托放行；外部/伪装前缀 MCP 仍严格审批或拦截。
	ask := base
	ask.PermissionMode = "ask"
	ask.HostMCPServers = []string{"plume", "plume_direct"}
	for _, hostTool := range []string{"mcp__plume__task", "mcp__plume_direct__stop_subagent"} {
		if dec := EvaluateToolApproval(bridge.ApprovalRequest{ToolName: hostTool, Input: map[string]any{"prompt": "scan"}}, ask); dec.Action != "allow" || dec.Reason != "delegated_to_host_mcp_bridge" {
			t.Fatalf("host MCP tool %q in ask mode should delegate allow, got %+v", hostTool, dec)
		}
	}
	roHost := ro
	roHost.HostMCPServers = []string{"plume"}
	if dec := EvaluateToolApproval(bridge.ApprovalRequest{ToolName: "mcp__plume__memory_search"}, roHost); dec.Action != "allow" {
		t.Fatalf("host MCP tool in readOnly mode should delegate allow, got %+v", dec)
	}
	for _, extTool := range []string{"mcp__github__create_issue", "mcp__plume_evil__task"} {
		if dec := EvaluateToolApproval(bridge.ApprovalRequest{ToolName: extTool}, ask); dec.Action != "ask" {
			t.Fatalf("external MCP tool %q must require approval in ask mode, got %+v", extTool, dec)
		}
		if dec := EvaluateToolApproval(bridge.ApprovalRequest{ToolName: extTool}, roHost); dec.Action != "deny" {
			t.Fatalf("external MCP tool %q must be denied in readOnly mode, got %+v", extTool, dec)
		}
	}
}

func TestFilterSafeExtraArgsAndModelIDCodec(t *testing.T) {
	filtered := host.FilterSafeExtraArgs([]string{
		"--mode", "json",
		"--approve",
		"--no-extensions",
		"--session", "/tmp/x.jsonl",
		"--yolo",
		"--offline",
		"--models", "anthropic/*",
	})
	got := strings.Join(filtered, " ")
	if got != "--offline --models anthropic/*" {
		t.Fatalf("unexpected filtered extra args: %q", got)
	}

	for _, tc := range []struct {
		provider string
		id       string
		wantEnc  string
	}{
		{"anthropic", "claude-sonnet-4-5", "anthropic/claude-sonnet-4-5"},
		{"magpie", "opencode-go/deepseek-v4.1-flash", "magpie/opencode-go/deepseek-v4.1-flash"},
		{"openrouter", "openrouter/auto", "openrouter/openrouter/auto"},
	} {
		enc := EncodeModelID(tc.provider, tc.id)
		if enc != tc.wantEnc {
			t.Fatalf("EncodeModelID(%q, %q) = %q, want %q", tc.provider, tc.id, enc, tc.wantEnc)
		}
		prov, mid, ok := SplitModelID(enc)
		if !ok || prov != tc.provider || mid != tc.id {
			t.Fatalf("SplitModelID(%q) = (%q, %q, %v), want (%q, %q, true)", enc, prov, mid, ok, tc.provider, tc.id)
		}
	}

	// 验证三态 ProjectTrust 与 LoadUserExtensions 启动参数组合。
	sessDefault := strings.Join(host.BuildSessionLaunchArgs(host.SessionLaunchArgsOptions{
		ProjectTrust: "no-approve",
		BridgePath:   "/tmp/bridge.mjs",
	}), " ")
	if !strings.Contains(sessDefault, "--no-approve") || strings.Contains(sessDefault, "-ne") || !strings.Contains(sessDefault, "-e /tmp/bridge.mjs") {
		t.Fatalf("unexpected default session args: %q", sessDefault)
	}
	sessSaved := strings.Join(host.BuildSessionLaunchArgs(host.SessionLaunchArgsOptions{
		ProjectTrust: "saved",
		BridgePath:   "/tmp/bridge.mjs",
	}), " ")
	if strings.Contains(sessSaved, "--approve") || strings.Contains(sessSaved, "--no-approve") {
		t.Fatalf("saved trust policy must omit --approve/--no-approve, got: %q", sessSaved)
	}
	sessDisabledExt := strings.Join(host.BuildSessionLaunchArgs(host.SessionLaunchArgsOptions{
		ProjectTrust:          "approve",
		BridgePath:            "/tmp/bridge.mjs",
		DisableUserExtensions: true,
	}), " ")
	if !strings.Contains(sessDisabledExt, "--approve") || !strings.Contains(sessDisabledExt, "-ne -e builtin:mcp -e /tmp/bridge.mjs") {
		t.Fatalf("disabled user extensions must keep builtin:mcp and bridge, got: %q", sessDisabledExt)
	}
	discDisabled := strings.Join(host.BuildDiscoveryLaunchArgs("saved", true, nil), " ")
	if strings.Contains(discDisabled, "--approve") || strings.Contains(discDisabled, "--no-approve") || !strings.Contains(discDisabled, "-ne") {
		t.Fatalf("unexpected discovery args with saved+disabledExt: %q", discDisabled)
	}

	// 验证 thinkingLevelMap 精准映射思考强度选项（对齐真实 Pi 1.8.0 模型元数据）。
	low, high, maxLv := "low", "high", "max"
	mapped, ok := MapPiModel(protocol.PiModel{
		ID:            "opencode-go/glm-5.3-flash",
		Name:          "GLM-5.3-Flash",
		Provider:      "magpie",
		Reasoning:     true,
		ContextWindow: 1000000,
		Input:         []string{"text", "image"},
		ThinkingLevelMap: map[string]*string{
			"off": nil, "minimal": nil, "low": &low, "medium": nil, "high": &high, "xhigh": nil, "max": &maxLv,
		},
	})
	if !ok || mapped.ModelID != "magpie/opencode-go/glm-5.3-flash" || !mapped.SupportsImages {
		t.Fatalf("unexpected MapPiModel result: %+v ok=%v", mapped, ok)
	}
	if len(mapped.ThinkingOptions) != 3 || mapped.ThinkingOptions[0].ID != "low" || !mapped.ThinkingOptions[0].IsDefault || mapped.ThinkingOptions[2].ID != "max" {
		t.Fatalf("expected thinkingLevelMap filtered to [low(default), high, max], got %+v", mapped.ThinkingOptions)
	}
}

type memKV struct {
	mu   sync.Mutex
	data map[string]json.RawMessage
}

func newMemKV() *memKV { return &memKV{data: make(map[string]json.RawMessage)} }
func (m *memKV) Get(_ context.Context, key string) (json.RawMessage, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.data[key]
	return append(json.RawMessage(nil), v...), ok, nil
}
func (m *memKV) Set(_ context.Context, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.data[key] = raw
	m.mu.Unlock()
	return nil
}
func (m *memKV) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	delete(m.data, key)
	m.mu.Unlock()
	return nil
}

type fakePiStdio struct {
	mu           sync.Mutex
	nextProc     int
	handlers     map[string]func(pluginapi.ProcessStdioEvent)
	spawnedArgs  map[string][]string
	sessionFiles map[string]string
	forkMsgs     []protocol.PiForkMessage
	entries      []protocol.PiSessionEntry
	modelsFetch  int
	steeredMsgs  []string
	abortedCount int
	revertedTo   string
	holdStreamCh chan struct{}
	needApproval bool
}

func newFakePiStdio() *fakePiStdio {
	return &fakePiStdio{
		handlers:     make(map[string]func(pluginapi.ProcessStdioEvent)),
		spawnedArgs:  make(map[string][]string),
		sessionFiles: make(map[string]string),
		forkMsgs: []protocol.PiForkMessage{
			{EntryID: "u1", Text: "first"},
			{EntryID: "u2", Text: "second"},
		},
		entries: []protocol.PiSessionEntry{
			{Type: "message", ID: "u1", ParentID: ""},
			{Type: "message", ID: "a1", ParentID: "u1"},
			{Type: "message", ID: "u2", ParentID: "a1"},
			{Type: "message", ID: "a2", ParentID: "u2"},
		},
	}
}

func (f *fakePiStdio) Resolve(context.Context, pluginsdk.ProcessResolveRequest) (enginekit.ResolveResult, error) {
	return enginekit.ResolveResult{
		Found:         true,
		Path:          "/usr/local/bin/pi",
		Fingerprint:   "fp-pi-180",
		ProtectedDirs: []string{"/var/plume-data"},
	}, nil
}

func (f *fakePiStdio) Spawn(_ context.Context, req pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
	f.mu.Lock()
	f.nextProc++
	pid := fmt.Sprintf("pi-proc-%d", f.nextProc)
	f.spawnedArgs[pid] = append([]string(nil), req.Args...)
	sessFile := "/tmp/pi-sess-" + pid + ".jsonl"
	for i := 0; i+1 < len(req.Args); i++ {
		if req.Args[i] == "--session" {
			sessFile = req.Args[i+1]
		}
	}
	f.sessionFiles[pid] = sessFile
	f.mu.Unlock()

	if len(req.Args) == 1 && req.Args[0] == "--version" {
		go func() {
			time.Sleep(5 * time.Millisecond)
			f.emitStdout(pid, "1.8.0\n")
			f.emitRaw(pluginapi.ProcessStdioEvent{ProcID: pid, Kind: "exit", ExitCode: 0})
		}()
	}
	return pluginsdk.ProcessSpawnResult{ProcID: pid, PID: 2000 + f.nextProc, ResolvedCWD: req.CWD}, nil
}

func (f *fakePiStdio) Write(_ context.Context, procID string, data []byte) (pluginsdk.ProcessWriteResult, error) {
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var msg map[string]any
		if json.Unmarshal([]byte(line), &msg) != nil {
			continue
		}
		go f.handleIncoming(procID, msg)
	}
	return pluginsdk.ProcessWriteResult{BytesWritten: len(data)}, nil
}

func (f *fakePiStdio) CloseStdin(context.Context, string) error { return nil }
func (f *fakePiStdio) Kill(_ context.Context, procID string, _ bool) (pluginsdk.ProcessKillResult, error) {
	f.emitRaw(pluginapi.ProcessStdioEvent{ProcID: procID, Kind: "exit", ExitCode: 0})
	return pluginsdk.ProcessKillResult{OK: true, Exited: true}, nil
}
func (f *fakePiStdio) OnEvent(procID string, fn func(pluginapi.ProcessStdioEvent)) func() {
	f.mu.Lock()
	f.handlers[procID] = fn
	f.mu.Unlock()
	return func() {
		f.mu.Lock()
		delete(f.handlers, procID)
		f.mu.Unlock()
	}
}

func (f *fakePiStdio) emitRaw(ev pluginapi.ProcessStdioEvent) {
	f.mu.Lock()
	h := f.handlers[ev.ProcID]
	f.mu.Unlock()
	if h != nil {
		h(ev)
	}
}

func (f *fakePiStdio) emitStdout(procID, text string) {
	f.emitRaw(pluginapi.ProcessStdioEvent{
		ProcID:     procID,
		Kind:       "stdout",
		DataBase64: base64.StdEncoding.EncodeToString([]byte(text)),
	})
}

func (f *fakePiStdio) sendJSON(procID string, v any) {
	raw, _ := json.Marshal(v)
	f.emitStdout(procID, string(raw)+"\n")
}

func (f *fakePiStdio) handleIncoming(procID string, msg map[string]any) {
	typ, _ := msg["type"].(string)
	id, _ := msg["id"].(string)
	if typ == "extension_ui_response" {
		return
	}

	reply := func(data any) {
		f.sendJSON(procID, map[string]any{
			"id": id, "type": "response", "command": typ, "success": true, "data": data,
		})
	}

	switch typ {
	case protocol.CmdGetState:
		f.mu.Lock()
		sf := f.sessionFiles[procID]
		f.mu.Unlock()
		reply(map[string]any{
			"sessionId":     "pi-" + procID,
			"sessionFile":   sf,
			"thinkingLevel": "medium",
			"model": map[string]any{
				"id": "claude-sonnet-4-5", "name": "Claude Sonnet 4.5", "provider": "anthropic",
				"reasoning": true, "input": []string{"text", "image"}, "contextWindow": 200000, "maxTokens": 16384,
			},
		})
	case protocol.CmdGetAvailableModels:
		f.mu.Lock()
		f.modelsFetch++
		f.mu.Unlock()
		reply(map[string]any{
			"models": []map[string]any{
				{
					"id": "claude-sonnet-4-5", "name": "Claude Sonnet 4.5", "provider": "anthropic",
					"reasoning": true, "input": []string{"text", "image"}, "contextWindow": 200000, "maxTokens": 16384,
				},
				{
					"id": "gpt-5", "name": "GPT-5", "provider": "openai",
					"reasoning": true, "input": []string{"text"}, "contextWindow": 128000, "maxTokens": 16384,
				},
			},
		})
	case protocol.CmdGetCommands:
		reply(map[string]any{
			"commands": []map[string]any{
				{"name": "__plume_sync", "description": "internal", "source": "extension"},
				{"name": "fix-tests", "description": "Fix failing tests", "source": "prompt"},
			},
		})
	case protocol.CmdSetModel:
		reply(map[string]any{"id": msg["modelId"], "provider": msg["provider"], "contextWindow": 200000})
	case protocol.CmdSetThinkingLevel, protocol.CmdClearQueue, protocol.CmdSetSessionName:
		reply(map[string]any{})
	case protocol.CmdAbort:
		f.mu.Lock()
		f.abortedCount++
		ch := f.holdStreamCh
		f.mu.Unlock()
		reply(map[string]any{})
		if ch != nil {
			select {
			case <-ch:
			default:
				close(ch)
			}
		}
		f.sendJSON(procID, map[string]any{"type": "agent_settled", "aborted": true})
	case protocol.CmdSteer:
		text, _ := msg["message"].(string)
		f.mu.Lock()
		f.steeredMsgs = append(f.steeredMsgs, text)
		f.mu.Unlock()
		reply(map[string]any{"disposition": "queued"})
	case protocol.CmdCompact:
		reply(map[string]any{"summary": "Compacted conversation", "usage": map[string]any{"input": 100, "output": 20}})
	case protocol.CmdGetSessionStats:
		reply(map[string]any{
			"contextUsage": map[string]any{"tokens": 4200, "contextWindow": 200000, "percent": 2.1},
		})
	case protocol.CmdGetForkMessages:
		f.mu.Lock()
		msgs := append([]protocol.PiForkMessage(nil), f.forkMsgs...)
		f.mu.Unlock()
		reply(map[string]any{"messages": msgs})
	case protocol.CmdGetEntries:
		f.mu.Lock()
		ents := append([]protocol.PiSessionEntry(nil), f.entries...)
		f.mu.Unlock()
		reply(map[string]any{"entries": ents, "leafId": "a2"})
	case protocol.CmdClone:
		f.mu.Lock()
		f.sessionFiles[procID] = "/tmp/pi-cloned-session.jsonl"
		f.mu.Unlock()
		reply(map[string]any{"cancelled": false})
	case protocol.CmdFork:
		f.mu.Lock()
		f.sessionFiles[procID] = "/tmp/pi-forked-session.jsonl"
		f.mu.Unlock()
		reply(map[string]any{"cancelled": false, "text": "second"})
	case protocol.CmdPrompt:
		text, _ := msg["message"].(string)
		if strings.HasPrefix(text, "/__plume_sync ") {
			rawB64 := strings.TrimPrefix(text, "/__plume_sync ")
			rawJSON, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(rawB64))
			var sp bridge.SyncPayload
			_ = json.Unmarshal(rawJSON, &sp)
			ackBytes, _ := json.Marshal(bridge.Ack{Op: "sync", ReqID: sp.ReqID, OK: true, MCPSupported: true})
			f.sendJSON(procID, map[string]any{
				"type": "extension_ui_request", "id": "st-sync", "method": "setStatus",
				"statusKey": bridge.StatusAckKey, "statusText": string(ackBytes),
			})
			reply(map[string]any{"disposition": "handled"})
			return
		}
		if strings.HasPrefix(text, "/__plume_revert ") {
			rawB64 := strings.TrimPrefix(text, "/__plume_revert ")
			rawJSON, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(rawB64))
			var rp bridge.RevertPayload
			_ = json.Unmarshal(rawJSON, &rp)
			f.mu.Lock()
			f.revertedTo = rp.TargetID
			f.mu.Unlock()
			ackBytes, _ := json.Marshal(bridge.Ack{Op: "revert", ReqID: rp.ReqID, OK: true, TargetID: rp.TargetID})
			f.sendJSON(procID, map[string]any{
				"type": "extension_ui_request", "id": "st-rev", "method": "setStatus",
				"statusKey": bridge.StatusAckKey, "statusText": string(ackBytes),
			})
			reply(map[string]any{"disposition": "handled"})
			return
		}
		reply(map[string]any{"disposition": "started"})
		f.mu.Lock()
		hold := f.holdStreamCh
		askApproval := f.needApproval
		f.mu.Unlock()

		f.sendJSON(procID, map[string]any{"type": "turn_start"})
		f.sendJSON(procID, map[string]any{"type": "message_start", "message": map[string]any{"role": "assistant"}})
		if askApproval {
			meta, _ := json.Marshal(bridge.ApprovalRequest{
				ToolName:   "bash",
				ToolCallID: "tc-bash-1",
				Input:      map[string]any{"command": "rm -rf /tmp/demo"},
			})
			f.sendJSON(procID, map[string]any{
				"type":    "extension_ui_request",
				"id":      "approve-1",
				"method":  "confirm",
				"title":   bridge.ApprovalTitlePrefix + string(meta),
				"message": "bash: rm -rf /tmp/demo",
			})
		}
		if hold != nil {
			<-hold
			return
		}
		replyText := "Hello from Pi"
		if strings.Contains(text, "Generate a concise session title") {
			replyText = "Build Pi Engine"
		}
		f.sendJSON(procID, map[string]any{
			"type": "message_update",
			"assistantMessageEvent": map[string]any{
				"type": "text_delta", "contentIndex": 0, "delta": replyText,
			},
		})
		f.sendJSON(procID, map[string]any{
			"type": "message_end",
			"message": map[string]any{
				"role":  "assistant",
				"usage": map[string]any{"input": 300, "output": 45, "totalTokens": 345},
			},
		})
		f.sendJSON(procID, map[string]any{"type": "agent_settled", "aborted": false})
	}
}

type fakeTurnRun struct {
	req      pluginapi.EngineTurnRequest
	stores   map[string]*memKV
	mu       sync.Mutex
	events   []pluginapi.EngineTurnEvent
	approved int
}

func (r *fakeTurnRun) Request() pluginapi.EngineTurnRequest { return r.req }
func (r *fakeTurnRun) Emit(_ context.Context, ev pluginapi.EngineTurnEvent) error {
	r.mu.Lock()
	r.events = append(r.events, ev)
	r.mu.Unlock()
	return nil
}
func (r *fakeTurnRun) Approve(_ context.Context, _ pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
	r.mu.Lock()
	r.approved++
	r.mu.Unlock()
	return pluginsdk.ApproveResult{Approved: true}, nil
}
func (r *fakeTurnRun) AskHuman(_ context.Context, _ pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error) {
	return pluginsdk.AskHumanResult{Answer: "ok"}, nil
}
func (r *fakeTurnRun) SessionStore() enginekit.SessionKV { return r.SessionStoreFor(r.req.SessionID) }
func (r *fakeTurnRun) SessionStoreFor(id string) enginekit.SessionKV {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stores[id] == nil {
		r.stores[id] = newMemKV()
	}
	return r.stores[id]
}

func TestEndToEndDiscoveryTurnSteerCompactRevertFork(t *testing.T) {
	stdio := newFakePiStdio()
	store := newMemKV()
	settings := protocol.DefaultPluginSettings()
	getSettings := func(context.Context) (protocol.PluginSettings, error) { return settings, nil }

	pool := host.New(host.Options{
		ProcessStdio:       stdio,
		GetSettings:        getSettings,
		BridgeDir:          t.TempDir(),
		DisableIdleTimeout: true,
	})
	defer pool.Dispose()

	disc := NewDiscoveryService(DiscoveryOptions{
		ProcessStdio: stdio,
		Pool:         pool,
		Store:        store,
		GetSettings:  getSettings,
	})
	coord := NewSessionCoordinator(SessionOptions{
		Pool:        pool,
		Discovery:   disc,
		GetSettings: getSettings,
	})

	// 1. 模型发现 + 缓存命中 + Force 穿透 + 隐藏私有斜杠命令
	res1, err := disc.ListModels(context.Background(), false)
	if err != nil || len(res1.Models) != 2 || res1.FromCache {
		t.Fatalf("first ListModels failed: res=%+v err=%v", res1, err)
	}
	if len(res1.Commands) != 1 || res1.Commands[0].Name != "fix-tests" {
		t.Fatalf("expected internal __plume_* commands filtered, got %+v", res1.Commands)
	}
	res2, err := disc.ListModels(context.Background(), false)
	if err != nil || !res2.FromCache {
		t.Fatalf("second ListModels should hit cache: res=%+v err=%v", res2, err)
	}
	res3, err := disc.ListModels(context.Background(), true)
	if err != nil || res3.FromCache {
		t.Fatalf("force ListModels should bypass cache: res=%+v err=%v", res3, err)
	}

	// 2. 标准回合 + 审批转发 + 上下文估算 + 持久化绑定
	stdio.needApproval = true
	stores := map[string]*memKV{}
	turn1 := &fakeTurnRun{
		stores: stores,
		req: pluginapi.EngineTurnRequest{
			TurnID:         "t-1",
			SessionID:      "sess-1",
			EngineID:       EngineID,
			ModelID:        "anthropic/claude-sonnet-4-5",
			Text:           "hello pi",
			CWD:            t.TempDir(),
			PermissionMode: "ask",
		},
	}
	out1 := coord.RunTurn(context.Background(), turn1)
	if out1.StopReason != "done" || out1.Text != "Hello from Pi" || out1.InputTokens != 300 {
		t.Fatalf("unexpected standard turn result: %+v", out1)
	}
	if turn1.approved != 1 {
		t.Fatalf("expected 1 native approval card call, got %d", turn1.approved)
	}
	stdio.needApproval = false

	// 3. 实时插话 (Steer) + 取消 (Cancel)
	stdio.holdStreamCh = make(chan struct{})
	turn2 := &fakeTurnRun{
		stores: stores,
		req: pluginapi.EngineTurnRequest{
			TurnID:         "t-2",
			SessionID:      "sess-1",
			EngineID:       EngineID,
			Text:           "long task",
			CWD:            turn1.req.CWD,
			PermissionMode: "auto",
		},
	}
	res2Ch := make(chan pluginapi.EngineTurnResult, 1)
	go func() {
		res2Ch <- coord.RunTurn(context.Background(), turn2)
	}()

	deadline := time.Now().Add(2 * time.Second)
	var steerResp pluginapi.EngineTurnSteerResponse
	for time.Now().Before(deadline) {
		steerResp = coord.SteerTurn(context.Background(), pluginapi.EngineTurnSteerRequest{
			TurnID:         "t-2",
			SessionID:      "sess-1",
			EngineID:       EngineID,
			Text:           "focus on tests",
			PermissionMode: "auto",
		})
		if steerResp.Accepted {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !steerResp.Accepted {
		t.Fatalf("expected steer accepted, got %+v", steerResp)
	}
	coord.CancelTurn(pluginapi.EngineTurnCancelBody{TurnID: "t-2", SessionID: "sess-1"})
	select {
	case abortedRes := <-res2Ch:
		if abortedRes.StopReason != "aborted" {
			t.Fatalf("expected aborted stopReason, got %+v", abortedRes)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for cancelled turn")
	}
	stdio.holdStreamCh = nil

	// 4. Compact / Title / Revert / Fork
	compactOut := coord.RunTurn(context.Background(), &fakeTurnRun{
		stores: stores,
		req:    pluginapi.EngineTurnRequest{TurnID: "t-c", SessionID: "sess-1", EngineID: EngineID, Action: "compact"},
	})
	if compactOut.StopReason != "done" || compactOut.Text != "Compacted conversation" {
		t.Fatalf("unexpected compact result: %+v", compactOut)
	}

	titleOut := coord.RunTurn(context.Background(), &fakeTurnRun{
		stores: stores,
		req:    pluginapi.EngineTurnRequest{TurnID: "t-title", SessionID: "sess-1", EngineID: EngineID, Action: "title", Text: "Help me build Pi plugin"},
	})
	if titleOut.StopReason != "done" || titleOut.Text != "Build Pi Engine" {
		t.Fatalf("unexpected title result: %+v", titleOut)
	}

	revOut := coord.RunTurn(context.Background(), &fakeTurnRun{
		stores: stores,
		req:    pluginapi.EngineTurnRequest{TurnID: "t-rev", SessionID: "sess-1", EngineID: EngineID, Action: "revert", KeepTurns: 1, CWD: turn1.req.CWD},
	})
	if revOut.StopReason != "done" || stdio.revertedTo != "a1" {
		t.Fatalf("expected revert to parent a1, got res=%+v revertedTo=%q", revOut, stdio.revertedTo)
	}

	forkOut := coord.RunTurn(context.Background(), &fakeTurnRun{
		stores: stores,
		req: pluginapi.EngineTurnRequest{
			TurnID:          "t-fork",
			SessionID:       "sess-2",
			SourceSessionID: "sess-1",
			EngineID:        EngineID,
			Action:          "fork",
			KeepTurns:       1,
		},
	})
	if forkOut.StopReason != "done" {
		t.Fatalf("unexpected fork result: %+v", forkOut)
	}
	rawDst, ok, _ := stores["sess-2"].Get(context.Background(), SessionBindingStoreKey)
	if !ok || !strings.Contains(string(rawDst), "pi-forked-session.jsonl") {
		t.Fatalf("expected forked session file persisted in dst store, got %s", string(rawDst))
	}
}

func TestThirdPartyExtensionUIRouterAndCancelSafety(t *testing.T) {
	stdio := newFakePiStdio()
	var uiResps []protocol.ExtensionUIResponse
	var uiMu sync.Mutex

	// 捕获所有回写给 Pi stdin 的 extension_ui_response。
	origWrite := stdio.Write
	_ = origWrite
	recBridge := &uiCaptureStdio{
		fakePiStdio: stdio,
		onUIResp: func(r protocol.ExtensionUIResponse) {
			uiMu.Lock()
			uiResps = append(uiResps, r)
			uiMu.Unlock()
		},
	}
	client, err := protocol.NewClient(protocol.ClientOptions{
		Bridge: recBridge,
		ProcID: "ext-ui-proc",
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer client.Close(nil)

	run := &fakeTurnRun{stores: map[string]*memKV{}}
	var warnings, infos, titles []string
	router := NewExtensionUIRouter(ExtensionUIRouterOptions{
		Run:            run,
		Client:         client,
		Policy:         ApprovalPolicyContext{PermissionMode: "ask", CWD: t.TempDir()},
		OnWarning:      func(msg string) { warnings = append(warnings, msg) },
		OnInfo:         func(msg string) { infos = append(infos, msg) },
		OnSessionTitle: func(title string) { titles = append(titles, title) },
	})

	router.Handle(context.Background(), protocol.ExtensionUIRequest{ID: "n1", Method: protocol.UIMethodNotify, NotifyType: "warning", Message: "Extension rate limited"})
	router.Handle(context.Background(), protocol.ExtensionUIRequest{ID: "n2", Method: protocol.UIMethodNotify, NotifyType: "info", Message: "Extension synced"})
	router.Handle(context.Background(), protocol.ExtensionUIRequest{ID: "t1", Method: protocol.UIMethodSetTitle, Title: "  Refactor Auth Flow  "})
	router.Handle(context.Background(), protocol.ExtensionUIRequest{ID: "d1", Method: protocol.UIMethodSelect, Title: "Choose mode", Options: []string{"fast", "safe"}})
	router.Handle(context.Background(), protocol.ExtensionUIRequest{ID: "d2", Method: protocol.UIMethodInput, Title: "Enter tag", Placeholder: "v1"})
	router.Handle(context.Background(), protocol.ExtensionUIRequest{ID: "d3", Method: protocol.UIMethodEditor, Title: "Edit notes", Prefill: "line1"})
	router.Handle(context.Background(), protocol.ExtensionUIRequest{ID: "d4", Method: protocol.UIMethodConfirm, Title: "Proceed?", Message: "Run custom extension step"})

	// 中止后收到新的对话框请求必须立即返回 cancelled: true，绝不阻塞。
	router.AbortAll()
	router.Handle(context.Background(), protocol.ExtensionUIRequest{ID: "d5", Method: protocol.UIMethodSelect, Title: "After abort", Options: []string{"a"}})

	if len(warnings) != 1 || warnings[0] != "Extension rate limited" {
		t.Fatalf("expected warning routed, got %#v", warnings)
	}
	if len(infos) != 1 || infos[0] != "Extension synced" {
		t.Fatalf("expected info routed, got %#v", infos)
	}
	if len(titles) != 1 || titles[0] != "Refactor Auth Flow" {
		t.Fatalf("expected setTitle routed to session_title, got %#v", titles)
	}

	uiMu.Lock()
	defer uiMu.Unlock()
	if len(uiResps) != 5 {
		t.Fatalf("expected 5 extension_ui_response records, got %d: %+v", len(uiResps), uiResps)
	}
	if uiResps[0].ID != "d1" || uiResps[0].Value != "ok" {
		t.Fatalf("select response mismatch: %+v", uiResps[0])
	}
	if uiResps[3].ID != "d4" || uiResps[3].Confirmed == nil || !*uiResps[3].Confirmed {
		t.Fatalf("confirm response mismatch: %+v", uiResps[3])
	}
	if uiResps[4].ID != "d5" || !uiResps[4].Cancelled {
		t.Fatalf("post-abort dialog must reply cancelled=true, got %+v", uiResps[4])
	}
}

type uiCaptureStdio struct {
	*fakePiStdio
	onUIResp func(protocol.ExtensionUIResponse)
}

func (u *uiCaptureStdio) Write(ctx context.Context, procID string, data []byte) (pluginsdk.ProcessWriteResult, error) {
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var resp protocol.ExtensionUIResponse
		if json.Unmarshal([]byte(line), &resp) == nil && resp.Type == "extension_ui_response" {
			if u.onUIResp != nil {
				u.onUIResp(resp)
			}
		}
	}
	return u.fakePiStdio.Write(ctx, procID, data)
}
