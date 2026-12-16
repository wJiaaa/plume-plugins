// turn_state.go 实现统一的 ACP v1/v2 回合终态状态机（TurnTracker）与精简 5 类错误分类：
// v1 由 session/prompt 响应直接终结；v2 将 PromptResponse 视为 ACK，由 state_update
// （running <-> requires_action -> idle 携带 stopReason 与 usage）驱动终态，
// 完整处理早于 ACK 到达的完成通知、取消期宽限、重复 idle、断连与无关后台通知。
package acpkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// TurnTracker 管理单次 session/prompt 回合的并发安全终态迁移，并持有绑定到本回合的交互取消上下文。
// 调用方必须在发出 session/prompt RPC 之前创建并挂载监听，避免错过早于 ACK 到达的 state_update。
type TurnTracker struct {
	negotiatedV2 bool
	turnCtx      context.Context
	turnCancel   context.CancelFunc

	mu              sync.Mutex
	gen             uint64
	state           SessionRunState
	ackReceived     bool
	sawActive       bool
	promptPending   bool
	promptWrittenCh chan struct{}
	promptWritten   bool
	expectPriorIdle bool
	cancelling      bool
	cancelSent      bool
	pendingIdle     *StateUpdate
	done            bool
	result          PromptResult
	err             error
	doneCh          chan struct{}
}

// NewTurnTracker 创建绑定到指定协议形态（v1 或 v2）的单回合终态状态机。
func NewTurnTracker(negotiatedV2 bool) *TurnTracker {
	tctx, tcancel := context.WithCancel(context.Background())
	return &TurnTracker{
		negotiatedV2: negotiatedV2,
		turnCtx:      tctx,
		turnCancel:   tcancel,
		doneCh:       make(chan struct{}),
	}
}

// TurnContext 返回随当前回合进入 cancelling 或终结而立即取消的派生上下文，
// 供入站权限/征询回调绑定，防止用户点击停止后弹窗挂起与 15s 宽限期互锁。
func (t *TurnTracker) TurnContext() context.Context {
	if t == nil || t.turnCtx == nil {
		return context.Background()
	}
	return t.turnCtx
}

// Gen 返回本回合在所属连接上的单调代际号。
func (t *TurnTracker) Gen() uint64 {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.gen
}

// SetGen 写入本回合代际号（由 Connection.AttachTurnTracker 分配）。
func (t *TurnTracker) SetGen(gen uint64) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.gen = gen
	t.mu.Unlock()
}

// SetPromptPending 标记 session/prompt 帧尚未写出；在调用 MarkPromptWritten 前到达的 state_update 将被忽略，
// 避免前序旧回合尾帧污染刚挂接的新回合状态机。
func (t *TurnTracker) SetPromptPending() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.promptPending = true
	if t.promptWrittenCh == nil && !t.done {
		t.promptWrittenCh = make(chan struct{})
	}
	t.mu.Unlock()
}

// MarkPromptWritten 标记 session/prompt 帧已开始写入底层传输，恢复接收属于本回合的 state_update。
func (t *TurnTracker) MarkPromptWritten() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.promptPending = false
	if !t.promptWritten {
		t.promptWritten = true
		if t.promptWrittenCh != nil {
			close(t.promptWrittenCh)
		}
	}
	t.mu.Unlock()
}

// WaitPromptWritten 等待 session/prompt 进入写入阶段或回合结束，防止并发路径上的 session/cancel 抢跑。
func (t *TurnTracker) WaitPromptWritten(ctx context.Context) error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	ch := t.promptWrittenCh
	pending := t.promptPending && !t.promptWritten && !t.done
	t.mu.Unlock()
	if !pending || ch == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-ch:
		return nil
	case <-t.doneCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// MarkAwaitingPriorIdle 告知状态机该会话前序取消回合可能尚有 1 条未收敛的晚到 state_update(idle)，
// 在本回合观察到 running/requires_action 之前须吸收丢弃，防止误杀连发的新消息。
func (t *TurnTracker) MarkAwaitingPriorIdle() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.expectPriorIdle = true
	t.mu.Unlock()
}

// IsCancelling 报告本回合是否已进入取消阶段。
func (t *TurnTracker) IsCancelling() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.cancelling
}

