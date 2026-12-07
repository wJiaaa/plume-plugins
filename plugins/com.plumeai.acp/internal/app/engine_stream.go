// engine_stream.go 实现单回合内的流式事件桥接：
// 思考/正文增量、工具归一化与 Diff 提取、中继子代理聚合、被动标题/压缩检测、审批与表单征询。
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/acp"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const maxStreamBufBytes = pluginapi.MaxPayloadBytes + 4096

type trackedToolCall struct {
	toolName   string
	rawInput   map[string]any
	started    bool
	done       bool
	lastOutput string
}

type turnStreamState struct {
	ctx              context.Context
	interactCtx      context.Context
	cancelCheck      func() bool
	onCommandsUpdate func([]acp.SlashCommand)
	run              pluginsdk.EngineTurnRun
	dialect          antigravity.Dialect
	evalCtx          acp.PermissionEvalContext
	subagent         *antigravity.SubagentTracker

	mu                sync.Mutex
	textBuf           strings.Builder
	thinkingBuf       strings.Builder
	compactDraft      strings.Builder
	tools             map[string]*trackedToolCall
	planSeq           int
	currentMode       string
	peakContextTokens int
	compacted         bool
	poisoned          bool
	fatalNoticeErr    string
	verificationReq   bool
	verificationURL   string
}

func newTurnStreamState(ctx context.Context, run pluginsdk.EngineTurnRun, dialect antigravity.Dialect, evalCtx acp.PermissionEvalContext) *turnStreamState {
	st := &turnStreamState{
		ctx:         ctx,
		interactCtx: ctx,
		run:         run,
		dialect:     dialect,
		evalCtx:     evalCtx,
		tools:       make(map[string]*trackedToolCall),
	}
	st.subagent = antigravity.NewSubagentTracker(antigravity.DefaultSubagentCoalesce, antigravity.SubagentEmitter{
		OnStart: func(toolCallID, toolName string, toolInput map[string]any) {
			rawIn, _ := json.Marshal(toolInput)
			st.emit(pluginapi.EngineTurnEvent{Kind: "tool_use_start", ToolCallID: toolCallID, ToolName: toolName})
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

func (s *turnStreamState) emit(ev pluginapi.EngineTurnEvent) {
	if s.run.Host == nil {
		return
	}
	safeEv := sanitizeTurnEvent(ev)
	if err := s.run.Emit(s.ctx, safeEv); err != nil && !errors.Is(err, context.Canceled) {
		_, _ = fmt.Fprintf(os.Stderr, "[%s] engine.turn_event(%s) emit failed: %v\n", PluginID, safeEv.Kind, err)
	}
}

func (s *turnStreamState) seedPeakTokens(peak int) {
	if peak <= 0 {
		return
	}
	s.mu.Lock()
	if peak > s.peakContextTokens {
		s.peakContextTokens = peak
	}
	s.mu.Unlock()
}

func (s *turnStreamState) wasCompacted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.compacted
}

func (s *turnStreamState) finishAll() { s.subagent.FinishAll() }
func (s *turnStreamState) dispose()   { s.subagent.Dispose() }

func (s *turnStreamState) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.textBuf.String()
}

func (s *turnStreamState) thinking() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.thinkingBuf.String()
}

func (s *turnStreamState) peakTokens() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.peakContextTokens
}

func (s *turnStreamState) fatalError() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fatalNoticeErr
}

func (s *turnStreamState) clearFatalError() {
	s.mu.Lock()
	s.fatalNoticeErr = ""
	s.verificationReq = false
	s.mu.Unlock()
}

func (s *turnStreamState) isPoisoned(err error) bool {
	s.mu.Lock()
	p := s.poisoned
	s.mu.Unlock()
	if p {
		return true
	}
	return err != nil && antigravity.IsSessionPoisoned(err.Error())
}

func (s *turnStreamState) pendingReinject(wasPending, consumed bool) bool {
	s.mu.Lock()
	c := s.compacted
	s.mu.Unlock()
	if c {
		return true
	}
	if consumed {
		return false
	}
	return wasPending
}

func (s *turnStreamState) verificationChallenge(err error) (string, bool) {
	s.mu.Lock()
	req := s.verificationReq
	url := s.verificationURL
	s.mu.Unlock()
	if err != nil {
		if u := antigravity.ExtractVerifiedGoogleChallengeURL(err); u != "" {
			return u, true
		}
		if notice := antigravity.ParseRPCErrorNotice(err.Error()); notice != nil && notice.IsVerificationRequired {
			if url == "" {
				url = notice.VerificationURL
			}
			return url, true
		}
	}
	return url, req
}

