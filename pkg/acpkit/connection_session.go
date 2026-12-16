// connection_session.go 实现 ACP 连接的会话生命周期 RPC、按代际隔离的 TurnTracker 回合驱动、
// session/prompt 写帧后置 cancel 屏障、session_busy 短退避重试、自定义压缩 RPC 与异步配置/模式状态同步。
package acpkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"
)

// NotifyClosed 由连接池在传输层关闭时调用，推进状态机至 closed、唤醒全部在途 TurnTracker 并释放 MCP 桥连接。
func (c *Connection) NotifyClosed(info CloseInfo) {
	c.mu.Lock()
	c.state = ConnStateClosed
	fn := c.handlers.OnClose
	turns := make([]*TurnTracker, 0, len(c.activeTurns))
	for _, tr := range c.activeTurns {
		turns = append(turns, tr)
	}
	clear(c.activeTurns)
	clear(c.awaitingStaleIdle)
	clear(c.staleDropSessions)
	clear(c.sessionConfigs)
	clear(c.sessionModes)
	c.mu.Unlock()

	for _, tr := range turns {
		tr.OnDisconnect(info.Err)
	}
	if c.mcpBridge != nil {
		c.mcpBridge.Close()
	}
	if fn != nil {
		fn(info)
	}
}

// Dispose 主动关闭协议连接、释放 MCP-over-ACP 路由器与在途 TurnTracker 并关闭底层 JSON-RPC 传输。
func (c *Connection) Dispose(reason string, err error) {
	c.mu.Lock()
	c.state = ConnStateClosed
	turns := make([]*TurnTracker, 0, len(c.activeTurns))
	for _, tr := range c.activeTurns {
		turns = append(turns, tr)
	}
	clear(c.activeTurns)
	clear(c.awaitingStaleIdle)
	clear(c.staleDropSessions)
	clear(c.sessionConfigs)
	clear(c.sessionModes)
	c.mu.Unlock()

	for _, tr := range turns {
		tr.OnDisconnect(err)
	}
	if c.mcpBridge != nil {
		c.mcpBridge.Close()
	}
	c.rpc.Dispose(reason, err)
}

func (c *Connection) callSessionResult(ctx context.Context, method string, params any, timeout time.Duration) (SessionNewResult, error) {
	raw, err := c.rpc.Request(ctx, method, params, timeout)
	if err != nil {
		return SessionNewResult{}, err
	}
	return DecodeSessionResult(raw)
}

// CallMethod 允许经审核方言或扩展调用自定义 ACP JSON-RPC 方法（如 Kiro 的 _kiro/session/compact）。
func (c *Connection) CallMethod(ctx context.Context, method string, params any, timeout time.Duration) (json.RawMessage, error) {
	m := strings.TrimSpace(method)
	if m == "" {
		return nil, &RPCError{Code: JSONRPCInvalidParams, Message: "acpkit: custom RPC method must be non-empty"}
	}
	return c.rpc.Request(ctx, m, params, timeout)
}

// SessionCompact 按方言 CompactionDialect 宣告的专属压缩 RPC（如 Kiro 的 _kiro/session/compact）发起会话压缩。
func (c *Connection) SessionCompact(ctx context.Context, sessionID string, extraParams map[string]any, timeout time.Duration) (json.RawMessage, error) {
	cd, ok := c.dialect.(CompactionDialect)
	if !ok || cd == nil {
		return nil, &RPCError{Code: JSONRPCMethodNotFound, Message: fmt.Sprintf("acpkit: dialect %q does not define a custom compact RPC", c.dialect.Name())}
	}
	method := strings.TrimSpace(cd.CompactMethod())
	if method == "" {
		return nil, &RPCError{Code: JSONRPCMethodNotFound, Message: fmt.Sprintf("acpkit: dialect %q does not define a custom compact RPC", c.dialect.Name())}
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return nil, errors.New("acpkit: session compact requires sessionId")
	}
	payload := make(map[string]any, len(extraParams)+1)
	maps.Copy(payload, extraParams)
	payload["sessionId"] = sid
	return c.rpc.Request(ctx, method, payload, timeout)
}

