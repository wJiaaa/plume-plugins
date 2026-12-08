// rpc.go 实现面向受控 process.stdio 的双向 NDJSON JSON-RPC 2.0 传输客户端核心：
// 32 MiB 单帧封顶、180 KiB 自动分片写入、有序关联取消与并发安全生命周期管理。
package acpkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

const (
	// MaxNDJSONLineBytes 为单条入站/出站 NDJSON JSON-RPC 帧的默认硬上限（32 MiB）。
	MaxNDJSONLineBytes = 32 * 1024 * 1024
	// MaxPendingRPC 为单连接最大同时在途出站请求数。
	MaxPendingRPC = 128

	// 标准 JSON-RPC 2.0 错误码。
	JSONRPCMethodNotFound = -32601
	JSONRPCInvalidParams  = -32602
	JSONRPCInternalError  = -32603

	defaultRPCTimeout  = 120 * time.Second
	maxStderrTailBytes = 8 * 1024
)

// RPCError 表示标准 JSON-RPC 2.0 错误响应。
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

// CloseInfo 描述 JSON-RPC 传输层关闭时的诊断信息。
type CloseInfo struct {
	Reason   string
	Err      error
	ExitCode int
	HasExit  bool
	Signal   string
}

// InboundRequestHandler 处理 Agent 发起的反向 JSON-RPC 请求。
type InboundRequestHandler func(ctx context.Context, method string, params json.RawMessage) (any, error)

// InboundNotificationHandler 处理 Agent 发起的单向 JSON-RPC 通知。
type InboundNotificationHandler func(method string, params json.RawMessage)

// RPCClientOptions 配置 NDJSON JSON-RPC 2.0 客户端。
type RPCClientOptions struct {
	Bridge          enginekit.StdioBridge
	ProcID          string
	MaxLineBytes    int
	MaxPendingRPC   int
	DefaultTimeout  time.Duration
	WriteRetry      enginekit.WriteRetryOptions
	OnRequest       InboundRequestHandler
	OnNotification  InboundNotificationHandler
	OnStderr        func(string)
	OnProtocolError func(error, string)
	OnClose         func(CloseInfo)
}

type pendingRPC struct {
	resultCh chan rpcResponseResult
}

type rpcResponseResult struct {
	raw json.RawMessage
	err error
}

// RPCClient 封装单条受控子进程的双向 NDJSON JSON-RPC 2.0 通信。
type RPCClient struct {
	procID         string
	bridge         enginekit.StdioBridge
	maxLineBytes   int
	maxPendingRPC  int
	defaultTimeout time.Duration
	writeRetry     enginekit.WriteRetryOptions

	mu              sync.Mutex
	lineMu          sync.Mutex
	writeMu         sync.Mutex
	onRequest       InboundRequestHandler
	onNotification  InboundNotificationHandler
	onStderr        func(string)
	onProtocolError func(error, string)
	onClose         func(CloseInfo)

	unsub          func()
	pending        map[int64]*pendingRPC
	inboundCancels map[string]context.CancelFunc
	nextID         int64
	lineBuf        []byte
	stderrTail     []byte
	closed         bool
	closeInfo      *CloseInfo
	closedCh       chan struct{}
	baseCtx        context.Context
	cancelBase     context.CancelFunc
}

// NewRPCClient 构造并订阅指定 procID 的双向 NDJSON JSON-RPC 2.0 客户端。
func NewRPCClient(opts RPCClientOptions) (*RPCClient, error) {
	if opts.Bridge == nil || opts.ProcID == "" {
		return nil, errors.New("acpkit.NewRPCClient requires Bridge and ProcID")
	}
	maxLine := opts.MaxLineBytes
	if maxLine <= 0 {
		maxLine = MaxNDJSONLineBytes
	}
	maxPend := opts.MaxPendingRPC
	if maxPend <= 0 {
		maxPend = MaxPendingRPC
	}
	defTimeout := opts.DefaultTimeout
	if defTimeout <= 0 {
		defTimeout = defaultRPCTimeout
	}
	baseCtx, cancelBase := context.WithCancel(context.Background())
	c := &RPCClient{
		procID:          opts.ProcID,
		bridge:          opts.Bridge,
		maxLineBytes:    maxLine,
		maxPendingRPC:   maxPend,
		defaultTimeout:  defTimeout,
		writeRetry:      opts.WriteRetry,
		onRequest:       opts.OnRequest,
		onNotification:  opts.OnNotification,
		onStderr:        opts.OnStderr,
		onProtocolError: opts.OnProtocolError,
		onClose:         opts.OnClose,
		pending:         make(map[int64]*pendingRPC),
		inboundCancels:  make(map[string]context.CancelFunc),
		closedCh:        make(chan struct{}),
		baseCtx:         baseCtx,
		cancelBase:      cancelBase,
	}
	unsub := opts.Bridge.OnEvent(opts.ProcID, c.handleStdioEvent)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		if unsub != nil {
			unsub()
		}
		return c, nil
	}
	c.unsub = unsub
	c.mu.Unlock()
	return c, nil
}

// ProcID 返回底层受控子进程标识。
func (c *RPCClient) ProcID() string { return c.procID }

