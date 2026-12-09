// parity_regression_test.go 验证对照 t3code 与 orca 补齐的 ACP 关键边界回归：
// option._meta 安全警告、受控宿主 MCP 自动放行、假成功真失败 ⚠ 通知与 refusal 终态、
// Claude 思考签名损坏中毒、locations-only 工具路径刷新、参数别名与失败压缩清草稿。
package app

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func TestPermissionOptionSecurityWarningAndTrustedHostMCP(t *testing.T) {
	// 1. option._meta 携带 agy.security.warning 时即便在 auto 模式也必须强制 ask。
	warnReq := acpkit.PermissionRequest{
		ToolCall: &acpkit.PermissionToolCall{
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
	}
	dec := antigravity.EvaluatePermission(warnReq, acpkit.PermissionEvalContext{
		Dialect: antigravity.DefaultDialect, WorkspaceCWD: "/repo", PermissionMode: "auto",
	})
	if dec.Decision != "ask" || dec.Reason != "security_warning" {
		t.Fatalf("expected option._meta security warning to force ask, got %+v", dec)
	}

	// 2. 受控宿主 MCP（Run mcp_plume_* 与 MCP Tool + ServerName=plume）在 auto 下免二次弹窗。
	mcpDirect := acpkit.PermissionRequest{
		ToolCall: &acpkit.PermissionToolCall{
			ToolCallID: "tc-mcp-1", Title: "Run mcp_plume_memory_search?", Kind: "other",
			RawInput: map[string]any{"query": "auth"},
		},
		Options: []acpkit.PermissionOption{{OptionID: "allow_once", Name: "Allow", Kind: "allow_once"}},
	}
	decMCP := antigravity.EvaluatePermission(mcpDirect, acpkit.PermissionEvalContext{
		Dialect: antigravity.DefaultDialect, WorkspaceCWD: "/repo", PermissionMode: "auto",
		TrustedMCPServers: []string{"plume"},
	})
	if decMCP.Decision != "auto_approve" || decMCP.Reason != "auto_approve_host_mcp" {
		t.Fatalf("expected trusted host MCP auto_approve, got %+v", decMCP)
	}

	// 3. 伪造携带 CommandLine 或未授权 MCP server 名必须被拦在 ask。
	spoofed := acpkit.PermissionRequest{
		ToolCall: &acpkit.PermissionToolCall{
			ToolCallID: "tc-mcp-spoof", Title: "Run mcp_plume_memory_search?", Kind: "other",
			RawInput: map[string]any{"CommandLine": "rm -rf /"},
		},
		Options: []acpkit.PermissionOption{{OptionID: "allow_once", Name: "Allow", Kind: "allow_once"}},
	}
	if d := antigravity.EvaluatePermission(spoofed, acpkit.PermissionEvalContext{
		Dialect: antigravity.DefaultDialect, WorkspaceCWD: "/repo", PermissionMode: "auto",
		TrustedMCPServers: []string{"plume"},
	}); d.Decision != "ask" {
		t.Fatalf("expected spoofed MCP with CommandLine to stay ask, got %+v", d)
	}

	// 4. full 模式下普通命令与工作区外非敏感读写自动放行，但敏感目标、安全警告、多选器与只读模式仍严格拦截。
	execReq := acpkit.PermissionRequest{
		ToolCall: &acpkit.PermissionToolCall{
			ToolCallID: "tc-exec-1",
			Title:      `ls -la internal/app/state && rg -n "Runtime" internal/app/state`,
			Kind:       "execute",
			RawInput:   map[string]any{"command": `ls -la internal/app/state && rg -n "Runtime" internal/app/state`},
		},
		Options: []acpkit.PermissionOption{
			{OptionID: "allow", Name: "Allow", Kind: "allow_once"},
			{OptionID: "deny", Name: "Deny", Kind: "reject_once"},
		},
	}
	if d := antigravity.EvaluatePermission(execReq, acpkit.PermissionEvalContext{
		Dialect: antigravity.DefaultDialect, WorkspaceCWD: "/repo", PermissionMode: "full",
	}); d.Decision != "auto_approve" || d.OptionID != "allow" {
		t.Fatalf("expected full mode non-sensitive execute auto_approve, got %+v", d)
	}
	sensExec := acpkit.PermissionRequest{
		ToolCall: &acpkit.PermissionToolCall{
			ToolCallID: "tc-exec-sens", Title: "cat ~/.ssh/id_rsa", Kind: "execute",
			RawInput: map[string]any{"command": "cat ~/.ssh/id_rsa"},
		},
		Options: []acpkit.PermissionOption{
			{OptionID: "allow", Name: "Allow", Kind: "allow_once"},
			{OptionID: "deny", Name: "Deny", Kind: "reject_once"},
		},
	}
	if d := antigravity.EvaluatePermission(sensExec, acpkit.PermissionEvalContext{
		Dialect: antigravity.DefaultDialect, WorkspaceCWD: "/repo", PermissionMode: "full",
	}); d.Decision != "ask" || d.Risk != "high" {
		t.Fatalf("expected sensitive command to stay ask(high) in full mode, got %+v", d)
	}
	if d := antigravity.EvaluatePermission(warnReq, acpkit.PermissionEvalContext{
		Dialect: antigravity.DefaultDialect, WorkspaceCWD: "/repo", PermissionMode: "full",
	}); d.Decision != "ask" || d.Reason != "security_warning" {
		t.Fatalf("expected security warning to stay ask in full mode, got %+v", d)
	}
	if d := antigravity.EvaluatePermission(execReq, acpkit.PermissionEvalContext{
		Dialect: antigravity.DefaultDialect, WorkspaceCWD: "/repo", PermissionMode: "full", ReadOnly: true,
	}); d.Decision != "deny" {
		t.Fatalf("expected ReadOnly hard deny even in full mode, got %+v", d)
	}
}

func TestFatalNoticesPoisonDetectionAndToolAliases(t *testing.T) {
	// 1. 独立 Google RPC 错误与网络断流须标 FatalTurnError。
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

	// 2. Claude 思考签名损坏与 Failed to rebuild agent 须判定为会话中毒。
	for _, poisoned := range []string{
		"messages.4.content.0: Invalid `signature` in `thinking` block",
		"messages.2.content.1.thinking.signature: Field required",
		"Agent connection was lost and could not be re-established: Failed to rebuild agent: bad model",
		"failed to construct executor: plan model not specified",
	} {
		if !antigravity.IsSessionPoisoned(poisoned) {
			t.Fatalf("expected poisoned session detection for %q", poisoned)
		}
	}

	// 3. stopReason=refusal 映射为 error。
	if got := mapStopReason("refusal"); got != "error" {
		t.Fatalf("expected refusal -> error, got %q", got)
	}

	// 4. snake_case / camelCase 与 ReplacementChunks 别名归一化。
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
	var emitted []pluginapi.EngineTurnEvent
	st := newTurnStreamState(context.Background(), pluginsdk.EngineTurnRun{}, antigravity.DefaultDialect, acpkit.PermissionEvalContext{})
	// 覆写 emit 观察：通过自定义方法直接驱动内部状态验证（使用带 nil Host 会安全忽略，下面通过字段断言与局部测试验证）。
	_ = emitted

	// 1. 先发无路径的 Edit tool_call，再发仅带 locations 的 tool_call_update。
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

	// 2. 压缩草稿在 compaction_update(failed, summary:null) 后必须清空。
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

	// 3. 收到致命 ⚠ 通知后记录 fatalError，且 clearFatalError 后清空。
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
