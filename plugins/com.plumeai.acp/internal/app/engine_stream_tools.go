// engine_stream_tools.go 实现单回合内的工具调用状态聚合与标准前像文件事件发射：
// 缓存中间帧输出与多块 Diff、在写前发射 file_will_write、在完成时按文件发射带 5 态 PreImageState 的 file_changed。
package app

import (
	"encoding/json"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

type trackedToolCall struct {
	toolName         string
	kind             string
	rawInput         map[string]any
	started          bool
	done             bool
	lastOutput       string
	hasOutput        bool
	diffs            []acpkit.FileDiff
	willWriteEmitted map[string]bool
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
	if !antigravity.ShouldIncludeToolCall(rawID) {
		if act, ok := antigravity.BuildRelayedToolActivity(upd); ok {
			s.subagent.HandleActivity(act)
		}
		return
	}

	norm := antigravity.NormalizeToolUpdate(upd)
	s.mu.Lock()
	tc := s.tools[rawID]
	if tc == nil {
		tc = &trackedToolCall{
			toolName:         norm.ToolName,
			kind:             norm.Kind,
			rawInput:         map[string]any{},
			willWriteEmitted: map[string]bool{},
		}
		s.tools[rawID] = tc
	}
	if norm.ToolName != "" && (tc.toolName == "" || tc.toolName == "tool" || tc.toolName == "other") {
		tc.toolName = norm.ToolName
	}
	if norm.Kind != "" && (tc.kind == "" || tc.kind == "other") {
		tc.kind = norm.Kind
	}
	prevPath, _ := tc.rawInput["path"].(string)
	if len(norm.RawInput) > 0 {
		for k, v := range norm.RawInput {
			tc.rawInput[k] = v
		}
	}
	// 在合并工具名与入参之后再执行 update_steps -> todos 转换，修复后续帧省略 title 时转换被跳过的问题。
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
		if p := strings.TrimSpace(d.Path); p != "" && !tc.willWriteEmitted[p] {
			tc.willWriteEmitted[p] = true
			willWrites = append(willWrites, pendingWillWrite{
				path:  p,
				state: acpkit.InferPreImageState(d),
			})
		}
	}
	if isMutatingFileTool(tc.toolName, tc.kind) {
		if p := strings.TrimSpace(strField(tc.rawInput, "path")); p != "" && !tc.willWriteEmitted[p] {
			tc.willWriteEmitted[p] = true
			willWrites = append(willWrites, pendingWillWrite{
				path:  p,
				state: pluginapi.EngineFilePreImageUnknown,
			})
		}
	}

	nextPath, _ := tc.rawInput["path"].(string)
	pathNewlyNamed := tc.started && !tc.done && strings.TrimSpace(prevPath) == "" && strings.TrimSpace(nextPath) != ""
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
		if tc.lastOutput != "" && strings.HasPrefix(norm.RawOutput, tc.lastOutput) {
			delta = norm.RawOutput[len(tc.lastOutput):]
		} else {
			delta = norm.RawOutput
		}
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
	} else if pathNewlyNamed && !needDone {
		// 中间仅带 locations 的 tool_call_update 补全了文件路径时，立刻刷新运行中工具行的目标文件展示。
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
