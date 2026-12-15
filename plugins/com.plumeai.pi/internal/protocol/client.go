// client.go 实现面向 Pi --mode rpc 的严格 LF-JSONL 双向协议客户端：
// 按单字节 LF 切分帧（不错误拆分 U+2028/U+2029）、按 id 并发关联请求响应，并独立隔离事件与 Extension UI 回调。
package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	// DefaultMaxLineBytes 为单条 JSONL 记录允许的最大缓冲字节数（16 MiB），覆盖大图/长输出场景并防止无限增长。
	DefaultMaxLineBytes = 16 * 1024 * 1024
	// DefaultStderrTailBytes 为保留的 stderr 尾部诊断缓冲上限（16 KiB）。
	DefaultStderrTailBytes = 16 * 1024
	// DefaultRequestTimeout 为单次 RPC 请求默认超时时间。
	DefaultRequestTimeout = 30 * time.Second
)

// ClientOptions 配置 Pi RPC 双向客户端的底层管道、帧上限与回调。
type ClientOptions struct {
	Bridge        ProcessStdio
	ProcID        string
	MaxLineBytes  int
	Logger        Logger
	OnEvent       func(RawEvent)
	OnExtensionUI func(ExtensionUIRequest)
	OnExit        func(exitCode int, signal string, err error)
}

type pendingRequest struct {
	command string
	ch      chan rpcCallResult
}

type rpcCallResult struct {
	resp RPCResponse
	err  error
}

// Client 封装单个运行中 pi --mode rpc 子进程的 JSONL 双向通信状态。
type Client struct {
	bridge       ProcessStdio
	procID       string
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
	unsubStdio    func()
	onEvent       func(RawEvent)
	onExtensionUI func(ExtensionUIRequest)
	onExit        func(exitCode int, signal string, err error)
}

// NewClient 基于已启动的受控子进程创建 Pi RPC 客户端并立即订阅其保序 stdio 事件流。
func NewClient(opts ClientOptions) (*Client, error) {
	if opts.Bridge == nil || strings.TrimSpace(opts.ProcID) == "" {
		return nil, errors.New("protocol.NewClient requires Bridge and ProcID")
	}
	maxLine := opts.MaxLineBytes
	if maxLine <= 0 {
		maxLine = DefaultMaxLineBytes
	}
	c := &Client{
		bridge:        opts.Bridge,
		procID:        strings.TrimSpace(opts.ProcID),
		maxLineBytes:  maxLine,
		logger:        opts.Logger,
		closedCh:      make(chan struct{}),
		pending:       make(map[string]*pendingRequest),
		onEvent:       opts.OnEvent,
		onExtensionUI: opts.OnExtensionUI,
		onExit:        opts.OnExit,
	}
	c.unsubStdio = opts.Bridge.OnEvent(c.procID, c.handleStdioEvent)
	return c, nil
}

// ProcID 返回当前客户端绑定的受控子进程 ID。
func (c *Client) ProcID() string { return c.procID }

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
	partial, err := enginekit.WriteChunked(ctx, c.bridge, c.procID, line, c.closedCh, enginekit.WriteRetryOptions{})
	if err != nil {
		if partial {
			// 半帧已写出时连接帧边界已损坏，立即关闭防协议错位。
			c.Close(fmt.Errorf("partial stdin write broke framing: %w", err))
		}
		return err
	}
	return nil
}

// Close 幂等关闭客户端、退订 stdio 事件并唤醒所有在途请求。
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
	unsub := c.unsubStdio
	c.unsubStdio = nil
	pending := c.pending
	c.pending = nil
	close(c.closedCh)
	c.mu.Unlock()

	if unsub != nil {
		unsub()
	}
	for _, p := range pending {
		p.ch <- rpcCallResult{err: reason}
	}
}

func (c *Client) handleStdioEvent(ev pluginapi.ProcessStdioEvent) {
	switch ev.Kind {
	case "stdout":
		raw := enginekit.DecodeStdioChunk(ev, true)
		if len(raw) > 0 {
			c.feedStdoutBytes(raw)
		}
	case "stderr":
		raw := enginekit.DecodeStdioChunk(ev, false)
		if len(raw) > 0 {
			c.mu.Lock()
			c.stderrTail = enginekit.AppendValidUTF8Tail(c.stderrTail, raw, DefaultStderrTailBytes)
			c.mu.Unlock()
		}
	case "exit":
		tail := c.StderrTail()
		msg := fmt.Sprintf("pi process exited (code=%d", ev.ExitCode)
		if ev.Signal != "" {
			msg += ", signal=" + ev.Signal
		}
		msg += ")"
		if tail != "" {
			msg += ": " + tail
		}
		exitErr := errors.New(msg)
		c.mu.Lock()
		onExit := c.onExit
		c.mu.Unlock()
		c.Close(exitErr)
		if onExit != nil {
			onExit(ev.ExitCode, ev.Signal, exitErr)
		}
	case "error":
		msg := strings.TrimSpace(ev.Message)
		if msg == "" {
			msg = "pi stdio transport error"
		}
		err := errors.New(msg)
		c.mu.Lock()
		onExit := c.onExit
		c.mu.Unlock()
		c.Close(err)
		if onExit != nil {
			onExit(-1, "", err)
		}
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
				c.logger.Warn("Dropped oversized Pi RPC line exceeding limit", "procId", c.procID, "limit", c.maxLineBytes)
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
					c.logger.Warn("Dropped oversized Pi RPC line exceeding limit", "procId", c.procID, "limit", c.maxLineBytes)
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
			c.logger.Warn("Ignoring non-JSON line from Pi stdout", "procId", c.procID, "error", err.Error())
		}
		return
	}

	switch header.Type {
	case RecordTypeResponse:
		var resp RPCResponse
		if err := json.Unmarshal(raw, &resp); err != nil {
			if c.logger != nil {
				c.logger.Warn("Failed to decode Pi RPC response", "procId", c.procID, "error", err.Error())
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
				c.logger.Warn("Failed to decode Pi extension_ui_request", "procId", c.procID, "error", err.Error())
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
								c.logger.Error("Recovered panic in Pi extension UI handler", "procId", c.procID, "method", r.Method, "panic", rec)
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
