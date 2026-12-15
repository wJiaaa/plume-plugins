package app_test

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/app"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/ui"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
	"github.com/wJiaaa/plume/pkg/uischema"
)

type fakeDirectProc struct {
	stdinR, stdinW *io.PipeReader
	inW            *io.PipeWriter
	outR           *io.PipeReader
	outW           *io.PipeWriter
	errR           *io.PipeReader
	errW           *io.PipeWriter
	cwd            string
	pid            int
	isolated       bool
	writeMu        sync.Mutex
	mu             sync.Mutex
	pendingReq     map[any]chan map[string]any
	waitCh         chan error
	once           sync.Once
}

func newDirectOutputProc(stdout string) *fakeDirectProc {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	p := &fakeDirectProc{stdinR: inR, inW: inW, outR: outR, outW: outW, errR: errR, errW: errW, cwd: "/tmp/iso", pid: 100, waitCh: make(chan error, 1)}
	go func() {
		_, _ = outW.Write([]byte(stdout))
		_ = outW.Close()
		_ = errW.Close()
		p.finish(nil)
	}()
	return p
}

func (p *fakeDirectProc) finish(err error) {
	p.once.Do(func() {
		_ = p.outW.Close()
		_ = p.errW.Close()
		p.waitCh <- err
		close(p.waitCh)
	})
}
func (p *fakeDirectProc) emit(msg any) {
	raw, _ := json.Marshal(msg)
	p.writeMu.Lock()
	_, _ = p.outW.Write(append(raw, '\n'))
	p.writeMu.Unlock()
}
func (p *fakeDirectProc) Stdin() io.WriteCloser         { return p.inW }
func (p *fakeDirectProc) Stdout() io.ReadCloser         { return p.outR }
func (p *fakeDirectProc) Stderr() io.ReadCloser         { return p.errR }
func (p *fakeDirectProc) PID() int                      { return p.pid }
func (p *fakeDirectProc) ResolvedCWD() string           { return p.cwd }
func (p *fakeDirectProc) TempDir() string               { return p.cwd }
func (p *fakeDirectProc) Wait() error                   { return <-p.waitCh }
func (p *fakeDirectProc) CloseStdin() error             { return p.inW.Close() }
func (p *fakeDirectProc) Terminate(time.Duration) error { return p.Kill() }
func (p *fakeDirectProc) Kill() error {
	_ = p.stdinR.Close()
	p.finish(errors.New("killed"))
	return nil
}

type fakeAgyHarness struct {
	mu                sync.Mutex
	seq               int
	procs             []*fakeDirectProc
	lastPromptBlocks  []map[string]any
	lastElicitation   map[string]any
	lastPermOutcome   map[string]any
	cancelReceived    chan string
	cancelPromptReady chan struct{}
	steerReceived     chan string
	cancelPromptID    any
	cancelProc        *fakeDirectProc
	approvalsCount    atomic.Int32
	denyApprove       atomic.Bool
	verPromptCount    atomic.Int32
	usageSubcmdCount  atomic.Int32
}

