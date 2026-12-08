// session_helpers.go 实现 turn/start 派发回退、fast 模式档位状态跟踪、历史回合记录与通知字段提取。
package engine

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/translator"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func (c *SessionCoordinator) dispatchTurnStart(
	ctx context.Context,
	params map[string]any,
	effectiveMode, systemPromptAppend, threadID, codexVersion string,
	entry *activeTurnEntry,
	sendInterrupt func(targetTurnID string),
) (json.RawMessage, error) {
	runRequest := func(reqParams map[string]any) (json.RawMessage, error) {
		type startRes struct {
			raw json.RawMessage
			err error
		}
		resCh := make(chan startRes, 1)
		// 不把回合 ctx 直接透传给 turn/start，以便在用户取消时仍能捕获取消后迟到的 turn.id 并补发 turn/interrupt。
		go func() {
			raw, err := c.host.Request(context.Background(), protocol.MethodTurnStart, reqParams, turnStartTimeout, codexVersion)
			resCh <- startRes{raw: raw, err: err}
		}()

		select {
		case res := <-resCh:
			return res.raw, res.err
		case <-ctx.Done():
			go func() {
				res := <-resCh
				if res.err != nil {
					return
				}
				var parsed struct {
					Turn struct {
						ID string `json:"id"`
					} `json:"turn"`
				}
				_ = json.Unmarshal(res.raw, &parsed)
				lateID := strings.TrimSpace(parsed.Turn.ID)
				if lateID == "" {
					return
				}
				entry.mu.Lock()
				alreadySent := entry.interruptSentFor == lateID
				if !alreadySent {
					entry.interruptSentFor = lateID
				}
				entry.mu.Unlock()
				if !alreadySent {
					sendInterrupt(lateID)
				}
			}()
			return nil, ctx.Err()
		}
	}

	cur := params
	strippedAddCtx, explicitAddCtx := false, false
	strippedSummary, explicitSummary := false, false
	for {
		raw, err := runRequest(cur)
		if err == nil {
			if strippedAddCtx {
				c.markAdditionalContextUnsupported(codexVersion)
			}
			if strippedSummary {
				c.markSummaryUnsupported(codexVersion)
			}
			return raw, nil
		}
		if isAbortErr(ctx, err) {
			return nil, err
		}
		corpus := collectErrorCorpus(err)
		if reInvalidParamsError.MatchString(corpus) {
			if cur["additionalContext"] != nil && reAdditionalContextError.MatchString(corpus) {
				strippedAddCtx, explicitAddCtx = true, true
				cur = stripAdditionalContextAndPreserve(cur, effectiveMode, systemPromptAppend)
				continue
			}
			if cur["approvalsReviewer"] != nil && reApprovalsReviewerError.MatchString(corpus) {
				cur = stripParamKey(cur, "approvalsReviewer")
				continue
			}
			if cur["summary"] != nil && reSummaryParamError.MatchString(corpus) {
				strippedSummary, explicitSummary = true, true
				cur = stripParamKey(cur, "summary")
				continue
			}
			if effectiveMode == "full" {
				if _, isObj := cur["approvalPolicy"].(map[string]any); isObj {
					cur = stripParamKey(cur, "approvalPolicy")
					cur["approvalPolicy"] = "never"
					continue
				}
			}
			if cur["additionalContext"] != nil {
				strippedAddCtx = true
				cur = stripAdditionalContextAndPreserve(cur, effectiveMode, systemPromptAppend)
				continue
			}
			if cur["approvalsReviewer"] != nil {
				cur = stripParamKey(cur, "approvalsReviewer")
				continue
			}
			if cur["summary"] != nil {
				strippedSummary = true
				cur = stripParamKey(cur, "summary")
				continue
			}
		}
		if explicitAddCtx {
			c.markAdditionalContextUnsupported(codexVersion)
		}
		if explicitSummary {
			c.markSummaryUnsupported(codexVersion)
		}
		// turn/start 超时往往意味着共享 app-server 已僵死，重启宿主池避免后续回合持续卡死。
		if reTimeoutError.MatchString(corpus) {
			if c.logger != nil {
				c.logger.Warn("Codex turn/start timed out; restarting shared app-server host", "threadId", threadID, "error", corpus)
			}
			go func() {
				if _, rerr := c.host.Restart(context.Background(), "turn_start_timeout", codexVersion); rerr != nil && c.logger != nil {
					c.logger.Warn("Failed to restart app-server after turn/start timeout", "error", rerr.Error())
				}
			}()
		}
		return nil, err
	}
}

func (c *SessionCoordinator) resolveThreadEnsureServiceTier(threadID string, settings protocol.PluginSettings, supportsFast *bool) (string, bool, bool) {
	return c.resolveTurnServiceTier(threadID, settings, supportsFast)
}

func (c *SessionCoordinator) resolveTurnServiceTier(threadID string, settings protocol.PluginSettings, supportsFast *bool) (string, bool, bool) {
	if settings.FastMode && supportsFast != nil && *supportsFast {
		return "fast", true, false
	}
	c.mu.Lock()
	last := c.lastServiceTierByThr[threadID]
	c.mu.Unlock()
	if last == "fast" {
		return "", true, true
	}
	return "", false, false
}

func (c *SessionCoordinator) setLastServiceTier(threadID, tier string) {
	c.mu.Lock()
	c.lastServiceTierByThr[threadID] = tier
	c.mu.Unlock()
}

func (c *SessionCoordinator) setLastServiceTierIfUnset(threadID, tier string) {
	c.mu.Lock()
	if _, exists := c.lastServiceTierByThr[threadID]; !exists {
		c.lastServiceTierByThr[threadID] = tier
	}
	c.mu.Unlock()
}

