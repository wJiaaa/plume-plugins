// engine_turn.go 实现单引擎 ACP 回合动作路由（default/oneshot/title/compact/fork）与主回合调度：
// 连接池复用、回放防污染建联、首轮真实模型目录热替换、模式/配置项下发、SSE 静默看门狗恢复、
// 可选验证续跑钩子、标准真实用量上报（绝不伪造 InputTokens）与会话持久化。
package acpruntime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func (p *Plugin) isCommandWithheld(cmdName string) bool {
	norm := strings.ToLower(strings.TrimLeft(strings.TrimSpace(cmdName), "/"))
	if norm == "" {
		return false
	}
	if p.cfg.Engine.Dialect == nil {
		return false
	}
	kept := p.cfg.Engine.Dialect.FilterSlashCommands([]acpkit.SlashCommand{{Name: norm}})
	return len(kept) == 0
}

func (p *Plugin) runTurn(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
	p.bindHost(run.Host)
	return p.router.Dispatch(ctx, run)
}

func (p *Plugin) runStandardTurn(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
	req := run.Request
	if err := p.validateRequestEngineID(req.EngineID); err != nil {
		return pluginapi.EngineTurnResult{}, err
	}
	if cmdName := leadingSlashCommandName(req.Text); cmdName != "" && p.isCommandWithheld(cmdName) {
		return pluginapi.EngineTurnResult{
			StopReason:   "error",
			ErrorMessage: msgWithheldSlashCommand(cmdName, p.cfg.Engine.AuthGuide),
		}, nil
	}

	settings := p.getSettings(ctx, run.Host)
	cli, err := p.checkCLIVersion(ctx, run.Host, settings.OverridePath, false)
	if err != nil {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, nil
	}
	if !cli.Found || !cli.Supported {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: cli.Error}, nil
	}

	res, retryDefaultModel := p.executeTurnAttempt(ctx, run, settings, cli, req.ModelID)
	if retryDefaultModel && req.ModelID != "" && ctx.Err() == nil {
		res, _ = p.executeTurnAttempt(ctx, run, settings, cli, "")
	}
	if p.cfg.Quota != nil && res.StopReason != "aborted" && res.StopReason != "stalled" {
		p.cfg.Quota.OnAfterTurn(ctx, run.Host, res)
	}
	return res, nil
}

func (p *Plugin) runOneshotTurn(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
	req := run.Request
	if err := p.validateRequestEngineID(req.EngineID); err != nil {
		return pluginapi.EngineTurnResult{}, err
	}
	if p.cfg.Engine.KeepsEverySession {
		return pluginapi.EngineTurnResult{}, pluginapi.NewError(
			pluginapi.CodeUnsupported,
			fmt.Sprintf("%s keeps every session on disk and does not support temporary oneshot sessions", p.cfg.Engine.DisplayName),
		)
	}
	if strings.TrimSpace(req.Text) == "" {
		return pluginapi.EngineTurnResult{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "action=oneshot requires non-empty text")
	}

	settings := p.getSettings(ctx, run.Host)
	cli, err := p.checkCLIVersion(ctx, run.Host, settings.OverridePath, false)
	if err != nil {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, nil
	}
	if !cli.Found || !cli.Supported {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: cli.Error}, nil
	}

	var defuseFn func(string) string
	if p.cfg.Hooks.DefuseSlash != nil {
		defuseFn = func(s string) string { return p.cfg.Hooks.DefuseSlash(s, nil) }
	}
	res, err := RunOneshot(ctx, OneshotOptions{
		ProcessSpec:        p.cfg.Engine.ProbeProcessSpec(settings.OverridePath),
		Dialect:            p.cfg.Engine.Dialect,
		ClientCapabilities: p.cfg.Engine.BuildClientCapabilities(),
		ModelID:            req.ModelID,
		Prompt:             req.Text,
		SystemPromptAppend: req.SystemPromptAppend,
		ClientName:         p.pluginID(),
		ClientVersion:      p.pluginVersion(),
		DefuseSlash:        defuseFn,
		PreprocessPrompt:   p.cfg.Hooks.PreprocessPrompt,
		Spawn:              p.SpawnFunc(),
		OnTextDelta: func(chunk string) {
			if run.Host != nil && chunk != "" {
				_ = run.Emit(ctx, SanitizeTurnEvent(pluginapi.EngineTurnEvent{Kind: "text", Text: chunk}))
			}
		},
	})
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return SanitizeTurnResult(pluginapi.EngineTurnResult{StopReason: "aborted", Text: res.Text}), nil
		}
		out := p.classifyTurnError(err, cli.SSHEnvVar, req.CWD)
		out.Text = res.Text
		return SanitizeTurnResult(out), nil
	}

	out := pluginapi.EngineTurnResult{
		StopReason: mapStopReason(res.StopReason),
		Text:       res.Text,
	}
	if res.Usage != nil {
		out.InputTokens = res.Usage.InputTokens
		out.OutputTokens = res.Usage.OutputTokens
		out.CacheReadTokens = res.Usage.CachedReadTokens
		out.CacheWriteTokens = res.Usage.CachedWriteTokens
	}
	return SanitizeTurnResult(out), nil
}

