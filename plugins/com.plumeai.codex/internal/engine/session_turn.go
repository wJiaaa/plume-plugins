// session_turn.go 实现单线程上的回合订阅、通知串行翻译队列、反向审批绑定与中止收尾。
package engine

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/policy"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/translator"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func (c *SessionCoordinator) executeTurnOnThread(
	ctx context.Context,
	run TurnRun,
	ensured ensuredThreadResult,
	cwd, effectiveModel, effort, codexVersion string,
	turnPolicy policy.TurnPolicy,
	tierVal string,
	hasTier, tierNull bool,
	mcpFP string,
	mcpNames []string,
	devInstrHash string,
) pluginapi.EngineTurnResult {
	threadID := ensured.threadID
	req := run.Request()
	ignoredTurnIDs := c.snapshotCompletedTurnIDs(threadID)

	var transMu sync.Mutex
	lastObservedWin := 0
	trans := translator.New(translator.Options{
		Emit: func(ev pluginapi.EngineTurnEvent) error {
			if ev.Kind == "context_estimate" && ev.WindowTokens > 0 && effectiveModel != "" && ev.WindowTokens != lastObservedWin {
				lastObservedWin = ev.WindowTokens
				if c.onObservedContextWindow != nil {
					win := ev.WindowTokens
					go func() {
						wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
						defer cancel()
						c.onObservedContextWindow(wctx, effectiveModel, win)
					}()
				}
			}
			return run.Emit(ctx, ev)
		},
		IgnoredTurnIDs: ignoredTurnIDs,
	})
	router := policy.NewServerRequestRouter()

	terminalCh := make(chan turnTerminalState, 1)
	var settleOnce sync.Once
	settle := func(st turnTerminalState) {
		settleOnce.Do(func() { terminalCh <- st })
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
		if norm == "" || ignoredTurnIDs[norm] {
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
		if ignoredTurnIDs[tid] {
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
					settle(turnTerminalState{kind: "completed", status: info.status, errorMsg: info.errorMsg})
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
					status := "completed"
					errMsg := ""
					if notice.Turn != nil {
						if s := strVal(notice.Turn["status"]); s != "" {
							status = s
						}
						if notice.Turn["error"] != nil {
							errMsg = formatRawTurnError(notice.Turn["error"])
						}
					}
					if noticeTID != "" {
						bindCodexTurnID(noticeTID)
						c.recordCompletedTurnID(threadID, noticeTID)
					}
					settle(turnTerminalState{kind: "completed", status: status, errorMsg: errMsg})
				}
			})
		},
		OnServerRequest: func(_ context.Context, method string, params map[string]any, reqID protocol.RPCID) (any, error) {
			return router.HandleRequest(ctx, method, params, reqID, policy.ServerRequestContext{
				Actor:          run,
				PermissionMode: req.PermissionMode,
				ReadOnly:       req.ReadOnly,
				CWD:            cwd,
			})
		},
		OnTransportError: func(err error) {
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

	userText, deliveredBriefing := PrependBriefingToUserText(req.Text, req.Briefing, !ensured.briefingDelivered)
	var mediaReader MediaReader
	if mr, ok := run.(MediaReader); ok {
		mediaReader = mr
	}
	turnStartParams := map[string]any{
		"threadId":       threadID,
		"input":          BuildCodexUserInputWithMedia(ctx, userText, req.Attachments, mediaReader),
		"cwd":            cwd,
		"summary":        "auto",
		"approvalPolicy": turnPolicy.TurnApprovalPolicy,
		"sandboxPolicy":  turnPolicy.TurnSandboxPolicy,
	}
	if effectiveModel != "" {
		turnStartParams["model"] = effectiveModel
	}
	if effort != "" {
		turnStartParams["effort"] = effort
	}
	if turnPolicy.CollaborationMode != nil {
		turnStartParams["collaborationMode"] = turnPolicy.CollaborationMode
	}
	if hasTier {
		if tierNull {
			turnStartParams["serviceTier"] = nil
		} else {
			turnStartParams["serviceTier"] = tierVal
		}
	}

	rawStart, startErr := c.dispatchTurnStart(ctx, turnStartParams, turnPolicy.EffectiveMode, threadID, codexVersion, entry, sendInterrupt)
	if startErr != nil {
		if isAbortErr(ctx, startErr) {
			entry.triggerInterrupt()
			var st turnTerminalState
			select {
			case st = <-terminalCh:
			default:
				st = turnTerminalState{kind: "aborted"}
			}
			disposeSub()
			drainWork()
			return finalizeTurnResult(&transMu, trans, st, true)
		}
		if translator.IsPoisonedThreadError(collectErrorCorpus(startErr)) {
			c.markThreadPoisoned(ctx, run.SessionStore(), threadID, cwd, effectiveModel, mcpFP, devInstrHash)
		}
		disposeSub()
		drainWork()
		return finalizeTurnResult(&transMu, trans, turnTerminalState{
			kind:     "transport_error",
			errorMsg: translator.FormatErrorMessage(startErr),
		}, false)
	}

	c.recordAppliedServiceTier(threadID, tierVal, hasTier, tierNull)
	if deliveredBriefing || (!ensured.briefingDelivered && !strings.HasPrefix(strings.TrimSpace(req.Text), "/")) {
		c.persistThreadState(ctx, run.SessionStore(), threadID, cwd, effectiveModel, mcpFP, mcpNames, devInstrHash, true)
	}

	var startResp struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	_ = json.Unmarshal(rawStart, &startResp)
	if startResp.Turn.ID != "" {
		bindCodexTurnID(startResp.Turn.ID)
	}

	var terminal turnTerminalState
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

	disposeSub()
	drainWork()
	entry.mu.Lock()
	aborted := ctx.Err() != nil || entry.interruptReq
	entry.mu.Unlock()
	res := finalizeTurnResult(&transMu, trans, terminal, aborted)
	if res.StopReason == "error" && isTurnPoisoned(trans, &transMu, terminal.errorMsg, res.ErrorMessage) {
		c.markThreadPoisoned(ctx, run.SessionStore(), threadID, cwd, effectiveModel, mcpFP, devInstrHash)
	}
	return res
}

func isTurnPoisoned(trans *translator.TurnTranslator, mu *sync.Mutex, msgs ...string) bool {
	for _, m := range msgs {
		if translator.IsPoisonedThreadError(m) {
			return true
		}
	}
	mu.Lock()
	defer mu.Unlock()
	for _, te := range []*translator.TurnError{trans.CompletionError, trans.LastError} {
		if te != nil && (translator.IsPoisonedThreadError(te.Message) || translator.IsPoisonedThreadError(te.AdditionalDetails)) {
			return true
		}
	}
	return false
}

func (c *SessionCoordinator) markThreadPoisoned(ctx context.Context, store KVStore, threadID, cwd, model, mcpFP, devInstrHash string) {
	if store == nil || threadID == "" {
		return
	}
	baseCtx := context.Background()
	if ctx != nil {
		baseCtx = context.WithoutCancel(ctx)
	}
	pctx, cancel := context.WithTimeout(baseCtx, 5*time.Second)
	defer cancel()
	if err := store.Set(pctx, SessionThreadStateKey, StoredThreadState{
		ThreadID:       threadID,
		CWD:            cwd,
		Model:          model,
		MCPFingerprint: mcpFP,
		DevInstrHash:   devInstrHash,
		Poisoned:       true,
		UpdatedAtMs:    time.Now().UnixMilli(),
	}); err != nil && c.logger != nil {
		c.logger.Warn("Failed to persist poisoned codex thread state", "threadId", threadID, "error", err.Error())
	}
}
