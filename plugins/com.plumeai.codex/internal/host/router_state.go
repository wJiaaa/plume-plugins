// router_state.go 实现子线程血缘等待、未认领事件短缓冲与配额快照更新缓存。
package host

import (
	"context"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
)

func (h *AppServerHost) clearSessionScopedStateLocked() {
	clear(h.unclaimedBuffers)
	h.unclaimedOrder = nil
	clear(h.childToRoot)
	clear(h.loadedThreads)
	for tid, bucket := range h.lineageWaiters {
		for _, ch := range bucket {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
		delete(h.lineageWaiters, tid)
	}
	for tid, bucket := range h.threadClosedWaiters {
		for _, ch := range bucket {
			select {
			case ch <- false:
			default:
			}
		}
		delete(h.threadClosedWaiters, tid)
	}
}

func (h *AppServerHost) captureRateLimitsPayload(payload map[string]any, mergeWithExisting bool) {
	if payload == nil {
		return
	}
	target, _ := payload["rateLimits"].(map[string]any)
	if target == nil {
		target, _ = payload["rate_limits"].(map[string]any)
	}
	if target == nil {
		byID, _ := payload["rateLimitsByLimitId"].(map[string]any)
		if byID == nil {
			byID, _ = payload["rate_limits_by_limit_id"].(map[string]any)
		}
		for _, v := range byID {
			if m, ok := v.(map[string]any); ok && m != nil {
				target = m
				break
			}
		}
	}
	if target == nil {
		target = payload
	}
	normalized := protocol.NormalizeAccountRateLimitSnapshot(target)
	h.mu.Lock()
	if mergeWithExisting && h.latestRateLimits != nil {
		h.latestRateLimits = mergeRateLimitSnapshots(h.latestRateLimits, normalized)
	} else {
		h.latestRateLimits = normalized
	}
	snap := h.latestRateLimits.Clone()
	cb := h.onRateLimitsUpdate
	h.mu.Unlock()

	if cb != nil {
		cb(snap)
	}
}

func (h *AppServerHost) registerChildLineageLocked(childID, parentID string) {
	if childID == "" || parentID == "" || childID == parentID {
		return
	}
	rootID := h.resolveRootThreadIDLocked(parentID)
	if rootID == childID {
		return
	}
	h.childToRoot[childID] = rootID
	h.deleteUnclaimedBufferLocked(childID)
	h.notifyLineageWaitersLocked(childID, rootID)
}

func (h *AppServerHost) notifyLineageWaitersLocked(changedID, resolvedRoot string) {
	if len(h.lineageWaiters) == 0 {
		return
	}
	targetRoot := resolvedRoot
	if targetRoot == "" {
		targetRoot = h.resolveRootThreadIDLocked(changedID)
	}
	for waitingID, bucket := range h.lineageWaiters {
		waitingRoot := h.resolveRootThreadIDLocked(waitingID)
		if (waitingID == changedID || waitingRoot == targetRoot) && h.subscriptions[waitingRoot] != nil {
			for _, ch := range bucket {
				select {
				case ch <- struct{}{}:
				default:
				}
			}
		}
	}
}

func (h *AppServerHost) waitForThreadRoute(ctx context.Context, threadID string, timeout time.Duration) {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	h.nextWaiterID++
	id := h.nextWaiterID
	bucket := h.lineageWaiters[threadID]
	if bucket == nil {
		bucket = make(map[uint64]chan struct{})
		h.lineageWaiters[threadID] = bucket
	}
	bucket[id] = ch
	h.mu.Unlock()

	defer func() {
		h.mu.Lock()
		if b := h.lineageWaiters[threadID]; b != nil {
			delete(b, id)
			if len(b) == 0 {
				delete(h.lineageWaiters, threadID)
			}
		}
		h.mu.Unlock()
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C:
	case <-ctx.Done():
	}
}

func (h *AppServerHost) notifyThreadClosedLocked(threadID string) {
	bucket := h.threadClosedWaiters[threadID]
	if bucket == nil {
		return
	}
	delete(h.threadClosedWaiters, threadID)
	for _, ch := range bucket {
		select {
		case ch <- true:
		default:
		}
	}
}

func (h *AppServerHost) resolveRootThreadIDLocked(threadID string) string {
	cur := threadID
	visited := make(map[string]bool)
	for {
		parent := h.childToRoot[cur]
		if parent == "" || visited[parent] {
			return cur
		}
		visited[cur] = true
		cur = parent
	}
}

func (h *AppServerHost) deliverOrBufferNotification(threadID, method string, params map[string]any) {
	h.mu.Lock()
	sub := h.subscriptions[threadID]
	if sub == nil {
		h.pushUnclaimedEventLocked(threadID, bufferedThreadEvent{
			method:    method,
			params:    params,
			timestamp: time.Now(),
		})
		h.mu.Unlock()
		return
	}
	h.mu.Unlock()

	if sub.handlers.OnNotification != nil {
		sub.deliverMu.Lock()
		sub.handlers.OnNotification(method, params)
		sub.deliverMu.Unlock()
	}
}

func (h *AppServerHost) deliverIfSingleSubscription(method string, params map[string]any) {
	h.mu.Lock()
	if len(h.subscriptions) != 1 {
		h.mu.Unlock()
		return
	}
	var sole *threadSubscription
	for _, sub := range h.subscriptions {
		sole = sub
	}
	h.mu.Unlock()
	if sole != nil && sole.handlers.OnNotification != nil {
		sole.deliverMu.Lock()
		sole.handlers.OnNotification(method, params)
		sole.deliverMu.Unlock()
	}
}

func (h *AppServerHost) broadcastTransportError(err error) {
	h.mu.Lock()
	subs := make([]*threadSubscription, 0, len(h.subscriptions))
	for _, sub := range h.subscriptions {
		subs = append(subs, sub)
	}
	h.mu.Unlock()
	for _, sub := range subs {
		if sub.handlers.OnTransportError != nil {
			sub.handlers.OnTransportError(err)
		}
	}
}

func (h *AppServerHost) pushUnclaimedEventLocked(threadID string, item bufferedThreadEvent) {
	h.pruneExpiredBuffersLocked(item.timestamp)
	q, exists := h.unclaimedBuffers[threadID]
	if !exists {
		if len(h.unclaimedBuffers) >= maxBufferedThreads && len(h.unclaimedOrder) > 0 {
			oldest := h.unclaimedOrder[0]
			h.unclaimedOrder = h.unclaimedOrder[1:]
			delete(h.unclaimedBuffers, oldest)
		}
		h.unclaimedOrder = append(h.unclaimedOrder, threadID)
	}
	q = append(q, item)
	if len(q) > unclaimedBufferLimit {
		q = q[len(q)-unclaimedBufferLimit:]
	}
	h.unclaimedBuffers[threadID] = q
}

func (h *AppServerHost) pruneExpiredBuffersLocked(now time.Time) {
	cutoff := now.Add(-unclaimedBufferTTL)
	for tid, q := range h.unclaimedBuffers {
		idx := 0
		for idx < len(q) && q[idx].timestamp.Before(cutoff) {
			idx++
		}
		if idx == len(q) {
			h.deleteUnclaimedBufferLocked(tid)
		} else if idx > 0 {
			h.unclaimedBuffers[tid] = q[idx:]
		}
	}
}

func (h *AppServerHost) deleteUnclaimedBufferLocked(threadID string) {
	delete(h.unclaimedBuffers, threadID)
	for i, tid := range h.unclaimedOrder {
		if tid == threadID {
			h.unclaimedOrder = append(h.unclaimedOrder[:i], h.unclaimedOrder[i+1:]...)
			break
		}
	}
}

func (h *AppServerHost) takeUnclaimedBufferLocked(threadID string) []bufferedThreadEvent {
	q := h.unclaimedBuffers[threadID]
	if len(q) == 0 {
		return nil
	}
	h.deleteUnclaimedBufferLocked(threadID)
	return q
}

func (h *AppServerHost) replayBuffered(_ string, sub *threadSubscription, items []bufferedThreadEvent) {
	if len(items) == 0 {
		return
	}
	cutoff := time.Now().Add(-unclaimedBufferTTL)
	for _, item := range items {
		if item.timestamp.Before(cutoff) {
			continue
		}
		if item.oversized {
			if sub.handlers.OnOversizedNotification != nil {
				sub.handlers.OnOversizedNotification(item.event)
			}
		} else if sub.handlers.OnNotification != nil {
			sub.handlers.OnNotification(item.method, item.params)
		}
	}
}
