// subagents_format.go 提供 Codex 原生子智能体状态管理、ToolInput 载荷构造、子步骤摘要与状态归一化辅助。
package translator

import (
	"sort"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func (t *TurnTranslator) emitFallbackCollabAgent(phase, itemID string, item map[string]any) error {
	toolInput := map[string]any{}
	if s := asString(item["tool"]); s != "" {
		toolInput["tool"] = s
	}
	if s := asString(item["prompt"]); s != "" {
		toolInput["prompt"] = s
	}
	if ids, ok := item["receiverThreadIds"].([]any); ok {
		toolInput["receiverThreadIds"] = ids
	}
	if err := t.ensureToolStarted(itemID, "collab_agent", toolInput); err != nil || phase != "completed" {
		return err
	}
	return t.finishTool(itemID, "collab_agent", SanitizeUTF8(formatCollabAgentOutput(item)), asString(item["status"]) == "failed", nil)
}

func (t *TurnTranslator) ensureSubagent(childID string) *codexSubagentState {
	if t.subagents == nil {
		t.subagents = make(map[string]*codexSubagentState)
	}
	if sa, ok := t.subagents[childID]; ok {
		return sa
	}
	sa := &codexSubagentState{
		childID:        childID,
		toolCallID:     "subagent-" + childID,
		status:         "running",
		seenChildItems: make(map[string]bool),
	}
	t.subagents[childID] = sa
	t.subagentOrder = append(t.subagentOrder, childID)
	return sa
}

func (t *TurnTranslator) emitSubagentStartOrUpdate(sa *codexSubagentState, refreshIfStarted bool) error {
	payload := sa.buildToolInput()
	if !sa.started {
		sa.started = true
		return t.ensureToolStarted(sa.toolCallID, "subagent", payload)
	}
	if !refreshIfStarted || sa.completed {
		return nil
	}
	return t.emit(pluginapi.EngineTurnEvent{
		Kind:       "tool_start",
		ToolCallID: sa.toolCallID,
		ToolName:   "subagent",
		ToolInput:  sanitizeToolInput(payload),
	})
}

func (t *TurnTranslator) finishSubagent(sa *codexSubagentState, status, output string, isError bool) error {
	if !sa.started {
		if err := t.emitSubagentStartOrUpdate(sa, false); err != nil {
			return err
		}
	}
	cleanOut := strings.TrimSpace(SanitizeUTF8(output))
	if sa.completed {
		// 若此前已无正文收口，而父 wait 随后带回真实最终结论，补发一次带正文的 tool_done 刷新面板报告。
		if !sa.doneWithContent && cleanOut != "" {
			sa.status = status
			sa.doneWithContent = true
			if st := t.toolStates[sa.toolCallID]; st != nil {
				st.completed = false
			}
			return t.finishTool(sa.toolCallID, "subagent", cleanOut, isError, sa.buildToolInput())
		}
		return nil
	}
	sa.status = status
	sa.activity = ""
	sa.completed = true
	sa.doneWithContent = cleanOut != ""
	return t.finishTool(sa.toolCallID, "subagent", cleanOut, isError, sa.buildToolInput())
}

func (sa *codexSubagentState) buildToolInput() map[string]any {
	agent := sa.role
	if agent == "" || strings.EqualFold(agent, "default") {
		agent = firstNonEmptyStr(sa.nickname, sa.role, "codex")
	}
	label := sa.nickname
	if label == "" {
		label = sa.role
	}
	desc := firstNonEmptyStr(sa.description, summarizePromptTitle(sa.prompt), label)
	if desc == "" {
		short := sa.childID
		if len(short) > 8 {
			short = short[:8]
		}
		desc = "Subagent " + short
	}
	out := map[string]any{
		"provider":       "codex",
		"childSessionId": sa.childID,
		"agent":          agent,
		"description":    desc,
		"status":         firstNonEmptyStr(sa.status, "running"),
	}
	if label != "" {
		out["label"] = label
	}
	if sa.prompt != "" {
		out["prompt"] = sa.prompt
	}
	if sa.model != "" {
		out["model"] = sa.model
	}
	if sa.effort != "" {
		out["effort"] = sa.effort
	}
	if sa.activity != "" {
		out["activity"] = sa.activity
	}
	if sa.toolCalls > 0 {
		out["toolCalls"] = sa.toolCalls
	}
	return out
}

func collectCollabReceiverIDs(item map[string]any, states map[string]any) []string {
	seen := make(map[string]bool)
	var out []string
	if raw, ok := item["receiverThreadIds"].([]any); ok {
		for _, entry := range raw {
			if id := strings.TrimSpace(asString(entry)); id != "" && !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	if len(states) > 0 {
		keys := make([]string, 0, len(states))
		for k := range states {
			if id := strings.TrimSpace(k); id != "" && !seen[id] {
				keys = append(keys, id)
			}
		}
		sort.Strings(keys)
		out = append(out, keys...)
	}
	return out
}

func readCollabAgentState(states map[string]any, childID string) (status, message string) {
	if states == nil {
		return "", ""
	}
	rec, _ := states[childID].(map[string]any)
	if rec == nil {
		return "", ""
	}
	return strings.ToLower(strings.TrimSpace(asString(rec["status"]))), strings.TrimSpace(asString(rec["message"]))
}

func normalizeSubagentStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "pendinginit", "pending_init", "queued", "pending":
		return "queued"
	case "completed", "done":
		return "completed"
	case "errored", "failed", "error", "notfound", "not_found":
		return "failed"
	case "interrupted", "shutdown", "stopped", "cancelled", "canceled":
		return "stopped"
	default:
		return "running"
	}
}

func isTerminalSubagentStatus(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "completed", "done", "errored", "failed", "error", "shutdown", "stopped", "interrupted", "cancelled", "canceled", "notfound", "not_found":
		return true
	default:
		return false
	}
}

func summarizeChildToolStep(itemType string, item map[string]any) string {
	switch itemType {
	case "commandExecution":
		if cmd, ok := UnwrapShellCommand(item["command"]); ok {
			return "→ bash: " + summarizePromptTitle(cmd)
		}
		return "→ bash"
	case "fileChange":
		changes, _ := item["changes"].([]any)
		if p := extractPrimaryFileChangePath(changes); p != "" {
			return "→ edit: " + p
		}
		return "→ edit"
	case "mcpToolCall":
		tool := firstNonEmptyStr(asString(item["tool"]), asString(item["server"]))
		if tool != "" {
			return "→ " + tool
		}
	case "webSearch":
		action, _ := item["action"].(map[string]any)
		if q := firstNonEmptyStr(asString(action["query"]), asString(item["query"]), asString(action["url"])); q != "" {
			return "→ web_search: " + summarizePromptTitle(q)
		}
		return "→ web_search"
	case "dynamicToolCall":
		if tool := asString(item["tool"]); tool != "" {
			return "→ " + tool
		}
	}
	return ""
}

func summarizePromptTitle(prompt string) string {
	for _, line := range strings.Split(strings.ReplaceAll(strings.TrimSpace(prompt), "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		runes := []rune(trimmed)
		if len(runes) > 72 {
			return string(runes[:71]) + "…"
		}
		return trimmed
	}
	return ""
}
