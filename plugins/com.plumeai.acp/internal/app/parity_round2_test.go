package app

import (
	"context"
	"strings"
	"testing"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func newParityTestServer(t *testing.T, runTurn func(context.Context, pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error)) *pluginsdk.Server {
	t.Helper()
	srv := pluginsdk.New(pluginapi.Identity{
		ID:      PluginID,
		Version: PluginVersion,
		API:     pluginapi.V2_2Range,
	})
	if err := srv.Engine(antigravity.EngineID, pluginsdk.EngineHandler{
		ListModels: func(_ context.Context, _ pluginapi.EngineModelsRequest, _ *pluginsdk.Host) (pluginapi.EngineModelsResponse, error) {
			return pluginapi.EngineModelsResponse{}, nil
		},
		RunTurn: runTurn,
	}); err != nil {
		t.Fatalf("register engine: %v", err)
	}
	return srv
}

func TestInteractionAndChooserRouteToAskHumanWithExactOptionID(t *testing.T) {
	var sawApprove bool
	var lastAsk pluginsdk.AskHumanRequest
	var interactionOut, chooserOut, invalidOut acpkit.PermissionOutcome

	var askStep int
	srv := newParityTestServer(t, func(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
		st := newTurnStreamState(ctx, run, antigravity.DefaultDialect, acpkit.PermissionEvalContext{
			Dialect:        antigravity.DefaultDialect,
			WorkspaceCWD:   "/repo",
			PermissionMode: "auto",
		})
		defer st.dispose()

		// 1. interaction_* 提问请求：选择第 2 个选项，必须精确返回 opt-b。
		interactionOut = st.handlePermission(ctx, acpkit.PermissionRequest{
			ToolCall: &acpkit.PermissionToolCall{
				ToolCallID: "interaction_001",
				Title:      "Choose deployment target",
				Kind:       "other",
			},
			Options: []acpkit.PermissionOption{
				{OptionID: "opt-a", Name: "Staging", Kind: "allow_once"},
				{OptionID: "opt-b", Name: "Production", Kind: "allow_once"},
			},
		})

		// 2. Chooser 请求（含安全警告）：选择第 2 个选项，且警告文案须展示在提问中。
		chooserOut = st.handlePermission(ctx, acpkit.PermissionRequest{
			ToolCall: &acpkit.PermissionToolCall{
				ToolCallID: "tc-chooser",
				Title:      "Select strategy",
				Kind:       "other",
			},
			Options: []acpkit.PermissionOption{
				{OptionID: "strat-1", Name: "Conservative", Kind: "allow_once"},
				{
					OptionID: "strat-2", Name: "Aggressive", Kind: "allow_once",
					Meta: map[string]any{"agy.security.warning": map[string]any{"message": "Modifies build cache"}},
				},
			},
		})

		// 3. 自由文本不匹配任何选项时必须 fail-closed 返回 cancelled。
		invalidOut = st.handlePermission(ctx, acpkit.PermissionRequest{
			ToolCall: &acpkit.PermissionToolCall{ToolCallID: "interaction_002", Title: "Pick one"},
			Options:  []acpkit.PermissionOption{{OptionID: "opt-1", Name: "One", Kind: "allow_once"}},
		})
		return pluginapi.EngineTurnResult{StopReason: "done"}, nil
	})
	h := plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithApproveHandler(func(_ context.Context, _ pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
			sawApprove = true
			return pluginsdk.ApproveResult{Approved: true}, nil
		}),
		plugintest.WithAskHumanHandler(func(_ context.Context, req pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error) {
			askStep++
			lastAsk = req
			switch askStep {
			case 1:
				return pluginsdk.AskHumanResult{Answered: true, Answer: "Production"}, nil
			case 2:
				if !strings.Contains(req.Question, "Modifies build cache") {
					t.Errorf("expected security warning in chooser prompt, got %q", req.Question)
				}
				return pluginsdk.AskHumanResult{Answered: true, Answer: "Aggressive"}, nil
			default:
				return pluginsdk.AskHumanResult{Answered: true, Answer: "Free text not in options"}, nil
			}
		}),
	)

	if _, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: "antigravity", Text: "go"}); err != nil {
		t.Fatalf("RunEngineTurn failed: %v", err)
	}
	if sawApprove {
		t.Fatalf("interaction/chooser must route to AskHuman, not Approve")
	}
	if interactionOut.Outcome != "selected" || interactionOut.OptionID != "opt-b" {
		t.Fatalf("expected interaction opt-b, got %+v", interactionOut)
	}
	if chooserOut.Outcome != "selected" || chooserOut.OptionID != "strat-2" {
		t.Fatalf("expected chooser strat-2, got %+v", chooserOut)
	}
	if invalidOut.Outcome != "cancelled" {
		t.Fatalf("expected fail-closed cancelled on invalid choice, got %+v (lastAsk=%+v)", invalidOut, lastAsk)
	}
}

