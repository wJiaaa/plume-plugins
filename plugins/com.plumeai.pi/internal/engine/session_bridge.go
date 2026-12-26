// session_bridge.go 承载回合级强制桥接同步 ACK 状态机、回合收尾状态刷新与单回合串行事件队列。
package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/bridge"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/host"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/protocol"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/translator"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

type bridgeAckHub struct {
	mu      sync.Mutex
	waiters map[string]chan bridge.Ack
}

func newBridgeAckHub() *bridgeAckHub {
	return &bridgeAckHub{waiters: make(map[string]chan bridge.Ack)}
}

func (h *bridgeAckHub) Register(reqID string) chan bridge.Ack {
	ch := make(chan bridge.Ack, 1)
	h.mu.Lock()
	h.waiters[reqID] = ch
	h.mu.Unlock()
	return ch
}

func (h *bridgeAckHub) Unregister(reqID string) {
	h.mu.Lock()
	delete(h.waiters, reqID)
	h.mu.Unlock()
}

func (h *bridgeAckHub) Deliver(ack bridge.Ack) {
	h.mu.Lock()
	ch := h.waiters[ack.ReqID]
	if ch != nil {
		delete(h.waiters, ack.ReqID)
	}
	h.mu.Unlock()
	if ch != nil {
		ch <- ack
	}
}

// syncBridgeForTurn 强制在用户 Prompt 发出前完成 `/__plume_sync` 策略同步并校验桥接 ACK：
// 未加载桥接、编码/发送失败、ACK 返回 !ok、底层退出、超时或取消均立即返回错误阻断本轮回合，绝不跳过或降级执行。
func (c *SessionCoordinator) syncBridgeForTurn(
	ctx context.Context,
	sp *host.SessionProcess,
	run TurnRun,
	req pluginapi.EngineTurnRequest,
	cwd string,
	updateSystemPrompt bool,
	nativeSystemPrompt string,
	ackHub *bridgeAckHub,
) error {
	if sp == nil || !sp.BridgeLoaded || sp.Client == nil {
		return errors.New("pi bridge extension is not loaded; refusing unprotected turn")
	}

	syncReqID := fmt.Sprintf("sync-%d", c.bridgeSeq.Add(1))
	ackCh := ackHub.Register(syncReqID)
	defer ackHub.Unregister(syncReqID)

	syncCmd, encErr := bridge.EncodeSyncCommand(bridge.SyncPayload{
		ReqID:              syncReqID,
		ReadOnly:           req.ReadOnly,
		PermissionMode:     req.PermissionMode,
		CWD:                cwd,
		UpdateSystemPrompt: updateSystemPrompt,
		SystemPromptAppend: nativeSystemPrompt,
		MCPServers:         req.MCPServers,
	})
	if encErr != nil {
		return fmt.Errorf("encode pi bridge sync command: %w", encErr)
	}

	if _, serr := sp.Client.Prompt(ctx, syncCmd, nil, "", bridgeSyncTimeout); serr != nil {
		return fmt.Errorf("send pi bridge sync command: %w", serr)
	}

	timer := time.NewTimer(bridgeSyncTimeout)
	defer timer.Stop()

	select {
	case ack := <-ackCh:
		for _, w := range ack.Warnings {
			_ = run.Emit(ctx, pluginapi.EngineTurnEvent{Kind: "warning", Text: w})
		}
		if !ack.OK {
			msg := strings.TrimSpace(ack.Error)
			if msg == "" {
				msg = "bridge sync rejected"
			}
			return fmt.Errorf("pi bridge sync ack failed: %s", msg)
		}
		return nil
	case <-sp.Client.Closed():
		if cerr := sp.Client.CloseErr(); cerr != nil {
			return fmt.Errorf("pi process closed before bridge sync ack: %w", cerr)
		}
		return errors.New("pi process closed before bridge sync ack")
	case <-timer.C:
		return fmt.Errorf("timed out waiting for pi bridge sync ack after %s", bridgeSyncTimeout)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *SessionCoordinator) refreshPostTurnState(
	ctx context.Context,
	sessionID, cwd, modelID, thinking string,
	briefingDelivered bool,
	systemPromptHash string,
	store enginekit.SessionKV,
	client *protocol.Client,
	trans *translator.Translator,
	transMu *sync.Mutex,
) {
	qctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), postTurnQueryTimeout)
	defer cancel()

	prev, _, _ := c.bindings.Load(qctx, sessionID, store)
	next := prev
	next.CWD = cwd
	if modelID != "" {
		next.ModelID = modelID
	}
	if thinking != "" {
		next.ThinkingLevel = thinking
	}
	next.BriefingDelivered = briefingDelivered || prev.BriefingDelivered
	next.SystemPromptHash = systemPromptHash
	next.UpdatedAtMs = time.Now().UnixMilli()

	if st, err := client.GetState(qctx, postTurnQueryTimeout); err == nil {
		if strings.TrimSpace(st.SessionID) != "" {
			next.PiSessionID = strings.TrimSpace(st.SessionID)
		}
		if strings.TrimSpace(st.SessionFile) != "" {
			next.SessionFile = strings.TrimSpace(st.SessionFile)
		}
		if st.Model != nil {
			if encoded := EncodeModelID(st.Model.Provider, st.Model.ID); encoded != "" {
				next.ModelID = encoded
			}
		}
		if strings.TrimSpace(st.ThinkingLevel) != "" {
			next.ThinkingLevel = strings.TrimSpace(st.ThinkingLevel)
		}
	}
	if stats, err := client.GetSessionStats(qctx, postTurnQueryTimeout); err == nil && stats.ContextUsage != nil && stats.ContextUsage.Tokens != nil {
		transMu.Lock()
		_ = trans.EmitContextUsage(*stats.ContextUsage.Tokens, stats.ContextUsage.ContextWindow)
		transMu.Unlock()
	}
	if forkMsgs, err := client.GetForkMessages(qctx, postTurnQueryTimeout); err == nil && len(forkMsgs) > 0 {
		ids := make([]string, 0, len(forkMsgs))
		for _, m := range forkMsgs {
			if id := strings.TrimSpace(m.EntryID); id != "" {
				ids = append(ids, id)
			}
		}
		next.TurnEntryIDs = ids
	}
	_ = c.bindings.Save(qctx, sessionID, store, next)
}

