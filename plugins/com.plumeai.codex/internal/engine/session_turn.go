// session_turn.go 实现单线程上的回合订阅、通知串行翻译队列、反向审批绑定与中止收尾。
package engine

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/policy"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/translator"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func (c *SessionCoordinator) executeTurnOnThread(
	ctx context.Context, run TurnRun, ensured ensuredThreadResult,
	cwd, effectiveModel, effort, codexVersion string, turnPolicy policy.TurnPolicy,
	tierVal string, hasTier, tierNull bool, mcpFP string, mcpNames []string, devInstrHash string,
) pluginapi.EngineTurnResult {
	threadID := ensured.threadID
	req := run.Request()
	ignoredTurnIDs := c.snapshotCompletedTurnIDs(threadID)
	if ignoredTurnIDs == nil {
		ignoredTurnIDs = make(map[string]bool)
	}
	var transMu sync.Mutex
	observedModel, lastObservedWin := effectiveModel, 0
	trans := translator.New(translator.Options{
		Emit: func(ev pluginapi.EngineTurnEvent) error {
			if ev.Kind == "context_estimate" && ev.WindowTokens > 0 && observedModel != "" && ev.WindowTokens != lastObservedWin {
				lastObservedWin = ev.WindowTokens
				if c.onObservedContextWindow != nil {
					mdl, win := observedModel, ev.WindowTokens
					go func() {
						wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
						defer cancel()
						c.onObservedContextWindow(wctx, mdl, win)
					}()
				}
			}
			return run.Emit(ctx, ev)
		},
		OnModelRerouted: func(_, toModel, _ string) {
			if m := strings.TrimSpace(toModel); m != "" {
				observedModel = m
			}
		},
		OnWarning: func(msg string, _ map[string]any) {
			if msg != "" {
				if c.logger != nil {
					c.logger.Warn("Codex turn warning", "threadId", threadID, "turnId", req.TurnID, "warning", msg)
				}
				_ = run.Emit(ctx, pluginapi.EngineTurnEvent{Kind: "warning", Text: msg})
			}
		},
		IgnoredTurnIDs: cloneBoolMap(ignoredTurnIDs),
	})
	router := policy.NewServerRequestRouter()
	fileChanges := policy.NewFileChangeCache()

	terminalCh := make(chan turnTerminalState, 4)
	transportErrCh := make(chan struct{})
	var transportErrOnce sync.Once
	var attemptMu sync.Mutex
	attemptSettled := false
	settle := func(st turnTerminalState) {
		attemptMu.Lock()
		if attemptSettled {
			attemptMu.Unlock()
			return
		}
		attemptSettled = true
		attemptMu.Unlock()
		terminalCh <- st
	}

	sendInterrupt := func(targetTurnID string) {
		if c.host.GetStatus().State != "running" {
			return
		}
		ictx, cancel := context.WithTimeout(context.Background(), turnInterruptTimeout)
		defer cancel()
		if _, err := c.host.Request(ictx, protocol.MethodTurnInterrupt, map[string]any{
			"threadId": threadID,
			"turnId":   targetTurnID,
		}, turnInterruptTimeout, codexVersion); err != nil && c.logger != nil {
			c.logger.Warn("Codex turn/interrupt failed", "threadId", threadID, "turnId", targetTurnID, "error", err.Error())
		}
		terminateThreadBackgroundTerminals(c.host, ictx, threadID, codexVersion)
	}

	entry := &activeTurnEntry{
		turnID:         req.TurnID,
		sessionID:      req.SessionID,
		threadID:       threadID,
		codexVersion:   codexVersion,
		permissionMode: req.PermissionMode,
		readOnly:       req.ReadOnly,
		readyCh:        make(chan struct{}),
	}
	entry.triggerInterrupt = func() {
		// 中止回合时立刻取消所有挂起审批/提问，避免阻塞 codex app-server 的 turn/interrupt 收口。
		router.AbortAll()
		entry.mu.Lock()
		entry.interruptReq = true
		target := entry.codexTurnID
		if target == "" || entry.interruptSentFor == target {
			entry.mu.Unlock()
			return
		}
		entry.interruptSentFor = target
		entry.mu.Unlock()
		go sendInterrupt(target)
	}

	bindCodexTurnID := func(candidate string) {
		norm := strings.TrimSpace(candidate)
		if norm == "" {
			return
		}
		attemptMu.Lock()
		ignored := ignoredTurnIDs[norm]
		attemptMu.Unlock()
		if ignored {
			return
		}
		entry.mu.Lock()
		already := entry.codexTurnID != ""
		if !already {
			entry.codexTurnID = norm
		}
		needInterrupt := entry.interruptReq && entry.interruptSentFor != norm
		entry.mu.Unlock()
		if !already {
			transMu.Lock()
			trans.SetExpectedTurnID(norm)
			transMu.Unlock()
			entry.markReady()
			if needInterrupt {
				entry.triggerInterrupt()
			}
		}
	}

	isForeignOrStale := func(tid string) bool {
		if tid == "" {
			return false
		}
		attemptMu.Lock()
		ignored := ignoredTurnIDs[tid]
		attemptMu.Unlock()
		if ignored {
			return true
		}
		entry.mu.Lock()
		cur := entry.codexTurnID
		entry.mu.Unlock()
		return cur != "" && tid != cur
	}

	// 单协程无界串行队列保证同一回合所有通知按到达顺序翻译与发射，且绝不阻塞 stdio 读协程或死锁 Drain。
	workQueue := newSerialWorkQueue()
	enqueueWork := workQueue.Enqueue
	drainWork := workQueue.Drain

	disposeSub := c.host.SubscribeThread(threadID, protocol.ThreadSubscriptionHandlers{
		OnChildFileChange:   fileChanges.RecordFromNotification,
		OnChildNotification: makeChildNotificationCallback(enqueueWork, &transMu, trans, c.logger, threadID, req.TurnID),
		OnNotification: func(method string, params map[string]any) {
			if method == protocol.MethodServerRequestResolved {
				if rid, ok := extractResolvedRequestID(params); ok {
					router.NotifyResolved(rid)
				}
				return
			}
			notifTID := extractTurnIDFromParams(params)
			if isForeignOrStale(notifTID) {
				return
			}
			if method == "turn/started" && notifTID != "" {
				bindCodexTurnID(notifTID)
			}
			fileChanges.RecordFromNotification(method, params)
			enqueueWork(func() {
				if isForeignOrStale(notifTID) {
					return
				}
				transMu.Lock()
				err := trans.HandleNotification(method, params)
				transMu.Unlock()
				if err != nil && c.logger != nil {
					c.logger.Warn("Codex turn notification handler error", "threadId", threadID, "turnId", req.TurnID, "error", err.Error())
				}
				if method == "turn/completed" {
					info := extractTurnCompletedInfo(params)
					if isForeignOrStale(info.turnID) {
						return
					}
					if info.turnID != "" {
						bindCodexTurnID(info.turnID)
						c.recordCompletedTurnID(threadID, info.turnID)
					}
					settle(turnTerminalState{kind: "completed", status: info.status, errorMsg: info.errorMsg, codexErrorInfo: info.codexErrorInfo})
				}
			})
		},
		OnOversizedNotification: func(notice protocol.OversizedNotification) {
			noticeTID := strings.TrimSpace(notice.TurnID)
			if noticeTID == "" && notice.Turn != nil {
				noticeTID = strings.TrimSpace(strVal(notice.Turn["id"]))
			}
			if isForeignOrStale(noticeTID) {
				return
			}
			enqueueWork(func() {
				if isForeignOrStale(noticeTID) {
					return
				}
				transMu.Lock()
				_ = trans.HandleOversizedNotification(notice)
				transMu.Unlock()
				if notice.Method == "turn/completed" {
					info := extractTurnCompletedInfo(map[string]any{"turnId": noticeTID, "turn": notice.Turn})
					if noticeTID != "" {
						bindCodexTurnID(noticeTID)
						c.recordCompletedTurnID(threadID, noticeTID)
					}
					settle(turnTerminalState{kind: "completed", status: info.status, errorMsg: info.errorMsg, codexErrorInfo: info.codexErrorInfo})
				}
			})
		},
		OnServerRequest: func(_ context.Context, method string, params map[string]any, reqID protocol.RPCID) (any, error) {
			return router.HandleRequest(ctx, method, params, reqID, policy.ServerRequestContext{
				Actor:             run,
				PermissionMode:    req.PermissionMode,
				ReadOnly:          req.ReadOnly,
				CWD:               cwd,
				LookupFileChanges: fileChanges.LookupWithThread,
			})
		},
		OnTransportError: func(err error) {
			transportErrOnce.Do(func() { close(transportErrCh) })
			settle(turnTerminalState{kind: "transport_error", errorMsg: translator.FormatErrorMessage(err)})
		},
	})

	c.mu.Lock()
	c.activeTurns[req.TurnID] = entry
	c.mu.Unlock()

	defer func() {
		entry.markReady()
		entry.mu.Lock()
		cid := entry.codexTurnID
		entry.mu.Unlock()
		if cid != "" {
			c.recordCompletedTurnID(threadID, cid)
		}
		c.mu.Lock()
		delete(c.activeTurns, req.TurnID)
		c.mu.Unlock()
		router.AbortAll()
		disposeSub()
		drainWork()
	}()

	prevSysText := ""
	prevSysHash := ""
	if !ensured.isNewThread {
		prevSysText = c.lastSystemPromptFor(req.SessionID)
		prevSysHash = ensured.prevDevInstrHash
	}
	useAdditionalCtx := turnPolicy.CollaborationMode != nil && !c.isAdditionalContextUnsupported(codexVersion)
	assembled := enginekit.AssembleTurnPrompt(enginekit.PromptAssemblyInput{
		UserText:                      req.Text,
		Briefing:                      req.Briefing,
		SystemPromptAppend:            req.SystemPromptAppend,
		TurnContext:                   req.TurnContext,
		PreviousSystemPromptAppend:    prevSysText,
		PreviousSystemPromptHash:      prevSysHash,
		TrackSystemPromptChanges:      true,
		ResetSession:                  req.ResetSession,
		IsNewSession:                  ensured.isNewThread,
		BriefingAlreadyDelivered:      ensured.briefingDelivered,
		SystemPromptSupportedNatively: true,
		TurnContextSupportedNatively:  useAdditionalCtx,
	})
	userText := assembled.CombinedText
	deliveredBriefing := assembled.DeliveredBriefing
	turnAddCtx := assembled.NativeTurnContext
	if ensured.isNewThread && assembled.NativeSystemPrompt != "" {
		if turnAddCtx != "" {
			turnAddCtx = assembled.NativeSystemPrompt + "\n\n" + turnAddCtx
		} else {
			turnAddCtx = assembled.NativeSystemPrompt
		}
	}
	fallbackInstr := turnAddCtx
	if fallbackInstr == "" && ensured.isNewThread {
		fallbackInstr = assembled.NativeSystemPrompt
	}

	mediaReader, _ := run.(MediaReader)
	turnStartParams := map[string]any{
		"threadId":       threadID,
		"input":          BuildCodexUserInputWithMedia(ctx, userText, req.Attachments, mediaReader),
		"cwd":            cwd,
		"approvalPolicy": turnPolicy.TurnApprovalPolicy,
		"sandboxPolicy":  turnPolicy.TurnSandboxPolicy,
	}
	if sumVal, ok := c.resolveSummaryForTurn(codexVersion); ok {
		turnStartParams["summary"] = sumVal
	}
	if effectiveModel != "" {
		turnStartParams["model"] = effectiveModel
	}
	if effort != "" {
		turnStartParams["effort"] = effort
	}
	if turnPolicy.ApprovalsReviewer != "" {
		turnStartParams["approvalsReviewer"] = turnPolicy.ApprovalsReviewer
	}
	if turnPolicy.CollaborationMode != nil {
		if c.isAdditionalContextUnsupported(codexVersion) {
			applyAdditionalContextFallback(turnStartParams, turnPolicy.EffectiveMode, fallbackInstr)
		} else {
			turnStartParams["collaborationMode"] = turnPolicy.CollaborationMode
			if entries := policy.AdditionalContextAsMap(policy.BuildAdditionalContext(turnAddCtx)); len(entries) > 0 {
				turnStartParams["additionalContext"] = entries
			}
		}
	}
	if hasTier {
		if tierNull {
			turnStartParams["serviceTier"] = nil
		} else {
			turnStartParams["serviceTier"] = tierVal
		}
	}

	var terminal turnTerminalState
	for overloadAttempt := 0; ; overloadAttempt++ {
		rawStart, startErr := c.dispatchTurnStart(ctx, turnStartParams, turnPolicy.EffectiveMode, fallbackInstr, threadID, codexVersion, entry, sendInterrupt)
		if startErr != nil {
			disposeSub()
			drainWork()
			return c.handleTurnStartFailure(ctx, run, &transMu, trans, entry, terminalCh, threadID, cwd, effectiveModel, mcpFP, devInstrHash, startErr)
		}

		if overloadAttempt == 0 {
			c.recordAppliedServiceTier(threadID, tierVal, hasTier, tierNull)
			nextHash := assembled.NextSystemPromptHash
			if nextHash == "" {
				nextHash = devInstrHash
			}
			c.rememberSystemPrompt(req.SessionID, assembled.NextSystemPromptAppend)
			if deliveredBriefing || (!ensured.briefingDelivered && !strings.HasPrefix(strings.TrimSpace(req.Text), "/")) || nextHash != ensured.prevDevInstrHash {
				c.persistThreadState(ctx, req.SessionID, run.SessionStore(), threadID, cwd, effectiveModel, effort, mcpFP, mcpNames, nextHash, deliveredBriefing || ensured.briefingDelivered || !strings.HasPrefix(strings.TrimSpace(req.Text), "/"))
			}
		}

		if tid := extractTurnIDFromStartResp(rawStart); tid != "" {
			bindCodexTurnID(tid)
		}

		select {
		case terminal = <-terminalCh:
		case <-ctx.Done():
			router.AbortAll()
			entry.triggerInterrupt()
			abortTimer := time.NewTimer(abortSettleTimeout)
			select {
			case terminal = <-terminalCh:
				abortTimer.Stop()
			case <-abortTimer.C:
				router.AbortAll()
				terminal = turnTerminalState{kind: "aborted"}
			}
		}

		entry.mu.Lock()
		abortedNow := ctx.Err() != nil || entry.interruptReq
		prevTurnID := entry.codexTurnID
		entry.mu.Unlock()
		if abortedNow || overloadAttempt >= maxServerOverloadRetries || !isServerOverloadedTurn(terminal) {
			break
		}

		delay := c.overloadRetryBaseDelay << overloadAttempt
		_ = run.Emit(ctx, pluginapi.EngineTurnEvent{
			Kind:         "retry",
			Text:         terminal.errorMsg,
			Attempt:      overloadAttempt + 1,
			MaxAttempts:  maxServerOverloadRetries,
			RetryAfterMs: int(delay.Milliseconds()),
		})
		if !waitRetryDelay(ctx, transportErrCh, delay) {
			terminal = resolveBackoffCancelState(transportErrCh)
			break
		}

		attemptMu.Lock()
		if prevTurnID != "" {
			ignoredTurnIDs[prevTurnID] = true
		}
		attemptSettled = false
		attemptMu.Unlock()
		entry.resetForContinuation()
		fileChanges.Clear()
		transMu.Lock()
		trans.ResetForContinuation(prevTurnID)
		transMu.Unlock()
		turnStartParams = stripParamKey(turnStartParams, "input")
		turnStartParams["input"] = []map[string]any{}
	}

	disposeSub()
	drainWork()
	entry.mu.Lock()
	aborted := ctx.Err() != nil || entry.interruptReq
	finalTurnID := entry.codexTurnID
	entry.mu.Unlock()
	activeBG := queryActiveBackgroundItemIDs(ctx, c.host, &transMu, trans, terminal, aborted, threadID, codexVersion)
	res := finalizeTurnResult(&transMu, trans, terminal, aborted, activeBG)
	if res.StopReason == "done" && finalTurnID != "" {
		c.appendPersistedTurnID(ctx, req.SessionID, run.SessionStore(), threadID, finalTurnID)
	}
	if res.StopReason == "error" && isTurnPoisoned(trans, &transMu, terminal.errorMsg, res.ErrorMessage) {
		c.markThreadPoisoned(ctx, run.SessionStore(), threadID, cwd, effectiveModel, mcpFP, devInstrHash)
	}
	return res
}
