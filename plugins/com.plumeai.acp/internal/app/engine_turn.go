// engine_turn.go 实现 5 槽位 ACP 引擎回合动作路由（default/oneshot/title/compact/fork）与主回合调度：
// 按引擎独立连接池复用、回放防污染建联、首轮真实模型目录热替换、模式/Autopilot/配置项下发、
// #3501 验证续跑、标准真实用量上报（绝不伪造 InputTokens）与按 engineID 隔离的会话持久化。
package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/presets"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func resolvePresetForRequest(engineID string) (presets.Preset, error) {
	id := strings.ToLower(strings.TrimSpace(engineID))
	if id == "" {
		return presets.Default(), nil
	}
	p, ok := presets.ByID(id)
	if !ok {
		return presets.Preset{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, fmt.Sprintf("unsupported ACP engine %q", engineID))
	}
	return p, nil
}

func isCommandWithheldByPreset(preset presets.Preset, cmdName string) bool {
	norm := strings.ToLower(strings.TrimLeft(strings.TrimSpace(cmdName), "/"))
	if norm == "" {
		return false
	}
	if preset.Dialect == nil {
		return antigravity.IsWithheldCommand(norm)
	}
	kept := preset.Dialect.FilterSlashCommands([]acpkit.SlashCommand{{Name: norm}})
	return len(kept) == 0
}

func (p *Plugin) runTurn(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
	p.bindHost(run.Host)
	return p.router.Dispatch(ctx, run)
}

func (p *Plugin) runStandardTurn(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
	req := run.Request
	preset, err := resolvePresetForRequest(req.EngineID)
	if err != nil {
		return pluginapi.EngineTurnResult{}, err
	}
	if cmdName := leadingSlashCommandName(req.Text); cmdName != "" && isCommandWithheldByPreset(preset, cmdName) {
		return pluginapi.EngineTurnResult{
			StopReason:   "error",
			ErrorMessage: msgWithheldSlashCommand(cmdName, preset.AuthGuide),
		}, nil
	}

	settings := p.getSettings(ctx, run.Host)
	overridePath := settings.OverridePathFor(preset.ID)
	cli, err := p.checkCLIVersionFor(ctx, run.Host, preset, overridePath, false)
	if err != nil {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, nil
	}
	if !cli.Found || !cli.Supported {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: cli.Error}, nil
	}

	res, retryDefaultModel := p.executeTurnAttempt(ctx, run, preset, settings, cli, req.ModelID)
	if retryDefaultModel && req.ModelID != "" && ctx.Err() == nil {
		res, _ = p.executeTurnAttempt(ctx, run, preset, settings, cli, "")
	}
	if preset.ID == presets.EngineAntigravity && res.StopReason != "aborted" && res.StopReason != "stalled" {
		p.scheduleAutoUsageRefreshAfterTurn(ctx, run.Host, res.StopReason == "done")
	}
	return res, nil
}

func (p *Plugin) runOneshotTurn(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
	req := run.Request
	preset, err := resolvePresetForRequest(req.EngineID)
	if err != nil {
		return pluginapi.EngineTurnResult{}, err
	}
	if preset.KeepsEverySession {
		return pluginapi.EngineTurnResult{}, pluginapi.NewError(
			pluginapi.CodeUnsupported,
			fmt.Sprintf("%s keeps every session on disk and does not support temporary oneshot sessions", preset.DisplayName),
		)
	}
	if strings.TrimSpace(req.Text) == "" {
		return pluginapi.EngineTurnResult{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "action=oneshot requires non-empty text")
	}

	settings := p.getSettings(ctx, run.Host)
	overridePath := settings.OverridePathFor(preset.ID)
	cli, err := p.checkCLIVersionFor(ctx, run.Host, preset, overridePath, false)
	if err != nil {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, nil
	}
	if !cli.Found || !cli.Supported {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: cli.Error}, nil
	}

	probeSpec := preset.BuildProbeProcessSpec(overridePath)
	res, err := antigravity.RunOneshot(ctx, antigravity.OneshotOptions{
		OverridePath:       overridePath,
		ProcessSpec:        &probeSpec,
		Dialect:            preset.Dialect,
		ClientCapabilities: preset.BuildClientCapabilities(),
		ModelID:            req.ModelID,
		Prompt:             req.Text,
		SystemPromptAppend: req.SystemPromptAppend,
		ClientName:         PluginID,
		ClientVersion:      PluginVersion,
		Spawn:              p.spawnProcessFn(),
		OnTextDelta: func(chunk string) {
			if run.Host != nil && chunk != "" {
				_ = run.Emit(ctx, sanitizeTurnEvent(pluginapi.EngineTurnEvent{Kind: "text", Text: chunk}))
			}
		},
	})
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return sanitizeTurnResult(pluginapi.EngineTurnResult{StopReason: "aborted", Text: res.Text}), nil
		}
		out := p.classifyTurnError(preset, err, cli.SSHEnvVar, req.CWD)
		out.Text = res.Text
		return sanitizeTurnResult(out), nil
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
	return sanitizeTurnResult(out), nil
}

