// work_queue.go 提供回合通知无界保序队列、能力降级缓存、后台终端状态查询与热设置同步辅助。
package engine

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/translator"
)

// serialWorkQueue 保证同一回合所有通知严格 FIFO 串行执行，且入队永不阻塞 stdio 读协程、Drain 幂等安全。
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
		fn := q.items[0]
		q.items[0] = nil
		q.items = q.items[1:]
		q.mu.Unlock()
		fn()
	}
}

func (q *serialWorkQueue) Enqueue(fn func()) {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return
	}
	q.items = append(q.items, fn)
	q.cond.Signal()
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

func (e *activeTurnEntry) markReady() {
	e.mu.Lock()
	if !e.readyClosed && e.readyCh != nil {
		close(e.readyCh)
		e.readyClosed = true
	}
	e.mu.Unlock()
}

func (e *activeTurnEntry) resetForContinuation() {
	e.mu.Lock()
	e.codexTurnID = ""
	if e.readyClosed || e.readyCh == nil {
		e.readyCh = make(chan struct{})
		e.readyClosed = false
	}
	e.mu.Unlock()
}

type hostConfigPrewarmer interface {
	GetCachedConfig() (protocol.EffectiveConfigSummary, bool)
	ReadEffectiveConfig(ctx context.Context, cwd, codexVersion string) (protocol.EffectiveConfigSummary, error)
}

type hostLoadedThreadLister interface {
	ListLoadedThreads() []string
}

func (c *SessionCoordinator) capabilityCacheKey(codexVersion string) string {
	if v := strings.TrimSpace(codexVersion); v != "" {
		return "ver:" + v
	}
	if c.host != nil {
		if pid := strings.TrimSpace(derefStr(c.host.GetStatus().ProcID)); pid != "" {
			return "proc:" + pid
		}
	}
	return "default"
}

func (c *SessionCoordinator) isAdditionalContextUnsupported(codexVersion string) bool {
	key := c.capabilityCacheKey(codexVersion)
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.additionalCtxUnsupported[key]
}

func (c *SessionCoordinator) markAdditionalContextUnsupported(codexVersion string) {
	key := c.capabilityCacheKey(codexVersion)
	c.mu.Lock()
	if c.additionalCtxUnsupported == nil {
		c.additionalCtxUnsupported = make(map[string]bool)
	}
	c.additionalCtxUnsupported[key] = true
	c.mu.Unlock()
}

func (c *SessionCoordinator) isSummaryUnsupported(codexVersion string) bool {
	key := c.capabilityCacheKey(codexVersion)
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.summaryUnsupported[key]
}

func (c *SessionCoordinator) markSummaryUnsupported(codexVersion string) {
	key := c.capabilityCacheKey(codexVersion)
	c.mu.Lock()
	if c.summaryUnsupported == nil {
		c.summaryUnsupported = make(map[string]bool)
	}
	c.summaryUnsupported[key] = true
	c.mu.Unlock()
}

func (c *SessionCoordinator) resolveSummaryForTurn(codexVersion string) (string, bool) {
	if c.isSummaryUnsupported(codexVersion) {
		return "", false
	}
	return resolveTurnSummaryParam(c.host)
}

func (c *SessionCoordinator) prewarmEffectiveConfigAsync(codexVersion string) {
	reader, ok := c.host.(hostConfigPrewarmer)
	if !ok {
		return
	}
	if _, has := reader.GetCachedConfig(); has {
		return
	}
	go func(ver string) {
		pctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _ = reader.ReadEffectiveConfig(pctx, "", ver)
	}(codexVersion)
}

func (c *SessionCoordinator) recordThreadModel(threadID, model string) {
	tid, m := strings.TrimSpace(threadID), strings.TrimSpace(model)
	if tid == "" || m == "" {
		return
	}
	c.mu.Lock()
	if c.threadModelByThr == nil {
		c.threadModelByThr = make(map[string]string)
	}
	c.threadModelByThr[tid] = m
	c.mu.Unlock()
}

// SyncLiveThreadSettings 仅推送实际发生变化的 fastMode / defaultEffort 字段，并按各线程模型能力过滤且同步 lastServiceTierByThr。
func (c *SessionCoordinator) SyncLiveThreadSettings(ctx context.Context, prev, next protocol.PluginSettings) {
	if c == nil || c.host == nil {
		return
	}
	fastChanged := prev.FastMode != next.FastMode
	prevEff := normalizeEffortSetting(prev.DefaultEffort)
	nextEff := normalizeEffortSetting(next.DefaultEffort)
	effortChanged := prevEff != nextEff
	if !fastChanged && !effortChanged {
		return
	}
	lister, okL := c.host.(hostLoadedThreadLister)
	ext, okE := c.host.(hostExtendedOps)
	if !okL || !okE {
		return
	}
	threads := lister.ListLoadedThreads()
	if len(threads) == 0 {
		return
	}
	for _, tid := range threads {
		patch := map[string]any{}
		var nextTierRecord string
		updateTierRecord := false
		if fastChanged {
			if next.FastMode {
				if c.threadSupportsFast(ctx, tid) {
					patch["serviceTier"] = "fast"
					nextTierRecord, updateTierRecord = "fast", true
				}
			} else if c.lastAppliedServiceTier(tid) == "fast" {
				patch["serviceTier"] = nil
				nextTierRecord, updateTierRecord = "", true
			}
		}
		if effortChanged {
			if nextEff == "" {
				patch["effort"] = nil
			} else {
				patch["effort"] = nextEff
			}
		}
		if len(patch) == 0 {
			continue
		}
		if err := ext.UpdateThreadSettings(ctx, tid, patch, ""); err == nil && updateTierRecord {
			c.setLastServiceTier(tid, nextTierRecord)
		}
	}
}

