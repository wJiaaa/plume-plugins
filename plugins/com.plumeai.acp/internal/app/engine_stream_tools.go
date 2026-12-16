// engine_stream_tools.go 实现单回合内的工具调用状态聚合、Qwen preparing 占位过滤、
// Kiro/Qwen 子代理工具分流、滚动输出重叠求差去重、光栅图纯文本占位与标准 5 态前像文件事件发射。
package app

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/presets"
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
	// Qwen `_meta.phase == "preparing"` 且 rawInput 为空对象的占位更新直接丢弃，不污染工具行与 Tracker。
	if s.preset.ID == presets.EngineQwen && presets.IsQwenPreparingPlaceholder(upd) {
		return
	}
	// Kiro 按 `_meta.kiro.agentSubtaskId` 分流子代理工具调用。
	if s.preset.ID == presets.EngineKiro {
		if subtaskID, ok := presets.ExtractKiroSubtaskID(upd); ok {
			s.relayToolToSubagent(subtaskID, rawID, upd)
			return
		}
	}
	// Qwen 按 `_meta.parentToolCallId` 分流子代理工具调用。
	if s.preset.ID == presets.EngineQwen {
		if parentID, ok := presets.ExtractQwenParentToolCallID(upd); ok {
			s.relayToolToSubagent(parentID, rawID, upd)
			return
		}
	}
	// Antigravity `<childId>:<callId>` 中继子代理工具调用分流。
	if !antigravity.ShouldIncludeToolCall(rawID) {
		if act, ok := antigravity.BuildRelayedToolActivity(upd); ok {
			s.subagent.HandleActivity(act)
		}
		return
	}

	// 按连接协商版本 WireCodec 写入 acpkit.ToolCallTracker（v1 null 绝不清空既有字段），供入站审批桥获取完整合并事实。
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

	norm := antigravity.NormalizeToolUpdate(upd)
	// 当首帧仅申报 call_mcp_tool、次帧省略 name 仅补传 rawInput（或反之）时，以 ToolCallTracker 合并结果为准完成解包。
	if hasTC {
		if u, ok := acpkit.UnwrapToolCallMetaMCP(&trackedTC); ok && norm.ToolName != u.CanonicalName {
			norm.ToolName = u.CanonicalName
			if norm.Title == "" || norm.Title == "tool" || acpkit.IsMetaMCPToolName(norm.Title) {
				norm.Title = u.DisplayTitle
			}
			if u.HasArguments {
				norm.RawInput = antigravity.NormalizeToolInput(u.Arguments)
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
		// 从泛化 mcp_call 升级为解包后的 mcp__<server>__<tool> 时清空旧外层包装键，只保留真实业务参数。
		if prevToolName == "mcp_call" && strings.HasPrefix(tc.toolName, "mcp__") {
			tc.rawInput = make(map[string]any, len(norm.RawInput))
		}
		for k, v := range norm.RawInput {
			tc.rawInput[k] = v
		}
	}
	if tc.toolName == "todo_write" && tc.rawInput["todos"] == nil {
		if rawSteps, ok := tc.rawInput["steps"]; ok {
			if todos := antigravity.ConvertStepsToTodos(rawSteps); todos != nil {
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
			// 仅当未发过，或先前仅发过 unknown 而如今拿到了确定前像时补发；绝不用 unknown 覆盖确定快照。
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
		if primary, extraSummary := antigravity.MergeToolDiffs(mergedDiffs); primary != nil {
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
		guard.ObserveToolEvent(s.nativeSessionID, antigravity.BackgroundGuardEvent{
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
	norm := antigravity.NormalizeToolUpdate(upd)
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

// rollingOutputDelta 计算流式工具输出的增量差值：
// 1. 首次输出或纯前缀增长时直接返回新增尾部；
// 2. 滚动窗口（如终端环形缓冲）发生头部裁切时，通过最大后缀-前缀重叠求差仅发新增尾巴；
// 3. 完全无法对齐时不整块重发，避免 UI 重复刷屏。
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
	// 限制扫描窗口避免极端超长字符串退化为 O(N^2)。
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
	// 无法对齐时不整块重发已有内容。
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
	metaAgy, _ := meta["antigravity"].(map[string]any)
	for _, cand := range []any{upd["toolName"], upd["name"], meta["toolName"], meta["name"], metaAgy["toolName"]} {
		if s, ok := cand.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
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
