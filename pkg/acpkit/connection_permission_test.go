// connection_permission_test.go 覆盖 ACP 连接状态机、入站安全闸、权限策略、征询表单与 MCP 透传。
package acpkit

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

type fakeTurnActor struct {
	approveRes pluginsdk.ApproveResult
	approveErr error
	approveReq *pluginsdk.ApproveRequest
	askQueue   []pluginsdk.AskHumanResult
	askIdx     int
	askReqs    []pluginsdk.AskHumanRequest
}

func (a *fakeTurnActor) Approve(_ context.Context, req pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
	cp := req
	a.approveReq = &cp
	return a.approveRes, a.approveErr
}

func (a *fakeTurnActor) AskHuman(_ context.Context, req pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error) {
	a.askReqs = append(a.askReqs, req)
	if a.askIdx >= len(a.askQueue) {
		return pluginsdk.AskHumanResult{Declined: true}, nil
	}
	res := a.askQueue[a.askIdx]
	a.askIdx++
	return res, nil
}

func TestConnectionStateMachineConfigOrderAndSecurityGate(t *testing.T) {
	bridge := newMockACPBridge()
	var mu sync.Mutex
	var setConfigOrder []string
	resumeFail := false
	var inboundResps []map[string]any

	bridge.onLine = func(procID string, line []byte) {
		var msg map[string]any
		if json.Unmarshal(line, &msg) != nil {
			return
		}
		if _, hasMethod := msg["method"]; !hasMethod {
			mu.Lock()
			inboundResps = append(inboundResps, msg)
			mu.Unlock()
			return
		}
		method, _ := msg["method"].(string)
		idVal, hasID := msg["id"]
		if !hasID {
			return
		}
		respond := func(res any, rpcErr *RPCError) {
			frame := map[string]any{"jsonrpc": "2.0", "id": idVal}
			if rpcErr != nil {
				frame["error"] = rpcErr
			} else {
				frame["result"] = res
			}
			b, _ := json.Marshal(frame)
			go bridge.emitStdout(procID, append(b, '\n'))
		}
		switch method {
		case "initialize":
			respond(map[string]any{
				"protocolVersion": 2,
				"info":            map[string]any{"name": "mock-acp"},
				"agentCapabilities": map[string]any{
					"loadSession": true,
					"sessionCapabilities": map[string]any{
						"resume": map[string]any{},
						"fork":   map[string]any{},
						"close":  map[string]any{},
					},
				},
			}, nil)
		case "session/resume":
			mu.Lock()
			fail := resumeFail
			mu.Unlock()
			if fail {
				respond(nil, &RPCError{Code: -32000, Message: "session expired"})
				return
			}
			respond(map[string]any{"sessionId": "resumed-1"}, nil)
		case "session/load":
			respond(map[string]any{"sessionId": "loaded-1"}, nil)
		case "session/new":
			respond(map[string]any{"sessionId": "created-1"}, nil)
		case "session/set_config_option":
			params, _ := msg["params"].(map[string]any)
			cid, _ := params["configId"].(string)
			val, _ := params["value"].(string)
			mu.Lock()
			setConfigOrder = append(setConfigOrder, cid+"="+val)
			mu.Unlock()
			// 模拟切换 model 时级联更新 thought_level 为 high，后续重复下发应被跳过。
			next := []ConfigOption{
				{ID: "mode", Category: "mode", CurrentValue: "default"},
				{ID: "model", Category: "model", CurrentValue: val},
				{ID: "thought_level", CurrentValue: "low"},
			}
			if cid == "model" {
				next[2].CurrentValue = "high"
			}
			respond(map[string]any{"configOptions": next}, nil)
		}
	}

	rpcClient, err := NewRPCClient(RPCClientOptions{Bridge: bridge, ProcID: "p-conn"})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := NewConnection(ConnectionOptions{
		RPC: rpcClient,
		Handlers: ConnectionHandlers{
			OnPermission: func(_ context.Context, req PermissionRequest) PermissionOutcome {
				return PermissionOutcome{Outcome: "selected", OptionID: "allow_once"}
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Dispose("done", nil)

	if conn.State() != ConnStateInit {
		t.Fatalf("expected ConnStateInit, got %s", conn.State())
	}
	if _, err := conn.Initialize(context.Background(), 2*time.Second); err != nil {
		t.Fatalf("Initialize failed: %v", err)
	}
	if conn.State() != ConnStateReady || conn.ProtocolVersion() != 2 || !conn.SupportsSessionFork() || !conn.SupportsSessionClose() {
		t.Fatalf("unexpected initialized state: state=%s proto=%d", conn.State(), conn.ProtocolVersion())
	}

	// 验证 ApplyConfigOptionsOrdered：mode -> model -> thought_level，且 thought_level 级联后跳过。
	cur := []ConfigOption{
		{ID: "mode", Category: "mode", CurrentValue: "plan"},
		{ID: "model", Category: "model", CurrentValue: "m1"},
		{ID: "thought_level", CurrentValue: "low"},
	}
	updated, err := conn.ApplyConfigOptionsOrdered(context.Background(), "s1", []ConfigOptionUpdate{
		{ConfigID: "thought_level", Value: "high"},
		{ConfigID: "model", Value: "m2"},
		{ConfigID: "mode", Value: "default"},
	}, cur, 2*time.Second)
	if err != nil {
		t.Fatalf("ApplyConfigOptionsOrdered failed: %v", err)
	}
	mu.Lock()
	order := append([]string(nil), setConfigOrder...)
	mu.Unlock()
	if strings.Join(order, ",") != "mode=default,model=m2" {
		t.Fatalf("expected ordered cascade-skip mode->model, got %v (updated=%+v)", order, updated)
	}

	// 验证 EstablishSession：1) 可复用 -> resumed；2) resume 失败 -> loaded；3) ResetSession -> created。
	ws := t.TempDir()
	prev := &PersistedSessionState{
		NativeSessionID: "native-1",
		CanonicalCWD:    ws,
		MCPServerKeys:   []string{"docs\x00https://docs.local"},
	}
	est1, err := EstablishSession(context.Background(), conn, EstablishSessionInput{
		CWD:           ws,
		MCPServerKeys: []string{"docs\x00https://docs.local", "extra\x00https://extra.local"},
		PrevState:     prev,
		Timeout:       2 * time.Second,
	})
	if err != nil || est1.Action != "resumed" {
		t.Fatalf("expected resumed when MCP only added, got %+v err=%v", est1, err)
	}

	mu.Lock()
	resumeFail = true
	mu.Unlock()
	est2, err := EstablishSession(context.Background(), conn, EstablishSessionInput{
		CWD:           ws,
		MCPServerKeys: []string{"docs\x00https://docs.local"},
		PrevState:     prev,
		Timeout:       2 * time.Second,
	})
	if err != nil || est2.Action != "loaded" {
		t.Fatalf("expected fallback to loaded, got %+v err=%v", est2, err)
	}

	est3, err := EstablishSession(context.Background(), conn, EstablishSessionInput{
		CWD:          ws,
		PrevState:    prev,
		ResetSession: true,
		Timeout:      2 * time.Second,
	})
	if err != nil || est3.Action != "created" {
		t.Fatalf("expected created on ResetSession, got %+v err=%v", est3, err)
	}

	// 验证入站安全闸拦截 fs/read_text_file 与 terminal/create 返回 -32601，同时放行 session/request_permission。
	bridge.emitStdout("p-conn", []byte(
		`{"jsonrpc":"2.0","id":101,"method":"fs/read_text_file","params":{"path":"/etc/passwd"}}`+"\n"+
			`{"jsonrpc":"2.0","id":102,"method":"terminal/create","params":{}}`+"\n"+
			`{"jsonrpc":"2.0","id":103,"method":"session/request_permission","params":{"sessionId":"s1","options":[{"optionId":"allow_once","name":"Allow","kind":"allow_once"}]}}`+"\n",
	))
	waitCond(t, time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(inboundResps) == 3
	}, "3 inbound responses written")

	mu.Lock()
	byID := make(map[int]map[string]any, 3)
	for _, r := range inboundResps {
		if idf, ok := r["id"].(float64); ok {
			byID[int(idf)] = r
		}
	}
	mu.Unlock()
	for _, blockedID := range []int{101, 102} {
		errObj, _ := byID[blockedID]["error"].(map[string]any)
		if intFromAny(errObj["code"]) != JSONRPCMethodNotFound {
			t.Fatalf("expected -32601 for blocked method id=%d, got %+v", blockedID, byID[blockedID])
		}
	}
	permRes, _ := byID[103]["result"].(map[string]any)
	outcome, _ := permRes["outcome"].(map[string]any)
	if outcome["outcome"] != "selected" || outcome["optionId"] != "allow_once" {
		t.Fatalf("unexpected permission response: %+v", byID[103])
	}
}

func TestPermissionPolicyAndBridge(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "main.go"), []byte("package main"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdOpts := []PermissionOption{
		{OptionID: "once", Name: "Allow once", Kind: "allow_once"},
		{OptionID: "always", Name: "Always", Kind: "allow_always"},
		{OptionID: "deny", Name: "Deny", Kind: "reject_once"},
	}

	// ReadOnly 硬拒 edit。
	dec := EvaluatePermission(PermissionRequest{
		ToolCall: &PermissionToolCall{Kind: "edit", Locations: []ToolLocation{{Path: filepath.Join(ws, "main.go")}}},
		Options:  stdOpts,
	}, PermissionEvalContext{WorkspaceCWD: ws, ReadOnly: true})
	if dec.Decision != "deny" || dec.OptionID != "deny" {
		t.Fatalf("expected ReadOnly hard deny, got %+v", dec)
	}

	// 敏感路径 .env 强制 ask（即便 auto 模式）。
	dec = EvaluatePermission(PermissionRequest{
		ToolCall: &PermissionToolCall{Kind: "edit", Locations: []ToolLocation{{Path: filepath.Join(ws, ".env")}}},
		Options:  stdOpts,
	}, PermissionEvalContext{WorkspaceCWD: ws, PermissionMode: "auto"})
	if dec.Decision != "ask" || dec.Risk != "high" {
		t.Fatalf("expected sensitive path ask(high), got %+v", dec)
	}

	// auto 模式下工作区内 edit 自动放行，但命令执行仍须人工审批。
	dec = EvaluatePermission(PermissionRequest{
		ToolCall: &PermissionToolCall{Kind: "edit", Locations: []ToolLocation{{Path: filepath.Join(ws, "main.go")}}},
		Options:  stdOpts,
	}, PermissionEvalContext{WorkspaceCWD: ws, PermissionMode: "auto"})
	if dec.Decision != "auto_approve" || dec.OptionID != "once" {
		t.Fatalf("expected auto_approve for in-workspace edit, got %+v", dec)
	}
	dec = EvaluatePermission(PermissionRequest{
		ToolCall: &PermissionToolCall{Kind: "execute", RawInput: map[string]any{"command": "ls -la && rg -n foo"}},
		Options:  stdOpts,
	}, PermissionEvalContext{WorkspaceCWD: ws, PermissionMode: "auto"})
	if dec.Decision != "ask" {
		t.Fatalf("expected ask for execute in auto mode, got %+v", dec)
	}

	// full 模式下普通命令与工作区外非敏感路径自动放行，但敏感目标与只读模式仍严格拦截。
	dec = EvaluatePermission(PermissionRequest{
		ToolCall: &PermissionToolCall{Kind: "execute", RawInput: map[string]any{"command": "ls -la && rg -n foo"}},
		Options:  stdOpts,
	}, PermissionEvalContext{WorkspaceCWD: ws, PermissionMode: "full"})
	if dec.Decision != "auto_approve" || dec.OptionID != "once" {
		t.Fatalf("expected auto_approve for non-sensitive execute in full mode, got %+v", dec)
	}
	dec = EvaluatePermission(PermissionRequest{
		ToolCall: &PermissionToolCall{Kind: "edit", Locations: []ToolLocation{{Path: filepath.Join(t.TempDir(), "other.go")}}},
		Options:  stdOpts,
	}, PermissionEvalContext{WorkspaceCWD: ws, PermissionMode: "full"})
	if dec.Decision != "auto_approve" || dec.OptionID != "once" {
		t.Fatalf("expected auto_approve for non-sensitive outside-workspace edit in full mode, got %+v", dec)
	}
	dec = EvaluatePermission(PermissionRequest{
		ToolCall: &PermissionToolCall{Kind: "execute", RawInput: map[string]any{"command": "cat ~/.ssh/id_rsa"}},
		Options:  stdOpts,
	}, PermissionEvalContext{WorkspaceCWD: ws, PermissionMode: "full"})
	if dec.Decision != "ask" || dec.Risk != "high" {
		t.Fatalf("expected sensitive command to still ask(high) in full mode, got %+v", dec)
	}
	dec = EvaluatePermission(PermissionRequest{
		ToolCall: &PermissionToolCall{Kind: "execute", RawInput: map[string]any{"command": "go test ./..."}},
		Options:  stdOpts,
	}, PermissionEvalContext{WorkspaceCWD: ws, PermissionMode: "full", ReadOnly: true})
	if dec.Decision != "deny" {
		t.Fatalf("expected ReadOnly hard deny even in full mode, got %+v", dec)
	}

	// 受信任 MCP 工具放行。
	dec = EvaluatePermission(PermissionRequest{
		ToolCall: &PermissionToolCall{Kind: "other", Title: "mcp__github__search_code"},
		Options:  stdOpts,
	}, PermissionEvalContext{WorkspaceCWD: ws, TrustedMCPServers: []string{"github"}})
	if dec.Decision != "auto_approve" {
		t.Fatalf("expected trusted MCP auto_approve, got %+v", dec)
	}

	// Chooser 多选器走 AskHuman。
	actor := &fakeTurnActor{askQueue: []pluginsdk.AskHumanResult{{Answered: true, Answer: "Plan B"}}}
	out := BridgePermission(context.Background(), actor, PermissionRequest{
		ToolCall: &PermissionToolCall{Title: "Choose approach"},
		Options: []PermissionOption{
			{OptionID: "opt-a", Name: "Plan A", Kind: "allow_once"},
			{OptionID: "opt-b", Name: "Plan B", Kind: "allow_once"},
		},
	}, PermissionEvalContext{WorkspaceCWD: ws})
	if out.Outcome != "selected" || out.OptionID != "opt-b" {
		t.Fatalf("expected chooser selection opt-b, got %+v", out)
	}
}

func TestElicitationAndMCPHelpers(t *testing.T) {
	req := ElicitationRequest{
		Message: "The agent has 3 questions.",
		RequestedSchema: map[string]any{
			"required": []any{"q1", "q2"},
			"properties": map[string]any{
				"q10": map[string]any{"type": "boolean", "title": "Enable cache?"},
				"q1": map[string]any{
					"type":      "string",
					"title":     "Target env",
					"enum":      []any{"dev", "prod"},
					"enumNames": []any{"Development", "Production"},
				},
				"q1_other": map[string]any{"type": "string"},
				"q2": map[string]any{
					"type":  "array",
					"title": "Modules",
					"items": map[string]any{"enum": []any{"api", "ui"}},
				},
			},
		},
	}
	qs := ParseElicitationQuestions(req)
	if len(qs) != 3 || qs[0].ID != "q1" || qs[1].ID != "q2" || qs[2].ID != "q10" {
		t.Fatalf("expected numeric q1, q2, q10 order with q1_other folded, got %+v", qs)
	}
	if !qs[0].AllowOther || qs[0].OtherKey != "q1_other" {
		t.Fatalf("expected q1_other folded into q1, got %+v", qs[0])
	}

	actor := &fakeTurnActor{
		askQueue: []pluginsdk.AskHumanResult{
			{Answered: true, Answer: "Production"},
			{Answered: true, Answers: []string{"api", "ui"}},
			{Answered: true, Answer: "true"},
		},
	}
	res := BridgeElicitation(context.Background(), actor, req)
	if res.Action != "accept" || res.Content["q1"] != "prod" || res.Content["q10"] != true {
		t.Fatalf("unexpected elicitation result: %+v", res)
	}
	if len(actor.askReqs) != 3 || actor.askReqs[0].SelectionMode != "single" || actor.askReqs[1].SelectionMode != "multi" {
		t.Fatalf("expected q1=single and q2=multi selection modes, got %+v", actor.askReqs)
	}
	if fmt.Sprint(res.Content["q2"]) != "[api ui]" {
		t.Fatalf("unexpected multi-select result: %+v", res.Content["q2"])
	}

	// MCP 透传与零密钥指纹。
	s1 := []pluginapi.EngineMCPServer{{Name: "docs", URL: "https://docs.local/mcp", Headers: map[string]string{"Authorization": "Bearer secret-a"}}}
	s2 := []pluginapi.EngineMCPServer{{Name: "docs", URL: "https://docs.local/mcp", Headers: map[string]string{"Authorization": "Bearer secret-b"}}}
	if ComputeMCPFingerprint(s1) != ComputeMCPFingerprint(s2) {
		t.Fatalf("MCP fingerprint must NOT depend on secret header values")
	}
	httpServers := ToHTTPMCPServers(s1)
	if len(httpServers) != 1 || httpServers[0].Type != "http" || len(httpServers[0].Headers) != 1 {
		t.Fatalf("unexpected HTTP MCP conversion: %+v", httpServers)
	}
	if !CanReuseMCPServers(CollectMCPServerKeys(s1), "", CollectMCPServerKeys(append(s1, pluginapi.EngineMCPServer{Name: "new", URL: "https://new.local"})), "") {
		t.Fatalf("adding an MCP server should still allow session reuse")
	}
	if CanReuseMCPServers(CollectMCPServerKeys(s1), "", nil, "") {
		t.Fatalf("removing an MCP server must disallow session reuse")
	}
}
