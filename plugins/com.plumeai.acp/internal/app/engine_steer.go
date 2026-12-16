// engine_steer.go 实现回合内并发引导（turnFlight 状态机、不支持槽位入口秒拒）与级联取消：
// 旧 prompt 提前让出时无缝晋升在途 steer；取消时调用 pool.CancelSessionWithCascade 级联关闭子会话，
// 宽限超时后在多会话共享池中优先 session/close 避免误杀兄弟会话。
package app

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/presets"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

var turnCancelGrace = acpkit.CancelGraceDuration

type promptFlightOutcome struct {
	res acpkit.PromptResult
	err error
}

type steerInFlight struct {
	doneCh chan promptFlightOutcome
	errCh  chan error
	cancel context.CancelFunc
}

// turnFlight 管理单回合内 active prompt 与至多一条重叠 steering prompt 的串行晋升状态机。
type turnFlight struct {
	mu             sync.Mutex
	closed         bool
	activeCh       chan promptFlightOutcome
	steering       *steerInFlight
	steerWG        sync.WaitGroup
	forceAbortCh   chan struct{}
	forceAbortOnce sync.Once
}

func newTurnFlight() *turnFlight {
	return &turnFlight{forceAbortCh: make(chan struct{})}
}

func (f *turnFlight) forceAbort() {
	if f == nil {
		return
	}
	f.forceAbortOnce.Do(func() {
		if f.forceAbortCh != nil {
			close(f.forceAbortCh)
		}
	})
}

func (f *turnFlight) inFlightCount() int {
	if f == nil {
		return 0
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return 0
	}
	n := 0
	if f.activeCh != nil {
		n++
	}
	if f.steering != nil {
		n++
	}
	return n
}

func (f *turnFlight) startPrimary(ctx context.Context, conn *acpkit.Connection, sessionID string, blocks []acpkit.ContentBlock) <-chan struct{} {
	ch := make(chan promptFlightOutcome, 1)
	done := make(chan struct{})
	f.mu.Lock()
	f.activeCh = ch
	f.mu.Unlock()
	go func() {
		defer close(done)
		res, err := conn.RunPromptTurn(ctx, sessionID, blocks, nil, 0)
		ch <- promptFlightOutcome{res: res, err: err}
	}()
	return done
}

// launchSteer 在允许的窗口内挂载至多一条并发引导 prompt，返回用于早期探错的通道。
func (f *turnFlight) launchSteer(
	parentCtx context.Context,
	conn *acpkit.Connection,
	sessionID string,
	blocks []acpkit.ContentBlock,
) (*steerInFlight, string) {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return nil, msgSteerTurnClosed
	}
	if f.steering != nil {
		f.mu.Unlock()
		return nil, msgSteerAlreadyInFlight
	}
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	steerCtx, steerCancel := context.WithCancel(parentCtx)
	st := &steerInFlight{
		doneCh: make(chan promptFlightOutcome, 1),
		errCh:  make(chan error, 1),
		cancel: steerCancel,
	}
	f.steering = st
	f.steerWG.Add(1)
	f.mu.Unlock()

	go func() {
		defer f.steerWG.Done()
		res, err := conn.RunPromptTurn(steerCtx, sessionID, blocks, nil, 0)
		if err != nil && steerCtx.Err() == nil {
			_, _ = fmt.Fprintf(os.Stderr, "[%s] steer session/prompt failed: %v\n", PluginID, err)
		}
		st.errCh <- err
		st.doneCh <- promptFlightOutcome{res: res, err: err}
	}()
	return st, ""
}

func (f *turnFlight) cancelPendingSteer() {
	f.mu.Lock()
	st := f.steering
	f.steering = nil
	f.mu.Unlock()
	if st != nil {
		st.cancel()
	}
}

func (f *turnFlight) waitSteersDone(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		f.steerWG.Wait()
		close(done)
	}()
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case <-done:
		return true
	case <-t.C:
		return false
	}
}

func (f *turnFlight) discardRejectedSteer(st *steerInFlight) {
	if st == nil {
		return
	}
	f.mu.Lock()
	if f.steering == st {
		f.steering = nil
	}
	f.mu.Unlock()
	st.cancel()
}

