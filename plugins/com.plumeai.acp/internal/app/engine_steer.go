// engine_steer.go 实现回合内并发引导（turnFlight 状态机）与优雅取消：
// 旧 prompt 提前让出时无缝晋升在途 steer 直至收尾，取消超时在多会话共享池中优先 session/close 避免误杀兄弟会话。
package app

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/acp"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

var turnCancelGrace = acp.CancelGraceDuration

type promptFlightOutcome struct {
	res acp.PromptResult
	err error
}

type steerInFlight struct {
	doneCh chan promptFlightOutcome
	errCh  chan error
	cancel context.CancelFunc
}

// turnFlight 管理单回合内 active prompt 与至多一条重叠 steering prompt 的串行晋升状态机。
type turnFlight struct {
	mu       sync.Mutex
	closed   bool
	activeCh chan promptFlightOutcome
	steering *steerInFlight
	steerWG  sync.WaitGroup
}

func newTurnFlight() *turnFlight {
	return &turnFlight{}
}

func (f *turnFlight) startPrimary(ctx context.Context, conn *acp.Connection, sessionID string, blocks []acp.ContentBlock) {
	ch := make(chan promptFlightOutcome, 1)
	f.mu.Lock()
	f.activeCh = ch
	f.mu.Unlock()
	go func() {
		res, err := conn.SessionPrompt(ctx, sessionID, blocks, 0)
		ch <- promptFlightOutcome{res: res, err: err}
	}()
}

// launchSteer 在允许的窗口内挂载至多一条并发引导 prompt，返回用于早期探错的通道。
func (f *turnFlight) launchSteer(
	parentCtx context.Context,
	conn *acp.Connection,
	sessionID string,
	blocks []acp.ContentBlock,
) (*steerInFlight, string) {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return nil, "当前回合已结束或取消"
	}
	if f.steering != nil {
		f.mu.Unlock()
		return nil, "已有运行中引导指令尚未承接，请稍后再试"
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
		res, err := conn.SessionPrompt(steerCtx, sessionID, blocks, 0)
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
func (f *turnFlight) waitAll(isCancelled func() bool, onPromote func()) (acp.PromptResult, error) {
	for {
		f.mu.Lock()
		ch := f.activeCh
		f.mu.Unlock()
		if ch == nil {
			return acp.PromptResult{}, nil
		}
		out := <-ch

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

func (p *Plugin) steerTurn(ctx context.Context, req pluginapi.EngineTurnSteerRequest, host *pluginsdk.Host) (pluginapi.EngineTurnSteerResponse, error) {
	p.mu.Lock()
	rec := p.activeTurns[req.TurnID]
	p.mu.Unlock()
	if rec == nil {
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: "未找到进行中的回合"}, nil
	}
	if req.PermissionMode != "" {
		settings := p.getSettings(ctx, host)
		wantMode := EffectivePermissionMode(settings.PermissionPolicy, req.PermissionMode)
		if rec.permissionMode != "" && wantMode != rec.permissionMode {
			return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: "权限模式已变更，请等待本轮结束或取消后重试"}, nil
		}
	}
	if req.ReadOnly != nil && *req.ReadOnly != rec.readOnly {
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: "只读模式已变更，请等待本轮结束或取消后重试"}, nil
	}
	steerText, _ := antigravity.PreprocessPrompt(strings.TrimSpace(req.Text), true, antigravity.PromptBudgetBytes)
	if steerText == "" {
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: "引导指令为空"}, nil
	}

	rec.mu.Lock()
	if rec.cancelRequested || rec.closed {
		rec.mu.Unlock()
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: "当前回合已结束或取消"}, nil
	}
	nativeID := rec.nativeSessionID
	conn := rec.conn
	parentCtx := rec.promptCtx
	flight := rec.flight
	rec.mu.Unlock()

	if nativeID == "" || conn == nil || flight == nil {
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: "回合尚未就绪"}, nil
	}
	st, rejectReason := flight.launchSteer(parentCtx, conn, nativeID, []acp.ContentBlock{{Type: "text", Text: steerText}})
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
	pool := p.pool
	p.mu.Unlock()
	if rec == nil {
		return nil
	}
	p.triggerTurnCancel(rec, pool)
	return nil
}

func (p *Plugin) triggerTurnCancel(rec *activeTurnRecord, pool *acp.SharedServerPool) {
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

		// 立即取消挂起的审批/表单征询/#3501 验证卡与未晋升 steer，避免 15s 宽限空等或误退休共享进程。
		if interactCancel != nil {
			interactCancel()
		}
		if flight != nil {
			flight.cancelPendingSteer()
		}

		if conn == nil || nativeID == "" {
			if cancelFn != nil {
				cancelFn()
			}
			return
		}
		go func() {
			conn.CancelWithGrace(context.Background(), nativeID, promptDone, func() {
				if cancelFn != nil {
					cancelFn()
				}
				if pool == nil {
					return
				}
				// 多会话共享同一 agy 进程时，先尝试 session/close 单独清理卡死会话，避免连坐杀死兄弟会话。
				if pool.ActiveSessionCount(profileKey) > 1 && conn.SupportsSessionClose() {
					closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
					err := conn.SessionClose(closeCtx, nativeID, 5*time.Second)
					closeCancel()
					if err == nil {
						return
					}
				}
				pool.Retire(profileKey, "cancel_grace_timeout")
			}, turnCancelGrace)
		}()
	})
}
