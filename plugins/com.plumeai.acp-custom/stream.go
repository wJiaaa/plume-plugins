// stream.go 实现自定义 ACP 插件的回合内流式事件桥接、审批/征询转发、工具与子代理归并以及前置压缩输出隔离。
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/acpruntime"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const maxStreamBufBytes = pluginapi.MaxPayloadBytes + 4096

type trackedTool struct {
	id         string
	name       string
	started    bool
	done       bool
	lastInput  string
	lastOutput string
}

type customStreamState struct {
	ctx              context.Context
	interactCtx      context.Context
	cancelCheck      func() bool
	run              pluginsdk.EngineTurnRun
	dialect          acpkit.Dialect
	approvalCtx      acpkit.ApprovalBridgeContext
	tracker          *acpkit.ToolCallTracker
	terminal         *acpkit.TerminalStreamDecoder
	subagent         *acpkit.SubagentTranslator
	onCommandsUpdate func([]acpkit.SlashCommand)

	mu                    sync.Mutex
	textBuf               strings.Builder
	thinkingBuf           strings.Builder
	compactDraft          strings.Builder
	tools                 map[string]*trackedTool
	oversizedTools        map[string]bool
	latestCfgOpts         []acpkit.ConfigOption
	currentMode           string
	planSeq               int
	knownContextWindow    int
	peakContextTokens     int
	compacted             bool
	preTurnCompacting     bool
	preTurnCompactEmitted bool
	preTurnCompactErr     string
}

func newCustomStreamState(
	ctx context.Context,
	interactCtx context.Context,
	run pluginsdk.EngineTurnRun,
	dialect acpkit.Dialect,
	approvalCtx acpkit.ApprovalBridgeContext,
	codec acpkit.WireCodec,
) *customStreamState {
	st := &customStreamState{
		ctx:            ctx,
		interactCtx:    interactCtx,
		run:            run,
		dialect:        dialect,
		approvalCtx:    approvalCtx,
		tracker:        acpkit.NewToolCallTrackerForCodec(codec),
		terminal:       acpkit.NewTerminalStreamDecoder(),
		tools:          make(map[string]*trackedTool),
		oversizedTools: make(map[string]bool),
	}
	st.subagent = acpkit.NewSubagentTranslator(EngineID, acpkit.DefaultSubagentCoalesce, acpkit.SubagentEmitter{
		OnStart: func(toolCallID, toolName string, toolInput map[string]any) {
			rawIn, _ := json.Marshal(toolInput)
			st.emit(pluginapi.EngineTurnEvent{Kind: "tool_use_start", ToolCallID: toolCallID, ToolName: toolName, ToolInput: rawIn})
			st.emit(pluginapi.EngineTurnEvent{Kind: "tool_start", ToolCallID: toolCallID, ToolName: toolName, ToolInput: rawIn})
		},
		OnUpdateStart: func(toolCallID, toolName string, toolInput map[string]any) {
			rawIn, _ := json.Marshal(toolInput)
			st.emit(pluginapi.EngineTurnEvent{Kind: "tool_start", ToolCallID: toolCallID, ToolName: toolName, ToolInput: rawIn})
		},
		OnDelta: func(toolCallID, delta string) {
			st.emit(pluginapi.EngineTurnEvent{Kind: "tool_output_delta", ToolCallID: toolCallID, ToolName: "subagent", ToolOutput: delta})
		},
		OnDone: func(toolCallID, toolName, output string, isErr bool) {
			st.emit(pluginapi.EngineTurnEvent{Kind: "tool_done", ToolCallID: toolCallID, ToolName: toolName, ToolOutput: output, IsError: isErr})
		},
	})
	return st
}

func (s *customStreamState) dispose() {
	if s.subagent != nil {
		s.subagent.Dispose()
	}
}

func (s *customStreamState) emit(ev pluginapi.EngineTurnEvent) {
	if s.run.Host == nil {
		return
	}
	_ = s.run.Emit(s.ctx, acpruntime.SanitizeTurnEvent(ev))
}

func (s *customStreamState) isCancelled() bool {
	if s.cancelCheck != nil && s.cancelCheck() {
		return true
	}
	return s.ctx != nil && s.ctx.Err() != nil
}

