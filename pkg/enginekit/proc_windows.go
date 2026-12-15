//go:build windows

// proc_windows.go 实现 Windows 平台的直跑子进程装配、.cmd/.bat 安全 cmd.exe 命令行转义与隐窗控制：
// 刻意不设置 CREATE_BREAKAWAY_FROM_JOB，确保子进程自动归属宿主 DirectLauncher 的 JobObject。
package enginekit

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	winJobObjectClassExtendedLimitInfo = 9
	winJobObjectLimitKillOnJobClose    = 0x00002000
	winProcessSetQuota                 = 0x0100
	winProcessTerminate                = 0x0001
	windowsTaskkillTimeout             = 5 * time.Second
)

var (
	winKernel32                  = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW         = winKernel32.NewProc("CreateJobObjectW")
	procSetInformationJobObject  = winKernel32.NewProc("SetInformationJobObject")
	procAssignProcessToJobObject = winKernel32.NewProc("AssignProcessToJobObject")
	procTerminateJobObject       = winKernel32.NewProc("TerminateJobObject")
)

type winJobObjectBasicLimitInformation struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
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

type procPlatformState struct {
	mu  sync.Mutex
	job syscall.Handle
}

func buildDirectExecCmd(binaryPath string, args []string) (*exec.Cmd, error) {
	if isWindowsBatchPath(binaryPath) {
		cmdExe, cmdLine, err := buildWindowsBatchCmdLine(os.Getenv("SystemRoot"), binaryPath, args)
		if err != nil {
			return nil, err
		}
		cmd := exec.Command(cmdExe)
		cmd.SysProcAttr = &syscall.SysProcAttr{
			HideWindow: true,
			CmdLine:    cmdLine,
		}
		return cmd, nil
	}
	return exec.Command(binaryPath, args...), nil
}

// configureDirectProcAttr 仅隐藏控制台窗口，不脱离宿主 JobObject，确保插件异常退出时子进程原子回收。
func configureDirectProcAttr(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
}

// attachProcessTree 为单个 Windows CLI 进程创建嵌套匿名 JobObject（绝不设 breakaway 标志），
// 确保 cmd.exe -> node.exe 等整棵孙进程树可被原子终止；嵌套绑定失败时优雅降级由 signalKill 走 taskkill /T /F 兜底。
func attachProcessTree(cmd *exec.Cmd) procPlatformState {
	if cmd == nil || cmd.Process == nil || cmd.Process.Pid <= 0 {
		return procPlatformState{}
	}
	job, err := createNestedKillOnCloseJob()
	if err != nil {
		return procPlatformState{}
	}
	procHandle, err := syscall.OpenProcess(winProcessSetQuota|winProcessTerminate, false, uint32(cmd.Process.Pid))
	if err != nil {
		// 打开进程句柄失败时立即释放刚创建的 JobObject，防句柄泄漏。
		_ = syscall.CloseHandle(job)
		return procPlatformState{}
	}
	defer func() {
		// 进程句柄仅用于 AssignProcessToJobObject，完成后立即关闭。
		_ = syscall.CloseHandle(procHandle)
	}()

	r1, _, _ := procAssignProcessToJobObject.Call(uintptr(job), uintptr(procHandle))
	if r1 == 0 {
		// 嵌套绑定受限时释放 JobObject，强杀阶段回退 taskkill /PID <pid> /T /F。
		_ = syscall.CloseHandle(job)
		return procPlatformState{}
	}
	return procPlatformState{job: job}
}

func createNestedKillOnCloseJob() (syscall.Handle, error) {
	r1, _, callErr := procCreateJobObjectW.Call(0, 0)
	if r1 == 0 {
		return 0, callErr
	}
	job := syscall.Handle(r1)
	info := winJobObjectExtendedLimitInformation{}
	// 仅设 KILL_ON_JOB_CLOSE，刻意不设 BREAKAWAY，保持受控于宿主 DirectLauncher 外层 JobObject。
	info.BasicLimitInformation.LimitFlags = winJobObjectLimitKillOnJobClose
	ok, _, setErr := procSetInformationJobObject.Call(
		uintptr(job),
		uintptr(winJobObjectClassExtendedLimitInfo),
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
	)
	if ok == 0 {
		_ = syscall.CloseHandle(job)
		return 0, setErr
	}
	return job, nil
}

func releaseProcessTree(state *procPlatformState) {
	if state == nil {
		return
	}
	state.mu.Lock()
	job := state.job
	state.job = 0
	state.mu.Unlock()
	if job != 0 {
		// 进程已退出后关闭嵌套 JobObject 句柄，避免内核对象泄漏并顺带清扫残留孙进程。
		_ = syscall.CloseHandle(job)
	}
}

func signalGraceful(_ *os.Process) error {
	// Windows 无 POSIX SIGTERM，优雅关闭依赖 CloseStdin + 等待宽限期，超时后由 Kill 强杀。
	return nil
}

