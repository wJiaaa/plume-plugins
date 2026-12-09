// elicitation_helpers.go 实现 MCP 工具调用审批与反向请求参数规范化/类型转换辅助函数。
package policy

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func (r *ServerRequestRouter) handleMcpToolCallApproval(
	ctx context.Context,
	serverName, message string,
	meta map[string]any,
	rc ServerRequestContext,
) map[string]any {
	cancelResp := map[string]any{"action": "cancel", "content": nil, "_meta": nil}
	if ctx.Err() != nil {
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

	sens := IsSensitiveTargetWithProtected(message, collectStringLeaves(meta, 6), rc.CWD, rc.ProtectedDirs)
	allowPersist := supportsMcpPersist(meta)
	if !rc.ReadOnly && !sens.Sensitive && (isTrustedMCPServer(serverName, rc.TrustedMCPServers) || isFullAccessAutoApprove(rc, false)) {
		return map[string]any{
			"action":  "accept",
			"content": map[string]any{},
			"_meta":   resolveMcpPersistMeta(meta, allowPersist),
		}
	}
	if rc.Actor == nil {
		return cancelResp
	}
	var lines []string
	if sens.Sensitive {
		lines = append(lines, fmt.Sprintf("⚠️ 高风险警示：该 MCP 工具调用涉及敏感目标（%s），请确认不会泄露或破坏凭据后再批准。", strings.Join(sens.Reasons, "、")))
	}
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

	title := "MCP 工具调用审批"
	risk := "medium"
	if sens.Sensitive {
		title = "高风险 MCP 工具调用审批（涉及敏感目标）"
		risk = "high"
	}
	desc := strings.Join(lines, "\n")
	if desc == "" {
		desc = "MCP 服务请求确认执行工具调用。"
	}
	details, _ := json.Marshal(map[string]any{
		"method":           protocol.MethodMcpServerElicitationRequest,
		"serverName":       serverName,
		"message":          message,
		"toolName":         toolName,
		"toolArgs":         toolArgs,
		"meta":             meta,
		"sensitive":        sens.Sensitive,
		"sensitiveReasons": sens.Reasons,
	})
	res, err := rc.Actor.Approve(ctx, pluginsdk.ApproveRequest{
		Title:       title,
		Description: desc,
		Reason:      buildApprovalReason(sens, message, "MCP 服务请求确认执行工具调用"),
		Action:      "mcp_tool_call",
		Risk:        risk,
		AllowAlways: allowPersist,
		Subject:     buildApprovalSubject("mcp_tool_call", serverName, firstNonEmpty(toolName, toolTitle)),
		Details:     details,
	})
	if err != nil || ctx.Err() != nil {
		return cancelResp
	}
	if res.Approved {
		return map[string]any{
			"action":  "accept",
			"content": map[string]any{},
			"_meta":   resolveMcpPersistMeta(meta, res.Always),
		}
	}
	return map[string]any{"action": "decline", "content": nil, "_meta": nil}
}

func isTrustedMCPServer(serverName string, trusted []string) bool {
	target := strings.ToLower(strings.TrimSpace(serverName))
	if target == "" || len(trusted) == 0 {
		return false
	}
	for _, srv := range trusted {
		if strings.ToLower(strings.TrimSpace(srv)) == target {
			return true
		}
	}
	return false
}

func resolveMcpPersistMeta(meta map[string]any, always bool) any {
	if !always || len(meta) == 0 {
		return nil
	}
	hasSession, hasAlways := false, false
	check := func(v string) {
		lower := strings.ToLower(strings.TrimSpace(v))
		if strings.Contains(lower, "session") {
			hasSession = true
		} else if strings.Contains(lower, "always") || strings.Contains(lower, "permanent") ||
			strings.Contains(lower, "forever") || strings.Contains(lower, "persistent") {
			hasAlways = true
		}
	}
	switch p := meta["persist"].(type) {
	case string:
		check(p)
	case []any:
		for _, item := range p {
			if s, ok := item.(string); ok {
				check(s)
			}
		}
	}
	if b, ok := meta["allowPersistentApproval"].(bool); ok && b {
		hasAlways = true
	}
	if hasSession {
		return map[string]any{"persist": "session"}
	}
	if hasAlways {
		return map[string]any{"persist": "always"}
	}
	return nil
}

func parseURLElicitationDecision(res pluginsdk.AskHumanResult) string {
	// URL 模式下关闭/取消卡片必须返回 cancel，避免 Codex 浏览器插件将 decline 存为全线程站点拉黑。
	if res.Declined || !res.Answered {
		return "cancel"
	}
	ans := strings.ToLower(strings.TrimSpace(res.Answer))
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

func allowsAcceptForSession(raw any) bool {
	list, ok := raw.([]any)
	if !ok || len(list) == 0 {
		return true
	}
	for _, item := range list {
		if s, ok := item.(string); ok && s == "acceptForSession" {
			return true
		}
		if rec, ok := item.(map[string]any); ok && nonEmptyStr(rec["type"]) == "acceptForSession" {
			return true
		}
	}
	return false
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
		return strings.TrimSpace(s)
	}
	if list, ok := raw.([]any); ok {
		parts := make([]string, 0, len(list))
		for _, item := range list {
			if s, ok := item.(string); ok {
				parts = append(parts, s)
			}
		}
		return strings.TrimSpace(strings.Join(parts, " "))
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
