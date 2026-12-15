// client.go 实现面向 Pi --mode rpc 的严格 LF-JSONL 双向协议客户端：
// 按单字节 LF 切分帧（不错误拆分 U+2028/U+2029）、按 id 并发关联请求响应，并独立隔离事件与 Extension UI 回调。
package protocol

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
	// DefaultMaxLineBytes 为单条 JSONL 记录允许的最大缓冲字节数（16 MiB），覆盖大图/长输出场景并防止无限增长。
	DefaultMaxLineBytes = 16 * 1024 * 1024
	// DefaultStderrTailBytes 为保留的 stderr 尾部诊断缓冲上限（16 KiB）。
	DefaultStderrTailBytes = 16 * 1024
	// DefaultRequestTimeout 为单次 RPC 请求默认超时时间。
	DefaultRequestTimeout = 30 * time.Second

	stdioReadChunkBytes = 32 * 1024
)

// ClientOptions 配置 Pi RPC 双向客户端的原生直跑子进程、帧上限与回调。
type ClientOptions struct {
	Proc          enginekit.Process
	MaxLineBytes  int
	Logger        Logger
	OnEvent       func(RawEvent)
	OnExtensionUI func(ExtensionUIRequest)
	OnExit        func(err error)
}

type pendingRequest struct {
	command string
	ch      chan rpcCallResult
}

type rpcCallResult struct {
	resp RPCResponse
	err  error
}

// Client 封装单个运行中 pi --mode rpc 子进程的原生管道 JSONL 双向通信状态。
type Client struct {
	proc         enginekit.Process
	maxLineBytes int
	logger       Logger

	nextReqID atomic.Uint64
	writeMu   sync.Mutex

	mu            sync.Mutex
	closed        bool
	closeErr      error
	closedCh      chan struct{}
	pending       map[string]*pendingRequest
	lineBuf       []byte
	droppingLine  bool
	stderrTail    []byte
	onEvent       func(RawEvent)
	onExtensionUI func(ExtensionUIRequest)
	onExit        func(err error)
}

// NewClient 基于已启动的 enginekit.Process 创建 Pi RPC 客户端并立即启动原生 stdout/stderr 读循环。
func NewClient(opts ClientOptions) (*Client, error) {
	if opts.Proc == nil || opts.Proc.Stdin() == nil || opts.Proc.Stdout() == nil {
		return nil, errors.New("protocol.NewClient requires Proc with non-nil Stdin and Stdout")
	}
	maxLine := opts.MaxLineBytes
	if maxLine <= 0 {
		maxLine = DefaultMaxLineBytes
	}
	c := &Client{
		proc:          opts.Proc,
		maxLineBytes:  maxLine,
		logger:        opts.Logger,
		closedCh:      make(chan struct{}),
		pending:       make(map[string]*pendingRequest),
		onEvent:       opts.OnEvent,
		onExtensionUI: opts.OnExtensionUI,
		onExit:        opts.OnExit,
	}
	stdoutDone := make(chan struct{})
	stderrDone := make(chan struct{})
	go c.readStdoutLoop(stdoutDone)
	go c.readStderrLoop(stderrDone)
	go c.waitExitLoop(stdoutDone, stderrDone)
	return c, nil
}

// PID 返回当前客户端绑定的底层进程号。
func (c *Client) PID() int {
	if c == nil || c.proc == nil {
		return 0
	}
	return c.proc.PID()
}

// Proc 返回底层直跑子进程句柄。
func (c *Client) Proc() enginekit.Process {
	if c == nil {
		return nil
	}
	return c.proc
}

// Closed 返回客户端关闭或底层进程退出时关闭的只读信号通道。
func (c *Client) Closed() <-chan struct{} { return c.closedCh }

// IsClosed 报告客户端是否已关闭。
func (c *Client) IsClosed() bool {
	if c == nil {
		return true
	}
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	return closed
}

// CloseErr 返回客户端关闭原因。
func (c *Client) CloseErr() error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	err := c.closeErr
	c.mu.Unlock()
	return err
}

// SetHandlers 动态替换当前客户端的会话事件与 Extension UI 处理器（供多回合复用同一进程时按回合切换）。
func (c *Client) SetHandlers(onEvent func(RawEvent), onUI func(ExtensionUIRequest)) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.onEvent = onEvent
	c.onExtensionUI = onUI
	c.mu.Unlock()
}

// StderrTail 返回最新保留的脱敏 stderr 诊断尾部文本。
func (c *Client) StderrTail() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	tail := strings.TrimSpace(string(c.stderrTail))
	c.mu.Unlock()
	return tail
}

