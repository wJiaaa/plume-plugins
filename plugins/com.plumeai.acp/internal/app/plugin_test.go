package app_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/app"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/ui"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
	"github.com/wJiaaa/plume/pkg/uischema"
)

type mockProcState struct {
	id         string
	args       []string
	tempDir    bool
	buf        bytes.Buffer
	pendingReq map[any]chan map[string]any
}

type fakeAgyHarness struct {
	mu                sync.Mutex
	h                 *plugintest.Harness
	seq               int
	procs             map[string]*mockProcState
	seenMethods       []string
	lastSessionNew    map[string]any
	lastPromptBlocks  []map[string]any
	lastElicitation   map[string]any
	cancelReceived    chan string
	cancelPromptReady chan struct{}
	steerReceived     chan string
	cancelPromptID    any
	cancelProcID      string
	approvalsCount    atomic.Int32
	askHumanReqs      []pluginsdk.AskHumanRequest
	verPromptCount    atomic.Int32
	usageSubcmdCount  atomic.Int32
}

func newFakeAgyHarness(t *testing.T, wsDir string) (*fakeAgyHarness, *plugintest.Harness, *app.Plugin) {
	t.Helper()
	srv, plugin, err := app.NewServer(app.Options{
		CommandsWait: 120 * time.Millisecond,
		UsageWait:    30 * time.Millisecond,
		TitleTimeout: 5 * time.Second,
		UsageTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	fake := &fakeAgyHarness{
		procs:             make(map[string]*mockProcState),
		cancelReceived:    make(chan string, 4),
		cancelPromptReady: make(chan struct{}, 1),
		steerReceived:     make(chan string, 4),
	}

	h := plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithCWD(wsDir),
		plugintest.WithSessionID("sess-e2e"),
		plugintest.WithTimeout(10*time.Second),
		plugintest.WithProcessStdioHandler(fake.handleProcessStdio),
		plugintest.WithCapabilityHandler(pluginapi.CapMediaRW, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			data, _ := json.Marshal(pluginsdk.MediaObject{
				URI:        "media://sess-e2e/img.png",
				MimeType:   "image/png",
				DataBase64: base64.StdEncoding.EncodeToString([]byte("fakepng")),
				Size:       7,
			})
			return pluginapi.CapabilityResult{Data: data}, nil
		}),
		plugintest.WithApproveHandler(func(_ context.Context, _ pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
			fake.approvalsCount.Add(1)
			return pluginsdk.ApproveResult{Approved: true}, nil
		}),
		plugintest.WithAskHumanHandler(func(_ context.Context, req pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error) {
			fake.mu.Lock()
			fake.askHumanReqs = append(fake.askHumanReqs, req)
			fake.mu.Unlock()
			if req.ActionURL != "" {
				return pluginsdk.AskHumanResult{Answered: true, Answer: "我已完成浏览器验证，继续任务"}, nil
			}
			return pluginsdk.AskHumanResult{Answered: true, Answer: "自定义答案X"}, nil
		}),
	)
	fake.h = h
	t.Cleanup(func() { plugin.DisposeAll() })
	return fake, h, plugin
}

func (f *fakeAgyHarness) emitStdout(procID string, msg any) {
	raw, _ := json.Marshal(msg)
	raw = append(raw, '\n')
	_ = f.h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{
		ProcID:     procID,
		Kind:       "stdout",
		DataBase64: base64.StdEncoding.EncodeToString(raw),
	})
}

