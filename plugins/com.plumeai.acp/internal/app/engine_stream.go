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
	noticeBuf         strings.Builder
	tools             map[string]*trackedToolCall
	planSeq           int
	currentMode       string
	peakContextTokens int
	lastUsedTokens    int
	compacted         bool
	poisoned          bool
	fatalNoticeErr    string
	verificationReq   bool
	verificationURL   string
	verNoticeOffset   int
	hasVerOffset      bool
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

func (s *turnStreamState) finishAll() {
	s.flushNoticeBuffer()
	s.subagent.FinishAll()
}
func (s *turnStreamState) dispose() { s.subagent.Dispose() }

// insertSteerBoundary 在原 prompt 让出并晋升并发引导 prompt 时插入可见段落分隔，防止两段正文黏连。
func (s *turnStreamState) insertSteerBoundary() {
	s.mu.Lock()
	needSep := s.textBuf.Len() > 0 && !strings.HasSuffix(s.textBuf.String(), "\n")
	if needSep {
		appendBounded(&s.textBuf, "\n\n")
	}
	s.mu.Unlock()
	if needSep {
		s.emit(pluginapi.EngineTurnEvent{Kind: "text", Text: "\n\n"})
	}
}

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

func (s *turnStreamState) latestUsedTokens() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastUsedTokens
}

func (s *turnStreamState) fatalError() string {
	s.flushNoticeBuffer()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fatalNoticeErr
}

func (s *turnStreamState) clearFatalError() {
	s.flushNoticeBuffer()
	s.mu.Lock()
	s.fatalNoticeErr = ""
	s.verificationReq = false
	s.verificationURL = ""
	if s.hasVerOffset && s.verNoticeOffset >= 0 && s.verNoticeOffset <= s.textBuf.Len() {
		kept := s.textBuf.String()[:s.verNoticeOffset]
		s.textBuf.Reset()
		s.textBuf.WriteString(kept)
	}
	s.hasVerOffset = false
	s.verNoticeOffset = 0
	s.mu.Unlock()
}

func (s *turnStreamState) isPoisoned(err error) bool {
	s.flushNoticeBuffer()
	s.mu.Lock()
	p := s.poisoned
	s.mu.Unlock()
	if p {
		return true
	}
	return err != nil && (antigravity.IsSessionPoisoned(err.Error()) || antigravity.IsSessionLostError(err.Error()))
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
	s.flushNoticeBuffer()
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

func (s *turnStreamState) handleChildObserverEvent(payload map[string]any) {
	s.subagent.HandleChildUpdate(payload)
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
	s.mu.Lock()
	buffering := s.noticeBuf.Len() > 0
	if !buffering && !antigravity.MayStartNoticeChunk(txt) {
		appendBounded(&s.textBuf, txt)
		s.mu.Unlock()
		s.emit(pluginapi.EngineTurnEvent{Kind: "text", Text: txt})
		return
	}
	s.noticeBuf.WriteString(txt)
	shouldFlush := strings.Contains(txt, "\n") || s.noticeBuf.Len() >= antigravity.MaxNoticeBufferBytes
	var flushed string
	if shouldFlush {
		flushed = s.noticeBuf.String()
		s.noticeBuf.Reset()
	}
	s.mu.Unlock()
	if shouldFlush {
		s.dispatchNoticeOrText(flushed)
	}
}

func (s *turnStreamState) flushNoticeBuffer() {
	s.mu.Lock()
	if s.noticeBuf.Len() == 0 {
		s.mu.Unlock()
		return
	}
	flushed := s.noticeBuf.String()
	s.noticeBuf.Reset()
	s.mu.Unlock()
	s.dispatchNoticeOrText(flushed)
}

func (s *turnStreamState) dispatchNoticeOrText(txt string) {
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
		safe := antigravity.RedactVerificationTokens(txt)
		s.mu.Lock()
		if notice.PoisonSession || antigravity.IsSessionLostError(txt) {
			s.poisoned = true
		}
		if notice.FatalTurnError && notice.Message != "" {
			s.fatalNoticeErr = notice.Message
		}
		if notice.IsVerificationRequired {
			if !s.hasVerOffset {
				s.verNoticeOffset = s.textBuf.Len()
				s.hasVerOffset = true
			}
			s.verificationReq = true
			if notice.VerificationURL != "" {
				s.verificationURL = notice.VerificationURL
			}
		}
		appendBounded(&s.textBuf, safe)
		s.mu.Unlock()
		s.emit(pluginapi.EngineTurnEvent{Kind: "text", Text: safe})
		return
	}
	safe := antigravity.RedactVerificationTokens(txt)
	s.mu.Lock()
	appendBounded(&s.textBuf, safe)
	s.mu.Unlock()
	s.emit(pluginapi.EngineTurnEvent{Kind: "text", Text: safe})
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
	if used > 0 {
		s.lastUsedTokens = used
	}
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
