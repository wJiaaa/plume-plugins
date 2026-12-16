// engine_recovery.go 实现回合内传输断连自动续连原会话、SSE 静默看门狗恢复闭环、
// 强制复用原 NativeSessionID 的共享重连原语以及手动「继续」空文本核查续跑指令补全。
package acpruntime

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

// InterruptedContinuePrompt 是回合中途断连自动续连与手动点击「继续」时发往原会话的核查续跑指令。
// 文案明确要求模型先核查可能已执行的状态变更操作，避免重复写文件或重复执行命令。
const InterruptedContinuePrompt = "Continue where you left off. Your previous turn was interrupted before completing, so a command, file edit, or other state-changing action it started may already have finished or may still be running. Before repeating any state-changing action, inspect the current state to confirm it has not already taken effect; do not duplicate completed file edits, commands, or paragraphs, and carry on cleanly from where you left off."

var defaultDisconnectBackoffs = []time.Duration{
	1 * time.Second,
	3 * time.Second,
	5 * time.Second,
}

func resolveEffectiveTurnUserText(req pluginapi.EngineTurnRequest) string {
	if req.Continue && strings.TrimSpace(req.Text) == "" && len(req.Attachments) == 0 {
		return InterruptedContinuePrompt
	}
	return req.Text
}

func disconnectBackoffDuration(custom []time.Duration, attempt int) time.Duration {
	delays := custom
	if len(delays) == 0 {
		delays = defaultDisconnectBackoffs
	}
	idx := attempt - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(delays) {
		idx = len(delays) - 1
	}
	return delays[idx]
}

func supportsNativeSessionRecovery(conn *acpkit.Connection) bool {
	if conn == nil {
		return false
	}
	initRes := conn.InitResult()
	if initRes == nil {
		return false
	}
	// 自动重连严格要求对端已显式宣告 session/resume 或 session/load，避免对不支持恢复的旧版 v1 引擎盲目重启探测。
	return initRes.Capabilities.Session.Resume || initRes.Capabilities.Session.Load
}

func isUnexpectedDisconnectCloseReason(reason string) bool {
	switch strings.TrimSpace(reason) {
	case "process_exit", "stdout_error", "stdout_eof", "partial_write_failed":
		return true
	default:
		return false
	}
}

func isIntentionalOrFatalCloseReason(reason string) bool {
	switch strings.TrimSpace(reason) {
	case acpkit.CloseReasonCancelWriteTimeout,
		acpkit.CloseReasonCancelGraceTimeout,
		acpkit.CloseReasonPromptWriteTimeout,
		acpkit.CloseReasonSSEStallRecovery,
		acpkit.CloseReasonDisconnectRecovery,
		"stdin_write_timeout",
		"disposed",
		"line_too_large",
		"idle_timeout":
		return true
	default:
		return false
	}
}

