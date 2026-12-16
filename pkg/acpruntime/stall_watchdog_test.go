package acpruntime

import (
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeWatchdogClock struct {
	mu   sync.Mutex
	wall time.Time
	mono time.Duration
}

func (c *fakeWatchdogClock) Now() (time.Time, time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wall, c.mono
}

func (c *fakeWatchdogClock) Advance(wallDelta, monoDelta time.Duration) {
	c.mu.Lock()
	c.wall = c.wall.Add(wallDelta)
	c.mono += monoDelta
	c.mu.Unlock()
}

func TestStallWatchdogAndBackgroundGuard(t *testing.T) {
	clk := &fakeWatchdogClock{wall: time.Unix(1700000000, 0)}
	var logs []string
	probeState := stallProbeState{
		EngineID:         "antigravity",
		SupportsRecovery: true,
		RecoveryEnabled:  true,
		MaxRetries:       2,
	}
	w := newStallWatchdog(stallWatchdogConfig{
		PluginID:            "com.plumeai.antigravity",
		Clock:               clk,
		TickInterval:        5 * time.Second,
		DiagnosticThreshold: 120 * time.Second,
		RecoveryThreshold:   180 * time.Second,
		Probe:               func() stallProbeState { return probeState },
		LogFunc:             func(line string) { logs = append(logs, line) },
	})

	// 1. 休眠唤醒时钟跳变必须重算静默基准，不触发误恢复。
	clk.Advance(300*time.Second, 5*time.Second)
	if act := w.Step(); act != stallActionNone {
		t.Fatalf("expected clock jump rebase to return none, got %v", act)
	}
	if len(logs) == 0 || !strings.Contains(logs[0], "clock_jump_rebased") {
		t.Fatalf("expected clock_jump_rebased log, got %v", logs)
	}

	// 2. 不支持 SSE 自动恢复的引擎仅写诊断日志，不触发恢复。
	probeState.SupportsRecovery = false
	for i := 0; i < 40; i++ {
		clk.Advance(5*time.Second, 5*time.Second)
		if act := w.Step(); act != stallActionNone {
			t.Fatalf("unsupported engine must not trigger recovery, got %v", act)
		}
	}

	// 3. 后台任务保护生效时禁止触发自动恢复。
	w.ResetForNextAttempt()
	guard := NewBackgroundTaskGuard()
	guard.ObserveToolEvent("s1", BackgroundGuardEvent{
		ToolCallID:        "c1",
		RawToolName:       "run_command",
		CanonicalToolName: "bash",
		RawInput:          map[string]any{"IsDaemon": true},
	})
	if guard.Scope("s1") != BackgroundGuardTransport {
		t.Fatalf("expected transport scope, got %v", guard.Scope("s1"))
	}
	probeState.SupportsRecovery = true
	probeState.BackgroundScope = guard.Scope("s1")
	for i := 0; i < 40; i++ {
		clk.Advance(5*time.Second, 5*time.Second)
		if act := w.Step(); act != stallActionNone {
			t.Fatalf("active transport background guard must block recovery, got %v", act)
		}
	}

	// 4. 清除保护后到达阈值正常触发自动恢复。
	guard.ClearSession("s1")
	probeState.BackgroundScope = guard.Scope("s1")
	w.ResetForNextAttempt()
	triggered := false
	for i := 0; i < 40; i++ {
		clk.Advance(5*time.Second, 5*time.Second)
		if act := w.Step(); act == stallActionTriggerRecovery {
			triggered = true
			break
		}
	}
	if !triggered {
		t.Fatal("expected stallActionTriggerRecovery after threshold")
	}
}
