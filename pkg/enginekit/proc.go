// Package enginekit 提供面向可信直跑外部 CLI 智能体引擎插件（ACP、Codex、Pi 等）的 L1 通用底座：
// 原生直跑子进程与二进制解析、单飞进程池、纯 Go MCP Stdio 桥、会话存储与 state.sync 清理、
// 提示词拼装与动作路由、带 Force 穿透的模型目录缓存以及标准原生设置页/配额表盘构建器。
//
// proc.go 定义原生直跑进程契约（Process / DirectProcess / ProcessSpec）与生命周期控制。
package enginekit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	// TempDirArgPlaceholder 是启用 IsolatedTempDir 后可在 ProcessSpec.Args 中使用的临时目录占位符。
	TempDirArgPlaceholder = "${PLUME_TEMP_DIR}"

	// BinarySearchHint 受控根锚点常量（与 Plume pluginapi.SearchHintRoot 保持同值）。
	SearchHintRootHome         = "home"
	SearchHintRootPath         = "path"
	SearchHintRootApplications = "applications"
	SearchHintRootAppData      = "appData"
	SearchHintRootLocalAppData = "localAppData"
	SearchHintRootProgramFiles = "programFiles"
	SearchHintRootOpt          = "opt"
	SearchHintRootUsrLocal     = "usrLocal"

	maxTempDirSeedFiles = 16
	maxTempDirSeedBytes = 256 * 1024
)