// waitAll 等待主 prompt 及所有被晋升的引导 prompt 完整收尾；若回合被取消则立即终止并回收未晋升引导。
func (f *turnFlight) waitAll(isCancelled func() bool, onPromote func()) (acpkit.PromptResult, error) {
	for {
		f.mu.Lock()
		ch := f.activeCh
		f.mu.Unlock()
		if ch == nil {
			return acpkit.PromptResult{}, nil
		}
		var out promptFlightOutcome
		select {
		case out = <-ch:
		case <-f.forceAbortCh:
			f.mu.Lock()
			pending := f.steering
			f.steering = nil
			f.closed = true
			f.mu.Unlock()
			if pending != nil {
				pending.cancel()
			}
			return acpkit.PromptResult{}, context.Canceled
		}

		f.mu.Lock()
		if isCancelled != nil && isCancelled() {
			pending := f.steering
			f.steering = nil
			f.closed = true
			f.mu.Unlock()
			if pending != nil {
				pending.cancel()
			}
			return out.res, out.err
		}
		if f.steering != nil {
			promoted := f.steering
			f.steering = nil
			f.activeCh = promoted.doneCh
			f.mu.Unlock()
			if onPromote != nil {
				onPromote()
			}
			continue
		}
		f.closed = true
		f.mu.Unlock()
		return out.res, out.err
	}
}

func (p *Plugin) steerTurn(ctx context.Context, req pluginapi.EngineTurnSteerRequest, _ *pluginsdk.Host) (pluginapi.EngineTurnSteerResponse, error) {
	// 若请求携带 EngineID 且预设不支持并发 steer（gemini/opencode/kiro/qwen），入口立即秒拒。
	if req.EngineID != "" {
		if preset, ok := presets.ByID(req.EngineID); ok && !preset.SupportsSteer {
			return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: msgSteerUnsupported}, nil
		}
	}

	p.mu.Lock()
	rec := p.activeTurns[req.TurnID]
	p.mu.Unlock()
	if rec == nil {
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: msgSteerTurnNotFound}, nil
	}
	preset, ok := presets.ByID(rec.engineID)
	if !ok {
		preset = presets.Default()
	}
	if !preset.SupportsSteer {
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: msgSteerUnsupported}, nil
	}

	if req.PermissionMode != "" {
		wantMode := strings.TrimSpace(req.PermissionMode)
		if rec.permissionMode != "" && !strings.EqualFold(wantMode, rec.permissionMode) {
			return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: msgSteerPermChanged}, nil
		}
	}
	if req.ReadOnly != nil && *req.ReadOnly != rec.readOnly {
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: msgSteerReadOnlyChanged}, nil
	}
	steerText := strings.TrimSpace(req.Text)
	if preset.ApplyAntigravityPromptRules {
		steerText, _ = antigravity.PreprocessPrompt(steerText, true, antigravity.PromptBudgetBytes)
	}
	if steerText == "" {
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: msgSteerEmpty}, nil
	}

	rec.mu.Lock()
	if rec.cancelRequested || rec.closed {
		rec.mu.Unlock()
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: msgSteerTurnClosed}, nil
	}
	nativeID := rec.nativeSessionID
	conn := rec.conn
	parentCtx := rec.promptCtx
	flight := rec.flight
	rec.mu.Unlock()

	if nativeID == "" || conn == nil || flight == nil {
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: msgSteerTurnNotReady}, nil
	}
	// ACP v2 由单会话唯一 TurnTracker 跟踪 state_update(idle)，不可覆盖主回合 activeTurns[sid]，入口快拒转下轮排队。
	if conn.NegotiatedV2() {
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: msgSteerUnsupported}, nil
	}
	st, rejectReason := flight.launchSteer(parentCtx, conn, nativeID, []acpkit.ContentBlock{{Type: "text", Text: steerText}})
	if rejectReason != "" {
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: rejectReason}, nil
	}

	earlyWait := time.NewTimer(120 * time.Millisecond)
	defer earlyWait.Stop()
	select {
	case err := <-st.errCh:
		if err != nil {
			flight.discardRejectedSteer(st)
			return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: err.Error()}, nil
		}
		return pluginapi.EngineTurnSteerResponse{Accepted: true}, nil
	case <-earlyWait.C:
		return pluginapi.EngineTurnSteerResponse{Accepted: true}, nil
	case <-ctx.Done():
		flight.discardRejectedSteer(st)
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: ctx.Err().Error()}, nil
	}
}