// isTransportDisconnectError 判断本轮 promptErr 是否属于意外的底层进程退出或 stdio 管道断连。
// 严格排除用户主动取消、认证/配额/模型/目录/中毒错误、以及普通 JSON-RPC 业务报错。
func isTransportDisconnectError(
	err error,
	conn *acpkit.Connection,
	dialect acpkit.Dialect,
	isFatalAuth func(error) bool,
	stream *turnStreamState,
) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if IsModelRejectedErr(err) || acpkit.IsDirectoryNotTrustedError(err) {
		return false
	}
	if isFatalAuth != nil && isFatalAuth(err) {
		return false
	}
	if stream != nil {
		// 因为末尾未换行的配额/致命/验证通知可能仍滞留在 noticeBuf，所以判定前必须先冲刷缓冲区。
		stream.flushNoticeBuffer()
		if stream.hasFatalOrVerification() || stream.isPoisoned(err) {
			return false
		}
	}
	cat := acpkit.ClassifyErrorWithDialect(err, 0, dialect)
	if cat == acpkit.ErrCatAuthRequired || cat == acpkit.ErrCatCancelled || cat == acpkit.ErrCatSessionInvalid {
		return false
	}

	if conn != nil {
		if info, closed := conn.CloseInfo(); closed {
			if isIntentionalOrFatalCloseReason(info.Reason) {
				return false
			}
			if isUnexpectedDisconnectCloseReason(info.Reason) {
				return true
			}
		}
	}

	var rpcErr *acpkit.RPCError
	if errors.As(err, &rpcErr) {
		return false
	}
	if errors.Is(err, acpkit.ErrTurnDisconnected) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, io.ErrClosedPipe) ||
		errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ECONNRESET) {
		return true
	}

	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "canceled") || strings.Contains(lower, "cancelled") {
		return false
	}
	for _, needle := range []string{
		"acp json-rpc transport is closed",
		"stdout closed",
		"stdout read error",
		"broken pipe",
		"connection reset by peer",
		"exited (code=",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func shouldResendCurrentBlocksAfterDisconnect(err error, conn *acpkit.Connection, stream *turnStreamState) bool {
	if stream != nil && stream.hasLiveProgress() {
		return false
	}
	if acpkit.IsRequestWriteError(err) {
		return true
	}
	if conn == nil {
		return false
	}
	info, closed := conn.CloseInfo()
	return closed && info.Reason == "partial_write_failed"
}

func (p *Plugin) canRetrySetupDisconnect(
	ctx context.Context,
	rec *activeTurnRecord,
	settings NormalizedSettings,
	profileKey, turnID string,
	err error,
	conn *acpkit.Connection,
	stream *turnStreamState,
) bool {
	if err == nil || !settings.DisconnectRecoveryEnabled || settings.DisconnectMaxRetries <= 0 {
		return false
	}
	if rec.wasCancelled() || ctx.Err() != nil {
		return false
	}
	if p.otherActiveTurnsOnProfile(profileKey, turnID) > 0 {
		return false
	}
	if isTransportDisconnectError(err, conn, p.cfg.Engine.Dialect, p.cfg.Hooks.IsFatalAuthError, stream) {
		return true
	}
	return conn != nil && conn.IsClosed() && isTransportDisconnectError(acpkit.ErrTurnDisconnected, conn, p.cfg.Engine.Dialect, p.cfg.Hooks.IsFatalAuthError, stream)
}

type reconnectNativeSessionParams struct {
	OuterCtx         context.Context
	TurnCtx          context.Context
	Run              pluginsdk.EngineTurnRun
	Settings         NormalizedSettings
	Pool             *acpkit.SharedServerPool
	ProfileKey       string
	LaunchFP         string
	CanonicalCWD     string
	ExtraRoots       []string
	SessionCWD       string
	SysDelivery      acpkit.SystemPromptDelivery
	EffectiveModelID string
	DefaultModeID    string
	Rec              *activeTurnRecord
	Stream           *turnStreamState
	Handlers         acpkit.SessionHandlers
	ConnPtr          **acpkit.Connection
	UnregPtr         *func()
	NativeSessionID  string
	CloseReason      string
}

type reconnectNativeSessionOutcome struct {
	Conn      *acpkit.Connection
	Cancelled bool
	OK        bool
}

// reconnectNativeSession 强制重启进程并以原 NativeSessionID 走 session/resume 或 session/load 恢复会话。
// 若恢复失败、退化为 session/new 或返回的 SessionID 与原会话不一致，立刻关闭意外新建会话并返回 OK=false，绝不静默新开空会话。
func (p *Plugin) reconnectNativeSession(in reconnectNativeSessionParams) reconnectNativeSessionOutcome {
	req := in.Run.Request
	engine := p.cfg.Engine

	if *in.UnregPtr != nil {
		(*in.UnregPtr)()
		*in.UnregPtr = nil
	}
	in.Pool.Retire(in.ProfileKey, in.CloseReason)

	newEntry, acqErr := in.Pool.Acquire(in.TurnCtx, in.ProfileKey, engine.ProcessSpec(in.Settings.OverridePath, in.CanonicalCWD))
	if in.Rec.wasCancelled() || in.OuterCtx.Err() != nil {
		return reconnectNativeSessionOutcome{Cancelled: true}
	}
	if acqErr != nil || newEntry == nil || newEntry.Conn == nil {
		return reconnectNativeSessionOutcome{}
	}

	endSetup, setupErr := in.Pool.BeginSessionSetup(in.ProfileKey)
	if setupErr != nil {
		return reconnectNativeSessionOutcome{}
	}
	reloadTarget := &acpkit.PersistedSessionState{
		EngineID:                engine.ID,
		LaunchConfigFingerprint: in.LaunchFP,
		NativeSessionID:         in.NativeSessionID,
		CanonicalCWD:            in.CanonicalCWD,
		AdditionalDirectories:   in.ExtraRoots,
		Poisoned:                false,
		MCPFingerprint:          acpkit.ComputeMCPFingerprint(req.MCPServers),
		MCPServerKeys:           acpkit.CollectMCPServerKeys(req.MCPServers),
	}
	estOut, estErr := establishSession(in.TurnCtx, establishSessionParams{
		Engine:       engine,
		Hooks:        p.cfg.Hooks,
		Pool:         in.Pool,
		ProfileKey:   in.ProfileKey,
		Conn:         newEntry.Conn,
		Handlers:     in.Handlers,
		LaunchFP:     in.LaunchFP,
		Persisted:    reloadTarget,
		SessionCWD:   in.SessionCWD,
		ExtraRoots:   in.ExtraRoots,
		HostMCP:      req.MCPServers,
		SelfExec:     p.selfExecutable(),
		SysDelivery:  in.SysDelivery,
		ResetSession: false,
		OnReplaying:  in.Stream.setReplaying,
	})
	if in.Rec.wasCancelled() || in.OuterCtx.Err() != nil {
		if estOut.Unregister != nil {
			estOut.Unregister()
		}
		endSetup()
		return reconnectNativeSessionOutcome{Cancelled: true}
	}
	if estErr != nil || estOut.Result.Action == "created" || estOut.Result.Session.SessionID != in.NativeSessionID {
		if estOut.Unregister != nil {
			estOut.Unregister()
		}
		if estErr == nil && estOut.Result.Session.SessionID != "" && estOut.Result.Session.SessionID != in.NativeSessionID && newEntry.Conn.SupportsSessionClose() {
			cctx, ccancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = newEntry.Conn.SessionClose(cctx, estOut.Result.Session.SessionID, 2*time.Second)
			ccancel()
		}
		endSetup()
		return reconnectNativeSessionOutcome{}
	}

	newUnreg := estOut.Unregister
	if !estOut.PreRegistered {
		var regErr error
		newUnreg, regErr = in.Pool.RegisterSession(in.ProfileKey, in.NativeSessionID, in.Handlers)
		if regErr != nil {
			endSetup()
			return reconnectNativeSessionOutcome{}
		}
	}
	*in.UnregPtr = newUnreg
	endSetup()

	optOut, optErr := applySessionOptions(in.TurnCtx, applyOptionsInput{
		Engine:           engine,
		Hooks:            p.cfg.Hooks,
		Conn:             newEntry.Conn,
		SessionRes:       &estOut.Result.Session,
		LatestConfigOpts: in.Stream.latestConfigOptions(),
		LatestModeID:     in.Stream.latestModeID(),
		PreferredDefMode: in.DefaultModeID,
		PermissionMode:   req.PermissionMode,
		ReadOnly:         req.ReadOnly,
		ModelID:          in.EffectiveModelID,
		ThinkingEffort:   req.ThinkingEffort,
	})
	if optErr != nil {
		// 因为只读/Plan 模式、权限或模型重放失败可能导致越权或错误模型继续执行，所以严禁吞错放行。
		if *in.UnregPtr != nil {
			(*in.UnregPtr)()
			*in.UnregPtr = nil
		}
		if in.Rec.wasCancelled() || in.OuterCtx.Err() != nil || errors.Is(optErr, context.Canceled) {
			return reconnectNativeSessionOutcome{Cancelled: true}
		}
		return reconnectNativeSessionOutcome{}
	}
	in.Stream.setNativeAutoActive(optOut.ModeResult.NativeAutoActive)

	*in.ConnPtr = newEntry.Conn
	in.Stream.setCodec(newEntry.Conn.Codec())
	in.Stream.setMCPBridge(newEntry.Conn.MCPBridge())
	in.Stream.setBackgroundGuard(p.backgroundGuardFor(newEntry.Conn))
	in.Rec.mu.Lock()
	in.Rec.conn = newEntry.Conn
	in.Rec.mu.Unlock()
	return reconnectNativeSessionOutcome{Conn: newEntry.Conn, OK: true}
}

func (p *Plugin) runPromptWithRecovery(
	outerCtx context.Context,
	turnCtx context.Context,
	run pluginsdk.EngineTurnRun,
	settings NormalizedSettings,
	pool *acpkit.SharedServerPool,
	profileKey string,
	launchFP string,
	canonicalCWD string,
	extraRoots []string,
	sessCWD string,
	sysDelivery acpkit.SystemPromptDelivery,
	effectiveModelID string,
	defaultModeID string,
	rec *activeTurnRecord,
	stream *turnStreamState,
	handlers acpkit.SessionHandlers,
	connPtr **acpkit.Connection,
	unregPtr *func(),
	nativeSessionID string,
	initialBlocks []acpkit.ContentBlock,
) (acpkit.PromptResult, error, bool, string) {
	req := run.Request
	engine := p.cfg.Engine

	var (
		stateMu            sync.Mutex
		currentConn        = *connPtr
		currentFlight      = rec.flight
		stallAttempts      = 0
		disconnectAttempts = 0
		activeStallCh      chan stallAction
		activeCancel       context.CancelFunc
		activeAbort        func()
		recovering         atomic.Bool
	)

	watchdog := newStallWatchdog(stallWatchdogConfig{
		PluginID:            p.pluginID(),
		Clock:               p.opts.WatchdogClock,
		TickInterval:        p.opts.StallTickInterval,
		DiagnosticThreshold: p.opts.StallDiagThreshold,
		RecoveryThreshold:   time.Duration(settings.SSEStallThresholdSec) * time.Second,
		LogFunc:             p.opts.StallLogFunc,
		Probe: func() stallProbeState {
			stateMu.Lock()
			conn := currentConn
			fl := currentFlight
			used := stallAttempts
			stateMu.Unlock()

			perms, elicits := stream.pendingInteractionCounts()
			bgScope := BackgroundGuardNone
			if g := stream.backgroundGuard(); g != nil {
				bgScope = g.Scope(nativeSessionID)
			}
			var ws acpkit.WriteStateSnapshot
			if conn != nil {
				ws = conn.WriteState()
			}
			return stallProbeState{
				PluginID:            p.pluginID(),
				EngineID:            engine.ID,
				SupportsRecovery:    engine.SupportsSSEStallRecovery,
				ActiveToolCount:     stream.activeForegroundToolCount(),
				PendingPermissions:  perms,
				PendingElicitations: elicits,
				BackgroundScope:     bgScope,
				WriteState:          ws,
				InFlightPrompts:     fl.inFlightCount(),
				Replaying:           stream.isReplaying() || recovering.Load(),
				Cancelled:           rec.wasCancelled() || outerCtx.Err() != nil,
				HasFatalOrVerif:     stream.hasFatalOrVerification(),
				RecoveryEnabled:     settings.SSEStallRecoveryEnabled,
				AttemptsUsed:        used,
				MaxRetries:          settings.SSEStallMaxRetries,
			}
		},
	})
	stream.setOnLiveActivity(watchdog.TouchActivity)
	defer stream.setOnLiveActivity(nil)

	watchdog.Start(turnCtx, func(act stallAction) {
		stateMu.Lock()
		ch := activeStallCh
		cancelFn := activeCancel
		abortFn := activeAbort
		stateMu.Unlock()
		if ch != nil {
			select {
			case ch <- act:
			default:
			}
		}
		if cancelFn != nil {
			cancelFn()
		}
		if abortFn != nil {
			abortFn()
		}
	})
	defer watchdog.Stop()

	currentBlocks := initialBlocks
	for {
		attemptCtx, attemptCancel := context.WithCancel(turnCtx)
		stallCh := make(chan stallAction, 1)

		stateMu.Lock()
		activeStallCh = stallCh
		activeCancel = attemptCancel
		fl := currentFlight
		activeAbort = fl.forceAbort
		conn := currentConn
		stateMu.Unlock()

		attemptDone := fl.startPrimary(attemptCtx, conn, nativeSessionID, currentBlocks)
		promptRes, promptErr := fl.waitAll(func() bool {
			return rec.wasCancelled() || attemptCtx.Err() != nil
		}, func() {
			stream.insertSteerBoundary()
		})
		attemptCancel()

		stateMu.Lock()
		activeStallCh = nil
		activeCancel = nil
		activeAbort = nil
		stateMu.Unlock()

		if rec.wasCancelled() || outerCtx.Err() != nil {
			return promptRes, promptErr, false, ""
		}

		var triggered stallAction
		select {
		case triggered = <-stallCh:
		default:
		}

		if triggered != stallActionNone {
			if triggered == stallActionBudgetExhausted {
				p.cleanupStalledAttempt(turnCtx, pool, profileKey, req.TurnID, nativeSessionID, attemptDone, conn)
				msg := msgSSEStallExhausted(engine.DisplayName, settings.SSEStallMaxRetries)
				stream.emit(pluginapi.EngineTurnEvent{Kind: "warning", Text: msg})
				return promptRes, nil, true, msg
			}

			recovering.Store(true)
			stateMu.Lock()
			stallAttempts++
			attemptNum := stallAttempts
			stateMu.Unlock()

			stream.emit(pluginapi.EngineTurnEvent{
				Kind:        "retry",
				Attempt:     attemptNum,
				MaxAttempts: settings.SSEStallMaxRetries,
				Text:        msgSSEStallRecovering(engine.DisplayName, attemptNum, settings.SSEStallMaxRetries),
			})

			softCtx, softCancel := context.WithTimeout(turnCtx, acpkit.CancelWriteTimeout)
			cancelRes := pool.CancelSessionWithCascade(softCtx, profileKey, nativeSessionID, attemptDone, acpkit.CancelWriteTimeout)
			softCancel()
			if rec.wasCancelled() || outerCtx.Err() != nil {
				recovering.Store(false)
				return promptRes, context.Canceled, false, ""
			}

			if !cancelRes.Converged() {
				if p.otherActiveTurnsOnProfile(profileKey, req.TurnID) > 0 {
					recovering.Store(false)
					msg := msgSSEStallSharedProcSkip(engine.DisplayName)
					stream.emit(pluginapi.EngineTurnEvent{Kind: "warning", Text: msg})
					return promptRes, nil, true, msg
				}
				reOut := p.reconnectNativeSession(reconnectNativeSessionParams{
					OuterCtx: outerCtx, TurnCtx: turnCtx, Run: run, Settings: settings, Pool: pool,
					ProfileKey: profileKey, LaunchFP: launchFP, CanonicalCWD: canonicalCWD,
					ExtraRoots: extraRoots, SessionCWD: sessCWD, SysDelivery: sysDelivery,
					EffectiveModelID: effectiveModelID, DefaultModeID: defaultModeID,
					Rec: rec, Stream: stream, Handlers: handlers, ConnPtr: connPtr, UnregPtr: unregPtr,
					NativeSessionID: nativeSessionID, CloseReason: acpkit.CloseReasonSSEStallRecovery,
				})
				if reOut.Cancelled {
					recovering.Store(false)
					return promptRes, context.Canceled, false, ""
				}
				if !reOut.OK {
					recovering.Store(false)
					msg := msgSSEStallReloadFailed(engine.DisplayName)
					stream.emit(pluginapi.EngineTurnEvent{Kind: "warning", Text: msg})
					return promptRes, nil, true, msg
				}
				stateMu.Lock()
				currentConn = reOut.Conn
				stateMu.Unlock()
			}

			if !waitContextDelay(turnCtx, stallBackoffDuration(p.opts.StallBackoffs, attemptNum)) {
				recovering.Store(false)
				return promptRes, context.Canceled, false, ""
			}
			if rec.wasCancelled() || outerCtx.Err() != nil {
				recovering.Store(false)
				return promptRes, context.Canceled, false, ""
			}

			stream.abortInFlightToolsForRecovery(msgToolInterruptedByStall)
			stream.insertSteerBoundary()
			nextFlight := newTurnFlight(p.pluginID())
			rec.mu.Lock()
			rec.flight = nextFlight
			rec.mu.Unlock()
			stateMu.Lock()
			currentFlight = nextFlight
			stateMu.Unlock()

			currentBlocks = []acpkit.ContentBlock{{Type: acpkit.ContentTypeText, Text: SSEStallResumePrompt}}
			watchdog.ResetForNextAttempt()
			recovering.Store(false)
			continue
		}

		// 回合中途传输断连自动续连原会话路径（全部 5 个 ACP 引擎共享，默认开启，设置可关）。
		if promptErr != nil && settings.DisconnectRecoveryEnabled && settings.DisconnectMaxRetries > 0 &&
			isTransportDisconnectError(promptErr, conn, engine.Dialect, p.cfg.Hooks.IsFatalAuthError, stream) {
			if stream.hasPendingOrInterruptedInteraction() {
				stream.emit(pluginapi.EngineTurnEvent{Kind: "warning", Text: msgDisconnectPendingInteractSkip(engine.DisplayName)})
				return promptRes, promptErr, false, ""
			}
			if nativeSessionID == "" || !supportsNativeSessionRecovery(conn) {
				stream.emit(pluginapi.EngineTurnEvent{Kind: "warning", Text: msgDisconnectUnsupportedSkip(engine.DisplayName)})
				return promptRes, promptErr, false, ""
			}
			if p.otherActiveTurnsOnProfile(profileKey, req.TurnID) > 0 {
				stream.emit(pluginapi.EngineTurnEvent{Kind: "warning", Text: msgDisconnectSharedProcSkip(engine.DisplayName)})
				return promptRes, promptErr, false, ""
			}
			if disconnectAttempts >= settings.DisconnectMaxRetries {
				stream.emit(pluginapi.EngineTurnEvent{Kind: "warning", Text: msgDisconnectExhausted(engine.DisplayName, settings.DisconnectMaxRetries)})
				return promptRes, promptErr, false, ""
			}

			recovering.Store(true)
			disconnectAttempts++
			attemptNum := disconnectAttempts
			backoff := disconnectBackoffDuration(p.opts.DisconnectBackoffs, attemptNum)
			stream.emit(pluginapi.EngineTurnEvent{
				Kind:         "retry",
				Attempt:      attemptNum,
				MaxAttempts:  settings.DisconnectMaxRetries,
				RetryAfterMs: int(backoff.Milliseconds()),
				Text:         msgDisconnectRecovering(engine.DisplayName, attemptNum, settings.DisconnectMaxRetries),
			})

			if !waitContextDelay(turnCtx, backoff) {
				recovering.Store(false)
				return promptRes, context.Canceled, false, ""
			}
			if rec.wasCancelled() || outerCtx.Err() != nil {
				recovering.Store(false)
				return promptRes, context.Canceled, false, ""
			}
			if p.otherActiveTurnsOnProfile(profileKey, req.TurnID) > 0 {
				recovering.Store(false)
				stream.emit(pluginapi.EngineTurnEvent{Kind: "warning", Text: msgDisconnectSharedProcSkip(engine.DisplayName)})
				return promptRes, promptErr, false, ""
			}

			resendCurrent := shouldResendCurrentBlocksAfterDisconnect(promptErr, conn, stream)
			reOut := p.reconnectNativeSession(reconnectNativeSessionParams{
				OuterCtx: outerCtx, TurnCtx: turnCtx, Run: run, Settings: settings, Pool: pool,
				ProfileKey: profileKey, LaunchFP: launchFP, CanonicalCWD: canonicalCWD,
				ExtraRoots: extraRoots, SessionCWD: sessCWD, SysDelivery: sysDelivery,
				EffectiveModelID: effectiveModelID, DefaultModeID: defaultModeID,
				Rec: rec, Stream: stream, Handlers: handlers, ConnPtr: connPtr, UnregPtr: unregPtr,
				NativeSessionID: nativeSessionID, CloseReason: acpkit.CloseReasonDisconnectRecovery,
			})
			if reOut.Cancelled {
				recovering.Store(false)
				return promptRes, context.Canceled, false, ""
			}
			if !reOut.OK {
				recovering.Store(false)
				stream.emit(pluginapi.EngineTurnEvent{Kind: "warning", Text: msgDisconnectReloadFailed(engine.DisplayName)})
				return promptRes, promptErr, false, ""
			}

			stateMu.Lock()
			currentConn = reOut.Conn
			stateMu.Unlock()

			stream.abortInFlightToolsForRecovery(msgToolInterruptedByDisconnect)
			if stream.hasLiveProgress() {
				stream.insertSteerBoundary()
			}
			nextFlight := newTurnFlight(p.pluginID())
			rec.mu.Lock()
			rec.flight = nextFlight
			rec.mu.Unlock()
			stateMu.Lock()
			currentFlight = nextFlight
			stateMu.Unlock()

			if !resendCurrent {
				currentBlocks = []acpkit.ContentBlock{{Type: acpkit.ContentTypeText, Text: InterruptedContinuePrompt}}
			}
			watchdog.ResetForNextAttempt()
			recovering.Store(false)
			continue
		}

		return promptRes, promptErr, false, ""
	}
}
