// stall_watchdog.go 实现 5 引擎通用的 120s 脱敏标量静默诊断、系统休眠/时钟跳变基准重算，
// 以及 Antigravity 默认关闭的三门禁 SSE 静默自动恢复判定看门狗。
package app

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/presets"
)

const (
	defaultStallDiagnosticThreshold = 120 * time.Second
	defaultStallTickInterval        = 5 * time.Second
	defaultClockJumpTolerance       = 5 * time.Second
)

var defaultSSEStallBackoffs = []time.Duration{
	2 * time.Second,
	5 * time.Second,
	10 * time.Second,
}

// watchdogClock 抽象墙钟与单调时钟读数，便于真实环境检测休眠/唤醒跳变及单测毫秒级推进时间。
type watchdogClock interface {
	Now() (wall time.Time, mono time.Duration)
}

type systemWatchdogClock struct {
	start time.Time
}

func newSystemWatchdogClock() watchdogClock {
	return &systemWatchdogClock{start: time.Now()}
}

func (c *systemWatchdogClock) Now() (time.Time, time.Duration) {
	now := time.Now()
	// Round(0) 剥离单调时钟分量，使 wallDelta 真实反映系统休眠期间流逝的墙钟时间，而 time.Since 在休眠期间暂停。
	return now.Round(0), time.Since(c.start)
}

type stallSkipReason string

const (
	stallSkipNone              stallSkipReason = ""
	stallSkipDisabled          stallSkipReason = "disabled"
	stallSkipUnsupportedEngine stallSkipReason = "unsupported_engine"
	stallSkipActiveTool        stallSkipReason = "active_tool"
	stallSkipPendingInteract   stallSkipReason = "pending_interaction"
	stallSkipBackgroundTask    stallSkipReason = "background_task_active"
	stallSkipWriteInFlight     stallSkipReason = "write_in_flight"
	stallSkipMultiPrompt       stallSkipReason = "multi_prompt"
	stallSkipReplaying         stallSkipReason = "replaying"
	stallSkipTerminalState     stallSkipReason = "terminal_state"
	stallSkipBudgetExhausted   stallSkipReason = "budget_exhausted"
)

type stallAction int

const (
	stallActionNone stallAction = iota
	stallActionTriggerRecovery
	stallActionBudgetExhausted
)

type stallProbeState struct {
	EngineID            string
	ActiveToolCount     int
	PendingPermissions  int
	PendingElicitations int
	BackgroundScope     antigravity.BackgroundGuardScope
	WriteState          acpkit.WriteStateSnapshot
	InFlightPrompts     int
	Replaying           bool
	Cancelled           bool
	HasFatalOrVerif     bool
	RecoveryEnabled     bool
	AttemptsUsed        int
	MaxRetries          int
}

type stallWatchdogConfig struct {
	Clock               watchdogClock
	TickInterval        time.Duration
	DiagnosticThreshold time.Duration
	RecoveryThreshold   time.Duration
	ClockJumpTolerance  time.Duration
	Probe               func() stallProbeState
	LogFunc             func(line string)
}

type stallWatchdog struct {
	clock               watchdogClock
	tickInterval        time.Duration
	diagnosticThreshold time.Duration
	recoveryThreshold   time.Duration
	clockJumpTolerance  time.Duration
	probe               func() stallProbeState
	logFn               func(string)

	mu                sync.Mutex
	prevWall          time.Time
	prevMono          time.Duration
	lastActivityMono  time.Duration
	diagLogged        bool
	recoveryTriggered bool
	stopCh            chan struct{}
	stopOnce          sync.Once
	doneCh            chan struct{}
}