func (f *fakeAgyHarness) handleProcessStdio(_ context.Context, action string, raw json.RawMessage) (json.RawMessage, error) {
	switch action {
	case "resolve":
		return json.Marshal(map[string]any{
			"found":         true,
			"path":          "/usr/local/bin/agy",
			"fingerprint":   "fp-e2e-1",
			"platform":      "darwin",
			"protectedDirs": []string{"/protected/host"},
		})
	case "spawn":
		var req pluginsdk.ProcessSpawnRequest
		_ = json.Unmarshal(raw, &req)
		f.mu.Lock()
		f.seq++
		pid := fmt.Sprintf("proc-%d", f.seq)
		isIsolated := req.TempDir
		for _, a := range req.Args {
			if a == "--gemini-dir" {
				isIsolated = true
				break
			}
		}
		st := &mockProcState{id: pid, args: req.Args, tempDir: isIsolated, pendingReq: make(map[any]chan map[string]any)}
		f.procs[pid] = st
		f.mu.Unlock()

		// --version 或配额查询子进程直接输出结果并退出。
		if len(req.Args) == 1 && req.Args[0] == "--version" {
			go func() {
				_ = f.h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: pid, Kind: "stdout", DataBase64: base64.StdEncoding.EncodeToString([]byte("agy 1.6.1\n"))})
				_ = f.h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: pid, Kind: "exit", ExitCode: 0})
			}()
		} else if len(req.Args) >= 2 && req.Args[0] == "usage" && req.Args[1] == "--json" {
			f.usageSubcmdCount.Add(1)
			go func() {
				usageJSON := `{"num_turns":0,"command":{"data":{"groups":[{"label":"Gemini","buckets":[{"label":"5 小时配额","remainingFraction":0.82,"windowHours":5},{"label":"每周配额","remainingFraction":0.64,"windowHours":168}]}]}}}`
				_ = f.h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: pid, Kind: "stdout", DataBase64: base64.StdEncoding.EncodeToString([]byte(usageJSON))})
				_ = f.h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: pid, Kind: "exit", ExitCode: 0})
			}()
		}
		return json.Marshal(pluginsdk.ProcessSpawnResult{ProcID: pid, PID: 2000 + f.seq, ResolvedCWD: "/tmp/iso"})

	case "write":
		var req struct {
			ProcID     string `json:"procId"`
			DataBase64 string `json:"dataBase64"`
		}
		_ = json.Unmarshal(raw, &req)
		chunk, _ := base64.StdEncoding.DecodeString(req.DataBase64)
		f.mu.Lock()
		st := f.procs[req.ProcID]
		if st == nil {
			f.mu.Unlock()
			return json.Marshal(pluginsdk.ProcessWriteResult{BytesWritten: len(chunk)})
		}
		st.buf.Write(chunk)
		var lines [][]byte
		for {
			idx := bytes.IndexByte(st.buf.Bytes(), '\n')
			if idx < 0 {
				break
			}
			lines = append(lines, append([]byte(nil), st.buf.Bytes()[:idx]...))
			st.buf.Next(idx + 1)
		}
		f.mu.Unlock()
		for _, line := range lines {
			go f.handleACPFrame(st, line)
		}
		return json.Marshal(pluginsdk.ProcessWriteResult{BytesWritten: len(chunk)})

	case "kill":
		var req struct {
			ProcID string `json:"procId"`
		}
		_ = json.Unmarshal(raw, &req)
		go func() {
			_ = f.h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: req.ProcID, Kind: "exit", ExitCode: 0})
		}()
		return json.Marshal(pluginsdk.ProcessKillResult{OK: true, Exited: true})

	default:
		return json.RawMessage(`{}`), nil
	}
}

