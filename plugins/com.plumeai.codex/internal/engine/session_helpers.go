// session_helpers.go 实现 turn/start 派发回退、fast 模式档位状态跟踪、历史回合记录与通知字段提取。
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/translator"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

type serialWorkQueue struct {
	mu     sync.Mutex
	cond   *sync.Cond
	items  []func()
	closed bool
	done   chan struct{}
}

func newSerialWorkQueue() *serialWorkQueue {
	q := &serialWorkQueue{done: make(chan struct{})}
	q.cond = sync.NewCond(&q.mu)
	go q.run()
	return q
}

func (q *serialWorkQueue) run() {
	defer close(q.done)
	for {
		q.mu.Lock()
		for len(q.items) == 0 && !q.closed {
			q.cond.Wait()
		}
		if len(q.items) == 0 && q.closed {
			q.mu.Unlock()
			return
		}
		batch := q.items
		q.items = nil
		q.mu.Unlock()
		for _, fn := range batch {
			fn()
		}
	}
}

func (q *serialWorkQueue) Enqueue(fn func()) {
	q.mu.Lock()
	if !q.closed {
		q.items = append(q.items, fn)
		q.cond.Signal()
	}
	q.mu.Unlock()
}

func (q *serialWorkQueue) Drain() {
	q.mu.Lock()
	if !q.closed {
		q.closed = true
		q.cond.Broadcast()
	}
	q.mu.Unlock()
	<-q.done
}

func (c *SessionCoordinator) dispatchTurnStart(
	ctx context.Context,
	params map[string]any,
	effectiveMode, threadID, codexVersion string,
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

	raw, err := runRequest(params)
	if err == nil {
		return raw, nil
	}
	if isAbortErr(ctx, err) {
		return nil, err
	}

	corpus := collectErrorCorpus(err)
	// full 模式下若旧版 Codex 拒绝 granular 审批对象（-32602），平滑回退为 "never" 重试一次。
	if effectiveMode == "full" {
		if _, isObj := params["approvalPolicy"].(map[string]any); isObj && reInvalidParamsError.MatchString(corpus) {
			if c.logger != nil {
				c.logger.Warn("Codex rejected granular approvalPolicy in full mode; retrying with 'never'", "threadId", threadID, "error", corpus)
			}
			fallback := make(map[string]any, len(params))
			for k, v := range params {
				fallback[k] = v
			}
			fallback["approvalPolicy"] = "never"
			raw2, err2 := runRequest(fallback)
			if err2 == nil {
				return raw2, nil
			}
			err = err2
			corpus = collectErrorCorpus(err2)
		}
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

func (c *SessionCoordinator) resolveThreadEnsureServiceTier(threadID string, settings protocol.PluginSettings, supportsFast *bool) (string, bool, bool) {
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

func finalizeTurnResult(transMu *sync.Mutex, trans *translator.TurnTranslator, st turnTerminalState, aborted bool) pluginapi.EngineTurnResult {
	transMu.Lock()
	defer transMu.Unlock()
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

type turnCompletedInfo struct {
	turnID   string
	status   string
	errorMsg string
}

func extractTurnIDFromParams(params map[string]any) string {
	if params == nil {
		return ""
	}
	if s := strings.TrimSpace(strVal(params["turnId"])); s != "" {
		return s
	}
	if turn, ok := params["turn"].(map[string]any); ok {
		if s := strings.TrimSpace(strVal(turn["id"])); s != "" {
			return s
		}
	}
	return ""
}

func extractTurnCompletedInfo(params map[string]any) turnCompletedInfo {
	info := turnCompletedInfo{status: "completed"}
	if params == nil {
		return info
	}
	info.turnID = extractTurnIDFromParams(params)
	if turn, ok := params["turn"].(map[string]any); ok {
		if s := strings.TrimSpace(strVal(turn["status"])); s != "" {
			info.status = s
		}
		if turn["error"] != nil {
			info.errorMsg = formatRawTurnError(turn["error"])
		}
	} else {
		if s := strings.TrimSpace(strVal(params["status"])); s != "" {
			info.status = s
		}
		if params["error"] != nil {
			info.errorMsg = formatRawTurnError(params["error"])
		}
	}
	return info
}

func extractResolvedRequestID(params map[string]any) (protocol.RPCID, bool) {
	if params == nil {
		return protocol.RPCID{}, false
	}
	rawVal, ok := params["requestId"]
	if !ok {
		rawVal, ok = params["id"]
	}
	if !ok || rawVal == nil {
		return protocol.RPCID{}, false
	}
	b, err := json.Marshal(rawVal)
	if err != nil {
		return protocol.RPCID{}, false
	}
	return protocol.ParseRPCID(b)
}

func formatRawTurnError(raw any) string {
	if raw == nil {
		return ""
	}
	if s, ok := raw.(string); ok {
		return translator.FormatCodexError(&translator.TurnError{Message: s}).Message
	}
	if rec, ok := raw.(map[string]any); ok {
		te := &translator.TurnError{
			Message:           strVal(rec["message"]),
			CodexErrorInfo:    rec["codexErrorInfo"],
			AdditionalDetails: strVal(rec["additionalDetails"]),
		}
		return translator.FormatCodexError(te).Message
	}
	return ""
}

func isAbortErr(ctx context.Context, err error) bool {
	if ctx != nil && ctx.Err() != nil {
		return true
	}
	return errors.Is(err, context.Canceled)
}
