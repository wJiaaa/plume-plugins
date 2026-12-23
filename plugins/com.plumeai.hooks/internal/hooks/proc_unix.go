//go:build !windows

// proc_unix.go 在 Unix 平台保持子进程继承插件进程组（确保宿主 -pgid 强杀全树零逃逸），
// 并在单条命令超时、OpCancel 或 OnShutdown 时沿 PID 血缘递归冻结并强杀整个子孙进程树。
package hooks

import (
	"errors"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

type trackedProcess struct {
	mu     sync.Mutex
	pid    int
	killed bool
}

func startTrackedProcess(cmd *exec.Cmd, waitDelay time.Duration) (*trackedProcess, error) {
	configurePlatformProcAttr(cmd)
	if waitDelay <= 0 {
		waitDelay = defaultHookWaitDelay
	}
	cmd.WaitDelay = waitDelay

	tp := &trackedProcess{}
	cmd.Cancel = func() error {
		tp.Kill()
		return nil
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	tp.mu.Lock()
	if cmd.Process != nil {
		tp.pid = cmd.Process.Pid
	}
	tp.mu.Unlock()
	return tp, nil
}

func (p *trackedProcess) Kill() {
	if p == nil {
		return
	}
	p.mu.Lock()
	pid := p.pid
	if pid <= 0 || p.killed {
		p.mu.Unlock()
		return
	}
	p.killed = true
	p.mu.Unlock()

	killUnixProcessTree(pid)
}

func (p *trackedProcess) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.pid = 0
	p.mu.Unlock()
}

// killUnixProcessTree 先冻结目标根进程及其已知子孙防止继续 fork 逃逸，再二次扫描并自底向上 SIGKILL 全树，
// 不触碰同进程组内的插件主进程或兄弟钩子进程。
func killUnixProcessTree(rootPID int) {
	if rootPID <= 0 {
		return
	}
	_ = syscall.Kill(rootPID, syscall.SIGSTOP)
	firstWave := collectDescendantPIDs(rootPID)
	for _, pid := range firstWave {
		_ = syscall.Kill(pid, syscall.SIGSTOP)
	}
	// 冻结后再扫描一次以捕获冻结瞬间新派生的孙进程。
	all := collectDescendantPIDs(rootPID)
	seen := make(map[int]struct{}, len(firstWave)+len(all)+1)
	targets := make([]int, 0, len(firstWave)+len(all)+1)
	for _, pid := range all {
		if _, dup := seen[pid]; !dup && pid > 0 && pid != rootPID {
			seen[pid] = struct{}{}
			targets = append(targets, pid)
		}
	}
	for _, pid := range firstWave {
		if _, dup := seen[pid]; !dup && pid > 0 && pid != rootPID {
			seen[pid] = struct{}{}
			targets = append(targets, pid)
		}
	}
	for i := len(targets) - 1; i >= 0; i-- {
		if err := syscall.Kill(targets[i], syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			_ = err
		}
	}
	_ = syscall.Kill(rootPID, syscall.SIGKILL)
}
