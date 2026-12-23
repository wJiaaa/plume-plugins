// client.go 管理单个 (workspaceRoot, language) LSP 子进程的启动、initialize 握手、stderr 脱敏与优雅/强杀停机。
package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.code-index/internal/lsp/transport"
)

type openDoc struct {
	uri        string
	languageID string
	version    int
	hash       [32]byte
}

type fileDiagState struct {
	seq        uint64
	items      []Diagnostic
	nextWaiter int
	waiters    map[int]chan uint64
}

const (
	sigtermGracePeriod = 300 * time.Millisecond
	lspKillWaitCap     = 2 * time.Second
)

// Client 表示单个语言服务器子进程及其 JSON-RPC 2.0 会话状态。
type Client struct {
	spec            ServerSpec
	workspaceRoot   string
	rootURI         string
	nowFn           func() time.Time
	shutdownTimeout time.Duration
	initHardTimeout time.Duration
	startedAt       time.Time
	onExit          func(*Client)

	cmd        *exec.Cmd
	proc       *transport.ProcHandle
	conn       *transport.Conn
	stdoutR    io.Closer
	stderrR    io.Closer
	procCancel context.CancelFunc
	initCtx    context.Context
	initCancel context.CancelFunc

	readyCh    chan struct{}
	waitDone   chan struct{}
	stderrDone chan struct{}
	doneCh     chan struct{}

	shutdownOnce   sync.Once
	closePipesOnce sync.Once

	mu         sync.Mutex
	ready      bool
	initErr    error
	closed     bool
	lastUsed   time.Time
	docs       map[string]*openDoc
	diags      map[string]*fileDiagState
	stderrTail []string
}

func startClient(
	parentCtx context.Context,
	workspaceRoot string,
	spec ServerSpec,
	nowFn func() time.Time,
	shutdownTimeout time.Duration,
	initHardTimeout time.Duration,
	onExit func(*Client),
) (*Client, error) {
	if nowFn == nil {
		nowFn = time.Now
	}
	if shutdownTimeout <= 0 {
		shutdownTimeout = DefaultShutdownTimeout
	}
	if initHardTimeout <= 0 {
		initHardTimeout = max(DefaultStartupTimeout*4, 60*time.Second)
	}
	initCtx, initCancel := context.WithTimeout(parentCtx, initHardTimeout)
	procCtx, procCancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(procCtx, spec.Command, spec.Args...)
	cmd.Dir = workspaceRoot
	if len(spec.Env) > 0 {
		cmd.Env = spec.Env
	}
	transport.ConfigureProcessGroup(cmd)

	failStart := func(stage string, err error, closers ...interface{ Close() error }) (*Client, error) {
		for _, cl := range closers {
			_ = cl.Close() // 启动失败回滚关闭管道，保留原始启动错误。
		}
		procCancel()
		initCancel()
		return nil, fmt.Errorf("%s: %w", stage, err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return failStart("lsp stdin pipe", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return failStart("lsp stdout pipe", err, stdin)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return failStart("lsp stderr pipe", err, stdin, stdout)
	}
	proc, err := transport.StartWithProcessTree(cmd)
	if err != nil {
		return failStart("start lsp server "+spec.Name, err, stdin, stdout, stderr)
	}

	started := nowFn()
	c := &Client{
		spec:            spec,
		workspaceRoot:   workspaceRoot,
		rootURI:         FileURI(workspaceRoot),
		nowFn:           nowFn,
		shutdownTimeout: shutdownTimeout,
		initHardTimeout: initHardTimeout,
		startedAt:       started,
		onExit:          onExit,
		cmd:             cmd,
		proc:            proc,
		stdoutR:         stdout,
		stderrR:         stderr,
		procCancel:      procCancel,
		initCtx:         initCtx,
		initCancel:      initCancel,
		readyCh:         make(chan struct{}),
		waitDone:        make(chan struct{}),
		stderrDone:      make(chan struct{}),
		doneCh:          make(chan struct{}),
		lastUsed:        started,
		docs:            make(map[string]*openDoc),
		diags:           make(map[string]*fileDiagState),
	}
	c.conn = transport.NewConn(stdout, stdin, c.handleNotify, c.handleServerRequest)

	go c.drainStderr(stderr)
	go c.waitProcess()
	go c.initializeLoop()
	return c, nil
}

func (c *Client) drainStderr(r interface{ Read([]byte) (int, error) }) {
	defer close(c.stderrDone)
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 4096), 64*1024)
	for sc.Scan() {
		line := strings.TrimSpace(redactText(sc.Text()))
		if line == "" {
			continue
		}
		c.mu.Lock()
		if len(c.stderrTail) >= 16 {
			c.stderrTail = append(c.stderrTail[1:], line)
		} else {
			c.stderrTail = append(c.stderrTail, line)
		}
		c.mu.Unlock()
	}
}