// Request 向 Pi stdin 发送一条带自动关联 ID 的 JSONL 命令并等待对应 response。
func (c *Client) Request(ctx context.Context, payload map[string]any, timeout time.Duration) (RPCResponse, error) {
	if c == nil {
		return RPCResponse{}, errors.New("pi rpc client is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return RPCResponse{}, err
	}
	cmdType, _ := payload["type"].(string)
	if strings.TrimSpace(cmdType) == "" {
		return RPCResponse{}, errors.New("pi rpc command missing type")
	}

	reqID := fmt.Sprintf("pi-%d", c.nextReqID.Add(1))
	wire := make(map[string]any, len(payload)+1)
	for k, v := range payload {
		wire[k] = v
	}
	wire["id"] = reqID

	encoded, err := json.Marshal(wire)
	if err != nil {
		return RPCResponse{}, fmt.Errorf("marshal pi rpc %s: %w", cmdType, err)
	}
	encoded = append(encoded, '\n')

	pending := &pendingRequest{
		command: cmdType,
		ch:      make(chan rpcCallResult, 1),
	}
	c.mu.Lock()
	if c.closed {
		cerr := c.closeErr
		c.mu.Unlock()
		if cerr == nil {
			cerr = errors.New("pi rpc client is closed")
		}
		return RPCResponse{}, cerr
	}
	c.pending[reqID] = pending
	c.mu.Unlock()

	if err := c.writeLine(ctx, encoded); err != nil {
		c.mu.Lock()
		delete(c.pending, reqID)
		c.mu.Unlock()
		return RPCResponse{}, err
	}

	if timeout <= 0 {
		timeout = DefaultRequestTimeout
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case res := <-pending.ch:
		if res.err != nil {
			return RPCResponse{}, res.err
		}
		if !res.resp.Success {
			msg := strings.TrimSpace(res.resp.Error)
			if msg == "" {
				msg = "unknown error"
			}
			return res.resp, &RPCError{Command: res.resp.Command, Message: msg}
		}
		return res.resp, nil
	case <-timer.C:
		c.mu.Lock()
		delete(c.pending, reqID)
		c.mu.Unlock()
		return RPCResponse{}, fmt.Errorf("pi rpc %s timed out after %s", cmdType, timeout)
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, reqID)
		c.mu.Unlock()
		return RPCResponse{}, ctx.Err()
	}
}

// RespondExtensionUI 向 Pi stdin 发送 extension_ui_response（不产生命令响应）。
func (c *Client) RespondExtensionUI(ctx context.Context, resp ExtensionUIResponse) error {
	if c == nil {
		return errors.New("pi rpc client is nil")
	}
	if resp.Type == "" {
		resp.Type = "extension_ui_response"
	}
	if strings.TrimSpace(resp.ID) == "" {
		return errors.New("extension_ui_response missing id")
	}
	encoded, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	if ctx == nil {
		ctx = context.Background()
	}
	return c.writeLine(ctx, encoded)
}

func (c *Client) writeLine(ctx context.Context, line []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.IsClosed() {
		if err := c.CloseErr(); err != nil {
			return err
		}
		return errors.New("pi rpc client is closed")
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	stdin := c.proc.Stdin()
	written := 0
	for written < len(line) {
		n, err := stdin.Write(line[written:])
		written += n
		if err != nil {
			if written > 0 {
				// 半帧已写出时连接帧边界已损坏，立即关闭防协议错位。
				c.Close(fmt.Errorf("partial stdin write broke framing: %w", err))
			}
			return err
		}
		if n == 0 {
			err := io.ErrShortWrite
			if written > 0 {
				c.Close(fmt.Errorf("partial stdin write broke framing: %w", err))
			}
			return err
		}
	}
	return nil
}

// Close 幂等关闭客户端并唤醒所有在途请求。
func (c *Client) Close(reason error) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	if reason == nil {
		reason = errors.New("pi rpc client closed")
	}
	c.closeErr = reason
	pending := c.pending
	c.pending = nil
	close(c.closedCh)
	c.mu.Unlock()

	for _, p := range pending {
		p.ch <- rpcCallResult{err: reason}
	}
}

func (c *Client) readStdoutLoop(done chan struct{}) {
	defer close(done)
	stdout := c.proc.Stdout()
	if stdout == nil {
		return
	}
	buf := make([]byte, stdioReadChunkBytes)
	for {
		n, err := stdout.Read(buf)
		if n > 0 {
			c.feedStdoutBytes(buf[:n])
		}
		if err != nil {
			return
		}
	}
}

