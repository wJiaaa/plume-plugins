// router.go 实现线程订阅生命周期、通知与超限事件路由及子线程 ServerRequest 回流分发。
package host

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
)

const (
	unclaimedBufferLimit = 32
	unclaimedBufferTTL   = 5 * time.Second
	maxBufferedThreads   = 128
)

type threadSubscription struct {
	deliverMu    sync.Mutex
	handlers     protocol.ThreadSubscriptionHandlers
	releaseLease func()
}

type bufferedThreadEvent struct {
	oversized bool
	method    string
	params    map[string]any
	event     protocol.OversizedNotification
	timestamp time.Time
}

// SubscribeThread 注册线程事件处理器并回放未过期的早到缓冲事件，返回幂等注销函数。
func (h *AppServerHost) SubscribeThread(threadID string, handlers protocol.ThreadSubscriptionHandlers) func() {
	sub := &threadSubscription{handlers: handlers}
	if h.pool != nil {
		if release, err := h.pool.AcquireLease(sharedServerPoolKey); err == nil {
			sub.releaseLease = release
		}
	}
	// 先持有 sub.deliverMu 再注册订阅并完成回放，确保并发实时通知严格排在早到缓冲事件之后。
	sub.deliverMu.Lock()
	h.mu.Lock()
	h.subscriptions[threadID] = sub
	h.notifyLineageWaitersLocked(threadID, "")
	drained := h.takeUnclaimedBufferLocked(threadID)
	h.mu.Unlock()

	h.replayBuffered(threadID, sub, drained)
	sub.deliverMu.Unlock()

	active := true
	return func() {
		var release func()
		h.mu.Lock()
		if !active {
			h.mu.Unlock()
			return
		}
		active = false
		if h.subscriptions[threadID] == sub {
			delete(h.subscriptions, threadID)
		}
		release = sub.releaseLease
		sub.releaseLease = nil
		h.mu.Unlock()
		if release != nil {
			release()
		}
	}
}

// IsThreadLoaded 报告线程是否已在当前活跃 app-server 进程中加载。
func (h *AppServerHost) IsThreadLoaded(threadID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.session != nil && !h.session.client.IsClosed() && h.loadedThreads[threadID]
}

// MarkThreadLoaded 标记线程已在当前 app-server 会话中加载。
func (h *AppServerHost) MarkThreadLoaded(threadID string) {
	if threadID == "" {
		return
	}
	h.mu.Lock()
	h.loadedThreads[threadID] = true
	h.mu.Unlock()
}

