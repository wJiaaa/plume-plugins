// engine_steer.go 实现回合内并发引导（turnFlight 状态机、不支持引擎入口秒拒）与级联取消。
package acpruntime

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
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

type turnFlight struct {
	pluginID       string
	mu             sync.Mutex
	closed         bool
	activeCh       chan promptFlightOutcome
	steering       *steerInFlight
	steerWG        sync.WaitGroup
	forceAbortCh   chan struct{}
	forceAbortOnce sync.Once
}

func newTurnFlight(pluginID string) *turnFlight {
	return &turnFlight{pluginID: pluginID, forceAbortCh: make(chan struct{})}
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
			_, _ = fmt.Fprintf(os.Stderr, "[%s] steer session/prompt failed: %v\n", f.pluginID, err)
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
	if !p.cfg.Engine.SupportsSteer {
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: msgSteerUnsupported}, nil
	}

	p.mu.Lock()
	rec := p.activeTurns[req.TurnID]
	p.mu.Unlock()
	if rec == nil {
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: msgSteerTurnNotFound}, nil
	}

	steerText := strings.TrimSpace(req.Text)
	if p.cfg.Hooks.PreprocessPrompt != nil {
		steerText = p.cfg.Hooks.PreprocessPrompt(steerText, true)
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
	pool := p.pool
	p.mu.Unlock()
	if rec == nil {
		return nil
	}
	p.triggerTurnCancel(rec, pool)
	return nil
}

func (p *Plugin) startDescendantBaseline(pid int) <-chan map[int]struct{} {
	if pid <= 0 {
		return nil
	}
	snapFn := p.opts.SnapshotDescendants
	if snapFn == nil {
		snapFn = enginekit.SnapshotDescendantPIDs
	}
	ch := make(chan map[int]struct{}, 1)
	go func() {
		ch <- snapFn(context.Background(), pid)
		close(ch)
	}()
	return ch
}

func (p *Plugin) cleanupTurnDescendants(
	profileKey, turnID, nativeID string,
	procPID int,
	baselineCh <-chan map[int]struct{},
	bgGuard *BackgroundTaskGuard,
) {
	if procPID <= 0 || baselineCh == nil {
		return
	}
	// 共享连接池内若仍有同 profile 的并发兄弟回合，严禁按进程树差集强杀以免误伤其他会话命令。
	if p.otherActiveTurnsOnProfile(profileKey, turnID) > 0 {
		return
	}
	// 存在常驻 daemon/cron 保护时跳过差集强杀，避免误伤用户主动启用的后台服务。
	if bgGuard != nil && bgGuard.Scope(nativeID) == BackgroundGuardTransport {
		return
	}
	timer := time.NewTimer(200 * time.Millisecond)
	defer timer.Stop()
	var baseline map[int]struct{}
	select {
	case b := <-baselineCh:
		baseline = b
	case <-timer.C:
		return
	}
	if baseline == nil || p.otherActiveTurnsOnProfile(profileKey, turnID) > 0 {
		return
	}
	killFn := p.opts.KillNewDescendants
	if killFn == nil {
		killFn = enginekit.KillNewDescendants
	}
	killFn(procPID, baseline, 250*time.Millisecond)
}

func (p *Plugin) triggerTurnCancel(rec *activeTurnRecord, pool *acpkit.SharedServerPool) {
	rec.cancelOnce.Do(func() {
		rec.mu.Lock()
		rec.cancelRequested = true
		nativeID := rec.nativeSessionID
		conn := rec.conn
		profileKey := rec.profileKey
		turnID := rec.turnID
		procPID := rec.procPID
		baselineCh := rec.procBaselineCh
		bgGuard := rec.bgGuard
		promptDone := rec.promptDone
		cancelFn := rec.cancel
		interactCancel := rec.interactCancel
		flight := rec.flight
		rec.mu.Unlock()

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
				// 远端响应了 session/cancel 且共享进程存活时，在无并发兄弟回合前提下清理本轮新派生的孤儿命令。
				p.cleanupTurnDescendants(profileKey, turnID, nativeID, procPID, baselineCh, bgGuard)
				return
			}
			activeSessions := 1
			if pool != nil {
				activeSessions = pool.ActiveSessionCount(profileKey)
			}
			if res.Kind == acpkit.CancelOutcomeWriteBlocked {
				p.logCancelForcedRetire(acpkit.CloseReasonCancelWriteTimeout, res.WriteState, activeSessions)
				if pool != nil {
					pool.Retire(profileKey, acpkit.CloseReasonCancelWriteTimeout)
				}
				if flight != nil {
					flight.forceAbort()
				}
				return
			}
			if pool != nil {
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
				p.logCancelForcedRetire(acpkit.CloseReasonCancelGraceTimeout, res.WriteState, activeSessions)
				pool.Retire(profileKey, acpkit.CloseReasonCancelGraceTimeout)
			}
			if flight != nil {
				flight.forceAbort()
			}
		}()
	})
}

func (p *Plugin) logCancelForcedRetire(reason string, ws acpkit.WriteStateSnapshot, activeSessions int) {
	writeAgeMs := int64(0)
	if ws.InFlight && !ws.StartedAt.IsZero() {
		writeAgeMs = max(int64(0), time.Since(ws.StartedAt).Milliseconds())
	}
	_, _ = fmt.Fprintf(
		os.Stderr,
		"[%s] turn cancel forced retire engine=%s reason=%s writeInFlight=%t writeMethod=%s writeAgeMs=%d activeSessions=%d\n",
		p.pluginID(), p.cfg.Engine.ID, reason, ws.InFlight, ws.Method, writeAgeMs, activeSessions,
	)
}