// SessionNew 创建新的远端 ACP 会话。
func (c *Connection) SessionNew(ctx context.Context, params SessionNewParams, timeout time.Duration) (SessionNewResult, error) {
	body, err := EncodeSessionNewRequest(c.Codec(), c.agentCapabilities(), params)
	if err != nil {
		return SessionNewResult{}, err
	}
	return c.callSessionResult(ctx, "session/new", body, timeout)
}

// SessionResume 恢复已有远端 ACP 会话（支持 v2 replayFrom 与 additionalDirectories）。
func (c *Connection) SessionResume(ctx context.Context, params SessionResumeParams, timeout time.Duration) (SessionNewResult, error) {
	body, err := EncodeSessionResumeRequest(c.Codec(), c.agentCapabilities(), "session/resume", params)
	if err != nil {
		return SessionNewResult{}, err
	}
	return c.callSessionResult(ctx, "session/resume", body, timeout)
}

// SessionLoad 加载已有远端 ACP 会话历史（v1 能力驱动回退路径）。
func (c *Connection) SessionLoad(ctx context.Context, params SessionResumeParams, timeout time.Duration) (SessionNewResult, error) {
	body, err := EncodeSessionResumeRequest(c.Codec(), c.agentCapabilities(), "session/load", params)
	if err != nil {
		return SessionNewResult{}, err
	}
	return c.callSessionResult(ctx, "session/load", body, timeout)
}

// SessionFork 从指定远端会话分叉新会话。
func (c *Connection) SessionFork(ctx context.Context, params SessionForkRequest, timeout time.Duration) (SessionNewResult, error) {
	body, err := EncodeSessionForkRequest(c.Codec(), c.agentCapabilities(), params)
	if err != nil {
		return SessionNewResult{}, err
	}
	return c.callSessionResult(ctx, "session/fork", body, timeout)
}

// SessionList 按协商能力枚举远端持久会话列表。
func (c *Connection) SessionList(ctx context.Context, params SessionListParams, timeout time.Duration) (SessionListResult, error) {
	raw, err := c.rpc.Request(ctx, "session/list", EncodeSessionListRequest(params), timeout)
	if err != nil {
		return SessionListResult{}, err
	}
	return DecodeSessionListResponse(raw)
}

// SessionClose 前置校验 session/close 能力后关闭远端会话，并联动清理连接与池内该会话状态。
func (c *Connection) SessionClose(ctx context.Context, sessionID string, timeout time.Duration) error {
	if !c.SupportsSessionClose() {
		return &RPCError{Code: JSONRPCMethodNotFound, Message: "acpkit: agent does not advertise session/close capability"}
	}
	body, err := EncodeSessionCloseRequest(sessionID, nil)
	if err != nil {
		return err
	}
	if _, err := c.rpc.Request(ctx, "session/close", body, timeout); err != nil {
		return err
	}
	c.cleanupSessionState(strings.TrimSpace(sessionID))
	return nil
}

// SessionDelete 前置校验 session/delete 能力后删除远端会话，并联动清理连接与池内该会话状态。
func (c *Connection) SessionDelete(ctx context.Context, sessionID string, timeout time.Duration) error {
	if !c.SupportsSessionDelete() {
		return &RPCError{Code: JSONRPCMethodNotFound, Message: "acpkit: agent does not advertise session/delete capability"}
	}
	body, err := EncodeSessionDeleteRequest(sessionID, nil)
	if err != nil {
		return err
	}
	if _, err := c.rpc.Request(ctx, "session/delete", body, timeout); err != nil {
		return err
	}
	c.cleanupSessionState(strings.TrimSpace(sessionID))
	return nil
}

func (c *Connection) cleanupSessionState(sid string) {
	if sid == "" {
		return
	}
	c.mu.Lock()
	tr := c.activeTurns[sid]
	delete(c.activeTurns, sid)
	delete(c.awaitingStaleIdle, sid)
	delete(c.staleDropSessions, sid)
	delete(c.sessionConfigs, sid)
	delete(c.sessionModes, sid)
	hook := c.onSessionCleanup
	c.mu.Unlock()

	if tr != nil {
		tr.MarkCancelling()
	}
	if hook != nil {
		hook(sid)
	}
}

