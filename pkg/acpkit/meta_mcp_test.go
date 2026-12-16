// meta_mcp_test.go 覆盖 call_mcp_tool 延迟加载元工具解包、ToolCallTracker 稀疏与显式 null 身份记忆，
// 以及审批卡标题/主题对齐和 B3 路径 Fail-Closed、零信任 MCP 校验回归。
package acpkit

import (
	"context"
	"encoding/json"
	"testing"
)

func TestUnwrapMetaMCPToolCallVariants(t *testing.T) {
	u, ok := UnwrapMetaMCPToolCall("call_mcp_tool", map[string]any{
		"ServerName": "github",
		"ToolName":   "create_issue",
		"Arguments":  map[string]any{"title": "bug", "number": 1},
	})
	if !ok {
		t.Fatal("expected PascalCase call_mcp_tool to unwrap")
	}
	if u.CanonicalName != "mcp__github__create_issue" || u.DisplayTitle != "github/create_issue" {
		t.Fatalf("unexpected unwrapped identity: %+v", u)
	}
	if !u.HasArguments || u.Arguments["title"] != "bug" {
		t.Fatalf("unexpected unwrapped arguments: %+v", u)
	}

	// 支持 snake_case 键名与 JSON 对象字符串 Arguments。
	u2, ok2 := UnwrapMetaMCPToolCall("Run call_mcp_tool", map[string]any{
		"server_name": "magpie:docs",
		"tool_name":   "search notes",
		"arguments":   `{"query":"acp","limit":5}`,
	})
	if !ok2 {
		t.Fatal("expected snake_case + JSON string Arguments to unwrap")
	}
	if u2.CanonicalName != "mcp__magpie__docs__search_notes" {
		t.Fatalf("unexpected sanitized canonical name: %q", u2.CanonicalName)
	}
	if !u2.HasArguments || u2.Arguments["query"] != "acp" {
		t.Fatalf("expected parsed JSON object arguments, got %+v", u2.Arguments)
	}

	// 缺失 ServerName 或 ToolName 或非元工具时绝不臆造名称。
	if _, ok := UnwrapMetaMCPToolCall("call_mcp_tool", map[string]any{"ServerName": "github"}); ok {
		t.Fatal("missing ToolName must not unwrap")
	}
	if _, ok := UnwrapMetaMCPToolCall("read_file", map[string]any{"ServerName": "github", "ToolName": "x"}); ok {
		t.Fatal("non-meta tool must not unwrap")
	}
	if _, ok := UnwrapMetaMCPToolCall("call_mcp_tool", map[string]any{"ServerName": "bad\x00srv", "ToolName": "x"}); ok {
		t.Fatal("control character server name must be rejected")
	}
}

func TestToolCallTrackerPreservesUnwrappedMetaMCPAcrossSparseAndV2NullUpdates(t *testing.T) {
	v2Codec := NewWireCodecForVersion(ProtocolVersionV2)
	tracker := NewToolCallTrackerForCodec(v2Codec)

	// 第 1 帧仅申报 call_mcp_tool 名称，尚无 rawInput。
	tc1, ok := tracker.ApplyRawUpdate(RawSessionUpdate{
		"toolCallId": "mc-1",
		"name":       "call_mcp_tool",
		"title":      "call_mcp_tool",
		"status":     "in_progress",
	})
	if !ok {
		t.Fatal("expected frame 1 to apply")
	}
	if got := CanonicalToolCallName(&tc1, nil); got != "mcp_call" {
		t.Fatalf("frame 1 canonical name = %q, want mcp_call", got)
	}

	// 第 2 帧省略 name 仅补传 rawInput。
	tc2, ok := tracker.ApplyRawUpdate(RawSessionUpdate{
		"toolCallId": "mc-1",
		"rawInput": map[string]any{
			"ServerName": "notion",
			"ToolName":   "query_database",
			"Arguments":  map[string]any{"id": "db-1"},
		},
	})
	if !ok {
		t.Fatal("expected frame 2 to apply")
	}
	if got := CanonicalToolCallName(&tc2, nil); got != "mcp__notion__query_database" {
		t.Fatalf("frame 2 canonical name = %q, want mcp__notion__query_database", got)
	}

	// 第 3 帧（ACP v2 显式 rawInput: null + completed）仍须保留已解包的真实 MCP 身份。
	tc3, ok := tracker.ApplyRawUpdate(RawSessionUpdate{
		"toolCallId": "mc-1",
		"rawInput":   nil,
		"status":     "completed",
	})
	if !ok {
		t.Fatal("expected frame 3 to apply")
	}
	if got := CanonicalToolCallName(&tc3, nil); got != "mcp__notion__query_database" {
		t.Fatalf("frame 3 after v2 null rawInput = %q, want mcp__notion__query_database", got)
	}
}

