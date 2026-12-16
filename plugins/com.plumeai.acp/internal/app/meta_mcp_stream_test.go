// meta_mcp_stream_test.go 验证 call_mcp_tool 在时间线流式事件与审批卡中的一致解包、
// 延迟参数补齐升级以及稀疏/null 终态更新防回退。
package app

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/presets"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func TestStreamAndApprovalUnwrapCallMCPToolConsistently(t *testing.T) {
	var approveReqs []pluginsdk.ApproveRequest
	srv := newParityTestServer(t, func(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
		stream := newTurnStreamState(ctx, run, presets.Default(), acpkit.ApprovalBridgeContext{
			Dialect:     presets.Default().Dialect,
			Enforcement: pluginsdk.EnforcementUnsandboxed,
		})
		defer stream.dispose()
		stream.setCodec(acpkit.NewWireCodecForVersion(acpkit.ProtocolVersionV2))

		// 1. 首帧仅报 call_mcp_tool，无参数。
		stream.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "tool_call",
			"toolCallId":    "mcp-call-1",
			"name":          "call_mcp_tool",
			"title":         "Run call_mcp_tool",
			"status":        "pending",
		})
		// 2. 次帧省略 name，仅补传 ServerName/ToolName/Arguments（含嵌套 toolSummary）。
		stream.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "tool_call_update",
			"toolCallId":    "mcp-call-1",
			"status":        "in_progress",
			"rawInput": map[string]any{
				"ServerName": "github",
				"ToolName":   "list_prs",
				"Arguments": map[string]any{
					"repo":        "plume",
					"state":       "open",
					"toolSummary": "List PRs",
				},
			},
		})
		// 3. 入站审批请求仅携带 toolCallId，依赖 Tracker 合并真实身份。
		out := stream.handlePermission(ctx, acpkit.PermissionRequest{
			SessionID: "s1",
			Title:     "call_mcp_tool",
			ToolCall:  &acpkit.ToolCall{ToolCallID: "mcp-call-1"},
			Options: []acpkit.PermissionOption{
				{OptionID: "allow-1", Name: "Allow", Kind: "allow_once"},
			},
		})
		if out.Outcome != "selected" || out.OptionID != "allow-1" {
			t.Errorf("unexpected permission outcome: %+v", out)
		}
		// 4. 终态更新显式传 rawInput: null，不得回退为 mcp_call。
		stream.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "tool_call_update",
			"toolCallId":    "mcp-call-1",
			"rawInput":      nil,
			"status":        "completed",
			"rawOutput":     "3 open PRs",
		})
		return pluginapi.EngineTurnResult{StopReason: "done"}, nil
	})

	h := plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithApproveHandler(func(_ context.Context, req pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
			approveReqs = append(approveReqs, req)
			return pluginsdk.ApproveResult{Decision: pluginsdk.ApproveDecisionAllowOnce}, nil
		}),
	)

	_, events, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID: presets.EngineAntigravity,
		Text:     "check prs",
	})
	if err != nil {
		t.Fatalf("RunEngineTurn: %v", err)
	}

	if len(approveReqs) != 1 {
		t.Fatalf("expected 1 approve request, got %d", len(approveReqs))
	}
	if approveReqs[0].ToolName != "mcp__github__list_prs" || approveReqs[0].Title != "github/list_prs" {
		t.Fatalf("unexpected approval request: ToolName=%q Title=%q", approveReqs[0].ToolName, approveReqs[0].Title)
	}

	var sawUpgradedStart, sawDone bool
	for _, ev := range events {
		if ev.ToolCallID != "mcp-call-1" {
			continue
		}
		if ev.Kind == "tool_start" && ev.ToolName == "mcp__github__list_prs" {
			var in map[string]any
			if err := json.Unmarshal(ev.ToolInput, &in); err != nil {
				t.Fatalf("unmarshal upgraded tool_start input: %v", err)
			}
			if in["repo"] != "plume" || in["state"] != "open" {
				t.Fatalf("expected unwrapped Arguments in tool_start, got %v", in)
			}
			if _, hasWrap := in["ServerName"]; hasWrap {
				t.Fatalf("wrapper key ServerName must be cleared on upgrade, got %v", in)
			}
			if _, hasSummary := in["toolSummary"]; hasSummary {
				t.Fatalf("toolSummary must be stripped from MCP tool input, got %v", in)
			}
			sawUpgradedStart = true
		}
		if ev.Kind == "tool_done" {
			if ev.ToolName != "mcp__github__list_prs" {
				t.Fatalf("tool_done regressed ToolName=%q, want mcp__github__list_prs", ev.ToolName)
			}
			sawDone = true
		}
	}
	if !sawUpgradedStart || !sawDone {
		t.Fatalf("expected upgraded tool_start (%v) and unwrapped tool_done (%v)", sawUpgradedStart, sawDone)
	}
}
