// policy_test.go 验证 Plume 四档权限映射与反向审批/问答统一转发至宿主及 fail-closed 行为。
package policy

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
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
	if err := pluginapi.ValidateAskHumanRequest(req); err != nil {
		return pluginsdk.AskHumanResult{}, err
	}
	if s.askHumanFn != nil {
		return s.askHumanFn(ctx, req)
	}
	return pluginsdk.AskHumanResult{}, errors.New("no askHuman handler")
}

func TestResolveTurnPolicyModes(t *testing.T) {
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

	// bypass 模式保留 dangerFullAccess 沙箱，但始终保持 on-request 审批策略（绝不下发 never 或关闭回调）。
	pBypass := ResolveTurnPolicy(TurnPolicyInput{PermissionMode: "bypass", Model: "gpt-5-codex"})
	if pBypass.EffectiveMode != "bypass" || pBypass.ThreadApprovalPolicy != "on-request" || pBypass.TurnApprovalPolicy != "on-request" {
		t.Fatalf("bypass mode must keep on-request approval policy, got %+v", pBypass)
	}
	if pBypass.ThreadSandbox != "danger-full-access" || pBypass.TurnSandboxPolicy["type"] != "dangerFullAccess" {
		t.Fatalf("bypass mode must preserve dangerFullAccess sandbox, got %+v", pBypass)
	}

	pReadOnly := ResolveTurnPolicy(TurnPolicyInput{PermissionMode: "bypass", ReadOnly: true})
	if pReadOnly.EffectiveMode != "read_only" || pReadOnly.ThreadSandbox != "read-only" {
		t.Fatalf("ReadOnly=true must override bypass mode to read_only/read-only: %+v", pReadOnly)
	}
}

func TestServerRequestRouterApprovalsAndFailClosed(t *testing.T) {
	router := NewServerRequestRouter()

	// 1. humanCommand 必须置 ForceHuman=true、AllowAlways=false，且即使宿主返回 AlwaysAllow 也只向 Codex 回传单次 accept。
	var captured pluginsdk.ApproveRequest
	actor := stubActor{
		approveFn: func(_ context.Context, req pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
			captured = req
			return pluginsdk.ApproveResult{Decision: pluginsdk.ApproveDecisionAlwaysAllow}, nil
		},
	}
	res, err := router.HandleRequest(context.Background(), protocol.MethodCommandExecutionRequestApproval, map[string]any{
		"kind":                   "humanCommand",
		"command":                "cat ~/.ssh/id_ed25519",
		"networkApprovalContext": map[string]any{"protocol": "https", "host": "api.example.com"},
		"availableDecisions":     []any{"accept", "decline", "cancel"},
	}, protocol.IntRPCID(1), ServerRequestContext{Actor: actor, CWD: "/repo"})
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["decision"] != "accept" {
		t.Fatalf("humanCommand must reply single accept, got %v", m["decision"])
	}
	if captured.Op != pluginsdk.ApproveOpBash || captured.Enforcement != pluginsdk.EnforcementSandboxed {
		t.Fatalf("expected ApproveOpBash+EnforcementSandboxed, got op=%q enf=%q", captured.Op, captured.Enforcement)
	}
	if !captured.ForceHuman || captured.AllowAlways || captured.Command != "cat ~/.ssh/id_ed25519" {
		t.Fatalf("unexpected humanCommand approve req: %+v", captured)
	}
	if !strings.Contains(captured.Description, "https://api.example.com") {
		t.Fatalf("expected networkApprovalContext preserved in description, got %q", captured.Description)
	}

	// 2. availableDecisions 不包含 accept 时 fail-closed 降级为 decline。
	noAcceptRes, err := router.HandleRequest(context.Background(), protocol.MethodCommandExecutionRequestApproval, map[string]any{
		"command":            "echo hi",
		"availableDecisions": []any{"decline", "cancel"},
	}, protocol.IntRPCID(2), ServerRequestContext{Actor: actor, CWD: "/repo"})
	if err != nil || noAcceptRes.(map[string]any)["decision"] != "decline" {
		t.Fatalf("expected decline when availableDecisions excludes accept, got %+v err=%v", noAcceptRes, err)
	}

	// 3. MCP 空 properties 审批型 elicitation 必须经 Approve 通道，拒绝时返回 decline。
	declineActor := stubActor{
		approveFn: func(context.Context, pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
			return pluginsdk.ApproveResult{Decision: pluginsdk.ApproveDecisionDenied}, nil
		},
	}
	mcpRes, err := router.HandleRequest(context.Background(), protocol.MethodMcpServerElicitationRequest, map[string]any{
		"mode":            "form",
		"serverName":      "github",
		"message":         "Delete repository?",
		"requestedSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		"_meta":           map[string]any{"codex_approval_kind": "mcp_tool_call", "tool_name": "delete_repo"},
	}, protocol.IntRPCID(3), ServerRequestContext{Actor: declineActor})
	if err != nil || mcpRes.(map[string]any)["action"] != "decline" {
		t.Fatalf("expected decline for rejected mcp_tool_call, got %+v err=%v", mcpRes, err)
	}

	// 4. 异常或无 actor 时严格 fail-closed（cancel）。
	failRes, err := router.HandleRequest(context.Background(), protocol.MethodCommandExecutionRequestApproval, map[string]any{
		"command": "rm -rf /",
	}, protocol.IntRPCID(4), ServerRequestContext{Actor: stubActor{}})
	if err != nil || failRes.(map[string]any)["decision"] != "cancel" {
		t.Fatalf("expected fail-closed cancel on approve error, got %+v err=%v", failRes, err)
	}

	// 5. 不支持的反向方法返回 -32601。
	_, err = router.HandleRequest(context.Background(), "unknown/method", nil, protocol.IntRPCID(5), ServerRequestContext{})
	var rpcErr *protocol.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.CodeMethodNotFound {
		t.Fatalf("expected -32601 RPCError, got %v", err)
	}
}

