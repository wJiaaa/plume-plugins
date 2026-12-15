//go:build windows

// proc_windows.go 实现 Windows 平台的直跑子进程装配、.cmd/.bat 安全 cmd.exe 命令行转义与隐窗控制：
// 刻意不设置 CREATE_BREAKAWAY_FROM_JOB，确保子进程自动归属宿主 DirectLauncher 的 JobObject。
package enginekit

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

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

func signalGraceful(_ *os.Process) error {
	// Windows 无 POSIX SIGTERM，优雅关闭依赖 CloseStdin + 等待宽限期，超时后由 Kill 强杀。
	return nil
}

func signalKill(proc *os.Process) error {
	return proc.Kill()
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