func (s *customStreamState) beginPreTurnCompact() {
	s.mu.Lock()
	s.preTurnCompacting = true
	s.preTurnCompactEmitted = false
	s.preTurnCompactErr = ""
	s.compactDraft.Reset()
	s.mu.Unlock()
}

func (s *customStreamState) endPreTurnCompact() (summary, errMsg string, alreadyEmitted bool, win int) {
	s.mu.Lock()
	s.preTurnCompacting = false
	summary = strings.TrimSpace(s.compactDraft.String())
	s.compactDraft.Reset()
	errMsg = s.preTurnCompactErr
	s.preTurnCompactErr = ""
	alreadyEmitted = s.preTurnCompactEmitted
	s.preTurnCompactEmitted = false
	win = s.knownContextWindow
	s.mu.Unlock()
	return summary, errMsg, alreadyEmitted, win
}

func (s *customStreamState) markCompacted() {
	s.mu.Lock()
	s.compacted = true
	s.peakContextTokens = 0
	s.mu.Unlock()
}

func (s *customStreamState) isPreTurnCompacting() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.preTurnCompacting
}

func (s *customStreamState) seedContextWindow(win int) {
	if win <= 0 {
		return
	}
	s.mu.Lock()
	s.knownContextWindow = win
	s.mu.Unlock()
}

func (s *customStreamState) seedPeakTokens(peak int) {
	if peak <= 0 {
		return
	}
	s.mu.Lock()
	if peak > s.peakContextTokens {
		s.peakContextTokens = peak
	}
	s.mu.Unlock()
}

func (s *customStreamState) peakTokens() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.peakContextTokens
}

func (s *customStreamState) wasCompacted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.compacted
}

func (s *customStreamState) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.textBuf.String()
}

func (s *customStreamState) thinking() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.thinkingBuf.String()
}

func (s *customStreamState) latestConfigOptions() []acpkit.ConfigOption {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.latestCfgOpts) == 0 {
		return nil
	}
	return append([]acpkit.ConfigOption(nil), s.latestCfgOpts...)
}

func (s *customStreamState) markOversizedTool(callID string) {
	if callID == "" {
		return
	}
	s.mu.Lock()
	s.oversizedTools[callID] = true
	s.mu.Unlock()
}

func (s *customStreamState) isOversizedTool(callID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.oversizedTools[callID]
}