func (p *Plugin) executeTurnAttempt(
	ctx context.Context,
	run pluginsdk.EngineTurnRun,
	settings NormalizedSettings,
	cli VersionCheckResult,
	modelID string,
) (pluginapi.EngineTurnResult, bool) {
	req := run.Request
	engine := p.cfg.Engine
	pool, err := p.ensurePool()
	if err != nil {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, false
	}

	canonicalCWD := CanonicalizeWorkspaceCWD(req.CWD)
	extraRoots := NormalizeExtraRoots(canonicalCWD, req.ExtraRoots)
	launchFP := engine.LaunchConfigFingerprint(cli.Fingerprint, settings.OverridePath)
	profileKey := BuildProfileKey(engine.ID, launchFP, canonicalCWD, extraRoots)

	entry, err := pool.Acquire(ctx, profileKey, engine.ProcessSpec(settings.OverridePath, canonicalCWD))
	if err != nil {
		return p.classifyTurnError(err, cli.SSHEnvVar, canonicalCWD), false
	}

	promptCtx, promptCancel := context.WithCancel(context.Background())
	defer promptCancel()
	interactCtx, interactCancel := context.WithCancel(promptCtx)
	defer interactCancel()
	promptDone := make(chan struct{})
	flight := newTurnFlight(p.pluginID())
	rec := &activeTurnRecord{
		turnID:         req.TurnID,
		sessionID:      req.SessionID,
		profileKey:     profileKey,
		permissionMode: strings.TrimSpace(req.PermissionMode),
		readOnly:       req.ReadOnly,
		conn:           entry.Conn,
		promptDone:     promptDone,
		cancel:         promptCancel,
		interactCtx:    interactCtx,
		interactCancel: interactCancel,
		promptCtx:      promptCtx,
		flight:         flight,
	}
	p.registerActiveTurn(rec)
	defer p.unregisterActiveTurn(req.TurnID)

	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go func() {
		select {
		case <-ctx.Done():
			p.triggerTurnCancel(rec, pool)
		case <-stopWatch:
		}
	}()

	persisted := p.loadSessionState(ctx, req.SessionID, run.SessionStore())
	sysDelivery := ResolveSystemPromptDelivery(engine.Dialect, &entry.InitResult, req.SystemPromptAppend)

	stream := newTurnStreamState(p.pluginID(), promptCtx, run, engine, p.cfg.Hooks, acpkit.ApprovalBridgeContext{
		Dialect:      engine.Dialect,
		MCPBridge:    entry.Conn.MCPBridge(),
		WorkspaceCWD: canonicalCWD,
		Enforcement:  pluginsdk.EnforcementUnsandboxed,
	})
	stream.interactCtx = interactCtx
	stream.cancelCheck = rec.wasCancelled
	stream.pool = pool
	stream.profileKey = profileKey
	stream.setCodec(entry.Conn.Codec())
	stream.setBackgroundGuard(p.backgroundGuardFor(entry.Conn))
	stream.seedContextWindow(p.knownContextWindow(modelID))
	stream.onCommandsUpdate = p.updateCachedSlashCommands
	defer stream.dispose()

	handlers := acpkit.SessionHandlers{
		OnSessionUpdate:      stream.handleSessionUpdate,
		OnChildSessionUpdate: stream.handleChildSessionUpdate,
		OnPermission:         stream.handlePermission,
		OnElicitation:        stream.handleElicitation,
		OnNotification:       stream.handleNotification,
		OnOversizedToolCall:  stream.markOversizedToolCall,
	}

	endSetup, err := pool.BeginSessionSetup(profileKey)
	if err != nil {
		close(promptDone)
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, false
	}
	defer endSetup()

	sessCWD := canonicalCWD
	if sessCWD == "" {
		sessCWD = entry.TempDir
	}
	estOut, err := establishSession(ctx, establishSessionParams{
		Engine:       engine,
		Hooks:        p.cfg.Hooks,
		Pool:         pool,
		ProfileKey:   profileKey,
		Conn:         entry.Conn,
		Handlers:     handlers,
		LaunchFP:     launchFP,
		Persisted:    persisted,
		SessionCWD:   sessCWD,
		ExtraRoots:   extraRoots,
		HostMCP:      req.MCPServers,
		SelfExec:     p.selfExecutable(),
		SysDelivery:  sysDelivery,
		ResetSession: req.ResetSession,
		OnReplaying:  stream.setReplaying,
	})
	if err != nil {
		close(promptDone)
		return p.classifyTurnError(err, cli.SSHEnvVar, canonicalCWD), false
	}
	sessRes := estOut.Result.Session
	isNewSession := estOut.Result.Action == "created"
	rec.mu.Lock()
	rec.nativeSessionID = sessRes.SessionID
	rec.mu.Unlock()
	stream.nativeSessionID = sessRes.SessionID
	stream.seedPeakTokens(persistedPeak(persisted, isNewSession))

	unreg := estOut.Unregister
	if !estOut.PreRegistered {
		unreg, err = pool.RegisterSession(profileKey, sessRes.SessionID, handlers)
	}
	endSetup()
	if err != nil {
		close(promptDone)
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, false
	}
	defer func() {
		if unreg != nil {
			unreg()
		}
	}()
	if g := stream.backgroundGuard(); g != nil {
		g.OnTurnStart(sessRes.SessionID)
	}

	p.rememberSessionProfile(req.SessionID, profileKey)

	p.ingestSessionDiscoveredModels(ctx, run.Host, cli, sessRes, stream.latestConfigOptions())

	optOut, optErr := applySessionOptions(ctx, applyOptionsInput{
		Engine:           engine,
		Hooks:            p.cfg.Hooks,
		Conn:             entry.Conn,
		SessionRes:       &sessRes,
		LatestConfigOpts: stream.latestConfigOptions(),
		LatestModeID:     stream.latestModeID(),
		PreferredDefMode: estOut.Result.DefaultModeID,
		PermissionMode:   req.PermissionMode,
		ReadOnly:         req.ReadOnly,
		ModelID:          modelID,
		ThinkingEffort:   req.ThinkingEffort,
	})
	effectiveModelID := optOut.EffectiveModelID
	if optErr != nil {
		if IsModelRejectedErr(optErr) {
			if modelID != "" && p.cfg.Hooks.IsUnknownModelRetryable != nil && p.cfg.Hooks.IsUnknownModelRetryable(optErr) {
				fbOut, fbErr := applySessionOptions(ctx, applyOptionsInput{
					Engine:           engine,
					Hooks:            p.cfg.Hooks,
					Conn:             entry.Conn,
					SessionRes:       &sessRes,
					LatestConfigOpts: stream.latestConfigOptions(),
					LatestModeID:     stream.latestModeID(),
					PreferredDefMode: estOut.Result.DefaultModeID,
					PermissionMode:   req.PermissionMode,
					ReadOnly:         req.ReadOnly,
					ModelID:          "",
					ThinkingEffort:   req.ThinkingEffort,
				})
				if fbErr != nil {
					close(promptDone)
					return p.classifyTurnError(fbErr, cli.SSHEnvVar, canonicalCWD), false
				}
				optOut = fbOut
				effectiveModelID = ""
			} else {
				if persisted != nil && persisted.NativeSessionID != "" {
					preserved := *persisted
					preserved.Poisoned = false
					preserved.UpdatedAt = p.Now().UnixMilli()
					p.saveSessionState(req.SessionID, run.SessionStore(), preserved)
				} else if sessRes.SessionID != "" {
					p.saveSessionState(req.SessionID, run.SessionStore(), acpkit.PersistedSessionState{
						EngineID:                engine.ID,
						LaunchConfigFingerprint: launchFP,
						NativeSessionID:         sessRes.SessionID,
						CanonicalCWD:            canonicalCWD,
						AdditionalDirectories:   extraRoots,
						Poisoned:                false,
						SupportsPlanMode:        engine.SupportsPlanMode,
						MCPFingerprint:          acpkit.ComputeMCPFingerprint(req.MCPServers),
						MCPServerKeys:           acpkit.CollectMCPServerKeys(req.MCPServers),
						UpdatedAt:               p.Now().UnixMilli(),
					})
				}
				close(promptDone)
				return p.classifyTurnError(optErr, cli.SSHEnvVar, canonicalCWD), false
			}
		} else {
			close(promptDone)
			return p.classifyTurnError(optErr, cli.SSHEnvVar, canonicalCWD), false
		}
	}
	stream.setNativeAutoActive(optOut.ModeResult.NativeAutoActive)
	if w := p.knownContextWindow(effectiveModelID); w > 0 {
		stream.seedContextWindow(w)
	}

	knownCmds := p.resolveKnownSlashCommands()
	briefingAlreadyDelivered := !isNewSession && persisted != nil && persisted.BriefingDelivered
	pendingReinject := persisted != nil && persisted.PendingCompactionReinject && !isNewSession
	prevSysHash := ""
	if persisted != nil && !isNewSession {
		prevSysHash = persisted.SystemPromptHash
	}
	prevSysText := ""
	if !isNewSession {
		prevSysText = p.lastSystemPromptFor(req.SessionID)
	}
	assembled := AssembleTurnPrompt(enginekit.PromptAssemblyInput{
		UserText:                      req.Text,
		Briefing:                      req.Briefing,
		SystemPromptAppend:            req.SystemPromptAppend,
		PreviousSystemPromptAppend:    prevSysText,
		PreviousSystemPromptHash:      prevSysHash,
		ResetSession:                  req.ResetSession,
		IsNewSession:                  isNewSession,
		BriefingAlreadyDelivered:      briefingAlreadyDelivered,
		PendingSystemReinject:         pendingReinject,
		SystemPromptSupportedNatively: isNewSession && (sysDelivery.V2Param != nil || len(sysDelivery.SessionMeta) > 0),
	}, p.cfg.Hooks.DefuseSlash, knownCmds)
	prefixText := assembled.PrefixText
	deliveredBriefing := assembled.DeliveredBriefing
	consumedReinject := assembled.ConsumedReinject

	promptCaps := ResolvePromptCapabilities(&entry.InitResult)
	blocks, err := BuildPromptBlocksWithOptions(ctx, PromptBuildOptions{
		Host:              run.Host,
		UserText:          req.Text,
		PrefixText:        prefixText,
		Attachments:       req.Attachments,
		Caps:              promptCaps,
		IsUserMessage:     true,
		PreprocessPrompt:  p.cfg.Hooks.PreprocessPrompt,
		LinksFileMentions: engine.LinksFileMentions,
		CanonicalCWD:      canonicalCWD,
		ExtraRoots:        extraRoots,
	})
	if err != nil {
		close(promptDone)
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, false
	}

	currentConn := entry.Conn
	currentSessID := sessRes.SessionID
	promptRes, promptErr, stalled, stallMsg := p.runPromptWithStallWatchdog(
		ctx, promptCtx, run, settings, pool, profileKey, launchFP,
		canonicalCWD, extraRoots, sessCWD, sysDelivery, effectiveModelID, estOut.Result.DefaultModeID,
		rec, stream, handlers, &currentConn, &unreg, currentSessID, blocks,
	)

	if !stalled && !rec.wasCancelled() && p.cfg.Hooks.RecoverVerification != nil {
		if verURL, needsVer := stream.verificationChallenge(promptErr); needsVer {
			stream.clearFatalError()
			promptRes, promptErr = p.cfg.Hooks.RecoverVerification(interactCtx, promptCtx, run, currentConn, currentSessID, verURL, promptRes, promptErr)
		}
	}
	close(promptDone)
	rec.mu.Lock()
	rec.closed = true
	rec.mu.Unlock()

	if unreg != nil {
		unreg()
		unreg = nil
	}
	stream.finishAll()

	if !stalled && promptErr != nil && !rec.wasCancelled() && !errors.Is(promptErr, context.Canceled) &&
		p.cfg.Hooks.IsUnknownModelRetryable != nil && p.cfg.Hooks.IsUnknownModelRetryable(promptErr) && modelID != "" {
		return SanitizeTurnResult(pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: promptErr.Error()}), true
	}

	peakTokens := maxInt(stream.peakTokens(), persistedPeak(persisted, isNewSession))
	if stream.wasCompacted() {
		peakTokens = stream.peakTokens()
	}
	completedTurns := 0
	if persisted != nil && !isNewSession {
		completedTurns = persisted.CompletedTurns
	}
	turnSucceeded := !stalled && !rec.wasCancelled() && promptErr == nil && stream.fatalError() == "" && !errors.Is(promptErr, context.Canceled)
	if turnSucceeded {
		p.setAuthWarning("")
		completedTurns++
		if g := stream.backgroundGuard(); g != nil {
			g.OnCleanTurnEnd(currentSessID)
		}
	} else if rec.wasCancelled() {
		if g := stream.backgroundGuard(); g != nil {
			g.MarkTurnClearOnNextStart(currentSessID)
		}
	}
	nextBriefingDelivered := deliveredBriefing || briefingAlreadyDelivered || turnSucceeded
	nextSysHash := prevSysHash
	if turnSucceeded {
		nextSysHash = assembled.NextSystemPromptHash
		p.rememberSystemPrompt(req.SessionID, assembled.NextSystemPromptAppend)
	}
	nextState := acpkit.PersistedSessionState{
		EngineID:                  engine.ID,
		LaunchConfigFingerprint:   launchFP,
		NativeSessionID:           currentSessID,
		CanonicalCWD:              canonicalCWD,
		AdditionalDirectories:     extraRoots,
		Poisoned:                  !stalled && stream.isPoisoned(promptErr),
		ModelID:                   effectiveModelID,
		SupportsPlanMode:          engine.SupportsPlanMode && (optOut.ModeResult.PlanActive || acpkit.ResolveDesiredACPMode(&sessRes, acpkit.ResolveModeOptions{Dialect: engine.Dialect, ReadOnly: true}).PlanActive),
		BriefingDelivered:         nextBriefingDelivered,
		SystemPromptHash:          nextSysHash,
		PeakContextTokens:         peakTokens,
		PendingCompactionReinject: stream.pendingReinject(pendingReinject, consumedReinject),
		MCPFingerprint:            acpkit.ComputeMCPFingerprint(req.MCPServers),
		MCPServerKeys:             acpkit.CollectMCPServerKeys(req.MCPServers),
		CompletedTurns:            completedTurns,
		UpdatedAt:                 p.Now().UnixMilli(),
	}
	p.saveSessionState(req.SessionID, run.SessionStore(), nextState)

	if rec.wasCancelled() || errors.Is(promptErr, context.Canceled) {
		return SanitizeTurnResult(pluginapi.EngineTurnResult{
			StopReason: "aborted",
			Text:       stream.text(),
			Thinking:   stream.thinking(),
		}), false
	}
	if stalled {
		return SanitizeTurnResult(pluginapi.EngineTurnResult{
			StopReason:   "stalled",
			ErrorMessage: stallMsg,
			Text:         stream.text(),
			Thinking:     stream.thinking(),
		}), false
	}
	if promptErr != nil {
		res := p.classifyTurnError(promptErr, cli.SSHEnvVar, canonicalCWD)
		res.Text = stream.text()
		res.Thinking = stream.thinking()
		return SanitizeTurnResult(res), false
	}

	out := pluginapi.EngineTurnResult{
		StopReason: mapStopReason(promptRes.StopReason),
		Text:       stream.text(),
		Thinking:   stream.thinking(),
	}
	if fatalErr := stream.fatalError(); fatalErr != "" {
		out.StopReason = "error"
		out.ErrorMessage = fatalErr
	} else if out.StopReason == "error" && strings.TrimSpace(out.ErrorMessage) == "" {
		if strings.EqualFold(strings.TrimSpace(promptRes.StopReason), "refusal") {
			out.ErrorMessage = msgEngineRefusal(engine.DisplayName)
		} else {
			out.ErrorMessage = msgEngineTurnFailed(engine.DisplayName)
		}
	}
	if promptRes.Usage != nil {
		out.InputTokens = promptRes.Usage.InputTokens
		out.OutputTokens = promptRes.Usage.OutputTokens
		out.CacheReadTokens = promptRes.Usage.CachedReadTokens
		out.CacheWriteTokens = promptRes.Usage.CachedWriteTokens
	}
	return SanitizeTurnResult(out), false
}

