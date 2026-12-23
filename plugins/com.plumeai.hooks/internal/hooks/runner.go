// runner.go 实现纯标准库钩子命令执行器：Process 独立 argv、Shell 环境变量传参防注入、
// 线协议超时安全余量钳制、有界输出捕获及活跃子进程树集中追踪回收。
package hooks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

// ExecRequest 描述单条钩子命令的底层子进程执行参数。
type ExecRequest struct {
	Hook      HookDefinition
	Event     Event
	SessionID string
	WorkDir   string
	Stdin     []byte
	Timeout   time.Duration
}

// ExecResult 描述单条钩子命令执行完成后的原始输出、退出码与耗时。
type ExecResult struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
	Duration time.Duration
	TimedOut bool
	Err      error
}

// CommandExecutor 抽象钩子子进程执行与全量强杀清理，便于测试注入模拟执行器。
type CommandExecutor interface {
	Execute(ctx context.Context, req ExecRequest) ExecResult
	KillAll()
}

// OSExecutor 基于纯标准库实现跨平台子进程启动、超时隔离与全树进程回收。
type OSExecutor struct {
	mu     sync.Mutex
	active map[*trackedProcess]struct{}
}

// NewOSExecutor 创建跨平台钩子子进程执行器。
func NewOSExecutor() *OSExecutor {
	return &OSExecutor{active: map[*trackedProcess]struct{}{}}
}

const (
	defaultHookWaitDelay = 500 * time.Millisecond
	minHookWaitDelay     = 20 * time.Millisecond
	maxQuitHookWaitDelay = 120 * time.Millisecond
)

// KillAll 立即终止全部登记在途的钩子子进程树（供 OnShutdown 本地清理调用）。
func (e *OSExecutor) KillAll() {
	if e == nil {
		return
	}
	e.mu.Lock()
	procs := make([]*trackedProcess, 0, len(e.active))
	for p := range e.active {
		procs = append(procs, p)
	}
	e.mu.Unlock()
	for _, p := range procs {
		p.Kill()
	}
}

func (e *OSExecutor) track(p *trackedProcess) {
	if e == nil || p == nil {
		return
	}
	e.mu.Lock()
	e.active[p] = struct{}{}
	e.mu.Unlock()
}

func (e *OSExecutor) untrack(p *trackedProcess) {
	if e == nil || p == nil {
		return
	}
	e.mu.Lock()
	delete(e.active, p)
	e.mu.Unlock()
}

// clampHookTimeout 将单脚本执行超时按同步/异步模式与线协议剩余预算安全钳制（长 RPC 场景保留 3s 编解码回包余量）。
func clampHookTimeout(ctx context.Context, configured time.Duration, waitDelay time.Duration, isAsync bool) time.Duration {
	timeout := configured
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	maxCap := time.Duration(MaxSyncTimeoutSeconds) * time.Second
	if isAsync {
		maxCap = time.Duration(MaxConfigTimeoutSeconds) * time.Second
	}
	if timeout > maxCap {
		timeout = maxCap
	}
	if dl, ok := ctx.Deadline(); ok {
		rem := time.Until(dl)
		if rem <= 0 {
			return minHookWaitDelay
		}
		var allowed time.Duration
		if rem > WireTimeoutSafetyMargin+time.Second {
			allowed = rem - WireTimeoutSafetyMargin
		} else {
			allowed = rem - waitDelay
			if allowed < minHookWaitDelay {
				allowed = rem / 2
			}
		}
		if allowed > 0 && allowed < timeout {
			timeout = allowed
		}
	}
	if timeout < minHookWaitDelay {
		timeout = minHookWaitDelay
	}
	return timeout
}

func computeHookWaitDelay(ctx context.Context, ev Event, configured time.Duration) time.Duration {
	delay := defaultHookWaitDelay
	budget := configured
	if dl, ok := ctx.Deadline(); ok {
		if rem := time.Until(dl); rem > 0 && (budget <= 0 || rem < budget) {
			budget = rem
		}
	}
	if ev == EventSessionEnd {
		if delay > maxQuitHookWaitDelay {
			delay = maxQuitHookWaitDelay
		}
	}
	if budget > 0 {
		if quarter := budget / 4; quarter < delay {
			delay = quarter
		}
	}
	if delay < minHookWaitDelay {
		delay = minHookWaitDelay
	}
	return delay
}

