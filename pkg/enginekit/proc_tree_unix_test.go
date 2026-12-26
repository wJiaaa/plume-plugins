//go:build !windows

// proc_tree_unix_test.go 验证 Unix 平台子孙进程差集清理的信号顺序（先 SIGTERM、超时补 SIGKILL）与基线门禁。
package enginekit

import (
	"context"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestKillNewDescendantsUnixSignalsBottomUpAndRespectsBaseline(t *testing.T) {
	var (
		mu      sync.Mutex
		signals []struct {
			pid int
			sig syscall.Signal
		}
		alive = map[int]bool{200: true, 300: true, 400: true}
	)

	procTreeHookMu.Lock()
	origList, origSig, origAlive := listUnixProcFn, sendUnixSigFn, aliveUnixPIDFn
	listUnixProcFn = func(_ context.Context) ([]ProcessEntry, error) {
		return []ProcessEntry{
			{PID: 100, PPID: 1},
			{PID: 200, PPID: 100},
			{PID: 300, PPID: 200},
			{PID: 400, PPID: 300},
		}, nil
	}
	sendUnixSigFn = func(pid int, sig syscall.Signal) error {
		mu.Lock()
		defer mu.Unlock()
		signals = append(signals, struct {
			pid int
			sig syscall.Signal
		}{pid: pid, sig: sig})
		// 模拟 400 响应 SIGTERM 退出，300 拒绝 SIGTERM 需升级 SIGKILL。
		if pid == 400 && sig == syscall.SIGTERM {
			alive[400] = false
		}
		if sig == syscall.SIGKILL {
			alive[pid] = false
		}
		return nil
	}
	aliveUnixPIDFn = func(pid int) bool {
		mu.Lock()
		defer mu.Unlock()
		return alive[pid]
	}
	procTreeHookMu.Unlock()
	t.Cleanup(func() {
		procTreeHookMu.Lock()
		listUnixProcFn, sendUnixSigFn, aliveUnixPIDFn = origList, origSig, origAlive
		procTreeHookMu.Unlock()
	})

	// 200 是回合前既有子进程；300、400 是本轮新派生子孙进程。
	baseline := map[int]struct{}{200: {}}
	killed := KillNewDescendants(100, baseline, 30*time.Millisecond)
	if killed != 2 {
		t.Fatalf("KillNewDescendants = %d, want 2", killed)
	}

	mu.Lock()
	got := append([]struct {
		pid int
		sig syscall.Signal
	}(nil), signals...)
	mu.Unlock()

	want := []struct {
		pid int
		sig syscall.Signal
	}{
		{pid: 400, sig: syscall.SIGTERM},
		{pid: 300, sig: syscall.SIGTERM},
		{pid: 300, sig: syscall.SIGKILL},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("signals = %+v, want %+v", got, want)
	}
	if !alive[200] {
		t.Fatal("baseline process 200 must not be terminated")
	}
}