// IsClosed 报告传输层是否已关闭。
func (c *RPCClient) IsClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// PendingCount 返回当前在途出站请求数。
func (c *RPCClient) PendingCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.pending)
}

// StderrTail 返回最近保留的最多 8 KiB 有效 UTF-8 stderr 诊断输出。
func (c *RPCClient) StderrTail() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return string(c.stderrTail)
}

// SetHandlers 更新入站请求与通知回调。
func (c *RPCClient) SetHandlers(onReq InboundRequestHandler, onNotif InboundNotificationHandler) {
	c.mu.Lock()
	c.onRequest = onReq
	c.onNotification = onNotif
	c.mu.Unlock()
}

// Request 发送出站 JSON-RPC 2.0 请求并等待响应；timeout==0 仅受 ctx 控制，timeout<0 采用默认超时。
func (c *RPCClient) Request(ctx context.Context, method string, params any, timeout time.Duration) (json.RawMessage, error) {
	if method == "" {
		return nil, &RPCError{Code: JSONRPCInvalidParams, Message: "JSON-RPC method must be non-empty"}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	c.mu.Lock()
	if c.closed {
		err := c.closedErrLocked()
		c.mu.Unlock()
		return nil, err
	}
	if len(c.pending) >= c.maxPendingRPC {
		c.mu.Unlock()
		return nil, &RPCError{Code: JSONRPCInternalError, Message: fmt.Sprintf("Too many pending JSON-RPC requests (limit %d)", c.maxPendingRPC)}
	}
	c.nextID++
	id := c.nextID
	entry := &pendingRPC{resultCh: make(chan rpcResponseResult, 1)}
	c.pending[id] = entry
	c.mu.Unlock()

	frame := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		frame["params"] = params
	}
	if err := c.writeMessage(ctx, frame); err != nil {
		c.takePending(id)
		return nil, err
	}

	if timeout < 0 {
		timeout = c.defaultTimeout
	}
	var timer <-chan time.Time
	if timeout > 0 {
		t := time.NewTimer(timeout)
		defer t.Stop()
		timer = t.C
	}

	select {
	case res := <-entry.resultCh:
		return res.raw, res.err
	case <-timer:
		if c.takePending(id) != nil {
			c.sendCancelOrdered(id)
		}
		return nil, fmt.Errorf("ACP JSON-RPC request %q (id=%d) timed out after %v", method, id, timeout)
	case <-ctx.Done():
		if c.takePending(id) != nil {
			c.sendCancelOrdered(id)
		}
		return nil, ctx.Err()
	}
}

// Notify 发送出站 JSON-RPC 2.0 单向通知。
func (c *RPCClient) Notify(ctx context.Context, method string, params any) error {
	if method == "" {
		return &RPCError{Code: JSONRPCInvalidParams, Message: "JSON-RPC method must be non-empty"}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	c.mu.Lock()
	if c.closed {
		err := c.closedErrLocked()
		c.mu.Unlock()
		return err
	}
	c.mu.Unlock()

	frame := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		frame["params"] = params
	}
	return c.writeMessage(ctx, frame)
}

// Dispose 主动关闭传输层、退订事件并失败所有在途请求。
func (c *RPCClient) Dispose(reason string, err error) {
	if reason == "" {
		reason = "disposed"
	}
	if err == nil {
		err = fmt.Errorf("ACP JSON-RPC client closed: %s", reason)
	}
	c.closeInternal(CloseInfo{Reason: reason, Err: err})
}

func (c *RPCClient) closedErrLocked() error {
	if c.closeInfo != nil && c.closeInfo.Err != nil {
		return c.closeInfo.Err
	}
	return errors.New("ACP JSON-RPC transport is closed")
}

// writeMessage 串行编码 NDJSON 帧、校验 32 MiB 上限并按 180 KiB 分片顺序写入。
func (c *RPCClient) writeMessage(ctx context.Context, msg any) error {
	if c.IsClosed() {
		c.mu.Lock()
		err := c.closedErrLocked()
		c.mu.Unlock()
		return err
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if len(raw) > c.maxLineBytes {
		return &RPCError{
			Code:    JSONRPCInvalidParams,
			Message: fmt.Sprintf("outbound ACP JSON-RPC frame exceeded limit (%d > %d bytes)", len(raw), c.maxLineBytes),
		}
	}

	c.writeMu.Lock()
	partial, werr := enginekit.WriteChunked(ctx, c.bridge, c.procID, raw, c.closedCh, c.writeRetry)
	c.writeMu.Unlock()
	if partial && werr != nil {
		// 帧已部分写出且未以 \n 结束，立即关流避免半帧污染后续 NDJSON 帧。
		c.closeInternal(CloseInfo{Reason: "partial_write_failed", Err: werr})
	}
	return werr
}

// sendCancelOrdered 在原请求发出之后顺序写入 $/cancel_request 通知，避免取消乱序。
func (c *RPCClient) sendCancelOrdered(id int64) {
	if c.IsClosed() {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(c.baseCtx, 2*time.Second)
		defer cancel()
		// 取消通知属 best-effort，发送失败不影响原请求已返回的超时/取消错误。
		_ = c.writeMessage(ctx, map[string]any{
			"jsonrpc": "2.0",
			"method":  "$/cancel_request",
			"params":  map[string]any{"requestId": id},
		})
	}()
}
