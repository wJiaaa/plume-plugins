//go:build windows

// proc_windows.go 在 Windows 平台以纯 Go 零 cgo 实现隐藏控制台、Job Object（KILL_ON_JOB_CLOSE）及 taskkill /T /F 进程树清理。
package transport

import (
	"fmt"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ConfigureProcessGroup 在 Windows 下隐藏控制台窗口并绑定 taskkill /T /F 取消清理。
func ConfigureProcessGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
	cmd.WaitDelay = 2 * time.Second
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		killCmd := exec.Command("taskkill", "/PID", strconv.Itoa(cmd.Process.Pid), "/T", "/F")
		killCmd.SysProcAttr = &syscall.SysProcAttr{
			HideWindow:    true,
			CreationFlags: windows.CREATE_NO_WINDOW,
		}
		// 进程可能已先退出，taskkill 失败不阻断后续 Process.Kill 兜底。
		_ = killCmd.Run()
		return cmd.Process.Kill()
	}
}

// ProcHandle 持有绑定了 KILL_ON_JOB_CLOSE 的 Windows Job Object 句柄。
type ProcHandle struct {
	mu        sync.Mutex
	job       windows.Handle
	closed    bool
	assignErr error
}

// Close 释放底层 Job Object 句柄。
func (h *ProcHandle) Close() {
	if h == nil {
		return
	}
	h.mu.Lock()
	if !h.closed && h.job != 0 {
		h.closed = true
		_ = windows.CloseHandle(h.job) // 句柄释放失败无额外恢复动作，进程退出后 OS 自动回收。
	}
	h.mu.Unlock()
}

// CleanupProcessGroup 在主进程退出后终止并关闭 Job Object 以清理残留子进程树。
func (h *ProcHandle) CleanupProcessGroup(cmd *exec.Cmd) error {
	var termErr error
	if h != nil {
		h.mu.Lock()
		if !h.closed && h.job != 0 {
			if err := windows.TerminateJobObject(h.job, 1); err != nil {
				termErr = err
			}
			h.closed = true
			_ = windows.CloseHandle(h.job) // 关闭已终止 Job 句柄，失败不影响终止语义。
		}
		h.mu.Unlock()
	}
	if termErr != nil && cmd != nil && cmd.Process != nil {
		return fmt.Errorf("terminate windows job object for pid %d: %w", cmd.Process.Pid, termErr)
	}
	return nil
}

// Kill 终止整个 Job Object 进程树并以 taskkill /T /F + Process.Kill 兜底。
func (h *ProcHandle) Kill(cmd *exec.Cmd, force bool) error {
	if h != nil {
		h.mu.Lock()
		if !h.closed && h.job != 0 {
			_ = windows.TerminateJobObject(h.job, 1) // Job 终止失败时由下方 taskkill /T /F 与 Process.Kill 兜底。
			h.closed = true
			_ = windows.CloseHandle(h.job) // 关闭 Job 句柄释放内核对象。
		}
		h.mu.Unlock()
	}
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	if force {
		killCmd := exec.Command("taskkill", "/PID", strconv.Itoa(cmd.Process.Pid), "/T", "/F")
		killCmd.SysProcAttr = &syscall.SysProcAttr{
			HideWindow:    true,
			CreationFlags: windows.CREATE_NO_WINDOW,
		}
		// 进程可能已先退出，忽略 taskkill 非零错误并继续 Process.Kill 兜底。
		_ = killCmd.Run()
	}
	return cmd.Process.Kill()
}

// StartWithProcessTree 启动子进程并立即将其纳入带 KILL_ON_JOB_CLOSE 的 Job Object。
func StartWithProcessTree(cmd *exec.Cmd) (*ProcHandle, error) {
	job, jobErr := createKillOnCloseJob()
	h := &ProcHandle{job: job, closed: jobErr != nil || job == 0, assignErr: jobErr}
	if !h.closed {
		origCancel := cmd.Cancel
		cmd.Cancel = func() error {
			h.mu.Lock()
			if !h.closed && h.job != 0 {
				_ = windows.TerminateJobObject(h.job, 1) // 尽力终止 Job，失败由 origCancel 的 taskkill 兜底。
				h.closed = true
				_ = windows.CloseHandle(h.job)
			}
			h.mu.Unlock()
			if origCancel != nil {
				return origCancel()
			}
			return nil
		}
	}
	if err := cmd.Start(); err != nil {
		h.Close()
		return nil, err
	}
	if cmd.Process != nil && !h.closed {
		ph, openErr := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
		if openErr != nil {
			// 子进程可能瞬退或受权限隔离限制：记录原因并释放空 Job 句柄，后续清理由 taskkill /T /F 兜底。
			h.mu.Lock()
			h.assignErr = fmt.Errorf("open process %d for job assignment: %w", cmd.Process.Pid, openErr)
			h.mu.Unlock()
			h.Close()
		} else {
			h.mu.Lock()
			var assignErr error
			if !h.closed && h.job != 0 {
				assignErr = windows.AssignProcessToJobObject(h.job, ph)
				if assignErr != nil {
					// 宿主已在嵌套限制 Job 中或子进程已退出时绑定会失败；释放未绑定 Job 句柄并保留错误记录，
					// 后续终止仍由 Kill/Cancel 中的 taskkill /T /F 进程树强杀兜底。
					h.assignErr = fmt.Errorf("assign process %d to job object: %w", cmd.Process.Pid, assignErr)
					h.closed = true
					_ = windows.CloseHandle(h.job)
					h.job = 0
				}
			}
			h.mu.Unlock()
			_ = windows.CloseHandle(ph) // 释放临时进程句柄。
		}
	}
	return h, nil
}

func createKillOnCloseJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, fmt.Errorf("create job object: %w", err)
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		_ = windows.CloseHandle(job)
		return 0, fmt.Errorf("set job limit: %w", err)
	}
	return job, nil
}