func (c *Client) readStderrLoop(done chan struct{}) {
	defer close(done)
	stderr := c.proc.Stderr()
	if stderr == nil {
		return
	}
	buf := make([]byte, stdioReadChunkBytes)
	for {
		n, err := stderr.Read(buf)
		if n > 0 {
			c.mu.Lock()
			c.stderrTail = enginekit.AppendValidUTF8Tail(c.stderrTail, buf[:n], DefaultStderrTailBytes)
			c.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

func (c *Client) waitExitLoop(stdoutDone, stderrDone <-chan struct{}) {
	waitErr := c.proc.Wait()
	<-stdoutDone
	<-stderrDone

	tail := c.StderrTail()
	var msg string
	if waitErr != nil {
		msg = fmt.Sprintf("pi process exited (%v)", waitErr)
	} else {
		msg = "pi process exited (code=0)"
	}
	if tail != "" {
		msg += ": " + tail
	}
	exitErr := errors.New(msg)
	c.mu.Lock()
	onExit := c.onExit
	c.mu.Unlock()
	c.Close(exitErr)
	if onExit != nil {
		onExit(exitErr)
	}
}

// feedStdoutBytes 严格按单字节 LF (\n) 切分 JSONL 记录，兼容可选前置 CR (\r)，绝不拆分 U+2028/U+2029。
func (c *Client) feedStdoutBytes(chunk []byte) {
	for len(chunk) > 0 {
		nl := bytes.IndexByte(chunk, '\n')
		if nl < 0 {
			c.appendLineFragmentLocked(chunk)
			return
		}
		part := chunk[:nl]
		chunk = chunk[nl+1:]

		c.mu.Lock()
		dropping := c.droppingLine
		if dropping {
			c.droppingLine = false
			c.lineBuf = c.lineBuf[:0]
			c.mu.Unlock()
			if c.logger != nil {
				c.logger.Warn("Dropped oversized Pi RPC line exceeding limit", "pid", c.PID(), "limit", c.maxLineBytes)
			}
			continue
		}
		var line []byte
		if len(c.lineBuf) == 0 {
			line = append([]byte(nil), part...)
		} else {
			if len(c.lineBuf)+len(part) > c.maxLineBytes {
				c.lineBuf = c.lineBuf[:0]
				c.mu.Unlock()
				if c.logger != nil {
					c.logger.Warn("Dropped oversized Pi RPC line exceeding limit", "pid", c.PID(), "limit", c.maxLineBytes)
				}
				continue
			}
			line = append(c.lineBuf, part...)
			c.lineBuf = nil
		}
		c.mu.Unlock()

		if len(line) > 0 && line[len(line)-1] == '\r' {
			line = line[:len(line)-1]
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		c.dispatchRecord(trimmed)
	}
}

func (c *Client) appendLineFragmentLocked(part []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.droppingLine {
		return
	}
	if len(c.lineBuf)+len(part) > c.maxLineBytes {
		c.lineBuf = c.lineBuf[:0]
		c.droppingLine = true
		return
	}
	c.lineBuf = append(c.lineBuf, part...)
}

func (c *Client) dispatchRecord(raw []byte) {
	var header struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &header); err != nil {
		if c.logger != nil {
			c.logger.Warn("Ignoring non-JSON line from Pi stdout", "pid", c.PID(), "error", err.Error())
		}
		return
	}

	switch header.Type {
	case RecordTypeResponse:
		var resp RPCResponse
		if err := json.Unmarshal(raw, &resp); err != nil {
			if c.logger != nil {
				c.logger.Warn("Failed to decode Pi RPC response", "pid", c.PID(), "error", err.Error())
			}
			return
		}
		if resp.ID == "" {
			if c.logger != nil && !resp.Success {
				c.logger.Warn("Pi RPC parse error without request id", "command", resp.Command, "error", resp.Error)
			}
			return
		}
		c.mu.Lock()
		p := c.pending[resp.ID]
		if p != nil {
			delete(c.pending, resp.ID)
		}
		c.mu.Unlock()
		if p != nil {
			p.ch <- rpcCallResult{resp: resp}
		}

	case RecordTypeExtensionUIRequest:
		var req ExtensionUIRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			if c.logger != nil {
				c.logger.Warn("Failed to decode Pi extension_ui_request", "pid", c.PID(), "error", err.Error())
			}
			return
		}
		c.mu.Lock()
		handler := c.onExtensionUI
		c.mu.Unlock()
		if handler != nil {
			if req.IsDialog() {
				// 阻塞式对话框请求走独立协程处理，严禁卡住 stdout 协议读循环；发生异常时兜底发送 cancelled 防止 Pi 永久挂起。
				go func(r ExtensionUIRequest) {
					defer func() {
						if rec := recover(); rec != nil {
							if c.logger != nil {
								c.logger.Error("Recovered panic in Pi extension UI handler", "pid", c.PID(), "method", r.Method, "panic", rec)
							}
							_ = c.RespondExtensionUI(context.Background(), NewCancelUIResponse(r.ID))
						}
					}()
					handler(r)
				}(req)
			} else {
				handler(req)
			}
		} else if req.IsDialog() {
			go func(id string) {
				_ = c.RespondExtensionUI(context.Background(), NewCancelUIResponse(id))
			}(req.ID)
		}

	default:
		if header.Type == "" {
			return
		}
		c.mu.Lock()
		onEvent := c.onEvent
		c.mu.Unlock()
		if onEvent != nil {
			onEvent(RawEvent{
				Type: header.Type,
				Raw:  append(json.RawMessage(nil), raw...),
			})
		}
	}
}