func newStallWatchdog(cfg stallWatchdogConfig) *stallWatchdog {
	clk := cfg.Clock
	if clk == nil {
		clk = newSystemWatchdogClock()
	}
	tick := cfg.TickInterval
	if tick <= 0 {
		tick = defaultStallTickInterval
	}
	diag := cfg.DiagnosticThreshold
	if diag <= 0 {
		diag = defaultStallDiagnosticThreshold
	}
	rec := cfg.RecoveryThreshold
	if rec <= 0 {
		rec = time.Duration(DefaultSSEStallThresholdSec) * time.Second
	}
	tol := cfg.ClockJumpTolerance
	if tol <= 0 {
		tol = defaultClockJumpTolerance
	}
	logFn := cfg.LogFunc
	if logFn == nil {
		logFn = func(line string) {
			_, _ = fmt.Fprintln(os.Stderr, line)
		}
	}
	wall, mono := clk.Now()
	return &stallWatchdog{
		clock:               clk,
		tickInterval:        tick,
		diagnosticThreshold: diag,
		recoveryThreshold:   rec,
		clockJumpTolerance:  tol,
		probe:               cfg.Probe,
		logFn:               logFn,
		prevWall:            wall,
		prevMono:            mono,
		lastActivityMono:    mono,
		stopCh:              make(chan struct{}),
		doneCh:              make(chan struct{}),
	}
}

// TouchActivity 记录一次真实在线活动，重置静默基准与单窗口诊断去重位。
func (w *stallWatchdog) TouchActivity() {
	if w == nil {
		return
	}
	wall, mono := w.clock.Now()
	w.mu.Lock()
	w.prevWall = wall
	w.prevMono = mono
	w.lastActivityMono = mono
	w.diagLogged = false
	w.mu.Unlock()
}

// ResetForNextAttempt 在开启下一轮自动恢复续跑前重置触发状态与静默基准。
func (w *stallWatchdog) ResetForNextAttempt() {
	if w == nil {
		return
	}
	wall, mono := w.clock.Now()
	w.mu.Lock()
	w.prevWall = wall
	w.prevMono = mono
	w.lastActivityMono = mono
	w.diagLogged = false
	w.recoveryTriggered = false
	w.mu.Unlock()
}

// Step 执行单次时钟跳变检测、120s 标量静默诊断以及三道安全门禁判定。
func (w *stallWatchdog) Step() stallAction {
	if w == nil || w.probe == nil {
		return stallActionNone
	}
	wall, mono := w.clock.Now()

	w.mu.Lock()
	wallDelta := wall.Sub(w.prevWall)
	monoDelta := mono - w.prevMono
	w.prevWall = wall
	w.prevMono = mono

	// 系统休眠/唤醒（wallDelta 远超 monoDelta）、进程挂起恢复或系统时间回拨时，立刻重算静默基准防误杀。
	wallMonoSkew := wallDelta - monoDelta
	if wallMonoSkew > w.clockJumpTolerance || wallDelta < -w.clockJumpTolerance || monoDelta > 2*w.tickInterval+w.clockJumpTolerance {
		w.lastActivityMono = mono
		w.diagLogged = false
		w.mu.Unlock()
		st := w.probe()
		w.logFn(fmt.Sprintf(
			"[%s] stall_watchdog clock_jump_rebased engine=%s wallDeltaMs=%d monoDeltaMs=%d",
			PluginID, st.EngineID, wallDelta.Milliseconds(), monoDelta.Milliseconds(),
		))
		return stallActionNone
	}

	quiet := mono - w.lastActivityMono
	if quiet < 0 {
		quiet = 0
		w.lastActivityMono = mono
	}
	alreadyDiag := w.diagLogged
	alreadyTriggered := w.recoveryTriggered
	w.mu.Unlock()

	if quiet < w.diagnosticThreshold && quiet < w.recoveryThreshold {
		return stallActionNone
	}

	st := w.probe()
	if st.Cancelled {
		return stallActionNone
	}
	skip := evaluateStallSkipReason(st)

	if quiet >= w.diagnosticThreshold && !alreadyDiag {
		w.mu.Lock()
		if !w.diagLogged {
			w.diagLogged = true
			w.mu.Unlock()
			w.logFn(formatStallDiagnosticLine(st, quiet, skip))
		} else {
			w.mu.Unlock()
		}
	}

	if quiet < w.recoveryThreshold || alreadyTriggered {
		return stallActionNone
	}
	if skip == stallSkipNone {
		w.mu.Lock()
		if w.recoveryTriggered {
			w.mu.Unlock()
			return stallActionNone
		}
		w.recoveryTriggered = true
		w.mu.Unlock()
		return stallActionTriggerRecovery
	}
	if skip == stallSkipBudgetExhausted {
		w.mu.Lock()
		if w.recoveryTriggered {
			w.mu.Unlock()
			return stallActionNone
		}
		w.recoveryTriggered = true
		w.mu.Unlock()
		return stallActionBudgetExhausted
	}
	return stallActionNone
}