func (f *fakeAgyHarness) handleACPFrame(st *mockProcState, line []byte) {
	var msg map[string]any
	if json.Unmarshal(line, &msg) != nil {
		return
	}
	method, _ := msg["method"].(string)
	if method == "" {
		// 来自插件的对入站请求的响应（permission / elicitation）。
		f.mu.Lock()
		ch := st.pendingReq[msg["id"]]
		delete(st.pendingReq, msg["id"])
		f.mu.Unlock()
		if ch != nil {
			ch <- msg
		}
		return
	}
	f.mu.Lock()
	f.seenMethods = append(f.seenMethods, method)
	f.mu.Unlock()

	id := msg["id"]
	params, _ := msg["params"].(map[string]any)
	switch method {
	case "initialize":
		f.emitStdout(st.id, map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"result": map[string]any{
				"protocolVersion": 1,
				"_meta": map[string]any{
					"antigravity": map[string]any{
						"capabilities": map[string]any{
							"systemPrompt": map[string]any{"append": true},
						},
					},
				},
			},
		})

	case "session/new":
		f.mu.Lock()
		f.lastSessionNew = params
		f.mu.Unlock()
		sessID := "native-sess-1"
		if st.tempDir {
			sessID = "temp-sess-1"
		}
		f.emitStdout(st.id, map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"result": map[string]any{
				"sessionId": sessID,
				"modes": map[string]any{
					"currentModeId":  "default",
					"availableModes": []any{map[string]any{"id": "default"}, map[string]any{"id": "plan"}},
				},
				"configOptions": []any{
					map[string]any{
						"id": "mode", "category": "mode", "currentValue": "default",
						"options": []any{map[string]any{"value": "default"}, map[string]any{"value": "plan"}},
					},
					map[string]any{
						"id": "model", "category": "model", "currentValue": "gemini-2.5-pro",
						"options": []any{
							map[string]any{"value": "gemini-2.5-pro", "name": "Gemini 2.5 Pro"},
							map[string]any{"value": "claude-sonnet", "name": "Claude Sonnet"},
						},
					},
					map[string]any{
						"id": "thought_level", "category": "thought_level", "currentValue": "medium",
						"options": []any{map[string]any{"value": "low"}, map[string]any{"value": "medium"}, map[string]any{"value": "high"}},
					},
				},
			},
		})
		f.emitStdout(st.id, map[string]any{
			"jsonrpc": "2.0", "method": "session/update",
			"params": map[string]any{"sessionId": sessID, "update": map[string]any{"sessionUpdate": "usage_update", "used": 10, "size": 500000}},
		})
		f.emitStdout(st.id, map[string]any{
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
		sid, _ := params["sessionId"].(string)
		f.emitStdout(st.id, map[string]any{
			"jsonrpc": "2.0", "id": id,
			"result": map[string]any{"sessionId": sid},
		})

	case "session/set_mode", "session/set_config_option":
		f.emitStdout(st.id, map[string]any{
			"jsonrpc": "2.0", "id": id,
			"result": map[string]any{
				"configOptions": []any{
					map[string]any{
						"id": "thought_level", "category": "thought_level", "currentValue": "high",
						"options": []any{map[string]any{"value": "low"}, map[string]any{"value": "high"}},
					},
				},
			},
		})

	case "session/cancel":
		sid, _ := params["sessionId"].(string)
		f.cancelReceived <- sid
		f.mu.Lock()
		cid, cproc := f.cancelPromptID, f.cancelProcID
		f.cancelPromptID = nil
		f.mu.Unlock()
		if cid != nil && cproc == st.id {
			f.emitStdout(st.id, map[string]any{"jsonrpc": "2.0", "id": cid, "result": map[string]any{"stopReason": "cancelled"}})
		}

	case "session/prompt":
		f.handleMockPrompt(st, id, params)
	}
}

func (f *fakeAgyHarness) callClient(st *mockProcState, reqID, method string, params any) map[string]any {
	ch := make(chan map[string]any, 1)
	f.mu.Lock()
	st.pendingReq[reqID] = ch
	f.mu.Unlock()
	f.emitStdout(st.id, map[string]any{"jsonrpc": "2.0", "id": reqID, "method": method, "params": params})
	select {
	case resp := <-ch:
		return resp
	case <-time.After(3 * time.Second):
		return nil
	}
}

