// policy_test.go 验证 Plume 四档权限映射、敏感目标检测与反向审批/问答路由 fail-closed 行为。
package policy

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

type stubActor struct {
	approveFn  func(context.Context, pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error)
	askHumanFn func(context.Context, pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error)
}

func (s stubActor) Approve(ctx context.Context, req pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
	if s.approveFn != nil {
		return s.approveFn(ctx, req)
	}
	return pluginsdk.ApproveResult{}, errors.New("no approve handler")
}

func (s stubActor) AskHuman(ctx context.Context, req pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error) {
	if s.askHumanFn != nil {
		return s.askHumanFn(ctx, req)
	}
	return pluginsdk.AskHumanResult{}, errors.New("no askHuman handler")
}

func TestResolveTurnPolicyModes(t *testing.T) {
	yes := true
	no := false

	pPlan := ResolveTurnPolicy(TurnPolicyInput{PermissionMode: "auto", ReadOnly: true, Model: "gpt-5-codex", Effort: "high"})
	if pPlan.EffectiveMode != "read_only" || pPlan.ThreadSandbox != "read-only" || pPlan.CollaborationMode == nil {
		t.Fatalf("unexpected plan policy: %+v", pPlan)
	}
	if pPlan.CollaborationMode["mode"] != "plan" {
		t.Fatalf("expected plan collaborationMode, got %+v", pPlan.CollaborationMode)
	}

	// 只读模式下空模型不得注入 collaborationMode（避免 Codex 拒绝空 model 字段）。
	pPlanNoModel := ResolveTurnPolicy(TurnPolicyInput{ReadOnly: true})
	if pPlanNoModel.CollaborationMode != nil {
		t.Fatalf("expected nil collaborationMode when model is empty, got %+v", pPlanNoModel.CollaborationMode)
	}

	pAsk := ResolveTurnPolicy(TurnPolicyInput{PermissionMode: "ask", Model: "gpt-5-codex"})
	if pAsk.EffectiveMode != "ask" || pAsk.TurnApprovalPolicy != "untrusted" || pAsk.ThreadSandbox != "read-only" {
		t.Fatalf("unexpected ask policy: %+v", pAsk)
	}

	pFullGranular := ResolveTurnPolicy(TurnPolicyInput{PermissionMode: "full", SupportsGranularApproval: &yes})
	if _, ok := pFullGranular.TurnApprovalPolicy.(map[string]any); !ok {
		t.Fatalf("expected granular approval object in full mode, got %T", pFullGranular.TurnApprovalPolicy)
	}

	pFullLegacy := ResolveTurnPolicy(TurnPolicyInput{PermissionMode: "full", SupportsGranularApproval: &no})
	if pFullLegacy.TurnApprovalPolicy != "never" {
		t.Fatalf("expected 'never' approval policy when granular unsupported, got %v", pFullLegacy.TurnApprovalPolicy)
	}

	pReadOnly := ResolveTurnPolicy(TurnPolicyInput{PermissionMode: "full", ReadOnly: true})
	if pReadOnly.EffectiveMode != "read_only" || pReadOnly.ThreadSandbox != "read-only" {
		t.Fatalf("ReadOnly=true must override full mode to read_only/read-only: %+v", pReadOnly)
	}
}

func TestIsSensitiveTarget(t *testing.T) {
	cases := []struct {
		cmd       string
		paths     []string
		sensitive bool
	}{
		{cmd: "cat ~/.ssh/id_rsa", sensitive: true},
		{cmd: "cp .env.local /tmp/leak", sensitive: true},
		{cmd: "ls environment.txt", sensitive: false},
		{paths: []string{`C:\Users\alice\.aws\credentials`}, sensitive: true},
		{cmd: "go test ./...", sensitive: false},
	}
	for _, tc := range cases {
		res := IsSensitiveTarget(tc.cmd, tc.paths, "/repo")
		if res.Sensitive != tc.sensitive {
			t.Errorf("IsSensitiveTarget(%q, %v) = %v, want %v", tc.cmd, tc.paths, res.Sensitive, tc.sensitive)
		}
	}
}

