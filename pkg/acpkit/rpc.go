// rpc.go 实现面向 enginekit.Process 原生管道的双向 NDJSON JSON-RPC 2.0 传输客户端核心：
// 32 MiB 单帧封顶、128 在途请求上限、有序关联取消、WireLog 原始帧钩子与并发安全生命周期管理。
package acpkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

const (
	// MaxNDJSONLineBytes 为单条入站/出站 NDJSON JSON-RPC 帧的默认硬上限（32 MiB）。
	MaxNDJSONLineBytes = 32 * 1024 * 1024
	// MaxPendingRPC 为单连接最大同时在途出站请求数。
	MaxPendingRPC = 128

	// 标准 JSON-RPC 2.0 与 ACP 扩展错误码。
	JSONRPCInvalidRequest      = -32600
	JSONRPCMethodNotFound      = -32601
	JSONRPCInvalidParams       = -32602
	JSONRPCInternalError       = -32603
	JSONRPCAuthRequired        = -32000
	JSONRPCDirectoryNotTrusted = -32001
	JSONRPCResourceNotFound    = -32002
	JSONRPCSessionBusy         = -32003

	defaultRPCTimeout    = 120 * time.Second
	maxStderrTailBytes   = 8 * 1024
	maxExitStderrBytes   = 4 * 1024
	oversizedPrefixBytes = 2048

	// CloseReason* 标识可区分的传输层关闭与强制退休原因，供取消兜底与静默诊断消费。
	CloseReasonPromptWriteTimeout = "prompt_write_timeout"
	CloseReasonCancelWriteTimeout = "cancel_write_timeout"
	CloseReasonCancelGraceTimeout = "cancel_grace_timeout"
	CloseReasonSSEStallRecovery   = "sse_stall_recovery"
	CloseReasonDisconnectRecovery = "disconnect_recovery"
)

// WriteStateSnapshot 描述 RPCClient 当前出站 stdin 写入的瞬时只读状态。
type WriteStateSnapshot struct {
	InFlight  bool
	Method    string
	StartedAt time.Time
	Bytes     int
}

// RequestWriteError 表示出站 JSON-RPC 请求在完整写入子进程 stdin 之前即发生传输失败（含写前已关闭、0 字节 EPIPE 与半帧写败）。
type RequestWriteError struct {
	Method string
	Err    error
}

func (e *RequestWriteError) Error() string {
	if e == nil || e.Err == nil {
		return "ACP JSON-RPC request write failed"
	}
	return e.Err.Error()
}

func (e *RequestWriteError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// IsRequestWriteError 报告错误是否发生在出站请求帧完整写入 stdin 之前。
func IsRequestWriteError(err error) bool {
	var werr *RequestWriteError
	return errors.As(err, &werr)
}

func wrapRequestWriteErr(method string, err error) error {
	if err == nil || IsRequestWriteError(err) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var rpcErr *RPCError
	if errors.As(err, &rpcErr) {
		return err
	}
	return &RequestWriteError{Method: method, Err: err}
}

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
	msg := strings.TrimSpace(e.Message)
	if msg == "" {
		msg = fmt.Sprintf("ACP JSON-RPC error %d", e.Code)
	}
	var extras []string
	if e.Code != 0 {
		extras = append(extras, fmt.Sprintf("code=%d", e.Code))
	}
	if detail := summarizeRPCErrorData(e.Data); detail != "" && !strings.Contains(strings.ToLower(msg), strings.ToLower(detail)) {
		extras = append(extras, detail)
	}
	if len(extras) == 0 {
		return msg
	}
	return fmt.Sprintf("%s (%s)", msg, strings.Join(extras, "; "))
}