// SessionSetMode 设置远端会话模式（兼容 v1 session/set_mode）；若方言实现 ModePolicyDialect.ForbidsSetMode 则拒绝下发。
func (c *Connection) SessionSetMode(ctx context.Context, sessionID, modeID string, timeout time.Duration) error {
	if mp, ok := c.dialect.(ModePolicyDialect); ok && mp != nil && mp.ForbidsSetMode() {
		return fmt.Errorf("acpkit: dialect %q forbids session/set_mode", c.dialect.Name())
	}
	_, err := c.rpc.Request(ctx, "session/set_mode", map[string]any{
		"sessionId": strings.TrimSpace(sessionID),
		"modeId":    strings.TrimSpace(modeID),
	}, timeout)
	return err
}

// SessionSetConfigOption 经 WireCodec 设置单个会话配置项（同时支持 select/id 与 boolean）并返回最新配置快照。
func (c *Connection) SessionSetConfigOption(ctx context.Context, sessionID string, opt ConfigOptionSetValue, timeout time.Duration) ([]ConfigOption, error) {
	body, err := EncodeSetConfigOptionRequest(c.Codec(), sessionID, opt)
	if err != nil {
		return nil, err
	}
	raw, err := c.rpc.Request(ctx, "session/set_config_option", body, timeout)
	if err != nil {
		return nil, err
	}
	return DecodeSetConfigOptionResponse(raw)
}

// SessionSetModel 仅在方言未通过 ModelPolicyDialect 禁用且显式允许 SupportsLegacySetModel 时调用旧版 session/set_model。
func (c *Connection) SessionSetModel(ctx context.Context, sessionID, modelID string, timeout time.Duration) error {
	if mp, ok := c.dialect.(ModelPolicyDialect); ok && mp != nil && mp.ForbidsSetModel() {
		return fmt.Errorf("acpkit: dialect %q forbids legacy session/set_model", c.dialect.Name())
	}
	if !c.dialect.SupportsLegacySetModel(c.InitResult()) {
		return fmt.Errorf("acpkit: dialect %q does not permit legacy session/set_model", c.dialect.Name())
	}
	_, err := c.rpc.Request(ctx, "session/set_model", map[string]any{
		"sessionId": strings.TrimSpace(sessionID),
		"modelId":   strings.TrimSpace(modelID),
	}, timeout)
	return err
}

// SessionPrompt 向远端会话发起单次 session/prompt RPC 并按当前协议版本解码响应（v1 为终态，v2 为 ACK）。
func (c *Connection) SessionPrompt(
	ctx context.Context,
	sessionID string,
	prompt []ContentBlock,
	meta map[string]any,
	timeout time.Duration,
) (PromptResult, error) {
	return c.sessionPromptWithWriteHooks(ctx, sessionID, prompt, meta, timeout, nil, nil)
}

func (c *Connection) sessionPromptWithWriteHooks(
	ctx context.Context,
	sessionID string,
	prompt []ContentBlock,
	meta map[string]any,
	timeout time.Duration,
	beforeWrite func(),
	onWritten func(error),
) (PromptResult, error) {
	body, err := EncodePromptRequest(sessionID, prompt, meta)
	if err != nil {
		if onWritten != nil {
			onWritten(err)
		}
		return PromptResult{}, err
	}
	raw, err := c.rpc.requestWithWriteHooks(ctx, "session/prompt", body, timeout, beforeWrite, onWritten)
	if err != nil {
		return PromptResult{}, err
	}
	return DecodePromptResponse(c.Codec(), raw)
}

// AttachTurnTracker 在发送 session/prompt 之前挂载按实例/代际隔离的单回合终态状态机，
// 防止前序取消回合的晚到 state_update(idle) 误杀连发的新消息。
func (c *Connection) AttachTurnTracker(sessionID string) (*TurnTracker, func()) {
	sid := strings.TrimSpace(sessionID)
	tracker := NewTurnTracker(c.NegotiatedV2())
	c.mu.Lock()
	if c.state == ConnStateClosed || c.rpc.IsClosed() {
		c.mu.Unlock()
		tracker.OnDisconnect(ErrTurnDisconnected)
		return tracker, func() {}
	}
	c.turnGen++
	tracker.SetGen(c.turnGen)
	if prev := c.activeTurns[sid]; prev != nil && prev.IsCancelling() && !prev.Done() {
		tracker.MarkAwaitingPriorIdle()
	} else if c.awaitingStaleIdle[sid] {
		tracker.MarkAwaitingPriorIdle()
		delete(c.awaitingStaleIdle, sid)
	}
	delete(c.staleDropSessions, sid)
	c.activeTurns[sid] = tracker
	c.mu.Unlock()

	var once sync.Once
	return tracker, func() {
		once.Do(func() {
			c.mu.Lock()
			if c.activeTurns[sid] == tracker {
				delete(c.activeTurns, sid)
				if tracker.IsCancelling() && !tracker.Done() {
					// 回合取消后宽限期仍未收敛：标记待吸收 1 条晚到 idle 并丢弃回合外残余内容增量。
					c.awaitingStaleIdle[sid] = true
					c.staleDropSessions[sid] = true
				}
			}
			c.mu.Unlock()
		})
	}
}