func (p *Plugin) runPromptWithStallWatchdog(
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
		stateMu          sync.Mutex
		currentConn      = *connPtr
		currentFlight    = rec.flight
		recoveryAttempts = 0
		activeStallCh    chan stallAction
		activeCancel     context.CancelFunc
		activeAbort      func()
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
			used := recoveryAttempts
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
				Replaying:           stream.isReplaying(),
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
			return promptRes, promptErr, false, ""
		}

		if triggered == stallActionBudgetExhausted {
			p.cleanupStalledAttempt(turnCtx, pool, profileKey, req.TurnID, nativeSessionID, attemptDone, conn)
			msg := msgSSEStallExhausted(engine.DisplayName, settings.SSEStallMaxRetries)
			stream.emit(pluginapi.EngineTurnEvent{Kind: "warning", Text: msg})
			return promptRes, nil, true, msg
		}

		stateMu.Lock()
		recoveryAttempts++
		attemptNum := recoveryAttempts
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
			return promptRes, context.Canceled, false, ""
		}

		if !cancelRes.Converged() {
			if p.otherActiveTurnsOnProfile(profileKey, req.TurnID) > 0 {
				msg := msgSSEStallSharedProcSkip(engine.DisplayName)
				stream.emit(pluginapi.EngineTurnEvent{Kind: "warning", Text: msg})
				return promptRes, nil, true, msg
			}

			if *unregPtr != nil {
				(*unregPtr)()
				*unregPtr = nil
			}
			pool.Retire(profileKey, acpkit.CloseReasonSSEStallRecovery)

			newEntry, acqErr := pool.Acquire(turnCtx, profileKey, engine.ProcessSpec(settings.OverridePath, canonicalCWD))
			if rec.wasCancelled() || outerCtx.Err() != nil {
				return promptRes, context.Canceled, false, ""
			}
			if acqErr != nil || newEntry == nil || newEntry.Conn == nil {
				msg := msgSSEStallReloadFailed(engine.DisplayName)
				stream.emit(pluginapi.EngineTurnEvent{Kind: "warning", Text: msg})
				return promptRes, nil, true, msg
			}

			endSetup, setupErr := pool.BeginSessionSetup(profileKey)
			if setupErr != nil {
				msg := msgSSEStallReloadFailed(engine.DisplayName)
				stream.emit(pluginapi.EngineTurnEvent{Kind: "warning", Text: msg})
				return promptRes, nil, true, msg
			}
			reloadTarget := &acpkit.PersistedSessionState{
				EngineID:                engine.ID,
				LaunchConfigFingerprint: launchFP,
				NativeSessionID:         nativeSessionID,
				CanonicalCWD:            canonicalCWD,
				AdditionalDirectories:   extraRoots,
				Poisoned:                false,
				MCPFingerprint:          acpkit.ComputeMCPFingerprint(req.MCPServers),
				MCPServerKeys:           acpkit.CollectMCPServerKeys(req.MCPServers),
			}
			estOut, estErr := establishSession(turnCtx, establishSessionParams{
				Engine:       engine,
				Hooks:        p.cfg.Hooks,
				Pool:         pool,
				ProfileKey:   profileKey,
				Conn:         newEntry.Conn,
				Handlers:     handlers,
				LaunchFP:     launchFP,
				Persisted:    reloadTarget,
				SessionCWD:   sessCWD,
				ExtraRoots:   extraRoots,
				HostMCP:      req.MCPServers,
				SelfExec:     p.selfExecutable(),
				SysDelivery:  sysDelivery,
				ResetSession: false,
				OnReplaying:  stream.setReplaying,
			})
			if rec.wasCancelled() || outerCtx.Err() != nil {
				if estOut.Unregister != nil {
					estOut.Unregister()
				}
				endSetup()
				return promptRes, context.Canceled, false, ""
			}
			if estErr != nil || estOut.Result.Action == "created" || estOut.Result.Session.SessionID != nativeSessionID {
				if estOut.Unregister != nil {
					estOut.Unregister()
				}
				if estErr == nil && estOut.Result.Session.SessionID != "" && estOut.Result.Session.SessionID != nativeSessionID && newEntry.Conn.SupportsSessionClose() {
					cctx, ccancel := context.WithTimeout(context.Background(), 2*time.Second)
					_ = newEntry.Conn.SessionClose(cctx, estOut.Result.Session.SessionID, 2*time.Second)
					ccancel()
				}
				endSetup()
				msg := msgSSEStallReloadFailed(engine.DisplayName)
				stream.emit(pluginapi.EngineTurnEvent{Kind: "warning", Text: msg})
				return promptRes, nil, true, msg
			}

			newUnreg := estOut.Unregister
			if !estOut.PreRegistered {
				var regErr error
				newUnreg, regErr = pool.RegisterSession(profileKey, nativeSessionID, handlers)
				if regErr != nil {
					endSetup()
					msg := msgSSEStallReloadFailed(engine.DisplayName)
					stream.emit(pluginapi.EngineTurnEvent{Kind: "warning", Text: msg})
					return promptRes, nil, true, msg
				}
			}
			*unregPtr = newUnreg
			endSetup()

			if optOut, optErr := applySessionOptions(turnCtx, applyOptionsInput{
				Engine:           engine,
				Hooks:            p.cfg.Hooks,
				Conn:             newEntry.Conn,
				SessionRes:       &estOut.Result.Session,
				LatestConfigOpts: stream.latestConfigOptions(),
				LatestModeID:     stream.latestModeID(),
				PreferredDefMode: defaultModeID,
				PermissionMode:   req.PermissionMode,
				ReadOnly:         req.ReadOnly,
				ModelID:          effectiveModelID,
				ThinkingEffort:   req.ThinkingEffort,
			}); optErr == nil {
				stream.setNativeAutoActive(optOut.ModeResult.NativeAutoActive)
			}

			*connPtr = newEntry.Conn
			stream.setCodec(newEntry.Conn.Codec())
			stream.setMCPBridge(newEntry.Conn.MCPBridge())
			stream.setBackgroundGuard(p.backgroundGuardFor(newEntry.Conn))
			rec.mu.Lock()
			rec.conn = newEntry.Conn
			rec.mu.Unlock()
			stateMu.Lock()
			currentConn = newEntry.Conn
			stateMu.Unlock()
		}

		if !waitContextDelay(turnCtx, stallBackoffDuration(p.opts.StallBackoffs, attemptNum)) {
			return promptRes, context.Canceled, false, ""
		}
		if rec.wasCancelled() || outerCtx.Err() != nil {
			return promptRes, context.Canceled, false, ""
		}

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
	}
}

