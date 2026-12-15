// turn_state.go 实现统一的 ACP v1/v2 回合终态状态机（TurnTracker）与精简 5 类错误分类：
// v1 由 session/prompt 响应直接终结；v2 将 PromptResponse 视为 ACK，由 state_update
// （running <-> requires_action -> idle 携带 stopReason 与 usage）驱动终态，
// 完整处理早于 ACK 到达的完成通知、取消期宽限、重复 idle、断连与无关后台通知。
package acpkit

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
)

// ErrTurnDisconnected 表示回合执行期间底层 ACP 连接意外断开。
var ErrTurnDisconnected = errors.New("acpkit: connection closed before turn completed")

// ErrorCategory 精简分类 ACP 调用错误，仅保留实际驱动上层控制流的 5 类。
type ErrorCategory string

const (
	// ErrCatAuthRequired 表示对端要求先完成登录认证（如 JSON-RPC -32000）。
	ErrCatAuthRequired ErrorCategory = "auth_required"
	// ErrCatRetryable 表示瞬态错误（如超时、网络抖动、限流），可安全重试。
	ErrCatRetryable ErrorCategory = "retryable"
	// ErrCatCancelled 表示用户或上下文主动取消。
	ErrCatCancelled ErrorCategory = "cancelled"
	// ErrCatSessionInvalid 表示远端会话不存在或已损坏，需重建会话。
	ErrCatSessionInvalid ErrorCategory = "session_invalid"
	// ErrCatTerminal 表示不可恢复的协议或参数错误。
	ErrCatTerminal ErrorCategory = "terminal"
)

// TurnTracker 管理单次 session/prompt 回合的并发安全终态迁移。
// 调用方必须在发出 session/prompt RPC 之前创建并挂载监听，避免错过早于 ACK 到达的 state_update。
type TurnTracker struct {
	negotiatedV2 bool

	mu          sync.Mutex
	state       SessionRunState
	ackReceived bool
	sawActive   bool
	cancelling  bool
	pendingIdle *StateUpdate
	done        bool
	result      PromptResult
	err         error
	doneCh      chan struct{}
}

// NewTurnTracker 创建绑定到指定协议形态（v1 或 v2）的单回合终态状态机。
func NewTurnTracker(negotiatedV2 bool) *TurnTracker {
	return &TurnTracker{
		negotiatedV2: negotiatedV2,
		doneCh:       make(chan struct{}),
	}
}

// ObserveStateUpdate 消费单条入站 state_update 通知。
// 对已终结回合、重复 idle 与未进入活跃态的无关后台 idle 保持幂等安全。
func (t *TurnTracker) ObserveStateUpdate(upd StateUpdate) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done {
		return
	}
	if !t.negotiatedV2 {
		if upd.State != "" {
			t.state = upd.State
		}
		return
	}

	switch upd.State {
	case SessionStateRunning:
		t.state = SessionStateRunning
		t.sawActive = true
	case SessionStateRequiresAction:
		t.state = SessionStateRequiresAction
		t.sawActive = true
	case SessionStateIdle:
		cp := cloneStateUpdate(upd)
		if t.ackReceived {
			t.state = SessionStateIdle
			t.finishLocked(t.resultFromIdleLocked(cp), nil)
			return
		}
		// 早于 PromptResponse ACK 到达的 idle：
		// 若尚未暂存且此前已观察到 running/requires_action，或该 idle 明确携带 stopReason/usage，
		// 则视为极速回合先到通知并暂存（对后续重复 idle 保持幂等），待 ACK 到达立刻收尾；否则视为无关后台空闲通知忽略。
		if t.pendingIdle == nil && (t.sawActive || cp.StopReason != "" || cp.Usage != nil) {
			t.state = SessionStateIdle
			t.pendingIdle = &cp
		}
	}
}

// OnPromptResponse 注入 session/prompt RPC 的返回结果或错误。
// v1 在成功时直接以 res 终结；v2 仅将其视作 ACK（若已有暂存早到 idle 则立即终结），出错则两版本均立即失败终结。
func (t *TurnTracker) OnPromptResponse(res PromptResult, err error) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done {
		return
	}
	if err != nil {
		t.finishLocked(PromptResult{}, err)
		return
	}
	if !t.negotiatedV2 {
		t.state = SessionStateIdle
		if strings.TrimSpace(res.StopReason) == "" {
			if t.cancelling {
				res.StopReason = "cancelled"
			} else {
				res.StopReason = "end_turn"
			}
		}
		t.finishLocked(res, nil)
		return
	}

	t.ackReceived = true
	if t.pendingIdle != nil {
		idle := *t.pendingIdle
		t.pendingIdle = nil
		t.finishLocked(t.resultFromIdleLocked(idle), nil)
	}
}

// MarkCancelling 标记回合已进入取消宽限期；取消后收到的无 stopReason idle 将自动归一化为 "cancelled"。
func (t *TurnTracker) MarkCancelling() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.cancelling = true
	t.mu.Unlock()
}