func (f *fakeAgyHarness) handleMockPrompt(st *mockProcState, id any, params map[string]any) {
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
	case st.tempDir:
		// 隔离标题生成模式。
		f.emitStdout(st.id, map[string]any{
			"jsonrpc": "2.0", "method": "session/update",
			"params": map[string]any{"sessionId": sid, "update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"text": "标题：「沙箱隔离标题」"}}},
		})
		f.emitStdout(st.id, map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})

	case strings.Contains(text, "FULL_FLOW"):
		f.emitStdout(st.id, map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": sid, "update": map[string]any{"sessionUpdate": "agent_thought_chunk", "content": map[string]any{"text": "思考中"}}}})
		f.emitStdout(st.id, map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": sid, "update": map[string]any{"sessionUpdate": "session_info_update", "title": "被动标题"}}})
		// 1) edit_file + PascalCase + diff
		f.emitStdout(st.id, map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": sid, "update": map[string]any{
			"sessionUpdate": "tool_call", "toolCallId": "edit-1", "toolName": "edit_file", "kind": "edit", "status": "completed",
			"rawInput": map[string]any{"Path": "a.go", "Target": "old", "Replacement": "new"},
			"content":  []any{map[string]any{"type": "diff", "path": "a.go", "oldText": "old", "newText": "new"}},
		}}})
		// 2) location-only read_file
		f.emitStdout(st.id, map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": sid, "update": map[string]any{
			"sessionUpdate": "tool_call", "toolCallId": "loc-only-1", "toolName": "read_file", "kind": "read", "status": "in_progress",
			"locations": []any{map[string]any{"path": "README.md"}},
		}}})
		f.emitStdout(st.id, map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": sid, "update": map[string]any{
			"sessionUpdate": "tool_call_update", "toolCallId": "loc-only-1", "status": "completed", "rawOutput": "ok",
		}}})
		// 3) relayed subagent tool + child_update
		f.emitStdout(st.id, map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": sid, "update": map[string]any{
			"sessionUpdate": "tool_call", "toolCallId": "11111111-2222-3333-4444-555555555555:call-1", "toolName": "read_file", "status": "completed",
			"locations": []any{map[string]any{"path": "child.txt"}},
		}}})
		f.emitStdout(st.id, map[string]any{"jsonrpc": "2.0", "method": "antigravity/session/child_update", "params": map[string]any{
			"rootSessionId": sid, "childSessionId": "11111111-2222-3333-4444-555555555555", "status": "completed", "summary": "已完成",
		}})
		// 4) .env 触发审批
		_ = f.callClient(st, "perm-env", "session/request_permission", map[string]any{
			"sessionId": sid,
			"toolCall":  map[string]any{"toolCallId": "env-1", "kind": "read", "locations": []any{map[string]any{"path": ".env"}}},
			"options":   []any{map[string]any{"optionId": "allow-once", "name": "允许", "kind": "allow_once"}},
		})
		// 5) elicitation q1 + q1_other
		elResp := f.callClient(st, "el-1", "elicitation/create", map[string]any{
			"sessionId": sid,
			"requestedSchema": map[string]any{
				"properties": map[string]any{
					"q1":       map[string]any{"title": "选型", "enum": []any{"选项A"}},
					"q1_other": map[string]any{"type": "string"},
				},
			},
		})
		f.mu.Lock()
		f.lastElicitation = elResp
		f.mu.Unlock()
		f.emitStdout(st.id, map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": sid, "update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"text": "主流程完成"}}}})
		f.emitStdout(st.id, map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})

	case strings.Contains(text, "READONLY_TEST"):
		_ = f.callClient(st, "perm-ro", "session/request_permission", map[string]any{
			"sessionId": sid,
			"toolCall":  map[string]any{"toolCallId": "edit-ro", "kind": "edit", "locations": []any{map[string]any{"path": "a.go"}}},
			"options":   []any{map[string]any{"optionId": "allow-once", "name": "允许", "kind": "allow_once"}},
		})
		f.emitStdout(st.id, map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})

	case strings.HasPrefix(text, "/compact"):
		f.emitStdout(st.id, map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": sid, "update": map[string]any{"sessionUpdate": "usage_update", "used": 99999, "size": 500000, "compactionUsageIsStale": true}}})
		f.emitStdout(st.id, map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": sid, "update": map[string]any{"sessionUpdate": "usage_update", "used": 1200, "size": 500000}}})
		f.emitStdout(st.id, map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})

	case strings.Contains(text, "TRIGGER_3501"):
		f.verPromptCount.Add(1)
		errMsg := `Verification required (#3501): {"validation_url":"https://accounts.google.com/signin/continue?plt=TOK1\u0026continue=https%3A%2F%2Fdevelopers.google.com%2Fgemini-code-assist%2Fauth%2Fauth_success_gemini"}`
		f.emitStdout(st.id, map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32000, "message": errMsg}})

	case strings.Contains(text, "Account verification succeeded"):
		f.verPromptCount.Add(1)
		f.emitStdout(st.id, map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": sid, "update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"text": "验证后继续完成"}}}})
		f.emitStdout(st.id, map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})

	case strings.Contains(text, "WAIT_CANCEL"):
		f.mu.Lock()
		f.cancelPromptID = id
		f.cancelProcID = st.id
		f.mu.Unlock()
		select {
		case f.cancelPromptReady <- struct{}{}:
		default:
		}
		f.emitStdout(st.id, map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": sid, "update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"text": "waiting"}}}})

	case strings.Contains(text, "STEER_MSG"):
		f.steerReceived <- text
		f.emitStdout(st.id, map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})

	default:
		f.emitStdout(st.id, map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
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

	// 2. Turn 1 完整流式、工具、Diff、子代理聚合、.env 审批、q1_other 征询、多模态、systemPromptAppend、briefing 拆弹、MCP 零令牌持久化。
	res1, evs1, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID:           "antigravity",
		ModelID:            "gemini-2.5-pro",
		Text:               "FULL_FLOW",
		PermissionMode:     "auto",
		SystemPromptAppend: "custom system rule",
		Briefing:           "/logout\n上下文摘要",
		Attachments:        []pluginapi.MediaRef{{URI: "media://sess-e2e/img.png", MimeType: "image/png"}},
		MCPServers:         []pluginapi.EngineMCPServer{{Name: "srv", URL: "https://mcp.example", Headers: map[string]string{"Authorization": "Bearer TOP_SECRET_TOKEN"}}},
	})
	if err != nil || res1.StopReason != "done" || !strings.Contains(res1.Text, "主流程完成") {
		t.Fatalf("Turn 1 failed: err=%v res=%+v", err, res1)
	}
	if fake.approvalsCount.Load() != 1 {
		t.Fatalf("expected 1 approval for .env, got %d", fake.approvalsCount.Load())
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
	// 验证多模态 image 块与 briefing /logout 拆弹。
	if len(fake.lastPromptBlocks) < 2 || fake.lastPromptBlocks[1]["type"] != "image" {
		t.Fatalf("expected image content block, got %#v", fake.lastPromptBlocks)
	}
	if !strings.Contains(fmt.Sprint(fake.lastPromptBlocks[0]["text"]), "\u200B/logout") {
		t.Fatalf("expected defused /logout in briefing: %#v", fake.lastPromptBlocks[0]["text"])
	}
	// 验证持久化 session_store 不含明文令牌。
	rawSess, ok := h.SessionStoreValue("sess-e2e", "acp_session")
	if !ok || strings.Contains(string(rawSess), "TOP_SECRET_TOKEN") {
		t.Fatalf("persisted session missing or leaked token: ok=%v raw=%s", ok, string(rawSess))
	}
	// 验证 elicitation q1_other 省略 q1。
	elRes, _ := fake.lastElicitation["result"].(map[string]any)
	elContent, _ := elRes["content"].(map[string]any)
	if elContent["q1_other"] != "自定义答案X" || elContent["q1"] != nil {
		t.Fatalf("unexpected elicitation content: %#v", fake.lastElicitation)
	}

	// 3. Wave 3: /compact 原生压缩（忽略 agy 压缩期过期 used 用量、保留窗口大小）、隔离标题、#3501 验证续跑、只读 Plan 零弹窗拒绝、/logout 拦截。
	compRes, compEvs, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: "antigravity", Action: "compact", Text: "聚焦架构"})
	if err != nil || compRes.StopReason != "done" || len(compEvs) != 1 || compEvs[0].Kind != "compaction" || compEvs[0].UsedTokens != 0 || compEvs[0].WindowTokens != 500000 {
		t.Fatalf("compact failed: err=%v res=%+v evs=%+v", err, compRes, compEvs)
	}
	if len(fake.lastPromptBlocks) != 1 || fake.lastPromptBlocks[0]["text"] != "/compact" {
		t.Fatalf("compact must send bare '/compact' without trailing focus text, got %#v", fake.lastPromptBlocks)
	}
	// 默认 native_only 模式下，action="title" 不额外拉起临时 agy 进程。
	fake.mu.Lock()
	seqBeforeTitle := fake.seq
	fake.mu.Unlock()
	skipTitleRes, skipTitleEvs, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: "antigravity", Action: "title", Text: "帮我查 bug"})
	fake.mu.Lock()
	seqAfterSkipTitle := fake.seq
	fake.mu.Unlock()
	if err != nil || skipTitleRes.StopReason != "done" || skipTitleRes.Text != "" || len(skipTitleEvs) != 0 || seqAfterSkipTitle != seqBeforeTitle {
		t.Fatalf("default native_only title must skip spawning: err=%v res=%+v evs=%+v seq=%d->%d", err, skipTitleRes, skipTitleEvs, seqBeforeTitle, seqAfterSkipTitle)
	}

	// 显式开启 dedicated 模式不重建主对话进程池，且允许隔离起标题。
	fake.mu.Lock()
	procsBefore := len(fake.procs)
	fake.mu.Unlock()
	dedPayload, _ := json.Marshal(uischema.ActionEvent{
		DocumentID: ui.SettingsSlotID, Slot: uischema.SlotNativeSettings, Revision: 1, ActionID: ui.ActionSaveSettings,
		Values: map[string]json.RawMessage{
			ui.FieldSandboxMode:      json.RawMessage(`"workspace-write"`),
			ui.FieldPermissionPolicy: json.RawMessage(`"follow"`),
			ui.FieldAutoTitleMode:    json.RawMessage(`"dedicated"`),
		},
	})
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: ui.SettingsSlotID, SlotID: ui.SettingsSlotID, ActionID: ui.ActionSaveSettings, Payload: dedPayload,
	}); err != nil {
		t.Fatalf("saveSettings autoTitleMode=dedicated failed: %v", err)
	}
	fake.mu.Lock()
	procsAfter := len(fake.procs)
	fake.mu.Unlock()
	if procsAfter < procsBefore {
		t.Fatalf("expected autoTitleMode update not to retire pools: procs %d -> %d", procsBefore, procsAfter)
	}
	titleRes, titleEvs, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: "antigravity", Action: "title", Text: "帮我查 bug"})
	if err != nil || titleRes.Text != "沙箱隔离标题" || len(titleEvs) != 1 || titleEvs[0].Kind != "session_title" {
		t.Fatalf("title failed: err=%v res=%+v evs=%+v", err, titleRes, titleEvs)
	}
	verRes, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: "antigravity", Text: "TRIGGER_3501"})
	if err != nil || verRes.StopReason != "done" || !strings.Contains(verRes.Text, "验证后继续完成") || fake.verPromptCount.Load() != 2 {
		t.Fatalf("#3501 verification recovery failed: err=%v res=%+v count=%d", err, verRes, fake.verPromptCount.Load())
	}

	// ReadOnly 零弹窗硬拒绝。
	approvalsBefore := fake.approvalsCount.Load()
	roRes, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: "antigravity", Text: "READONLY_TEST", ReadOnly: true, ResetSession: true})
	if err != nil || roRes.StopReason != "done" || fake.approvalsCount.Load() != approvalsBefore {
		t.Fatalf("readOnly failed or triggered approval popup: err=%v res=%+v approvals=%d->%d", err, roRes, approvalsBefore, fake.approvalsCount.Load())
	}

	// /logout 直接拦截。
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
	select {
	case <-fake.cancelPromptReady:
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for WAIT_CANCEL prompt")
	}
	steerResp, err := h.SteerEngineTurn(pluginapi.EngineTurnSteerRequest{TurnID: "turn-cancel", EngineID: "antigravity", Text: "STEER_MSG"})
	if err != nil || !steerResp.Accepted {
		t.Fatalf("SteerEngineTurn failed: err=%v resp=%+v", err, steerResp)
	}
	select {
	case <-fake.steerReceived:
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for steer prompt")
	}
	if err := h.CancelEngineTurn(pluginapi.EngineTurnCancelBody{TurnID: "turn-cancel"}); err != nil {
		t.Fatalf("CancelEngineTurn: %v", err)
	}
	select {
	case <-fake.cancelReceived:
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for session/cancel")
	}
	select {
	case r := <-turnDone:
		if r.StopReason != "aborted" {
			t.Fatalf("expected aborted stopReason, got %+v", r)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for cancelled turn")
	}

	// 5. 纯 Go 原生 UI（native_settings + rail_meter）与 ui.rpc 兼容闭环。
	if err := h.MountUI(pluginapi.UIMountRequest{SurfaceID: ui.SettingsSlotID, SlotID: ui.SettingsSlotID, Kind: pluginapi.UISlotNativeSettings}); err != nil {
		t.Fatalf("MountUI native_settings: %v", err)
	}
	if err := h.MountUI(pluginapi.UIMountRequest{SurfaceID: ui.RailMeterSlotID, SlotID: ui.RailMeterSlotID, Kind: pluginapi.UISlotRailMeter}); err != nil {
		t.Fatalf("MountUI rail_meter: %v", err)
	}

	// 触发无效配置保存，验证不崩溃且发布带内联错误的合法文档。
	badPayload, _ := json.Marshal(uischema.ActionEvent{
		DocumentID: ui.SettingsSlotID, Slot: uischema.SlotNativeSettings, Revision: 1, ActionID: ui.ActionSaveSettings,
		Values: map[string]json.RawMessage{
			ui.FieldOverridePath:      json.RawMessage(`"relative/agy"`),
			ui.FieldSandboxMode:       json.RawMessage(`"workspace-write"`),
			ui.FieldPermissionPolicy:  json.RawMessage(`"follow"`),
			ui.FieldExtraBlockedRoots: json.RawMessage(`""`),
		},
	})
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{SurfaceID: ui.SettingsSlotID, SlotID: ui.SettingsSlotID, ActionID: ui.ActionSaveSettings, Payload: badPayload}); err != nil {
		t.Fatalf("TriggerUIAction bad save: %v", err)
	}

	// 触发合法配置保存 + 手动配额查询 + 刷新模型 + 侧栏刷新。
	goodPayload, _ := json.Marshal(uischema.ActionEvent{
		DocumentID: ui.SettingsSlotID, Slot: uischema.SlotNativeSettings, Revision: 2, ActionID: ui.ActionSaveSettings,
		Values: map[string]json.RawMessage{
			ui.FieldOverridePath:      json.RawMessage(`"/usr/local/bin/agy"`),
			ui.FieldSandboxMode:       json.RawMessage(`"workspace-write"`),
			ui.FieldPermissionPolicy:  json.RawMessage(`"auto"`),
			ui.FieldAutoTitleMode:     json.RawMessage(`"native_only"`),
			ui.FieldExtraBlockedRoots: json.RawMessage(`"/opt/secrets"`),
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

	// 确认纯原生 UI 路径已彻底移除旧 ui.rpc 兼容层，且手动侧栏刷新触发 `agy usage --json`。
	if _, rpcErr := h.CallUIRPC(pluginapi.UIRPCRequest{SurfaceID: ui.SettingsSlotID, Method: "getStatus"}); rpcErr == nil {
		t.Fatal("expected legacy ui.rpc getStatus to be unsupported after removing compat layer")
	}
	deadline := time.Now().Add(3 * time.Second)
	for fake.usageSubcmdCount.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if fake.usageSubcmdCount.Load() == 0 {
		t.Fatal("expected agy >= 1.5.22 to invoke `agy usage --json` subcommand")
	}
}
