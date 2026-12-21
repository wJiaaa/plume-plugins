// translator_events.go 实现单回合流式思考、正文去重、命令/计划增量、压缩与告警事件翻译。
package translator

import (
	"fmt"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func (t *TurnTranslator) handleTurnStarted(rec map[string]any) {
	if tid := extractNotificationTurnID(rec); tid != "" {
		t.CodexTurnID = tid
	}
}

func (t *TurnTranslator) handleTurnCompleted(rec map[string]any) error {
	t.IsCompleted = true
	if tid := extractNotificationTurnID(rec); tid != "" && t.CodexTurnID == "" {
		t.CodexTurnID = tid
	}
	turn, _ := rec["turn"].(map[string]any)
	if st := firstNonEmptyStr(asString(turn["status"]), asString(rec["status"])); st != "" {
		t.CompletionStatus = st
	}
	if turn != nil && turn["error"] != nil {
		t.CompletionError = toTurnError(turn["error"])
	} else {
		t.CompletionError = toTurnError(rec["error"])
	}
	if t.CompletionStatus == "interrupted" || t.CompletionStatus == "failed" || !t.HasOpenCommandTools() {
		return t.CloseUnfinishedTools(t.CompletionStatus == "interrupted", nil)
	}
	return nil
}

func (t *TurnTranslator) handleReasoningSummaryPartAdded(rec map[string]any) error {
	itemID := firstNonEmptyStr(asString(rec["itemId"]), t.currentReasoningItemID, "__default_reasoning__")
	emitted := t.reasoningEmittedLen[itemID]
	if emitted > 0 && t.stepCurrentThinking != "" && !strings.HasSuffix(t.stepCurrentThinking, "\n\n") {
		if err := t.emitThinking("\n\n"); err != nil {
			return err
		}
		t.reasoningEmittedLen[itemID] = emitted + 2
	}
	return nil
}

func (t *TurnTranslator) handleReasoningTextDelta(rec map[string]any) error {
	rawDelta := asString(rec["delta"])
	if rawDelta == "" {
		return nil
	}
	itemID := firstNonEmptyStr(asString(rec["itemId"]), t.currentReasoningItemID, "__default_reasoning__")
	t.currentReasoningItemID = itemID
	clean := SanitizeUTF8(rawDelta)
	if clean == "" {
		return nil
	}
	t.advanceStepIfAfterTools()
	if strings.TrimSpace(clean) != "" && t.hasAbandonedOpenDraft(itemID) {
		if err := t.discardSupersededDrafts("reasoning", itemID); err != nil {
			return err
		}
	}
	if err := t.emitThinking(clean); err != nil {
		return err
	}
	t.reasoningEmittedLen[itemID] += len(clean)
	t.noteOpenReasoning(itemID)
	return nil
}

func (t *TurnTranslator) handleAgentMessageDelta(rec map[string]any) error {
	rawDelta := asString(rec["delta"])
	if rawDelta == "" {
		return nil
	}
	itemID := firstNonEmptyStr(asString(rec["itemId"]), "__default_agent_message__")
	clean := SanitizeUTF8(rawDelta)
	if clean == "" {
		return nil
	}
	t.advanceStepIfAfterTools()
	isAsync := t.asyncAgentMessages[itemID]
	prev := t.agentMessageEmitted[itemID]
	if !isAsync && prev == "" {
		if strings.TrimSpace(clean) == "" && (t.hasOtherOpenAgentMessage(itemID) || t.hasAbandonedOpenDraft(itemID)) {
			// 因为重试后可能仅吐出空白字符即断连，暂存前导空白直到首个非空白增量再判定替代。
			if t.pendingAgentLeadingWS == nil {
				t.pendingAgentLeadingWS = make(map[string]string)
			}
			t.pendingAgentLeadingWS[itemID] += clean
			return nil
		}
		if strings.TrimSpace(clean) != "" {
			if err := t.discardSupersededDrafts("agentMessage", itemID); err != nil {
				return err
			}
			if ws := t.pendingAgentLeadingWS[itemID]; ws != "" {
				clean = ws + clean
				delete(t.pendingAgentLeadingWS, itemID)
			}
		}
	}
	if prev == "" && t.stepCurrentText != "" && !strings.HasSuffix(t.stepCurrentText, "\n\n") {
		if err := t.emitText("\n\n"); err != nil {
			return err
		}
	}
	if err := t.emitText(clean); err != nil {
		return err
	}
	t.agentMessageEmitted[itemID] = prev + clean
	if !isAsync {
		t.noteOpenAgentMessage(itemID)
	}
	return nil
}

func (t *TurnTranslator) handleAgentMessageCompleted(itemID string, item map[string]any) error {
	isAsync := isAsyncDeliveryItem(item) || t.asyncAgentMessages[itemID]
	if isAsync {
		t.noteAsyncAgentMessage(itemID)
	}
	fullText := SanitizeUTF8(extractAgentMessageText(item))
	if fullText == "" {
		delete(t.pendingAgentLeadingWS, itemID)
		if !isAsync {
			delete(t.openAgentMessages, itemID)
		}
		return nil
	}
	t.advanceStepIfAfterTools()
	isFinalAnswer := strings.EqualFold(strings.TrimSpace(asString(item["phase"])), "final_answer")
	emitted := t.agentMessageEmitted[itemID]
	if emitted == "" && isFinalAnswer && t.lastFinalAnswerText != "" && t.lastFinalAnswerText == fullText {
		delete(t.pendingAgentLeadingWS, itemID)
		return nil
	}
	if !isAsync && emitted == "" {
		if strings.TrimSpace(fullText) != "" {
			if err := t.discardSupersededDrafts("agentMessage", itemID); err != nil {
				return err
			}
			delete(t.pendingAgentLeadingWS, itemID)
		} else if t.hasOtherOpenAgentMessage(itemID) || t.hasAbandonedOpenDraft(itemID) {
			delete(t.pendingAgentLeadingWS, itemID)
			return nil
		}
	}
	var tail string
	switch {
	case emitted == "":
		tail = fullText
	case fullText == emitted:
		tail = ""
	case strings.HasPrefix(fullText, emitted):
		tail = fullText[len(emitted):]
	default:
		fullRunes := []rune(fullText)
		emittedRunes := []rune(emitted)
		if len(fullRunes) > len(emittedRunes) {
			tail = string(fullRunes[len(emittedRunes):])
		}
	}
	if isFinalAnswer {
		t.lastFinalAnswerText = fullText
	}
	if tail != "" {
		if emitted == "" && t.stepCurrentText != "" && !strings.HasSuffix(t.stepCurrentText, "\n\n") {
			if err := t.emitText("\n\n"); err != nil {
				return err
			}
		}
		if err := t.emitText(tail); err != nil {
			return err
		}
		t.agentMessageEmitted[itemID] = emitted + tail
	}
	if isAsync {
		t.appendCommittedAsyncText(fullText)
	} else {
		t.completeOpenAgentMessage(itemID)
	}
	return nil
}

func (t *TurnTranslator) handleReasoningCompleted(itemID string, item map[string]any) error {
	t.advanceStepIfAfterTools()
	if t.reasoningEmittedLen[itemID] == 0 {
		fallback := SanitizeUTF8(extractReasoningFallbackText(item))
		if fallback != "" {
			if strings.TrimSpace(fallback) != "" && t.hasAbandonedOpenDraft(itemID) {
				if err := t.discardSupersededDrafts("reasoning", itemID); err != nil {
					return err
				}
			}
			if err := t.emitThinking(fallback); err != nil {
				return err
			}
			t.reasoningEmittedLen[itemID] = len(fallback)
		}
	}
	t.completeOpenReasoning(itemID)
	return nil
}

func (t *TurnTranslator) handleCommandOutputDelta(rec map[string]any) error {
	return t.emitToolOutputDelta(asString(rec["itemId"]), asString(rec["delta"]), true)
}

func (t *TurnTranslator) handleFileChangeOutputDelta(rec map[string]any) error {
	return t.emitToolOutputDelta(asString(rec["itemId"]), asString(rec["delta"]), true)
}

func (t *TurnTranslator) handleMcpToolCallProgress(rec map[string]any) error {
	msg := strings.TrimSpace(asString(rec["message"]))
	if msg == "" {
		return nil
	}
	return t.emitToolOutputDelta(asString(rec["itemId"]), msg+"\n", false)
}

func (t *TurnTranslator) emitToolOutputDelta(itemID, rawDelta string, stripANSI bool) error {
	if itemID == "" || rawDelta == "" {
		return nil
	}
	text := rawDelta
	if stripANSI {
		text = StripAnsi(text)
	}
	clean := SanitizeUTF8(text)
	if clean == "" {
		return nil
	}
	for _, chunk := range SplitUTF8Chunks(clean, maxToolOutputChunkBytes) {
		if err := t.emit(pluginapi.EngineTurnEvent{Kind: "tool_output_delta", ToolCallID: itemID, ToolOutput: chunk}); err != nil {
			return err
		}
	}
	return nil
}

func (t *TurnTranslator) handleAutoApprovalReviewCompleted(rec map[string]any) error {
	if rec == nil {
		return nil
	}
	review, _ := rec["review"].(map[string]any)
	status := strings.ToLower(strings.TrimSpace(asString(review["status"])))
	if status != "denied" && status != "aborted" && status != "timedout" && status != "timed_out" {
		return nil
	}
	action, _ := rec["action"].(map[string]any)
	summary := formatGuardianReviewAction(action)
	riskLevel := strings.TrimSpace(asString(review["riskLevel"]))
	rationale := strings.TrimSpace(asString(review["rationale"]))

	var lines []string
	switch status {
	case "aborted":
		lines = append(lines, "Guardian 自动审查已中止："+summary)
	case "timedout", "timed_out":
		lines = append(lines, "Guardian 自动审查已超时："+summary)
	default:
		lines = append(lines, "Guardian 自动审查已拦截："+summary)
	}
	if riskLevel != "" {
		lines = append(lines, "风险等级："+riskLevel)
	}
	if rationale != "" {
		lines = append(lines, "拦截原因："+rationale)
	}
	msg := strings.Join(lines, "\n")

	t.Warnings = append(t.Warnings, TruncateUTF8Bytes(SanitizeUTF8(msg), 4*1024, "..."))
	if t.onWarningFn != nil {
		t.onWarningFn(msg, rec)
	}

	reviewID := strings.TrimSpace(asString(rec["reviewId"]))
	if reviewID == "" {
		t.guardianSeq++
		reviewID = fmt.Sprintf("%d", t.guardianSeq)
	}
	toolCallID := "guardian_" + reviewID
	toolInput := map[string]any{"summary": summary, "action": summary, "status": status}
	if riskLevel != "" {
		toolInput["riskLevel"] = riskLevel
	}
	if err := t.ensureToolStarted(toolCallID, "guardian_review", toolInput); err != nil {
		return err
	}
	return t.finishTool(toolCallID, "guardian_review", msg, true, nil)
}

func formatGuardianReviewAction(action map[string]any) string {
	if action == nil {
		return "未命名操作"
	}
	switch asString(action["type"]) {
	case "command":
		if cmd := strings.TrimSpace(asString(action["command"])); cmd != "" {
			return cmd
		}
	case "execve":
		if argv, ok := action["argv"].([]any); ok && len(argv) > 0 {
			parts := make([]string, 0, len(argv))
			for _, a := range argv {
				if s, ok := a.(string); ok && s != "" {
					parts = append(parts, s)
				}
			}
			if len(parts) > 0 {
				return strings.Join(parts, " ")
			}
		}
		if prog := strings.TrimSpace(asString(action["program"])); prog != "" {
			return prog
		}
	case "writeStdin":
		return strings.TrimSpace("send input to terminal " + asString(action["processId"]))
	case "applyPatch":
		if files, ok := action["files"].([]any); ok {
			if len(files) == 1 {
				if f, ok := files[0].(string); ok && f != "" {
					return "apply_patch touching " + f
				}
			}
			return fmt.Sprintf("apply_patch touching %d files", len(files))
		}
	case "networkAccess":
		if target := strings.TrimSpace(asString(action["target"])); target != "" {
			return "network access to " + target
		}
	case "mcpToolCall":
		srv := firstNonEmptyStr(asString(action["connectorName"]), asString(action["server"]))
		return fmt.Sprintf("MCP %s on %s", asString(action["toolName"]), srv)
	case "requestPermissions":
		if reason := strings.TrimSpace(asString(action["reason"])); reason != "" {
			return "permission request: " + reason
		}
		return "permission request"
	}
	return "an action"
}

func (t *TurnTranslator) handlePlanDelta(rec map[string]any) error {
	itemID := asString(rec["itemId"])
	rawDelta := asString(rec["delta"])
	if itemID == "" || rawDelta == "" {
		return nil
	}
	clean := SanitizeUTF8(rawDelta)
	if clean == "" {
		return nil
	}
	if err := t.ensureToolStarted(itemID, "update_plan", map[string]any{}); err != nil {
		return err
	}
	for _, chunk := range SplitUTF8Chunks(clean, maxToolOutputChunkBytes) {
		if err := t.emit(pluginapi.EngineTurnEvent{Kind: "tool_output_delta", ToolCallID: itemID, ToolOutput: chunk}); err != nil {
			return err
		}
	}
	return nil
}

func (t *TurnTranslator) handleTurnPlanUpdated(rec map[string]any) error {
	if rec == nil {
		return nil
	}
	plan, _ := rec["plan"].([]any)
	explanation := asString(rec["explanation"])
	t.planUpdateSeq++
	id := fmt.Sprintf("plan_%d", t.planUpdateSeq)
	input := map[string]any{"plan": plan}
	if explanation != "" {
		input["explanation"] = explanation
	}
	if err := t.ensureToolStarted(id, "update_plan", input); err != nil {
		return err
	}
	return t.finishTool(id, "update_plan", formatPlanSteps(plan, explanation), false, nil)
}

func (t *TurnTranslator) handleThreadCompacted(rec map[string]any) error {
	msg := firstNonEmptyStr(asString(rec["summary"]), asString(rec["message"]), "Context compacted.")
	foundOpen := false
	for _, st := range t.toolStates {
		if st.toolName == "context_compaction" && st.started && !st.completed {
			foundOpen = true
			if err := t.finishTool(st.toolCallID, "context_compaction", msg, false, nil); err != nil {
				return err
			}
		}
	}
	if foundOpen {
		return nil
	}
	t.compactionSeq++
	id := fmt.Sprintf("compaction_%d", t.compactionSeq)
	if err := t.ensureToolStarted(id, "context_compaction", map[string]any{}); err != nil {
		return err
	}
	return t.finishTool(id, "context_compaction", msg, false, nil)
}

func (t *TurnTranslator) handleErrorNotification(rec map[string]any) error {
	if rec == nil {
		return nil
	}
	errPayload := toTurnError(rec["error"])
	if errPayload == nil {
		errPayload = toTurnError(rec)
	}
	if willRetry, _ := rec["willRetry"].(bool); willRetry {
		t.markOpenDraftsAbandoned()
		t.retryAttempt++
		formatted := FormatCodexError(errPayload)
		return t.emit(pluginapi.EngineTurnEvent{Kind: "retry", Text: formatted.Message, Attempt: t.retryAttempt})
	}
	t.LastError = errPayload
	return nil
}
