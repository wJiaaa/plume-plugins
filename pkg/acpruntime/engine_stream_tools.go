// engine_stream_tools.go 实现单回合内的工具调用状态聚合、方言占位过滤与子代理工具分流、
// 滚动输出重叠求差去重、光栅图纯文本占位与标准 5 态前像文件事件发射。
package acpruntime

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

var dispatchChildIDPattern = regexp.MustCompile(`(?i)(?:conversation[_\s-]?id|child[_\s-]?(?:session[_\s-]?)?id|subagent[_\s-]?id|thread[_\s-]?id)\s*[:=]\s*["'\x60]?([0-9a-f]{8,}(?:-[0-9a-f]{4,}){0,4}|[A-Za-z0-9][A-Za-z0-9._-]{5,})`)

type trackedToolCall struct {
	toolName          string
	kind              string
	rawInput          map[string]any
	started           bool
	done              bool
	lastOutput        string
	hasOutput         bool
	dispatchedChildID string
	diffs             []acpkit.FileDiff
	willWriteState    map[string]pluginapi.EngineFilePreImageState
}

type pendingWillWrite struct {
	path  string
	state pluginapi.EngineFilePreImageState
}

func (s *turnStreamState) handleToolEvent(upd acpkit.RawSessionUpdate) {
	s.flushNoticeBuffer()
	rawID := strings.TrimSpace(strField(upd, "toolCallId", "id"))
	if rawID == "" {
		return
	}
	if s.hooks.ShouldDropToolUpdate != nil && s.hooks.ShouldDropToolUpdate(upd) {
		return
	}
	if s.hooks.ExtractSubagentParentID != nil {
		if parentID, relayed := s.hooks.ExtractSubagentParentID(rawID, upd); relayed {
			if parentID != "" {
				s.relayToolToSubagent(parentID, rawID, upd)
			}
			return
		}
	}

	var (
		trackedTC acpkit.ToolCall
		hasTC     bool
	)
	if s.tracker != nil {
		s.mu.Lock()
		codec := s.codec
		s.mu.Unlock()
		trackedTC, hasTC = s.tracker.ApplyRawUpdateWithCodec(codec, upd)
	}

	norm := NormalizeToolUpdate(upd)
	if hasTC {
		if u, ok := acpkit.UnwrapToolCallMetaMCP(&trackedTC); ok && norm.ToolName != u.CanonicalName {
			norm.ToolName = u.CanonicalName
			if norm.Title == "" || norm.Title == "tool" || acpkit.IsMetaMCPToolName(norm.Title) {
				norm.Title = u.DisplayTitle
			}
			if u.HasArguments {
				norm.RawInput = NormalizeToolInput(u.Arguments)
				delete(norm.RawInput, "toolSummary")
			}
		}
	}
	if imgNotes := extractToolOutputImageNotes(upd); imgNotes != "" {
		if norm.RawOutput != "" {
			norm.RawOutput += "\n" + imgNotes
		} else {
			norm.RawOutput = imgNotes
		}
		norm.HasOutput = true
	}

	s.mu.Lock()
	tc := s.tools[rawID]
	if tc == nil {
		tc = &trackedToolCall{
			toolName:       norm.ToolName,
			kind:           norm.Kind,
			rawInput:       map[string]any{},
			willWriteState: map[string]pluginapi.EngineFilePreImageState{},
		}
		s.tools[rawID] = tc
	}
	prevToolName := tc.toolName
	if norm.ToolName != "" && (tc.toolName == "" || tc.toolName == "tool" || tc.toolName == "other" ||
		(tc.toolName == "mcp_call" && strings.HasPrefix(norm.ToolName, "mcp__"))) {
		tc.toolName = norm.ToolName
	}
	if norm.Kind != "" && (tc.kind == "" || tc.kind == "other") {
		tc.kind = norm.Kind
	}
	prevPath, _ := tc.rawInput["path"].(string)
	if len(norm.RawInput) > 0 {
		if prevToolName == "mcp_call" && strings.HasPrefix(tc.toolName, "mcp__") {
			tc.rawInput = make(map[string]any, len(norm.RawInput))
		}
		for k, v := range norm.RawInput {
			tc.rawInput[k] = v
		}
	}
	if tc.toolName == "todo_write" && tc.rawInput["todos"] == nil {
		if rawSteps, ok := tc.rawInput["steps"]; ok {
			if todos := ConvertStepsToTodos(rawSteps); todos != nil {
				tc.rawInput["todos"] = todos
			}
		}
	}

	var willWrites []pendingWillWrite
	for _, d := range norm.Diffs {
		tc.appendDiffDedup(d)
		if p := strings.TrimSpace(d.Path); p != "" {
			state := acpkit.InferPreImageState(d)
			prevState, emitted := tc.willWriteState[p]
			if !emitted || (prevState == pluginapi.EngineFilePreImageUnknown && state != pluginapi.EngineFilePreImageUnknown) {
				tc.willWriteState[p] = state
				willWrites = append(willWrites, pendingWillWrite{path: p, state: state})
			}
		}
	}
	if isMutatingFileTool(tc.toolName, tc.kind) {
		if p := strings.TrimSpace(strField(tc.rawInput, "path")); p != "" {
			if _, emitted := tc.willWriteState[p]; !emitted {
				tc.willWriteState[p] = pluginapi.EngineFilePreImageUnknown
				willWrites = append(willWrites, pendingWillWrite{
					path:  p,
					state: pluginapi.EngineFilePreImageUnknown,
				})
			}
		}
	}

	nextPath, _ := tc.rawInput["path"].(string)
	pathNewlyNamed := tc.started && !tc.done && strings.TrimSpace(prevPath) == "" && strings.TrimSpace(nextPath) != ""
	toolNameUpgraded := tc.started && !tc.done && prevToolName != tc.toolName
	needStart := !tc.started
	if needStart {
		tc.started = true
	}
	toolName := tc.toolName
	inputCopy := make(map[string]any, len(tc.rawInput))
	for k, v := range tc.rawInput {
		inputCopy[k] = v
	}
	statusLower := strings.ToLower(strings.TrimSpace(norm.Status))
	isTerminal := statusLower == "completed" || statusLower == "failed" || statusLower == "error" || statusLower == "cancelled" || statusLower == "canceled"
	needDone := isTerminal && !tc.done
	if needDone {
		tc.done = true
	}

	var delta string
	if !isTerminal && norm.HasOutput && norm.RawOutput != "" && norm.RawOutput != tc.lastOutput {
		delta = rollingOutputDelta(tc.lastOutput, norm.RawOutput)
		tc.lastOutput = norm.RawOutput
		tc.hasOutput = true
	}
	finalOut := norm.RawOutput
	if needDone && (!norm.HasOutput || finalOut == "") && tc.hasOutput {
		finalOut = tc.lastOutput
	}
	var mergedDiffs []acpkit.FileDiff
	if needDone && len(tc.diffs) > 0 {
		mergedDiffs = append([]acpkit.FileDiff(nil), tc.diffs...)
	}
	s.mu.Unlock()

	rawIn, _ := json.Marshal(inputCopy)
	if needStart {
		s.emit(pluginapi.EngineTurnEvent{Kind: "tool_use_start", ToolCallID: rawID, ToolName: toolName})
		s.emit(pluginapi.EngineTurnEvent{Kind: "tool_start", ToolCallID: rawID, ToolName: toolName, ToolInput: rawIn})
	} else if (pathNewlyNamed || toolNameUpgraded) && !needDone {
		s.emit(pluginapi.EngineTurnEvent{Kind: "tool_start", ToolCallID: rawID, ToolName: toolName, ToolInput: rawIn})
	}
	for _, pw := range willWrites {
		if wwEv, err := acpkit.BuildFileWillWriteEvent(s.run.Request.TurnID, s.run.Request.SessionID, pw.path, pw.state); err == nil {
			wwEv.ToolCallID = rawID
			s.emit(wwEv)
		}
	}
	if delta != "" {
		s.emit(pluginapi.EngineTurnEvent{Kind: "tool_output_delta", ToolCallID: rawID, ToolName: toolName, ToolOutput: delta})
	}
	if needDone {
		if !norm.IsError && len(mergedDiffs) > 0 {
			for _, fd := range acpkit.MergeToolDiffs(nil, mergedDiffs) {
				if fcEv, err := acpkit.BuildFileChangedEvent(s.run.Request.TurnID, s.run.Request.SessionID, fd); err == nil {
					fcEv.ToolCallID = rawID
					s.emit(fcEv)
				}
			}
		}
		ev := pluginapi.EngineTurnEvent{
			Kind:       "tool_done",
			ToolCallID: rawID,
			ToolName:   toolName,
			ToolInput:  rawIn,
			ToolOutput: finalOut,
			IsError:    norm.IsError,
		}
		if primary, extraSummary := MergeToolDiffs(mergedDiffs); primary != nil {
			ev.DiffPath = primary.Path
			ev.DiffOld = primary.OldText
			ev.DiffNew = primary.NewText
			ev.PreImageState = acpkit.InferPreImageState(*primary)
			if extraSummary != "" {
				if ev.ToolOutput != "" {
					ev.ToolOutput += "\n" + extraSummary
				} else {
					ev.ToolOutput = extraSummary
				}
			}
		}
		s.emit(ev)
	}

	s.observeSubagentDispatch(rawID, toolName, firstExplicitToolName(upd), inputCopy, upd, finalOut, norm.IsError)

	if guard := s.backgroundGuard(); guard != nil && s.nativeSessionID != "" {
		rawInMap := rawInputMapFromUpdate(upd)
		rawName := firstExplicitToolName(upd)
		if rawName == "" && hasTC {
			rawName = trackedTC.Name
		}
		guard.ObserveToolEvent(s.nativeSessionID, BackgroundGuardEvent{
			ToolCallID:         rawID,
			RawToolName:        rawName,
			CanonicalToolName:  toolName,
			Kind:               norm.Kind,
			Status:             norm.Status,
			RawInput:           rawInMap,
			OutputText:         norm.RawOutput,
			HasNumericExitCode: hasNumericExitCodeInUpdate(upd),
			IsReplay:           s.isReplaying() || acpkit.IsMarkedReplayUpdate(upd),
		})
	}
}