func (s *turnStreamState) handleNotification(method string, params json.RawMessage) {
	if method != "antigravity/session/child_update" {
		return
	}
	var payload map[string]any
	if len(params) == 0 || json.Unmarshal(params, &payload) != nil {
		return
	}
	s.subagent.HandleChildUpdate(payload)
}

func (s *turnStreamState) handleSessionUpdate(upd acp.RawSessionUpdate) {
	kind := strField(upd, "sessionUpdate", "type")
	switch kind {
	case "agent_thought_chunk":
		if txt := extractChunkText(upd); txt != "" {
			s.mu.Lock()
			appendBounded(&s.thinkingBuf, txt)
			s.mu.Unlock()
			s.emit(pluginapi.EngineTurnEvent{Kind: "thinking", Text: txt})
		}
	case "agent_message_chunk":
		s.handleMessageChunk(extractChunkText(upd))
	case "tool_call", "tool_call_update":
		s.handleToolEvent(upd)
	case "plan", "plan_update":
		s.handlePlanUpdate(upd, false)
	case "plan_removed":
		s.handlePlanUpdate(upd, true)
	case "available_commands_update":
		if s.onCommandsUpdate != nil {
			s.onCommandsUpdate(antigravity.FilterSlashCommands(antigravity.ParseSlashCommands(upd["availableCommands"])))
		}
	case "current_mode_update":
		if mode := strings.TrimSpace(strField(upd, "currentModeId", "modeId", "mode")); mode != "" {
			s.mu.Lock()
			s.currentMode = mode
			s.mu.Unlock()
		}
	case "config_option_update":
		// 服务端广播配置变更（如自动切档），当前无需回发宿主，避免被误报未知更新。
	case "session_info_update":
		if rawTitle := strings.TrimSpace(strField(upd, "title")); rawTitle != "" {
			if title := antigravity.CleanSessionTitle(rawTitle); title != "" {
				s.emit(pluginapi.EngineTurnEvent{Kind: "session_title", Text: title})
			}
		}
	case "usage_update":
		s.handleUsageUpdate(upd)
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

func (s *turnStreamState) handleMessageChunk(txt string) {
	if txt == "" {
		return
	}
	if retry := antigravity.ParseRetryNotice(txt); retry != nil {
		s.emit(pluginapi.EngineTurnEvent{
			Kind:         "retry",
			Text:         retry.Message,
			Attempt:      retry.Attempt,
			RetryAfterMs: retry.RetryAfterMs,
		})
		return
	}
	if notice := antigravity.ParseErrorOrQuotaNotice(txt); notice != nil {
		s.mu.Lock()
		if notice.PoisonSession {
			s.poisoned = true
		}
		if notice.FatalTurnError && notice.Message != "" {
			s.fatalNoticeErr = notice.Message
		}
		if notice.IsVerificationRequired {
			s.verificationReq = true
			if notice.VerificationURL != "" {
				s.verificationURL = notice.VerificationURL
			}
		}
		s.mu.Unlock()
		safe := antigravity.RedactVerificationTokens(txt)
		s.mu.Lock()
		appendBounded(&s.textBuf, safe)
		s.mu.Unlock()
		s.emit(pluginapi.EngineTurnEvent{Kind: "text", Text: safe})
		return
	}
	s.mu.Lock()
	appendBounded(&s.textBuf, txt)
	s.mu.Unlock()
	s.emit(pluginapi.EngineTurnEvent{Kind: "text", Text: txt})
}

func (s *turnStreamState) handleToolEvent(upd acp.RawSessionUpdate) {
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
			ToolOutput: norm.RawOutput,
			IsError:    norm.IsError,
		}
		if norm.Diff != nil {
			ev.DiffPath = norm.Diff.Path
			ev.DiffOld = norm.Diff.OldText
			ev.DiffNew = norm.Diff.NewText
		}
		s.emit(ev)
	}
}

func (s *turnStreamState) handleUsageUpdate(upd acp.RawSessionUpdate) {
	if antigravity.IsStaleCompactionUsage(upd) {
		return
	}
	used := intField(upd, "used", "usedTokens")
	size := intField(upd, "size", "windowTokens")
	if used <= 0 && size <= 0 {
		return
	}
	s.mu.Lock()
	if s.peakContextTokens > 0 && used > 0 && used*2 < s.peakContextTokens {
		s.compacted = true
		s.peakContextTokens = used
	} else if used > s.peakContextTokens {
		s.peakContextTokens = used
	}
	s.mu.Unlock()
	s.emit(pluginapi.EngineTurnEvent{
		Kind:         "context_estimate",
		UsedTokens:   used,
		WindowTokens: size,
	})
}