func (s *customStreamState) handleSessionUpdate(upd acpkit.RawSessionUpdate) {
	kind := strField(upd, "sessionUpdate", "type")
	switch kind {
	case "agent_thought_chunk":
		if s.isPreTurnCompacting() {
			return
		}
		if txt := extractChunkText(upd); txt != "" {
			s.mu.Lock()
			appendBounded(&s.thinkingBuf, txt)
			s.mu.Unlock()
			s.emit(pluginapi.EngineTurnEvent{Kind: "thinking", Text: txt})
		}
	case "agent_message_chunk":
		if txt := extractChunkText(upd); txt != "" {
			if s.isPreTurnCompacting() {
				s.mu.Lock()
				appendBounded(&s.compactDraft, txt)
				s.mu.Unlock()
				return
			}
			safe := acpruntime.RedactVerificationTokens(txt)
			s.mu.Lock()
			appendBounded(&s.textBuf, safe)
			s.mu.Unlock()
			s.emit(pluginapi.EngineTurnEvent{Kind: "text", Text: safe})
		}
	case "tool_call", "tool_call_update":
		s.handleToolEvent(upd)
	case "plan", "plan_update":
		s.handlePlanUpdate(upd, false)
	case "plan_removed":
		s.handlePlanUpdate(upd, true)
	case "notice":
		if notice, ok := acpkit.ExtractNoticeUpdate(upd); ok {
			msg := strings.TrimSpace(notice.Title)
			if d := strings.TrimSpace(notice.Description); d != "" {
				if msg != "" {
					msg += ": " + d
				} else {
					msg = d
				}
			}
			if msg != "" {
				s.emit(pluginapi.EngineTurnEvent{Kind: "warning", Text: acpruntime.RedactVerificationTokens(msg)})
			}
		}
	case "terminal_update", "terminal_output_chunk":
		if res, ok, err := s.terminal.ConsumeRaw(upd); err == nil && ok && res.Delta != "" {
			cid := res.TerminalID
			if cid == "" {
				cid = "terminal"
			}
			s.emit(pluginapi.EngineTurnEvent{Kind: "tool_output_delta", ToolCallID: cid, ToolName: "bash", ToolOutput: res.Delta})
		}
	case "available_commands_update":
		if s.onCommandsUpdate != nil {
			s.onCommandsUpdate(acpruntime.ParseSlashCommands(upd["availableCommands"]))
		}
	case "current_mode_update":
		if mode := strings.TrimSpace(strField(upd, "currentModeId", "modeId", "mode")); mode != "" {
			s.mu.Lock()
			s.currentMode = mode
			s.latestCfgOpts = acpkit.ApplyModeUpdateToConfigOptions(s.latestCfgOpts, mode)
			s.mu.Unlock()
		}
	case "config_option_update":
		if rawOpts, ok := upd["configOptions"]; ok {
			if b, err := json.Marshal(rawOpts); err == nil {
				if parsed, derr := acpkit.DecodeConfigOptions(b); derr == nil && len(parsed) > 0 {
					s.mu.Lock()
					s.latestCfgOpts = acpkit.MergeConfigOptions(s.latestCfgOpts, parsed)
					s.mu.Unlock()
				}
			}
		}
	case "session_info_update":
		if info, ok := acpkit.ExtractSessionInfoUpdate(upd); ok && info.HasTitle && info.Title != nil {
			if title := strings.TrimSpace(*info.Title); title != "" {
				s.emit(pluginapi.EngineTurnEvent{Kind: "session_title", Text: title})
			}
		}
	case "usage_update":
		if u, ok := acpkit.ExtractUsageUpdate(upd); ok {
			s.mu.Lock()
			if u.Size > 0 {
				s.knownContextWindow = u.Size
			}
			if s.peakContextTokens > 0 && u.Used > 0 && u.Used*2 < s.peakContextTokens {
				s.compacted = true
				s.peakContextTokens = u.Used
			} else if u.Used > s.peakContextTokens {
				s.peakContextTokens = u.Used
			}
			s.mu.Unlock()
			s.emit(acpkit.BuildUsageUpdateEvent(s.run.Request.TurnID, s.run.Request.SessionID, u))
		}
	case "compaction_summary_chunk":
		if txt := extractChunkText(upd); txt != "" {
			s.mu.Lock()
			appendBounded(&s.compactDraft, txt)
			s.mu.Unlock()
		}
	case "compaction_update":
		s.handleCompactionUpdate(upd)
	}
}

