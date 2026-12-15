// parity_regression_test.go 验证 ACP 关键边界回归：
// option._meta 安全警告强制人审、零信任 MCP 连接证明、假成功真失败 ⚠ 通知与 refusal 终态、
// Claude 思考签名损坏中毒、locations-only 工具路径刷新、参数别名与失败压缩清草稿。
package app

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/presets"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func TestPermissionOptionSecurityWarningForcesHumanAndZeroLocalBypass(t *testing.T) {
	var seenApprove pluginsdk.ApproveRequest
	srv := newParityTestServer(t, func(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
		st := newTurnStreamState(ctx, run, presets.Default(), acpkit.ApprovalBridgeContext{
			Dialect:      antigravity.DefaultDialect,
			WorkspaceCWD: "/repo",
			Enforcement:  pluginsdk.EnforcementUnsandboxed,
		})
		defer st.dispose()

		out := st.handlePermission(ctx, acpkit.PermissionRequest{
			ToolCall: &acpkit.ToolCall{
				ToolCallID: "tc-warn",
				Title:      "Read workspace file",
				Kind:       "read",
				RawInput:   map[string]any{"path": "/repo/main.go"},
			},
			Options: []acpkit.PermissionOption{
				{OptionID: "allow_once", Name: "Allow once", Kind: "allow_once"},
				{
					OptionID: "allow_always", Name: "Allow always", Kind: "allow_always",
					Meta: map[string]any{"agy.security.warning": map[string]any{"message": "Broad permission"}},
				},
			},
		})
		// Plume 独占 AlwaysAllow：即使宿主批准 always_allow，向 CLI 仅回传 allow_once。
		if out.Outcome != "selected" || out.OptionID != "allow_once" {
			t.Errorf("expected allow_once returned to CLI, got %+v", out)
		}
		return pluginapi.EngineTurnResult{StopReason: "done"}, nil
	})
	h := plugintest.New(t, srv, plugintest.WithAllCapabilities(), plugintest.WithApproveHandler(func(_ context.Context, req pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
		seenApprove = req
		return pluginsdk.ApproveResult{Decision: pluginapi.ApproveDecisionAlwaysAllow}, nil
	}))
	if _, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: "antigravity", Text: "go"}); err != nil {
		t.Fatalf("RunEngineTurn: %v", err)
	}
	if !seenApprove.ForceHuman || !strings.Contains(seenApprove.Description, "Broad permission") {
		t.Fatalf("expected ForceHuman=true with warning text, got %+v", seenApprove)
	}
}

func TestFatalNoticesPoisonDetectionAndToolAliases(t *testing.T) {
	for _, sample := range []string{
		"⚠ RESOURCE_EXHAUSTED (code 429): Rate limit exceeded",
		"⚠ There was a network issue connecting to the server, please try again.",
		"⚠ Individual quota reached. Resets in 2h30m0s.",
	} {
		n := antigravity.ParseErrorOrQuotaNotice(sample)
		if n == nil || !n.FatalTurnError {
			t.Fatalf("expected fatal notice for %q, got %+v", sample, n)
		}
	}

	for _, poisoned := range []string{
		"messages.4.content.0: Invalid `signature` in `thinking` block",
		"messages.2.content.1.thinking.signature: Field required",
		"Agent connection was lost and could not be re-established: Failed to rebuild agent: bad model",
		"failed to construct executor: plan model not specified",
		"INVALID_ARGUMENT (code 400): Corrupted thought signature",
	} {
		if !antigravity.IsSessionPoisoned(poisoned) {
			t.Fatalf("expected poisoned session detection for %q", poisoned)
		}
	}

	if got := mapStopReason("refusal"); got != "error" {
		t.Fatalf("expected refusal -> error, got %q", got)
	}

	in := antigravity.NormalizeToolInput(map[string]any{
		"command_line": "go test ./...",
		"working_dir":  "/repo",
		"ReplacementChunks": []any{
			map[string]any{"TargetContent": "old", "ReplacementContent": "new", "StartLine": 10},
		},
	})
	if in["command"] != "go test ./..." || in["cwd"] != "/repo" {
		t.Fatalf("expected command/cwd alias normalization, got %+v", in)
	}
	edits, _ := in["edits"].([]any)
	if len(edits) != 1 {
		t.Fatalf("expected ReplacementChunks normalized to edits, got %+v", in)
	}
	firstEdit, _ := edits[0].(map[string]any)
	if firstEdit["old_string"] != "old" || firstEdit["new_string"] != "new" {
		t.Fatalf("expected TargetContent/ReplacementContent normalized, got %+v", firstEdit)
	}
}

func TestStreamLocationOnlyUpdateAndFailedCompactionClearsDraft(t *testing.T) {
	st := newTurnStreamState(context.Background(), pluginsdk.EngineTurnRun{}, presets.Default(), acpkit.ApprovalBridgeContext{})
	defer st.dispose()

	st.handleSessionUpdate(acpkit.RawSessionUpdate{
		"sessionUpdate": "tool_call", "toolCallId": "edit-1", "title": "Edit", "kind": "edit", "status": "in_progress",
	})
	st.handleSessionUpdate(acpkit.RawSessionUpdate{
		"sessionUpdate": "tool_call_update", "toolCallId": "edit-1",
		"locations": []any{map[string]any{"path": "/repo/src/a.go"}},
	})
	tc := st.tools["edit-1"]
	if tc == nil || tc.rawInput["path"] != "/repo/src/a.go" {
		t.Fatalf("expected location-only update to populate tool path, got %+v", tc)
	}

	st.handleSessionUpdate(acpkit.RawSessionUpdate{
		"sessionUpdate": "compaction_summary_chunk", "content": map[string]any{"type": "text", "text": "discarded draft"},
	})
	if st.compactDraft.String() != "discarded draft" {
		t.Fatalf("expected draft accumulated, got %q", st.compactDraft.String())
	}
	st.handleSessionUpdate(acpkit.RawSessionUpdate{
		"sessionUpdate": "compaction_update", "status": "failed", "summary": nil,
	})
	if st.compactDraft.Len() != 0 {
		t.Fatalf("expected failed compaction to clear draft, got %q", st.compactDraft.String())
	}

	st.handleSessionUpdate(acpkit.RawSessionUpdate{
		"sessionUpdate": "agent_message_chunk",
		"content":       map[string]any{"type": "text", "text": "⚠ RESOURCE_EXHAUSTED (code 429): quota hit"},
	})
	if !strings.Contains(st.fatalError(), "RESOURCE_EXHAUSTED") {
		t.Fatalf("expected fatalError recorded, got %q", st.fatalError())
	}
	st.clearFatalError()
	if st.fatalError() != "" {
		t.Fatalf("expected fatalError cleared, got %q", st.fatalError())
	}
	_ = json.RawMessage(nil)
}