func (c *SessionCoordinator) recordAppliedServiceTier(threadID, tierVal string, hasTier, tierNull bool) {
	if !hasTier {
		return
	}
	c.mu.Lock()
	if tierNull {
		delete(c.lastServiceTierByThr, threadID)
	} else {
		c.lastServiceTierByThr[threadID] = tierVal
	}
	c.mu.Unlock()
}

func (c *SessionCoordinator) snapshotCompletedTurnIDs(threadID string) map[string]bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	list := c.completedTurnsByThr[threadID]
	if len(list) == 0 {
		return nil
	}
	out := make(map[string]bool, len(list))
	for _, id := range list {
		out[id] = true
	}
	return out
}

func (c *SessionCoordinator) recordCompletedTurnID(threadID, turnID string) {
	if threadID == "" || turnID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	list := c.completedTurnsByThr[threadID]
	for _, existing := range list {
		if existing == turnID {
			return
		}
	}
	list = append(list, turnID)
	if len(list) > maxCompletedTurnPerThr {
		list = list[len(list)-maxCompletedTurnPerThr:]
	}
	c.completedTurnsByThr[threadID] = list
}

func (c *SessionCoordinator) findActiveTurn(turnID, sessionID string) *activeTurnEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	if tid := strings.TrimSpace(turnID); tid != "" {
		if entry := c.activeTurns[tid]; entry != nil {
			return entry
		}
	}
	if sid := strings.TrimSpace(sessionID); sid != "" {
		for _, entry := range c.activeTurns {
			if entry.sessionID == sid {
				return entry
			}
		}
	}
	return nil
}

func finalizeTurnResult(transMu *sync.Mutex, trans *translator.TurnTranslator, st turnTerminalState, aborted bool, activeBG map[string]bool) pluginapi.EngineTurnResult {
	transMu.Lock()
	defer transMu.Unlock()
	if aborted || st.kind == "transport_error" || st.status == "failed" || st.status == "interrupted" {
		_ = trans.CloseUnfinishedTools(true, nil)
	} else if len(activeBG) > 0 || trans.HasOpenCommandTools() {
		_ = trans.CloseUnfinishedTools(false, activeBG)
	}
	switch st.kind {
	case "aborted":
		return trans.BuildResult("aborted", "")
	case "transport_error":
		if aborted {
			return trans.BuildResult("aborted", "")
		}
		return trans.BuildResult("error", st.errorMsg)
	default:
		if aborted && st.status != "completed" {
			return trans.BuildResult("aborted", "")
		}
		if st.status == "interrupted" {
			return trans.BuildResult("aborted", "")
		}
		if st.status == "failed" {
			return trans.BuildResult("error", st.errorMsg)
		}
		return trans.BuildResult("", "")
	}
}

func terminateThreadBackgroundTerminals(h SessionHost, ctx context.Context, threadID, codexVersion string) {
	tid := strings.TrimSpace(threadID)
	if h == nil || tid == "" || h.GetStatus().State != "running" {
		return
	}
	if ext, ok := h.(hostExtendedOps); ok {
		ext.TerminateBackgroundTerminals(ctx, tid, codexVersion)
		return
	}
	raw, err := h.Request(ctx, protocol.MethodThreadBackgroundTerminalsList, map[string]any{"threadId": tid}, 5*time.Second, codexVersion)
	if err != nil {
		return
	}
	var resp struct {
		Data      []protocol.BackgroundTerminal `json:"data"`
		Terminals []protocol.BackgroundTerminal `json:"terminals"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return
	}
	terms := resp.Data
	if len(terms) == 0 {
		terms = resp.Terminals
	}
	for _, term := range terms {
		if pid := strings.TrimSpace(term.ProcessID); pid != "" {
			_, _ = h.Request(ctx, protocol.MethodThreadBackgroundTerminalsTerminate, map[string]any{
				"threadId":  tid,
				"processId": pid,
			}, 5*time.Second, codexVersion)
		}
	}
}

func cloneBoolMap(src map[string]bool) map[string]bool {
	out := make(map[string]bool, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func extractTurnIDFromStartResp(raw json.RawMessage) string {
	var parsed struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	_ = json.Unmarshal(raw, &parsed)
	return strings.TrimSpace(parsed.Turn.ID)
}

func (c *SessionCoordinator) handleTurnStartFailure(
	ctx context.Context,
	run TurnRun,
	transMu *sync.Mutex,
	trans *translator.TurnTranslator,
	entry *activeTurnEntry,
	terminalCh <-chan turnTerminalState,
	threadID, cwd, effectiveModel, mcpFP, devInstrHash string,
	startErr error,
) pluginapi.EngineTurnResult {
	if isAbortErr(ctx, startErr) {
		entry.triggerInterrupt()
		var st turnTerminalState
		select {
		case st = <-terminalCh:
		default:
			st = turnTerminalState{kind: "aborted"}
		}
		return finalizeTurnResult(transMu, trans, st, true, nil)
	}
	if translator.IsPoisonedThreadError(collectErrorCorpus(startErr)) {
		c.markThreadPoisoned(ctx, run.SessionStore(), threadID, cwd, effectiveModel, mcpFP, devInstrHash)
	}
	return finalizeTurnResult(transMu, trans, turnTerminalState{
		kind:     "transport_error",
		errorMsg: translator.FormatErrorMessage(startErr),
	}, false, nil)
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

func normalizeSteerPermissionMode(mode string) string {
	norm := strings.ToLower(strings.TrimSpace(mode))
	if norm == "" {
		return "auto"
	}
	return norm
}
