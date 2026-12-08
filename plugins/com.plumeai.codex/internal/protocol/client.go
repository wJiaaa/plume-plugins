// client.go 实现面向单条 codex app-server stdio 管道的 JSON-RPC 2.0 客户端生命周期与请求发送。
package protocol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	// DefaultMaxLineBytes 为单条 JSON-RPC 行的默认上限（128 MiB）。
	DefaultMaxLineBytes       = 128 * 1024 * 1024
	defaultMaxPendingRequests = 128
	maxStderrTailBytes        = 8 * 1024
)

// ClientOptions 配置 CodexJsonRpc 客户端行为与事件回调。
type ClientOptions struct {
	ProcessStdio            ProcessStdio
	ProcID                  string
	InitialEvents           []pluginapi.ProcessStdioEvent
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

// Client 维护单条 codex app-server 连接的双向请求关联、字节级换行切帧与超限溢出保护。
type Client struct {
	stdio                   ProcessStdio
	procID                  string
	maxLineBytes            int
	maxPending              int
	defaultTimeout          time.Duration
	onNotification          func(method string, params map[string]any)
	onOversizedNotification func(ev OversizedNotification)
	onServerRequest         func(ctx context.Context, method string, params map[string]any, reqID RPCID) (any, error)
	onExit                  func(err *ProcessExitError)
	onTransportError        func(err error)
	logger                  Logger

	writeMu     sync.Mutex
	unsubscribe func()
	lifeCtx     context.Context
	lifeCancel  context.CancelFunc

	mu                 sync.Mutex
	nextID             int64
	closed             bool
	closeErr           error
	sawStdout          bool
	pending            map[string]pendingEntry
	lineBuf            []byte
	overflowing        bool
	overflowHead       []byte
	overflowTail       []byte
	overflowTotalBytes int
	stderrTail         []byte
}

// NewClient 创建并订阅指定 procID 的容错 JSON-RPC 客户端，支持同步回放早期事件。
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
		stdio:                   opts.ProcessStdio,
		procID:                  opts.ProcID,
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
		pending:                 make(map[string]pendingEntry),
	}

	for _, ev := range opts.InitialEvents {
		c.IngestEvent(ev)
	}
	if !c.IsClosed() {
		unsub := opts.ProcessStdio.OnEvent(opts.ProcID, func(ev pluginapi.ProcessStdioEvent) {
			c.handleProcessEvent(ev)
		})
		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			if unsub != nil {
				unsub()
			}
		} else {
			c.unsubscribe = unsub
			c.mu.Unlock()
		}
	}
	return c
}

// IngestEvent 同步注入早期事件（仅按 procID 过滤）。
func (c *Client) IngestEvent(ev pluginapi.ProcessStdioEvent) {
	if ev.ProcID != c.procID {
		return
	}
	c.handleProcessEvent(ev)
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
	return c.writeFrame(c.lifeCtx, frame)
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

func (c *Client) finalizeClose(err error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.closeErr = err
	unsub := c.unsubscribe
	c.unsubscribe = nil
	c.resetLineStateLocked()
	pending := c.pending
	c.pending = make(map[string]pendingEntry)
	c.mu.Unlock()

	c.lifeCancel()
	if unsub != nil {
		unsub()
	}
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

	// 按 process.stdio 单块上限（180 KiB）自动分块顺序写入并支持 Busy/QuotaExceeded 退避重试。
	// 若已写出部分分块后失败，必须立即关闭连接，防止半帧污染子进程 stdin。
	chunks := (len(raw) + pluginapi.MaxStdioChunkBytes - 1) / pluginapi.MaxStdioChunkBytes
	if chunks < 1 {
		chunks = 1
	}
	wctx, cancel := context.WithTimeout(ctx, time.Duration(chunks)*10*time.Second)
	defer cancel()
	partial, werr := enginekit.WriteChunked(wctx, c.stdio, c.procID, raw, c.lifeCtx.Done(), enginekit.WriteRetryOptions{})
	if werr != nil {
		if partial {
			c.Close(werr)
		}
		return werr
	}
	return nil
}