func (s *turnStreamState) relayToolToSubagent(childID, toolCallID string, upd acpkit.RawSessionUpdate) {
	norm := NormalizeToolUpdate(upd)
	line := strings.TrimSpace(norm.Title)
	if line == "" || strings.EqualFold(line, "tool") || strings.EqualFold(line, "other") {
		if cmd := strings.TrimSpace(strField(norm.RawInput, "command")); cmd != "" {
			line = cmd
		} else if norm.ToolName != "" {
			line = norm.ToolName
		}
	}
	if p := strings.TrimSpace(strField(norm.RawInput, "path")); p != "" && !strings.Contains(line, p) {
		line = strings.TrimSpace(line + " " + p)
	}
	status := strings.ToLower(strings.TrimSpace(norm.Status))
	// 丢弃尚无具体命令或工具名的空白 pending 占位更新，避免在子代理活动流中刷入 "[pending] tool"。
	if (line == "" || strings.EqualFold(line, "tool") || strings.EqualFold(line, "other")) && (status == "" || status == "pending") {
		return
	}
	if status != "" {
		line = fmt.Sprintf("[%s] %s", status, line)
	}
	s.subagent.HandleActivity(acpkit.ChildActivity{
		ChildID:     childID,
		Line:        line,
		ToolCallKey: toolCallID,
		IsToolCall:  true,
	})
}