func (c *SessionCoordinator) lastSystemPromptFor(sessionID string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastSysPromptBySid[strings.TrimSpace(sessionID)]
}

func (c *SessionCoordinator) rememberSystemPrompt(sessionID, prompt string) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return
	}
	c.mu.Lock()
	if c.lastSysPromptBySid == nil {
		c.lastSysPromptBySid = make(map[string]string)
	}
	if strings.TrimSpace(prompt) == "" {
		delete(c.lastSysPromptBySid, sid)
	} else {
		c.lastSysPromptBySid[sid] = prompt
	}
	c.mu.Unlock()
}

func (c *SessionCoordinator) clearSystemPrompt(sessionID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		clear(c.lastSysPromptBySid)
		return
	}
	delete(c.lastSysPromptBySid, sid)
}

// serialQueue 保证单回合内所有异步事件严格按到达顺序串行翻译与发射，且绝不阻塞 stdout 读协程。
type serialQueue struct {
	mu     sync.Mutex
	cond   *sync.Cond
	tasks  []func()
	closed bool
	done   chan struct{}
}

func newSerialQueue() *serialQueue {
	q := &serialQueue{done: make(chan struct{})}
	q.cond = sync.NewCond(&q.mu)
	go q.loop()
	return q
}

func (q *serialQueue) Enqueue(fn func()) {
	if fn == nil {
		return
	}
	q.mu.Lock()
	if !q.closed {
		q.tasks = append(q.tasks, fn)
		q.cond.Signal()
	}
	q.mu.Unlock()
}

func (q *serialQueue) Drain() {
	q.mu.Lock()
	if !q.closed {
		q.closed = true
		q.cond.Broadcast()
	}
	q.mu.Unlock()
	<-q.done
}

func (q *serialQueue) loop() {
	defer close(q.done)
	for {
		q.mu.Lock()
		for len(q.tasks) == 0 && !q.closed {
			q.cond.Wait()
		}
		if len(q.tasks) == 0 && q.closed {
			q.mu.Unlock()
			return
		}
		fn := q.tasks[0]
		q.tasks[0] = nil
		q.tasks = q.tasks[1:]
		if len(q.tasks) == 0 {
			q.tasks = nil
		}
		q.mu.Unlock()
		fn()
	}
}
