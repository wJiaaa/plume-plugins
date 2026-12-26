// engine_turn.go 实现单引擎 ACP 回合动作路由（default/oneshot/title/compact/fork）与主回合调度：
// 连接池复用、回放防污染建联、原会话失效回落告警、首轮真实模型目录热替换、模式/配置项下发、
// 断连自动续连与 SSE 静默看门狗恢复、可选验证续跑钩子、标准真实用量上报与会话持久化。
package acpruntime

import (
	"context"
	"errors"
	"fmt"
	"strings"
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
		TurnContext:        req.TurnContext,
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
		norm := acpkit.NormalizePromptUsage(res.Usage)
		out.InputTokens = norm.InputTokens
		out.OutputTokens = norm.OutputTokens
		out.CacheReadTokens = norm.CacheReadTokens
		out.CacheWriteTokens = norm.CacheWriteTokens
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
		procPID:        entry.PID,
		procBaselineCh: p.startDescendantBaseline(entry.PID),
		bgGuard:        p.backgroundGuardFor(entry.Conn),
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

	var (
		sessCWD          string
		estOut           establishSessionOutcome
		sessRes          acpkit.SessionNewResult
		isNewSession     bool
		unreg            func()
		optOut           applyOptionsOutcome
		effectiveModelID string
	)
	defer func() {
		if unreg != nil {
			unreg()
		}
	}()

	reacquireAfterSetupDisconnect := func() bool {
		if unreg != nil {
			unreg()
			unreg = nil
		}
		pool.Retire(profileKey, acpkit.CloseReasonDisconnectRecovery)
		nextEntry, acqErr := pool.Acquire(ctx, profileKey, engine.ProcessSpec(settings.OverridePath, canonicalCWD))
		if acqErr != nil || nextEntry == nil || nextEntry.Conn == nil {
			return false
		}
		entry = nextEntry
		sysDelivery = ResolveSystemPromptDelivery(engine.Dialect, &entry.InitResult, req.SystemPromptAppend)
		rec.mu.Lock()
		rec.conn = entry.Conn
		rec.procPID = entry.PID
		rec.procBaselineCh = p.startDescendantBaseline(entry.PID)
		rec.bgGuard = p.backgroundGuardFor(entry.Conn)
		rec.mu.Unlock()
		stream.setCodec(entry.Conn.Codec())
		stream.setMCPBridge(entry.Conn.MCPBridge())
		stream.setBackgroundGuard(p.backgroundGuardFor(entry.Conn))
		return true
	}

	for setupAttempt := 0; ; setupAttempt++ {
		endSetup, setupErr := pool.BeginSessionSetup(profileKey)
		if setupErr != nil {
			if setupAttempt == 0 && p.canRetrySetupDisconnect(ctx, rec, settings, profileKey, req.TurnID, setupErr, entry.Conn, stream) && reacquireAfterSetupDisconnect() {
				continue
			}
			close(promptDone)
			return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: setupErr.Error()}, false
		}

		sessCWD = canonicalCWD
		if sessCWD == "" {
			sessCWD = entry.TempDir
		}
		estOut, err = establishSession(ctx, establishSessionParams{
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
			endSetup()
			if setupAttempt == 0 && p.canRetrySetupDisconnect(ctx, rec, settings, profileKey, req.TurnID, err, entry.Conn, stream) && reacquireAfterSetupDisconnect() {
				continue
			}
			close(promptDone)
			return p.classifyTurnError(err, cli.SSHEnvVar, canonicalCWD), false
		}
		sessRes = estOut.Result.Session
		isNewSession = estOut.Result.Action == "created"
		rec.mu.Lock()
		rec.nativeSessionID = sessRes.SessionID
		rec.mu.Unlock()
		stream.nativeSessionID = sessRes.SessionID
		stream.seedPeakTokens(persistedPeak(persisted, isNewSession))

		unreg = estOut.Unregister
		if !estOut.PreRegistered {
			unreg, err = pool.RegisterSession(profileKey, sessRes.SessionID, handlers)
		}
		endSetup()
		if err != nil {
			if setupAttempt == 0 && p.canRetrySetupDisconnect(ctx, rec, settings, profileKey, req.TurnID, err, entry.Conn, stream) && reacquireAfterSetupDisconnect() {
				continue
			}
			close(promptDone)
			return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, false
		}
		if g := stream.backgroundGuard(); g != nil {
			g.OnTurnStart(sessRes.SessionID)
		}

		p.rememberSessionProfile(req.SessionID, profileKey)

		p.ingestSessionDiscoveredModels(ctx, run.Host, cli, sessRes, stream.latestConfigOptions())

		var optErr error
		optOut, optErr = applySessionOptions(ctx, applyOptionsInput{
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
		effectiveModelID = optOut.EffectiveModelID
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
				if setupAttempt == 0 && p.canRetrySetupDisconnect(ctx, rec, settings, profileKey, req.TurnID, optErr, entry.Conn, stream) && reacquireAfterSetupDisconnect() {
					continue
				}
				close(promptDone)
				return p.classifyTurnError(optErr, cli.SSHEnvVar, canonicalCWD), false
			}
		}
		break
	}
	stream.setNativeAutoActive(optOut.ModeResult.NativeAutoActive)
	if w := p.knownContextWindow(effectiveModelID); w > 0 {
		stream.seedContextWindow(w)
	}

	knownCmds := p.resolveKnownSlashCommands()
	effectiveUserText := resolveEffectiveTurnUserText(req)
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
	if !isNewSession && !req.ResetSession && settings.AutoCompactEnabled && !strings.HasPrefix(strings.TrimSpace(effectiveUserText), "/") {
		if rpcMethod, slashCmd, canCompact := supportsCompactionDialect(engine.Dialect); canCompact {
			prevPeak := persistedPeak(persisted, false)
			win := p.knownContextWindow(effectiveModelID)
			if shouldAutoCompactBeforeTurn(settings.AutoCompactEnabled, settings.AutoCompactThresholdPct, prevPeak, win) {
				compacted, cmpErr := p.runPreTurnAutoCompact(promptCtx, entry.Conn, sessRes.SessionID, rpcMethod, slashCmd, stream)
				if rec.wasCancelled() || errors.Is(cmpErr, context.Canceled) {
					close(promptDone)
					rec.mu.Lock()
					rec.closed = true
					rec.mu.Unlock()
					return SanitizeTurnResult(pluginapi.EngineTurnResult{StopReason: "aborted"}), false
				}
				if cmpErr != nil {
					stream.emit(pluginapi.EngineTurnEvent{
						Kind: "warning",
						Text: msgAutoCompactFailed(engine.DisplayName, cmpErr.Error()),
					})
				} else if compacted {
					pendingReinject = true
				}
			}
		}
	}
	maxBriefingTokens := 0
	if win := p.knownContextWindow(effectiveModelID); win > 0 {
		maxBriefingTokens = max(2048, win/4)
	}
	maxBriefingBytes := computeBriefingByteBudget(engine.PromptBudgetBytes, p.cfg.Hooks.PreprocessPrompt != nil, req.SystemPromptAppend+"\n"+req.TurnContext, effectiveUserText)
	assembled := AssembleTurnPrompt(enginekit.PromptAssemblyInput{
		UserText:                      effectiveUserText,
		Briefing:                      req.Briefing,
		SystemPromptAppend:            req.SystemPromptAppend,
		TurnContext:                   req.TurnContext,
		PreviousSystemPromptAppend:    prevSysText,
		PreviousSystemPromptHash:      prevSysHash,
		ResetSession:                  req.ResetSession,
		IsNewSession:                  isNewSession,
		BriefingAlreadyDelivered:      briefingAlreadyDelivered,
		PendingSystemReinject:         pendingReinject,
		SystemPromptSupportedNatively: sysDelivery.V2Param != nil || len(sysDelivery.SessionMeta) > 0,
		MaxBriefingBytes:              maxBriefingBytes,
		MaxBriefingTokens:             maxBriefingTokens,
	}, p.cfg.Hooks.DefuseSlash, knownCmds)
	prefixText := assembled.PrefixText
	deliveredBriefing := assembled.DeliveredBriefing
	consumedReinject := assembled.ConsumedReinject

	promptCaps := ResolvePromptCapabilities(&entry.InitResult)
	blocks, err := BuildPromptBlocksWithOptions(ctx, PromptBuildOptions{
		Host:              run.Host,
		UserText:          effectiveUserText,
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

	rebuiltFromLostSession := estOut.Result.FallbackFromRecovery ||
		(persisted != nil && persisted.Poisoned && strings.TrimSpace(persisted.NativeSessionID) != "")
	if rebuiltFromLostSession && !req.ResetSession && isNewSession {
		stream.emit(pluginapi.EngineTurnEvent{
			Kind: "warning",
			Text: msgSessionFallbackRebuilt(engine.DisplayName, deliveredBriefing),
		})
	}

	currentConn := entry.Conn
	currentSessID := sessRes.SessionID
	promptRes, promptErr, stalled, stallMsg := p.runPromptWithRecovery(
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
	// 仅在回合成功或已有实时流式推进时标记新注入的 Briefing 已送达，防止新建会话首帧写败后下次续聊丢失摘要。
	nextBriefingDelivered := briefingAlreadyDelivered || turnSucceeded || (deliveredBriefing && stream.hasLiveProgress())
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
		norm := acpkit.NormalizePromptUsage(promptRes.Usage)
		out.InputTokens = norm.InputTokens
		out.OutputTokens = norm.OutputTokens
		out.CacheReadTokens = norm.CacheReadTokens
		out.CacheWriteTokens = norm.CacheWriteTokens
	}
	return SanitizeTurnResult(out), false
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
