package policy

import (
	"context"
	"testing"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

type parityStubActor struct {
	approveRes pluginsdk.ApproveResult
	askRes     pluginsdk.AskHumanResult
	lastAsk    pluginsdk.AskHumanRequest
}

func (a *parityStubActor) Approve(_ context.Context, _ pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
	return a.approveRes, nil
}

func (a *parityStubActor) AskHuman(_ context.Context, req pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error) {
	if err := pluginapi.ValidateAskHumanRequest(req); err != nil {
		return pluginsdk.AskHumanResult{}, err
	}
	a.lastAsk = req
	return a.askRes, nil
}

func TestMcpURLElicitationCancelVsDeclineSemantics(t *testing.T) {
	router := NewServerRequestRouter()

	// 点卡片关闭/取消（Dismissed）必须返回 cancel，防止 Codex 浏览器插件将 decline 存为永久站点拒绝。
	actorDeclined := &parityStubActor{askRes: pluginsdk.AskHumanResult{Outcome: pluginsdk.AskHumanOutcomeDismissed}}
	res, err := router.HandleRequest(context.Background(), protocol.MethodMcpServerElicitationRequest, map[string]any{
		"mode":       "url",
		"serverName": "browser",
		"message":    "Authorize site",
		"url":        "https://example.com/auth",
	}, protocol.RPCID{Key: "u1"}, ServerRequestContext{Actor: actorDeclined})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if m := res.(map[string]any); m["action"] != "cancel" {
		t.Fatalf("expected cancel on card dismiss, got %#v", m)
	}

	// 仅显式选择「永久拒绝该站点」才返回 decline。
	actorExplicitDeny := &parityStubActor{askRes: pluginsdk.AskHumanResult{
		Outcome: pluginsdk.AskHumanOutcomeAnswered,
		Answers: []pluginsdk.AskHumanAnswer{{QuestionID: "q1", Selected: []int{2}}},
	}}
	res2, err := router.HandleRequest(context.Background(), protocol.MethodMcpServerElicitationRequest, map[string]any{
		"mode":       "url",
		"serverName": "browser",
		"message":    "Authorize site",
		"url":        "https://example.com/auth",
	}, protocol.RPCID{Key: "u2"}, ServerRequestContext{Actor: actorExplicitDeny})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if m := res2.(map[string]any); m["action"] != "decline" {
		t.Fatalf("expected decline on explicit site block, got %#v", m)
	}

	// 选「已完成授权」返回 accept。
	actorAccept := &parityStubActor{askRes: pluginsdk.AskHumanResult{
		Outcome: pluginsdk.AskHumanOutcomeAnswered,
		Answers: []pluginsdk.AskHumanAnswer{{QuestionID: "q1", Selected: []int{0}}},
	}}
	res3, err := router.HandleRequest(context.Background(), protocol.MethodMcpServerElicitationRequest, map[string]any{
		"mode":       "url",
		"serverName": "browser",
		"message":    "Authorize site",
	}, protocol.RPCID{Key: "u3"}, ServerRequestContext{Actor: actorAccept})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if m := res3.(map[string]any); m["action"] != "accept" {
		t.Fatalf("expected accept, got %#v", m)
	}
}

func TestMcpToolCallApprovalNeverWritesCodexSidePersistMeta(t *testing.T) {
	router := NewServerRequestRouter()

	// Plume 独占永久授权：即使宿主返回 AlwaysAllow 且对端声明 persist/allowPersistentApproval，回传 _meta 恒为 nil。
	actorAlways := &parityStubActor{approveRes: pluginsdk.ApproveResult{Decision: pluginsdk.ApproveDecisionAlwaysAllow}}
	res, err := router.HandleRequest(context.Background(), protocol.MethodMcpServerElicitationRequest, map[string]any{
		"mode":            "form",
		"serverName":      "linear",
		"message":         "Allow linear.list_issues?",
		"requestedSchema": map[string]any{"properties": map[string]any{}},
		"_meta": map[string]any{
			"codex_approval_kind": "mcp_tool_call",
			"tool_name":           "list_issues",
			"persist":             []any{"session", "always"},
		},
	}, protocol.RPCID{Key: "m1"}, ServerRequestContext{Actor: actorAlways})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	m := res.(map[string]any)
	if m["action"] != "accept" || m["_meta"] != nil {
		t.Fatalf("expected single accept with _meta=nil (Plume-exclusive AlwaysAllow), got %#v", m)
	}

	resAlways, err := router.HandleRequest(context.Background(), protocol.MethodMcpServerElicitationRequest, map[string]any{
		"mode":            "form",
		"serverName":      "linear",
		"requestedSchema": map[string]any{"properties": map[string]any{}},
		"_meta": map[string]any{
			"codex_approval_kind":     "mcp_tool_call",
			"allowPersistentApproval": true,
		},
	}, protocol.RPCID{Key: "m2"}, ServerRequestContext{Actor: actorAlways})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	m2 := resAlways.(map[string]any)
	if m2["action"] != "accept" || m2["_meta"] != nil {
		t.Fatalf("expected single accept with _meta=nil, got %#v", m2)
	}
}
