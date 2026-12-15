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
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

const (
	// MaxNDJSONLineBytes 为单条入站/出站 NDJSON JSON-RPC 帧的默认硬上限（32 MiB）。
	MaxNDJSONLineBytes = 32 * 1024 * 1024
	// MaxPendingRPC 为单连接最大同时在途出站请求数。
	MaxPendingRPC = 128

	// 标准 JSON-RPC 2.0 与 ACP 认证错误码。
	JSONRPCInvalidRequest = -32600
	JSONRPCMethodNotFound = -32601
	JSONRPCInvalidParams  = -32602
	JSONRPCInternalError  = -32603
	JSONRPCAuthRequired   = -32000

	defaultRPCTimeout    = 120 * time.Second
	maxStderrTailBytes   = 8 * 1024
	maxExitStderrBytes   = 4 * 1024
	oversizedPrefixBytes = 2048
)

var (
	stderrBearerRe      = regexp.MustCompile(`(?i)\b(bearer)\s+[^\s"',;)}\]]+`)
	stderrAuthBasicRe   = regexp.MustCompile(`(?i)((?:proxy-)?authorization["']?\s*[:=]\s*["']?basic\s+)[^\s"',;)}\]]+`)
	stderrPlainBasicRe  = regexp.MustCompile(`\b(Basic)\s+(?:[A-Za-z0-9+/]*[A-Z0-9+/][A-Za-z0-9+/=]{5,}|[A-Za-z0-9+/]{6,}=+)`)
	stderrAPIKeyHdrRe   = regexp.MustCompile(`(?i)(x-api-key["']?\s*[:=]\s*["']?)[^\s"',;)}\]]+`)
	stderrTokenSecretRe = regexp.MustCompile(`\b(sk-[A-Za-z0-9_-]{8,}|ghp_[A-Za-z0-9]{8,}|xox[A-Za-z]-[A-Za-z0-9-]{8,}|glpat-[A-Za-z0-9_-]{8,}|AIza[0-9A-Za-z_-]{16,})`)
	stderrPairHashRe    = regexp.MustCompile(`(/pair#)[^\s"',;)}\]]+`)
	stderrGoogleAuthRe  = regexp.MustCompile(`(?i)(accounts\.google\.com[^\s?"',;)}\]]*\?)[^\s"',;)}\]]+`)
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
	writeMu             sync.Mutex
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
	c := &RPCClient{
		proc:                opts.Process,
		maxLineBytes:        maxLine,
		maxPendingRPC:       maxPend,
		defaultTimeout:      defTimeout,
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
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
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

	c.writeMu.Lock()
	if c.IsClosed() {
		c.writeMu.Unlock()
		c.mu.Lock()
		err := c.closedErrLocked()
		c.mu.Unlock()
		return err
	}
	// 先触发出站帧钩子再写入管道，保证在极快回环响应下诊断日志中出站帧仍早于入站响应。
	c.notifyWireFrame("out", payload)
	written, werr := writeAllBytes(c.proc.Stdin(), raw)
	c.writeMu.Unlock()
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
		_ = c.writeMessage(ctx, map[string]any{
			"jsonrpc": "2.0",
			"method":  "$/cancel_request",
			"params":  map[string]any{"requestId": id},
		})
	}()
}

// SanitizeStderrExcerpt 对进程退出诊断 stderr 执行完整脱敏并按 UTF-8 字符边界安全截取末尾最多 4 KiB：
// 替换本机 HOME/USERPROFILE 为 ~，并打码 Bearer/Basic/x-api-key/sk-/ghp_/xox*/glpat-/AIza//pair#/accounts.google.com 凭据。
func SanitizeStderrExcerpt(text string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	clean := enginekit.SanitizeUTF8(text)
	clean = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r == '\r' {
			return -1
		}
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, clean)
	for _, home := range collectUserHomePrefixes() {
		clean = strings.ReplaceAll(clean, home, "~")
	}
	clean = stderrBearerRe.ReplaceAllString(clean, "$1 [REDACTED]")
	clean = stderrAuthBasicRe.ReplaceAllString(clean, "${1}[REDACTED]")
	clean = stderrPlainBasicRe.ReplaceAllString(clean, "$1 [REDACTED]")
	clean = stderrAPIKeyHdrRe.ReplaceAllString(clean, "${1}[REDACTED]")
	clean = stderrTokenSecretRe.ReplaceAllString(clean, "[REDACTED]")
	clean = stderrPairHashRe.ReplaceAllString(clean, "${1}[REDACTED]")
	clean = stderrGoogleAuthRe.ReplaceAllString(clean, "${1}[REDACTED]")
	clean = strings.TrimSpace(clean)
	return strings.TrimSpace(tailUTF8(clean, maxExitStderrBytes))
}

func collectUserHomePrefixes() []string {
	candidates := []string{os.Getenv("HOME"), os.Getenv("USERPROFILE")}
	if h, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, h)
	}
	seen := make(map[string]struct{}, len(candidates)*2)
	var out []string
	add := func(raw string) {
		trimmed := strings.TrimRight(strings.TrimSpace(raw), `/\`)
		if len(trimmed) <= 1 {
			return
		}
		if _, dup := seen[trimmed]; !dup {
			seen[trimmed] = struct{}{}
			out = append(out, trimmed)
		}
		slashed := filepath.ToSlash(trimmed)
		if len(slashed) > 1 {
			if _, dup := seen[slashed]; !dup {
				seen[slashed] = struct{}{}
				out = append(out, slashed)
			}
		}
	}
	for _, c := range candidates {
		add(c)
	}
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

func tailUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	start := len(s) - maxBytes
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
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
