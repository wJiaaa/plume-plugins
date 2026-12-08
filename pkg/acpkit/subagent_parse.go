// subagent_parse.go 提供纯协议驱动的子代理通知载荷解析、状态判定与安全工具调用 ID 构造辅助函数。
package acpkit

import (
	"fmt"
	"strings"
)

// ChildActivity 表示经协议层或 Dialect 解析后的单条子代理活动记录（纯内存协议态，零磁盘访问）。
type ChildActivity struct {
	ChildID     string
	Label       string
	Agent       string
	Description string
	Prompt      string
	Model       string
	Line        string
	Status      string
	ToolCallKey string
	IsToolCall  bool
	Tokens      int
	IsError     bool
}

// ParseChildActivityPayload 将标准 JSON-RPC 子代理通知对象解析为 ChildActivity；
// 严格区分嵌套 ACP SessionUpdate（绝不把内部工具 completed 当作子代理终态）与子代理状态载荷。
func ParseChildActivityPayload(payload map[string]any) (ChildActivity, bool) {
	if len(payload) == 0 {
		return ChildActivity{}, false
	}
	upd, _ := payload["update"].(map[string]any)
	childID := strings.TrimSpace(firstStringMap(payload, "childSessionId", "childId", "subagentId"))
	if childID == "" && upd != nil {
		childID = strings.TrimSpace(firstStringMap(upd, "childSessionId", "childId", "subagentId"))
	}
	if childID == "" {
		childID = strings.TrimSpace(firstStringMap(payload, "sessionId"))
	}
	if childID == "" {
		return ChildActivity{}, false
	}

	kind := strings.ToLower(strings.TrimSpace(firstStringMap(payload, "type")))
	isSessionUpdate := kind == "update" || (kind == "" && upd != nil && strings.TrimSpace(firstStringMap(upd, "sessionUpdate")) != "")
	label := strings.TrimSpace(firstStringMap(payload, "label", "title", "name", "role"))
	if !isSessionUpdate && label == "" && upd != nil {
		label = strings.TrimSpace(firstStringMap(upd, "label", "title", "name", "role"))
	}

	act := ChildActivity{
		ChildID:     childID,
		Label:       label,
		Agent:       strings.TrimSpace(firstStringMap(payload, "agent", "role")),
		Description: strings.TrimSpace(firstStringMap(payload, "description")),
		Prompt:      strings.TrimSpace(firstStringMap(payload, "prompt")),
		Model:       strings.TrimSpace(firstStringMap(payload, "model")),
	}
	if isSessionUpdate {
		if upd != nil {
			sessUpd := strings.ToLower(strings.TrimSpace(firstStringMap(upd, "sessionUpdate", "type")))
			if sessUpd == "tool_call" || sessUpd == "tool_call_update" {
				act.Line = formatRelayedToolLine(upd)
				act.IsToolCall = true
				act.ToolCallKey = strings.TrimSpace(firstStringMap(upd, "toolCallId", "id"))
			} else {
				act.Line = extractNestedChildText(upd)
			}
		}
		return act, true
	}

	act.Status = strings.ToLower(strings.TrimSpace(firstStringMap(payload, "state", "status")))
	if act.Status == "" && kind == "" && upd != nil {
		act.Status = strings.ToLower(strings.TrimSpace(firstStringMap(upd, "state", "status")))
	}
	act.Line = strings.TrimSpace(firstStringMap(payload, "summary", "output", "message", "text", "delta", "detail"))
	if act.Line == "" && upd != nil {
		act.Line = strings.TrimSpace(firstStringMap(upd, "summary", "output", "message", "text", "delta", "title"))
	}
	if errText := strings.TrimSpace(firstStringMap(payload, "error")); errText != "" {
		act.IsError = true
		if act.Line == "" {
			act.Line = "Error: " + errText
		} else if !strings.Contains(act.Line, errText) {
			act.Line = act.Line + " (" + errText + ")"
		}
	}
	if payload["isError"] == true || (upd != nil && upd["isError"] == true) {
		act.IsError = true
	}
	act.Tokens = finitePosInt(payload["tokens"])
	return act, true
}

func isTerminalSubagentStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "done", "succeeded", "success", "failed", "error", "cancelled", "canceled", "aborted":
		return true
	default:
		return false
	}
}

func isErrorSubagentStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "failed", "error", "cancelled", "canceled", "aborted":
		return true
	default:
		return false
	}
}

func formatRelayedToolLine(upd map[string]any) string {
	title := strings.TrimSpace(firstStringMap(upd, "title", "name", "kind"))
	status := strings.TrimSpace(firstStringMap(upd, "status"))
	if title == "" {
		title = "tool"
	}
	if status != "" {
		return fmt.Sprintf("[%s] %s", status, title)
	}
	return title
}

func extractNestedChildText(upd map[string]any) string {
	if content, ok := upd["content"].(map[string]any); ok {
		if txt := strings.TrimSpace(strFromAny(content["text"])); txt != "" {
			return txt
		}
	}
	return strings.TrimSpace(firstStringMap(upd, "text", "delta", "message", "title"))
}

func shortSubagentID(id string) string {
	if len(id) <= 8 {
		return id
	}
	return id[:8]
}

func buildSubagentToolCallID(childID string) string {
	var b strings.Builder
	b.WriteString("subagent-")
	for _, r := range childID {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
		if b.Len() >= 120 {
			break
		}
	}
	return b.String()
}
