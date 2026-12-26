// engine_stream.go 实现单回合内的纯协议流式事件桥接：
// 思考/正文增量、acpkit v2 计划/通知/终端流/会话元信息解码与方言扩展钩子路由。
package acpruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const maxStreamBufBytes = pluginapi.MaxPayloadBytes + 4096

type turnStreamState struct {
	pluginID         string
	ctx              context.Context
	interactCtx      context.Context
	nativeSessionID  string
	profileKey       string
	pool             *acpkit.SharedServerPool
	cancelCheck      func() bool
	onCommandsUpdate func([]acpkit.SlashCommand)
	run              pluginsdk.EngineTurnRun
	engine           EngineSpec
	hooks            EngineHooks
	approvalCtx      acpkit.ApprovalBridgeContext
	codec            acpkit.WireCodec
	tracker          *acpkit.ToolCallTracker
	terminal         *acpkit.TerminalStreamDecoder
	subagent         *acpkit.SubagentTranslator

	mu                     sync.Mutex
	textBuf                strings.Builder
	thinkingBuf            strings.Builder
	compactDraft           strings.Builder
	noticeBuf              strings.Builder
	tools                  map[string]*trackedToolCall
	oversizedToolCalls     map[string]bool
	latestCfgOpts          []acpkit.ConfigOption
	planSeq                int
	currentMode            string
	lastSessionTitle       string
	knownContextWindow     int
	peakContextTokens      int
	sawUsageAfterText      bool
	compacted              bool
	preTurnCompacting      bool
	preTurnCompactEmitted  bool
	preTurnCompactErr      string
	poisoned               bool
	fatalNoticeErr         string
	verificationReq        bool
	verificationURL        string
	verNoticeOffset        int
	hasVerOffset           bool
	replaying              bool
	sawLiveProgress        bool
	pendingPermissions     int
	pendingElicitations    int
	interactionInterrupted bool
	onLiveActivity         func()
	bgGuard                *BackgroundTaskGuard
}

func newTurnStreamState(
	pluginID string,
	ctx context.Context,
	run pluginsdk.EngineTurnRun,
	engine EngineSpec,
	hooks EngineHooks,
	approvalCtx acpkit.ApprovalBridgeContext,
) *turnStreamState {
	v1Codec := acpkit.NewWireCodecForVersion(acpkit.ProtocolVersionV1)
	st := &turnStreamState{
		pluginID:           pluginID,
		ctx:                ctx,
		interactCtx:        ctx,
		run:                run,
		engine:             engine,
		hooks:              hooks,
		approvalCtx:        approvalCtx,
		codec:              v1Codec,
		tracker:            acpkit.NewToolCallTrackerForCodec(v1Codec),
		terminal:           acpkit.NewTerminalStreamDecoder(),
		tools:              make(map[string]*trackedToolCall),
		oversizedToolCalls: make(map[string]bool),
	}
	st.subagent = acpkit.NewSubagentTranslator(engine.ID, acpkit.DefaultSubagentCoalesce, acpkit.SubagentEmitter{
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

func (s *turnStreamState) setCodec(codec acpkit.WireCodec) {
	s.mu.Lock()
	s.codec = codec
	s.mu.Unlock()
	if s.tracker != nil {
		s.tracker.SetCodec(codec)
	}
}

func (s *turnStreamState) setOnLiveActivity(fn func()) {
	s.mu.Lock()
	s.onLiveActivity = fn
	s.mu.Unlock()
}

func (s *turnStreamState) setBackgroundGuard(g *BackgroundTaskGuard) {
	s.mu.Lock()
	s.bgGuard = g
	s.mu.Unlock()
}

func (s *turnStreamState) backgroundGuard() *BackgroundTaskGuard {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bgGuard
}

func (s *turnStreamState) setReplaying(v bool) {
	s.mu.Lock()
	s.replaying = v
	s.mu.Unlock()
}

func (s *turnStreamState) isReplaying() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.replaying
}

func (s *turnStreamState) touchActivity() {
	s.mu.Lock()
	replaying := s.replaying
	if !replaying {
		s.sawLiveProgress = true
	}
	fn := s.onLiveActivity
	s.mu.Unlock()
	if !replaying && fn != nil {
		fn()
	}
}

func (s *turnStreamState) hasLiveProgress() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sawLiveProgress
}

func (s *turnStreamState) markInteractionInterrupted() {
	s.mu.Lock()
	s.interactionInterrupted = true
	s.mu.Unlock()
}

func (s *turnStreamState) hasPendingOrInterruptedInteraction() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pendingPermissions > 0 || s.pendingElicitations > 0 || s.interactionInterrupted
}

func (s *turnStreamState) activeForegroundToolCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, tc := range s.tools {
		if tc != nil && !tc.done {
			n++
		}
	}
	return n
}

