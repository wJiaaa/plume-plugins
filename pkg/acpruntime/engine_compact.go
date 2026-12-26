// engine_compact.go 实现方言化上下文压缩（/compact、/compress、专属 RPC）、
// EstablishSession 回放隔离防污染、compaction_update.summary 双形态解码及自动标题回合。
package acpruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func supportsCompactionDialect(d acpkit.Dialect) (rpcMethod, slashCmd string, ok bool) {
	cd, has := d.(acpkit.CompactionDialect)
	if !has || cd == nil {
		return "", "", false
	}
	rpcMethod = strings.TrimSpace(cd.CompactMethod())
	slashCmd = strings.TrimSpace(cd.CompactSlashCommand())
	return rpcMethod, slashCmd, rpcMethod != "" || slashCmd != ""
}

func shouldAutoCompactBeforeTurn(enabled bool, thresholdPct, peakTokens, windowTokens int) bool {
	if !enabled || thresholdPct < MinAutoCompactThresholdPct || peakTokens <= 0 || windowTokens <= 0 {
		return false
	}
	return peakTokens*100 >= windowTokens*thresholdPct
}

func (p *Plugin) runPreTurnAutoCompact(
	promptCtx context.Context,
	conn *acpkit.Connection,
	nativeSessionID, rpcMethod, slashCmd string,
	stream *turnStreamState,
) (bool, error) {
	if conn == nil || strings.TrimSpace(nativeSessionID) == "" {
		return false, nil
	}
	stream.beginPreTurnCompact()
	var (
		rpcErr    error
		rpcDocSum string
	)
	if rpcMethod != "" {
		var rawResp json.RawMessage
		rawResp, rpcErr = conn.SessionCompact(promptCtx, nativeSessionID, nil, 180*time.Second)
		if rpcErr == nil && len(rawResp) > 0 {
			var doc map[string]any
			if json.Unmarshal(rawResp, &doc) == nil {
				rpcDocSum, _ = extractCompactionSummary(doc["summary"])
			}
		}
	} else {
		_, rpcErr = conn.RunPromptTurn(promptCtx, nativeSessionID, []acpkit.ContentBlock{
			{Type: "text", Text: slashCmd},
		}, nil, 180*time.Second)
	}
	summary, errMsg, alreadyEmitted, win := stream.endPreTurnCompact()
	if rpcErr != nil {
		return false, rpcErr
	}
	if errMsg != "" {
		return false, fmt.Errorf("%s", errMsg)
	}
	if rpcDocSum != "" {
		summary = rpcDocSum
	}
	stream.markCompacted()
	if !alreadyEmitted {
		finalText := truncatePayloadText(strings.TrimSpace(summary), safeEventSingleBudget, safePayloadJSONBudget)
		stream.emit(pluginapi.EngineTurnEvent{
			Kind:         "compaction",
			Text:         finalText,
			WindowTokens: win,
		})
	}
	return true, nil
}

