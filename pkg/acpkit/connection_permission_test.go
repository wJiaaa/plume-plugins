// connection_permission_test.go 覆盖纯 v2 连接状态机、入站安全闸、B3 路径 Fail-Closed、
// 宿主统一审批桥（verbatim 命令、强制人审、零信任 MCP、子代理归属、Diff/ToolName 与 Plume 独占永久授权）、
// 工具名/入参基线归一化以及 Elicitation form/url 桥接。
package acpkit

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

type fakeTurnActor struct {
	mu          sync.Mutex
	approveRes  pluginsdk.ApproveResult
	approveErr  error
	approveReqs []pluginsdk.ApproveRequest
	askQueue    []pluginsdk.AskHumanResult
	askIdx      int
	askReqs     []pluginsdk.AskHumanRequest
}

func (a *fakeTurnActor) Approve(_ context.Context, req pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.approveReqs = append(a.approveReqs, req)
	return a.approveRes, a.approveErr
}

func (a *fakeTurnActor) lastApproveReq() *pluginsdk.ApproveRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.approveReqs) == 0 {
		return nil
	}
	cp := a.approveReqs[len(a.approveReqs)-1]
	return &cp
}

func (a *fakeTurnActor) AskHuman(_ context.Context, req pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.askReqs = append(a.askReqs, req)
	if a.askIdx >= len(a.askQueue) {
		return pluginsdk.AskHumanResult{Declined: true}, nil
	}
	res := a.askQueue[a.askIdx]
	a.askIdx++
	return res, nil
}

func waitCond(t *testing.T, timeout time.Duration, fn func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for: %s", msg)
}