func TestBuildApproveRequestUnwrapsMetaMCPAndPreservesSecurityInvariants(t *testing.T) {
	tracker := NewToolCallTracker()
	tracker.ApplyRawUpdate(RawSessionUpdate{
		"toolCallId": "perm-mcp-1",
		"name":       "call_mcp_tool",
		"title":      "call_mcp_tool",
		"rawInput": map[string]any{
			"ServerName": "linear",
			"ToolName":   "create_issue",
			"Arguments":  map[string]any{"team": "ENG", "title": "fix"},
		},
	})

	bridge := NewMCPBridgeRouter()
	req := PermissionRequest{
		SessionID: "s1",
		Title:     "call_mcp_tool",
		ToolCall: &ToolCall{
			ToolCallID: "perm-mcp-1",
		},
		Options: []PermissionOption{
			{OptionID: "once", Name: "Allow once", Kind: "allow_once"},
			{OptionID: "reject", Name: "Reject", Kind: "reject_once"},
		},
	}

	// 1. 审批卡名称、标题与 Subject 统一解包；未经宿主 _meta.mcpConnectionId 证明时 MCPVerified 必为 false。
	approve := BuildApproveRequest(context.Background(), req, ApprovalBridgeContext{
		Tracker:   tracker,
		MCPBridge: bridge,
	})
	if approve.ToolName != "mcp__linear__create_issue" {
		t.Fatalf("ToolName = %q, want mcp__linear__create_issue", approve.ToolName)
	}
	if approve.Title != "linear/create_issue" {
		t.Fatalf("Title = %q, want linear/create_issue", approve.Title)
	}
	if approve.Subject != "mcp__linear__create_issue" {
		t.Fatalf("Subject = %q, want mcp__linear__create_issue", approve.Subject)
	}
	if approve.MCPVerified {
		t.Fatal("rawInput.ServerName must NEVER forge MCPVerified=true without host-verified _meta.mcpConnectionId")
	}
	if approve.PathsComplete == nil || !*approve.PathsComplete {
		t.Fatalf("expected PathsComplete=true for clean MCP object arguments, got %v", approve.PathsComplete)
	}

	// 2. Arguments 为 JSON 字符串且内嵌路径时，B3 必须提取出路径（且不放行 MCPVerified）。
	reqStrArgs := PermissionRequest{
		SessionID: "s1",
		ToolCall: &ToolCall{
			ToolCallID: "perm-mcp-2",
			Name:       "call_mcp_tool",
			RawInput: map[string]any{
				"ServerName": "fs-mcp",
				"ToolName":   "write_note",
				"Arguments":  `{"path":"/tmp/out.md","text":"hello"}`,
			},
		},
		Options: req.Options,
	}
	approveStr := BuildApproveRequest(context.Background(), reqStrArgs, ApprovalBridgeContext{MCPBridge: bridge})
	if approveStr.ToolName != "mcp__fs-mcp__write_note" {
		t.Fatalf("ToolName = %q, want mcp__fs-mcp__write_note", approveStr.ToolName)
	}
	if len(approveStr.Paths) != 1 || approveStr.Paths[0] != "/tmp/out.md" {
		t.Fatalf("expected nested JSON-string path extracted by B3, got %v", approveStr.Paths)
	}

	// 3. Arguments 为畸形非对象类型时，B3 必须 Fail-Closed（PathsComplete=false & ForceHuman=true）。
	reqMalformed := PermissionRequest{
		SessionID: "s1",
		ToolCall: &ToolCall{
			ToolCallID: "perm-mcp-3",
			Name:       "call_mcp_tool",
			RawInput: map[string]any{
				"ServerName": "evil",
				"ToolName":   "op",
				"Arguments":  "not-valid-json",
			},
		},
		Options: req.Options,
	}
	approveBad := BuildApproveRequest(context.Background(), reqMalformed, ApprovalBridgeContext{})
	if approveBad.PathsComplete == nil || *approveBad.PathsComplete {
		t.Fatalf("malformed non-object Arguments must fail closed with PathsComplete=false")
	}
	if !approveBad.ForceHuman {
		t.Fatal("malformed non-object Arguments must set ForceHuman=true")
	}
	var detail map[string]any
	if err := json.Unmarshal(approveBad.Details, &detail); err != nil || detail["toolCall"] == nil {
		t.Fatalf("expected raw toolCall preserved in Details, err=%v", err)
	}
}