// ObserveStateUpdate 消费单条入站 state_update 通知。
// 对已终结回合、写帧前通知、旧回合晚到 idle、重复 idle 与无关后台 idle 保持严格隔离与幂等安全。
func (t *TurnTracker) ObserveStateUpdate(upd StateUpdate) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done {
		return
	}
	if t.promptPending {
		if upd.State == SessionStateIdle && t.expectPriorIdle {
			// 新回合尚未写帧前就收到旧回合迟到 idle，顺带消费 expectPriorIdle，避免误吞本回合极速 idle。
			t.expectPriorIdle = false
		}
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
		t.expectPriorIdle = false
	case SessionStateRequiresAction:
		t.state = SessionStateRequiresAction
		t.sawActive = true
		t.expectPriorIdle = false
	case SessionStateIdle:
		if t.expectPriorIdle && !t.sawActive {
			// 吸收前序未收敛旧回合晚到的 1 条 state_update(idle)，绝不误杀刚启动的新回合。
			t.expectPriorIdle = false
			return
		}
		cp := cloneStateUpdate(upd)
		if t.ackReceived {
			t.state = SessionStateIdle
			res, err := t.outcomeFromIdleLocked(cp)
			t.finishLocked(res, err)
			return
		}
		// 早于 PromptResponse ACK 到达的 idle：
		// 若尚未暂存且此前已观察到 running/requires_action，或该 idle 明确携带 stopReason/usage/error，
		// 则视为极速回合先到通知并暂存（对后续重复 idle 保持幂等），待 ACK 到达立刻收尾；否则视为无关后台空闲通知忽略。
		if t.pendingIdle == nil && (t.sawActive || cp.StopReason != "" || cp.Usage != nil || cp.Error != nil) {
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
		finalRes, idleErr := t.outcomeFromIdleLocked(idle)
		t.finishLocked(finalRes, idleErr)
	}
}

// MarkCancelling 标记回合已进入取消宽限期并立即取消 TurnContext（解除挂起审批/提问阻塞）；
// 取消后收到的无 stopReason idle 将自动归一化为 "cancelled"。
func (t *TurnTracker) MarkCancelling() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.cancelling = true
	cancel := t.turnCancel
	t.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// MarkCancelSent 保证同一回合在并发取消路径下最多发送一次 session/cancel，首次调用返回 true。
