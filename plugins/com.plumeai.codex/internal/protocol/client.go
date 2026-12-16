// client.go 实现面向单条 codex app-server 原生 stdio 管道的 JSON-RPC 2.0 客户端生命周期与请求发送。
package protocol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

const (
	// DefaultMaxLineBytes 为单条 JSON-RPC 行的默认上限（128 MiB）。
	DefaultMaxLineBytes       = 128 * 1024 * 1024
	defaultMaxPendingRequests = 128
	maxStderrTailBytes        = 8 * 1024
)

// ClientOptions 配置 CodexJsonRpc 客户端行为与事件回调。
type ClientOptions struct {
	Process                 enginekit.Process
	MaxLineBytes            int
	MaxPendingRequests      int
	DefaultRequestTimeout   time.Duration
	OnNotification          func(method string, params map[string]any)
	OnOversizedNotification func(ev OversizedNotification)
	OnServerRequest         func(ctx context.Context, method string, params map[string]any, reqID RPCID) (any, error)
	OnExit                  func(err *ProcessExitError)
	OnTransportError        func(err error)
	Logger                  Logger
}

type pendingReply struct {
	result json.RawMessage
	err    error
}

type pendingEntry struct {
	method string
	ch     chan pendingReply
}

// Client 维护单条 codex app-server 原生管道连接的双向请求关联、字节级换行切帧与超限溢出保护。
type Client struct {
	proc                    enginekit.Process
	maxLineBytes            int
	maxPending              int
	defaultTimeout          time.Duration
	onNotification          func(method string, params map[string]any)
	onOversizedNotification func(ev OversizedNotification)
	onServerRequest         func(ctx context.Context, method string, params map[string]any, reqID RPCID) (any, error)
	onExit                  func(err *ProcessExitError)
	onTransportError        func(err error)
	logger                  Logger

	writeMu    sync.Mutex
	lifeCtx    context.Context
	lifeCancel context.CancelFunc

	mu                 sync.Mutex
	nextID             int64
	closed             bool
	closeErr           error
	closedCh           chan struct{}
	sawStdout          bool
	pending            map[string]pendingEntry
	lineBuf            []byte
	overflowing        bool
	overflowHead       []byte
	overflowTail       []byte
	overflowTotalBytes int
	stderrTail         []byte
}

// NewClient 基于直跑子进程原生 stdio 管道创建并启动容错 JSON-RPC 客户端。
func NewClient(opts ClientOptions) *Client {
	maxLine := opts.MaxLineBytes
	if maxLine <= 0 {
		maxLine = DefaultMaxLineBytes
	}
	maxPending := opts.MaxPendingRequests
	if maxPending <= 0 {
		maxPending = defaultMaxPendingRequests
	}
	lifeCtx, lifeCancel := context.WithCancel(context.Background())
	c := &Client{
		proc:                    opts.Process,
		maxLineBytes:            maxLine,
		maxPending:              maxPending,
		defaultTimeout:          opts.DefaultRequestTimeout,
		onNotification:          opts.OnNotification,
		onOversizedNotification: opts.OnOversizedNotification,
		onServerRequest:         opts.OnServerRequest,
		onExit:                  opts.OnExit,
		onTransportError:        opts.OnTransportError,
		logger:                  opts.Logger,
		lifeCtx:                 lifeCtx,
		lifeCancel:              lifeCancel,
		closedCh:                make(chan struct{}),
		pending:                 make(map[string]pendingEntry),
	}

	if opts.Process == nil {
		c.finalizeClose(errors.New("Codex JSON-RPC transport requires non-nil Process"))
		return c
	}

	stdoutDone := make(chan struct{})
	stderrDone := make(chan struct{})
	if stdout := opts.Process.Stdout(); stdout != nil {
		go c.readStdoutLoop(stdout, stdoutDone)
	} else {
		close(stdoutDone)
	}
	if stderr := opts.Process.Stderr(); stderr != nil {
		go c.readStderrLoop(stderr, stderrDone)
	} else {
		close(stderrDone)
	}
	go c.waitProcessLoop(stdoutDone, stderrDone)
	return c
}

// IsClosed 报告客户端是否已关闭。
func (c *Client) IsClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// SawStdout 报告连接上是否曾收到过任何 stdout 字节。
func (c *Client) SawStdout() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sawStdout
}

// StderrTail 返回最近 8 KiB 的有效 UTF-8 stderr 尾缓冲。
func (c *Client) StderrTail() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return string(c.stderrTail)
}