// observeSubagentDispatch 将主会话的 invoke_subagent / spawn_agent 派发入参（Role、Prompt、Model、Description）
// 与返回结果中的子会话 ID 关联至 SubagentTranslator，补齐后续中继子工具流缺失的角色、标题与任务简报。
func (s *turnStreamState) observeSubagentDispatch(
	toolCallID, canonName, rawName string,
	input map[string]any,
	upd acpkit.RawSessionUpdate,
	outputText string,
	isError bool,
) {
	if isError || s.subagent == nil || !isSubagentDispatchToolName(canonName, rawName) {
		return
	}
	childID := extractDispatchedSubagentID(upd, outputText)
	if childID == "" {
		return
	}
	s.mu.Lock()
	tc := s.tools[toolCallID]
	if tc != nil && tc.dispatchedChildID == childID {
		s.mu.Unlock()
		return
	}
	if tc != nil {
		tc.dispatchedChildID = childID
	}
	s.mu.Unlock()

	agent := FirstStr(input, "Role", "role", "agent", "Agent", "TypeName", "typeName", "type_name", "subagent_type")
	prompt := FirstStr(input, "Prompt", "prompt", "instruction", "Instruction", "task", "Task")
	desc := FirstStr(input, "Description", "description", "Title", "title", "Label", "label")
	if desc == "" {
		desc = firstNonEmptySummaryLine(prompt, 72)
	}
	label := FirstNonEmpty(FirstStr(input, "Role", "role"), desc, agent)
	model := FirstStr(input, "Model", "model")
	if strings.EqualFold(model, "inherit") {
		model = ""
	}
	s.subagent.HandleActivity(acpkit.ChildActivity{
		ChildID:     childID,
		Label:       label,
		Agent:       agent,
		Description: desc,
		Prompt:      prompt,
		Model:       model,
	})
}