// Execute 启动并等待单条钩子子进程完成；超时或 ctx 取消时强杀整个子进程树并立即释放句柄。
func (e *OSExecutor) Execute(ctx context.Context, req ExecRequest) ExecResult {
	started := time.Now()
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return ExecResult{
			ExitCode: -1,
			Duration: time.Since(started),
			TimedOut: errors.Is(ctx.Err(), context.DeadlineExceeded),
			Err:      ctx.Err(),
		}
	}
	configured := req.Timeout
	if configured <= 0 {
		configured = req.Hook.EffectiveTimeout()
	}
	waitDelay := computeHookWaitDelay(ctx, req.Event, configured)
	effectiveTimeout := clampHookTimeout(ctx, configured, waitDelay, req.Hook.IsAsync())

	runCtx, cancel := context.WithTimeout(ctx, effectiveTimeout)
	defer cancel()

	cmd, err := buildHookCommand(runCtx, req)
	if err != nil {
		return ExecResult{ExitCode: -1, Duration: time.Since(started), Err: err}
	}
	if strings.TrimSpace(req.WorkDir) != "" {
		cmd.Dir = req.WorkDir
	}
	cmd.Env = buildHookEnv(req)
	cmd.Stdin = bytes.NewReader(req.Stdin)

	stdoutBuf := &limitedBuffer{limit: MaxHookOutputBytes}
	stderrBuf := &limitedBuffer{limit: MaxHookOutputBytes}
	cmd.Stdout = stdoutBuf
	cmd.Stderr = stderrBuf

	tracked, err := startTrackedProcess(cmd, waitDelay)
	if err != nil {
		return ExecResult{
			ExitCode: -1,
			Duration: time.Since(started),
			Err:      fmt.Errorf("start hook command: %w", err),
		}
	}
	e.track(tracked)
	defer func() {
		e.untrack(tracked)
		tracked.Close()
	}()

	waitErr := cmd.Wait()
	dur := time.Since(started)

	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		// 确保残留孙子进程在返回前已彻底回收。
		tracked.Kill()
		return ExecResult{
			Stdout:   stdoutBuf.Bytes(),
			Stderr:   stderrBuf.Bytes(),
			ExitCode: -1,
			Duration: dur,
			TimedOut: true,
			Err:      fmt.Errorf("hook timed out after %s", effectiveTimeout),
		}
	}
	if runCtx.Err() != nil {
		tracked.Kill()
		return ExecResult{
			Stdout:   stdoutBuf.Bytes(),
			Stderr:   stderrBuf.Bytes(),
			ExitCode: -1,
			Duration: dur,
			Err:      runCtx.Err(),
		}
	}
	if waitErr == nil {
		return ExecResult{
			Stdout:   stdoutBuf.Bytes(),
			Stderr:   stderrBuf.Bytes(),
			ExitCode: 0,
			Duration: dur,
		}
	}
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		return ExecResult{
			Stdout:   stdoutBuf.Bytes(),
			Stderr:   stderrBuf.Bytes(),
			ExitCode: exitErr.ExitCode(),
			Duration: dur,
			Err:      waitErr,
		}
	}
	return ExecResult{
		Stdout:   stdoutBuf.Bytes(),
		Stderr:   stderrBuf.Bytes(),
		ExitCode: -1,
		Duration: dur,
		Err:      waitErr,
	}
}

