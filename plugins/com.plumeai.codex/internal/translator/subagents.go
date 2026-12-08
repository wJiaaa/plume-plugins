// subagents.go 将 Codex 原生子线程（collabAgentToolCall、subAgentActivity 与子线程通知流）
// 聚合翻译为 Plume 统一的 ToolName="subagent" 流式事件，使右侧子 Agent 面板与内联卡片实时可读。
package translator

import (
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

type codexSubagentState struct {
	childID         string
	toolCallID      string
	nickname        string
	role            string
	description     string
	prompt          string
	model           string
	effort          string
	status          string
	activity        string
	lastMessage     string
	toolCalls       int
	seenChildItems  map[string]bool
	started         bool
	completed       bool
	doneWithContent bool
}

// HandleChildNotification 消费由 host.router 回流的子线程通知，实时推进对应原生子智能体卡片与活动日志。
func (t *TurnTranslator) HandleChildNotification(childThreadID, method string, params map[string]any) error {
	cid := strings.TrimSpace(childThreadID)
	if cid == "" {
		return nil
	}
	switch method {
	case "thread/started":
		return t.handleChildThreadStarted(cid, params)
	case "turn/started":
		sa := t.ensureSubagent(cid)
		sa.status = "running"
		return t.emitSubagentStartOrUpdate(sa, false)
	case "item/started", "item/updated", "item/completed":
		return t.handleChildItemNotification(cid, method, params)
	case "turn/completed":
		return t.handleChildTurnCompleted(cid, params)
	case "thread/closed":
		sa, ok := t.subagents[cid]
		if !ok || sa.completed {
			return nil
		}
		st := "stopped"
		if sa.lastMessage != "" {
			st = "completed"
		}
		return t.finishSubagent(sa, st, sa.lastMessage, false)
	}
	return nil
}

func (t *TurnTranslator) handleChildThreadStarted(childID string, params map[string]any) error {
	sa := t.ensureSubagent(childID)
	changed := false
	thread, _ := params["thread"].(map[string]any)
	if thread == nil {
		thread = params
	}
	nick := firstNonEmptyStr(asString(thread["agentNickname"]), asString(thread["agent_nickname"]))
	role := firstNonEmptyStr(asString(thread["agentRole"]), asString(thread["agent_role"]))
	if src, ok := thread["source"].(map[string]any); ok {
		if sub, ok := src["subAgent"].(map[string]any); ok {
			if sp, ok := sub["thread_spawn"].(map[string]any); ok {
				nick = firstNonEmptyStr(nick, asString(sp["agent_nickname"]), asString(sp["agentNickname"]))
				role = firstNonEmptyStr(role, asString(sp["agent_role"]), asString(sp["agentRole"]))
			}
		}
	}
	if nick != "" && sa.nickname == "" {
		sa.nickname, changed = nick, true
	}
	if role != "" && sa.role == "" {
		sa.role, changed = role, true
	}
	if mdl := asString(thread["model"]); mdl != "" && sa.model == "" {
		sa.model, changed = mdl, true
	}
	if title := asString(thread["name"]); title != "" && sa.description == "" {
		sa.description, changed = title, true
	}
	if sa.started && changed {
		return t.emitSubagentStartOrUpdate(sa, true)
	}
	return nil
}

func (t *TurnTranslator) handleChildItemNotification(childID, method string, params map[string]any) error {
	item, ok := params["item"].(map[string]any)
	if !ok || item == nil {
		return nil
	}
	itemType := asString(item["type"])
	itemID := firstNonEmptyStr(asString(item["id"]), asString(params["itemId"]))
	sa := t.ensureSubagent(childID)
	if sa.completed {
		return nil
	}
	if itemType == "agentMessage" {
		if method == "item/completed" {
			if txt := strings.TrimSpace(extractAgentMessageText(item)); txt != "" {
				sa.lastMessage = txt
			}
		}
		return nil
	}

	step := summarizeChildToolStep(itemType, item)
	if step == "" {
		return nil
	}
	isNewItem := itemID == "" || !sa.seenChildItems[itemID]
	if !isNewItem && method != "item/started" {
		return nil
	}
	if itemID != "" {
		sa.seenChildItems[itemID] = true
	}
	sa.toolCalls++
	sa.status = "running"
	sa.activity = step
	if err := t.emitSubagentStartOrUpdate(sa, true); err != nil {
		return err
	}
	return t.emit(pluginapi.EngineTurnEvent{
		Kind:       "tool_output_delta",
		ToolCallID: sa.toolCallID,
		ToolName:   "subagent",
		ToolOutput: step + "\n",
	})
}

func (t *TurnTranslator) handleChildTurnCompleted(childID string, params map[string]any) error {
	sa, ok := t.subagents[childID]
	if !ok {
		return nil
	}
	turn, _ := params["turn"].(map[string]any)
	status := strings.ToLower(firstNonEmptyStr(asString(turn["status"]), asString(params["status"]), "completed"))
	errMsg := ""
	if turn != nil {
		if te := toTurnError(turn["error"]); te != nil {
			errMsg = te.Message
		}
	}
	switch status {
	case "failed", "errored":
		return t.finishSubagent(sa, "failed", firstNonEmptyStr(errMsg, sa.lastMessage, "Subagent turn failed."), true)
	case "interrupted", "cancelled", "canceled":
		return t.finishSubagent(sa, "stopped", sa.lastMessage, false)
	default:
		return t.finishSubagent(sa, "completed", sa.lastMessage, false)
	}
}

func (t *TurnTranslator) handleSubAgentActivityItem(phase, itemID string, item map[string]any) error {
	cid := firstNonEmptyStr(
		asString(item["threadId"]),
		asString(item["childThreadId"]),
		asString(item["agentThreadId"]),
		asString(item["receiverThreadId"]),
		itemID,
	)
	if cid == "" {
		return nil
	}
	sa := t.ensureSubagent(cid)
	if nick := firstNonEmptyStr(asString(item["agentNickname"]), asString(item["nickname"])); nick != "" {
		sa.nickname = nick
	}
	if role := firstNonEmptyStr(asString(item["agentRole"]), asString(item["agentType"]), asString(item["role"])); role != "" {
		sa.role = role
	}
	if mdl := asString(item["model"]); mdl != "" {
		sa.model = mdl
	}
	if eff := firstNonEmptyStr(asString(item["reasoningEffort"]), asString(item["effort"])); eff != "" {
		sa.effort = eff
	}
	if prompt := asString(item["prompt"]); prompt != "" && sa.prompt == "" {
		sa.prompt = prompt
	}
	if desc := firstNonEmptyStr(asString(item["description"]), asString(item["title"]), asString(item["label"])); desc != "" {
		sa.description = desc
	}
	act := firstNonEmptyStr(asString(item["activity"]), asString(item["summary"]), asString(item["message"]), asString(item["text"]))
	prevAct := sa.activity
	if act != "" {
		sa.activity = act
	}
	rawStatus := strings.ToLower(asString(item["status"]))
	if rawStatus != "" {
		sa.status = normalizeSubagentStatus(rawStatus)
	}
	if err := t.emitSubagentStartOrUpdate(sa, true); err != nil {
		return err
	}
	if act != "" && act != prevAct {
		if err := t.emit(pluginapi.EngineTurnEvent{
			Kind:       "tool_output_delta",
			ToolCallID: sa.toolCallID,
			ToolName:   "subagent",
			ToolOutput: SanitizeUTF8(act) + "\n",
		}); err != nil {
			return err
		}
	}
	if phase == "completed" && isTerminalSubagentStatus(rawStatus) {
		isErr := rawStatus == "failed" || rawStatus == "errored" || rawStatus == "error"
		out := firstNonEmptyStr(asString(item["message"]), sa.lastMessage)
		return t.finishSubagent(sa, normalizeSubagentStatus(rawStatus), out, isErr)
	}
	return nil
}

func (t *TurnTranslator) handleCollabAgentItem(phase, itemID string, item map[string]any) error {
	tool := asString(item["tool"])
	prompt := strings.TrimSpace(asString(item["prompt"]))
	model := asString(item["model"])
	effort := firstNonEmptyStr(asString(item["reasoningEffort"]), asString(item["effort"]))
	itemStatus := strings.ToLower(asString(item["status"]))
	states, _ := item["agentsStates"].(map[string]any)
	receivers := collectCollabReceiverIDs(item, states)

	if len(receivers) == 0 {
		if phase == "completed" && itemStatus == "failed" {
			return t.emitFallbackCollabAgent(phase, itemID, item)
		}
		return nil
	}

	for _, cid := range receivers {
		sa := t.ensureSubagent(cid)
		if prompt != "" && (tool == "spawnAgent" || sa.prompt == "") {
			sa.prompt = prompt
			if sa.description == "" {
				sa.description = summarizePromptTitle(prompt)
			}
		}
		if model != "" && sa.model == "" {
			sa.model = model
		}
		if effort != "" && sa.effort == "" {
			sa.effort = effort
		}
		if tool == "sendInput" || tool == "resumeAgent" {
			if err := t.reopenSubagentForFollowUp(sa, prompt, phase); err != nil {
				return err
			}
		}

		agentSt, agentMsg := readCollabAgentState(states, cid)
		if agentMsg != "" {
			sa.lastMessage = agentMsg
		}
		if agentSt != "" {
			sa.status = normalizeSubagentStatus(agentSt)
		} else if sa.status == "" {
			sa.status = "running"
		}
		if err := t.emitSubagentStartOrUpdate(sa, true); err != nil {
			return err
		}
		if isTerminalSubagentStatus(agentSt) {
			isErr := agentSt == "errored" || agentSt == "failed" || agentSt == "notfound"
			out := firstNonEmptyStr(agentMsg, sa.lastMessage)
			if err := t.finishSubagent(sa, normalizeSubagentStatus(agentSt), out, isErr); err != nil {
				return err
			}
		} else if tool == "closeAgent" && phase == "completed" && !sa.completed {
			st := "stopped"
			if sa.lastMessage != "" {
				st = "completed"
			}
			if err := t.finishSubagent(sa, st, sa.lastMessage, false); err != nil {
				return err
			}
		}
	}
	return nil
}

func (t *TurnTranslator) reopenSubagentForFollowUp(sa *codexSubagentState, prompt, phase string) error {
	if sa.completed {
		sa.completed = false
		sa.doneWithContent = false
		if st := t.toolStates[sa.toolCallID]; st != nil {
			st.completed = false
		}
	}
	sa.status = "running"
	if err := t.emitSubagentStartOrUpdate(sa, true); err != nil {
		return err
	}
	if prompt != "" && phase == "started" {
		return t.emit(pluginapi.EngineTurnEvent{
			Kind:       "tool_output_delta",
			ToolCallID: sa.toolCallID,
			ToolName:   "subagent",
			ToolOutput: "→ " + summarizePromptTitle(prompt) + "\n",
		})
	}
	return nil
}

func (t *TurnTranslator) closeUnfinishedSubagents(failedTurn bool) error {
	for _, cid := range t.subagentOrder {
		sa := t.subagents[cid]
		if sa == nil || !sa.started || sa.completed {
			continue
		}
		st := "completed"
		if failedTurn {
			st = "stopped"
		}
		if err := t.finishSubagent(sa, st, sa.lastMessage, false); err != nil {
			return err
		}
	}
	return nil
}