// Start 启动后台周期检查循环，触发动作时异步调用 onTrigger，并在 ctx 取消或 Stop 时干净退出。
func (w *stallWatchdog) Start(ctx context.Context, onTrigger func(stallAction)) {
	if w == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		defer close(w.doneCh)
		ticker := time.NewTicker(w.tickInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-w.stopCh:
				return
			case <-ticker.C:
				act := w.Step()
				if act != stallActionNone && onTrigger != nil {
					onTrigger(act)
				}
			}
		}
	}()
}

// Stop 幂等停止看门狗循环并等待后台协程退出。
func (w *stallWatchdog) Stop() {
	if w == nil {
		return
	}
	w.stopOnce.Do(func() {
		close(w.stopCh)
	})
	<-w.doneCh
}

func evaluateStallSkipReason(st stallProbeState) stallSkipReason {
	if !st.RecoveryEnabled {
		return stallSkipDisabled
	}
	if st.EngineID != presets.EngineAntigravity {
		return stallSkipUnsupportedEngine
	}
	if st.Replaying {
		return stallSkipReplaying
	}
	if st.HasFatalOrVerif || st.Cancelled {
		return stallSkipTerminalState
	}
	if st.InFlightPrompts > 1 {
		return stallSkipMultiPrompt
	}
	if st.WriteState.InFlight {
		return stallSkipWriteInFlight
	}
	if st.ActiveToolCount > 0 {
		return stallSkipActiveTool
	}
	if st.PendingPermissions > 0 || st.PendingElicitations > 0 {
		return stallSkipPendingInteract
	}
	if st.BackgroundScope != "" && st.BackgroundScope != antigravity.BackgroundGuardNone {
		return stallSkipBackgroundTask
	}
	if st.AttemptsUsed >= st.MaxRetries {
		return stallSkipBudgetExhausted
	}
	return stallSkipNone
}

// formatStallDiagnosticLine 严格只输出纯标量诊断字段，绝不写入正文、工具入出参、路径或令牌。
func formatStallDiagnosticLine(st stallProbeState, quiet time.Duration, skip stallSkipReason) string {
	bgScope := st.BackgroundScope
	if bgScope == "" {
		bgScope = antigravity.BackgroundGuardNone
	}
	writeAgeMs := int64(0)
	if st.WriteState.InFlight && !st.WriteState.StartedAt.IsZero() {
		writeAgeMs = max(int64(0), time.Since(st.WriteState.StartedAt).Milliseconds())
	}
	skipStr := string(skip)
	if skipStr == "" {
		skipStr = "eligible"
	}
	return fmt.Sprintf(
		"[%s] stall_diagnostic engine=%s quietMs=%d activeToolCount=%d backgroundGuardScope=%s pendingInteraction=%t writeInFlight=%t writeAgeMs=%d inFlightPrompts=%d recoveryEnabled=%t skipReason=%s",
		PluginID,
		st.EngineID,
		quiet.Milliseconds(),
		st.ActiveToolCount,
		bgScope,
		st.PendingPermissions > 0 || st.PendingElicitations > 0,
		st.WriteState.InFlight,
		writeAgeMs,
		st.InFlightPrompts,
		st.RecoveryEnabled,
		skipStr,
	)
}

func stallBackoffDuration(custom []time.Duration, attempt int) time.Duration {
	delays := custom
	if len(delays) == 0 {
		delays = defaultSSEStallBackoffs
	}
	idx := attempt - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(delays) {
		idx = len(delays) - 1
	}
	return delays[idx]
}
