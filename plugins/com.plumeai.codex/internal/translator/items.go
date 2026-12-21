// items.go 实现 Codex item/started、item/updated 与 item/completed 生命周期事件的全量工具卡翻译。
package translator

import (
	"fmt"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

var ignoredItemTypes = map[string]bool{
	"hookPrompt":        true,
	"enteredReviewMode": true,
	"exitedReviewMode":  true,
}

func (t *TurnTranslator) handleItemLifecycle(phase string, rec map[string]any) error {
	item, ok := rec["item"].(map[string]any)
	if !ok || item == nil {
		return nil
	}
	itemType := asString(item["type"])
	if itemType == "" || ignoredItemTypes[itemType] {
		return nil
	}
	itemID := firstNonEmptyStr(asString(item["id"]), asString(rec["itemId"]), itemType+"_unknown")

	switch itemType {
	case "userMessage":
		t.sealStepOnUserMessage()
	case "agentMessage":
		if isAsyncDeliveryItem(item) {
			t.noteAsyncAgentMessage(itemID)
		}
		if phase == "completed" {
			return t.handleAgentMessageCompleted(itemID, item)
		}
	case "reasoning":
		if phase == "started" || phase == "updated" {
			t.currentReasoningItemID = itemID
		} else {
			return t.handleReasoningCompleted(itemID, item)
		}
	case "commandExecution":
		return t.handleCommandExecutionItem(phase, itemID, item)
	case "fileChange":
		return t.handleFileChangeItem(phase, itemID, item)
	case "mcpToolCall":
		return t.handleMcpToolCallItem(phase, itemID, item)
	case "webSearch":
		return t.handleWebSearchItem(phase, itemID, item)
	case "plan":
		return t.handlePlanItem(phase, itemID, item)
	case "contextCompaction":
		return t.handleContextCompactionItem(phase, itemID, item)
	case "collabAgentToolCall":
		return t.handleCollabAgentItem(phase, itemID, item)
	case "subAgentActivity":
		return t.handleSubAgentActivityItem(phase, itemID, item)
	case "imageView":
		return t.handleImageViewItem(phase, itemID, item)
	case "imageGeneration":
		return t.handleImageGenerationItem(phase, itemID, item)
	case "dynamicToolCall":
		return t.handleDynamicToolCallItem(phase, itemID, item)
	case "sleep":
		return t.handleSleepItem(phase, itemID, item)
	case "extension":
		if asString(item["kind"]) == "clock.sleep" {
			return t.handleSleepItem(phase, itemID, item)
		}
	}
	return nil
}

func (t *TurnTranslator) handleCommandExecutionItem(phase, itemID string, item map[string]any) error {
	toolInput := map[string]any{}
	if cmd, ok := UnwrapShellCommand(item["command"]); ok {
		toolInput["command"] = cmd
	}
	if cwd := asString(item["cwd"]); cwd != "" {
		toolInput["cwd"] = cwd
	}
	if phase == "started" || phase == "updated" {
		if err := t.ensureToolStarted(itemID, "bash", toolInput); err != nil {
			return err
		}
		if pid := asString(item["processId"]); pid != "" {
			if st := t.toolStates[itemID]; st != nil {
				st.processID = pid
			}
		}
		return nil
	}
	if err := t.ensureToolStarted(itemID, "bash", toolInput); err != nil {
		return err
	}
	status := asString(item["status"])
	isError := status == "failed" || status == "declined"
	rawOut := firstNonEmptyStr(asString(item["aggregatedOutput"]), asString(item["output"]))
	cleanOut := SanitizeUTF8(StripAnsi(rawOut))
	if cleanOut == "" && status == "declined" {
		cleanOut = "Command execution declined."
	} else if cleanOut == "" && isError {
		if exitCode, ok := asFiniteFloat(item["exitCode"]); ok {
			cleanOut = fmt.Sprintf("Command exited with code %d.", int(exitCode))
		}
	}
	return t.finishTool(itemID, "bash", cleanOut, isError, nil)
}

func (t *TurnTranslator) handleFileChangeItem(phase, itemID string, item map[string]any) error {
	changes, _ := item["changes"].([]any)
	safeChanges := sanitizeFileChangesForToolInput(changes)
	toolName := resolveFileChangeToolName(changes)
	if st, ok := t.toolStates[itemID]; ok && st.started && st.toolName != "" {
		toolName = st.toolName
	}
	diffPath, diffOld, diffNew := extractPrimaryFileChangeDiff(changes)
	toolInput := map[string]any{"changes": safeChanges}
	if diffPath != "" {
		toolInput["path"] = diffPath
	}
	if phase == "started" || phase == "updated" {
		if err := t.ensureToolStarted(itemID, toolName, toolInput); err != nil {
			return err
		}
		return t.emitFileWillWriteForChanges(itemID, changes)
	}
	status := asString(item["status"])
	isError := status == "failed" || status == "declined"
	summary := formatFileChangesSummary(changes, status)
	if err := t.ensureToolStarted(itemID, toolName, toolInput); err != nil {
		return err
	}
	if !isError {
		if err := t.emitFileChangedForChanges(itemID, changes); err != nil {
			return err
		}
	}
	var doneInput map[string]any
	if diffPath != "" {
		doneInput = toolInput
	}
	return t.finishToolWithDiff(itemID, toolName, summary, isError, doneInput, diffPath, diffOld, diffNew)
}

func (t *TurnTranslator) handleMcpToolCallItem(phase, itemID string, item map[string]any) error {
	server := firstNonEmptyStr(asString(item["server"]), "unknown")
	tool := firstNonEmptyStr(asString(item["tool"]), "unknown")
	toolName := fmt.Sprintf("mcp__%s__%s", server, tool)
	toolInput := normalizeToolInput(item["arguments"])
	if phase == "started" || phase == "updated" {
		return t.ensureToolStarted(itemID, toolName, toolInput)
	}
	if err := t.ensureToolStarted(itemID, toolName, toolInput); err != nil {
		return err
	}
	status := asString(item["status"])
	errRec, _ := item["error"].(map[string]any)
	errMsg := firstNonEmptyStr(asString(errRec["message"]), asString(item["error"]))
	resRec, _ := item["result"].(map[string]any)
	resIsErr, _ := resRec["isError"].(bool)
	isError := status == "failed" || errMsg != "" || resIsErr

	var out string
	switch {
	case errMsg != "":
		out = errMsg
	case resRec != nil:
		out = formatMcpToolResult(resRec)
	case item["result"] != nil:
		if s, ok := item["result"].(string); ok {
			out = s
		} else {
			out = safePrettyJSON(item["result"])
		}
	}
	return t.finishTool(itemID, toolName, SanitizeUTF8(out), isError, nil)
}

func (t *TurnTranslator) handleWebSearchItem(phase, itemID string, item map[string]any) error {
	action, _ := item["action"].(map[string]any)
	if phase == "started" || phase == "updated" {
		if action == nil {
			return nil
		}
		return t.ensureToolStarted(itemID, "web_search", extractWebSearchInput(item, action))
	}
	if err := t.ensureToolStarted(itemID, "web_search", extractWebSearchInput(item, action)); err != nil {
		return err
	}
	isError := asString(item["status"]) == "failed"
	return t.finishTool(itemID, "web_search", SanitizeUTF8(formatWebSearchOutput(item, action)), isError, nil)
}

func (t *TurnTranslator) handlePlanItem(phase, itemID string, item map[string]any) error {
	text := asString(item["text"])
	explanation := asString(item["explanation"])
	plan, hasPlan := item["plan"].([]any)
	toolInput := map[string]any{}
	if explanation != "" {
		toolInput["explanation"] = explanation
	}
	if hasPlan {
		toolInput["plan"] = plan
	}
	if text != "" {
		toolInput["text"] = text
	}
	if phase == "started" || phase == "updated" {
		if len(toolInput) > 0 {
			return t.ensureToolStarted(itemID, "update_plan", toolInput)
		}
		return nil
	}
	if err := t.ensureToolStarted(itemID, "update_plan", toolInput); err != nil {
		return err
	}
	out := ""
	if hasPlan {
		out = formatPlanSteps(plan, explanation)
	} else {
		out = SanitizeUTF8(firstNonEmptyStr(text, explanation, "Plan updated."))
	}
	return t.finishTool(itemID, "update_plan", out, asString(item["status"]) == "failed", nil)
}

func (t *TurnTranslator) handleContextCompactionItem(phase, itemID string, item map[string]any) error {
	if phase == "started" || phase == "updated" {
		return t.ensureToolStarted(itemID, "context_compaction", map[string]any{})
	}
	if err := t.ensureToolStarted(itemID, "context_compaction", map[string]any{}); err != nil {
		return err
	}
	isError := asString(item["status"]) == "failed"
	defMsg := "Context compacted."
	if isError {
		defMsg = "Context compaction failed."
	}
	summary := firstNonEmptyStr(asString(item["summary"]), asString(item["message"]), defMsg)
	return t.finishTool(itemID, "context_compaction", summary, isError, nil)
}

func (t *TurnTranslator) handleImageViewItem(phase, itemID string, item map[string]any) error {
	p := asString(item["path"])
	toolInput := map[string]any{}
	if p != "" {
		toolInput["path"] = p
	}
	if phase == "started" || phase == "updated" {
		return t.ensureToolStarted(itemID, "image_view", toolInput)
	}
	if err := t.ensureToolStarted(itemID, "image_view", toolInput); err != nil {
		return err
	}
	out := "Image viewed."
	if p != "" {
		out = "Viewed image: " + p
	}
	return t.finishTool(itemID, "image_view", SanitizeUTF8(out), asString(item["status"]) == "failed", nil)
}

func (t *TurnTranslator) handleImageGenerationItem(phase, itemID string, item map[string]any) error {
	prompt := asString(item["prompt"])
	revised := asString(item["revisedPrompt"])
	toolInput := map[string]any{}
	if prompt != "" {
		toolInput["prompt"] = prompt
	}
	if revised != "" {
		toolInput["revisedPrompt"] = revised
	}
	if phase == "started" || phase == "updated" {
		return t.ensureToolStarted(itemID, "image_generation", toolInput)
	}
	if err := t.ensureToolStarted(itemID, "image_generation", toolInput); err != nil {
		return err
	}
	_, hasFailure := item["failure"].(map[string]any)
	isError := asString(item["status"]) == "failed" || hasFailure
	return t.finishTool(itemID, "image_generation", SanitizeUTF8(formatImageGenerationOutput(item, revised)), isError, nil)
}

func (t *TurnTranslator) handleDynamicToolCallItem(phase, itemID string, item map[string]any) error {
	toolName := firstNonEmptyStr(asString(item["tool"]), "dynamic_tool")
	toolInput := normalizeToolInput(item["arguments"])
	if phase == "started" || phase == "updated" {
		return t.ensureToolStarted(itemID, toolName, toolInput)
	}
	if err := t.ensureToolStarted(itemID, toolName, toolInput); err != nil {
		return err
	}
	success, hasSuccess := item["success"].(bool)
	isError := asString(item["status"]) == "failed" || (hasSuccess && !success)
	return t.finishTool(itemID, toolName, SanitizeUTF8(formatDynamicToolOutput(item)), isError, nil)
}

func (t *TurnTranslator) handleSleepItem(phase, itemID string, item map[string]any) error {
	ms, hasMS := asFiniteFloat(item["durationMs"])
	if !hasMS {
		ms, hasMS = asFiniteFloat(item["duration_ms"])
	}
	toolInput := map[string]any{}
	if hasMS && ms > 0 {
		toolInput["duration_ms"] = int(ms)
	}
	if err := t.ensureToolStarted(itemID, "sleep", toolInput); err != nil || phase == "started" || phase == "updated" {
		return err
	}
	st := asString(item["status"])
	isErr := st == "failed" || st == "declined" || st == "interrupted"
	out := "Sleep completed."
	switch {
	case isErr:
		out = "Sleep interrupted."
	case hasMS && ms >= 1000 && int(ms)%1000 == 0:
		out = fmt.Sprintf("Waited %ds.", int(ms)/1000)
	case hasMS && ms > 0:
		out = fmt.Sprintf("Waited %dms.", int(ms))
	}
	return t.finishTool(itemID, "sleep", out, isErr, nil)
}

func (t *TurnTranslator) ensureToolStarted(toolCallID, toolName string, toolInput map[string]any) error {
	if st, ok := t.toolStates[toolCallID]; ok && st.started {
		return nil
	}
	t.markStepHasTools()
	safeInput := sanitizeToolInput(toolInput)
	t.toolStates[toolCallID] = &toolCallState{
		toolCallID: toolCallID,
		toolName:   toolName,
		started:    true,
	}
	if err := t.emit(pluginapi.EngineTurnEvent{
		Kind:       "tool_use_start",
		ToolCallID: toolCallID,
		ToolName:   toolName,
		ToolInput:  safeInput,
	}); err != nil {
		return err
	}
	return t.emit(pluginapi.EngineTurnEvent{
		Kind:       "tool_start",
		ToolCallID: toolCallID,
		ToolName:   toolName,
		ToolInput:  safeInput,
	})
}

func (t *TurnTranslator) finishTool(toolCallID, toolName, toolOutput string, isError bool, toolInput map[string]any) error {
	return t.finishToolWithDiff(toolCallID, toolName, toolOutput, isError, toolInput, "", "", "")
}

func (t *TurnTranslator) finishToolWithDiff(toolCallID, toolName, toolOutput string, isError bool, toolInput map[string]any, diffPath, diffOld, diffNew string) error {
	if st, ok := t.toolStates[toolCallID]; ok {
		if st.completed {
			return nil
		}
		if st.toolName != "" {
			toolName = st.toolName
		} else {
			st.toolName = toolName
		}
		st.completed = true
	} else {
		t.toolStates[toolCallID] = &toolCallState{
			toolCallID: toolCallID,
			toolName:   toolName,
			started:    true,
			completed:  true,
		}
	}
	t.markStepHasTools()
	bounded := truncateJSONSafeUTF8(SanitizeUTF8(toolOutput), maxEventTextBytes, toolOutputTruncSuffix, maxResultJSONBytes)
	ev := pluginapi.EngineTurnEvent{
		Kind:       "tool_done",
		ToolCallID: toolCallID,
		ToolName:   toolName,
		ToolOutput: bounded,
		DiffPath:   SanitizeUTF8(diffPath),
		IsError:    isError,
	}
	if diffOld != "" {
		ev.DiffOld = truncateJSONSafeUTF8(SanitizeUTF8(diffOld), maxSingleFileChangeDiffBytes, "\n[...diff truncated]", maxResultJSONBytes)
	}
	if diffNew != "" {
		ev.DiffNew = truncateJSONSafeUTF8(SanitizeUTF8(diffNew), maxSingleFileChangeDiffBytes, "\n[...diff truncated]", maxResultJSONBytes)
	}
	if toolInput != nil {
		ev.ToolInput = sanitizeToolInput(toolInput)
	}
	return t.emit(ev)
}