func isSubagentDispatchToolName(canonName, rawName string) bool {
	for _, cand := range []string{canonName, rawName} {
		switch strings.ToLower(strings.TrimSpace(cand)) {
		case "invoke_subagent", "spawn_agent", "run_subagent":
			return true
		}
	}
	return false
}

func extractDispatchedSubagentID(upd acpkit.RawSessionUpdate, outputText string) string {
	for _, key := range []string{"rawOutput", "output", "content", "_meta"} {
		if id := findChildIDInAny(upd[key], 0); id != "" {
			return id
		}
	}
	return extractChildIDFromText(outputText)
}

func findChildIDInAny(raw any, depth int) string {
	if raw == nil || depth > 4 {
		return ""
	}
	switch v := raw.(type) {
	case map[string]any:
		if id := FirstStr(v,
			"conversationId", "conversation_id",
			"childSessionId", "child_session_id",
			"childId", "child_id",
			"subagentId", "subagent_id",
			"threadId", "thread_id",
		); id != "" {
			return id
		}
		for _, k := range []string{"result", "data", "content", "payload", "subagent", "meta", "_meta", "text"} {
			if sub, ok := v[k]; ok {
				if id := findChildIDInAny(sub, depth+1); id != "" {
					return id
				}
			}
		}
	case []any:
		for _, item := range v {
			if id := findChildIDInAny(item, depth+1); id != "" {
				return id
			}
		}
	case string:
		return extractChildIDFromText(v)
	}
	return ""
}

func extractChildIDFromText(text string) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "{") {
		var parsed map[string]any
		if json.Unmarshal([]byte(trimmed), &parsed) == nil {
			if id := findChildIDInAny(parsed, 0); id != "" {
				return id
			}
		}
	}
	if m := dispatchChildIDPattern.FindStringSubmatch(trimmed); len(m) >= 2 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

func firstNonEmptySummaryLine(s string, maxRunes int) string {
	for _, rawLine := range strings.Split(strings.ReplaceAll(strings.TrimSpace(s), "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		runes := []rune(line)
		if len(runes) > maxRunes {
			return string(runes[:maxRunes-1]) + "…"
		}
		return line
	}
	return ""
}

func rollingOutputDelta(prev, next string) string {
	if next == "" || next == prev {
		return ""
	}
	if prev == "" {
		return next
	}
	if strings.HasPrefix(next, prev) {
		return next[len(prev):]
	}
	const maxOverlapScan = 8192
	prevTail := prev
	if len(prevTail) > maxOverlapScan {
		prevTail = prevTail[len(prevTail)-maxOverlapScan:]
	}
	maxCheck := len(prevTail)
	if len(next) < maxCheck {
		maxCheck = len(next)
	}
	const minMeaningfulOverlap = 4
	for k := maxCheck; k >= minMeaningfulOverlap; k-- {
		if strings.HasSuffix(prevTail, next[:k]) {
			return next[k:]
		}
	}
	return ""
}

func extractToolOutputImageNotes(upd map[string]any) string {
	var notes []string
	scan := func(raw any) {
		arr, ok := raw.([]any)
		if !ok {
			return
		}
		for _, item := range arr {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			checkObj := func(obj map[string]any) {
				if strings.EqualFold(strField(obj, "type"), "image") {
					if note := processToolOutputImage(strField(obj, "mimeType", "mime"), strField(obj, "data")); note != "" {
						notes = append(notes, note)
					}
				}
			}
			checkObj(m)
			if sub, ok := m["content"].(map[string]any); ok {
				checkObj(sub)
			}
		}
	}
	scan(upd["content"])
	scan(upd["rawOutput"])
	scan(upd["output"])
	return strings.Join(notes, "\n")
}

func (tc *trackedToolCall) appendDiffDedup(d acpkit.FileDiff) {
	for _, existing := range tc.diffs {
		if existing.Path == d.Path && existing.OldText == d.OldText && existing.NewText == d.NewText &&
			existing.Deleted == d.Deleted && existing.PreImageState == d.PreImageState {
			return
		}
	}
	tc.diffs = append(tc.diffs, d)
}

func isMutatingFileTool(toolName, kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "edit", "write", "delete", "move", "create", "patch":
		return true
	}
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "write", "edit", "delete", "move", "create", "patch",
		"write_file", "edit_file", "multi_edit", "notebook_edit", "apply_patch":
		return true
	default:
		return false
	}
}