// RunPromptTurn 使用统一 TurnTracker 驱动整轮 session/prompt：
// 1. 发帧前先置 promptPending，写帧完成后才允许发送 session/cancel，杜绝 cancel 抢跑；
// 2. 取消时立刻 MarkCancelling 解除挂起审批/提问阻塞并拒收新弹窗；
// 3. 遇瞬态 session_busy 自动执行 1-2 次短退避重试。
func (c *Connection) RunPromptTurn(
	ctx context.Context,
	sessionID string,
	prompt []ContentBlock,
	meta map[string]any,
	rpcTimeout time.Duration,
) (PromptResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return PromptResult{}, err
	}
	for attempt := 0; ; attempt++ {
		res, err, cancelled := c.runPromptTurnOnce(ctx, sessionID, prompt, meta, rpcTimeout)
		if err == nil || cancelled || ctx.Err() != nil || c.IsClosed() {
			return res, err
		}
		if attempt >= sessionBusyMaxRetries || !IsSessionBusyError(err) {
			return res, err
		}
		if !waitBackoffContext(ctx, sessionBusyRetryDelays[attempt]) {
			return PromptResult{}, ctx.Err()
		}
	}
}

func (c *Connection) runPromptTurnOnce(
	ctx context.Context,
	sessionID string,
	prompt []ContentBlock,
	meta map[string]any,
	rpcTimeout time.Duration,
) (PromptResult, error, bool) {
	tracker, detach := c.AttachTurnTracker(sessionID)
	defer detach()
	tracker.SetPromptPending()

	promptWritten := make(chan error, 1)
	promptCtx, promptCancel := context.WithCancel(context.Background())
	defer promptCancel()
	go func() {
		// 两道屏障解耦：写前钩子在字节进入 stdin 前立即解除 promptPending，防极速对端回发 idle 被丢弃；
		// 写后回调在整帧写入完成后才通知 promptWritten，保证 session/cancel 绝不抢跑于 session/prompt。
		res, err := c.sessionPromptWithWriteHooks(
			promptCtx, sessionID, prompt, meta, rpcTimeout,
			tracker.MarkPromptWritten,
			func(werr error) {
				promptWritten <- werr
			},
		)
		tracker.OnPromptResponse(res, err)
	}()

	res, err := tracker.Wait(ctx)
	if err == nil {
		return res, nil, false
	}
	if ctx.Err() != nil {
		// 立即进入 cancelling 阶段取消回合交互 ctx，解除任何挂起弹窗并拒绝新弹窗。
		tracker.MarkCancelling()
		writeErr := waitPromptWritten(promptWritten, currentCancelWriteTimeout())
		if writeErr != nil {
			if c.WriteState().InFlight {
				// session/prompt 帧卡死在 stdin 写入时立即销毁传输，唤醒阻塞写协程并通知外层取消路径。
				c.Dispose(CloseReasonPromptWriteTimeout, writeErr)
			}
			return PromptResult{}, ctx.Err(), true
		}
		if !tracker.Done() {
			if tracker.MarkCancelSent() {
				cancelCtx, cancel := context.WithTimeout(context.Background(), currentCancelWriteTimeout())
				cancelErr := c.SessionCancel(cancelCtx, sessionID)
				cancel()
				if cancelErr != nil && !tracker.Done() {
					if errors.Is(cancelErr, context.DeadlineExceeded) || c.WriteState().InFlight {
						c.Dispose(CloseReasonCancelWriteTimeout, cancelErr)
						return PromptResult{}, ctx.Err(), true
					}
				}
			}
			graceCtx, graceCancel := context.WithTimeout(context.Background(), CancelGraceDuration)
			graceRes, graceErr := tracker.Wait(graceCtx)
			graceCancel()
			if graceErr == nil {
				return graceRes, nil, true
			}
		}
		return PromptResult{}, ctx.Err(), true
	}
	// 因为读循环的断连回调可能早于 writeAllBytes 返回写错，所以这里短暂等待 promptWritten 确认帧是否未完整写出。
	if !IsRequestWriteError(err) {
		timer := time.NewTimer(200 * time.Millisecond)
		select {
		case werr := <-promptWritten:
			timer.Stop()
			if werr != nil {
				err = wrapRequestWriteErr("session/prompt", err)
			}
		case <-timer.C:
		}
	}
	return res, err, false
}