func (p *Plugin) cleanupStalledAttempt(
	turnCtx context.Context,
	pool *acpkit.SharedServerPool,
	profileKey, turnID, nativeSessionID string,
	attemptDone <-chan struct{},
	conn *acpkit.Connection,
) {
	softCtx, softCancel := context.WithTimeout(turnCtx, acpkit.CancelWriteTimeout)
	defer softCancel()
	var res acpkit.CancelResult
	if pool != nil {
		res = pool.CancelSessionWithCascade(softCtx, profileKey, nativeSessionID, attemptDone, acpkit.CancelWriteTimeout)
	} else if conn != nil {
		res = conn.CancelWithGrace(softCtx, nativeSessionID, attemptDone, acpkit.CancelWriteTimeout)
	}
	if !res.Converged() && pool != nil && p.otherActiveTurnsOnProfile(profileKey, turnID) == 0 {
		pool.Retire(profileKey, acpkit.CloseReasonSSEStallRecovery)
	}
}

func waitContextDelay(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func (p *Plugin) classifyTurnError(err error, sshEnvVar, cwd string) pluginapi.EngineTurnResult {
	if err == nil {
		return pluginapi.EngineTurnResult{StopReason: "done"}
	}
	if errors.Is(err, context.Canceled) {
		return pluginapi.EngineTurnResult{StopReason: "aborted"}
	}
	if acpkit.IsDirectoryNotTrustedError(err) {
		return pluginapi.EngineTurnResult{
			StopReason:   "error",
			ErrorMessage: acpkit.FormatDirectoryNotTrustedHint(err, cwd),
		}
	}
	if p.cfg.Hooks.FormatError != nil {
		if formatted, isAuth, handled := p.cfg.Hooks.FormatError(err, sshEnvVar, cwd); handled {
			if isAuth {
				p.setAuthWarning(formatted)
			}
			return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: formatted}
		}
	}
	msg := RedactVerificationTokens(err.Error())
	cat := acpkit.ClassifyErrorWithDialect(err, 0, p.cfg.Engine.Dialect)
	if cat == acpkit.ErrCatAuthRequired || (p.cfg.Hooks.IsFatalAuthError != nil && p.cfg.Hooks.IsFatalAuthError(err)) {
		guidance := p.cfg.Engine.FormatAuthError(msg)
		p.setAuthWarning(guidance)
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: guidance}
	}
	return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: msg}
}

func (p *Plugin) setAuthWarning(warning string) {
	p.mu.Lock()
	p.authWarning = warning
	p.mu.Unlock()
}

func mapStopReason(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "cancelled", "canceled", "aborted":
		return "aborted"
	case "max_tokens", "max_turns":
		return "max_turns"
	case "error", "refusal":
		return "error"
	default:
		return "done"
	}
}