func (p *Plugin) runCompactTurn(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
	req := run.Request
	if err := p.validateRequestEngineID(req.EngineID); err != nil {
		return pluginapi.EngineTurnResult{}, err
	}
	engine := p.cfg.Engine
	compactRPCMethod, compactCommand, canCompact := supportsCompactionDialect(engine.Dialect)
	if !canCompact {
		return pluginapi.EngineTurnResult{}, pluginapi.NewError(
			pluginapi.CodeUnsupported,
			fmt.Sprintf("%s does not support context compaction", engine.DisplayName),
		)
	}

	persisted := p.loadSessionState(ctx, req.SessionID, run.SessionStore())
	if persisted == nil || persisted.NativeSessionID == "" || persisted.Poisoned {
		return pluginapi.EngineTurnResult{
			StopReason:   "error",
			ErrorMessage: msgCompactMissingSession(engine.DisplayName),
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

	pool, err := p.ensurePool()
	if err != nil {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, nil
	}
	canonicalCWD := persisted.CanonicalCWD
	if canonicalCWD == "" {
		canonicalCWD = CanonicalizeWorkspaceCWD(req.CWD)
	}
	extraRoots := NormalizeExtraRoots(canonicalCWD, req.ExtraRoots)
	if len(extraRoots) == 0 {
		extraRoots = persisted.AdditionalDirectories
	}
	launchFP := engine.LaunchConfigFingerprint(cli.Fingerprint, settings.OverridePath)
	profileKey := BuildProfileKey(engine.ID, launchFP, canonicalCWD, extraRoots)

	entry, err := pool.Acquire(ctx, profileKey, engine.ProcessSpec(settings.OverridePath, canonicalCWD))
	if err != nil {
		return p.classifyTurnError(err, cli.SSHEnvVar, canonicalCWD), nil
	}

	promptCtx, promptCancel := context.WithCancel(context.Background())
	defer promptCancel()
	interactCtx, interactCancel := context.WithCancel(promptCtx)
	defer interactCancel()
	promptDone := make(chan struct{})

	var (
		mu         sync.Mutex
		winTokens  int
		summaryBuf strings.Builder
		compactErr string
	)
	handlers := acpkit.SessionHandlers{
		OnSessionUpdate: func(upd acpkit.RawSessionUpdate) {
			switch strField(upd, "sessionUpdate", "type") {
			case "usage_update":
				w := intField(upd, "size", "windowTokens")
				if w > 0 {
					mu.Lock()
					winTokens = w
					mu.Unlock()
				}
			case "agent_message_chunk", "compaction_summary_chunk":
				if chunk := extractChunkText(upd); chunk != "" {
					mu.Lock()
					appendBounded(&summaryBuf, chunk)
					mu.Unlock()
				}
			case "compaction_update":
				status := strings.ToLower(strings.TrimSpace(strField(upd, "status")))
				rawSummary, hasSummaryKey := upd["summary"]
				summaryText, isNullSummary := extractCompactionSummary(rawSummary)
				mu.Lock()
				switch status {
				case "failed", "error", "cancelled", "canceled":
					summaryBuf.Reset()
					compactErr = "Context compaction failed."
				case "completed", "done":
					if s := strings.TrimSpace(summaryText); s != "" {
						summaryBuf.Reset()
						appendBounded(&summaryBuf, s)
					} else if hasSummaryKey && isNullSummary {
						summaryBuf.Reset()
					}
				default:
					if hasSummaryKey && isNullSummary {
						summaryBuf.Reset()
					}
				}
				mu.Unlock()
			}
		},
		OnPermission: func(_ context.Context, _ acpkit.PermissionRequest) acpkit.PermissionOutcome {
			return acpkit.PermissionOutcome{Outcome: "cancelled"}
		},
		OnElicitation: func(_ context.Context, _ acpkit.ElicitationRequest) acpkit.ElicitationResult {
			return acpkit.ElicitationResult{Action: "cancel"}
		},
	}

	sessCWD := canonicalCWD
	if sessCWD == "" {
		sessCWD = entry.TempDir
	}
	sysDelivery := ResolveSystemPromptDelivery(engine.Dialect, &entry.InitResult, req.SystemPromptAppend)

	endSetup, err := pool.BeginSessionSetup(profileKey)
	if err != nil {
		close(promptDone)
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, nil
	}
	defer endSetup()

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
		ResetSession: false,
	})
	if err != nil {
		close(promptDone)
		return p.classifyTurnError(err, cli.SSHEnvVar, canonicalCWD), nil
	}
	sessRes := estOut.Result.Session
	if sessRes.SessionID == "" {
		sessRes.SessionID = persisted.NativeSessionID
	}

	unreg := estOut.Unregister
	if !estOut.PreRegistered {
		unreg, err = pool.RegisterSession(profileKey, sessRes.SessionID, handlers)
	}
	endSetup()
	if err != nil {
		close(promptDone)
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, nil
	}
	defer unreg()

	rec := &activeTurnRecord{
		turnID:          req.TurnID,
		sessionID:       req.SessionID,
		profileKey:      profileKey,
		nativeSessionID: sessRes.SessionID,
		permissionMode:  strings.TrimSpace(req.PermissionMode),
		readOnly:        req.ReadOnly,
		conn:            entry.Conn,
		promptDone:      promptDone,
		cancel:          promptCancel,
		interactCtx:     interactCtx,
		interactCancel:  interactCancel,
		promptCtx:       promptCtx,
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

	compactModel := strings.TrimSpace(req.ModelID)
	if compactModel == "" {
		compactModel = persisted.ModelID
	}
	if _, optErr := applySessionOptions(ctx, applyOptionsInput{
		Engine:           engine,
		Hooks:            p.cfg.Hooks,
		Conn:             entry.Conn,
		SessionRes:       &sessRes,
		PreferredDefMode: estOut.Result.DefaultModeID,
		PermissionMode:   req.PermissionMode,
		ReadOnly:         req.ReadOnly,
		ModelID:          compactModel,
		ThinkingEffort:   req.ThinkingEffort,
	}); optErr != nil && IsModelRejectedErr(optErr) && compactModel != "" {
		_, _ = applySessionOptions(ctx, applyOptionsInput{
			Engine:           engine,
			Hooks:            p.cfg.Hooks,
			Conn:             entry.Conn,
			SessionRes:       &sessRes,
			PreferredDefMode: estOut.Result.DefaultModeID,
			PermissionMode:   req.PermissionMode,
			ReadOnly:         req.ReadOnly,
			ModelID:          "",
			ThinkingEffort:   req.ThinkingEffort,
		})
	}

	var promptErr error
	if compactRPCMethod != "" {
		var rawResp json.RawMessage
		rawResp, promptErr = entry.Conn.SessionCompact(promptCtx, sessRes.SessionID, nil, 180*time.Second)
		if promptErr == nil && len(rawResp) > 0 {
			var doc map[string]any
			if json.Unmarshal(rawResp, &doc) == nil {
				if sum, _ := extractCompactionSummary(doc["summary"]); sum != "" {
					mu.Lock()
					summaryBuf.Reset()
					appendBounded(&summaryBuf, sum)
					mu.Unlock()
				}
			}
		}
	} else {
		_, promptErr = entry.Conn.RunPromptTurn(promptCtx, sessRes.SessionID, []acpkit.ContentBlock{
			{Type: "text", Text: compactCommand},
		}, nil, 180*time.Second)
	}
	close(promptDone)
	unreg()
	if rec.wasCancelled() {
		return pluginapi.EngineTurnResult{StopReason: "aborted"}, nil
	}
	if promptErr != nil {
		return SanitizeTurnResult(p.classifyTurnError(promptErr, cli.SSHEnvVar, canonicalCWD)), nil
	}

	mu.Lock()
	finalWin := winTokens
	finalText := truncatePayloadText(strings.TrimSpace(summaryBuf.String()), safeEventSingleBudget, safePayloadJSONBudget)
	errText := compactErr
	mu.Unlock()
	if errText != "" {
		_ = run.Emit(ctx, SanitizeTurnEvent(pluginapi.EngineTurnEvent{Kind: "compaction", IsError: true, Text: errText}))
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: errText}, nil
	}

	_ = run.Emit(ctx, SanitizeTurnEvent(pluginapi.EngineTurnEvent{
		Kind:         "compaction",
		Text:         finalText,
		WindowTokens: finalWin,
	}))

	updated := *persisted
	updated.EngineID = engine.ID
	updated.NativeSessionID = sessRes.SessionID
	updated.PendingCompactionReinject = true
	updated.PeakContextTokens = 0
	updated.UpdatedAt = p.Now().UnixMilli()
	p.saveSessionState(req.SessionID, run.SessionStore(), updated)

	return SanitizeTurnResult(pluginapi.EngineTurnResult{StopReason: "done", Text: finalText}), nil
}