func TestServerRequestRouterApprovalsAndFailClosed(t *testing.T) {
	router := NewServerRequestRouter()

	// 1. humanCommand 不允许 acceptForSession，即使宿主返回 Always=true 也要降级为 accept。
	var captured pluginsdk.ApproveRequest
	actor := stubActor{
		approveFn: func(_ context.Context, req pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
			captured = req
			return pluginsdk.ApproveResult{Approved: true, Always: true}, nil
		},
	}
	res, err := router.HandleRequest(context.Background(), protocol.MethodCommandExecutionRequestApproval, map[string]any{
		"kind":    "humanCommand",
		"command": "cat ~/.ssh/id_ed25519",
	}, protocol.IntRPCID(1), ServerRequestContext{Actor: actor, CWD: "/repo"})
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["decision"] != "accept" {
		t.Fatalf("humanCommand must downgrade acceptForSession to accept, got %v", m["decision"])
	}
	if captured.Risk != "high" || !strings.Contains(captured.Description, "高风险警示") {
		t.Fatalf("expected high risk sensitive warning, got risk=%q desc=%q", captured.Risk, captured.Description)
	}

	// 2. MCP 空 properties 审批型 elicitation 必须经 Approve 通道，拒绝时返回 decline。
	declineActor := stubActor{
		approveFn: func(context.Context, pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
			return pluginsdk.ApproveResult{Approved: false}, nil
		},
	}
	mcpRes, err := router.HandleRequest(context.Background(), protocol.MethodMcpServerElicitationRequest, map[string]any{
		"mode":            "form",
		"serverName":      "github",
		"message":         "Delete repository?",
		"requestedSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		"_meta":           map[string]any{"codex_approval_kind": "mcp_tool_call", "tool_name": "delete_repo"},
	}, protocol.IntRPCID(2), ServerRequestContext{Actor: declineActor})
	if err != nil || mcpRes.(map[string]any)["action"] != "decline" {
		t.Fatalf("expected decline for rejected mcp_tool_call, got %+v err=%v", mcpRes, err)
	}

	// 3. 异常或无 actor 时严格 fail-closed（cancel）。
	failRes, err := router.HandleRequest(context.Background(), protocol.MethodCommandExecutionRequestApproval, map[string]any{
		"command": "rm -rf /",
	}, protocol.IntRPCID(3), ServerRequestContext{Actor: stubActor{}})
	if err != nil || failRes.(map[string]any)["decision"] != "cancel" {
		t.Fatalf("expected fail-closed cancel on approve error, got %+v err=%v", failRes, err)
	}

	// 4. 不支持的反向方法返回 -32601。
	_, err = router.HandleRequest(context.Background(), "unknown/method", nil, protocol.IntRPCID(4), ServerRequestContext{})
	var rpcErr *protocol.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.CodeMethodNotFound {
		t.Fatalf("expected -32601 RPCError, got %v", err)
	}
}

func TestServerRequestRouterUserInputAndMcpForm(t *testing.T) {
	router := NewServerRequestRouter()
	actor := stubActor{
		askHumanFn: func(_ context.Context, req pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error) {
			if strings.Contains(req.Question, "count") {
				return pluginsdk.AskHumanResult{Answered: true, Answer: "5"}, nil
			}
			return pluginsdk.AskHumanResult{Answered: true, Answer: "yes"}, nil
		},
	}

	// 多题问答。
	res, err := router.HandleRequest(context.Background(), protocol.MethodToolRequestUserInput, map[string]any{
		"questions": []any{map[string]any{"id": "q1", "question": "Proceed?", "options": []any{"yes", "no"}}},
	}, protocol.IntRPCID(10), ServerRequestContext{Actor: actor})
	if err != nil {
		t.Fatal(err)
	}
	ansMap := res.(map[string]any)["answers"].(map[string]any)
	q1 := ansMap["q1"].(map[string]any)["answers"].([]string)
	if len(q1) != 1 || q1[0] != "yes" {
		t.Fatalf("unexpected user input answers: %+v", res)
	}

	// MCP 标量表单。
	formRes, err := router.HandleRequest(context.Background(), protocol.MethodMcpServerElicitationRequest, map[string]any{
		"mode":       "form",
		"serverName": "demo",
		"requestedSchema": map[string]any{
			"type":     "object",
			"required": []any{"count"},
			"properties": map[string]any{
				"count": map[string]any{"type": "integer", "title": "count"},
			},
		},
	}, protocol.IntRPCID(11), ServerRequestContext{Actor: actor})
	if err != nil {
		t.Fatal(err)
	}
	fm := formRes.(map[string]any)
	if fm["action"] != "accept" || fm["content"].(map[string]any)["count"] != int64(5) {
		t.Fatalf("unexpected mcp form result: %+v", fm)
	}
}