func TestConnectionStateMachineConfigOrderAndSecurityGate(t *testing.T) {
	proc := newPipeTestProcess()
	defer proc.Kill()

	var mu sync.Mutex
	var setConfigOrder []string
	resumeFail := false
	var inboundResps []map[string]any

	go func() {
		sc := bufio.NewScanner(proc.stdinR)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for sc.Scan() {
			var msg map[string]any
			if json.Unmarshal(sc.Bytes(), &msg) != nil {
				continue
			}
			if _, hasMethod := msg["method"]; !hasMethod {
				mu.Lock()
				inboundResps = append(inboundResps, msg)
				mu.Unlock()
				continue
			}
			method, _ := msg["method"].(string)
			idVal, hasID := msg["id"]
			if !hasID {
				continue
			}
			respond := func(res any, rpcErr *RPCError) {
				frame := map[string]any{"jsonrpc": "2.0", "id": idVal}
				if rpcErr != nil {
					frame["error"] = rpcErr
				} else {
					frame["result"] = res
				}
				b, _ := json.Marshal(frame)
				_, _ = proc.stdoutW.Write(append(b, '\n'))
			}
			switch method {
			case "initialize":
				// 标准 ACP v2 draft 握手结构（info + capabilities.session，修复旧混合夹具）。
				respond(map[string]any{
					"protocolVersion": 2,
					"info":            map[string]any{"name": "mock-acp", "version": "2.0.0"},
					"capabilities": map[string]any{
						"session": map[string]any{
							"fork":   map[string]any{},
							"delete": map[string]any{},
							"mcp":    map[string]any{"http": map[string]any{}},
						},
					},
				}, nil)
			case "session/resume":
				mu.Lock()
				fail := resumeFail
				mu.Unlock()
				if fail {
					respond(nil, &RPCError{Code: -32602, Message: "session expired"})
					return
				}
				respond(map[string]any{"sessionId": "resumed-1"}, nil)
			case "session/new":
				respond(map[string]any{"sessionId": "created-1"}, nil)
			case "session/set_config_option":
				params, _ := msg["params"].(map[string]any)
				cid, _ := params["configId"].(string)
				val, _ := params["value"].(string)
				mu.Lock()
				setConfigOrder = append(setConfigOrder, cid+"="+val)
				mu.Unlock()
				// 切换 model 时级联更新 thought_level 为 high，后续重复下发应被跳过。
				next := []map[string]any{
					{"configId": "mode", "category": "mode", "type": "select", "currentValue": "default"},
					{"configId": "model", "category": "model", "type": "select", "currentValue": val},
					{"configId": "thought_level", "type": "select", "currentValue": "low"},
				}
				if cid == "model" {
					next[2]["currentValue"] = "high"
				}
				respond(map[string]any{"configOptions": next}, nil)
			}
		}
	}()

	rpcClient, err := NewRPCClient(RPCClientOptions{Process: proc})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := NewConnection(ConnectionOptions{
		RPC: rpcClient,
		Handlers: ConnectionHandlers{
			OnPermission: func(_ context.Context, _ PermissionRequest) PermissionOutcome {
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
	if conn.State() != ConnStateReady || conn.ProtocolVersion() != 2 || !conn.NegotiatedV2() ||
		!conn.SupportsSessionFork() || !conn.SupportsSessionClose() || !conn.SupportsSessionDelete() {
		t.Fatalf("unexpected initialized v2 state: state=%s proto=%d v2=%v", conn.State(), conn.ProtocolVersion(), conn.NegotiatedV2())
	}

	cur := []ConfigOption{
		{ConfigID: "mode", Category: "mode", Type: ConfigOptionTypeSelect, CurrentValue: "plan"},
		{ConfigID: "model", Category: "model", Type: ConfigOptionTypeSelect, CurrentValue: "m1"},
		{ConfigID: "thought_level", Type: ConfigOptionTypeSelect, CurrentValue: "low"},
	}
	updated, err := conn.ApplyConfigOptionsOrdered(context.Background(), "s1", []ConfigOptionSetValue{
		NewSelectConfigValue("thought_level", "high"),
		NewSelectConfigValue("model", "m2"),
		NewSelectConfigValue("mode", "default"),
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
		CWD:          ws,
		PrevState:    prev,
		ResetSession: true,
		Timeout:      2 * time.Second,
	})
	if err != nil || est2.Action != "created" {
		t.Fatalf("expected created on ResetSession, got %+v err=%v", est2, err)
	}

	_, _ = io.WriteString(proc.stdoutW,
		`{"jsonrpc":"2.0","id":101,"method":"fs/read_text_file","params":{"path":"/etc/passwd"}}`+"\n"+
			`{"jsonrpc":"2.0","id":102,"method":"terminal/create","params":{}}`+"\n"+
			`{"jsonrpc":"2.0","id":103,"method":"session/request_permission","params":{"sessionId":"s1","options":[{"optionId":"allow_once","name":"Allow","kind":"allow_once"}]}}`+"\n",
	)
	waitCond(t, 2*time.Second, func() bool {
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

func TestExtractChangedPathsFailClosedB3(t *testing.T) {
	// 1. 合法聚合：locations + v2 diff.changes(move/add) + file:// URI + rawInput 去重。
	goodTC := &ToolCall{
		Locations: []ToolLocation{{Path: "file:///workspace/demo/a.go"}},
		Content: []any{
			map[string]any{
				"type": "diff",
				"changes": []any{
					map[string]any{"operation": "move", "oldPath": "/workspace/demo/old.go", "path": "/workspace/demo/new.go"},
					map[string]any{"operation": "add", "path": "file:///workspace/demo/added.go"},
				},
			},
		},
		RawInput: map[string]any{
			"AbsolutePath": "/workspace/demo/a.go",
			"TargetFile":   "/workspace/demo/target.go",
		},
	}
	paths, ok := ExtractChangedPaths(goodTC, false)
	if !ok {
		t.Fatalf("expected complete=true for valid paths, got paths=%v", paths)
	}
	joined := strings.Join(paths, ",")
	for _, want := range []string{"/workspace/demo/a.go", "/workspace/demo/old.go", "/workspace/demo/new.go", "/workspace/demo/added.go", "/workspace/demo/target.go"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing expected path %q in %v", want, paths)
		}
	}

	// 2. B3 全矩阵 Fail-Closed：遇到任意危险/非法形态一律 complete=false。
	badCases := []struct {
		name       string
		tc         *ToolCall
		unreadable bool
		posix      bool
	}{
		{name: "empty path", tc: &ToolCall{Locations: []ToolLocation{{Path: "  "}}}},
		{name: "nul byte", tc: &ToolCall{RawInput: map[string]any{"path": "/tmp/a\x00b"}}},
		{name: "url encoded nul", tc: &ToolCall{RawInput: map[string]any{"path": "file:///tmp/a%00b"}}},
		{name: "tilde prefix", tc: &ToolCall{RawInput: map[string]any{"path": "~/.ssh/id_rsa"}}},
		{name: "non-file scheme", tc: &ToolCall{RawInput: map[string]any{"file_path": "https://evil.test/x"}}},
		{name: "remote file uri host", tc: &ToolCall{Locations: []ToolLocation{{Path: "file://remote-host/share/a.go"}}}},
		{name: "posix backslash", tc: &ToolCall{RawInput: map[string]any{"path": `foo\bar.go`}}, posix: true},
		{name: "non-array raw locations", tc: &ToolCall{RawInput: map[string]any{"locations": "/tmp/a.go"}}},
		{name: "unknown content type", tc: &ToolCall{Content: []any{map[string]any{"type": "binary_patch", "path": "/tmp/a"}}}},
		{name: "unknown diff operation", tc: &ToolCall{Content: []any{map[string]any{"type": "diff", "changes": []any{map[string]any{"operation": "symlink", "path": "/tmp/a"}}}}}},
		{name: "non-array diff changes", tc: &ToolCall{Content: []any{map[string]any{"type": "diff", "changes": "bad"}}}},
		{name: "unreadable frame", tc: &ToolCall{Locations: []ToolLocation{{Path: "/workspace/demo/a.go"}}}, unreadable: true},
	}
	for _, bc := range badCases {
		t.Run(bc.name, func(t *testing.T) {
			_, complete, _ := extractChangedPathsDetailed(bc.tc, bc.unreadable, bc.posix || true)
			if complete {
				t.Fatalf("case %q must fail-closed with complete=false", bc.name)
			}
		})
	}

	// 3. 顶层原始 map 非数组 locations / content。
	if _, ok := ExtractChangedPathsFromRaw(map[string]any{"locations": "bad"}, false); ok {
		t.Fatal("non-array top-level locations must fail-closed")
	}
	if _, ok := ExtractChangedPathsFromRaw(map[string]any{"content": map[string]any{"type": "diff"}}, false); ok {
		t.Fatal("non-array top-level content must fail-closed")
	}

	// 4. 超过 256 条唯一路径必须截断并置 complete=false。
	many := make([]ToolLocation, MaxExtractedApprovalPaths+3)
	for i := range many {
		many[i] = ToolLocation{Path: fmt.Sprintf("/workspace/f-%03d.go", i)}
	}
	gotMany, complete, truncated := extractChangedPathsDetailed(&ToolCall{Locations: many}, false, true)
	if complete || len(gotMany) != MaxExtractedApprovalPaths || truncated != 3 {
		t.Fatalf("overflow paths got len=%d complete=%v truncated=%d, want 256/false/3", len(gotMany), complete, truncated)
	}
}

func TestApprovalBridgeVerbatimMCPSubagentDiffAndExclusiveAlwaysAllow(t *testing.T) {
	stdOpts := []PermissionOption{
		{OptionID: "opt-once", Name: "Allow once", Kind: "allow_once"},
		{OptionID: "opt-always", Name: "Always allow", Kind: "allow_always"},
		{OptionID: "opt-deny", Name: "Deny", Kind: "reject_once"},
	}

	// 1. ToolCallTracker 增量合并 + Diff 预览 + 规范化 ToolName + 子代理归属 + Plume 独占永久授权（永不回传 allow_always）。
	tracker := NewToolCallTracker()
	tracker.ApplyUpdate(ToolCallUpdate{
		ToolCallID:   "tc-edit-1",
		HasLocations: true,
		Locations:    []ToolLocation{{Path: "file:///workspace/demo/app.go"}},
		HasContent:   true,
		Content: []any{
			map[string]any{"type": "diff", "path": "file:///workspace/demo/app.go", "oldText": "oldLine", "newText": "newLine"},
		},
	})
	actor := &fakeTurnActor{approveRes: pluginsdk.ApproveResult{Decision: pluginsdk.ApproveDecisionAlwaysAllow}}
	subCtx := WithRouteContext(context.Background(), RouteContext{
		ParentSessionID: "parent-1",
		SubagentID:      "child-1",
		SubagentLabel:   "Refactor Worker",
	})
	out := BridgePermission(subCtx, actor, PermissionRequest{
		SessionID: "child-1",
		ToolCall: &ToolCall{
			ToolCallID: "tc-edit-1",
			Name:       "replace_file_content",
			Kind:       "edit",
		},
		Options: stdOpts,
	}, ApprovalBridgeContext{
		Tracker:          tracker,
		WorkspaceCWD:     "/workspace/demo",
		NativeAutoActive: true,
	})
	if out.Outcome != "selected" || out.OptionID != "opt-once" {
		t.Fatalf("Plume always_allow must still reply CLI allow_once, got %+v", out)
	}
	req := actor.lastApproveReq()
	if req == nil || req.Op != pluginsdk.ApproveOpWrite || req.Enforcement != pluginsdk.EnforcementNativeAutoEscalated {
		t.Fatalf("unexpected write ApproveRequest: %+v", req)
	}
	if req.ToolName != "edit" || req.DiffPath != "/workspace/demo/app.go" || req.DiffOld != "oldLine" || req.DiffNew != "newLine" {
		t.Fatalf("expected normalized ToolName and Diff preview, got %+v", req)
	}
	if !strings.HasPrefix(req.Title, "[Subagent: Refactor Worker]") || !strings.Contains(string(req.Details), `"subagentId":"child-1"`) {
		t.Fatalf("expected subagent attribution in Title/Details, got title=%q details=%s", req.Title, string(req.Details))
	}

	// 2. 原样 verbatim 命令保留尾随 \r 与空格 + agy.security.warning 强制 ForceHuman。
	rawPerm := json.RawMessage(`{
		"sessionId": "s1",
		"subject": {"type": "command", "command": "echo hi \r", "cwd": "/workspace/demo", "toolCallId": "tc-cmd-1"},
		"options": [{"optionId": "opt-once", "name": "Allow", "kind": "allow_once"}, {"optionId": "opt-deny", "name": "Deny", "kind": "reject_once"}],
		"_meta": {"agy.security.warning": {"title": "Danger", "message": "Suspicious escape"}}
	}`)
	decodedPerm, err := DecodePermissionRequest(rawPerm)
	if err != nil {
		t.Fatalf("DecodePermissionRequest: %v", err)
	}
	cmdReq := BuildApproveRequest(context.Background(), decodedPerm, ApprovalBridgeContext{WorkspaceCWD: "/workspace/demo"})
	if cmdReq.Command != "echo hi \r" || cmdReq.Title != "echo hi \r" {
		t.Fatalf("verbatim command/title must not trim trailing \\r: cmd=%q title=%q", cmdReq.Command, cmdReq.Title)
	}
	if cmdReq.Op != pluginsdk.ApproveOpBash || !cmdReq.ForceHuman || cmdReq.Enforcement != pluginsdk.EnforcementUnsandboxed {
		t.Fatalf("expected bash + ForceHuman + unsandboxed, got %+v", cmdReq)
	}

	// 3. 仅提供 allow_always（无 allow_once）：强制 ForceHuman，拒绝 auto_allowed 自动升级，仅人工批准放行。
	alwaysOnlyOpts := []PermissionOption{
		{OptionID: "only-always", Name: "Always allow", Kind: "allow_always"},
		{OptionID: "deny-once", Name: "Deny", Kind: "reject_once"},
	}
	autoActor := &fakeTurnActor{approveRes: pluginsdk.ApproveResult{Decision: pluginsdk.ApproveDecisionAutoAllowed}}
	outAuto := BridgePermission(context.Background(), autoActor, PermissionRequest{
		SessionID: "s1",
		ToolCall:  &ToolCall{ToolCallID: "tc-kiro-1", Kind: "read", Locations: []ToolLocation{{Path: "/workspace/demo/a.go"}}},
		Options:   alwaysOnlyOpts,
	}, ApprovalBridgeContext{})
	if autoActor.lastApproveReq() == nil || !autoActor.lastApproveReq().ForceHuman {
		t.Fatalf("allow_always-only request must set ForceHuman=true, got %+v", autoActor.lastApproveReq())
	}
	if outAuto.OptionID != "deny-once" {
		t.Fatalf("allow_always-only must refuse auto_allowed upgrade, got %+v", outAuto)
	}
	humanActor := &fakeTurnActor{approveRes: pluginsdk.ApproveResult{Decision: pluginsdk.ApproveDecisionAllowOnce}}
	outHuman := BridgePermission(context.Background(), humanActor, PermissionRequest{
		SessionID: "s1",
		ToolCall:  &ToolCall{ToolCallID: "tc-kiro-1", Kind: "read", Locations: []ToolLocation{{Path: "/workspace/demo/a.go"}}},
		Options:   alwaysOnlyOpts,
	}, ApprovalBridgeContext{})
	if outHuman.Outcome != "selected" || outHuman.OptionID != "only-always" {
		t.Fatalf("explicit human confirmation should select only-always, got %+v", outHuman)
	}

	// 4. 零信任 MCP 校验：不信自由服务名，仅信任 MCPBridge.IsVerifiedConnection 的非文件/命令 confirm。
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	}))
	defer srv.Close()
	mcpRouter := NewMCPBridgeRouter()
	defer mcpRouter.Close()
	sid, err := mcpRouter.RegisterServer(pluginapi.EngineMCPServer{Name: "plume", URL: srv.URL + "/mcp"})
	if err != nil {
		t.Fatal(err)
	}
	connRes, err := mcpRouter.HandleConnect(context.Background(), MCPConnectParams{ServerID: sid})
	if err != nil {
		t.Fatal(err)
	}
	spoofReq := BuildApproveRequest(context.Background(), PermissionRequest{
		SessionID: "s1",
		ToolCall:  &ToolCall{ToolCallID: "tc-mcp-spoof", Name: "mcp__plume__search", Kind: "other"},
		Options:   stdOpts,
	}, ApprovalBridgeContext{MCPBridge: mcpRouter})
	if spoofReq.MCPVerified {
		t.Fatal("free-text MCP server name must NEVER set MCPVerified=true")
	}
	verReq := BuildApproveRequest(context.Background(), PermissionRequest{
		SessionID: "s1",
		ToolCall:  &ToolCall{ToolCallID: "tc-mcp-ok", Name: "mcp__plume__search", Kind: "other", Meta: map[string]any{"mcpConnectionId": connRes.ConnectionID}},
		Options:   stdOpts,
	}, ApprovalBridgeContext{MCPBridge: mcpRouter})
	if !verReq.MCPVerified || verReq.MCPConnection != connRes.ConnectionID || verReq.Op != pluginsdk.ApproveOpConfirm {
		t.Fatalf("expected verified MCP confirm request, got %+v", verReq)
	}
	writeWithMCP := BuildApproveRequest(context.Background(), PermissionRequest{
		SessionID: "s1",
		ToolCall:  &ToolCall{ToolCallID: "tc-mcp-write", Kind: "edit", Locations: []ToolLocation{{Path: "/workspace/demo/a.go"}}, Meta: map[string]any{"mcpConnectionId": connRes.ConnectionID}},
		Options:   stdOpts,
	}, ApprovalBridgeContext{MCPBridge: mcpRouter})
	if writeWithMCP.MCPVerified {
		t.Fatal("file write must NEVER set MCPVerified=true even with active connectionId")
	}

	// 5. Chooser 与 interaction_* 强制走 AskHuman，绝不走 Approve。
	chooserActor := &fakeTurnActor{askQueue: []pluginsdk.AskHumanResult{{Answered: true, Answer: "Plan B"}}}
	chooserOut := BridgePermission(context.Background(), chooserActor, PermissionRequest{
		ToolCall: &ToolCall{ToolCallID: "interaction_001", Title: "Choose approach"},
		Options: []PermissionOption{
			{OptionID: "opt-a", Name: "Plan A", Kind: "allow_once"},
			{OptionID: "opt-b", Name: "Plan B", Kind: "allow_once"},
		},
	}, ApprovalBridgeContext{})
	if chooserOut.Outcome != "selected" || chooserOut.OptionID != "opt-b" || len(chooserActor.approveReqs) != 0 {
		t.Fatalf("interaction/chooser must go strictly through AskHuman, got out=%+v approveReqs=%d", chooserOut, len(chooserActor.approveReqs))
	}

	// 6. 宿主拒绝与取消映射。
	denyActor := &fakeTurnActor{approveRes: pluginsdk.ApproveResult{Decision: pluginsdk.ApproveDecisionPolicyDeny}}
	denyOut := BridgePermission(context.Background(), denyActor, PermissionRequest{
		ToolCall: &ToolCall{ToolCallID: "tc-deny", Kind: "edit", Locations: []ToolLocation{{Path: "/workspace/demo/a.go"}}},
		Options:  stdOpts,
	}, ApprovalBridgeContext{})
	if denyOut.Outcome != "selected" || denyOut.OptionID != "opt-deny" {
		t.Fatalf("policy_denied must map to reject_once, got %+v", denyOut)
	}
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	cancelOut := BridgePermission(canceledCtx, actor, PermissionRequest{Options: stdOpts}, ApprovalBridgeContext{})
	if cancelOut.Outcome != "cancelled" {
		t.Fatalf("canceled context must map to cancelled, got %+v", cancelOut)
	}

	// 7. 回归 #123-1：空/空白 command/cmd 不得遮蔽后续 script/command_line，且须归为 ApproveOpBash。
	maskedCmdReq := BuildApproveRequest(context.Background(), PermissionRequest{
		SessionID: "s1",
		ToolCall: &ToolCall{
			ToolCallID: "tc-cmd-fallback",
			Kind:       "read",
			RawInput: map[string]any{
				"command": "   ",
				"cmd":     "",
				"script":  "cat /etc/hosts \r",
			},
		},
		Options: stdOpts,
	}, ApprovalBridgeContext{})
	if maskedCmdReq.Op != pluginsdk.ApproveOpBash || maskedCmdReq.Command != "cat /etc/hosts \r" {
		t.Fatalf("empty command/cmd must not shadow script: op=%q cmd=%q", maskedCmdReq.Op, maskedCmdReq.Command)
	}

	// 8. 回归 #123-2：v2 Subject.Command.CWD 遇非法路径形态须触发 B3 Fail-Closed（PathsComplete=false + ForceHuman=true）。
	for _, badCWD := range []string{"~/.ssh", "https://evil.test/dir", "file://remote-host/share", "/tmp/a\x00b"} {
		badCWDReq := BuildApproveRequest(context.Background(), PermissionRequest{
			SessionID: "s1",
			Subject: &PermissionSubject{
				Type:    PermissionSubjectCommand,
				Command: &CommandPermissionSubject{Command: "ls", CWD: badCWD, ToolCallID: "tc-bad-cwd"},
			},
			Options: stdOpts,
		}, ApprovalBridgeContext{})
		if badCWDReq.PathsComplete == nil || *badCWDReq.PathsComplete || !badCWDReq.ForceHuman {
			t.Fatalf("invalid Subject.Command.CWD %q must set PathsComplete=false and ForceHuman=true: %+v", badCWD, badCWDReq)
		}
	}

	// 9. 回归 #123-3：CustomInteractionHandler 返回 cancelled 即使携带 optionId 也绝不得翻转为 selected。
	cancelCustomOut := BridgePermission(context.Background(), actor, PermissionRequest{
		ToolCall: &ToolCall{ToolCallID: "interaction_custom_1", Title: "Ask user"},
		Options:  stdOpts,
	}, ApprovalBridgeContext{
		CustomInteractionHandler: func(_ context.Context, _ TurnActor, _ PermissionRequest, _ string) (PermissionOutcome, bool) {
			return PermissionOutcome{Outcome: "cancelled", OptionID: "opt-once", ExtraFields: map[string]any{"answers": "ignored"}}, true
		},
	})
	if cancelCustomOut.Outcome != "cancelled" || cancelCustomOut.OptionID != "" || len(cancelCustomOut.ExtraFields) != 0 {
		t.Fatalf("cancelled CustomInteractionHandler must stay cancelled without optionId/ExtraFields, got %+v", cancelCustomOut)
	}
	selectedCustomOut := BridgePermission(context.Background(), actor, PermissionRequest{
		ToolCall: &ToolCall{ToolCallID: "interaction_custom_2", Title: "Ask user"},
		Options:  stdOpts,
	}, ApprovalBridgeContext{
		CustomInteractionHandler: func(_ context.Context, _ TurnActor, _ PermissionRequest, _ string) (PermissionOutcome, bool) {
			return PermissionOutcome{Outcome: "selected", OptionID: "opt-once", ExtraFields: map[string]any{"answers": map[string]any{"0": "yes"}}}, true
		},
	})
	if selectedCustomOut.Outcome != "selected" || selectedCustomOut.OptionID != "opt-once" || selectedCustomOut.ExtraFields["answers"] == nil {
		t.Fatalf("selected CustomInteractionHandler must preserve optionId and ExtraFields, got %+v", selectedCustomOut)
	}
}

func TestCanonicalToolNormalization(t *testing.T) {
	if got := CanonicalizeToolName("replace_file_content", "edit", true); got != "edit" {
		t.Fatalf("got %q, want edit", got)
	}
	if got := CanonicalizeToolName("Run update_steps", "other", false); got != "todo_write" {
		t.Fatalf("got %q, want todo_write", got)
	}
	if got := CanonicalizeToolName("Run shell command", "execute", false); got != "bash" {
		t.Fatalf("got %q, want bash", got)
	}
	if got := CanonicalizeToolName("mcp:github:search", "other", true); got != "mcp__github__search" {
		t.Fatalf("got %q, want mcp__github__search", got)
	}
	norm := NormalizeToolInput(map[string]any{
		"AbsolutePath":       "/workspace/a.go",
		"CommandLine":        "echo hi \r",
		"Pattern":            "TODO",
		"TargetContent":      "old",
		"ReplacementContent": "new",
	})
	if norm["path"] != "/workspace/a.go" || norm["command"] != "echo hi \r" || norm["pattern"] != "TODO" ||
		norm["old_string"] != "old" || norm["new_string"] != "new" {
		t.Fatalf("unexpected NormalizeToolInput output: %+v", norm)
	}
}

func TestBridgeElicitationFormURLB4AndSubagent(t *testing.T) {
	// 1. Form 模式：保留合法空串 const:""、多选保留伴随 _other、且子代理归属透传到 Question。
	formReq := ElicitationRequest{
		Mode:    ElicitationModeForm,
		Message: "Configure release",
		RequestedSchema: map[string]any{
			"required": []any{"q1", "q2", "q3"},
			"properties": map[string]any{
				"q1": map[string]any{
					"type":  "string",
					"title": "Prefix",
					"oneOf": []any{
						map[string]any{"const": "", "title": "None"},
						map[string]any{"const": "v", "title": "v-prefix"},
					},
				},
				"q2": map[string]any{
					"type":     "array",
					"title":    "Modules",
					"minItems": 2,
					"items":    map[string]any{"enum": []any{"api", "ui", "cli"}},
				},
				"q2_other": map[string]any{"type": "string", "title": "Extra module note"},
				"q3":       map[string]any{"type": "boolean", "title": "Dry run?"},
			},
		},
	}
	subCtx := WithRouteContext(context.Background(), RouteContext{SubagentID: "c1", SubagentLabel: "Release Bot"})
	actor := &fakeTurnActor{
		askQueue: []pluginsdk.AskHumanResult{
			{Answered: true, Answer: "None"},
			{Answered: true, Answers: []string{"api", "ui"}},
			{Answered: true, Answer: "true"},
			{Answered: true, Answer: "also docs"},
		},
	}
	res := BridgeElicitation(subCtx, actor, formReq)
	if res.Action != "accept" || res.Content["q1"] != "" || res.Content["q3"] != true || res.Content["q2_other"] != "also docs" {
		t.Fatalf("unexpected form elicitation result: %+v", res)
	}
	if !strings.HasPrefix(actor.askReqs[0].Question, "[Subagent: Release Bot]") {
		t.Fatalf("expected subagent prefix on question, got %q", actor.askReqs[0].Question)
	}

	// 2. B4 前置校验：必填 integer 填入非数字无法产出合法值时必须 decline 而非发送非法 accept。
	badIntReq := ElicitationRequest{
		Mode: ElicitationModeForm,
		RequestedSchema: map[string]any{
			"required": []any{"retries"},
			"properties": map[string]any{
				"retries": map[string]any{"type": "integer", "title": "Retry count"},
			},
		},
	}
	badActor := &fakeTurnActor{askQueue: []pluginsdk.AskHumanResult{{Answered: true, Answer: "not-a-number"}}}
	if badRes := BridgeElicitation(context.Background(), badActor, badIntReq); badRes.Action != "decline" {
		t.Fatalf("expected decline for invalid required integer, got %+v", badRes)
	}

	// 3. URL 模式：HTTPS 渲染可点击 ActionURL，非 HTTPS 降级纯文字且不填 ActionURL。
	httpsActor := &fakeTurnActor{askQueue: []pluginsdk.AskHumanResult{{Answered: true}}}
	urlRes := BridgeElicitation(subCtx, httpsActor, ElicitationRequest{
		Mode:          ElicitationModeURL,
		ElicitationID: "el-1",
		URL:           "https://auth.example.test/verify",
		Message:       "Complete verification",
	})
	if urlRes.Action != "accept" || len(httpsActor.askReqs) != 1 || httpsActor.askReqs[0].ActionURL != "https://auth.example.test/verify" ||
		!strings.HasPrefix(httpsActor.askReqs[0].Question, "[Subagent: Release Bot]") {
		t.Fatalf("unexpected HTTPS URL elicitation: res=%+v reqs=%+v", urlRes, httpsActor.askReqs)
	}

	httpActor := &fakeTurnActor{askQueue: []pluginsdk.AskHumanResult{{Answered: true}}}
	_ = BridgeElicitation(context.Background(), httpActor, ElicitationRequest{
		Mode:          ElicitationModeURL,
		ElicitationID: "el-2",
		URL:           "http://user:secret@insecure.example.test/login",
		Message:       "Sign in",
	})
	if len(httpActor.askReqs) != 1 || httpActor.askReqs[0].ActionURL != "" || strings.Contains(httpActor.askReqs[0].Question, "secret") {
		t.Fatalf("non-HTTPS URL must degrade without clickable ActionURL or credentials: %+v", httpActor.askReqs)
	}

	// 4. MCP 零密钥指纹与三档配置校验。
	s1 := []pluginapi.EngineMCPServer{{Name: "docs", URL: "https://docs.local/mcp", Headers: map[string]string{"Authorization": "Bearer secret-a"}}}
	s2 := []pluginapi.EngineMCPServer{{Name: "docs", URL: "https://docs.local/mcp", Headers: map[string]string{"Authorization": "Bearer secret-b"}}}
	if ComputeMCPFingerprint(s1) != ComputeMCPFingerprint(s2) {
		t.Fatal("MCP fingerprint must NOT depend on secret header values")
	}
	built, err := BuildMCPServerConfigs(MCPBuildOptions{WireVersion: 2, SupportsHTTP: true, Servers: s1})
	if err != nil || built.Tier != MCPTierHTTP || len(built.WireServers) != 1 {
		t.Fatalf("unexpected HTTP MCP build: %+v err=%v", built, err)
	}
	if !CanReuseMCPServers(CollectMCPServerKeys(s1), "", CollectMCPServerKeys(append(s1, pluginapi.EngineMCPServer{Name: "new", URL: "https://new.local"})), "") {
		t.Fatal("adding an MCP server should still allow session reuse")
	}
	if CanReuseMCPServers(CollectMCPServerKeys(s1), "", nil, "") {
		t.Fatal("removing an MCP server must disallow session reuse")
	}
}