func (c *Client) waitProcess() {
	// 严格遵守 os/exec StdoutPipe/StderrPipe 契约：先排空所有输出管道，再调用 cmd.Wait。
	<-c.conn.Done()
	<-c.stderrDone
	_ = c.cmd.Wait()                      // 子进程退码可能因主动强杀或异常退出而为非零，由 readyCh/doneCh 与 stderrTail 呈现。
	_ = c.proc.CleanupProcessGroup(c.cmd) // 无论何因退出均补发进程组清理（忽略 ESRCH）防子孙残留。
	c.procCancel()
	c.proc.Close()
	close(c.waitDone)
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	close(c.doneCh)
	if c.onExit != nil {
		c.onExit(c)
	}
}

func (c *Client) initializeLoop() {
	defer close(c.readyCh)
	params := map[string]any{
		"processId":        os.Getpid(),
		"clientInfo":       map[string]any{"name": "plume-lsp", "version": DefaultVersion},
		"rootUri":          c.rootURI,
		"rootPath":         c.workspaceRoot,
		"workspaceFolders": []map[string]any{{"uri": c.rootURI, "name": filepath.Base(c.workspaceRoot)}},
		"capabilities": map[string]any{
			"workspace": map[string]any{
				"workspaceFolders": true,
				"configuration":    true,
				"symbol":           map[string]any{"dynamicRegistration": false},
			},
			"textDocument": map[string]any{
				"synchronization":    map[string]any{"didSave": true},
				"publishDiagnostics": map[string]any{"relatedInformation": true},
				"hover":              map[string]any{"contentFormat": []string{"markdown", "plaintext"}},
				"definition":         map[string]any{"linkSupport": true},
				"implementation":     map[string]any{"linkSupport": true},
				"references":         map[string]any{},
				"documentSymbol":     map[string]any{"hierarchicalDocumentSymbolSupport": true},
				"callHierarchy":      map[string]any{},
				"rename":             map[string]any{"prepareSupport": false},
			},
		},
	}

	var initRes json.RawMessage
	if err := c.conn.Call(c.initCtx, "initialize", params, &initRes); err != nil {
		c.mu.Lock()
		c.initErr = c.annotateErr("initialize", err)
		c.mu.Unlock()
		return
	}
	if err := c.conn.NotifyContext(c.initCtx, "initialized", map[string]any{}); err != nil {
		c.mu.Lock()
		c.initErr = c.annotateErr("initialized", err)
		c.mu.Unlock()
		return
	}
	c.mu.Lock()
	c.ready = true
	c.lastUsed = c.nowFn()
	c.mu.Unlock()
}

func (c *Client) annotateErr(stage string, err error) error {
	tail := strings.Join(c.stderrTail, " | ")
	if tail == "" {
		return fmt.Errorf("lsp %s %s: %w", c.spec.Name, stage, err)
	}
	return fmt.Errorf("lsp %s %s: %w (stderr: %s)", c.spec.Name, stage, err, tail)
}

// WaitReady 在指定超时内等待语言服务器完成握手；超时不中断后台初始化并返回 ErrServerStarting。
func (c *Client) WaitReady(ctx context.Context, timeout time.Duration) error {
	select {
	case <-c.readyCh:
		return c.readyResult()
	default:
	}
	if timeout <= 0 {
		select {
		case <-c.readyCh:
			return c.readyResult()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-c.readyCh:
		return c.readyResult()
	case <-timer.C:
		return ErrServerStarting
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Client) readyResult() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.initErr != nil {
		return c.initErr
	}
	if c.closed || !c.ready {
		return ErrClosed
	}
	return nil
}

// IsReady 报告客户端是否已完成初始化且进程仍处于存活状态。
func (c *Client) IsReady() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ready && !c.closed && c.initErr == nil
}

