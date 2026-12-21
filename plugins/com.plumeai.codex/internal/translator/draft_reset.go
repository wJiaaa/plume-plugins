// draft_reset.go 维护单步内的未闭合流式草稿状态、已提交基线、显式/静默重试延迟重置与 steer/async 防误杀护栏。
package translator

import (
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

type openDraftState struct {
	abandoned bool
}

func isAsyncDeliveryItem(item map[string]any) bool {
	if item == nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(asString(item["delivery"])), "async")
}

func (t *TurnTranslator) markStepHasTools() {
	t.stepHasTools = true
}

// advanceStepIfAfterTools 在工具步之后首次收到新正文/思考时对齐宿主 TurnAcc 的自动切步边界，
// 隔离前一步已落盘内容，避免跨步重置误伤或工具后正文开头注入多余空行。
func (t *TurnTranslator) advanceStepIfAfterTools() {
	if !t.stepHasTools {
		return
	}
	t.turnCommittedTextPrefix += t.stepCurrentText
	t.turnCommittedThinkingPrefix += t.stepCurrentThinking
	t.stepCommittedText = ""
	t.stepCommittedThinking = ""
	t.stepCurrentText = ""
	t.stepCurrentThinking = ""
	t.stepHasTools = false
	clear(t.openAgentMessages)
	clear(t.openReasonings)
	clear(t.pendingAgentLeadingWS)
}

// sealStepOnUserMessage 在回合中收到 userMessage（steer 插话）时锁定当前已吐内容为已提交基线，
// 防止插话后的新回复将插话前被截断的半截回答误判为静默重试草稿而清空。
func (t *TurnTranslator) sealStepOnUserMessage() {
	t.stepCommittedText = t.stepCurrentText
	t.stepCommittedThinking = t.stepCurrentThinking
	clear(t.openAgentMessages)
	clear(t.openReasonings)
	clear(t.pendingAgentLeadingWS)
}

// markOpenDraftsAbandoned 在收到显式重试信号或 serverOverloaded 续跑时标记全部未闭合草稿为待替换态，
// 不立刻清屏，确保重试耗尽失败时仍保留断流前已生成的半截内容。
func (t *TurnTranslator) markOpenDraftsAbandoned() {
	for _, st := range t.openAgentMessages {
		st.abandoned = true
	}
	for _, st := range t.openReasonings {
		st.abandoned = true
	}
}

func (t *TurnTranslator) noteOpenAgentMessage(itemID string) {
	if itemID == "" {
		return
	}
	if t.openAgentMessages == nil {
		t.openAgentMessages = make(map[string]*openDraftState)
	}
	if _, exists := t.openAgentMessages[itemID]; !exists {
		t.openAgentMessages[itemID] = &openDraftState{}
	}
}

func (t *TurnTranslator) noteOpenReasoning(itemID string) {
	if itemID == "" {
		return
	}
	if t.openReasonings == nil {
		t.openReasonings = make(map[string]*openDraftState)
	}
	if _, exists := t.openReasonings[itemID]; !exists {
		t.openReasonings[itemID] = &openDraftState{}
	}
}

func (t *TurnTranslator) noteAsyncAgentMessage(itemID string) {
	if itemID == "" {
		return
	}
	if t.asyncAgentMessages == nil {
		t.asyncAgentMessages = make(map[string]bool)
	}
	t.asyncAgentMessages[itemID] = true
}

func (t *TurnTranslator) completeOpenAgentMessage(itemID string) {
	if itemID == "" {
		return
	}
	delete(t.openAgentMessages, itemID)
	delete(t.pendingAgentLeadingWS, itemID)
	if len(t.openAgentMessages) == 0 {
		t.stepCommittedText = t.stepCurrentText
	}
}

func (t *TurnTranslator) completeOpenReasoning(itemID string) {
	if itemID == "" {
		return
	}
	delete(t.openReasonings, itemID)
	if len(t.openReasonings) == 0 {
		t.stepCommittedThinking = t.stepCurrentThinking
	}
}

func (t *TurnTranslator) appendCommittedAsyncText(text string) {
	if text == "" {
		return
	}
	if len(t.openAgentMessages) == 0 {
		t.stepCommittedText = t.stepCurrentText
		return
	}
	if t.stepCommittedText != "" && !strings.HasSuffix(t.stepCommittedText, "\n\n") {
		t.stepCommittedText += "\n\n"
	}
	t.stepCommittedText += text
}

func (t *TurnTranslator) hasOtherOpenAgentMessage(itemID string) bool {
	for id := range t.openAgentMessages {
		if id != itemID {
			return true
		}
	}
	return false
}

func (t *TurnTranslator) hasAbandonedOpenDraft(exceptItemID string) bool {
	for id, st := range t.openAgentMessages {
		if id != exceptItemID && st.abandoned {
			return true
		}
	}
	for id, st := range t.openReasonings {
		if id != exceptItemID && st.abandoned {
			return true
		}
	}
	return false
}

// discardSupersededDrafts 在新尝试产出实质非空白内容时清理被显式重试或静默重试替代的未闭合草稿，
// 向宿主发出 reset 并按需重放同一步内已提交的前缀（如已完成的 commentary）。
func (t *TurnTranslator) discardSupersededDrafts(incomingKind, incomingItemID string) error {
	var dropAgentIDs []string
	var dropReasonIDs []string

	for id, st := range t.openAgentMessages {
		if id == incomingItemID {
			continue
		}
		if incomingKind == "agentMessage" || st.abandoned {
			dropAgentIDs = append(dropAgentIDs, id)
		}
	}
	for id, st := range t.openReasonings {
		if id == incomingItemID {
			continue
		}
		// 仅显式重试放弃的思考草稿才被清除，保留静默场景下合法的多段 reasoning。
		if st.abandoned {
			dropReasonIDs = append(dropReasonIDs, id)
		}
	}
	if len(dropAgentIDs) == 0 && len(dropReasonIDs) == 0 {
		return nil
	}

	for _, id := range dropAgentIDs {
		delete(t.openAgentMessages, id)
		delete(t.agentMessageEmitted, id)
		delete(t.pendingAgentLeadingWS, id)
	}
	for _, id := range dropReasonIDs {
		delete(t.openReasonings, id)
		delete(t.reasoningEmittedLen, id)
		if t.currentReasoningItemID == id {
			t.currentReasoningItemID = ""
		}
	}

	keepText := t.stepCurrentText
	if len(dropAgentIDs) > 0 {
		keepText = t.stepCommittedText
	}
	keepThinking := t.stepCurrentThinking
	if len(dropReasonIDs) > 0 {
		keepThinking = t.stepCommittedThinking
	}
	if keepText == t.stepCurrentText && keepThinking == t.stepCurrentThinking {
		return nil
	}

	if err := t.emit(pluginapi.EngineTurnEvent{Kind: "reset"}); err != nil {
		return err
	}
	t.stepCurrentText = ""
	t.stepCurrentThinking = ""
	t.textBuffer = t.turnCommittedTextPrefix
	t.thinkingBuffer = t.turnCommittedThinkingPrefix

	if keepThinking != "" {
		if err := t.emitThinking(keepThinking); err != nil {
			return err
		}
	}
	if keepText != "" {
		if err := t.emitText(keepText); err != nil {
			return err
		}
	}
	return nil
}
