// engine_stream_tools.go 实现单回合内的工具调用状态聚合：
// 缓存中间帧输出与多块 Diff、在工具名合并后执行延迟 update_steps 转换，确保终态 tool_done 零信息丢失。
package app

import (
	"encoding/json"
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/acp"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

type trackedToolCall struct {
	toolName   string
	rawInput   map[string]any
	started    bool
	done       bool
	lastOutput string
	hasOutput  bool
	diffs      []antigravity.NormalizedToolDiff
}

func (s *turnStreamState) handleToolEvent(upd acp.RawSessionUpdate) {
	s.flushNoticeBuffer()
	rawID := strings.TrimSpace(strField(upd, "toolCallId", "id"))
	if rawID == "" {
		return
	}
	if !antigravity.ShouldIncludeToolCall(rawID) {
		s.subagent.HandleRelayedToolUpdate(upd)
		return
	}

	norm := antigravity.NormalizeToolUpdate(upd)
	s.mu.Lock()
	tc := s.tools[rawID]
	if tc == nil {
		tc = &trackedToolCall{toolName: norm.ToolName, rawInput: map[string]any{}}
		s.tools[rawID] = tc
	}
	if norm.ToolName != "" && (tc.toolName == "" || tc.toolName == "tool" || tc.toolName == "other") {
		tc.toolName = norm.ToolName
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
	for _, d := range norm.Diffs {
		tc.appendDiffDedup(d)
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
	var mergedDiffs []antigravity.NormalizedToolDiff
	if needDone && len(tc.diffs) > 0 {
		mergedDiffs = append([]antigravity.NormalizedToolDiff(nil), tc.diffs...)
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
	if delta != "" {
		s.emit(pluginapi.EngineTurnEvent{Kind: "tool_output_delta", ToolCallID: rawID, ToolName: toolName, ToolOutput: delta})
	}
	if needDone {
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

func (tc *trackedToolCall) appendDiffDedup(d antigravity.NormalizedToolDiff) {
	for _, existing := range tc.diffs {
		if existing.Path == d.Path && existing.OldText == d.OldText && existing.NewText == d.NewText {
			return
		}
	}
	tc.diffs = append(tc.diffs, d)
}