func buildHookCommand(ctx context.Context, req ExecRequest) (*exec.Cmd, error) {
	if req.Hook.EffectiveMode() == ModeProcess {
		bin := strings.TrimSpace(expandPlaceholdersLiteral(req.Hook.Command, req.WorkDir, req.SessionID))
		if bin == "" {
			return nil, errors.New("hooks: empty process command")
		}
		args := make([]string, len(req.Hook.Args))
		for i, a := range req.Hook.Args {
			args[i] = expandPlaceholdersLiteral(a, req.WorkDir, req.SessionID)
		}
		return exec.CommandContext(ctx, bin, args...), nil
	}

	rawCmd := strings.TrimSpace(req.Hook.Command)
	if rawCmd == "" {
		return nil, errors.New("hooks: empty shell command")
	}
	// Shell 模式绝不直接字符串拼接原始路径到命令行（杜绝 $(...) / 引号注入），
	// 一律通过受控环境变量 PLUME_PROJECT_DIR / CLAUDE_PROJECT_DIR / PLUME_SESSION_ID 供 Shell 安全展开。
	if runtime.GOOS == "windows" {
		winCmd := translatePlaceholdersForWindowsCmd(rawCmd)
		comspec := os.Getenv("COMSPEC")
		if strings.TrimSpace(comspec) == "" {
			comspec = "cmd.exe"
		}
		return exec.CommandContext(ctx, comspec, "/d", "/s", "/c", winCmd), nil
	}
	return exec.CommandContext(ctx, "/bin/sh", "-c", rawCmd), nil
}

func buildHookEnv(req ExecRequest) []string {
	base := os.Environ()
	merged := make(map[string]string, len(base)+len(req.Hook.Env)+8)
	order := make([]string, 0, len(base)+len(req.Hook.Env)+8)
	set := func(k, v string) {
		if k == "" || strings.ContainsRune(k, '=') || strings.ContainsRune(k, '\x00') || strings.ContainsRune(v, '\x00') {
			return
		}
		if _, exists := merged[k]; !exists {
			order = append(order, k)
		}
		merged[k] = v
	}
	for _, kv := range base {
		if idx := strings.IndexByte(kv, '='); idx > 0 {
			set(kv[:idx], kv[idx+1:])
		}
	}
	set("CLAUDE_PROJECT_DIR", req.WorkDir)
	set("PLUME_PROJECT_DIR", req.WorkDir)
	set("CLAUDE_SESSION_ID", req.SessionID)
	set("PLUME_SESSION_ID", req.SessionID)
	set("CLAUDE_HOOK_EVENT", string(req.Event))
	set("PLUME_HOOK_EVENT", string(req.Event))
	for k, v := range req.Hook.Env {
		key := strings.TrimSpace(k)
		if key == "" {
			continue
		}
		set(key, expandPlaceholdersLiteral(v, req.WorkDir, req.SessionID))
	}
	out := make([]string, 0, len(order))
	for _, k := range order {
		out = append(out, k+"="+merged[k])
	}
	return out
}

func expandPlaceholdersLiteral(raw, projectDir, sessionID string) string {
	if !strings.Contains(raw, "${") {
		return raw
	}
	return strings.NewReplacer(
		"${CLAUDE_PROJECT_DIR}", projectDir,
		"${PLUME_PROJECT_DIR}", projectDir,
		"${CLAUDE_SESSION_ID}", sessionID,
		"${PLUME_SESSION_ID}", sessionID,
	).Replace(raw)
}

func translatePlaceholdersForWindowsCmd(raw string) string {
	if !strings.Contains(raw, "${") {
		return raw
	}
	return strings.NewReplacer(
		"${CLAUDE_PROJECT_DIR}", "%CLAUDE_PROJECT_DIR%",
		"${PLUME_PROJECT_DIR}", "%PLUME_PROJECT_DIR%",
		"${CLAUDE_SESSION_ID}", "%CLAUDE_SESSION_ID%",
		"${PLUME_SESSION_ID}", "%PLUME_SESSION_ID%",
	).Replace(raw)
}

type limitedBuffer struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.limit <= 0 {
		return len(p), nil
	}
	remain := b.limit - b.buf.Len()
	if remain > 0 {
		if len(p) <= remain {
			_, _ = b.buf.Write(p)
		} else {
			_, _ = b.buf.Write(p[:remain])
		}
	}
	return len(p), nil
}

func (b *limitedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.buf.Bytes()...)
}
