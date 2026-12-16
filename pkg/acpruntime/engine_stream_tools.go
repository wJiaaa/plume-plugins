// engine_stream_tools.go 实现单回合内的工具调用状态聚合、方言占位过滤与子代理工具分流、
// 滚动输出重叠求差去重、光栅图纯文本占位与标准 5 态前像文件事件发射。
package acpruntime

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

type trackedToolCall struct {
	toolName       string
	kind           string
	rawInput       map[string]any
	started        bool
	done           bool
	lastOutput     string
	hasOutput      bool
	diffs          []acpkit.FileDiff
	willWriteState map[string]pluginapi.EngineFilePreImageState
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
	line := norm.Title
	if line == "" {
		line = norm.ToolName
	}
	if p := strings.TrimSpace(strField(norm.RawInput, "path")); p != "" && !strings.Contains(line, p) {
		line = strings.TrimSpace(line + " " + p)
	}
	if norm.Status != "" {
		line = fmt.Sprintf("[%s] %s", norm.Status, line)
	}
	s.subagent.HandleActivity(acpkit.ChildActivity{
		ChildID:     childID,
		Line:        line,
		ToolCallKey: toolCallID,
		IsToolCall:  true,
	})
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