func (p *Plugin) runTitleTurn(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
	req := run.Request
	if err := p.validateRequestEngineID(req.EngineID); err != nil {
		return pluginapi.EngineTurnResult{}, err
	}
	if p.cfg.Engine.KeepsEverySession || !p.cfg.Engine.SupportsAutoTitle {
		return pluginapi.EngineTurnResult{StopReason: "done"}, nil
	}
	settings := p.getSettings(ctx, run.Host)
	if settings.AutoTitleMode != AutoTitleModeDedicated {
		return pluginapi.EngineTurnResult{StopReason: "done"}, nil
	}
	var defuseFn func(string) string
	if p.cfg.Hooks.DefuseSlash != nil {
		defuseFn = func(s string) string { return p.cfg.Hooks.DefuseSlash(s, nil) }
	}
	userMsg, assistantMsg := splitTitleRequestPayload(req.Text, req.DisplayText)
	title := GenerateSessionTitle(ctx, TitleGenOptions{
		ProcessSpec:        p.cfg.Engine.ProbeProcessSpec(settings.OverridePath),
		Dialect:            p.cfg.Engine.Dialect,
		ClientCapabilities: p.cfg.Engine.BuildClientCapabilities(),
		ModelID:            req.ModelID,
		UserMessage:        userMsg,
		AssistantMessage:   assistantMsg,
		ClientName:         p.pluginID(),
		ClientVersion:      p.pluginVersion(),
		Timeout:            p.opts.TitleTimeout,
		DefuseSlash:        defuseFn,
		PreprocessPrompt:   p.cfg.Hooks.PreprocessPrompt,
		Spawn:              p.SpawnFunc(),
	})
	if title != "" {
		_ = run.Emit(ctx, pluginapi.EngineTurnEvent{Kind: "session_title", Text: title})
	}
	return pluginapi.EngineTurnResult{StopReason: "done", Text: title}, nil
}