// signalKill 优先通过嵌套 JobObject 原子终止整棵孙进程树；若未绑定或失败，则降级执行 taskkill /PID <pid> /T /F 与 proc.Kill。
func signalKill(proc *os.Process, state *procPlatformState) error {
	if state != nil {
		state.mu.Lock()
		job := state.job
		state.job = 0
		state.mu.Unlock()
		if job != 0 {
			r1, _, _ := procTerminateJobObject.Call(uintptr(job), 1)
			_ = syscall.CloseHandle(job)
			if r1 != 0 {
				return nil
			}
		}
	}
	if proc != nil && proc.Pid > 0 {
		runWindowsTaskkillTree(os.Getenv("SystemRoot"), proc.Pid)
	}
	if proc == nil {
		return nil
	}
	return proc.Kill()
}

func runWindowsTaskkillTree(systemRoot string, pid int) {
	root := strings.TrimRight(strings.TrimSpace(systemRoot), `\/`)
	if root == "" {
		root = `C:\Windows`
	}
	taskkill := root + `\System32\taskkill.exe`
	ctx, cancel := context.WithTimeout(context.Background(), windowsTaskkillTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, taskkill, "/PID", strconv.Itoa(pid), "/T", "/F")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	// taskkill 属强杀兜底，目标进程已提前退出时会返回非零退出码，忽略其错误并由后续 proc.Kill 兜底。
	_ = cmd.Run()
}

func isWindowsBatchPath(p string) bool {
	lower := strings.ToLower(strings.TrimSpace(p))
	return len(lower) > 4 && (strings.HasSuffix(lower, ".cmd") || strings.HasSuffix(lower, ".bat"))
}

func buildWindowsBatchCmdLine(systemRoot, binaryPath string, args []string) (string, string, error) {
	if strings.ContainsAny(binaryPath, "\x00\r\n\"") {
		return "", "", errors.New("enginekit: windows batch path contains forbidden character")
	}
	root := strings.TrimRight(strings.TrimSpace(systemRoot), `\/`)
	if root == "" {
		root = `C:\Windows`
	}
	cmdExe := root + `\System32\cmd.exe`
	if strings.ContainsAny(cmdExe, "\x00\r\n\"") {
		return "", "", errors.New("enginekit: invalid SystemRoot for cmd.exe")
	}
	quotedBin, err := quoteWindowsBatchArg(binaryPath, true)
	if err != nil {
		return "", "", err
	}
	var inner strings.Builder
	inner.WriteString(quotedBin)
	for _, arg := range args {
		q, qerr := quoteWindowsBatchArg(arg, false)
		if qerr != nil {
			return "", "", qerr
		}
		inner.WriteByte(' ')
		inner.WriteString(q)
	}
	return cmdExe, `"` + cmdExe + `" /d /s /c "` + inner.String() + `"`, nil
}

func quoteWindowsBatchArg(arg string, forceQuote bool) (string, error) {
	if strings.ContainsAny(arg, "\x00\r\n") {
		return "", errors.New("enginekit: windows batch arg contains forbidden control character")
	}
	if arg == "" {
		return `""`, nil
	}
	if !forceQuote && isSafeUnquotedBatchArg(arg) {
		return arg, nil
	}
	var b strings.Builder
	inQuote := false
	backslashes := 0
	openQuote := func() {
		if !inQuote {
			b.WriteByte('"')
			inQuote = true
		}
	}
	closeQuote := func() {
		if inQuote {
			for i := 0; i < backslashes; i++ {
				b.WriteString(`\\`)
			}
			backslashes = 0
			b.WriteByte('"')
			inQuote = false
		}
	}
	flushBackslashes := func() {
		for i := 0; i < backslashes; i++ {
			b.WriteByte('\\')
		}
		backslashes = 0
	}
	for i := 0; i < len(arg); i++ {
		c := arg[i]
		switch c {
		case '\\':
			openQuote()
			backslashes++
		case '"':
			openQuote()
			for j := 0; j < backslashes; j++ {
				b.WriteString(`\\`)
			}
			backslashes = 0
			b.WriteString(`""`)
		case '%':
			// 在引号外转义 ^% 阻断 cmd.exe 的环境变量展开。
			closeQuote()
			b.WriteString(`^%`)
		default:
			openQuote()
			flushBackslashes()
			b.WriteByte(c)
		}
	}
	closeQuote()
	return b.String(), nil
}

func isSafeUnquotedBatchArg(arg string) bool {
	if strings.HasSuffix(arg, `\`) {
		return false
	}
	for i := 0; i < len(arg); i++ {
		c := arg[i]
		ok := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '_' || c == '-' || c == '.' || c == '/' || c == '\\' || c == ':' || c == '@' || c == '+'
		if !ok {
			return false
		}
	}
	return true
}