func (s *turnStreamState) pendingInteractionCounts() (perms, elicits int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pendingPermissions, s.pendingElicitations
}

func (s *turnStreamState) hasFatalOrVerification() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fatalNoticeErr != "" || s.verificationReq || s.poisoned
}

func (s *turnStreamState) latestModeID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.currentMode
}

func (s *turnStreamState) setNativeAutoActive(active bool) {
	s.mu.Lock()
	s.approvalCtx.NativeAutoActive = active
	if active {
		s.approvalCtx.Enforcement = pluginsdk.EnforcementNativeAutoEscalated
	}
	s.mu.Unlock()
}

func (s *turnStreamState) setMCPBridge(bridge *acpkit.MCPBridgeRouter) {
	s.mu.Lock()
	s.approvalCtx.MCPBridge = bridge
	s.mu.Unlock()
}

func (s *turnStreamState) snapshotApprovalCtx() acpkit.ApprovalBridgeContext {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.approvalCtx
}

func (s *turnStreamState) markOversizedToolCall(toolCallID string) {
	if id := strings.TrimSpace(toolCallID); id != "" {
		s.mu.Lock()
		s.oversizedToolCalls[id] = true
		s.mu.Unlock()
	}
}

func (s *turnStreamState) isOversizedToolCall(toolCallID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.oversizedToolCalls[strings.TrimSpace(toolCallID)]
}

func (s *turnStreamState) latestConfigOptions() []acpkit.ConfigOption {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.latestCfgOpts) == 0 {
		return nil
	}
	return append([]acpkit.ConfigOption(nil), s.latestCfgOpts...)
}

func (s *turnStreamState) seedContextWindow(window int) {
	if window <= 0 {
		return
	}
	s.mu.Lock()
	s.knownContextWindow = window
	s.mu.Unlock()
}

func (s *turnStreamState) emit(ev pluginapi.EngineTurnEvent) {
	if s.run.Host == nil {
		return
	}
	safeEv := SanitizeTurnEvent(ev)
	if err := s.run.Emit(s.ctx, safeEv); err != nil && !errors.Is(err, context.Canceled) {
		_, _ = fmt.Fprintf(os.Stderr, "[%s] engine.turn_event(%s) emit failed: %v\n", s.pluginID, safeEv.Kind, err)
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
	s.subagent.FinishAll(false, "")
}

func (s *turnStreamState) dispose() {
	s.subagent.Dispose()
	s.terminal.Reset()
}

func (s *turnStreamState) insertSteerBoundary() {
	s.mu.Lock()
	needSep := s.textBuf.Len() > 0 && !strings.HasSuffix(s.textBuf.String(), "\n")
	if needSep {
		appendBounded(&s.textBuf, "\n\n")
	}
	s.sawUsageAfterText = false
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
	if err == nil || IsModelRejectedErr(err) {
		return false
	}
	return IsSessionPoisoned(err.Error()) || IsSessionLostError(err.Error())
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
		if s.hooks.ExtractVerificationURL != nil {
			if u := s.hooks.ExtractVerificationURL(err); u != "" {
				return u, true
			}
		}
		if notice := ParseRPCErrorNotice(err.Error(), s.hooks.ExtractVerificationURL); notice != nil && notice.IsVerificationRequired {
			if url == "" {
				url = notice.VerificationURL
			}
			return url, true
		}
	}
	return url, req
}

func (s *turnStreamState) handleChildSessionUpdate(childSessionID, label string, upd acpkit.RawSessionUpdate) {
	if s.hooks.TransformChildSessionUpdate != nil {
		upd = s.hooks.TransformChildSessionUpdate(childSessionID, label, upd)
	}
	s.touchActivity()
	s.subagent.HandleChildSessionUpdate(childSessionID, label, upd)
}

func (s *turnStreamState) handleNotification(method string, params json.RawMessage) {
	if s.nativeSessionID != "" {
		var payload map[string]any
		if len(params) == 0 || json.Unmarshal(params, &payload) != nil {
			return
		}
		owner := strings.TrimSpace(strField(payload, "rootSessionId", "parentSessionId", "sessionId"))
		if owner != "" && owner != s.nativeSessionID {
			return
		}
		if owner == "" && s.engine.RequireNotificationOwner {
			return
		}
	}
	if s.hooks.ExtractChildSessionRegistration != nil {
		if childID, title, isReplay, ok := s.hooks.ExtractChildSessionRegistration(method, params); ok {
			if isReplay {
				return
			}
			if s.pool != nil && s.profileKey != "" && s.nativeSessionID != "" && childID != "" {
				s.pool.RegisterChildSession(s.profileKey, s.nativeSessionID, childID, title)
			}
		}
	}
	if s.engine.Dialect != nil {
		if act, ok := s.engine.Dialect.ParseChildUpdate(method, params); ok {
			s.touchActivity()
			s.subagent.HandleActivity(act)
		}
	}
}