func newFakeAgyHarness(t *testing.T, wsDir string) (*fakeAgyHarness, *plugintest.Harness, *app.Plugin) {
	t.Helper()
	fake := &fakeAgyHarness{
		cancelReceived:    make(chan string, 4),
		cancelPromptReady: make(chan struct{}, 1),
		steerReceived:     make(chan string, 4),
	}
	srv, plugin, err := app.NewServer(app.Options{
		CommandsWait: 120 * time.Millisecond,
		UsageWait:    30 * time.Millisecond,
		TitleTimeout: 5 * time.Second,
		UsageTimeout: 5 * time.Second,
		Resolve: func(_ context.Context, spec enginekit.ResolveBinarySpec) (enginekit.ResolveResult, error) {
			if spec.Binary == "agy" {
				return enginekit.ResolveResult{Found: true, Path: "/usr/local/bin/agy", Fingerprint: "fp-e2e-1", Platform: "darwin"}, nil
			}
			return enginekit.ResolveResult{Found: false, Platform: "darwin"}, nil
		},
		Spawn: fake.spawnDirect,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	h := plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithCWD(wsDir),
		plugintest.WithSessionID("sess-e2e"),
		plugintest.WithTimeout(10*time.Second),
		plugintest.WithCapabilityHandler(pluginapi.CapMediaRW, func(_ context.Context, _ pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x00, 0x01}
			data, _ := json.Marshal(pluginsdk.MediaObject{
				URI: "media://sess-e2e/img.png", MimeType: "image/png",
				DataBase64: base64.StdEncoding.EncodeToString(pngBytes), Size: int64(len(pngBytes)),
			})
			return pluginapi.CapabilityResult{Data: data}, nil
		}),
		plugintest.WithApproveHandler(func(_ context.Context, _ pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
			fake.approvalsCount.Add(1)
			if fake.denyApprove.Load() {
				return pluginsdk.ApproveResult{Decision: pluginapi.ApproveDecisionDenied}, nil
			}
			return pluginsdk.ApproveResult{Decision: pluginapi.ApproveDecisionAllowOnce}, nil
		}),
		plugintest.WithAskHumanHandler(func(_ context.Context, req pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error) {
			if req.ActionURL != "" {
				return pluginsdk.AskHumanResult{Answered: true, Answer: "我已完成浏览器验证，继续任务"}, nil
			}
			return pluginsdk.AskHumanResult{Answered: true, Answer: "自定义答案X"}, nil
		}),
	)
	t.Cleanup(func() { plugin.DisposeAll() })
	return fake, h, plugin
}

func (f *fakeAgyHarness) spawnDirect(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
	if len(spec.Args) == 1 && spec.Args[0] == "--version" {
		return newDirectOutputProc("agy 1.6.1\n"), nil
	}
	if len(spec.Args) >= 2 && spec.Args[0] == "usage" && spec.Args[1] == "--json" {
		f.usageSubcmdCount.Add(1)
		return newDirectOutputProc(`{"num_turns":0,"command":{"data":{"groups":[{"label":"Gemini","buckets":[{"label":"5 小时配额","remainingFraction":0.82,"windowHours":5}]}]}}}`), nil
	}
	isIso := spec.IsolatedTempDir
	for _, a := range spec.Args {
		if a == "--gemini-dir" {
			isIso = true
		}
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	cwd := spec.CWD
	if cwd == "" {
		cwd = "/tmp/iso"
	}
	f.mu.Lock()
	f.seq++
	proc := &fakeDirectProc{
		stdinR: inR, inW: inW, outR: outR, outW: outW, errR: errR, errW: errW,
		cwd: cwd, pid: 2000 + f.seq, isolated: isIso,
		pendingReq: make(map[any]chan map[string]any), waitCh: make(chan error, 1),
	}
	f.procs = append(f.procs, proc)
	f.mu.Unlock()
	go func() {
		sc := bufio.NewScanner(inR)
		sc.Buffer(make([]byte, 4096), 4*1024*1024)
		for sc.Scan() {
			line := append([]byte(nil), sc.Bytes()...)
			go f.handleACPFrame(proc, line)
		}
		proc.finish(nil)
	}()
	return proc, nil
}

func (f *fakeAgyHarness) handleACPFrame(st *fakeDirectProc, line []byte) {
	var msg map[string]any
	if json.Unmarshal(line, &msg) != nil {
		return
	}
	method, _ := msg["method"].(string)
	if method == "" {
		st.mu.Lock()
		ch := st.pendingReq[msg["id"]]
		delete(st.pendingReq, msg["id"])
		st.mu.Unlock()
		if ch != nil {
			ch <- msg
		}
		return
	}
	id := msg["id"]
	params, _ := msg["params"].(map[string]any)
	switch method {
	case "initialize":
		st.emit(map[string]any{
			"jsonrpc": "2.0", "id": id,
			"result": map[string]any{
				"protocolVersion": 1,
				"agentCapabilities": map[string]any{
					"promptCapabilities": map[string]any{"image": true, "embeddedContext": true},
				},
				"_meta": map[string]any{
					"antigravity": map[string]any{
						"capabilities": map[string]any{"systemPrompt": map[string]any{"append": true}},
					},
				},
			},
		})
	case "session/new":
		sessID := "native-sess-1"
		if st.isolated {
			sessID = "temp-sess-1"
		}
		st.emit(map[string]any{
			"jsonrpc": "2.0", "id": id,
			"result": map[string]any{
				"sessionId": sessID,
				"modes": map[string]any{
					"currentModeId":  "default",
					"availableModes": []any{map[string]any{"id": "default"}, map[string]any{"id": "plan"}},
				},
				"configOptions": []any{
					map[string]any{"id": "mode", "category": "mode", "currentValue": "default", "options": []any{map[string]any{"value": "default"}, map[string]any{"value": "plan"}}},
					map[string]any{"id": "model", "category": "model", "currentValue": "gemini-2.5-pro", "options": []any{
						map[string]any{"value": "gemini-2.5-pro", "name": "Gemini 2.5 Pro"},
						map[string]any{"value": "claude-sonnet", "name": "Claude Sonnet"},
					}},
				},
			},
		})
		st.emit(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": sessID, "update": map[string]any{"sessionUpdate": "usage_update", "used": 10, "size": 500000}}})
		st.emit(map[string]any{
			"jsonrpc": "2.0", "method": "session/update",
			"params": map[string]any{
				"sessionId": sessID,
				"update": map[string]any{
					"sessionUpdate": "available_commands_update",
					"availableCommands": []any{
						map[string]any{"name": "plan", "description": "Plan"},
						map[string]any{"name": "logout", "description": "Logout"},
						map[string]any{"name": "compact", "input": map[string]any{"hint": "[focus]"}},
					},
				},
			},
		})
	case "session/resume":
		st.emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"sessionId": params["sessionId"]}})
	case "session/set_mode", "session/set_config_option":
		st.emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"configOptions": []any{}}})
	case "session/cancel":
		sid, _ := params["sessionId"].(string)
		f.cancelReceived <- sid
		f.mu.Lock()
		cid, cproc := f.cancelPromptID, f.cancelProc
		f.cancelPromptID = nil
		f.mu.Unlock()
		if cid != nil && cproc == st {
			st.emit(map[string]any{"jsonrpc": "2.0", "id": cid, "result": map[string]any{"stopReason": "cancelled"}})
		}
	case "session/prompt":
		f.handleMockPrompt(st, id, params)
	}
}