func rawInputMapFromUpdate(upd map[string]any) map[string]any {
	for _, k := range []string{"rawInput", "input", "arguments"} {
		if m, ok := upd[k].(map[string]any); ok {
			return m
		}
	}
	return nil
}

func firstExplicitToolName(upd map[string]any) string {
	meta, _ := upd["_meta"].(map[string]any)
	for _, cand := range []any{upd["toolName"], upd["name"], meta["toolName"], meta["name"]} {
		if s, ok := cand.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return metaNamespacedToolName(meta)
}

type abortedToolSnapshot struct {
	id       string
	toolName string
	rawIn    json.RawMessage
	output   string
}

// abortInFlightToolsForRecovery 在进程断连/静默重启续跑前收口旧进程遗留的在途前台工具与子代理，
// 避免宿主工具卡长期停留在运行态、阻塞中间步落盘或令 activeForegroundToolCount 永久大于 0。
func (s *turnStreamState) abortInFlightToolsForRecovery(reason string) {
	s.flushNoticeBuffer()

	s.mu.Lock()
	ids := make([]string, 0, len(s.tools))
	for id, tc := range s.tools {
		if tc != nil && !tc.done {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	aborted := make([]abortedToolSnapshot, 0, len(ids))
	for _, id := range ids {
		tc := s.tools[id]
		tc.done = true
		rawIn, _ := json.Marshal(tc.rawInput)
		out := reason
		if tc.hasOutput && strings.TrimSpace(tc.lastOutput) != "" {
			out = tc.lastOutput + "\n[" + reason + "]"
		}
		aborted = append(aborted, abortedToolSnapshot{
			id:       id,
			toolName: tc.toolName,
			rawIn:    rawIn,
			output:   out,
		})
	}
	// 清空旧进程工具索引，防止重启后的新 CLI 从相同 toolCallId 计数器重新编号时与已终态记录冲突。
	s.tools = make(map[string]*trackedToolCall)
	s.oversizedToolCalls = make(map[string]bool)
	s.mu.Unlock()

	for _, item := range aborted {
		s.emit(pluginapi.EngineTurnEvent{
			Kind:       "tool_done",
			ToolCallID: item.id,
			ToolName:   item.toolName,
			ToolInput:  item.rawIn,
			ToolOutput: item.output,
			IsError:    true,
		})
	}
	s.subagent.FinishAll(true, reason)
	s.terminal.Reset()
	if len(aborted) > 0 {
		// 显式切分步骤，使宿主立即落盘旧进程已收口步骤并开启干净的新步骤。
		s.emit(pluginapi.EngineTurnEvent{Kind: "step_start"})
	}
}

func hasNumericExitCodeInUpdate(upd map[string]any) bool {
	for _, k := range []string{"rawOutput", "output"} {
		m, ok := upd[k].(map[string]any)
		if !ok {
			continue
		}
		for _, ek := range []string{"exit_code", "exitCode", "ExitCode"} {
			v, exists := m[ek]
			if !exists || v == nil {
				continue
			}
			switch v.(type) {
			case int, int32, int64, uint, uint32, uint64, float32, float64, json.Number:
				return true
			}
		}
	}
	return false
}
