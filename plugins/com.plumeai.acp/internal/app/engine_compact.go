// engine_compact.go 实现原生 /compact 上下文压缩、隔离自动标题回合与压缩事件状态收敛。
package app

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/acp"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func (p *Plugin) runCompactTurn(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
	req := run.Request
	persisted := loadPersistedSession(ctx, run.SessionStore())
	if persisted == nil || persisted.NativeSessionID == "" || persisted.Poisoned {
		return pluginapi.EngineTurnResult{
			StopReason:   "error",
			ErrorMessage: "当前会话尚未建立可压缩的 Antigravity 原生上下文。",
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

	pool, err := p.ensurePool(run.Host)
	if err != nil {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, nil
	}
	canonicalCWD := persisted.CanonicalCWD
	if canonicalCWD == "" {
		canonicalCWD = CanonicalizeWorkspaceCWD(req.CWD)
	}
	blockedRoots := MergeBlockedRoots(settings.ExtraBlockedRoots, cli.ProtectedDirs)
	sandboxMode, allowWrite, profileKey := computeTurnSandbox(settings, canonicalCWD, blockedRoots, req.ReadOnly)
	entry, err := pool.Acquire(ctx, acp.AcquireOptions{
		ProfileKey: profileKey,
		Dialect:    antigravity.DefaultDialect,
		LaunchSpec: antigravity.BuildLaunchSpec(antigravity.LaunchOptions{
			OverridePath:   settings.OverridePath,
			CWDMode:        "isolated-empty",
			SandboxMode:    sandboxMode,
			AllowWriteDirs: allowWrite,
		}),
		ClientName:    PluginID,
		ClientVersion: PluginVersion,
	})
	if err != nil {
		return p.classifyTurnError(err, cli.SSHEnvVar), nil
	}

	sessCWD := canonicalCWD
	if sessCWD == "" {
		sessCWD = entry.ResolvedCWD
	}
	sysDelivery := ResolveSystemPromptDelivery(&entry.InitResult, entry.Connection.ProtocolVersion(), req.SystemPromptAppend)
	resumeParams := acp.SessionResumeParams{
		SessionID:    persisted.NativeSessionID,
		CWD:          sessCWD,
		MCPServers:   ToACPHTTPMCPServers(req.MCPServers),
		SystemPrompt: sysDelivery.V2Param,
		Meta:         sysDelivery.SessionMeta,
	}
	endSetup := pool.BeginSessionSetup(profileKey)
	defer endSetup()

	var (
		sessRes acp.SessionNewResult
		resErr  error
	)
	sessRes, resErr = entry.Connection.SessionResume(ctx, resumeParams, 20*time.Second)
	if resErr != nil {
		if ctx.Err() != nil || antigravity.IsUnauthorizedError(resErr) {
			return p.classifyTurnError(resErr, cli.SSHEnvVar), nil
		}
		sessRes, resErr = entry.Connection.SessionLoad(ctx, resumeParams, 20*time.Second)
		if resErr != nil {
			return p.classifyTurnError(resErr, cli.SSHEnvVar), nil
		}
	}
	if sessRes.SessionID == "" {
		sessRes.SessionID = persisted.NativeSessionID
	}

	promptCtx, promptCancel := context.WithCancel(context.Background())
	defer promptCancel()
	interactCtx, interactCancel := context.WithCancel(promptCtx)
	defer interactCancel()
	promptDone := make(chan struct{})
	rec := &activeTurnRecord{
		turnID:          req.TurnID,
		sessionID:       req.SessionID,
		profileKey:      profileKey,
		nativeSessionID: sessRes.SessionID,
		permissionMode:  EffectivePermissionMode(settings.PermissionPolicy, req.PermissionMode),
		readOnly:        req.ReadOnly,
		conn:            entry.Connection,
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

	var (
		mu         sync.Mutex
		winTokens  int
		summaryBuf strings.Builder
		compactErr string
	)
	unreg, err := pool.RegisterSession(profileKey, sessRes.SessionID, acp.SessionHandlers{
		OnSessionUpdate: func(upd acp.RawSessionUpdate) {
			switch strField(upd, "sessionUpdate", "type") {
			case "usage_update":
				// agy 在 /compact 总结调用中发出的 usage_update 携带的是压缩前旧总 token，不能当作压缩后用量。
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
				summaryText, _ := rawSummary.(string)
				mu.Lock()
				switch status {
				case "failed", "error", "cancelled", "canceled":
					summaryBuf.Reset()
					compactErr = "Context compaction failed."
				case "completed", "done":
					if s := strings.TrimSpace(summaryText); s != "" {
						summaryBuf.Reset()
						appendBounded(&summaryBuf, s)
					} else if hasSummaryKey && rawSummary == nil {
						summaryBuf.Reset()
					}
				default:
					if hasSummaryKey && rawSummary == nil {
						summaryBuf.Reset()
					}
				}
				mu.Unlock()
			}
		},
		OnPermission: func(_ context.Context, _ acp.PermissionRequest) acp.PermissionOutcome {
			return acp.PermissionOutcome{Outcome: "cancelled"}
		},
		OnElicitation: func(_ context.Context, _ acp.ElicitationRequest) acp.ElicitationResult {
			return acp.ElicitationResult{Action: "cancel"}
		},
	})
	endSetup()
	if err != nil {
		close(promptDone)
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, nil
	}
	defer unreg()

	compactModel := strings.TrimSpace(req.ModelID)
	if compactModel == "" {
		compactModel = persisted.ModelID
	}
	if optErr := applySessionOptions(ctx, entry.Connection, &sessRes, req.ReadOnly, compactModel, req.ThinkingEffort); optErr != nil && antigravity.IsUnknownModelError(optErr.Error()) && compactModel != "" {
		// 压缩目标模型已被下线时静默回退默认模型继续压缩。
		_ = applySessionOptions(ctx, entry.Connection, &sessRes, req.ReadOnly, "", req.ThinkingEffort)
	}

	// agy 会把 /compact 后附加的任何文本当作下一轮普通对话执行，因此必须只发裸 /compact，且严禁插入 \u200B。
	_, promptErr := entry.Connection.SessionPrompt(promptCtx, sessRes.SessionID, []acp.ContentBlock{{Type: "text", Text: "/compact"}}, 180*time.Second)
	close(promptDone)
	unreg()
	if rec.wasCancelled() {
		return pluginapi.EngineTurnResult{StopReason: "aborted"}, nil
	}
	if promptErr != nil {
		return sanitizeTurnResult(p.classifyTurnError(promptErr, cli.SSHEnvVar)), nil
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
	updated.PendingCompactionReinject = true
	updated.PeakContextTokens = 0
	updated.UpdatedAt = time.Now().UnixMilli()
	savePersistedSession(run.SessionStore(), updated)

	return sanitizeTurnResult(pluginapi.EngineTurnResult{StopReason: "done", Text: finalText}), nil
}

func (p *Plugin) runTitleTurn(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
	req := run.Request
	settings := p.getSettings(ctx, run.Host)
	if settings.AutoTitleMode != AutoTitleModeDedicated {
		// 默认仅接收主回合原生 session_info_update 或 Plume 全局 TitleModel，避免首轮并发拉起额外 agy 进程消耗主模型配额。
		return pluginapi.EngineTurnResult{StopReason: "done"}, nil
	}
	userMsg, assistantMsg := splitTitleRequestPayload(req.Text, req.DisplayText)
	title := antigravity.GenerateSessionTitle(ctx, antigravity.TitleGenOptions{
		Bridge:           newHostStdioAdapter(run.Host),
		OverridePath:     settings.OverridePath,
		ModelID:          req.ModelID,
		UserMessage:      userMsg,
		AssistantMessage: assistantMsg,
		ClientName:       PluginID,
		ClientVersion:    PluginVersion,
		Timeout:          p.opts.TitleTimeout,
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

func (s *turnStreamState) handleCompactionUpdate(upd acp.RawSessionUpdate) {
	status := strings.ToLower(strings.TrimSpace(strField(upd, "status")))
	rawSummary, hasSummaryKey := upd["summary"]
	summaryText, _ := rawSummary.(string)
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
		if finalSummary == "" && (!hasSummaryKey || rawSummary != nil) {
			finalSummary = strings.TrimSpace(s.compactDraft.String())
		}
		s.compactDraft.Reset()
		s.compacted = true
		s.peakContextTokens = 0
		s.mu.Unlock()
		s.emit(pluginapi.EngineTurnEvent{Kind: "compaction", Text: finalSummary})
	default:
		if hasSummaryKey && rawSummary == nil {
			s.mu.Lock()
			s.compactDraft.Reset()
			s.mu.Unlock()
		}
	}
}
