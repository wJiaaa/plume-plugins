//go:build windows

// proc_windows.go 仅依赖纯标准库 syscall 调用 kernel32.dll Job Object（JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE），
// 在 Windows 全架构实现隐藏控制台窗口与单命令超时/取消/插件崩溃全进程树回收。
package hooks

import (
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	winCreateNoWindow                  = 0x08000000
	winProcessSetQuota                 = 0x0100
	winProcessTerminate                = 0x0001
	winJobObjectExtendedLimitInfoClass = 9
	winJobObjectLimitKillOnJobClose    = 0x00002000
)

var (
	modKernel32                 = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW        = modKernel32.NewProc("CreateJobObjectW")
	procSetInformationJobObject = modKernel32.NewProc("SetInformationJobObject")
	procAssignProcessToJobObj   = modKernel32.NewProc("AssignProcessToJobObject")
	procTerminateJobObject      = modKernel32.NewProc("TerminateJobObject")
)

type winJobObjectBasicLimitInformation struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	_                       uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	_                       uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

type winIOCounters struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

type winJobObjectExtendedLimitInformation struct {
	BasicLimitInformation winJobObjectBasicLimitInformation
	IoInfo                winIOCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

type trackedProcess struct {
	mu     sync.Mutex
	job    syscall.Handle
	proc   *os.Process
	closed bool
}

func startTrackedProcess(cmd *exec.Cmd, waitDelay time.Duration) (*trackedProcess, error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= winCreateNoWindow
	if waitDelay <= 0 {
		waitDelay = defaultHookWaitDelay
	}
	cmd.WaitDelay = waitDelay

	job, jobErr := createKillOnCloseJob()
	tp := &trackedProcess{
		job:    job,
		closed: jobErr != nil || job == 0,
	}
	cmd.Cancel = func() error {
		tp.Kill()
		return nil
	}
	if err := cmd.Start(); err != nil {
		tp.Close()
		return nil, err
	}
	tp.mu.Lock()
	tp.proc = cmd.Process
	jobHandle := tp.job
	jobOpen := !tp.closed && jobHandle != 0
	tp.mu.Unlock()

	if cmd.Process != nil && jobOpen {
		if ph, err := syscall.OpenProcess(winProcessSetQuota|winProcessTerminate, false, uint32(cmd.Process.Pid)); err == nil {
			_, _, _ = procAssignProcessToJobObj.Call(uintptr(jobHandle), uintptr(ph))
			_ = syscall.CloseHandle(ph)
		}
	}
	return tp, nil
}

func (p *trackedProcess) Kill() {
	if p == nil {
		return
	}
	p.mu.Lock()
	job := p.job
	closed := p.closed
	proc := p.proc
	if !closed && job != 0 {
		p.closed = true
		p.job = 0
	}
	p.mu.Unlock()

	if !closed && job != 0 {
		_, _, _ = procTerminateJobObject.Call(uintptr(job), 1)
		_ = syscall.CloseHandle(job)
		return
	}
	if proc != nil {
		_ = proc.Kill()
	}
}

func (p *trackedProcess) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	job := p.job
	closed := p.closed
	if !closed && job != 0 {
		p.closed = true
		p.job = 0
	}
	p.mu.Unlock()
	if !closed && job != 0 {
		_ = syscall.CloseHandle(job)
	}
}

func createKillOnCloseJob() (syscall.Handle, error) {
	r1, _, e1 := procCreateJobObjectW.Call(0, 0)
	if r1 == 0 {
		if e1 != nil && e1 != syscall.Errno(0) {
			return 0, e1
		}
		return 0, syscall.EINVAL
	}
	job := syscall.Handle(r1)
	info := winJobObjectExtendedLimitInformation{
		BasicLimitInformation: winJobObjectBasicLimitInformation{
			LimitFlags: winJobObjectLimitKillOnJobClose,
		},
	}
	r2, _, e2 := procSetInformationJobObject.Call(
		uintptr(job),
		winJobObjectExtendedLimitInfoClass,
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
	)
	if r2 == 0 {
		_ = syscall.CloseHandle(job)
		if e2 != nil && e2 != syscall.Errno(0) {
			return 0, e2
		}
		return 0, syscall.EINVAL
	}
	return job, nil
}