func TestServerRequestRouterUserInputAndMcpForm(t *testing.T) {
	router := NewServerRequestRouter()
	actor := stubActor{
		askHumanFn: func(_ context.Context, req pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error) {
			if len(req.Questions) > 0 && strings.Contains(req.Questions[0].Question, "count") {
				return pluginsdk.AskHumanResult{
					Outcome: pluginsdk.AskHumanOutcomeAnswered,
					Answers: []pluginsdk.AskHumanAnswer{{QuestionID: "q1", CustomText: "5"}},
				}, nil
			}
			return pluginsdk.AskHumanResult{
				Outcome: pluginsdk.AskHumanOutcomeAnswered,
				Answers: []pluginsdk.AskHumanAnswer{{QuestionID: "q1", Selected: []int{0}}},
			}, nil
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

func TestServerRequestRouterAlwaysForwardsToHostInFullModeAndMCP(t *testing.T) {
	router := NewServerRequestRouter()
	var captured []pluginsdk.ApproveRequest
	actor := stubActor{
		approveFn: func(_ context.Context, req pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
			captured = append(captured, req)
			return pluginsdk.ApproveResult{Decision: pluginsdk.ApproveDecisionAutoAllowed}, nil
		},
	}

	// 1. 即使在 bypass 模式或 plume MCP 服务下，插件也不得本地跳过审批，全部转发给 Plume 宿主统一裁决。
	resCmd, err := router.HandleRequest(context.Background(), protocol.MethodCommandExecutionRequestApproval, map[string]any{
		"command": "go test ./...",
	}, protocol.IntRPCID(21), ServerRequestContext{Actor: actor, PermissionMode: "bypass", CWD: "/repo"})
	if err != nil || resCmd.(map[string]any)["decision"] != "accept" {
		t.Fatalf("expected host-approved command accept, got res=%+v err=%v", resCmd, err)
	}

	resFile, err := router.HandleRequest(context.Background(), protocol.MethodFileChangeRequestApproval, map[string]any{
		"grantRoot": "/repo/internal",
	}, protocol.IntRPCID(22), ServerRequestContext{Actor: actor, PermissionMode: "bypass", CWD: "/repo"})
	if err != nil || resFile.(map[string]any)["decision"] != "accept" {
		t.Fatalf("expected host-approved file change accept, got res=%+v err=%v", resFile, err)
	}

	resPerm, err := router.HandleRequest(context.Background(), protocol.MethodPermissionsRequestApproval, map[string]any{
		"permissions": map[string]any{"fileSystem": map[string]any{"read": []any{"~/.codex/auth.json"}}},
	}, protocol.IntRPCID(23), ServerRequestContext{Actor: actor, PermissionMode: "bypass", CWD: "/repo"})
	if err != nil || resPerm.(map[string]any)["scope"] != "turn" {
		t.Fatalf("expected host-approved permissions with turn scope, got res=%+v err=%v", resPerm, err)
	}

	resMCP, err := router.HandleRequest(context.Background(), protocol.MethodMcpServerElicitationRequest, map[string]any{
		"mode":            "form",
		"serverName":      "plume",
		"message":         `Allow the plume MCP server to run tool "skill"?`,
		"requestedSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		"_meta":           map[string]any{"codex_approval_kind": "mcp_tool_call", "tool_name": "skill"},
	}, protocol.IntRPCID(24), ServerRequestContext{Actor: actor, PermissionMode: "bypass", CWD: "/repo"})
	if err != nil || resMCP.(map[string]any)["action"] != "accept" || resMCP.(map[string]any)["_meta"] != nil {
		t.Fatalf("expected host-approved mcp_tool_call with nil _meta, got res=%+v err=%v", resMCP, err)
	}

	if len(captured) != 4 {
		t.Fatalf("expected all 4 requests forwarded to host Approve in full mode, got %d", len(captured))
	}
	if captured[0].Op != pluginsdk.ApproveOpBash || captured[0].Enforcement != pluginsdk.EnforcementSandboxed {
		t.Fatalf("unexpected cmd req: %+v", captured[0])
	}
	if captured[1].Op != pluginsdk.ApproveOpWrite || captured[1].PathsComplete == nil || !*captured[1].PathsComplete {
		t.Fatalf("unexpected file req: %+v", captured[1])
	}
	if captured[2].Op != pluginsdk.ApproveOpConfirm || len(captured[2].Paths) == 0 {
		t.Fatalf("unexpected perm req: %+v", captured[2])
	}
	if captured[3].Op != pluginsdk.ApproveOpConfirm || captured[3].ToolName != "skill" {
		t.Fatalf("unexpected mcp req: %+v", captured[3])
	}

	// 2. 路径截断时须将 PathsTruncated、PathsComplete=false 与 ForceHuman=true 上报宿主。
	cache := NewFileChangeCache()
	rawChanges := make([]any, 0, maxCachedFilePathsPerItem+5)
	for i := 0; i < maxCachedFilePathsPerItem+5; i++ {
		rawChanges = append(rawChanges, map[string]any{"path": "/repo/f" + string(rune('a'+i%26)) + ".go", "kind": "update"})
	}
	cache.RecordForThread("thr-1", "fc-trunc", rawChanges)
	_, err = router.HandleRequest(context.Background(), protocol.MethodFileChangeRequestApproval, map[string]any{
		"threadId": "thr-1",
		"itemId":   "fc-trunc",
	}, protocol.IntRPCID(25), ServerRequestContext{
		Actor:             actor,
		PermissionMode:    "bypass",
		CWD:               "/repo",
		LookupFileChanges: cache.LookupWithThread,
	})
	if err != nil {
		t.Fatal(err)
	}
	truncReq := captured[len(captured)-1]
	if truncReq.PathsTruncated != 5 || truncReq.PathsComplete == nil || *truncReq.PathsComplete || !truncReq.ForceHuman || truncReq.AllowAlways {
		t.Fatalf("truncated fileChange must report PathsTruncated=5, PathsComplete=false, ForceHuman=true, AllowAlways=false: %+v", truncReq)
	}
}