func TestSecurityWarningTextShownInApprovalDescription(t *testing.T) {
	var seenApprove pluginsdk.ApproveRequest
	srv := newParityTestServer(t, func(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
		st := newTurnStreamState(ctx, run, antigravity.DefaultDialect, acpkit.PermissionEvalContext{
			Dialect:        antigravity.DefaultDialect,
			WorkspaceCWD:   "/repo",
			PermissionMode: "auto",
		})
		defer st.dispose()
		_ = st.handlePermission(ctx, acpkit.PermissionRequest{
			ToolCall: &acpkit.PermissionToolCall{
				ToolCallID: "tc-warn-desc",
				Title:      "Run shell command",
				Kind:       "execute",
			},
			Options: []acpkit.PermissionOption{
				{OptionID: "allow_once", Name: "Allow once", Kind: "allow_once"},
				{
					OptionID: "allow_always", Name: "Allow always", Kind: "allow_always",
					Meta: map[string]any{
						"agy.security.warning": map[string]any{
							"title":   "Broad command allowlist",
							"message": "Allows running arbitrary git subcommands without prompting.",
						},
					},
				},
			},
		})
		return pluginapi.EngineTurnResult{StopReason: "done"}, nil
	})
	h := plugintest.New(t, srv, plugintest.WithAllCapabilities(), plugintest.WithApproveHandler(func(_ context.Context, req pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
		seenApprove = req
		return pluginsdk.ApproveResult{Approved: true}, nil
	}))

	if _, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: "antigravity", Text: "go"}); err != nil {
		t.Fatalf("RunEngineTurn failed: %v", err)
	}
	if !strings.Contains(seenApprove.Description, "Allows running arbitrary git subcommands") {
		t.Fatalf("expected security warning message in approval description, got %q", seenApprove.Description)
	}
}

func TestExecuteNonZeroExitCodeAndCombinedOutputNormalization(t *testing.T) {
	norm := antigravity.NormalizeToolUpdate(map[string]any{
		"toolCallId": "cmd-fail-1",
		"toolName":   "run_command",
		"kind":       "execute",
		"status":     "completed",
		"rawOutput": map[string]any{
			"command_line":    "go test ./...",
			"working_dir":     "/repo",
			"combined_output": "FAIL github.com/example/pkg\nexit status 1",
			"exit_code":       float64(1),
		},
	})
	if norm.Status != "failed" || !norm.IsError {
		t.Fatalf("expected non-zero exit_code to flip status to failed + IsError=true, got %+v", norm)
	}
	if norm.RawOutput != "FAIL github.com/example/pkg\nexit status 1" {
		t.Fatalf("expected combined_output extracted directly without JSON wrapper, got %q", norm.RawOutput)
	}
	if norm.RawInput["command"] != "go test ./..." || norm.RawInput["cwd"] != "/repo" {
		t.Fatalf("expected command/cwd fallback from rawOutput, got %#v", norm.RawInput)
	}
}

func TestElicitationNumericSortMultiSelectBoolAndPlaceholderMessage(t *testing.T) {
	req := acpkit.ElicitationRequest{
		Message: "The agent has 3 questions.",
		RequestedSchema: map[string]any{
			"required": []any{"q1", "q2"},
			"properties": map[string]any{
				"q10": map[string]any{"type": "boolean", "title": "Enable telemetry?"},
				"q2": map[string]any{
					"type":  "array",
					"title": "Select frameworks",
					"items": map[string]any{"enum": []any{"React", "Vue", "Svelte"}},
				},
				"q2_other": map[string]any{"type": "string"},
				"q1":       map[string]any{"type": "string"},
			},
		},
	}

	qs := acpkit.ParseElicitationQuestions(req)
	if len(qs) != 3 || qs[0].ID != "q1" || qs[1].ID != "q2" || qs[2].ID != "q10" {
		t.Fatalf("expected numeric order q1, q2, q10, got %+v", qs)
	}
	if qs[0].Prompt != "q1" {
		t.Fatalf("placeholder 'The agent has 3 questions.' must be stripped, got %q", qs[0].Prompt)
	}
	if !qs[1].MultiSelect || qs[1].OtherKey != "q2_other" {
		t.Fatalf("expected q2 MultiSelect with q2_other, got %+v", qs[1])
	}
	if qs[2].Type != "boolean" || len(qs[2].Options) != 2 {
		t.Fatalf("expected q10 boolean options, got %+v", qs[2])
	}

	var elResult acpkit.ElicitationResult
	step := 0
	srv := newParityTestServer(t, func(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
		st := newTurnStreamState(ctx, run, antigravity.DefaultDialect, acpkit.PermissionEvalContext{})
		defer st.dispose()
		elResult = st.handleElicitation(ctx, req)
		return pluginapi.EngineTurnResult{StopReason: "done"}, nil
	})
	h := plugintest.New(t, srv, plugintest.WithAllCapabilities(), plugintest.WithAskHumanHandler(func(_ context.Context, _ pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error) {
		step++
		switch step {
		case 1:
			return pluginsdk.AskHumanResult{Answered: true, Answer: "Go"}, nil
		case 2:
			return pluginsdk.AskHumanResult{Answered: true, Answer: "React, Vue, CustomX"}, nil
		default:
			return pluginsdk.AskHumanResult{Answered: true, Answer: "是"}, nil
		}
	}))

	if _, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: "antigravity", Text: "go"}); err != nil {
		t.Fatalf("RunEngineTurn failed: %v", err)
	}
	if elResult.Action != "accept" {
		t.Fatalf("expected accept, got %+v", elResult)
	}
	if elResult.Content["q1"] != "Go" {
		t.Fatalf("unexpected q1: %#v", elResult.Content["q1"])
	}
	arr, ok := elResult.Content["q2"].([]string)
	if !ok || len(arr) != 2 || arr[0] != "React" || arr[1] != "Vue" || elResult.Content["q2_other"] != "CustomX" {
		t.Fatalf("unexpected q2 multi-select + other: %#v", elResult.Content)
	}
	if b, ok := elResult.Content["q10"].(bool); !ok || !b {
		t.Fatalf("expected q10 bool true, got %#v (%T)", elResult.Content["q10"], elResult.Content["q10"])
	}
}