// WaitForThreadClosed 等待指定线程收到 thread/closed 通知，超时或宿主关闭时返回 false。
func (h *AppServerHost) WaitForThreadClosed(ctx context.Context, threadID string, timeout time.Duration) bool {
	if threadID == "" || timeout <= 0 {
		return false
	}
	ch := make(chan bool, 1)
	h.mu.Lock()
	h.nextWaiterID++
	id := h.nextWaiterID
	bucket := h.threadClosedWaiters[threadID]
	if bucket == nil {
		bucket = make(map[uint64]chan bool)
		h.threadClosedWaiters[threadID] = bucket
	}
	bucket[id] = ch
	h.mu.Unlock()

	defer func() {
		h.mu.Lock()
		if b := h.threadClosedWaiters[threadID]; b != nil {
			delete(b, id)
			if len(b) == 0 {
				delete(h.threadClosedWaiters, threadID)
			}
		}
		h.mu.Unlock()
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var ctxDone <-chan struct{}
	if ctx != nil {
		ctxDone = ctx.Done()
	}
	select {
	case closed := <-ch:
		return closed
	case <-timer.C:
		return false
	case <-ctxDone:
		return false
	}
}

// UnsubscribeThread 清理本地订阅/血缘并向 app-server 发送 thread/unsubscribe。
func (h *AppServerHost) UnsubscribeThread(ctx context.Context, threadID string) {
	var release func()
	h.mu.Lock()
	if sub := h.subscriptions[threadID]; sub != nil {
		release = sub.releaseLease
		sub.releaseLease = nil
	}
	delete(h.subscriptions, threadID)
	h.deleteUnclaimedBufferLocked(threadID)
	delete(h.loadedThreads, threadID)
	for child := range h.childToRoot {
		if child == threadID || h.resolveRootThreadIDLocked(child) == threadID {
			delete(h.childToRoot, child)
		}
	}
	sess := h.session
	h.mu.Unlock()
	if release != nil {
		release()
	}

	if sess != nil && !sess.client.IsClosed() {
		if ctx == nil {
			ctx = context.Background()
		}
		if _, err := sess.client.Request(ctx, protocol.MethodThreadUnsubscribe, map[string]any{"threadId": threadID}, h.requestTimeout); err != nil && h.logger != nil {
			h.logger.Warn("Codex thread/unsubscribe failed", "threadId", threadID, "error", err.Error())
		}
	}
}

func (h *AppServerHost) routeNotification(method string, params map[string]any) {
	if method == "account/rateLimits/updated" {
		// 0.174.0 rolling update 为稀疏更新，空字段不得覆盖既有快照，且忽略非 codex 模型专属桶。
		h.captureRateLimitsPayload(params, true)
		return
	}
	if method == "skills/changed" {
		if cb := h.onSkillsChanged; cb != nil {
			go cb()
		}
		return
	}
	if method == "mcpServer/startupStatus/updated" {
		h.captureMCPStartupStatus(params)
		return
	}
	if method == "thread/started" {
		tid, parentID := extractParentThreadIDFromThreadStarted(params)
		if tid != "" && parentID != "" {
			h.mu.Lock()
			h.registerChildLineageLocked(tid, parentID)
			rootID := h.resolveRootThreadIDLocked(tid)
			h.mu.Unlock()
			h.deliverChildNotification(rootID, tid, method, params)
			return
		}
		if tid != "" {
			h.deliverOrBufferNotification(tid, method, params)
		}
		return
	}
	if method == protocol.MethodThreadReadStateChanged {
		h.handleThreadReadStateChanged(params)
		return
	}
	if method == protocol.MethodThreadClosed {
		tid := extractThreadIDFromParams(params)
		if tid == "" {
			return
		}
		h.mu.Lock()
		delete(h.loadedThreads, tid)
		delete(h.threadStatuses, tid)
		delete(h.attemptedReadRev, tid)
		h.notifyThreadClosedLocked(tid)
		_, isChild := h.childToRoot[tid]
		rootID := tid
		if isChild {
			rootID = h.resolveRootThreadIDLocked(tid)
		}
		sub := h.subscriptions[tid]
		h.mu.Unlock()
		if isChild {
			h.deliverChildNotification(rootID, tid, method, params)
			return
		}
		if sub != nil && sub.handlers.OnNotification != nil {
			sub.deliverMu.Lock()
			sub.handlers.OnNotification(method, params)
			sub.deliverMu.Unlock()
		}
		return
	}
	if method == "thread/status/changed" {
		h.captureThreadStatusChanged(params)
	}
	if method == "item/started" || method == "item/updated" || method == "item/completed" {
		parentID, children := extractSubagentChildrenFromItemNotification(params)
		if parentID != "" && len(children) > 0 {
			h.mu.Lock()
			for _, childID := range children {
				h.registerChildLineageLocked(childID, parentID)
			}
			h.mu.Unlock()
		}
	}

	tid := extractThreadIDFromParams(params)
	if tid == "" {
		switch method {
		case "turn/plan/updated":
			h.deliverIfSingleSubscription(method, params)
		case "configWarning", "deprecationNotice", "guardianWarning", "warning":
			h.deliverWarningOrLog(method, params)
		}
		return
	}

	h.mu.Lock()
	_, isChild := h.childToRoot[tid]
	rootID := tid
	if isChild {
		rootID = h.resolveRootThreadIDLocked(tid)
	}
	h.mu.Unlock()

	if isChild {
		if method == protocol.MethodServerRequestResolved {
			h.deliverOrBufferNotification(rootID, method, params)
			return
		}
		if isFileChangeNotification(method, params) {
			h.deliverChildFileChange(rootID, method, params)
		}
		h.deliverChildNotification(rootID, tid, method, params)
		return
	}
	h.deliverOrBufferNotification(tid, method, params)
}

func (h *AppServerHost) routeOversizedNotification(ev protocol.OversizedNotification) {
	if ev.ThreadID == "" {
		return
	}
	h.mu.Lock()
	if _, isChild := h.childToRoot[ev.ThreadID]; isChild {
		h.mu.Unlock()
		return
	}
	sub := h.subscriptions[ev.ThreadID]
	if sub == nil {
		h.pushUnclaimedEventLocked(ev.ThreadID, bufferedThreadEvent{
			oversized: true,
			event:     ev,
			timestamp: time.Now(),
		})
		h.mu.Unlock()
		return
	}
	h.mu.Unlock()

	if sub.handlers.OnOversizedNotification != nil {
		sub.deliverMu.Lock()
		sub.handlers.OnOversizedNotification(ev)
		sub.deliverMu.Unlock()
	}
}

func (h *AppServerHost) routeServerRequest(ctx context.Context, method string, params map[string]any, reqID protocol.RPCID) (any, error) {
	rawTID := extractThreadIDFromParams(params)
	h.mu.Lock()
	var sub *threadSubscription
	needWait := false
	if rawTID != "" {
		targetTID := h.resolveRootThreadIDLocked(rawTID)
		sub = h.subscriptions[targetTID]
		_, directSub := h.subscriptions[rawTID]
		_, knownChild := h.childToRoot[rawTID]
		if (sub == nil || sub.handlers.OnServerRequest == nil) && !directSub && !knownChild && h.lineageWaitTimeout > 0 {
			needWait = true
		}
	}
	h.mu.Unlock()

	if needWait {
		h.waitForThreadRoute(ctx, rawTID, h.lineageWaitTimeout)
		h.mu.Lock()
		targetTID := h.resolveRootThreadIDLocked(rawTID)
		sub = h.subscriptions[targetTID]
		h.mu.Unlock()
	}

	if sub == nil || sub.handlers.OnServerRequest == nil {
		return nil, &protocol.RPCError{
			Code:    protocol.CodeMethodNotFound,
			Message: fmt.Sprintf("No active thread handler for server request %q", method),
			Method:  method,
		}
	}
	return sub.handlers.OnServerRequest(ctx, method, params, reqID)
}