func (t *TurnTracker) MarkCancelSent() bool {
	if t == nil {
		return true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.cancelSent {
		return false
	}
	t.cancelSent = true
	return true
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

func (t *TurnTracker) outcomeFromIdleLocked(idle StateUpdate) (PromptResult, error) {
	reason := strings.TrimSpace(idle.StopReason)
	if reason == "" {
		switch {
		case idle.Error != nil:
			reason = "error"
		case t.cancelling:
			reason = "cancelled"
		default:
			reason = "end_turn"
		}
	}
	errCopy := cloneRPCError(idle.Error)
	res := PromptResult{
		StopReason: reason,
		Usage:      clonePromptUsage(idle.Usage),
		Error:      errCopy,
		Meta:       idle.Meta,
	}
	if errCopy != nil {
		return res, errCopy
	}
	return res, nil
}

func (t *TurnTracker) finishLocked(res PromptResult, err error) {
	if t.done {
		return
	}
	t.done = true
	t.result = res
	t.err = err
	if !t.promptWritten && t.promptWrittenCh != nil {
		t.promptWritten = true
		close(t.promptWrittenCh)
	}
	if t.turnCancel != nil {
		t.turnCancel()
	}
	close(t.doneCh)
}

func cloneStateUpdate(u StateUpdate) StateUpdate {
	return StateUpdate{
		State:      u.State,
		StopReason: strings.TrimSpace(u.StopReason),
		Usage:      clonePromptUsage(u.Usage),
		Error:      cloneRPCError(u.Error),
		Meta:       u.Meta,
	}
}

func cloneRPCError(e *RPCError) *RPCError {
	if e == nil {
		return nil
	}
	cp := *e
	return &cp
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
	return ClassifyErrorWithDialect(err, rpcCode, nil)
}

// ClassifyErrorWithDialect 结合可选方言（AuthPolicyDialect）与 *RPCError 解包归一化错误类别：
// - 自动提取 *RPCError.Code 与 Data；
// - -32000 不再无条件判为认证失败，过滤 Kiro 模型不可用、Qwen workspace_change_in_progress 等非认证错误；
// - 补齐 -32001(directory_not_trusted)、-32002(session_invalid)、-32003/session_busy、401/429/503。
func ClassifyErrorWithDialect(err error, rpcCode int, dialect Dialect) ErrorCategory {
	if err == nil && rpcCode == 0 {
		return ""
	}
	if errors.Is(err, context.Canceled) {
		return ErrCatCancelled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return ErrCatRetryable
	}
	if ap, ok := dialect.(AuthPolicyDialect); ok && ap != nil && err != nil {
		if isAuth, decided := ap.IsAuthRequiredError(err); decided {
			if isAuth {
				return ErrCatAuthRequired
			}
			// 方言明确否决认证归类时，降级到非认证语义路径继续细分（session_invalid / retryable / terminal）。
			return classifyNonAuthError(err, rpcCode)
		}
	}

	var rpcErr *RPCError
	if err != nil && errors.As(err, &rpcErr) && rpcCode == 0 {
		rpcCode = rpcErr.Code
	}
	if IsDirectoryNotTrustedError(err) {
		return ErrCatTerminal
	}
	if IsSessionBusyError(err) {
		return ErrCatRetryable
	}

	msg := lowerErrorText(err)
	if rpcCode == JSONRPCAuthRequired {
		if isExplicitNonAuthMinus32000(msg) {
			return classifyNonAuthError(err, 0)
		}
		if hasAuthSemantic(msg) || (msg == "" && err == nil) {
			return ErrCatAuthRequired
		}
		if rpcErr != nil && strings.TrimSpace(rpcErr.Message) == "" && rpcErr.Data == nil {
			return ErrCatAuthRequired
		}
		return classifyNonAuthError(err, 0)
	}
	if hasAuthSemantic(msg) {
		return ErrCatAuthRequired
	}
	return classifyNonAuthError(err, rpcCode)
}

func classifyNonAuthError(err error, rpcCode int) ErrorCategory {
	if errors.Is(err, context.Canceled) {
		return ErrCatCancelled
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrTurnDisconnected) {
		return ErrCatRetryable
	}
	if IsDirectoryNotTrustedError(err) {
		return ErrCatTerminal
	}
	if IsSessionBusyError(err) {
		return ErrCatRetryable
	}
	msg := lowerErrorText(err)
	if rpcCode == JSONRPCResourceNotFound {
		return ErrCatSessionInvalid
	}
	if rpcCode == JSONRPCSessionBusy {
		return ErrCatRetryable
	}
	switch {
	case strings.Contains(msg, "canceled") || strings.Contains(msg, "cancelled"):
		return ErrCatCancelled
	case isSessionInvalidText(msg):
		return ErrCatSessionInvalid
	case isRetryableErrorText(msg):
		return ErrCatRetryable
	default:
		return ErrCatTerminal
	}
}

// IsSessionBusyError 判断错误是否表示远端会话短暂繁忙（如 -32003 session_busy、workspace_change_in_progress 或已有在途回合）。
func IsSessionBusyError(err error) bool {
	if err == nil {
		return false
	}
	var rpcErr *RPCError
	if errors.As(err, &rpcErr) {
		if m, ok := rpcErr.Data.(map[string]any); ok {
			reason := strings.ToLower(strings.TrimSpace(firstStringMap(m, "reason", "errorKind", "errorName", "code")))
			if reason == "session_busy" || reason == "workspace_change_in_progress" || reason == "busy" {
				return true
			}
		}
	}
	msg := lowerErrorText(err)
	return strings.Contains(msg, "session_busy") ||
		strings.Contains(msg, "session is busy") ||
		strings.Contains(msg, "workspace_change_in_progress") ||
		strings.Contains(msg, "agent is already processing") ||
		strings.Contains(msg, "already processing") ||
		strings.Contains(msg, "turn in progress")
}

// IsDirectoryNotTrustedError 判断错误是否属于 Qwen 等 CLI 上报的 -32001 目录未信任错误（绝不私自改写本地配置）。
func IsDirectoryNotTrustedError(err error) bool {
	if err == nil {
		return false
	}
	var rpcErr *RPCError
	if errors.As(err, &rpcErr) {
		if m, ok := rpcErr.Data.(map[string]any); ok {
			kind := strings.ToLower(strings.TrimSpace(firstStringMap(m, "errorKind", "errorName", "reason", "code")))
			if kind == "directory_not_trusted" || kind == "untrusted_directory" {
				return true
			}
		}
		if rpcErr.Code == JSONRPCDirectoryNotTrusted {
			low := lowerErrorText(err)
			if strings.Contains(low, "trust") || strings.Contains(low, "directory") {
				return true
			}
		}
	}
	msg := lowerErrorText(err)
	return strings.Contains(msg, "directory_not_trusted") ||
		strings.Contains(msg, "directory is not trusted") ||
		strings.Contains(msg, "workspace is not trusted") ||
		strings.Contains(msg, "untrusted directory")
}

// FormatDirectoryNotTrustedHint 为 -32001 directory_not_trusted 生成清晰可操作的终端信任引导（绝不修改用户配置文件）。
func FormatDirectoryNotTrustedHint(err error, cwd string) string {
	dir := strings.TrimSpace(cwd)
	if dir == "" {
		return "Workspace directory is not trusted by the CLI agent. Please open the CLI interactively in this workspace directory and confirm folder trust before retrying."
	}
	return fmt.Sprintf("Workspace directory %q is not trusted by the CLI agent. Please run the CLI once in this directory and confirm folder trust before retrying (original error: %v).", dir, err)
}

func lowerErrorText(err error) string {
	if err == nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(err.Error()))
}

func isExplicitNonAuthMinus32000(msg string) bool {
	return strings.Contains(msg, "workspace_change_in_progress") ||
		strings.Contains(msg, "session_busy") ||
		strings.Contains(msg, "model not found") ||
		strings.Contains(msg, "model unavailable") ||
		strings.Contains(msg, "model is not available") ||
		strings.Contains(msg, "unsupported model") ||
		strings.Contains(msg, "invalid model") ||
		strings.Contains(msg, "context length") ||
		strings.Contains(msg, "context window")
}

func hasAuthSemantic(msg string) bool {
	return strings.Contains(msg, "authentication") ||
		strings.Contains(msg, "auth required") ||
		strings.Contains(msg, "unauthenticated") ||
		strings.Contains(msg, "unauthorized") ||
		strings.Contains(msg, "not logged in") ||
		strings.Contains(msg, "login required") ||
		strings.Contains(msg, "sign in") ||
		strings.Contains(msg, "credential") ||
		strings.Contains(msg, "api key") ||
		strings.Contains(msg, "apikey") ||
		strings.Contains(msg, "oauth") ||
		msg == "auth" ||
		strings.HasPrefix(msg, "auth ") ||
		strings.Contains(msg, "status 401") ||
		strings.Contains(msg, "http 401") ||
		strings.Contains(msg, "401 unauthorized") ||
		strings.Contains(msg, "code=401") ||
		strings.Contains(msg, "(401)") ||
		strings.Contains(msg, "error 401")
}

func isSessionInvalidText(msg string) bool {
	return strings.Contains(msg, "session not found") ||
		strings.Contains(msg, "unknown session") ||
		strings.Contains(msg, "invalid session") ||
		strings.Contains(msg, "session expired") ||
		strings.Contains(msg, "session closed") ||
		strings.Contains(msg, "cwd mismatch") ||
		strings.Contains(msg, "directory mismatch") ||
		strings.Contains(msg, "workspace mismatch") ||
		strings.Contains(msg, "different directory")
}

func isRetryableErrorText(msg string) bool {
	return strings.Contains(msg, "timeout") ||
		strings.Contains(msg, "timed out") ||
		strings.Contains(msg, "rate limit") ||
		strings.Contains(msg, "too many requests") ||
		strings.Contains(msg, "temporarily unavailable") ||
		strings.Contains(msg, "service unavailable") ||
		strings.Contains(msg, "overloaded") ||
		strings.Contains(msg, "status 429") ||
		strings.Contains(msg, "http 429") ||
		strings.Contains(msg, "429 too many") ||
		strings.Contains(msg, "code=429") ||
		strings.Contains(msg, "(429)") ||
		strings.Contains(msg, "error 429") ||
		strings.Contains(msg, "status 503") ||
		strings.Contains(msg, "http 503") ||
		strings.Contains(msg, "503 service") ||
		strings.Contains(msg, "code=503") ||
		strings.Contains(msg, "(503)") ||
		strings.Contains(msg, "error 503") ||
		strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "eof")
}
