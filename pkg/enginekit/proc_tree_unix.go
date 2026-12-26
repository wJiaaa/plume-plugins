//go:build !windows

// proc_tree_unix.go 实现 Unix 平台的无 Shell 进程表采集、子孙进程基线快照、
// 差集孤儿命令清理与强杀阶段整棵子孙树递归收割。
package enginekit

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

const (
	unixPSListTimeout      = 2 * time.Second
	unixDescendantPollStep = 25 * time.Millisecond
)

var (
	procTreeHookMu sync.RWMutex
	listUnixProcFn = listUnixProcessesOS
	sendUnixSigFn  = sendUnixSignalOS
	aliveUnixPIDFn = isUnixPIDAliveOS
)

func listUnixProcessesOS(ctx context.Context) ([]ProcessEntry, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	tctx, cancel := context.WithTimeout(ctx, unixPSListTimeout)
	defer cancel()
	out, err := exec.CommandContext(tctx, "ps", "-eo", "pid=,ppid=").Output()
	if err != nil {
		return nil, err
	}
	return parseUnixPSOutput(string(out)), nil
}

func sendUnixSignalOS(pid int, sig syscall.Signal) error {
	if pid <= 0 {
		return nil
	}
	return syscall.Kill(pid, sig)
}

func isUnixPIDAliveOS(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func currentProcTreeHooks() (
	func(context.Context) ([]ProcessEntry, error),
	func(int, syscall.Signal) error,
	func(int) bool,
) {
	procTreeHookMu.RLock()
	defer procTreeHookMu.RUnlock()
	return listUnixProcFn, sendUnixSigFn, aliveUnixPIDFn
}

// SnapshotDescendantPIDs 采集 rootPID 当前全部子孙 PID 集合。
// 若 rootPID <= 0 或采集失败返回 nil（调用方应视为基线缺失而不执行差集强杀）。
func SnapshotDescendantPIDs(ctx context.Context, rootPID int) map[int]struct{} {
	if rootPID <= 0 {
		return nil
	}
	listFn, _, _ := currentProcTreeHooks()
	entries, err := listFn(ctx)
	if err != nil {
		return nil
	}
	desc := collectDescendantsBottomUp(entries, rootPID, os.Getpid())
	snap := make(map[int]struct{}, len(desc))
	for _, pid := range desc {
		snap[pid] = struct{}{}
	}
	return snap
}

// KillNewDescendants 清理 rootPID 下相对 baseline 新派生的子孙进程（自底向上 SIGTERM -> 宽限 -> SIGKILL）。
// baseline 为 nil 时安全跳过返回 0，防止基线缺失误杀既有常驻进程。
func KillNewDescendants(rootPID int, baseline map[int]struct{}, grace time.Duration) int {
	if rootPID <= 0 || baseline == nil {
		return 0
	}
	listFn, sigFn, aliveFn := currentProcTreeHooks()
	entries, err := listFn(context.Background())
	if err != nil {
		return 0
	}
	delta := diffDescendantPIDs(collectDescendantsBottomUp(entries, rootPID, os.Getpid()), baseline)
	if len(delta) == 0 {
		return 0
	}
	return terminateUnixPIDs(delta, grace, sigFn, aliveFn)
}

// killAllDescendants 在强杀单个受管子进程前同步收割其全部在世子孙进程。
func killAllDescendants(rootPID int, grace time.Duration) int {
	if rootPID <= 0 {
		return 0
	}
	listFn, sigFn, aliveFn := currentProcTreeHooks()
	entries, err := listFn(context.Background())
	if err != nil {
		return 0
	}
	desc := collectDescendantsBottomUp(entries, rootPID, os.Getpid())
	if len(desc) == 0 {
		return 0
	}
	return terminateUnixPIDs(desc, grace, sigFn, aliveFn)
}

func terminateUnixPIDs(
	pids []int,
	grace time.Duration,
	sigFn func(int, syscall.Signal) error,
	aliveFn func(int) bool,
) int {
	if len(pids) == 0 {
		return 0
	}
	targeted := make([]int, 0, len(pids))
	for _, pid := range pids {
		if pid <= 0 {
			continue
		}
		err := sigFn(pid, syscall.SIGTERM)
		if err == nil || !errors.Is(err, syscall.ESRCH) {
			targeted = append(targeted, pid)
		}
	}
	if len(targeted) == 0 {
		return 0
	}
	if grace > 0 {
		deadline := time.Now().Add(grace)
		for time.Now().Before(deadline) {
			anyAlive := false
			for _, pid := range targeted {
				if aliveFn(pid) {
					anyAlive = true
					break
				}
			}
			if !anyAlive {
				return len(targeted)
			}
			time.Sleep(unixDescendantPollStep)
		}
	}
	for _, pid := range targeted {
		if aliveFn(pid) {
			// 宽限期满后仍存活的后代进程直接升级 SIGKILL，已退场时忽略 ESRCH。
			_ = sigFn(pid, syscall.SIGKILL)
		}
	}
	return len(targeted)
}