func (s *turnStreamState) beginPreTurnCompact() {
	s.mu.Lock()
	s.preTurnCompacting = true
	s.preTurnCompactEmitted = false
	s.preTurnCompactErr = ""
	s.compactDraft.Reset()
	s.mu.Unlock()
}

func (s *turnStreamState) endPreTurnCompact() (summary, errMsg string, alreadyEmitted bool, winTokens int) {
	s.mu.Lock()
	s.preTurnCompacting = false
	summary = strings.TrimSpace(s.compactDraft.String())
	s.compactDraft.Reset()
	errMsg = s.preTurnCompactErr
	s.preTurnCompactErr = ""
	alreadyEmitted = s.preTurnCompactEmitted
	s.preTurnCompactEmitted = false
	winTokens = s.knownContextWindow
	s.mu.Unlock()
	return summary, errMsg, alreadyEmitted, winTokens
}

func (s *turnStreamState) markCompacted() {
	s.mu.Lock()
	s.compacted = true
	s.peakContextTokens = 0
	s.mu.Unlock()
}

func (s *turnStreamState) isPreTurnCompacting() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.preTurnCompacting
}

func (s *turnStreamState) handleSessionUpdate(upd acpkit.RawSessionUpdate) {
	kind := strField(upd, "sessionUpdate", "type")
	switch kind {
	case "agent_thought_chunk":
		if s.isPreTurnCompacting() {
			return
		}
		if txt := extractChunkText(upd); txt != "" {
			s.touchActivity()
			s.mu.Lock()
			appendBounded(&s.thinkingBuf, txt)
			s.mu.Unlock()
			s.emit(pluginapi.EngineTurnEvent{Kind: "thinking", Text: txt})
		}
	case "agent_message_chunk":
		if txt := extractChunkText(upd); txt != "" {
			s.touchActivity()
			if s.isPreTurnCompacting() {
				s.mu.Lock()
				appendBounded(&s.compactDraft, txt)
				s.mu.Unlock()
				return
			}
			s.handleMessageChunk(txt)
		}
	case "tool_call", "tool_call_update":
		s.touchActivity()
		s.mu.Lock()
		s.sawUsageAfterText = false
		s.mu.Unlock()
		s.handleToolEvent(upd)
	case "plan", "plan_update":
		s.touchActivity()
		s.handlePlanUpdate(upd, false)
	case "plan_removed":
		s.touchActivity()
		s.handlePlanUpdate(upd, true)
	case "notice":
		s.touchActivity()
		if notice, ok := acpkit.ExtractNoticeUpdate(upd); ok {
			text := strings.TrimSpace(notice.Title)
			if desc := strings.TrimSpace(notice.Description); desc != "" {
				if text != "" {
					text += ": " + desc
				} else {
					text = desc
				}
			}
			if text != "" {
				s.emit(pluginapi.EngineTurnEvent{
					Kind: "warning",
					Text: RedactVerificationTokens(text),
				})
			}
		}
	case "terminal_update", "terminal_output_chunk":
		s.touchActivity()
		if res, ok, err := s.terminal.ConsumeRaw(upd); err == nil && ok && res.Delta != "" {
			callID := res.TerminalID
			if callID == "" {
				callID = "terminal"
			}
			s.emit(pluginapi.EngineTurnEvent{
				Kind:       "tool_output_delta",
				ToolCallID: callID,
				ToolName:   "bash",
				ToolOutput: res.Delta,
			})
		}
	case "available_commands_update":
		if s.onCommandsUpdate != nil {
			parsed := ParseSlashCommands(upd["availableCommands"])
			if s.engine.Dialect != nil {
				parsed = s.engine.Dialect.FilterSlashCommands(parsed)
			}
			s.onCommandsUpdate(parsed)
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
		s.handleSessionInfoUpdate(upd)
	case "usage_update":
		s.touchActivity()
		s.handleUsageUpdate(upd)
	case "compaction_summary_chunk":
		if txt := extractChunkText(upd); txt != "" {
			s.touchActivity()
			s.mu.Lock()
			appendBounded(&s.compactDraft, txt)
			s.mu.Unlock()
		}
	case "compaction_update":
		s.touchActivity()
		s.handleCompactionUpdate(upd)
	}
}

func (s *turnStreamState) handleSessionInfoUpdate(upd acpkit.RawSessionUpdate) {
	info, ok := acpkit.ExtractSessionInfoUpdate(upd)
	if !ok {
		return
	}
	if info.HasTitle {
		if info.Title == nil {
			s.mu.Lock()
			s.lastSessionTitle = ""
			s.mu.Unlock()
		} else if title := CleanSessionTitle(*info.Title); title != "" {
			s.mu.Lock()
			s.lastSessionTitle = title
			s.mu.Unlock()
			s.emit(pluginapi.EngineTurnEvent{Kind: "session_title", Text: title})
		}
	}

	if s.hooks.HandleSessionInfoMeta != nil && len(info.Meta) > 0 {
		s.mu.Lock()
		knownWindow := s.knownContextWindow
		s.mu.Unlock()
		metaRes := s.hooks.HandleSessionInfoMeta(info.Meta, knownWindow)
		if metaRes.RetryMessage != "" {
			s.emit(pluginapi.EngineTurnEvent{
				Kind:    "retry",
				Text:    RedactVerificationTokens(metaRes.RetryMessage),
				Attempt: metaRes.RetryAttempt,
			})
		}
		if metaRes.HasCompaction {
			statusLower := strings.ToLower(metaRes.CompactionStatus)
			if statusLower == "failed" || statusLower == "error" {
				s.emit(pluginapi.EngineTurnEvent{Kind: "compaction", IsError: true, Text: metaRes.CompactionSummary})
			} else if statusLower == "completed" || statusLower == "done" || metaRes.CompactionSummary != "" {
				s.mu.Lock()
				s.compacted = true
				s.peakContextTokens = 0
				s.mu.Unlock()
				s.emit(pluginapi.EngineTurnEvent{Kind: "compaction", Text: metaRes.CompactionSummary})
			}
		}
		if metaRes.HasContextEst && metaRes.ContextWindow > 0 {
			s.mu.Lock()
			if metaRes.ContextUsed > s.peakContextTokens {
				s.peakContextTokens = metaRes.ContextUsed
			}
			s.mu.Unlock()
			s.emit(pluginapi.EngineTurnEvent{
				Kind:         "context_estimate",
				UsedTokens:   metaRes.ContextUsed,
				WindowTokens: metaRes.ContextWindow,
			})
		}
	}
}

func (s *turnStreamState) handleMessageChunk(txt string) {
	if txt == "" {
		return
	}
	s.mu.Lock()
	if s.sawUsageAfterText && s.engine.InsertParagraphBreakAfterUsage {
		s.sawUsageAfterText = false
		if s.textBuf.Len() > 0 && !strings.HasSuffix(s.textBuf.String(), "\n\n") && !strings.HasPrefix(txt, "\n") {
			sep := "\n\n"
			if strings.HasSuffix(s.textBuf.String(), "\n") {
				sep = "\n"
			}
			appendBounded(&s.textBuf, sep)
			s.mu.Unlock()
			s.emit(pluginapi.EngineTurnEvent{Kind: "text", Text: sep})
			s.mu.Lock()
		}
	}
	buffering := s.noticeBuf.Len() > 0
	if !buffering && !MayStartNoticeChunk(txt) {
		appendBounded(&s.textBuf, txt)
		s.mu.Unlock()
		s.emit(pluginapi.EngineTurnEvent{Kind: "text", Text: txt})
		return
	}
	s.noticeBuf.WriteString(txt)
	shouldFlush := strings.Contains(txt, "\n") || s.noticeBuf.Len() >= MaxNoticeBufferBytes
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
	if retry := ParseRetryNotice(txt); retry != nil {
		s.emit(pluginapi.EngineTurnEvent{
			Kind:         "retry",
			Text:         retry.Message,
			Attempt:      retry.Attempt,
			RetryAfterMs: retry.RetryAfterMs,
		})
		return
	}
	if notice := ParseErrorOrQuotaNotice(txt, s.hooks.ExtractVerificationURL); notice != nil {
		safe := RedactVerificationTokens(txt)
		s.mu.Lock()
		if notice.PoisonSession || IsSessionLostError(txt) {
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
	safe := RedactVerificationTokens(txt)
	s.mu.Lock()
	appendBounded(&s.textBuf, safe)
	s.mu.Unlock()
	s.emit(pluginapi.EngineTurnEvent{Kind: "text", Text: safe})
}

func (s *turnStreamState) handleUsageUpdate(upd acpkit.RawSessionUpdate) {
	if IsStaleCompactionUsage(upd) {
		return
	}
	used := intField(upd, "used", "usedTokens")
	size := intField(upd, "size", "windowTokens")
	if used <= 0 && size <= 0 {
		return
	}
	s.mu.Lock()
	if size > 0 {
		s.knownContextWindow = size
	}
	if s.textBuf.Len() > 0 && s.engine.InsertParagraphBreakAfterUsage {
		s.sawUsageAfterText = true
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