func (f *fakeAgyHarness) callClient(st *fakeDirectProc, reqID, method string, params any) map[string]any {
	ch := make(chan map[string]any, 1)
	st.mu.Lock()
	st.pendingReq[reqID] = ch
	st.mu.Unlock()
	st.emit(map[string]any{"jsonrpc": "2.0", "id": reqID, "method": method, "params": params})
	select {
	case resp := <-ch:
		return resp
	case <-time.After(3 * time.Second):
		return nil
	}
}

func (f *fakeAgyHarness) handleMockPrompt(st *fakeDirectProc, id any, params map[string]any) {
	sid, _ := params["sessionId"].(string)
	rawBlocks, _ := params["prompt"].([]any)
	var blocks []map[string]any
	var text string
	for _, b := range rawBlocks {
		if m, ok := b.(map[string]any); ok {
			blocks = append(blocks, m)
			if m["type"] == "text" {
				text += fmt.Sprint(m["text"])
			}
		}
	}
	f.mu.Lock()
	f.lastPromptBlocks = blocks
	f.mu.Unlock()

	switch {
	case st.isolated:
		st.emit(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": sid, "update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"text": "标题：「隔离标题」"}}}})
		st.emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
	case strings.Contains(text, "FULL_FLOW"):
		st.emit(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": sid, "update": map[string]any{"sessionUpdate": "agent_thought_chunk", "content": map[string]any{"text": "思考中"}}}})
		st.emit(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": sid, "update": map[string]any{"sessionUpdate": "session_info_update", "title": "被动标题"}}})
		st.emit(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": sid, "update": map[string]any{
			"sessionUpdate": "tool_call", "toolCallId": "edit-1", "toolName": "edit_file", "kind": "edit", "status": "completed",
			"rawInput": map[string]any{"Path": "a.go", "Target": "old", "Replacement": "new"},
			"content":  []any{map[string]any{"type": "diff", "path": "a.go", "oldText": "old", "newText": "new"}},
		}}})
		st.emit(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": sid, "update": map[string]any{
			"sessionUpdate": "tool_call", "toolCallId": "loc-only-1", "toolName": "read_file", "kind": "read", "status": "in_progress",
			"locations": []any{map[string]any{"path": "README.md"}},
		}}})
		st.emit(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": sid, "update": map[string]any{
			"sessionUpdate": "tool_call_update", "toolCallId": "loc-only-1", "status": "completed", "rawOutput": "ok",
		}}})
		st.emit(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": sid, "update": map[string]any{
			"sessionUpdate": "tool_call", "toolCallId": "11111111-2222-3333-4444-555555555555:call-1", "toolName": "read_file", "status": "completed",
			"locations": []any{map[string]any{"path": "child.txt"}},
		}}})
		st.emit(map[string]any{"jsonrpc": "2.0", "method": "antigravity/session/child_update", "params": map[string]any{
			"rootSessionId": sid, "childSessionId": "11111111-2222-3333-4444-555555555555", "status": "completed", "summary": "已完成",
		}})
		_ = f.callClient(st, "perm-env", "session/request_permission", map[string]any{
			"sessionId": sid,
			"toolCall":  map[string]any{"toolCallId": "env-1", "kind": "read", "locations": []any{map[string]any{"path": ".env"}}},
			"options":   []any{map[string]any{"optionId": "allow-once", "name": "允许", "kind": "allow_once"}},
		})
		elResp := f.callClient(st, "el-1", "elicitation/create", map[string]any{
			"sessionId": sid,
			"requestedSchema": map[string]any{
				"properties": map[string]any{
					"q1":       map[string]any{"type": "string", "title": "选型", "enum": []any{"选项A"}},
					"q1_other": map[string]any{"type": "string"},
				},
			},
		})
		f.mu.Lock()
		f.lastElicitation = elResp
		f.mu.Unlock()
		st.emit(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": sid, "update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"text": "主流程完成"}}}})
		st.emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
	case strings.Contains(text, "DENY_PERM"):
		resp := f.callClient(st, "perm-ro", "session/request_permission", map[string]any{
			"sessionId": sid,
			"toolCall":  map[string]any{"toolCallId": "edit-ro", "kind": "edit", "locations": []any{map[string]any{"path": "a.go"}}},
			"options": []any{
				map[string]any{"optionId": "allow-once", "name": "允许", "kind": "allow_once"},
				map[string]any{"optionId": "reject-once", "name": "拒绝", "kind": "reject_once"},
			},
		})
		f.mu.Lock()
		f.lastPermOutcome = resp
		f.mu.Unlock()
		st.emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
	case strings.HasPrefix(text, "/compact"):
		st.emit(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": sid, "update": map[string]any{"sessionUpdate": "usage_update", "used": 99999, "size": 500000, "compactionUsageIsStale": true}}})
		st.emit(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": sid, "update": map[string]any{"sessionUpdate": "usage_update", "used": 1200, "size": 500000}}})
		st.emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
	case strings.Contains(text, "TRIGGER_3501"):
		f.verPromptCount.Add(1)
		errMsg := `Verification required (#3501): {"validation_url":"https://accounts.google.com/signin/continue?plt=TOK1\u0026continue=https%3A%2F%2Fdevelopers.google.com%2Fgemini-code-assist%2Fauth%2Fauth_success_gemini"}`
		st.emit(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32000, "message": errMsg}})
	case strings.Contains(text, "Account verification succeeded"):
		f.verPromptCount.Add(1)
		st.emit(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": sid, "update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"text": "验证后继续完成"}}}})
		st.emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
	case strings.Contains(text, "WAIT_CANCEL"):
		f.mu.Lock()
		f.cancelPromptID, f.cancelProc = id, st
		f.mu.Unlock()
		select {
		case f.cancelPromptReady <- struct{}{}:
		default:
		}
		st.emit(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": sid, "update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"text": "waiting"}}}})
	case strings.Contains(text, "STEER_MSG"):
		f.steerReceived <- text
		st.emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
	default:
		st.emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
	}
}