// OnDisconnect 在传输断连或进程异常退出时强制终结等待中的回合，防止死等。
func (t *TurnTracker) OnDisconnect(err error) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done {
		return
	}
	if err == nil {
		err = ErrTurnDisconnected
	}
	t.finishLocked(PromptResult{}, err)
}

// Wait 阻塞等待回合进入终态或外部 ctx 超时/取消。
// 当仅 ctx 取消时不会提前关闭状态机，允许调用方发送 session/cancel 后继续以宽限上下文等待收尾。
func (t *TurnTracker) Wait(ctx context.Context) (PromptResult, error) {
	if t == nil {
		return PromptResult{}, errors.New("acpkit: nil TurnTracker")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-t.doneCh:
		t.mu.Lock()
		defer t.mu.Unlock()
		return t.result, t.err
	case <-ctx.Done():
		return PromptResult{}, ctx.Err()
	}
}

// State 返回当前观察到的会话运行状态。
func (t *TurnTracker) State() SessionRunState {
	if t == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.state
}

// Done 报告回合是否已到达最终状态。
func (t *TurnTracker) Done() bool {
	if t == nil {
		return true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.done
}

// AckReceived 报告 v2 模式下是否已收到 session/prompt 的 ACK 响应。
func (t *TurnTracker) AckReceived() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.ackReceived
}

func (t *TurnTracker) resultFromIdleLocked(idle StateUpdate) PromptResult {
	reason := strings.TrimSpace(idle.StopReason)
	if reason == "" {
		if t.cancelling {
			reason = "cancelled"
		} else {
			reason = "end_turn"
		}
	}
	return PromptResult{
		StopReason: reason,
		Usage:      clonePromptUsage(idle.Usage),
		Meta:       idle.Meta,
	}
}

func (t *TurnTracker) finishLocked(res PromptResult, err error) {
	if t.done {
		return
	}
	t.done = true
	t.result = res
	t.err = err
	close(t.doneCh)
}

func cloneStateUpdate(u StateUpdate) StateUpdate {
	return StateUpdate{
		State:      u.State,
		StopReason: strings.TrimSpace(u.StopReason),
		Usage:      clonePromptUsage(u.Usage),
		Meta:       u.Meta,
	}
}

func clonePromptUsage(u *PromptUsage) *PromptUsage {
	if u == nil {
		return nil
	}
	cp := *u
	return &cp
}

// ExtractStateUpdate 从通用入站 RawSessionUpdate 提取并解码 state_update；非 state_update 返回 false。
func ExtractStateUpdate(raw RawSessionUpdate) (StateUpdate, bool) {
	if len(raw) == 0 {
		return StateUpdate{}, false
	}
	kind := strings.ToLower(strings.TrimSpace(firstStringMap(raw, "sessionUpdate", "type")))
	if kind != "state_update" {
		return StateUpdate{}, false
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return StateUpdate{}, false
	}
	upd, err := DecodeStateUpdate(b)
	if err != nil {
		return StateUpdate{}, false
	}
	return upd, true
}

// ClassifyError 将 ACP RPC 或传输错误归一化为 5 类精简错误类别，驱动认证、重试、会话重建或终止逻辑。
func ClassifyError(err error, rpcCode int) ErrorCategory {
	if err == nil && rpcCode == 0 {
		return ""
	}
	if errors.Is(err, context.Canceled) {
		return ErrCatCancelled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return ErrCatRetryable
	}
	// JSON-RPC -32000 在 ACP 规范中代表需要认证。
	if rpcCode == -32000 {
		return ErrCatAuthRequired
	}
	if errors.Is(err, ErrTurnDisconnected) {
		return ErrCatRetryable
	}
	msg := ""
	if err != nil {
		msg = strings.ToLower(strings.TrimSpace(err.Error()))
	}
	switch {
	case strings.Contains(msg, "authentication required") ||
		strings.Contains(msg, "unauthenticated") ||
		strings.Contains(msg, "unauthorized") ||
		strings.Contains(msg, "not logged in") ||
		strings.Contains(msg, "login required"):
		return ErrCatAuthRequired
	case strings.Contains(msg, "canceled") || strings.Contains(msg, "cancelled"):
		return ErrCatCancelled
	case strings.Contains(msg, "session not found") ||
		strings.Contains(msg, "unknown session") ||
		strings.Contains(msg, "invalid session") ||
		strings.Contains(msg, "session expired") ||
		strings.Contains(msg, "session closed"):
		return ErrCatSessionInvalid
	case strings.Contains(msg, "timeout") ||
		strings.Contains(msg, "timed out") ||
		strings.Contains(msg, "rate limit") ||
		strings.Contains(msg, "too many requests") ||
		strings.Contains(msg, "temporarily unavailable") ||
		strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "eof"):
		return ErrCatRetryable
	default:
		return ErrCatTerminal
	}
}
