// translator_lifecycle.go 处理未闭合工具卡收尾、fileChange 补丁增量、模型重路由与结构化告警通知收集。
package translator

import (
	"fmt"
	"sort"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

// NoticeEntry 表示本回合观测到的非阻断通知（告警、模型重路由、Hook 拦截等）。
type NoticeEntry struct {
	Source   string
	Severity string
	Message  string
}

// Notices 返回本回合收集到的全部非阻断通知副本。
func (t *TurnTranslator) Notices() []NoticeEntry {
	if len(t.notices) == 0 {
		return nil
	}
	return append([]NoticeEntry(nil), t.notices...)
}

// ResetForContinuation 在 serverOverloaded 自动空输入续跑前重置回合终态、屏蔽上一失败回合 ID，
// 并将已吐出的未闭合草稿标为待替换态以便续跑成功产出新内容时清理残文。
func (t *TurnTranslator) ResetForContinuation(prevTurnID string) {
	t.markOpenDraftsAbandoned()
	t.IsCompleted = false
	t.CompletionStatus = ""
	t.CompletionError = nil
	t.LastError = nil
	t.expectedTurnID = ""
	t.CodexTurnID = ""
	if tid := strings.TrimSpace(prevTurnID); tid != "" {
		if t.ignoredTurnIDs == nil {
			t.ignoredTurnIDs = make(map[string]bool)
		}
		t.ignoredTurnIDs[tid] = true
	}
}

// HasOpenCommandTools 报告是否存在尚未收到 item/completed 的 commandExecution 工具卡。
func (t *TurnTranslator) HasOpenCommandTools() bool {
	for _, st := range t.toolStates {
		if st.started && !st.completed && st.toolName == "bash" {
			return true
		}
	}
	return false
}

// CloseUnfinishedTools 在回合结束或中断时收口全部未闭合的工具卡，避免 UI 卡片永久转圈。
// activeBackgroundItemIDs 可传入仍在后台存活的终端 itemId，在正常完结时以非错误说明闭合卡片。
func (t *TurnTranslator) CloseUnfinishedTools(aborted bool, activeBackgroundItemIDs map[string]bool) error {
	failedTurn := aborted || t.CompletionStatus == "interrupted" || t.CompletionStatus == "failed"
	if err := t.closeUnfinishedSubagents(failedTurn); err != nil {
		return err
	}
	if len(t.toolStates) == 0 {
		return nil
	}
	ids := make([]string, 0, len(t.toolStates))
	for id, st := range t.toolStates {
		if st.started && !st.completed {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		st := t.toolStates[id]
		if st == nil || st.completed {
			continue
		}
		if st.toolName == "context_compaction" {
			if err := t.finishTool(id, st.toolName, "Context compacted.", failedTurn, nil); err != nil {
				return err
			}
			continue
		}
		if !failedTurn && activeBackgroundItemIDs[id] {
			if err := t.finishTool(id, st.toolName, "Command continues running in background terminal.", false, nil); err != nil {
				return err
			}
			continue
		}
		if failedTurn {
			msg := "Tool execution interrupted."
			if t.CompletionStatus == "failed" && !aborted {
				msg = "Tool execution did not complete."
			}
			if err := t.finishTool(id, st.toolName, msg, true, nil); err != nil {
				return err
			}
			continue
		}
		if err := t.finishTool(id, st.toolName, "Completed.", false, nil); err != nil {
			return err
		}
	}
	return nil
}

func (t *TurnTranslator) handleFileChangePatchUpdated(rec map[string]any) error {
	if rec == nil {
		return nil
	}
	itemID := strings.TrimSpace(asString(rec["itemId"]))
	if itemID == "" {
		return nil
	}
	if st, ok := t.toolStates[itemID]; ok && st.completed {
		return nil
	}
	changes, _ := rec["changes"].([]any)
	if len(changes) == 0 {
		return nil
	}
	safeChanges := sanitizeFileChangesForToolInput(changes)
	toolName := resolveFileChangeToolName(changes)
	alreadyStarted := false
	if st, ok := t.toolStates[itemID]; ok && st.started {
		alreadyStarted = true
		if st.toolName != "" {
			toolName = st.toolName
		}
	}
	toolInput := map[string]any{"changes": safeChanges}
	if p := extractPrimaryFileChangePath(changes); p != "" {
		toolInput["path"] = p
	}
	if !alreadyStarted {
		if err := t.ensureToolStarted(itemID, toolName, toolInput); err != nil {
			return err
		}
		return t.emitFileWillWriteForChanges(itemID, changes)
	}
	if err := t.emit(pluginapi.EngineTurnEvent{
		Kind:       "tool_start",
		ToolCallID: itemID,
		ToolName:   toolName,
		ToolInput:  sanitizeToolInput(toolInput),
	}); err != nil {
		return err
	}
	return t.emitFileWillWriteForChanges(itemID, changes)
}

func (t *TurnTranslator) handleModelRerouted(rec map[string]any) error {
	if rec == nil {
		return nil
	}
	fromModel := strings.TrimSpace(asString(rec["fromModel"]))
	toModel := strings.TrimSpace(asString(rec["toModel"]))
	reason := strings.TrimSpace(asString(rec["reason"]))
	if toModel == "" {
		return nil
	}
	t.ReroutedModel = toModel
	if t.onModelReroutedFn != nil {
		t.onModelReroutedFn(fromModel, toModel, reason)
	}
	msg := fmt.Sprintf("Model rerouted from %s to %s", firstNonEmptyStr(fromModel, "requested"), toModel)
	if reason != "" {
		msg += " (" + reason + ")"
	}
	t.recordNotice("model_rerouted", "warning", msg, rec)
	return nil
}

func (t *TurnTranslator) handleHookCompleted(rec map[string]any) error {
	if rec == nil {
		return nil
	}
	run, _ := rec["run"].(map[string]any)
	if run == nil {
		return nil
	}
	status := strings.ToLower(strings.TrimSpace(asString(run["status"])))
	statusMsg := strings.TrimSpace(asString(run["statusMessage"]))
	eventName := strings.TrimSpace(asString(run["eventName"]))
	if status == "" || status == "completed" || status == "passed" || status == "ok" || status == "skipped" {
		return nil
	}
	detail := extractHookEntryDetail(run)
	msg := fmt.Sprintf("Codex hook %s %s", firstNonEmptyStr(eventName, "run"), status)
	switch {
	case detail != "" && statusMsg != "" && !strings.Contains(detail, statusMsg):
		msg += fmt.Sprintf(" (%s): %s", statusMsg, detail)
	case detail != "":
		msg += ": " + detail
	case statusMsg != "":
		msg += ": " + statusMsg
	}
	t.recordNotice("hook_completed", "warning", msg, rec)
	return nil
}

// extractHookEntryDetail 从 Codex hook/completed 的 run.entries 提取最高优先级诊断文本（error > warning > feedback），跳过 context。
func extractHookEntryDetail(run map[string]any) string {
	entries, _ := run["entries"].([]any)
	if len(entries) == 0 {
		return ""
	}
	bestRank := 99
	bestText := ""
	for _, item := range entries {
		entry, _ := item.(map[string]any)
		if entry == nil {
			continue
		}
		kind := strings.ToLower(strings.TrimSpace(asString(entry["kind"])))
		if kind == "context" {
			continue
		}
		text := strings.TrimSpace(asString(entry["text"]))
		if text == "" {
			continue
		}
		rank := 4
		switch kind {
		case "error":
			rank = 1
		case "warning":
			rank = 2
		case "feedback":
			rank = 3
		}
		if rank < bestRank {
			bestRank = rank
			bestText = text
			if rank == 1 {
				break
			}
		}
	}
	return bestText
}

func (t *TurnTranslator) handleTypedWarningNotification(source string, rec map[string]any) {
	if rec == nil {
		return
	}
	warnRec, _ := rec["warning"].(map[string]any)
	rawMsg := strings.TrimSpace(firstNonEmptyStr(
		asString(rec["message"]),
		asString(rec["summary"]),
		asString(warnRec["message"]),
		asString(rec["text"]),
	))
	details := strings.TrimSpace(firstNonEmptyStr(asString(rec["details"]), asString(rec["additionalDetails"])))
	combined := rawMsg
	if details != "" {
		if rawMsg != "" && !strings.Contains(rawMsg, details) {
			combined = fmt.Sprintf("%s (%s)", rawMsg, details)
		} else if rawMsg == "" {
			combined = details
		}
	}
	if combined == "" {
		return
	}
	t.recordNotice(source, "warning", combined, rec)
}

func (t *TurnTranslator) recordNotice(source, severity, rawMsg string, rec map[string]any) {
	sanitized := TruncateUTF8Bytes(SanitizeUTF8(strings.TrimSpace(rawMsg)), 4*1024, "...")
	if sanitized == "" {
		return
	}
	t.notices = append(t.notices, NoticeEntry{
		Source:   source,
		Severity: severity,
		Message:  sanitized,
	})
	t.Warnings = append(t.Warnings, sanitized)
	if t.onWarningFn != nil {
		t.onWarningFn(sanitized, rec)
	}
}