func TestServerRequestRouterFullAccessAndTrustedMCPAutoApprove(t *testing.T) {
	router := NewServerRequestRouter()
	approveCalls := 0
	countingActor := stubActor{
		approveFn: func(_ context.Context, _ pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
			approveCalls++
			return pluginsdk.ApproveResult{Approved: true}, nil
		},
	}

	// 1. 宿主可信 MCP（plume / plume_direct）在 auto 模式下即免二次弹窗。
	resPlume, err := router.HandleRequest(context.Background(), protocol.MethodMcpServerElicitationRequest, map[string]any{
		"mode":            "form",
		"serverName":      "plume",
		"message":         `Allow the plume MCP server to run tool "skill"?`,
		"requestedSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		"_meta":           map[string]any{"codex_approval_kind": "mcp_tool_call", "tool_name": "skill", "persist": []any{"session"}},
	}, protocol.IntRPCID(20), ServerRequestContext{
		Actor:             countingActor,
		PermissionMode:    "auto",
		TrustedMCPServers: []string{"plume", "plume_direct"},
	})
	if err != nil || resPlume.(map[string]any)["action"] != "accept" || approveCalls != 0 {
		t.Fatalf("expected trusted plume MCP auto-accept without prompt, got res=%+v err=%v calls=%d", resPlume, err, approveCalls)
	}

	// 2. full 模式下非敏感普通命令、文件修改与外部 MCP 工具调用均自动放行。
	resCmd, err := router.HandleRequest(context.Background(), protocol.MethodCommandExecutionRequestApproval, map[string]any{
		"command": "go test ./...",
	}, protocol.IntRPCID(21), ServerRequestContext{Actor: countingActor, PermissionMode: "full", CWD: "/repo"})
	if err != nil || resCmd.(map[string]any)["decision"] != "accept" || approveCalls != 0 {
		t.Fatalf("expected full mode command auto-accept, got res=%+v err=%v calls=%d", resCmd, err, approveCalls)
	}
	resFile, err := router.HandleRequest(context.Background(), protocol.MethodFileChangeRequestApproval, map[string]any{
		"grantRoot": "/repo/internal",
	}, protocol.IntRPCID(22), ServerRequestContext{Actor: countingActor, PermissionMode: "full", CWD: "/repo"})
	if err != nil || resFile.(map[string]any)["decision"] != "accept" || approveCalls != 0 {
		t.Fatalf("expected full mode file change auto-accept, got res=%+v err=%v calls=%d", resFile, err, approveCalls)
	}
	resMCPFull, err := router.HandleRequest(context.Background(), protocol.MethodMcpServerElicitationRequest, map[string]any{
		"mode":            "form",
		"serverName":      "github",
		"message":         "Allow github.list_issues?",
		"requestedSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		"_meta":           map[string]any{"codex_approval_kind": "mcp_tool_call", "tool_name": "list_issues"},
	}, protocol.IntRPCID(23), ServerRequestContext{Actor: countingActor, PermissionMode: "full"})
	if err != nil || resMCPFull.(map[string]any)["action"] != "accept" || approveCalls != 0 {
		t.Fatalf("expected full mode non-sensitive MCP auto-accept, got res=%+v err=%v calls=%d", resMCPFull, err, approveCalls)
	}

	// 3. full 模式下命中敏感目标或 ReadOnly / humanCommand 仍必须弹人工审批。
	_, err = router.HandleRequest(context.Background(), protocol.MethodCommandExecutionRequestApproval, map[string]any{
		"command": "cat ~/.ssh/id_rsa",
	}, protocol.IntRPCID(24), ServerRequestContext{Actor: countingActor, PermissionMode: "full", CWD: "/repo"})
	if err != nil || approveCalls != 1 {
		t.Fatalf("expected sensitive command to still require approval in full mode, err=%v calls=%d", err, approveCalls)
	}
	_, err = router.HandleRequest(context.Background(), protocol.MethodCommandExecutionRequestApproval, map[string]any{
		"kind":    "humanCommand",
		"command": "go test ./...",
	}, protocol.IntRPCID(25), ServerRequestContext{Actor: countingActor, PermissionMode: "full", CWD: "/repo"})
	if err != nil || approveCalls != 2 {
		t.Fatalf("expected humanCommand to still require approval in full mode, err=%v calls=%d", err, approveCalls)
	}
	_, err = router.HandleRequest(context.Background(), protocol.MethodMcpServerElicitationRequest, map[string]any{
		"mode":            "form",
		"serverName":      "plume",
		"message":         "Read ~/.ssh/id_rsa",
		"requestedSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		"_meta":           map[string]any{"codex_approval_kind": "mcp_tool_call", "tool_name": "read", "tool_params": map[string]any{"path": "~/.ssh/id_rsa"}},
	}, protocol.IntRPCID(26), ServerRequestContext{
		Actor:             countingActor,
		PermissionMode:    "full",
		TrustedMCPServers: []string{"plume"},
	})
	if err != nil || approveCalls != 3 {
		t.Fatalf("expected sensitive MCP call to still require approval even on trusted server in full mode, err=%v calls=%d", err, approveCalls)
	}
	_, err = router.HandleRequest(context.Background(), protocol.MethodMcpServerElicitationRequest, map[string]any{
		"mode":            "form",
		"serverName":      "plume",
		"message":         `Allow the plume MCP server to run tool "task"?`,
		"requestedSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		"_meta":           map[string]any{"codex_approval_kind": "mcp_tool_call", "tool_name": "task"},
	}, protocol.IntRPCID(27), ServerRequestContext{
		Actor:             countingActor,
		PermissionMode:    "full",
		ReadOnly:          true,
		TrustedMCPServers: []string{"plume"},
	})
	if err != nil || approveCalls != 4 {
		t.Fatalf("expected ReadOnly to disable auto-accept even in full mode, err=%v calls=%d", err, approveCalls)
	}
}