func summarizeRPCErrorData(data any) string {
	if data == nil {
		return ""
	}
	switch v := data.(type) {
	case string:
		return SanitizeWireSummary(v)
	case map[string]any:
		var parts []string
		for _, k := range []string{"errorKind", "errorName", "reason", "details", "detail"} {
			if val := extractErrorFieldText(v[k]); val != "" {
				parts = append(parts, k+"="+SanitizeWireSummary(val))
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, "; ")
		}
		if msg := extractErrorFieldText(v["message"]); msg != "" {
			return SanitizeWireSummary(msg)
		}
		if errText := extractErrorFieldText(v["error"]); errText != "" {
			return SanitizeWireSummary(errText)
		}
	}
	return ""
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

// RPCClientOptions 配置面向原生子进程管道的 NDJSON JSON-RPC 2.0 客户端。
type RPCClientOptions struct {
	Process             enginekit.Process
	MaxLineBytes        int
	MaxPendingRPC       int
	DefaultTimeout      time.Duration
	OnRequest           InboundRequestHandler
	OnNotification      InboundNotificationHandler
	OnStderr            func(string)
	OnStderrChunk       func(raw []byte)
	OnWireFrame         func(dir string, raw []byte)
	OnProtocolError     func(error, string)
	OnOversizedToolCall func(sessionID, toolCallID string)
	OnClose             func(CloseInfo)
}

type pendingRPC struct {
	resultCh chan rpcResponseResult
}

type rpcResponseResult struct {
	raw json.RawMessage
	err error
}

// RPCClient 封装单条直跑子进程原生管道上的双向 NDJSON JSON-RPC 2.0 通信。
type RPCClient struct {
	proc           enginekit.Process
	maxLineBytes   int
	maxPendingRPC  int
	defaultTimeout time.Duration

	mu                  sync.Mutex
	lineMu              sync.Mutex
	writeSem            chan struct{}
	writeStateMu        sync.Mutex
	writeState          WriteStateSnapshot
	onRequest           InboundRequestHandler
	onNotification      InboundNotificationHandler
	onStderr            func(string)
	onStderrChunk       func([]byte)
	onWireFrame         func(dir string, raw []byte)
	onProtocolError     func(error, string)
	onOversizedToolCall func(sessionID, toolCallID string)
	onClose             func(CloseInfo)

	pending         map[int64]*pendingRPC
	inboundCancels  map[string]context.CancelFunc
	nextID          int64
	lineBuf         []byte
	discardingLine  bool
	discardObserved int
	discardPrefix   []byte
	stderrTail      []byte
	closed          bool
	closeInfo       *CloseInfo
	closedCh        chan struct{}
	stdoutDone      chan struct{}
	stderrDone      chan struct{}
	exitDone        chan struct{}
	exitErr         error
	baseCtx         context.Context
	cancelBase      context.CancelFunc
}

// NewRPCClient 基于 enginekit.Process 构造双向 NDJSON JSON-RPC 2.0 客户端并启动原生管道读循环。
func NewRPCClient(opts RPCClientOptions) (*RPCClient, error) {
	if opts.Process == nil || opts.Process.Stdin() == nil || opts.Process.Stdout() == nil {
		return nil, errors.New("acpkit.NewRPCClient requires Process with non-nil Stdin and Stdout")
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
	writeSem := make(chan struct{}, 1)
	writeSem <- struct{}{}
	c := &RPCClient{
		proc:                opts.Process,
		maxLineBytes:        maxLine,
		maxPendingRPC:       maxPend,
		defaultTimeout:      defTimeout,
		writeSem:            writeSem,
		onRequest:           opts.OnRequest,
		onNotification:      opts.OnNotification,
		onStderr:            opts.OnStderr,
		onStderrChunk:       opts.OnStderrChunk,
		onWireFrame:         opts.OnWireFrame,
		onProtocolError:     opts.OnProtocolError,
		onOversizedToolCall: opts.OnOversizedToolCall,
		onClose:             opts.OnClose,
		pending:             make(map[int64]*pendingRPC),
		inboundCancels:      make(map[string]context.CancelFunc),
		closedCh:            make(chan struct{}),
		stdoutDone:          make(chan struct{}),
		stderrDone:          make(chan struct{}),
		exitDone:            make(chan struct{}),
		baseCtx:             baseCtx,
		cancelBase:          cancelBase,
	}

	if opts.Process.Stderr() != nil {
		go c.readStderrLoop(opts.Process.Stderr())
	} else {
		close(c.stderrDone)
	}
	go c.watchProcessExit()
	go c.readStdoutLoop(opts.Process.Stdout())
	return c, nil
}

// Process 返回底层直跑子进程句柄。
func (c *RPCClient) Process() enginekit.Process { return c.proc }

// PID 返回底层直跑子进程 PID。
func (c *RPCClient) PID() int {
	if c == nil || c.proc == nil {
		return 0
	}
	return c.proc.PID()
}

// IsClosed 报告传输层是否已关闭。
func (c *RPCClient) IsClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// Closed 返回传输层关闭时即刻关闭的只读信号通道。
func (c *RPCClient) Closed() <-chan struct{} { return c.closedCh }

// CloseInfo 返回传输层关闭诊断信息；尚未关闭时返回 ok=false。
func (c *RPCClient) CloseInfo() (CloseInfo, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closeInfo == nil {
		return CloseInfo{}, false
	}
	return *c.closeInfo, true
}

// WriteState 返回当前出站 stdin 写入的瞬时状态快照（永不在写 I/O 上阻塞）。
func (c *RPCClient) WriteState() WriteStateSnapshot {
	if c == nil {
		return WriteStateSnapshot{}
	}
	c.writeStateMu.Lock()
	defer c.writeStateMu.Unlock()
	return c.writeState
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

// SetWireHooks 动态更新用于诊断记录（如 WireLog）的收发帧与 stderr 原始字节回调。
func (c *RPCClient) SetWireHooks(onFrame func(dir string, raw []byte), onStderrChunk func(raw []byte)) {
	c.mu.Lock()
	c.onWireFrame = onFrame
	c.onStderrChunk = onStderrChunk
	c.mu.Unlock()
}

// SetOversizedToolCallHandler 更新超长通知帧命中 toolCallId 时的回调，供审批层将该调用标为 unreadable（Fail-Closed）。
func (c *RPCClient) SetOversizedToolCallHandler(fn func(sessionID, toolCallID string)) {
	c.mu.Lock()
	c.onOversizedToolCall = fn
	c.mu.Unlock()
}

// Request 发送出站 JSON-RPC 2.0 请求并等待响应；timeout==0 仅受 ctx 控制，timeout<0 采用默认超时。
func (c *RPCClient) Request(ctx context.Context, method string, params any, timeout time.Duration) (json.RawMessage, error) {
	return c.RequestWithWriteNotify(ctx, method, params, timeout, nil)
}

// RequestWithWriteNotify 发送出站 JSON-RPC 2.0 请求并在帧写出（或写前失败）后立即触发 onWritten，
// 供 session/prompt 与 session/cancel 建立严格的管道写帧顺序屏障。
func (c *RPCClient) RequestWithWriteNotify(
	ctx context.Context,
	method string,
	params any,
	timeout time.Duration,
	onWritten func(error),
) (json.RawMessage, error) {
	return c.requestWithWriteHooks(ctx, method, params, timeout, nil, onWritten)
}

// requestWithWriteHooks 在 RequestWithWriteNotify 基础上增加写前回调 beforeWrite：
// beforeWrite 在 writeSem 写门闩内、实际写入 stdin 之前触发，用于解除 promptPending 避免极速回环丢失 state_update(idle)；
// onWritten 在 writeAllBytes 完成后触发，维持 session/prompt 与 session/cancel 的写帧顺序屏障。
func (c *RPCClient) requestWithWriteHooks(
	ctx context.Context,
	method string,
	params any,
	timeout time.Duration,
	beforeWrite func(),
	onWritten func(error),
) (json.RawMessage, error) {
	notifyWritten := func(err error) {
		if onWritten != nil {
			onWritten(err)
			onWritten = nil
		}
	}
	if method == "" {
		err := &RPCError{Code: JSONRPCInvalidParams, Message: "JSON-RPC method must be non-empty"}
		notifyWritten(err)
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		notifyWritten(err)
		return nil, err
	}

	c.mu.Lock()
	if c.closed {
		err := wrapRequestWriteErr(method, c.closedErrLocked())
		c.mu.Unlock()
		notifyWritten(err)
		return nil, err
	}
	if len(c.pending) >= c.maxPendingRPC {
		c.mu.Unlock()
		err := &RPCError{Code: JSONRPCInternalError, Message: fmt.Sprintf("Too many pending JSON-RPC requests (limit %d)", c.maxPendingRPC)}
		notifyWritten(err)
		return nil, err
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
	if err := c.writeMessageWithHook(ctx, method, frame, beforeWrite); err != nil {
		c.takePending(id)
		wrapped := wrapRequestWriteErr(method, err)
		notifyWritten(wrapped)
		return nil, wrapped
	}
	notifyWritten(nil)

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
	return c.writeMessageWithMethod(ctx, method, frame)
}

// Dispose 主动关闭传输层、取消全部入站处理并失败所有在途出站请求。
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

// writeMessage 串行编码 NDJSON 帧、校验 32 MiB 上限并直接写入子进程原生 stdin 管道。
func (c *RPCClient) writeMessage(ctx context.Context, msg any) error {
	return c.writeMessageWithHook(ctx, "", msg, nil)
}

func (c *RPCClient) writeMessageWithMethod(ctx context.Context, method string, msg any) error {
	return c.writeMessageWithHook(ctx, method, msg, nil)
}

func (c *RPCClient) acquireWriteGate(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-c.writeSem:
		return nil
	case <-c.closedCh:
		c.mu.Lock()
		err := c.closedErrLocked()
		c.mu.Unlock()
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *RPCClient) writeMessageWithHook(ctx context.Context, method string, msg any, beforeWrite func()) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.IsClosed() {
		c.mu.Lock()
		err := c.closedErrLocked()
		c.mu.Unlock()
		return err
	}
	payload, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	raw := make([]byte, len(payload)+1)
	copy(raw, payload)
	raw[len(payload)] = '\n'
	if len(raw) > c.maxLineBytes {
		return &RPCError{
			Code:    JSONRPCInvalidParams,
			Message: fmt.Sprintf("outbound ACP JSON-RPC frame exceeded limit (%d > %d bytes)", len(raw), c.maxLineBytes),
		}
	}

	if err := c.acquireWriteGate(ctx); err != nil {
		return err
	}
	defer func() { c.writeSem <- struct{}{} }()

	if c.IsClosed() {
		c.mu.Lock()
		err := c.closedErrLocked()
		c.mu.Unlock()
		return err
	}
	// 先触发出站帧钩子与写前回调再写入管道：
	// 1) 保证诊断日志中出站帧仍早于入站响应；
	// 2) 允许调用方在字节进入 stdin 前放开状态机接收，避免极速回环在 writeAllBytes 返回前推送的 state_update(idle) 被丢弃。
	c.notifyWireFrame("out", payload)
	if beforeWrite != nil {
		beforeWrite()
	}

	c.writeStateMu.Lock()
	c.writeState = WriteStateSnapshot{
		InFlight:  true,
		Method:    method,
		StartedAt: time.Now(),
		Bytes:     len(raw),
	}
	c.writeStateMu.Unlock()
	defer func() {
		c.writeStateMu.Lock()
		c.writeState = WriteStateSnapshot{}
		c.writeStateMu.Unlock()
	}()

	// 若带有超时/取消的 ctx 在 writeAllBytes 阻塞期间到期，主动关闭传输（进而关闭 stdin）以解除管道死锁。
	var writeFinished atomic.Bool
	var stopCancelWatch func() bool
	if ctx.Done() != nil {
		stopCancelWatch = context.AfterFunc(ctx, func() {
			if writeFinished.Load() {
				return
			}
			reason := "stdin_write_timeout"
			switch method {
			case "session/cancel":
				reason = CloseReasonCancelWriteTimeout
			case "session/prompt":
				reason = CloseReasonPromptWriteTimeout
			}
			c.closeInternal(CloseInfo{Reason: reason, Err: ctx.Err()})
		})
	}
	written, werr := writeAllBytes(c.proc.Stdin(), raw)
	writeFinished.Store(true)
	if stopCancelWatch != nil {
		stopCancelWatch()
	}
	if werr != nil && ctx.Err() != nil {
		werr = ctx.Err()
	}
	if written > 0 && werr != nil {
		// 帧已部分写出且未以 \n 结束，立即关流避免半帧污染后续 NDJSON 帧。
		c.closeInternal(CloseInfo{Reason: "partial_write_failed", Err: werr})
	}
	return werr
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

// sendCancelOrdered 在原请求发出之后顺序写入 $/cancel_request 通知，避免取消乱序。
func (c *RPCClient) sendCancelOrdered(id int64) {
	if c.IsClosed() {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(c.baseCtx, 2*time.Second)
		defer cancel()
		// 取消通知属 best-effort，发送失败不影响原请求已返回的超时/取消错误。
		_ = c.writeMessageWithMethod(ctx, "$/cancel_request", map[string]any{
			"jsonrpc": "2.0",
			"method":  "$/cancel_request",
			"params":  map[string]any{"requestId": id},
		})
	}()
}

type oversizedFrameMeta struct {
	isJSONObj  bool
	method     string
	id         any
	hasID      bool
	sessionID  string
	toolCallID string
}

func classifyOversizedPrefix(prefix []byte) oversizedFrameMeta {
	trimmed := bytes.TrimSpace(prefix)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return oversizedFrameMeta{}
	}
	meta := oversizedFrameMeta{isJSONObj: true}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()

	type frameState struct {
		kind      byte
		expectKey bool
		key       string
	}
	var stack []frameState
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		if delim, ok := tok.(json.Delim); ok {
			switch delim {
			case '{', '[':
				if n := len(stack); n > 0 && stack[n-1].kind == '{' {
					stack[n-1].expectKey = true
				}
				stack = append(stack, frameState{kind: byte(delim), expectKey: delim == '{'})
			case '}', ']':
				if len(stack) > 0 {
					stack = stack[:len(stack)-1]
				}
			}
			continue
		}
		depth := len(stack)
		if depth == 0 {
			break
		}
		top := &stack[depth-1]
		if top.kind != '{' {
			continue
		}
		if top.expectKey {
			if k, ok := tok.(string); ok {
				top.key = k
				top.expectKey = false
			}
			continue
		}
		key := top.key
		top.expectKey = true
		if depth == 1 {
			switch key {
			case "method":
				if s, ok := tok.(string); ok && meta.method == "" {
					meta.method = strings.TrimSpace(s)
				}
			case "id":
				if !meta.hasID {
					switch v := tok.(type) {
					case string:
						meta.id = v
						meta.hasID = true
					case json.Number:
						if len(prefix) < oversizedPrefixBytes || int(dec.InputOffset()) < len(trimmed) {
							if n, nerr := v.Int64(); nerr == nil {
								meta.id = n
								meta.hasID = true
							}
						}
					}
				}
			}
		}
		if key == "sessionId" && meta.sessionID == "" {
			if s, ok := tok.(string); ok {
				meta.sessionID = strings.TrimSpace(s)
			}
		}
		if key == "toolCallId" && meta.toolCallID == "" {
			if s, ok := tok.(string); ok {
				meta.toolCallID = strings.TrimSpace(s)
			}
		}
	}
	return meta
}