// InitFailed 报告客户端是否已在初始化握手阶段失败或超时。
func (c *Client) InitFailed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.initErr != nil
}

// StartedAt 返回客户端进程启动时的逻辑时钟时间戳。
func (c *Client) StartedAt() time.Time { return c.startedAt }

// InitHardTimeout 返回该客户端初始化阶段的硬超时上限。
func (c *Client) InitHardTimeout() time.Duration { return c.initHardTimeout }

// Touch 更新该客户端的最近活跃时间。
func (c *Client) Touch() {
	c.mu.Lock()
	c.lastUsed = c.nowFn()
	c.mu.Unlock()
}

// LastUsed 返回该客户端最近一次被使用的时间戳。
func (c *Client) LastUsed() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastUsed
}

// Spec 返回该客户端运行的语言服务器规格。
func (c *Client) Spec() ServerSpec { return c.spec }

// PID 返回底层子进程 PID（已退出或未启动时返回 0）。
func (c *Client) PID() int {
	if c.cmd != nil && c.cmd.Process != nil {
		return c.cmd.Process.Pid
	}
	return 0
}

func (c *Client) closeReadPipes() {
	c.closePipesOnce.Do(func() {
		// 因为脱离进程组的 setsid 孙进程可能继续持有 stdout/stderr 写端，所以强杀后主动关闭父端读句柄解除阻塞。
		if c.stdoutR != nil {
			_ = c.stdoutR.Close()
		}
		if c.stderrR != nil {
			_ = c.stderrR.Close()
		}
	})
}

func waitDoneBounded(ch <-chan struct{}, ctx context.Context, capDur time.Duration) {
	timer := time.NewTimer(capDur)
	defer timer.Stop()
	var ctxDone <-chan struct{}
	if ctx != nil {
		ctxDone = ctx.Done()
	}
	select {
	case <-ch:
	case <-ctxDone:
	case <-timer.C:
	}
}

// Shutdown 优雅发送 shutdown + exit 并关闭 stdin；若在宽限期内未退出，强杀整个进程组并有限等待收束。
func (c *Client) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	var finalErr error
	c.shutdownOnce.Do(func() {
		c.initCancel()
		c.mu.Lock()
		wasReady := c.ready
		wasClosed := c.closed
		c.closed = true
		c.mu.Unlock()

		if !wasClosed {
			grace := c.shutdownTimeout
			if grace <= 0 {
				grace = DefaultShutdownTimeout
			}
			if wasReady {
				sdCtx, cancel := context.WithTimeout(ctx, grace)
				_ = c.conn.Call(sdCtx, "shutdown", nil, nil) // 对端若已断开不阻断后续进程组清理。
				_ = c.conn.NotifyContext(sdCtx, "exit", nil)
				cancel()
			}
			_ = c.conn.CloseWriter()

			forceKill := func() {
				if err := c.proc.Kill(c.cmd, true); err != nil && !errors.Is(err, os.ErrProcessDone) {
					finalErr = err
				}
				c.procCancel()
				c.closeReadPipes()
				waitDoneBounded(c.waitDone, nil, lspKillWaitCap)
			}

			timer := time.NewTimer(grace)
			select {
			case <-c.waitDone:
				timer.Stop()
			case <-ctx.Done():
				timer.Stop()
				forceKill()
			case <-timer.C:
				if err := c.proc.Kill(c.cmd, false); err != nil && !errors.Is(err, os.ErrProcessDone) {
					finalErr = err
				}
				termTimer := time.NewTimer(sigtermGracePeriod)
				select {
				case <-c.waitDone:
					termTimer.Stop()
				case <-ctx.Done():
					termTimer.Stop()
					forceKill()
				case <-termTimer.C:
					forceKill()
				}
			}
		}
		waitDoneBounded(c.doneCh, nil, lspKillWaitCap)
	})
	return finalErr
}
