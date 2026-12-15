//go:build !windows

// proc_unix.go 实现 Unix 平台的直跑子进程装配与信号控制：
// 刻意不设置嵌套 Setpgid，确保 CLI 共享宿主 DirectLauncher 建立的单进程组，防止插件崩溃时残留孤儿进程。
package enginekit

import (
	"os"
	"os/exec"
	"syscall"
)

func buildDirectExecCmd(binaryPath string, args []string) (*exec.Cmd, error) {
	return exec.Command(binaryPath, args...), nil
}

// configureDirectProcAttr 保持子进程继承父插件进程组（严禁设 Setpgid: true），
// 由宿主 DirectLauncher 在插件崩溃、停用或退出时按 -pgid 一次性回收整棵子进程树。
func configureDirectProcAttr(_ *exec.Cmd) {}

type procPlatformState struct{}

func attachProcessTree(_ *exec.Cmd) procPlatformState { return procPlatformState{} }

func releaseProcessTree(_ *procPlatformState) {}

func signalGraceful(proc *os.Process) error {
	return proc.Signal(syscall.SIGTERM)
}

func signalKill(proc *os.Process, _ *procPlatformState) error {
	return proc.Signal(syscall.SIGKILL)
}
