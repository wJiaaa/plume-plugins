// elicitation_helpers.go 实现 MCP 工具调用审批与反向请求参数规范化/类型转换辅助函数。
package policy

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func (r *ServerRequestRouter) handleMcpToolCallApproval(
	ctx context.Context,
	reqID protocol.RPCID,
	serverName, message string,
	meta map[string]any,
	rc ServerRequestContext,
) map[string]any {
	cancelResp := map[string]any{"action": "cancel", "content": nil, "_meta": nil}
	if ctx.Err() != nil || rc.Actor == nil {
		return cancelResp
	}
	toolName := firstNonEmpty(
		nonEmptyStr(meta["tool_name"]),
		nonEmptyStr(meta["toolName"]),
		nonEmptyStr(meta["tool"]),
		nonEmptyStr(meta["name"]),
	)
	toolTitle := firstNonEmpty(nonEmptyStr(meta["tool_title"]), nonEmptyStr(meta["toolTitle"]))
	var toolArgs any
	for _, k := range []string{"tool_params", "toolParams", "tool_arguments", "arguments", "args", "input", "params"} {
		if v, ok := meta[k]; ok && v != nil {
			toolArgs = v
			break
		}
	}

	var lines []string
	if serverName != "" {
		lines = append(lines, "MCP 服务："+serverName)
	}
	if toolName != "" {
		if toolTitle != "" && toolTitle != toolName {
			lines = append(lines, fmt.Sprintf("工具：%s（%s）", toolName, toolTitle))
		} else {
			lines = append(lines, "工具："+toolName)
		}
	} else if toolTitle != "" {
		lines = append(lines, "工具："+toolTitle)
	}
	if message != "" {
		lines = append(lines, "说明："+message)
	}
	if toolArgs != nil {
		lines = append(lines, "参数：\n"+safeJSONSummary(toolArgs, 2000))
	}

	desc := strings.Join(lines, "\n")
	if desc == "" {
		desc = "MCP 服务请求确认执行工具调用。"
	}
	details, _ := json.Marshal(map[string]any{
		"method":     protocol.MethodMcpServerElicitationRequest,
		"serverName": serverName,
		"message":    message,
		"toolName":   toolName,
		"toolArgs":   toolArgs,
		"meta":       meta,
	})
	res, err := rc.Actor.Approve(ctx, pluginsdk.ApproveRequest{
		Op:          pluginsdk.ApproveOpConfirm,
		Enforcement: pluginsdk.EnforcementSandboxed,
		RequestID:   reqID.String(),
		Paths:       collectStringLeaves(meta, 6),
		CWD:         rc.CWD,
		Title:       "MCP 工具调用审批",
		Description: desc,
		Reason:      buildApprovalReason(message, "MCP 服务请求确认执行工具调用"),
		Action:      "mcp_tool_call",
		ToolName:    firstNonEmpty(toolName, "mcp_tool_call"),
		AllowAlways: true,
		Subject:     buildApprovalSubject("mcp_tool_call", serverName, firstNonEmpty(toolName, toolTitle)),
		Details:     details,
	})
	if err != nil || ctx.Err() != nil {
		return cancelResp
	}
	// Plume 独占永久授权，向 Codex 仅返回单次 accept（_meta=nil），绝不在 Codex 侧写入持久化 MCP 放行。
	if res.IsApproved() {
		return map[string]any{
			"action":  "accept",
			"content": map[string]any{},
			"_meta":   nil,
		}
	}
	return map[string]any{"action": "decline", "content": nil, "_meta": nil}
}