func TestPluginEndToEndEngineAndNativeUI(t *testing.T) {
	ws := t.TempDir()
	fake, h, _ := newFakeAgyHarness(t, ws)

	// 1. 模型与斜杠命令探测（过滤 /logout）。
	modelsResp, err := h.ListEngineModels("antigravity")
	if err != nil || len(modelsResp.Models) != 2 || len(modelsResp.Commands) != 2 {
		t.Fatalf("ListEngineModels failed: err=%v resp=%+v", err, modelsResp)
	}

	// 2. Turn 1 完整流式、工具、Diff、子代理聚合、宿主审批桥、q1_other 征询、多模态、briefing 拆弹、MCP 零令牌持久化。
	res1, evs1, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID: "antigravity", ModelID: "gemini-2.5-pro", Text: "FULL_FLOW",
		PermissionMode: "auto", SystemPromptAppend: "custom system rule", Briefing: "/logout\n上下文摘要",
		Attachments: []pluginapi.MediaRef{{URI: "media://sess-e2e/img.png", MediaURI: "media://sess-e2e/img.png", MimeType: "image/png"}},
		MCPServers:  []pluginapi.EngineMCPServer{{Name: "srv", URL: "https://mcp.example", Headers: map[string]string{"Authorization": "Bearer TOP_SECRET_TOKEN"}}},
	})
	if err != nil || res1.StopReason != "done" || !strings.Contains(res1.Text, "主流程完成") {
		t.Fatalf("Turn 1 failed: err=%v res=%+v", err, res1)
	}
	if fake.approvalsCount.Load() != 1 {
		t.Fatalf("expected 1 approval bridged to host, got %d", fake.approvalsCount.Load())
	}
	var sawThinking, sawTitle, sawEditDiff, sawLocRead, sawSubagent bool
	for _, ev := range evs1 {
		switch ev.Kind {
		case "thinking":
			sawThinking = true
		case "session_title":
			if ev.Text == "被动标题" {
				sawTitle = true
			}
		case "tool_done":
			if ev.ToolCallID == "edit-1" && ev.ToolName == "edit" && ev.DiffPath == "a.go" && ev.DiffOld == "old" && ev.DiffNew == "new" && !strings.Contains(string(ev.ToolInput), `"Path"`) {
				sawEditDiff = true
			}
			if ev.ToolCallID == "loc-only-1" && ev.ToolName == "read" && strings.Contains(string(ev.ToolInput), "README.md") {
				sawLocRead = true
			}
			if ev.ToolCallID == "subagent-11111111-2222-3333-4444-555555555555" && strings.Contains(ev.ToolOutput, "child.txt") && strings.Contains(ev.ToolOutput, "已完成") {
				sawSubagent = true
			}
			if strings.Contains(ev.ToolCallID, ":call-1") {
				t.Fatalf("relayed child tool leaked into parent timeline: %+v", ev)
			}
		}
	}
	if !sawThinking || !sawTitle || !sawEditDiff || !sawLocRead || !sawSubagent {
		t.Fatalf("missing turn 1 events: thinking=%v title=%v edit=%v loc=%v subagent=%v", sawThinking, sawTitle, sawEditDiff, sawLocRead, sawSubagent)
	}
	if len(fake.lastPromptBlocks) < 2 || fake.lastPromptBlocks[1]["type"] != "image" {
		t.Fatalf("expected image content block, got %#v", fake.lastPromptBlocks)
	}
	if !strings.Contains(fmt.Sprint(fake.lastPromptBlocks[0]["text"]), "\u200B/logout") {
		t.Fatalf("expected defused /logout in briefing: %#v", fake.lastPromptBlocks[0]["text"])
	}
	rawSess, ok := h.SessionStoreValue("sess-e2e", "acp_session")
	if !ok || strings.Contains(string(rawSess), "TOP_SECRET_TOKEN") {
		t.Fatalf("persisted session missing or leaked token: ok=%v raw=%s", ok, string(rawSess))
	}
	elRes, _ := fake.lastElicitation["result"].(map[string]any)
	elContent, _ := elRes["content"].(map[string]any)
	if elContent["q1_other"] != "自定义答案X" || elContent["q1"] != nil {
		t.Fatalf("unexpected elicitation content: %#v", fake.lastElicitation)
	}

	// 3. /compact、隔离标题、#3501 验证续跑、宿主拒绝审批桥回传 reject-once、/logout 拦截。
	compRes, compEvs, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: "antigravity", Action: "compact", Text: "聚焦架构"})
	if err != nil || compRes.StopReason != "done" || len(compEvs) != 1 || compEvs[0].Kind != "compaction" || compEvs[0].UsedTokens != 0 || compEvs[0].WindowTokens != 500000 {
		t.Fatalf("compact failed: err=%v res=%+v evs=%+v", err, compRes, compEvs)
	}
	if len(fake.lastPromptBlocks) != 1 || fake.lastPromptBlocks[0]["text"] != "/compact" {
		t.Fatalf("compact must send bare '/compact', got %#v", fake.lastPromptBlocks)
	}
	fake.mu.Lock()
	seqBefore := fake.seq
	fake.mu.Unlock()
	skipTitleRes, skipTitleEvs, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: "antigravity", Action: "title", Text: "帮我查 bug"})
	fake.mu.Lock()
	seqAfter := fake.seq
	fake.mu.Unlock()
	if err != nil || skipTitleRes.StopReason != "done" || skipTitleRes.Text != "" || len(skipTitleEvs) != 0 || seqAfter != seqBefore {
		t.Fatalf("default native_only title must skip spawning: err=%v res=%+v seq=%d->%d", err, skipTitleRes, seqBefore, seqAfter)
	}

	// 开启 dedicated 自动标题模式并触发隔离标题。
	dedPayload, _ := json.Marshal(uischema.ActionEvent{
		DocumentID: ui.SettingsSlotID, Slot: uischema.SlotNativeSettings, Revision: 1, ActionID: ui.ActionSaveSettings,
		Values: map[string]json.RawMessage{ui.FieldAutoTitleMode: json.RawMessage(`"dedicated"`)},
	})
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{SurfaceID: ui.SettingsSlotID, SlotID: ui.SettingsSlotID, ActionID: ui.ActionSaveSettings, Payload: dedPayload}); err != nil {
		t.Fatalf("saveSettings autoTitleMode=dedicated failed: %v", err)
	}
	titleRes, titleEvs, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: "antigravity", Action: "title", Text: "帮我查 bug"})
	if err != nil || titleRes.Text != "隔离标题" || len(titleEvs) != 1 || titleEvs[0].Kind != "session_title" {
		t.Fatalf("title failed: err=%v res=%+v evs=%+v", err, titleRes, titleEvs)
	}
	verRes, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: "antigravity", Text: "TRIGGER_3501"})
	if err != nil || verRes.StopReason != "done" || !strings.Contains(verRes.Text, "验证后继续完成") || fake.verPromptCount.Load() != 2 {
		t.Fatalf("#3501 verification recovery failed: err=%v res=%+v count=%d", err, verRes, fake.verPromptCount.Load())
	}

	fake.denyApprove.Store(true)
	roRes, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: "antigravity", Text: "DENY_PERM", ReadOnly: true, ResetSession: true})
	fake.denyApprove.Store(false)
	if err != nil || roRes.StopReason != "done" {
		t.Fatalf("DENY_PERM failed: err=%v res=%+v", err, roRes)
	}
	if !strings.Contains(fmt.Sprint(fake.lastPermOutcome), "reject-once") {
		t.Fatalf("expected denied approval bridged as reject-once, got %#v", fake.lastPermOutcome)
	}

	logoutRes, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: "antigravity", Text: "/logout"})
	if err != nil || logoutRes.StopReason != "error" {
		t.Fatalf("expected /logout blocked, got err=%v res=%+v", err, logoutRes)
	}

	// 4. Steer + Cancel 并发回合验证。
	turnDone := make(chan pluginapi.EngineTurnResult, 1)
	go func() {
		r, _, _ := h.RunEngineTurn(pluginapi.EngineTurnRequest{TurnID: "turn-cancel", EngineID: "antigravity", Text: "WAIT_CANCEL"})
		turnDone <- r
	}()
	<-fake.cancelPromptReady
	if resp, err := h.SteerEngineTurn(pluginapi.EngineTurnSteerRequest{TurnID: "turn-cancel", EngineID: "antigravity", Text: "STEER_MSG"}); err != nil || !resp.Accepted {
		t.Fatalf("SteerEngineTurn failed: err=%v resp=%+v", err, resp)
	}
	<-fake.steerReceived
	if err := h.CancelEngineTurn(pluginapi.EngineTurnCancelBody{TurnID: "turn-cancel"}); err != nil {
		t.Fatalf("CancelEngineTurn: %v", err)
	}
	<-fake.cancelReceived
	if r := <-turnDone; r.StopReason != "aborted" {
		t.Fatalf("expected aborted stopReason, got %+v", r)
	}

	// 5. 纯 Go 原生 UI（5 槽位 native_settings + rail_meter）与手动配额查询。
	if err := h.MountUI(pluginapi.UIMountRequest{SurfaceID: ui.SettingsSlotID, SlotID: ui.SettingsSlotID, Kind: pluginapi.UISlotNativeSettings}); err != nil {
		t.Fatalf("MountUI native_settings: %v", err)
	}
	if err := h.MountUI(pluginapi.UIMountRequest{SurfaceID: ui.RailMeterSlotID, SlotID: ui.RailMeterSlotID, Kind: pluginapi.UISlotRailMeter}); err != nil {
		t.Fatalf("MountUI rail_meter: %v", err)
	}
	badPayload, _ := json.Marshal(uischema.ActionEvent{
		DocumentID: ui.SettingsSlotID, Slot: uischema.SlotNativeSettings, Revision: 1, ActionID: ui.ActionSaveSettings,
		Values: map[string]json.RawMessage{ui.FieldOverridePath: json.RawMessage(`"relative/agy"`)},
	})
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{SurfaceID: ui.SettingsSlotID, SlotID: ui.SettingsSlotID, ActionID: ui.ActionSaveSettings, Payload: badPayload}); err != nil {
		t.Fatalf("TriggerUIAction bad save: %v", err)
	}
	goodPayload, _ := json.Marshal(uischema.ActionEvent{
		DocumentID: ui.SettingsSlotID, Slot: uischema.SlotNativeSettings, Revision: 2, ActionID: ui.ActionSaveSettings,
		Values: map[string]json.RawMessage{
			ui.FieldOverridePath:       json.RawMessage(`"/usr/local/bin/agy"`),
			ui.FieldOverridePathGemini: json.RawMessage(`"/usr/local/bin/gemini"`),
			ui.FieldAutoTitleMode:      json.RawMessage(`"native_only"`),
		},
	})
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{SurfaceID: ui.SettingsSlotID, SlotID: ui.SettingsSlotID, ActionID: ui.ActionSaveSettings, Payload: goodPayload}); err != nil {
		t.Fatalf("TriggerUIAction good save: %v", err)
	}
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{SurfaceID: ui.RailMeterSlotID, SlotID: ui.RailMeterSlotID, ActionID: ui.RailMeterRefreshActionID}); err != nil {
		t.Fatalf("TriggerUIAction rail_meter refresh: %v", err)
	}
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{SurfaceID: ui.SettingsSlotID, SlotID: ui.SettingsSlotID, ActionID: ui.ActionRefreshModels}); err != nil {
		t.Fatalf("TriggerUIAction refresh_models: %v", err)
	}
	pubs := h.PublishedUIs()
	if len(pubs) < 5 {
		t.Fatalf("expected >=5 published native UI docs, got %d", len(pubs))
	}
	for i, pub := range pubs {
		if _, err := uischema.DecodeDocument(pub.Document); err != nil {
			t.Fatalf("published doc #%d (%s) invalid: %v", i, pub.SurfaceID, err)
		}
	}
	if _, rpcErr := h.CallUIRPC(pluginapi.UIRPCRequest{SurfaceID: ui.SettingsSlotID, Method: "getStatus"}); rpcErr == nil {
		t.Fatal("expected legacy ui.rpc getStatus to be unsupported")
	}
	deadline := time.Now().Add(3 * time.Second)
	for fake.usageSubcmdCount.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if fake.usageSubcmdCount.Load() == 0 {
		t.Fatal("expected agy >= 1.5.22 to invoke `agy usage --json` subcommand")
	}
}