// Request 发送 JSON-RPC 请求并等待响应，支持独立超时与 ctx 取消。
func (c *Client) Request(ctx context.Context, method string, params any, timeout time.Duration) (json.RawMessage, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if timeout <= 0 {
		timeout = c.defaultTimeout
	}

	c.mu.Lock()
	if c.closed {
		err := c.closeErr
		c.mu.Unlock()
		if err == nil {
			err = fmt.Errorf("Codex JSON-RPC transport is closed (method=%s)", method)
		}
		return nil, err
	}
	if len(c.pending) >= c.maxPending {
		c.mu.Unlock()
		return nil, &RPCError{
			Code:    CodeOverloaded,
			Message: fmt.Sprintf("Too many pending JSON-RPC requests (limit %d)", c.maxPending),
			Method:  method,
		}
	}
	c.nextID++
	reqIDNum := c.nextID
	id := IntRPCID(reqIDNum)
	ch := make(chan pendingReply, 1)
	c.pending[id.Key] = pendingEntry{method: method, ch: ch}
	c.mu.Unlock()

	frame := map[string]any{"id": reqIDNum, "method": method}
	if params != nil {
		frame["params"] = params
	}
	if err := c.writeFrame(ctx, frame); err != nil {
		c.removePending(id.Key)
		// 若写帧失败源于子进程已退出（如 EPIPE），短暂等待退出协程收敛结构化 ProcessExitError。
		if exitErr := c.waitCloseErrBrief(200 * time.Millisecond); exitErr != nil {
			return nil, exitErr
		}
		return nil, err
	}

	var timerCh <-chan time.Time
	var timer *time.Timer
	if timeout > 0 {
		timer = time.NewTimer(timeout)
		defer timer.Stop()
		timerCh = timer.C
	}

	select {
	case rep := <-ch:
		return rep.result, rep.err
	case <-ctx.Done():
		c.removePending(id.Key)
		return nil, ctx.Err()
	case <-timerCh:
		c.removePending(id.Key)
		return nil, fmt.Errorf("Codex JSON-RPC request %q timed out after %dms", method, timeout.Milliseconds())
	}
}

// Notify 发送无响应 JSON-RPC 通知。
func (c *Client) Notify(method string, params any) error {
	c.mu.Lock()
	if c.closed {
		err := c.closeErr
		c.mu.Unlock()
		if err == nil {
			err = fmt.Errorf("Codex JSON-RPC transport is closed (notify=%s)", method)
		}
		return err
	}
	c.mu.Unlock()

	frame := map[string]any{"method": method}
	if params != nil {
		frame["params"] = params
	}
	if err := c.writeFrame(c.lifeCtx, frame); err != nil {
		// 若写帧失败源于子进程已退出（如 EPIPE），短暂等待退出协程收敛结构化 ProcessExitError，避免握手通知阶段掩盖可重试退出原因。
		if exitErr := c.waitCloseErrBrief(200 * time.Millisecond); exitErr != nil {
			return exitErr
		}
		return err
	}
	return nil
}

// Close 关闭传输并唤醒所有挂起请求。
func (c *Client) Close(reason error) {
	if reason == nil {
		reason = errors.New("Codex JSON-RPC transport closed")
	}
	c.finalizeClose(reason)
}

func (c *Client) removePending(key string) {
	c.mu.Lock()
	delete(c.pending, key)
	c.mu.Unlock()
}

func (c *Client) waitCloseErrBrief(timeout time.Duration) error {
	select {
	case <-c.closedCh:
		c.mu.Lock()
		err := c.closeErr
		c.mu.Unlock()
		return err
	default:
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-c.closedCh:
		c.mu.Lock()
		err := c.closeErr
		c.mu.Unlock()
		return err
	case <-timer.C:
		return nil
	}
}

func (c *Client) finalizeClose(err error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.closeErr = err
	close(c.closedCh)
	c.resetLineStateLocked()
	pending := c.pending
	c.pending = make(map[string]pendingEntry)
	c.mu.Unlock()

	c.lifeCancel()
	for _, entry := range pending {
		entry.ch <- pendingReply{err: err}
	}
}

func (c *Client) writeFrame(ctx context.Context, frame any) error {
	raw, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if ctx == nil {
		ctx = c.lifeCtx
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	c.mu.Lock()
	closed := c.closed
	closeErr := c.closeErr
	c.mu.Unlock()
	if closed {
		if closeErr != nil {
			return closeErr
		}
		return errors.New("Codex JSON-RPC transport is closed")
	}
	if c.proc == nil || c.proc.Stdin() == nil {
		return errors.New("Codex JSON-RPC stdin is unavailable")
	}

	// 直接写入原生 stdin 管道；若已写出部分字节后失败，必须立即关闭连接以防半帧污染对端解析。
	written, werr := writeAllBytes(c.proc.Stdin(), raw)
	if werr != nil {
		if written > 0 {
			c.Close(werr)
		}
		return werr
	}
	return nil
}

func writeAllBytes(w io.Writer, data []byte) (int, error) {
	total := 0
	for total < len(data) {
		n, err := w.Write(data[total:])
		total += n
		if err != nil {
			return total, err
		}
		if n == 0 {
			return total, io.ErrShortWrite
		}
	}
	return total, nil
}
