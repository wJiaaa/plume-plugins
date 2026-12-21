// read_state.go 处理 thread/readState/changed 通知并在开启自动标已读时异步回报 thread/readState/update。
package host

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
)

const (
	readStateUpdateTimeout = 3 * time.Second
	readStateRetryDelay    = 250 * time.Millisecond
)

// SetAutoMarkRead 更新当前宿主池是否在收到回合未读通知时自动向 app-server 回报已读。
func (h *AppServerHost) SetAutoMarkRead(enabled bool) {
	h.mu.Lock()
	h.autoMarkRead = enabled
	h.mu.Unlock()
}

func (h *AppServerHost) handleThreadReadStateChanged(params map[string]any) {
	tid, revision, firstUnreadType, hasFirstUnread := parseThreadReadStateChanged(params)
	if tid == "" {
		return
	}
	if !hasFirstUnread {
		// 线程已被标为已读（含本次 ack 的服务端回显），清理该线程的已尝试版本记录。
		h.mu.Lock()
		delete(h.attemptedReadRev, tid)
		h.mu.Unlock()
		return
	}
	// 仅自动确认回合完成产生的未读（type="turn"）；用户在 Codex App 手动标未读会产生
	// type="threadStart"，此处绝不覆写用户的显式手动标记。
	if firstUnreadType != "turn" || revision == "" {
		return
	}

	h.mu.Lock()
	if !h.autoMarkRead || h.readStateUnsupported || !h.loadedThreads[tid] {
		h.mu.Unlock()
		return
	}
	sess := h.session
	if sess == nil || sess.isExited() || sess.client.IsClosed() {
		h.mu.Unlock()
		return
	}
	if h.attemptedReadRev[tid] == revision {
		h.mu.Unlock()
		return
	}
	h.attemptedReadRev[tid] = revision
	sctx := h.shutdownCtx
	h.mu.Unlock()

	go h.acknowledgeThreadRead(sctx, sess, tid, revision)
}

func (h *AppServerHost) acknowledgeThreadRead(sctx context.Context, sess *activeSession, threadID, expectedRevision string) {
	if sess == nil || sess.isExited() || sess.client.IsClosed() || sctx.Err() != nil {
		return
	}
	if h.pool != nil {
		if release, err := h.pool.AcquireLease(sharedServerPoolKey); err == nil {
			defer release()
		}
	}

	params := map[string]any{
		"threadId":         threadID,
		"expectedRevision": expectedRevision,
		"operation":        map[string]any{"type": "read"},
	}
	sendOnce := func() error {
		rctx, cancel := context.WithTimeout(sctx, readStateUpdateTimeout)
		defer cancel()
		_, err := sess.client.Request(rctx, protocol.MethodThreadReadStateUpdate, params, readStateUpdateTimeout)
		return err
	}

	err := sendOnce()
	// 对齐 codex-tui：仅对瞬时内部/过载错误重试一次，expectedRevision 保证不会误清期间新增的未读回合。
	if isTransientReadStateErr(err) {
		timer := time.NewTimer(readStateRetryDelay)
		select {
		case <-timer.C:
			if !sess.isExited() && !sess.client.IsClosed() && sctx.Err() == nil {
				err = sendOnce()
			}
		case <-sess.exitedCh:
			timer.Stop()
			return
		case <-sctx.Done():
			timer.Stop()
			return
		}
	}
	if err == nil {
		return
	}
	if isMethodNotFoundErr(err) {
		h.mu.Lock()
		if h.session == sess {
			h.readStateUnsupported = true
		}
		h.mu.Unlock()
		return
	}
	// -32600 覆盖 readStateConflict 与 thread read state unavailable，按协议契约不重试且静默忽略。
	if isInvalidRequestErr(err) || errors.Is(err, context.Canceled) || sctx.Err() != nil || sess.isExited() {
		return
	}
	if h.logger != nil {
		h.logger.Warn("Best-effort thread/readState/update failed", "threadId", threadID, "error", err.Error())
	}
}

func parseThreadReadStateChanged(params map[string]any) (threadID, revision, firstUnreadType string, hasFirstUnread bool) {
	if params == nil {
		return "", "", "", false
	}
	threadID = extractThreadIDFromParams(params)
	if threadID == "" {
		return "", "", "", false
	}
	rs, ok := params["readState"].(map[string]any)
	if !ok {
		rs, ok = params["read_state"].(map[string]any)
	}
	if !ok || rs == nil {
		return threadID, "", "", false
	}
	revision = strings.TrimSpace(nonEmptyString(rs["revision"]))

	rawUnread, exists := rs["firstUnread"]
	if !exists {
		rawUnread = rs["first_unread"]
	}
	if rawUnread == nil {
		return threadID, revision, "", false
	}
	hasFirstUnread = true
	if unreadMap, ok := rawUnread.(map[string]any); ok {
		firstUnreadType = strings.TrimSpace(nonEmptyString(unreadMap["type"]))
	}
	return threadID, revision, firstUnreadType, hasFirstUnread
}

func isInvalidRequestErr(err error) bool {
	var rpcErr *protocol.RPCError
	return errors.As(err, &rpcErr) && rpcErr.Code == protocol.CodeInvalidRequest
}

func isTransientReadStateErr(err error) bool {
	var rpcErr *protocol.RPCError
	return errors.As(err, &rpcErr) && (rpcErr.Code == protocol.CodeInternalError || rpcErr.Code == protocol.CodeOverloaded)
}