func waitPromptWritten(ch <-chan error, limit time.Duration) error {
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case err := <-ch:
		return err
	case <-timer.C:
		return errors.New("acpkit: timed out waiting for session/prompt frame write")
	}
}

func waitBackoffContext(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// CancelOutcomeKind 精确区分两阶段回合取消的终态结果。
type CancelOutcomeKind string

const (
	// CancelOutcomeConverged 表示 session/cancel 已送达且回合在宽限期内收敛。
	CancelOutcomeConverged CancelOutcomeKind = "converged"
	// CancelOutcomeWriteBlocked 表示写门闩或 stdin 写入超时，已主动销毁卡死连接。
	CancelOutcomeWriteBlocked CancelOutcomeKind = "write_blocked"
	// CancelOutcomeGraceTimeout 表示 session/cancel 已送达，但远端在宽限期内未收敛。
	CancelOutcomeGraceTimeout CancelOutcomeKind = "grace_timeout"
	// CancelOutcomeUnavailable 表示连接不存在或已提前关闭。
	CancelOutcomeUnavailable CancelOutcomeKind = "unavailable"
)

// CancelResult 描述两阶段取消（阶段 A 有界投递 + 阶段 B 收敛宽限）的诊断结果。
type CancelResult struct {
	Kind       CancelOutcomeKind
	WriteState WriteStateSnapshot
	Err        error
}

// Converged 报告回合是否已干净收敛（无需销毁共享连接）。
func (r CancelResult) Converged() bool { return r.Kind == CancelOutcomeConverged }

// SessionCancel 向远端会话发送单向取消通知。
func (c *Connection) SessionCancel(ctx context.Context, sessionID string) error {
	return c.rpc.Notify(ctx, "session/cancel", map[string]any{"sessionId": strings.TrimSpace(sessionID)})
}

func isWriteTimeoutCloseReason(reason string) bool {
	return reason == CloseReasonPromptWriteTimeout || reason == CloseReasonCancelWriteTimeout || reason == "stdin_write_timeout"
}

// CancelWithGrace 执行两阶段回合取消：
// 阶段 A：在 CancelWriteTimeout 内尝试发送 session/cancel；若写门闩或 stdin 阻塞超时，立刻销毁连接并返回 CancelOutcomeWriteBlocked（绝不等满 15s）；
// 阶段 B：确认 cancel 写出后，在 grace 宽限期内等待 turnDone 收敛，同时监听连接因写超时关闭。
func (c *Connection) CancelWithGrace(ctx context.Context, sessionID string, turnDone <-chan struct{}, grace time.Duration) CancelResult {
	if ctx == nil {
		ctx = context.Background()
	}
	if turnDone != nil {
		select {
		case <-turnDone:
			return CancelResult{Kind: CancelOutcomeConverged}
		default:
		}
	}
	if c == nil {
		return CancelResult{Kind: CancelOutcomeUnavailable}
	}
	tr := c.activeTurn(sessionID)
	if tr != nil {
		tr.MarkCancelling()
	}
	if grace <= 0 {
		grace = CancelGraceDuration
	}
	writeLimit := currentCancelWriteTimeout()
	if grace < writeLimit {
		writeLimit = grace
	}
	if c.IsClosed() {
		if info, ok := c.CloseInfo(); ok && isWriteTimeoutCloseReason(info.Reason) {
			return CancelResult{Kind: CancelOutcomeWriteBlocked, Err: info.Err}
		}
		return CancelResult{Kind: CancelOutcomeUnavailable}
	}

	// 阶段 A：单次有界发送 session/cancel（先等 prompt 进入写阶段避免抢跑，并防与 runPromptTurnOnce 重复发送）。
	if tr != nil {
		waitCtx, waitCancel := context.WithTimeout(ctx, writeLimit)
		waitErr := tr.WaitPromptWritten(waitCtx)
		waitCancel()
		if waitErr != nil {
			ws := c.WriteState()
			if ws.InFlight || errors.Is(waitErr, context.DeadlineExceeded) {
				c.Dispose(CloseReasonCancelWriteTimeout, waitErr)
				return CancelResult{Kind: CancelOutcomeWriteBlocked, WriteState: ws, Err: waitErr}
			}
		}
	}
	if tr == nil || tr.MarkCancelSent() {
		wsBefore := c.WriteState()
		cancelCtx, cancel := context.WithTimeout(ctx, writeLimit)
		cancelErr := c.SessionCancel(cancelCtx, sessionID)
		cancel()
		if cancelErr != nil {
			if turnDone != nil {
				select {
				case <-turnDone:
					return CancelResult{Kind: CancelOutcomeConverged}
				default:
				}
			}
			ws := c.WriteState()
			if !ws.InFlight {
				ws = wsBefore
			}
			if errors.Is(cancelErr, context.DeadlineExceeded) || ws.InFlight {
				c.Dispose(CloseReasonCancelWriteTimeout, cancelErr)
				return CancelResult{Kind: CancelOutcomeWriteBlocked, WriteState: ws, Err: cancelErr}
			}
			if info, ok := c.CloseInfo(); ok && isWriteTimeoutCloseReason(info.Reason) {
				return CancelResult{Kind: CancelOutcomeWriteBlocked, WriteState: ws, Err: info.Err}
			}
			return CancelResult{Kind: CancelOutcomeUnavailable, WriteState: ws, Err: cancelErr}
		}
	}

	if turnDone == nil {
		return CancelResult{Kind: CancelOutcomeConverged}
	}

	// 阶段 B：等待远端收敛；若底层传输因写超时提前销毁，立即按 CancelOutcomeWriteBlocked 退出。
	t := time.NewTimer(grace)
	defer t.Stop()
	select {
	case <-turnDone:
		return CancelResult{Kind: CancelOutcomeConverged}
	case <-c.Closed():
		if info, ok := c.CloseInfo(); ok && isWriteTimeoutCloseReason(info.Reason) {
			return CancelResult{Kind: CancelOutcomeWriteBlocked, Err: info.Err}
		}
		// 非写超时断连给极短窗口让 turnDone 完成状态机收尾。
		short := time.NewTimer(50 * time.Millisecond)
		defer short.Stop()
		select {
		case <-turnDone:
			return CancelResult{Kind: CancelOutcomeConverged}
		case <-short.C:
			return CancelResult{Kind: CancelOutcomeUnavailable}
		}
	case <-t.C:
		ws := c.WriteState()
		if ws.InFlight {
			c.Dispose(CloseReasonCancelWriteTimeout, context.DeadlineExceeded)
			return CancelResult{Kind: CancelOutcomeWriteBlocked, WriteState: ws, Err: context.DeadlineExceeded}
		}
		return CancelResult{Kind: CancelOutcomeGraceTimeout, WriteState: ws}
	case <-ctx.Done():
		select {
		case <-turnDone:
			return CancelResult{Kind: CancelOutcomeConverged}
		default:
			return CancelResult{Kind: CancelOutcomeGraceTimeout, WriteState: c.WriteState(), Err: ctx.Err()}
		}
	}
}

func (c *Connection) activeTurn(sessionID string) *TurnTracker {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return nil
	}
	c.mu.RLock()
	tr := c.activeTurns[sid]
	c.mu.RUnlock()
	return tr
}

