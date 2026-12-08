// engine_turn.go 实现 Antigravity 引擎回合动作路由（default/oneshot/title/compact/fork）与主回合调度：
// 进程池复用、会话恢复/建连、Plan 模式与配置项下发、#3501 验证续跑、标准真实用量上报与会话持久化。
// 严格禁止轮末自动刷配额、禁止拿 context_estimate 冒充 InputTokens、禁止任何本地磁盘爬取。
package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func (p *Plugin) runTurn(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
	p.bindHost(run.Host)
	return p.router.Dispatch(ctx, run)
}

func (p *Plugin) runStandardTurn(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
	req := run.Request
	if cmdName := leadingSlashCommandName(req.Text); cmdName != "" && antigravity.IsWithheldCommand(cmdName) {
		return pluginapi.EngineTurnResult{
			StopReason:   "error",
			ErrorMessage: fmt.Sprintf("命令 /%s 在 Plume 内不可用，请在终端执行 `%s` 管理登录态。", cmdName, antigravity.AgyLoginCommand),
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
	return res, nil
}

func (p *Plugin) runOneshotTurn(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
	req := run.Request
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

	res, err := antigravity.RunOneshot(ctx, antigravity.OneshotOptions{
		Bridge:             p.bridge,
		OverridePath:       settings.OverridePath,
		ModelID:            req.ModelID,
		Prompt:             req.Text,
		SystemPromptAppend: req.SystemPromptAppend,
		ClientName:         PluginID,
		ClientVersion:      PluginVersion,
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
		out := p.classifyTurnError(err, cli.SSHEnvVar)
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
		out.CacheWriteTokens = res.Usage.CachedWriteToken
	}
	return sanitizeTurnResult(out), nil
}

func (p *Plugin) runForkTurn(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
	req := run.Request
	_, err := p.ForkSession(ctx, run.Host, ForkSessionInput{
		SourceSessionID: req.SourceSessionID,
		TargetSessionID: req.SessionID,
		CWD:             req.CWD,
		KeepTurns:       req.KeepTurns,
		MCPServers:      req.MCPServers,
	})
	if err != nil {
		var perr *pluginapi.Error
		if errors.As(err, &perr) {
			return pluginapi.EngineTurnResult{}, perr
		}
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, nil
	}
	return pluginapi.EngineTurnResult{StopReason: "done"}, nil
}

func (p *Plugin) executeTurnAttempt(
	ctx context.Context,
	run pluginsdk.EngineTurnRun,
	settings NormalizedSettings,
	cli antigravity.VersionCheckResult,
	modelID string,
) (pluginapi.EngineTurnResult, bool) {
	req := run.Request
	pool, err := p.ensurePool(run.Host)
	if err != nil {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, false
	}

	canonicalCWD := CanonicalizeWorkspaceCWD(req.CWD)
	blockedRoots := MergeBlockedRoots(settings.ExtraBlockedRoots, cli.ProtectedDirs)
	sandboxMode, allowWrite, profileKey := computeTurnSandbox(settings, canonicalCWD, blockedRoots, req.ReadOnly)

	entry, err := pool.Acquire(ctx, profileKey, antigravity.BuildLaunchSpec(antigravity.LaunchOptions{
		OverridePath:   settings.OverridePath,
		CWDMode:        "isolated-empty",
		SandboxMode:    sandboxMode,
		AllowWriteDirs: allowWrite,
	}))
	if err != nil {
		return p.classifyTurnError(err, cli.SSHEnvVar), false
	}

	promptCtx, promptCancel := context.WithCancel(context.Background())
	defer promptCancel()
	interactCtx, interactCancel := context.WithCancel(promptCtx)
	defer interactCancel()
	effectivePermMode := EffectivePermissionMode(settings.PermissionPolicy, req.PermissionMode)
	promptDone := make(chan struct{})
	flight := newTurnFlight()
	rec := &activeTurnRecord{
		turnID:         req.TurnID,
		sessionID:      req.SessionID,
		profileKey:     profileKey,
		permissionMode: effectivePermMode,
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
	mcpServers := acpkit.ToHTTPMCPServers(req.MCPServers)
	mcpKeys := acpkit.CollectMCPServerKeys(req.MCPServers)
	mcpFP := acpkit.ComputeMCPFingerprint(req.MCPServers)
	sysDelivery := acpkit.ResolveSystemPromptDelivery(antigravity.DefaultDialect, &entry.InitResult, entry.Conn.ProtocolVersion(), req.SystemPromptAppend)

	stream := newTurnStreamState(promptCtx, run, antigravity.DefaultDialect, acpkit.PermissionEvalContext{
		Dialect:           antigravity.DefaultDialect,
		WorkspaceCWD:      canonicalCWD,
		PermissionMode:    effectivePermMode,
		ReadOnly:          req.ReadOnly,
		ExtraBlockedRoots: blockedRoots,
		TrustedMCPServers: acpkit.CollectMCPServerNames(req.MCPServers),
	})
	stream.interactCtx = interactCtx
	stream.cancelCheck = rec.wasCancelled
	stream.onCommandsUpdate = p.updateCachedSlashCommands
	defer stream.dispose()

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
	sessRes, isFirstTurn, err := establishSession(ctx, entry.Conn, persisted, sessCWD, canonicalCWD, mcpServers, mcpKeys, mcpFP, sysDelivery, req.ResetSession)
	if err != nil {
		close(promptDone)
		return p.classifyTurnError(err, cli.SSHEnvVar), false
	}
	rec.mu.Lock()
	rec.nativeSessionID = sessRes.SessionID
	rec.mu.Unlock()
	stream.seedPeakTokens(persistedPeak(persisted, isFirstTurn))

	unreg, err := pool.RegisterSession(profileKey, sessRes.SessionID, acpkit.SessionHandlers{
		OnSessionUpdate: stream.handleSessionUpdate,
		OnPermission:    stream.handlePermission,
		OnElicitation:   stream.handleElicitation,
		OnNotification:  stream.handleNotification,
	})
	endSetup()
	if err != nil {
		close(promptDone)
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, false
	}
	defer unreg()

	effectiveModelID := modelID
	if err := applySessionOptions(ctx, entry.Conn, &sessRes, req.ReadOnly, effectiveModelID, req.ThinkingEffort); err != nil {
		if antigravity.IsUnknownModelError(err.Error()) && effectiveModelID != "" {
			effectiveModelID = ""
			if fbErr := applySessionOptions(ctx, entry.Conn, &sessRes, req.ReadOnly, "", req.ThinkingEffort); fbErr != nil {
				close(promptDone)
				return p.classifyTurnError(fbErr, cli.SSHEnvVar), false
			}
		} else {
			close(promptDone)
			return p.classifyTurnError(err, cli.SSHEnvVar), false
		}
	}

	knownCmds := p.resolveKnownSlashCommands(ctx, run.Host)
	needBriefing := isFirstTurn || (persisted != nil && !persisted.BriefingDelivered)
	pendingReinject := persisted != nil && persisted.PendingCompactionReinject && !isFirstTurn
	prefixText, deliveredBriefing, consumedReinject := BuildContextPrefixText(
		req.Text, req.Briefing, sysDelivery.FallbackText, needBriefing, pendingReinject, knownCmds,
	)

	promptCaps := ResolvePromptCapabilities(&entry.InitResult)
	blocks, err := BuildPromptBlocksWithCaps(ctx, run.Host, req.Text, prefixText, req.Attachments, promptCaps, true)
	if err != nil {
		close(promptDone)
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, false
	}

	flight.startPrimary(promptCtx, entry.Conn, sessRes.SessionID, blocks)
	promptRes, promptErr := flight.waitAll(rec.wasCancelled, func() {
		stream.insertSteerBoundary()
	})

	if !rec.wasCancelled() {
		if verURL, needsVer := stream.verificationChallenge(promptErr); needsVer {
			stream.clearFatalError()
			promptRes, promptErr = p.handleVerificationRecovery(interactCtx, promptCtx, run, entry.Conn, sessRes.SessionID, verURL, promptRes, promptErr)
		}
	}
	close(promptDone)
	rec.mu.Lock()
	rec.closed = true
	rec.mu.Unlock()

	unreg()
	stream.finishAll()

	if promptErr != nil && !rec.wasCancelled() && !errors.Is(promptErr, context.Canceled) && antigravity.IsUnknownModelError(promptErr.Error()) && modelID != "" {
		return sanitizeTurnResult(pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: promptErr.Error()}), true
	}

	peakTokens := maxInt(stream.peakTokens(), persistedPeak(persisted, isFirstTurn))
	if stream.wasCompacted() {
		peakTokens = stream.peakTokens()
	}
	completedTurns := 0
	if persisted != nil && !isFirstTurn {
		completedTurns = persisted.CompletedTurns
	}
	if !rec.wasCancelled() && promptErr == nil && stream.fatalError() == "" && !errors.Is(promptErr, context.Canceled) {
		completedTurns++
	}
	nextState := acpkit.PersistedSessionState{
		NativeSessionID:           sessRes.SessionID,
		CanonicalCWD:              canonicalCWD,
		Poisoned:                  stream.isPoisoned(promptErr),
		ModelID:                   effectiveModelID,
		SupportsPlanMode:          acpkit.ResolveDesiredACPMode(&sessRes, true) == "plan",
		BriefingDelivered:         deliveredBriefing || (persisted != nil && persisted.BriefingDelivered && !isFirstTurn),
		PeakContextTokens:         peakTokens,
		PendingCompactionReinject: stream.pendingReinject(pendingReinject, consumedReinject),
		MCPFingerprint:            mcpFP,
		MCPServerKeys:             mcpKeys,
		CompletedTurns:            completedTurns,
		UpdatedAt:                 time.Now().UnixMilli(),
	}
	p.saveSessionState(req.SessionID, run.SessionStore(), nextState)

	if rec.wasCancelled() || errors.Is(promptErr, context.Canceled) {
		return sanitizeTurnResult(pluginapi.EngineTurnResult{
			StopReason: "aborted",
			Text:       stream.text(),
			Thinking:   stream.thinking(),
		}), false
	}
	if promptErr != nil {
		res := p.classifyTurnError(promptErr, cli.SSHEnvVar)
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
			out.ErrorMessage = "Antigravity 配额已耗尽或模型拒绝了本次请求，请稍后重试或切换模型。"
		} else {
			out.ErrorMessage = "Antigravity 执行失败并中止了本轮回复。"
		}
	}
	// 严禁拿 context_estimate 冒充 InputTokens：仅当 session/prompt 回传真实 Usage 时才填充真实用量字段。
	if promptRes.Usage != nil {
		out.InputTokens = promptRes.Usage.InputTokens
		out.OutputTokens = promptRes.Usage.OutputTokens
		out.CacheReadTokens = promptRes.Usage.CachedReadTokens
		out.CacheWriteTokens = promptRes.Usage.CachedWriteToken
	}
	return sanitizeTurnResult(out), false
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
		Question:    "Antigravity 触发了 Google 账号安全验证（#3501）。请点击下方按钮在浏览器完成验证，完成后点击「我已完成浏览器验证，继续任务」自动续跑当前会话。",
		Options:     []string{"我已完成浏览器验证，继续任务", "取消"},
		ActionURL:   actionURL,
		ActionLabel: "打开 Google 验证页面",
	})
	if askErr != nil || !ans.Answered || ans.Declined || ans.Skipped || strings.Contains(ans.Answer, "取消") {
		return origRes, context.Canceled
	}
	return conn.SessionPrompt(promptCtx, nativeSessionID, []acpkit.ContentBlock{
		{Type: "text", Text: antigravity.VerificationResumePrompt},
	}, 0)
}

func (p *Plugin) classifyTurnError(err error, sshEnvVar string) pluginapi.EngineTurnResult {
	if err == nil {
		return pluginapi.EngineTurnResult{StopReason: "done"}
	}
	if errors.Is(err, context.Canceled) {
		return pluginapi.EngineTurnResult{StopReason: "aborted"}
	}
	msg := antigravity.RedactVerificationTokens(err.Error())
	if antigravity.IsUnauthorizedError(err) {
		guidance := antigravity.BuildAuthGuidance(sshEnvVar)
		p.mu.Lock()
		p.authWarning = guidance
		p.mu.Unlock()
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: guidance}
	}
	return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: msg}
}

func (p *Plugin) registerActiveTurn(rec *activeTurnRecord) {
	p.mu.Lock()
	p.activeTurns[rec.turnID] = rec
	p.mu.Unlock()
}

func (p *Plugin) unregisterActiveTurn(turnID string) {
	p.mu.Lock()
	delete(p.activeTurns, turnID)
	p.mu.Unlock()
}

func (r *activeTurnRecord) wasCancelled() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cancelRequested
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