func (s *customStreamState) handleToolEvent(upd acpkit.RawSessionUpdate) {
	if s.tracker != nil {
		s.tracker.ApplyRawUpdate(upd)
	}
	if s.subagent != nil && s.subagent.HandleRelayedToolUpdate(s.dialect, upd) {
		return
	}
	norm := acpruntime.NormalizeToolUpdate(upd)
	if norm.ToolCallID == "" {
		return
	}
	s.mu.Lock()
	tc := s.tools[norm.ToolCallID]
	if tc == nil {
		tc = &trackedTool{id: norm.ToolCallID, name: norm.ToolName}
		s.tools[norm.ToolCallID] = tc
	}
	if norm.ToolName != "" && (tc.name == "" || tc.name == "tool") {
		tc.name = norm.ToolName
	}
	toolName := tc.name
	if toolName == "" {
		toolName = "tool"
	}
	rawIn, _ := json.Marshal(norm.RawInput)
	inStr := string(rawIn)
	firstStart := !tc.started
	inputChanged := inStr != "" && inStr != "null" && inStr != "{}" && inStr != tc.lastInput
	if firstStart {
		tc.started = true
	}
	if inputChanged {
		tc.lastInput = inStr
	}
	alreadyDone := tc.done
	isTerminal := norm.Status == "completed" || norm.Status == "failed" || norm.Status == "cancelled"
	if isTerminal {
		tc.done = true
	}
	prevOut := tc.lastOutput
	if norm.RawOutput != "" {
		tc.lastOutput = norm.RawOutput
	}
	s.mu.Unlock()

	if firstStart {
		s.emit(pluginapi.EngineTurnEvent{Kind: "tool_use_start", ToolCallID: norm.ToolCallID, ToolName: toolName, ToolInput: rawIn})
		s.emit(pluginapi.EngineTurnEvent{Kind: "tool_start", ToolCallID: norm.ToolCallID, ToolName: toolName, ToolInput: rawIn})
	} else if inputChanged && !alreadyDone {
		s.emit(pluginapi.EngineTurnEvent{Kind: "tool_start", ToolCallID: norm.ToolCallID, ToolName: toolName, ToolInput: rawIn})
	}
	if !isTerminal && norm.RawOutput != "" && norm.RawOutput != prevOut {
		delta := norm.RawOutput
		if strings.HasPrefix(norm.RawOutput, prevOut) {
			delta = norm.RawOutput[len(prevOut):]
		}
		if delta != "" {
			s.emit(pluginapi.EngineTurnEvent{Kind: "tool_output_delta", ToolCallID: norm.ToolCallID, ToolName: toolName, ToolOutput: delta})
		}
	}
	if isTerminal && !alreadyDone {
		ev := pluginapi.EngineTurnEvent{
			Kind:       "tool_done",
			ToolCallID: norm.ToolCallID,
			ToolName:   toolName,
			ToolOutput: norm.RawOutput,
			IsError:    norm.IsError || norm.Status == "failed" || norm.Status == "cancelled",
		}
		if diff, _ := acpruntime.MergeToolDiffs(norm.Diffs); diff != nil {
			ev.DiffPath = diff.Path
			ev.DiffOld = diff.OldText
			ev.DiffNew = diff.NewText
			ev.PreImageState = diff.PreImageState
		}
		s.emit(ev)
	}
}

func (s *customStreamState) handlePlanUpdate(upd acpkit.RawSessionUpdate, removed bool) {
	var todos []map[string]any
	if !removed {
		if plan, ok := acpkit.ExtractPlanUpdate(upd); ok {
			todos = acpruntime.ConvertPlanEntriesToTodos(plan.Entries)
		}
	}
	s.mu.Lock()
	s.planSeq++
	callID := fmt.Sprintf("acp-plan-%d", s.planSeq)
	s.mu.Unlock()
	rawIn, _ := json.Marshal(map[string]any{"todos": todos})
	s.emit(pluginapi.EngineTurnEvent{Kind: "tool_use_start", ToolCallID: callID, ToolName: "todo_write", ToolInput: rawIn})
	s.emit(pluginapi.EngineTurnEvent{Kind: "tool_start", ToolCallID: callID, ToolName: "todo_write", ToolInput: rawIn})
	s.emit(pluginapi.EngineTurnEvent{Kind: "tool_done", ToolCallID: callID, ToolName: "todo_write"})
}

func (s *customStreamState) handleCompactionUpdate(upd acpkit.RawSessionUpdate) {
	status := strings.ToLower(strings.TrimSpace(strField(upd, "status")))
	summaryText := ""
	if rawSum, ok := upd["summary"].(string); ok {
		summaryText = strings.TrimSpace(rawSum)
	}
	switch status {
	case "failed", "error", "cancelled", "canceled":
		s.mu.Lock()
		s.compactDraft.Reset()
		preTurn := s.preTurnCompacting
		if preTurn {
			s.preTurnCompactErr = "Context compaction failed."
		}
		s.mu.Unlock()
		if !preTurn {
			s.emit(pluginapi.EngineTurnEvent{Kind: "compaction", IsError: true, Text: "Context compaction failed."})
		}
	case "completed", "done":
		s.mu.Lock()
		if summaryText == "" {
			summaryText = strings.TrimSpace(s.compactDraft.String())
		}
		s.compactDraft.Reset()
		s.compacted = true
		s.peakContextTokens = 0
		if s.preTurnCompacting {
			s.preTurnCompactEmitted = true
		}
		s.mu.Unlock()
		s.emit(pluginapi.EngineTurnEvent{Kind: "compaction", Text: summaryText})
	}
}

