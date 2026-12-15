// engine_compact.go 实现多槽位方言化上下文压缩（/compact、Qwen /compress、Kiro _kiro/session/compact）、
// EstablishSession 回放隔离防污染、compaction_update.summary 双形态解码（string 与 []ContentBlock）及自动标题回合。
package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func (p *Plugin) runCompactTurn(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
	req := run.Request
	preset, err := resolvePresetForRequest(req.EngineID)
	if err != nil {
		return pluginapi.EngineTurnResult{}, err
	}
	if preset.CompactCommand == "" && preset.CompactRPCMethod == "" {
		return pluginapi.EngineTurnResult{}, pluginapi.NewError(
			pluginapi.CodeUnsupported,
			fmt.Sprintf("%s does not support context compaction", preset.DisplayName),
		)
	}

	persisted := p.loadSessionState(ctx, preset.ID, req.SessionID, run.SessionStore())
	if persisted == nil || persisted.NativeSessionID == "" || persisted.Poisoned {
		return pluginapi.EngineTurnResult{
			StopReason:   "error",
			ErrorMessage: msgCompactMissingSession(preset.DisplayName),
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

	pool, err := p.ensurePoolFor(preset)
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
	launchFP := preset.LaunchConfigFingerprint(cli.Fingerprint, overridePath)
	profileKey := BuildProfileKey(preset.ID, launchFP, canonicalCWD, extraRoots)

	entry, err := pool.Acquire(ctx, profileKey, preset.BuildProcessSpec(overridePath, canonicalCWD))
	if err != nil {
		return p.classifyTurnError(preset, err, cli.SSHEnvVar, canonicalCWD), nil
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
				// 压缩阶段上报的 usage_update 携带的是压缩前旧总 token，仅提取窗口大小不作压缩后用量。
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
	sysDelivery := ResolveSystemPromptDelivery(preset.Dialect, &entry.InitResult, req.SystemPromptAppend)

	endSetup, err := pool.BeginSessionSetup(profileKey)
	if err != nil {
		close(promptDone)
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, nil
	}
	defer endSetup()

	// 通过 EstablishSession（含 PreRegisterSession(SessionPhaseReplaying)）恢复会话，彻底防止回放历史混入压缩摘要。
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
		ResetSession: false,
	})
	if err != nil {
		close(promptDone)
		return p.classifyTurnError(preset, err, cli.SSHEnvVar, canonicalCWD), nil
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
		engineID:        preset.ID,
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
	if _, optErr := applySessionOptionsForPreset(ctx, applyOptionsInput{
		Preset:           preset,
		Conn:             entry.Conn,
		SessionRes:       &sessRes,
		PreferredDefMode: estOut.Result.DefaultModeID,
		PermissionMode:   req.PermissionMode,
		ReadOnly:         req.ReadOnly,
		ModelID:          compactModel,
		ThinkingEffort:   req.ThinkingEffort,
	}); optErr != nil && isModelRejectedErr(optErr) && compactModel != "" {
		// 压缩目标模型已被下线时静默回退默认模型继续压缩。
		_, _ = applySessionOptionsForPreset(ctx, applyOptionsInput{
			Preset:           preset,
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
	cd, hasCompDialect := preset.Dialect.(acpkit.CompactionDialect)
	hasCustomRPC := preset.CompactRPCMethod != "" || (hasCompDialect && strings.TrimSpace(cd.CompactMethod()) != "")
	if hasCustomRPC {
		// 经标准 acpkit Connection.SessionCompact 走方言 CompactionDialect 专属压缩 RPC（如 Kiro _kiro/session/compact）。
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
		compactCmd := preset.CompactCommand
		if compactCmd == "" && hasCompDialect {
			compactCmd = strings.TrimSpace(cd.CompactSlashCommand())
		}
		// 发送裸方言压缩命令（/compact 或 Qwen /compress），严禁插入 \u200B 或附加其他文本。
		_, promptErr = entry.Conn.RunPromptTurn(promptCtx, sessRes.SessionID, []acpkit.ContentBlock{
			{Type: "text", Text: compactCmd},
		}, nil, 180*time.Second)
	}
	close(promptDone)
	unreg()
	if rec.wasCancelled() {
		return pluginapi.EngineTurnResult{StopReason: "aborted"}, nil
	}
	if promptErr != nil {
		return sanitizeTurnResult(p.classifyTurnError(preset, promptErr, cli.SSHEnvVar, canonicalCWD)), nil
	}

	mu.Lock()
	finalWin := winTokens
	finalText := truncatePayloadText(strings.TrimSpace(summaryBuf.String()), safeEventSingleBudget, safePayloadJSONBudget)
	errText := compactErr
	mu.Unlock()
	if errText != "" {
		_ = run.Emit(ctx, sanitizeTurnEvent(pluginapi.EngineTurnEvent{Kind: "compaction", IsError: true, Text: errText}))
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: errText}, nil
	}

	_ = run.Emit(ctx, sanitizeTurnEvent(pluginapi.EngineTurnEvent{
		Kind:         "compaction",
		Text:         finalText,
		WindowTokens: finalWin,
	}))

	updated := *persisted
	updated.EngineID = preset.ID
	updated.NativeSessionID = sessRes.SessionID
	updated.PendingCompactionReinject = true
	updated.PeakContextTokens = 0
	updated.UpdatedAt = p.now().UnixMilli()
	p.saveSessionState(preset.ID, req.SessionID, run.SessionStore(), updated)

	return sanitizeTurnResult(pluginapi.EngineTurnResult{StopReason: "done", Text: finalText}), nil
}

func (p *Plugin) runTitleTurn(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
	req := run.Request
	preset, err := resolvePresetForRequest(req.EngineID)
	if err != nil {
		return pluginapi.EngineTurnResult{}, err
	}
	// keepsEverySession=true 的槽位（gemini / qwen）严禁开设临时标题会话。
	if preset.KeepsEverySession {
		return pluginapi.EngineTurnResult{StopReason: "done"}, nil
	}
	settings := p.getSettings(ctx, run.Host)
	if settings.AutoTitleMode != AutoTitleModeDedicated {
		return pluginapi.EngineTurnResult{StopReason: "done"}, nil
	}
	overridePath := settings.OverridePathFor(preset.ID)
	probeSpec := preset.BuildProbeProcessSpec(overridePath)
	userMsg, assistantMsg := splitTitleRequestPayload(req.Text, req.DisplayText)
	title := antigravity.GenerateSessionTitle(ctx, antigravity.TitleGenOptions{
		OverridePath:       overridePath,
		ProcessSpec:        &probeSpec,
		Dialect:            preset.Dialect,
		ClientCapabilities: preset.BuildClientCapabilities(),
		ModelID:            req.ModelID,
		UserMessage:        userMsg,
		AssistantMessage:   assistantMsg,
		ClientName:         PluginID,
		ClientVersion:      PluginVersion,
		Timeout:            p.opts.TitleTimeout,
		Spawn:              p.spawnProcessFn(),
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

// extractCompactionSummary 兼容解码 compaction_update.summary 的 string 与 []ContentBlock 两种协议形态。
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
		// 压缩失败或代理显式清空 summary: null 时必须丢弃草稿，绝不向 UI 展示废弃草稿。
		s.mu.Lock()
		s.compactDraft.Reset()
		s.mu.Unlock()
		s.emit(pluginapi.EngineTurnEvent{Kind: "compaction", IsError: true, Text: "Context compaction failed."})
	case "completed", "done":
		s.mu.Lock()
		finalSummary := strings.TrimSpace(summaryText)
		if finalSummary == "" && (!hasSummaryKey || !isNullSummary) {
			finalSummary = strings.TrimSpace(s.compactDraft.String())
		}
		s.compactDraft.Reset()
		s.compacted = true
		s.peakContextTokens = 0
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