func (p *Plugin) executeTurnAttempt(
	ctx context.Context,
	run pluginsdk.EngineTurnRun,
	preset presets.Preset,
	settings NormalizedSettings,
	cli antigravity.VersionCheckResult,
	modelID string,
) (pluginapi.EngineTurnResult, bool) {
	req := run.Request
	pool, err := p.ensurePoolFor(preset)
	if err != nil {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, false
	}

	overridePath := settings.OverridePathFor(preset.ID)
	canonicalCWD := CanonicalizeWorkspaceCWD(req.CWD)
	extraRoots := NormalizeExtraRoots(canonicalCWD, req.ExtraRoots)
	launchFP := preset.LaunchConfigFingerprint(cli.Fingerprint, overridePath)
	profileKey := BuildProfileKey(preset.ID, launchFP, canonicalCWD, extraRoots)

	entry, err := pool.Acquire(ctx, profileKey, preset.BuildProcessSpec(overridePath, canonicalCWD))
	if err != nil {
		return p.classifyTurnError(preset, err, cli.SSHEnvVar, canonicalCWD), false
	}

	promptCtx, promptCancel := context.WithCancel(context.Background())
	defer promptCancel()
	interactCtx, interactCancel := context.WithCancel(promptCtx)
	defer interactCancel()
	promptDone := make(chan struct{})
	flight := newTurnFlight()
	rec := &activeTurnRecord{
		turnID:         req.TurnID,
		engineID:       preset.ID,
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

	persisted := p.loadSessionState(ctx, preset.ID, req.SessionID, run.SessionStore())
	sysDelivery := ResolveSystemPromptDelivery(preset.Dialect, &entry.InitResult, req.SystemPromptAppend)

	stream := newTurnStreamState(promptCtx, run, preset, acpkit.ApprovalBridgeContext{
		Dialect:      preset.Dialect,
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
	stream.seedContextWindow(p.knownContextWindowFor(preset.ID, modelID))
	stream.onCommandsUpdate = func(cmds []acpkit.SlashCommand) {
		p.updateCachedSlashCommandsFor(preset.ID, preset.Dialect, cmds)
	}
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
	estOut, err := establishSessionForPreset(ctx, establishSessionParams{
		Preset:       preset,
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
		return p.classifyTurnError(preset, err, cli.SSHEnvVar, canonicalCWD), false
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

	p.rememberSessionProfile(preset.ID, req.SessionID, profileKey)

	// 首轮真实 session/new 返回完整模型列表后，立即回写该引擎缓存并通知宿主热替换菜单（破除 Gemini/Qwen < 1.0 合成模型占位）。
	p.ingestSessionDiscoveredModels(ctx, run.Host, preset, cli, sessRes, stream.latestConfigOptions())

	optOut, optErr := applySessionOptionsForPreset(ctx, applyOptionsInput{
		Preset:           preset,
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
		if isModelRejectedErr(optErr) {
			if preset.ID == presets.EngineAntigravity && modelID != "" && antigravity.IsUnknownModelError(optErr.Error()) {
				fbOut, fbErr := applySessionOptionsForPreset(ctx, applyOptionsInput{
					Preset:           preset,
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
					return p.classifyTurnError(preset, fbErr, cli.SSHEnvVar, canonicalCWD), false
				}
				optOut = fbOut
				effectiveModelID = ""
			} else {
				// 模型被拒时严格保留既有 NativeSessionID 且绝不标 Poisoned，供用户切换合法模型后无缝继续会话。
				if persisted != nil && persisted.NativeSessionID != "" {
					preserved := *persisted
					preserved.Poisoned = false
					preserved.UpdatedAt = p.now().UnixMilli()
					p.saveSessionState(preset.ID, req.SessionID, run.SessionStore(), preserved)
				} else if sessRes.SessionID != "" {
					p.saveSessionState(preset.ID, req.SessionID, run.SessionStore(), acpkit.PersistedSessionState{
						EngineID:                preset.ID,
						LaunchConfigFingerprint: launchFP,
						NativeSessionID:         sessRes.SessionID,
						CanonicalCWD:            canonicalCWD,
						AdditionalDirectories:   extraRoots,
						Poisoned:                false,
						SupportsPlanMode:        preset.SupportsPlanMode,
						MCPFingerprint:          acpkit.ComputeMCPFingerprint(req.MCPServers),
						MCPServerKeys:           acpkit.CollectMCPServerKeys(req.MCPServers),
						UpdatedAt:               p.now().UnixMilli(),
					})
				}
				close(promptDone)
				return p.classifyTurnError(preset, optErr, cli.SSHEnvVar, canonicalCWD), false
			}
		} else {
			close(promptDone)
			return p.classifyTurnError(preset, optErr, cli.SSHEnvVar, canonicalCWD), false
		}
	}
	stream.setNativeAutoActive(optOut.ModeResult.NativeAutoActive)
	if w := p.knownContextWindowFor(preset.ID, effectiveModelID); w > 0 {
		stream.seedContextWindow(w)
	}

	knownCmds := p.resolveKnownSlashCommandsFor(ctx, run.Host, preset.ID)
	briefingAlreadyDelivered := !isNewSession && persisted != nil && persisted.BriefingDelivered
	pendingReinject := persisted != nil && persisted.PendingCompactionReinject && !isNewSession
	prevSysHash := ""
	if persisted != nil && !isNewSession {
		prevSysHash = persisted.SystemPromptHash
	}
	prevSysText := ""
	if !isNewSession {
		prevSysText = p.lastSystemPromptFor(preset.ID, req.SessionID)
	}
	assembled := AssembleTurnPromptForPreset(enginekit.PromptAssemblyInput{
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
	}, preset.ApplyAntigravityPromptRules, knownCmds)
	prefixText := assembled.PrefixText
	deliveredBriefing := assembled.DeliveredBriefing
	consumedReinject := assembled.ConsumedReinject

	promptCaps := ResolvePromptCapabilities(&entry.InitResult)
	blocks, err := BuildPromptBlocksWithOptions(ctx, PromptBuildOptions{
		Host:                        run.Host,
		UserText:                    req.Text,
		PrefixText:                  prefixText,
		Attachments:                 req.Attachments,
		Caps:                        promptCaps,
		IsUserMessage:               true,
		ApplyAntigravityPromptRules: preset.ApplyAntigravityPromptRules,
		LinksFileMentions:           preset.LinksFileMentions,
		CanonicalCWD:                canonicalCWD,
		ExtraRoots:                  extraRoots,
	})
	if err != nil {
		close(promptDone)
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, false
	}

	currentConn := entry.Conn
	currentSessID := sessRes.SessionID
	promptRes, promptErr, stalled, stallMsg := p.runPromptWithStallWatchdog(
		ctx, promptCtx, run, preset, settings, pool, profileKey, launchFP,
		canonicalCWD, extraRoots, sessCWD, sysDelivery, effectiveModelID, estOut.Result.DefaultModeID,
		rec, stream, handlers, &currentConn, &unreg, currentSessID, blocks,
	)

	if !stalled && !rec.wasCancelled() && preset.ID == presets.EngineAntigravity {
		if verURL, needsVer := stream.verificationChallenge(promptErr); needsVer {
			stream.clearFatalError()
			promptRes, promptErr = p.handleVerificationRecovery(interactCtx, promptCtx, run, currentConn, currentSessID, verURL, promptRes, promptErr)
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
		preset.ID == presets.EngineAntigravity && antigravity.IsUnknownModelError(promptErr.Error()) && modelID != "" {
		return sanitizeTurnResult(pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: promptErr.Error()}), true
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
		completedTurns++
		if g := stream.backgroundGuard(); g != nil {
			g.OnCleanTurnEnd(currentSessID)
		}
	} else if rec.wasCancelled() {
		if g := stream.backgroundGuard(); g != nil {
			g.MarkTurnClearOnNextStart(currentSessID)
		}
	}
	// 新会话 Turn 1 成功即标记 BriefingDelivered=true，同时持久化动态 SystemPromptAppend 摘要与内存原文供 Turn 2+ 增量计算。
	nextBriefingDelivered := deliveredBriefing || briefingAlreadyDelivered || turnSucceeded
	nextSysHash := prevSysHash
	if turnSucceeded {
		nextSysHash = assembled.NextSystemPromptHash
		p.rememberSystemPrompt(preset.ID, req.SessionID, assembled.NextSystemPromptAppend)
	}
	nextState := acpkit.PersistedSessionState{
		EngineID:                  preset.ID,
		LaunchConfigFingerprint:   launchFP,
		NativeSessionID:           currentSessID,
		CanonicalCWD:              canonicalCWD,
		AdditionalDirectories:     extraRoots,
		Poisoned:                  !stalled && stream.isPoisoned(promptErr),
		ModelID:                   effectiveModelID,
		SupportsPlanMode:          preset.SupportsPlanMode && (optOut.ModeResult.PlanActive || acpkit.ResolveDesiredACPMode(&sessRes, acpkit.ResolveModeOptions{Dialect: preset.Dialect, ReadOnly: true}).PlanActive),
		BriefingDelivered:         nextBriefingDelivered,
		SystemPromptHash:          nextSysHash,
		PeakContextTokens:         peakTokens,
		PendingCompactionReinject: stream.pendingReinject(pendingReinject, consumedReinject),
		MCPFingerprint:            acpkit.ComputeMCPFingerprint(req.MCPServers),
		MCPServerKeys:             acpkit.CollectMCPServerKeys(req.MCPServers),
		CompletedTurns:            completedTurns,
		UpdatedAt:                 p.now().UnixMilli(),
	}
	p.saveSessionState(preset.ID, req.SessionID, run.SessionStore(), nextState)

	if rec.wasCancelled() || errors.Is(promptErr, context.Canceled) {
		return sanitizeTurnResult(pluginapi.EngineTurnResult{
			StopReason: "aborted",
			Text:       stream.text(),
			Thinking:   stream.thinking(),
		}), false
	}
	if stalled {
		return sanitizeTurnResult(pluginapi.EngineTurnResult{
			StopReason:   "stalled",
			ErrorMessage: stallMsg,
			Text:         stream.text(),
			Thinking:     stream.thinking(),
		}), false
	}
	if promptErr != nil {
		res := p.classifyTurnError(preset, promptErr, cli.SSHEnvVar, canonicalCWD)
		res.Text = stream.text()
		res.Thinking = stream.thinking()
		return sanitizeTurnResult(res), false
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
			out.ErrorMessage = msgEngineRefusal(preset.DisplayName)
		} else {
			out.ErrorMessage = msgEngineTurnFailed(preset.DisplayName)
		}
	}
	// 严禁拿 context_estimate 冒充 InputTokens：仅当 session/prompt 回传真实 Usage 时才填充真实用量字段。
	if promptRes.Usage != nil {
		out.InputTokens = promptRes.Usage.InputTokens
		out.OutputTokens = promptRes.Usage.OutputTokens
		out.CacheReadTokens = promptRes.Usage.CachedReadTokens
		out.CacheWriteTokens = promptRes.Usage.CachedWriteTokens
	}
	return sanitizeTurnResult(out), false
}

func (p *Plugin) runPromptWithStallWatchdog(
	outerCtx context.Context,
	turnCtx context.Context,
	run pluginsdk.EngineTurnRun,
	preset presets.Preset,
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
	overridePath := settings.OverridePathFor(preset.ID)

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
			bgScope := antigravity.BackgroundGuardNone
			if g := stream.backgroundGuard(); g != nil {
				bgScope = g.Scope(nativeSessionID)
			}
			var ws acpkit.WriteStateSnapshot
			if conn != nil {
				ws = conn.WriteState()
			}
			return stallProbeState{
				EngineID:            preset.ID,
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
			msg := msgSSEStallExhausted(settings.SSEStallMaxRetries)
			stream.emit(pluginapi.EngineTurnEvent{Kind: "warning", Text: msg})
			return promptRes, nil, true, msg
		}

		// triggered == stallActionTriggerRecovery
		stateMu.Lock()
		recoveryAttempts++
		attemptNum := recoveryAttempts
		stateMu.Unlock()

		stream.emit(pluginapi.EngineTurnEvent{
			Kind:        "retry",
			Attempt:     attemptNum,
			MaxAttempts: settings.SSEStallMaxRetries,
			Text:        msgSSEStallRecovering(attemptNum, settings.SSEStallMaxRetries),
		})

		// 第一步：优先温和软取消当前会话，若子进程回到 idle 则零干扰直接续跑。
		softCtx, softCancel := context.WithTimeout(turnCtx, acpkit.CancelWriteTimeout)
		cancelRes := pool.CancelSessionWithCascade(softCtx, profileKey, nativeSessionID, attemptDone, acpkit.CancelWriteTimeout)
		softCancel()
		if rec.wasCancelled() || outerCtx.Err() != nil {
			return promptRes, context.Canceled, false, ""
		}

		if !cancelRes.Converged() {
			// 共享进程上存在其他活跃回合时严禁强杀子进程，安全止损并发 warning。
			if p.otherActiveTurnsOnProfile(profileKey, req.TurnID) > 0 {
				stream.emit(pluginapi.EngineTurnEvent{Kind: "warning", Text: msgSSEStallSharedProcSkip})
				return promptRes, nil, true, msgSSEStallSharedProcSkip
			}

			if *unregPtr != nil {
				(*unregPtr)()
				*unregPtr = nil
			}
			pool.Retire(profileKey, acpkit.CloseReasonSSEStallRecovery)

			newEntry, acqErr := pool.Acquire(turnCtx, profileKey, preset.BuildProcessSpec(overridePath, canonicalCWD))
			if rec.wasCancelled() || outerCtx.Err() != nil {
				return promptRes, context.Canceled, false, ""
			}
			if acqErr != nil || newEntry == nil || newEntry.Conn == nil {
				stream.emit(pluginapi.EngineTurnEvent{Kind: "warning", Text: msgSSEStallReloadFailed})
				return promptRes, nil, true, msgSSEStallReloadFailed
			}

			endSetup, setupErr := pool.BeginSessionSetup(profileKey)
			if setupErr != nil {
				stream.emit(pluginapi.EngineTurnEvent{Kind: "warning", Text: msgSSEStallReloadFailed})
				return promptRes, nil, true, msgSSEStallReloadFailed
			}
			reloadTarget := &acpkit.PersistedSessionState{
				EngineID:                preset.ID,
				LaunchConfigFingerprint: launchFP,
				NativeSessionID:         nativeSessionID,
				CanonicalCWD:            canonicalCWD,
				AdditionalDirectories:   extraRoots,
				Poisoned:                false,
				MCPFingerprint:          acpkit.ComputeMCPFingerprint(req.MCPServers),
				MCPServerKeys:           acpkit.CollectMCPServerKeys(req.MCPServers),
			}
			estOut, estErr := establishSessionForPreset(turnCtx, establishSessionParams{
				Preset:       preset,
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
			// 仅当严格成功恢复原原生会话时才允许续跑；若回退为新建空白会话则立即止损防丢失上下文。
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
				stream.emit(pluginapi.EngineTurnEvent{Kind: "warning", Text: msgSSEStallReloadFailed})
				return promptRes, nil, true, msgSSEStallReloadFailed
			}

			newUnreg := estOut.Unregister
			if !estOut.PreRegistered {
				var regErr error
				newUnreg, regErr = pool.RegisterSession(profileKey, nativeSessionID, handlers)
				if regErr != nil {
					endSetup()
					stream.emit(pluginapi.EngineTurnEvent{Kind: "warning", Text: msgSSEStallReloadFailed})
					return promptRes, nil, true, msgSSEStallReloadFailed
				}
			}
			*unregPtr = newUnreg
			endSetup()

			// 重连后按相同权限与模型参数重放会话配置。
			if optOut, optErr := applySessionOptionsForPreset(turnCtx, applyOptionsInput{
				Preset:           preset,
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

		// 短退避（随时响应用户 Stop），插入段落边界并用防重续接提示发起下一次尝试。
		if !waitContextDelay(turnCtx, stallBackoffDuration(p.opts.StallBackoffs, attemptNum)) {
			return promptRes, context.Canceled, false, ""
		}
		if rec.wasCancelled() || outerCtx.Err() != nil {
			return promptRes, context.Canceled, false, ""
		}

		stream.insertSteerBoundary()
		nextFlight := newTurnFlight()
		rec.mu.Lock()
		rec.flight = nextFlight
		rec.mu.Unlock()
		stateMu.Lock()
		currentFlight = nextFlight
		stateMu.Unlock()

		currentBlocks = []acpkit.ContentBlock{{Type: acpkit.ContentTypeText, Text: antigravity.SSEStallResumePrompt}}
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

func (p *Plugin) handleVerificationRecovery(
	interactCtx context.Context,
	promptCtx context.Context,
	run pluginsdk.EngineTurnRun,
	conn *acpkit.Connection,
	nativeSessionID string,
	verifiedURL string,
	origRes acpkit.PromptResult,
	origErr error,
) (acpkit.PromptResult, error) {
	actionURL := verifiedURL
	if actionURL == "" {
		actionURL = antigravity.GoogleVerificationHelpURL
	}
	ans, askErr := run.AskHuman(interactCtx, pluginsdk.AskHumanRequest{
		Question:    msgVerificationPrompt,
		Options:     []string{msgVerificationContinueOpt, msgVerificationCancelOpt},
		ActionURL:   actionURL,
		ActionLabel: msgVerificationActionLabel,
	})
	if askErr != nil || !ans.Answered || ans.Declined || ans.Skipped || strings.Contains(ans.Answer, msgVerificationCancelOpt) {
		return origRes, context.Canceled
	}
	return conn.RunPromptTurn(promptCtx, nativeSessionID, []acpkit.ContentBlock{
		{Type: "text", Text: antigravity.VerificationResumePrompt},
	}, nil, 0)
}

func (p *Plugin) classifyTurnError(preset presets.Preset, err error, sshEnvVar, cwd string) pluginapi.EngineTurnResult {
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
	msg := antigravity.RedactVerificationTokens(err.Error())
	if preset.ID == presets.EngineGemini {
		classified := presets.ClassifyGeminiError(msg)
		if strings.Contains(strings.ToLower(classified), "unauthorized") {
			p.setAuthWarningFor(preset.ID, classified)
		}
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: classified}
	}
	if preset.ID == presets.EngineOpenCode {
		msg = presets.FormatOpenCodeColdStartError(err)
	}
	cat := acpkit.ClassifyErrorWithDialect(err, 0, preset.Dialect)
	if cat == acpkit.ErrCatAuthRequired || (preset.ID == presets.EngineAntigravity && antigravity.IsUnauthorizedError(err)) {
		var guidance string
		if preset.ID == presets.EngineAntigravity {
			guidance = antigravity.BuildAuthGuidance(sshEnvVar)
		} else {
			guidance = preset.FormatAuthError(msg)
		}
		p.setAuthWarningFor(preset.ID, guidance)
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: guidance}
	}
	return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: msg}
}

func (p *Plugin) setAuthWarningFor(engineID, warning string) {
	p.mu.Lock()
	p.engineState(engineID).authWarning = warning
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
