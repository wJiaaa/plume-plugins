// engine_compact.go 实现原生 /compact 上下文压缩、隔离自动标题回合、SteerTurn 运行中引导与 CancelTurn 优雅取消。
package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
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
	var allowWrite []string
	if settings.SandboxMode == "workspace-write" {
		allowWrite = ComputeSafeAllowWriteDirs(canonicalCWD, blockedRoots)
	}
	profileKey := BuildProfileKey(settings, canonicalCWD, false)
	entry, err := pool.Acquire(ctx, acp.AcquireOptions{
		ProfileKey: profileKey,
		Dialect:    antigravity.DefaultDialect,
		LaunchSpec: antigravity.BuildLaunchSpec(antigravity.LaunchOptions{
			OverridePath:   settings.OverridePath,
			CWDMode:        "isolated-empty",
			SandboxMode:    settings.SandboxMode,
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
	if _, err := entry.Connection.SessionResume(ctx, resumeParams, 20*time.Second); err != nil {
		if ctx.Err() != nil || antigravity.IsUnauthorizedError(err) {
			return p.classifyTurnError(err, cli.SSHEnvVar), nil
		}
		if _, err2 := entry.Connection.SessionLoad(ctx, resumeParams, 20*time.Second); err2 != nil {
			return p.classifyTurnError(err2, cli.SSHEnvVar), nil
		}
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
		nativeSessionID: persisted.NativeSessionID,
		permissionMode:  EffectivePermissionMode(settings.PermissionPolicy, req.PermissionMode),
		readOnly:        req.ReadOnly,
		conn:            entry.Connection,
		promptDone:      promptDone,
		cancel:          promptCancel,
		interactCtx:     interactCtx,
		interactCancel:  interactCancel,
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
	unreg, err := pool.RegisterSession(profileKey, persisted.NativeSessionID, acp.SessionHandlers{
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
	if err != nil {
		close(promptDone)
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, nil
	}
	defer unreg()

	// 原生 /compact 严禁插入 \u200B，必须原样以用户斜杠命令发送。
	cmdText := "/compact"
	if focus := strings.TrimSpace(req.Text); focus != "" {
		if strings.HasPrefix(focus, "/compact") {
			cmdText = focus
		} else {
			cmdText = "/compact " + focus
		}
	}
	_, promptErr := entry.Connection.SessionPrompt(promptCtx, persisted.NativeSessionID, []acp.ContentBlock{{Type: "text", Text: cmdText}}, 60*time.Second)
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

func (p *Plugin) steerTurn(ctx context.Context, req pluginapi.EngineTurnSteerRequest, host *pluginsdk.Host) (pluginapi.EngineTurnSteerResponse, error) {
	p.mu.Lock()
	rec := p.activeTurns[req.TurnID]
	p.mu.Unlock()
	if rec == nil {
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: "未找到进行中的回合"}, nil
	}
	if req.PermissionMode != "" {
		settings := p.getSettings(ctx, host)
		wantMode := EffectivePermissionMode(settings.PermissionPolicy, req.PermissionMode)
		if rec.permissionMode != "" && wantMode != rec.permissionMode {
			return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: "权限模式已变更，请等待本轮结束或取消后重试"}, nil
		}
	}
	if req.ReadOnly != nil && *req.ReadOnly != rec.readOnly {
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: "只读模式已变更，请等待本轮结束或取消后重试"}, nil
	}
	steerText, _ := antigravity.PreprocessPrompt(strings.TrimSpace(req.Text), true, antigravity.PromptBudgetBytes)
	if steerText == "" {
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: "引导指令为空"}, nil
	}

	rec.mu.Lock()
	if rec.cancelRequested || rec.closed {
		rec.mu.Unlock()
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: "当前回合已结束或取消"}, nil
	}
	nativeID := rec.nativeSessionID
	conn := rec.conn
	parentCtx := rec.interactCtx
	if nativeID == "" || conn == nil {
		rec.mu.Unlock()
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: "回合尚未就绪"}, nil
	}
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	rec.steerWG.Add(1)
	rec.mu.Unlock()

	// 绑定当前回合的取消上下文并发发送引导指令，受 CancelTurn 控制且在回合收尾前等待落盘。
	errCh := make(chan error, 1)
	go func() {
		defer rec.steerWG.Done()
		_, err := conn.SessionPrompt(parentCtx, nativeID, []acp.ContentBlock{{Type: "text", Text: steerText}}, 0)
		errCh <- err
		if err != nil && parentCtx.Err() == nil {
			_, _ = fmt.Fprintf(os.Stderr, "[%s] steer session/prompt failed: %v\n", PluginID, err)
		}
	}()

	earlyWait := time.NewTimer(120 * time.Millisecond)
	defer earlyWait.Stop()
	select {
	case err := <-errCh:
		if err != nil {
			return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: err.Error()}, nil
		}
		return pluginapi.EngineTurnSteerResponse{Accepted: true}, nil
	case <-earlyWait.C:
		return pluginapi.EngineTurnSteerResponse{Accepted: true}, nil
	case <-ctx.Done():
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: ctx.Err().Error()}, nil
	}
}

func (p *Plugin) cancelTurn(_ context.Context, body pluginapi.EngineTurnCancelBody, _ *pluginsdk.Host) error {
	p.mu.Lock()
	rec := p.activeTurns[body.TurnID]
	pool := p.pool
	p.mu.Unlock()
	if rec == nil {
		return nil
	}
	p.triggerTurnCancel(rec, pool)
	return nil
}

func (p *Plugin) triggerTurnCancel(rec *activeTurnRecord, pool *acp.SharedServerPool) {
	rec.cancelOnce.Do(func() {
		rec.mu.Lock()
		rec.cancelRequested = true
		nativeID := rec.nativeSessionID
		conn := rec.conn
		profileKey := rec.profileKey
		promptDone := rec.promptDone
		cancelFn := rec.cancel
		interactCancel := rec.interactCancel
		rec.mu.Unlock()

		// 立即取消挂起的审批/表单征询/#3501 验证卡与引导调用，避免 15s 宽限空等或误退休共享进程。
		if interactCancel != nil {
			interactCancel()
		}

		if conn == nil || nativeID == "" {
			if cancelFn != nil {
				cancelFn()
			}
			return
		}
		go func() {
			conn.CancelWithGrace(context.Background(), nativeID, promptDone, func() {
				if cancelFn != nil {
					cancelFn()
				}
				if pool != nil {
					pool.Retire(profileKey, "cancel_grace_timeout")
				}
			}, acp.CancelGraceDuration)
		}()
	})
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