func (p *Plugin) cancelTurn(_ context.Context, body pluginapi.EngineTurnCancelBody, _ *pluginsdk.Host) error {
	p.mu.Lock()
	rec := p.activeTurns[body.TurnID]
	var pool *acpkit.SharedServerPool
	if rec != nil {
		pool = p.pools[rec.engineID]
	}
	p.mu.Unlock()
	if rec == nil {
		return nil
	}
	p.triggerTurnCancel(rec, pool)
	return nil
}

func (p *Plugin) triggerTurnCancel(rec *activeTurnRecord, pool *acpkit.SharedServerPool) {
	rec.cancelOnce.Do(func() {
		rec.mu.Lock()
		rec.cancelRequested = true
		nativeID := rec.nativeSessionID
		conn := rec.conn
		profileKey := rec.profileKey
		promptDone := rec.promptDone
		cancelFn := rec.cancel
		interactCancel := rec.interactCancel
		flight := rec.flight
		rec.mu.Unlock()

		// 立即取消挂起的审批/表单征询/#3501 验证卡与未晋升 steer，并触发 RunPromptTurn 走写后 cancel 与解挂审批屏障。
		if interactCancel != nil {
			interactCancel()
		}
		if flight != nil {
			flight.cancelPendingSteer()
		}
		if cancelFn != nil {
			cancelFn()
		}
		if conn == nil || nativeID == "" {
			return
		}
		go func() {
			var res acpkit.CancelResult
			if pool != nil {
				res = pool.CancelSessionWithCascade(context.Background(), profileKey, nativeID, promptDone, turnCancelGrace)
			} else {
				res = conn.CancelWithGrace(context.Background(), nativeID, promptDone, turnCancelGrace)
			}
			if res.Converged() {
				return
			}
			activeSessions := 1
			if pool != nil {
				activeSessions = pool.ActiveSessionCount(profileKey)
			}
			if res.Kind == acpkit.CancelOutcomeWriteBlocked {
				// stdin 写队列已阻塞并触发连接销毁，跳过注定卡死的 SessionClose 直接退休连接池。
				logCancelForcedRetire(rec.engineID, acpkit.CloseReasonCancelWriteTimeout, res.WriteState, activeSessions)
				if pool != nil {
					pool.Retire(profileKey, acpkit.CloseReasonCancelWriteTimeout)
				}
				if flight != nil {
					flight.forceAbort()
				}
				return
			}
			if pool != nil {
				// 多会话共享同一 ACP 进程且阶段 A 写入正常时，先尝试 3s 有界 session/close 单独清理卡死会话，避免连坐兄弟会话。
				if res.Kind == acpkit.CancelOutcomeGraceTimeout && activeSessions > 1 && conn.SupportsSessionClose() {
					closeCtx, closeCancel := context.WithTimeout(context.Background(), acpkit.CancelWriteTimeout)
					err := conn.SessionClose(closeCtx, nativeID, acpkit.CancelWriteTimeout)
					closeCancel()
					if err == nil {
						if flight != nil {
							flight.forceAbort()
						}
						return
					}
				}
				logCancelForcedRetire(rec.engineID, acpkit.CloseReasonCancelGraceTimeout, res.WriteState, activeSessions)
				pool.Retire(profileKey, acpkit.CloseReasonCancelGraceTimeout)
			}
			if flight != nil {
				flight.forceAbort()
			}
		}()
	})
}

func logCancelForcedRetire(engineID, reason string, ws acpkit.WriteStateSnapshot, activeSessions int) {
	writeAgeMs := int64(0)
	if ws.InFlight && !ws.StartedAt.IsZero() {
		writeAgeMs = max(int64(0), time.Since(ws.StartedAt).Milliseconds())
	}
	_, _ = fmt.Fprintf(
		os.Stderr,
		"[%s] turn cancel forced retire engine=%s reason=%s writeInFlight=%t writeMethod=%s writeAgeMs=%d activeSessions=%d\n",
		PluginID, engineID, reason, ws.InFlight, ws.Method, writeAgeMs, activeSessions,
	)
}