func (c *SessionCoordinator) lastAppliedServiceTier(threadID string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastServiceTierByThr[strings.TrimSpace(threadID)]
}

func (c *SessionCoordinator) threadSupportsFast(ctx context.Context, threadID string) bool {
	c.mu.Lock()
	modelID := c.threadModelByThr[strings.TrimSpace(threadID)]
	c.mu.Unlock()
	if modelID == "" || c.discovery == nil {
		return false
	}
	meta, ok := c.discovery.LoadCachedModelMeta(ctx, modelID)
	return ok && meta.SupportsFast != nil && *meta.SupportsFast
}

func stripAdditionalContextAndPreserve(cur map[string]any, effectiveMode, systemPromptAppend string) map[string]any {
	next := stripParamKey(cur, "additionalContext")
	applyAdditionalContextFallback(next, effectiveMode, systemPromptAppend)
	return next
}

// applyAdditionalContextFallback 在旧版 CLI 不支持 additionalContext 时保留宿主系统指令：
// 非 plan 模式剥离 collaborationMode 使线程级 developerInstructions 生效；plan 模式将指令前置于输入文本。
func applyAdditionalContextFallback(params map[string]any, effectiveMode, systemPromptAppend string) {
	trimmed := strings.TrimSpace(systemPromptAppend)
	if effectiveMode != "plan" {
		delete(params, "collaborationMode")
		return
	}
	if trimmed == "" {
		return
	}
	rawInput, _ := params["input"].([]map[string]any)
	if len(rawInput) == 0 {
		return
	}
	const marker = "<plume_system_context>"
	if txt, _ := rawInput[0]["text"].(string); strings.Contains(txt, marker) {
		return
	}
	prefix := marker + "\n" + trimmed + "\n</plume_system_context>"
	cp := make([]map[string]any, 0, len(rawInput)+1)
	cp = append(cp, map[string]any{"type": "text", "text": prefix})
	cp = append(cp, rawInput...)
	params["input"] = cp
}

func queryActiveBackgroundItemIDs(
	ctx context.Context,
	h SessionHost,
	transMu *sync.Mutex,
	trans *translator.TurnTranslator,
	st turnTerminalState,
	aborted bool,
	threadID, codexVersion string,
) map[string]bool {
	if aborted || st.kind != "completed" || st.status != "completed" {
		return nil
	}
	transMu.Lock()
	hasOpen := trans.HasOpenCommandTools()
	transMu.Unlock()
	if !hasOpen {
		return nil
	}
	ext, ok := h.(hostExtendedOps)
	if !ok {
		return nil
	}
	qctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	terms, err := ext.ListBackgroundTerminals(qctx, threadID, codexVersion)
	if err != nil || len(terms) == 0 {
		return nil
	}
	active := make(map[string]bool, len(terms))
	for _, term := range terms {
		if id := strings.TrimSpace(term.ItemID); id != "" {
			active[id] = true
		}
	}
	return active
}

func (c *SessionCoordinator) requestTitleTurnWithFallback(ctx context.Context, params map[string]any, codexVersion string) error {
	cur := params
	strippedSummary := false
	for {
		_, err := c.host.Request(ctx, protocol.MethodTurnStart, cur, turnStartTimeout, codexVersion)
		if err == nil {
			if strippedSummary {
				c.markSummaryUnsupported(codexVersion)
			}
			return nil
		}
		if isAbortErr(ctx, err) {
			return err
		}
		corpus := collectErrorCorpus(err)
		if reInvalidParamsError.MatchString(corpus) {
			if cur["approvalsReviewer"] != nil && reApprovalsReviewerError.MatchString(corpus) {
				cur = stripParamKey(cur, "approvalsReviewer")
				continue
			}
			if cur["summary"] != nil {
				strippedSummary = true
				cur = stripParamKey(cur, "summary")
				continue
			}
			if cur["approvalsReviewer"] != nil {
				cur = stripParamKey(cur, "approvalsReviewer")
				continue
			}
		}
		return err
	}
}

func resolveBackoffCancelState(transportErrCh <-chan struct{}) turnTerminalState {
	select {
	case <-transportErrCh:
		return turnTerminalState{kind: "transport_error", errorMsg: "Codex app-server transport closed during retry backoff"}
	default:
		return turnTerminalState{kind: "aborted"}
	}
}