func splitTitleRequestPayload(text, displayText string) (string, string) {
	var parsed struct {
		UserMessage      string `json:"userMessage"`
		AssistantMessage string `json:"assistantMessage"`
	}
	if strings.HasPrefix(strings.TrimSpace(text), "{") && json.Unmarshal([]byte(text), &parsed) == nil && parsed.UserMessage != "" {
		return parsed.UserMessage, parsed.AssistantMessage
	}
	if strings.TrimSpace(text) != "" {
		return text, displayText
	}
	return displayText, ""
}

func extractCompactionSummary(raw any) (summary string, isExplicitNull bool) {
	if raw == nil {
		return "", true
	}
	switch v := raw.(type) {
	case string:
		return strings.TrimSpace(v), false
	case []any:
		var parts []string
		for _, item := range v {
			switch blk := item.(type) {
			case string:
				if t := strings.TrimSpace(blk); t != "" {
					parts = append(parts, t)
				}
			case map[string]any:
				if t := strField(blk, "text"); t != "" {
					parts = append(parts, t)
				} else if sub, ok := blk["content"].(map[string]any); ok {
					if t2 := strField(sub, "text"); t2 != "" {
						parts = append(parts, t2)
					}
				}
			}
		}
		return strings.TrimSpace(strings.Join(parts, "\n")), false
	default:
		return "", false
	}
}

func (s *turnStreamState) handleCompactionUpdate(upd acpkit.RawSessionUpdate) {
	status := strings.ToLower(strings.TrimSpace(strField(upd, "status")))
	rawSummary, hasSummaryKey := upd["summary"]
	summaryText, isNullSummary := extractCompactionSummary(rawSummary)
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
		finalSummary := strings.TrimSpace(summaryText)
		if finalSummary == "" && (!hasSummaryKey || !isNullSummary) {
			finalSummary = strings.TrimSpace(s.compactDraft.String())
		}
		s.compactDraft.Reset()
		s.compacted = true
		s.peakContextTokens = 0
		if s.preTurnCompacting {
			s.preTurnCompactEmitted = true
		}
		s.mu.Unlock()
		s.emit(pluginapi.EngineTurnEvent{Kind: "compaction", Text: finalSummary})
	default:
		if hasSummaryKey && isNullSummary {
			s.mu.Lock()
			s.compactDraft.Reset()
			s.mu.Unlock()
		}
	}
}