// bindTurnContext 将入站权限/征询请求绑定到对应会话的当前回合取消上下文；
// 若当前回合已进入 cancelling 或已终结，返回 rejecting=true 以立即拒收新弹窗。
func (c *Connection) bindTurnContext(reqCtx context.Context, sessionID string) (context.Context, func(), bool) {
	if reqCtx == nil {
		reqCtx = context.Background()
	}
	tr := c.activeTurn(sessionID)
	if tr == nil {
		return reqCtx, func() {}, false
	}
	if tr.IsCancelling() || tr.Done() {
		return reqCtx, func() {}, true
	}
	derived, cancel := context.WithCancel(reqCtx)
	stopWatch := context.AfterFunc(tr.TurnContext(), cancel)
	if tr.IsCancelling() || tr.Done() {
		stopWatch()
		cancel()
		return reqCtx, func() {}, true
	}
	return derived, func() {
		stopWatch()
		cancel()
	}, false
}

func (c *Connection) observeSessionStateUpdate(sessionID string, upd StateUpdate) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return
	}
	c.mu.Lock()
	tr := c.activeTurns[sid]
	if tr == nil && upd.State == SessionStateIdle {
		delete(c.awaitingStaleIdle, sid)
		delete(c.staleDropSessions, sid)
	}
	c.mu.Unlock()
	if tr != nil {
		tr.ObserveStateUpdate(upd)
	}
}