// ResolveResult 描述外部 CLI 可执行文件探测结果、文件指纹与环境诊断信息。
type ResolveResult struct {
	Found       bool   `json:"found"`
	Path        string `json:"path,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	SSHEnvVar   string `json:"sshEnvVar,omitempty"`
	Platform    string `json:"platform,omitempty"`
}

// BinarySearchHint 描述在受控根锚点内定位外部 CLI 可执行文件的声明式搜索提示。
type BinarySearchHint struct {
	Root    string `json:"root"`
	OS      string `json:"os,omitempty"`
	Subpath string `json:"subpath,omitempty"`
	Glob    string `json:"glob,omitempty"`
}

// TempDirSeedFile 描述启用 IsolatedTempDir 时需只读复制到隔离临时目录的单个最小配置/凭据小文件。
type TempDirSeedFile struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

// ProcessSpec 描述直跑外部 CLI 子进程的启动参数、工作目录、环境覆盖与隔离临时目录配置。
type ProcessSpec struct {
	Binary           string
	OverridePath     string
	SearchHints      []BinarySearchHint
	Args             []string
	CWD              string
	IsolatedTempDir  bool              // 为探测与标题生成创建独立隔离临时目录
	TempDirEnvKey    string            // 如 HOME / ANTIGRAVITY_HOME 隔离配置与状态
	TempDirSeedFiles []TempDirSeedFile // 只读复制必要最小认证小文件
	Env              map[string]string
	StripEnv         []string
}

// Process 抽象持有原生 stdio 管道与生命周期控制的直跑子进程句柄，便于生产实现与单测假进程注入。
type Process interface {
	Stdin() io.WriteCloser
	Stdout() io.ReadCloser
	Stderr() io.ReadCloser
	PID() int
	ResolvedCWD() string
	TempDir() string
	Wait() error
	CloseStdin() error
	Terminate(grace time.Duration) error
	Kill() error
}

// DirectProcess 是基于原生 os/exec 与 OS 管道的 Process 生产实现。
// Unix 侧刻意不设嵌套 Setpgid，使 CLI 继承宿主 DirectLauncher 为插件创建的单进程组；
// Windows 侧子进程自动归属宿主 JobObject，确保插件崩溃/禁用时整棵子进程树原子回收。
type DirectProcess struct {
	cmd         *exec.Cmd
	pid         int
	resolvedCWD string
	tempDir     string
	stdin       *onceCloseWriteCloser
	stdout      io.ReadCloser
	stderr      io.ReadCloser

	waitDone chan struct{}
	waitErr  error

	platform procPlatformState

	cleanupMu   sync.Mutex
	cleanupDirs []string
}

type onceCloseWriteCloser struct {
	w    io.WriteCloser
	once sync.Once
	err  error
}

func (o *onceCloseWriteCloser) Write(p []byte) (int, error) { return o.w.Write(p) }

func (o *onceCloseWriteCloser) Close() error {
	o.once.Do(func() { o.err = o.w.Close() })
	return o.err
}

// SpawnDirectProcess 按 ProcessSpec 解析可执行文件、净化环境、准备隔离目录并拉起原生子进程。
// ctx 仅作用于启动前解析与准备阶段，不会绑定到长生命周期子进程本身。
func SpawnDirectProcess(ctx context.Context, spec ProcessSpec) (Process, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateProcessSpec(spec); err != nil {
		return nil, err
	}

	resolved, err := ResolveBinary(ctx, ResolveBinarySpec{
		Binary:       spec.Binary,
		OverridePath: spec.OverridePath,
		SearchHints:  spec.SearchHints,
	})
	if err != nil {
		return nil, err
	}
	if !resolved.Found {
		name := strings.TrimSpace(spec.Binary)
		if name == "" {
			name = strings.TrimSpace(spec.OverridePath)
		}
		return nil, fmt.Errorf("enginekit: binary %q not found", name)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var cleanupDirs []string
	succeeded := false
	defer func() {
		if !succeeded {
			removeDirsBestEffort(cleanupDirs)
		}
	}()

	resolvedCWD, createdCWD, err := prepareDirectCWD(spec.CWD)
	if err != nil {
		return nil, err
	}
	if createdCWD != "" {
		cleanupDirs = append(cleanupDirs, createdCWD)
	}

	tempDir := ""
	if spec.IsolatedTempDir {
		tmp, mkErr := createPrivateTempDir("plume-enginekit-tmp-*")
		if mkErr != nil {
			return nil, fmt.Errorf("enginekit: create isolated temp dir: %w", mkErr)
		}
		tempDir = tmp
		cleanupDirs = append(cleanupDirs, tmp)
		if err := seedIsolatedTempDir(tempDir, spec.TempDirSeedFiles); err != nil {
			return nil, err
		}
	}

	effectiveArgs, err := expandTempDirArgs(spec.Args, tempDir)
	if err != nil {
		return nil, err
	}
	envSlice, err := buildDirectEnv(os.Environ(), spec.StripEnv, spec.Env, tempDir, spec.TempDirEnvKey, runtime.GOOS == "windows")
	if err != nil {
		return nil, err
	}

	cmd, err := buildDirectExecCmd(resolved.Path, effectiveArgs)
	if err != nil {
		return nil, err
	}
	cmd.Dir = resolvedCWD
	cmd.Env = envSlice
	configureDirectProcAttr(cmd)

	stdinR, stdinW, stdoutR, stdoutW, stderrR, stderrW, err := createStdioPipes()
	if err != nil {
		return nil, err
	}
	cmd.Stdin = stdinR
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW

	if err := cmd.Start(); err != nil {
		closeAllFiles(stdinR, stdinW, stdoutR, stdoutW, stderrR, stderrW)
		return nil, fmt.Errorf("enginekit: start %q: %w", resolved.Path, err)
	}
	// 子进程继承了自身持有的管道端，父进程立即关闭对应端以便子进程退出时自然触发 EOF。
	closeAllFiles(stdinR, stdoutW, stderrW)

	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	platform := attachProcessTree(cmd)
	dp := &DirectProcess{
		cmd:         cmd,
		pid:         pid,
		resolvedCWD: resolvedCWD,
		tempDir:     tempDir,
		stdin:       &onceCloseWriteCloser{w: stdinW},
		stdout:      stdoutR,
		stderr:      stderrR,
		waitDone:    make(chan struct{}),
		platform:    platform,
		cleanupDirs: cleanupDirs,
	}
	succeeded = true
	go dp.waitLoop()
	return dp, nil
}

func createStdioPipes() (stdinR, stdinW, stdoutR, stdoutW, stderrR, stderrW *os.File, err error) {
	stdinR, stdinW, err = os.Pipe()
	if err != nil {
		return nil, nil, nil, nil, nil, nil, fmt.Errorf("enginekit: create stdin pipe: %w", err)
	}
	stdoutR, stdoutW, err = os.Pipe()
	if err != nil {
		closeAllFiles(stdinR, stdinW)
		return nil, nil, nil, nil, nil, nil, fmt.Errorf("enginekit: create stdout pipe: %w", err)
	}
	stderrR, stderrW, err = os.Pipe()
	if err != nil {
		closeAllFiles(stdinR, stdinW, stdoutR, stdoutW)
		return nil, nil, nil, nil, nil, nil, fmt.Errorf("enginekit: create stderr pipe: %w", err)
	}
	return stdinR, stdinW, stdoutR, stdoutW, stderrR, stderrW, nil
}

func closeAllFiles(files ...*os.File) {
	for _, f := range files {
		if f != nil {
			_ = f.Close()
		}
	}
}

func (p *DirectProcess) waitLoop() {
	err := p.cmd.Wait()
	p.waitErr = err
	releaseProcessTree(&p.platform)
	p.cleanupTempDirs()
	close(p.waitDone)
}

func (p *DirectProcess) cleanupTempDirs() {
	p.cleanupMu.Lock()
	dirs := p.cleanupDirs
	p.cleanupDirs = nil
	p.cleanupMu.Unlock()
	removeDirsBestEffort(dirs)
}

// Stdin 返回子进程标准输入写入管道。
func (p *DirectProcess) Stdin() io.WriteCloser { return p.stdin }

// Stdout 返回子进程标准输出读取管道。
func (p *DirectProcess) Stdout() io.ReadCloser { return p.stdout }

// Stderr 返回子进程标准错误读取管道。
func (p *DirectProcess) Stderr() io.ReadCloser { return p.stderr }

// PID 返回子进程操作系统进程号。
func (p *DirectProcess) PID() int { return p.pid }

// ResolvedCWD 返回子进程规范化后的实际工作目录。
func (p *DirectProcess) ResolvedCWD() string { return p.resolvedCWD }

// TempDir 返回为子进程创建的隔离临时目录（未启用 IsolatedTempDir 时为空）。
func (p *DirectProcess) TempDir() string { return p.tempDir }

// Wait 幂等阻塞至子进程退出并返回退出错误（不会与管道读取发生竞态）。
func (p *DirectProcess) Wait() error {
	<-p.waitDone
	return p.waitErr
}

// CloseStdin 幂等关闭子进程标准输入管道。
func (p *DirectProcess) CloseStdin() error {
	if p == nil || p.stdin == nil {
		return nil
	}
	return p.stdin.Close()
}

// Terminate 先关闭 stdin 并发起优雅终止信号，在 grace 宽限期满仍未退出时升级强杀。
func (p *DirectProcess) Terminate(grace time.Duration) error {
	if p == nil {
		return nil
	}
	_ = p.CloseStdin()
	select {
	case <-p.waitDone:
		return nil
	default:
	}
	if p.cmd != nil && p.cmd.Process != nil {
		_ = signalGraceful(p.cmd.Process)
	}
	if grace > 0 {
		timer := time.NewTimer(grace)
		defer timer.Stop()
		select {
		case <-p.waitDone:
			return nil
		case <-timer.C:
		}
	}
	return p.Kill()
}

// Kill 立即强杀单个受管子进程并等待进程对象回收完毕；已退出时安全返回 nil。
func (p *DirectProcess) Kill() error {
	if p == nil {
		return nil
	}
	_ = p.CloseStdin()
	select {
	case <-p.waitDone:
		return nil
	default:
	}
	var killErr error
	if p.cmd != nil && p.cmd.Process != nil {
		killErr = signalKill(p.cmd.Process, &p.platform)
	}
	<-p.waitDone
	if killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
		return killErr
	}
	return nil
}
