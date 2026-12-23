//go:build !windows

// proc_unix.go 在 Unix 平台为 LSP 子进程设置独立进程组与进程组强杀，防止子孙进程残留僵尸进程。
package transport

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// ConfigureProcessGroup 为子进程设置独立进程组并绑定 SIGKILL 取消清理。
func ConfigureProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 2 * time.Second
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return err
	}
}

// ProcHandle 持有跨平台子进程树控制句柄。
type ProcHandle struct{}

// StartWithProcessTree 启动进程并返回可终止整个子进程树的句柄。
func StartWithProcessTree(cmd *exec.Cmd) (*ProcHandle, error) {
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &ProcHandle{}, nil
}

// Kill 向整个进程组发送 SIGTERM 或 SIGKILL。
func (h *ProcHandle) Kill(cmd *exec.Cmd, force bool) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	sig := syscall.SIGTERM
	if force {
		sig = syscall.SIGKILL
	}
	err := syscall.Kill(-cmd.Process.Pid, sig)
	if err == nil || errors.Is(err, syscall.ESRCH) {
		return nil
	}
	// 因为 macOS 对已成僵尸状态的进程组调用 kill(-pgid, sig) 会返回 EPERM，所以回退直发子进程信号确认回收结果。
	if pErr := cmd.Process.Signal(sig); pErr == nil || errors.Is(pErr, os.ErrProcessDone) || errors.Is(pErr, syscall.ESRCH) {
		return nil
	}
	return err
}

// CleanupProcessGroup 在主进程退出后补发一次进程组 SIGKILL 清理孤儿子进程，并忽略 ESRCH。
func (h *ProcHandle) CleanupProcessGroup(cmd *exec.Cmd) error {
	return h.Kill(cmd, true)
}

// Close 释放句柄关联的平台资源（Unix 下为空操作）。
func (h *ProcHandle) Close() {}