func (c *Connection) shouldDropStaleTurnUpdate(sessionID string, update RawSessionUpdate) bool {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return false
	}
	c.mu.RLock()
	stale := c.staleDropSessions[sid]
	hasActive := c.activeTurns[sid] != nil
	c.mu.RUnlock()
	if !stale || hasActive {
		return false
	}
	return IsIdleFilteredUpdate(update)
}

func (c *Connection) observeSessionConfigAndModeNotification(sessionID string, update RawSessionUpdate) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" || len(update) == 0 {
		return
	}
	kind := strings.ToLower(strings.TrimSpace(firstStringMap(update, "sessionUpdate", "type")))
	switch kind {
	case "config_option_update", "config_options_update":
		rawOpts, ok := update["configOptions"]
		if !ok || rawOpts == nil {
			return
		}
		b, err := json.Marshal(rawOpts)
		if err != nil {
			return
		}
		opts, err := DecodeConfigOptions(b)
		if err != nil || len(opts) == 0 {
			return
		}
		c.mu.Lock()
		c.configSeq++
		prev := c.sessionConfigs[sid]
		c.sessionConfigs[sid] = sessionConfigSnapshot{
			seq:     c.configSeq,
			options: MergeConfigOptions(prev.options, opts),
		}
		c.mu.Unlock()
	case "current_mode_update":
		modeID := strings.TrimSpace(firstStringMap(update, "currentModeId", "modeId", "mode"))
		if modeID == "" {
			return
		}
		c.mu.Lock()
		c.configSeq++
		c.sessionModes[sid] = modeID
		prev := c.sessionConfigs[sid]
		c.sessionConfigs[sid] = sessionConfigSnapshot{
			seq:     c.configSeq,
			options: ApplyModeUpdateToConfigOptions(prev.options, modeID),
		}
		c.mu.Unlock()
	}
}

func (c *Connection) sessionConfigSeq(sessionID string) uint64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.sessionConfigs[strings.TrimSpace(sessionID)].seq
}

// MergeSessionConfigSnapshot 将连接上最新异步到达的 config_option_update 与 current_mode_update 合并进 base，
// 防止较旧 RPC 响应覆盖更新的服务端异步状态推送。
func (c *Connection) MergeSessionConfigSnapshot(sessionID string, base []ConfigOption) []ConfigOption {
	sid := strings.TrimSpace(sessionID)
	if c == nil || sid == "" {
		return append([]ConfigOption(nil), base...)
	}
	c.mu.RLock()
	snap := c.sessionConfigs[sid]
	modeID := c.sessionModes[sid]
	c.mu.RUnlock()

	merged := MergeConfigOptions(base, snap.options)
	if modeID != "" {
		merged = ApplyModeUpdateToConfigOptions(merged, modeID)
	}
	return merged
}

// LatestSessionModeID 返回连接最近收到的该会话 current_mode_update 模式 ID（未收到返回空串）。
func (c *Connection) LatestSessionModeID(sessionID string) string {
	if c == nil {
		return ""
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.sessionModes[strings.TrimSpace(sessionID)]
}