func parseURLElicitationDecision(req pluginsdk.AskHumanRequest, res pluginsdk.AskHumanResult) string {
	// URL 模式下超时、关闭或取消卡片必须返回 cancel，避免 Codex 浏览器插件将 decline 存为全线程站点拉黑。
	parsed := enginekit.ParseSingleAskHumanResult(req, res)
	if parsed.Expired || parsed.Dismissed || parsed.Skipped || !parsed.Answered {
		return "cancel"
	}
	ans := strings.ToLower(parsed.First)
	switch ans {
	case "", "取消", "取消（仅本次）", "cancel":
		return "cancel"
	case "永久拒绝该站点", "永久拒绝", "拒绝", "decline", "deny", "no", "n", "false":
		return "decline"
	case "已完成授权", "已完成", "已授权", "完成", "accept", "yes", "y", "true", "ok", "done":
		return "accept"
	default:
		return "cancel"
	}
}

func normalizeScalarSchemaType(rawType any, propSchema map[string]any) string {
	if rawType == nil {
		if propSchema != nil && (propSchema["properties"] != nil || propSchema["items"] != nil) {
			return ""
		}
		return "string"
	}
	var tv string
	switch x := rawType.(type) {
	case string:
		tv = x
	case []any:
		for _, item := range x {
			if s, ok := item.(string); ok && s != "null" {
				tv = s
				break
			}
		}
	}
	switch tv {
	case "string", "number", "integer", "boolean":
		return tv
	default:
		return ""
	}
}

func coerceScalarFieldAnswer(raw, propType string, isRequired bool, defVal any, hasDef bool) (any, bool, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		if hasDef && defVal != nil {
			return normalizeFormScalarValue(defVal, propType), false, true
		}
		if !isRequired {
			return nil, true, true
		}
		return nil, false, false
	}

	switch propType {
	case "boolean":
		switch strings.ToLower(trimmed) {
		case "true", "1", "yes", "y", "是":
			return true, false, true
		case "false", "0", "no", "n", "否":
			return false, false, true
		}
		return nil, false, false
	case "integer":
		iv, err := strconv.ParseInt(trimmed, 10, 64)
		if err != nil {
			return nil, false, false
		}
		return iv, false, true
	case "number":
		f, err := strconv.ParseFloat(trimmed, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, false, false
		}
		return f, false, true
	default:
		return raw, false, true
	}
}

func extractAvailableDecisions(raw any) []string {
	list, ok := raw.([]any)
	if !ok || len(list) == 0 {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		if s := nonEmptyStr(item); s != "" {
			out = append(out, s)
			continue
		}
		if rec, ok := item.(map[string]any); ok {
			if t := nonEmptyStr(rec["type"]); t != "" {
				out = append(out, t)
			}
		}
	}
	return out
}

func normalizeCommandApprovalKind(raw any) string {
	if s, ok := raw.(string); ok {
		if s == "humanCommand" || s == "writeStdin" || s == "command" {
			return s
		}
	}
	return "command"
}

func toGrantedPermissionProfile(raw map[string]any) map[string]any {
	granted := make(map[string]any)
	for k, v := range raw {
		if v != nil {
			granted[k] = v
		}
	}
	return granted
}

func extractCommandText(raw any) string {
	if s, ok := raw.(string); ok {
		return s
	}
	if list, ok := raw.([]any); ok {
		parts := make([]string, 0, len(list))
		for _, item := range list {
			if s, ok := item.(string); ok {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, " ")
	}
	return ""
}

func collectStringLeaves(value any, maxDepth int) []string {
	var out []string
	var visit func(node any, depth int)
	visit = func(node any, depth int) {
		if depth > maxDepth || node == nil {
			return
		}
		switch x := node.(type) {
		case string:
			out = append(out, x)
		case []any:
			for _, item := range x {
				visit(item, depth+1)
			}
		case map[string]any:
			for _, item := range x {
				visit(item, depth+1)
			}
		}
	}
	visit(value, 0)
	return out
}

func safeJSONSummary(value any, maxRunes int) string {
	b, err := json.MarshalIndent(value, "", "  ")
	if err != nil || len(b) == 0 {
		return "{}"
	}
	s := string(b)
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "\n... (已截断)"
}

func nonEmptyStr(v any) string {
	s, ok := v.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(s)
}

func firstNonEmpty(vals ...string) string {
	for _, s := range vals {
		if s != "" {
			return s
		}
	}
	return ""
}