func (s *customStreamState) handleChildSessionUpdate(childSessionID, label string, upd acpkit.RawSessionUpdate) {
	if s.subagent != nil {
		s.subagent.HandleChildSessionUpdate(childSessionID, label, upd)
	}
}

func (s *customStreamState) handleNotification(method string, params json.RawMessage) {
	if act, ok := s.dialect.ParseChildUpdate(method, params); ok && s.subagent != nil {
		s.subagent.HandleActivity(act)
	}
}

func (s *customStreamState) handlePermission(ctx context.Context, req acpkit.PermissionRequest) acpkit.PermissionOutcome {
	if s.isCancelled() {
		return acpkit.PermissionOutcome{Outcome: "cancelled"}
	}
	ictx, cancel := context.WithCancel(ctx)
	defer cancel()
	if s.interactCtx != nil {
		stop := context.AfterFunc(s.interactCtx, cancel)
		defer stop()
	}
	bctx := s.approvalCtx
	bctx.Dialect = s.dialect
	bctx.Tracker = s.tracker
	bctx.IsUnreadableToolCall = s.isOversizedTool
	bctx.WarningText = func(r acpkit.PermissionRequest) string {
		return acpruntime.RedactVerificationTokens(acpkit.ExtractSecurityWarningText(r))
	}
	out := acpkit.BridgePermission(ictx, s.run, req, bctx)
	if s.isCancelled() {
		return acpkit.PermissionOutcome{Outcome: "cancelled"}
	}
	return out
}

func (s *customStreamState) handleElicitation(ctx context.Context, req acpkit.ElicitationRequest) acpkit.ElicitationResult {
	if s.isCancelled() {
		return acpkit.ElicitationResult{Action: "cancel"}
	}
	ictx, cancel := context.WithCancel(ctx)
	defer cancel()
	if s.interactCtx != nil {
		stop := context.AfterFunc(s.interactCtx, cancel)
		defer stop()
	}
	return acpkit.BridgeElicitation(ictx, s.run, req)
}

func (s *customStreamState) finishAll() {
	s.mu.Lock()
	var open []*trackedTool
	for _, tc := range s.tools {
		if tc != nil && !tc.done {
			tc.done = true
			open = append(open, tc)
		}
	}
	s.mu.Unlock()
	for _, tc := range open {
		s.emit(pluginapi.EngineTurnEvent{Kind: "tool_done", ToolCallID: tc.id, ToolName: tc.name, IsError: s.isCancelled()})
	}
	if s.subagent != nil {
		s.subagent.FinishAll(s.isCancelled(), "")
	}
}

func strField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func extractChunkText(upd acpkit.RawSessionUpdate) string {
	if content, ok := upd["content"].(map[string]any); ok {
		if txt, ok2 := content["text"].(string); ok2 {
			return txt
		}
	}
	if txt, ok := upd["text"].(string); ok {
		return txt
	}
	return ""
}

func appendBounded(b *strings.Builder, chunk string) {
	if chunk == "" || b.Len() >= maxStreamBufBytes {
		return
	}
	rem := maxStreamBufBytes - b.Len()
	if len(chunk) > rem {
		chunk = chunk[:rem]
	}
	b.WriteString(chunk)
}

// normalizePromptUsage 按与 acpkit 一致的口径归整不含缓存的纯输入 Token（防宿主重复计费）。
func normalizePromptUsage(u *acpkit.PromptUsage) (inTok, outTok, cacheR, cacheW int) {
	if u == nil {
		return 0, 0, 0, 0
	}
	inTok = max(0, u.InputTokens)
	outTok = max(0, u.OutputTokens)
	thoughtTok := max(0, u.ThoughtTokens)
	cacheR = max(0, u.CachedReadTokens)
	cacheW = max(0, u.CachedWriteTokens)
	total := max(0, u.TotalTokens)
	cacheSum := cacheR + cacheW
	if cacheSum > 0 && total > 0 && inTok >= cacheSum {
		inclusiveWithThought := thoughtTok > 0 && total == inTok+outTok+thoughtTok
		cacheOutside := !inclusiveWithThought && total >= inTok+outTok+cacheSum
		if !cacheOutside {
			inTok -= cacheSum
		}
	}
	return inTok, outTok, cacheR, cacheW
}
