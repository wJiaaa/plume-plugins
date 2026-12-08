// connection.go 实现 ACP v1/v2 协议连接状态机、initialize 握手、入站安全闸（禁用 fs/terminal 反向回调）与取消宽限等待。
package acpkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// ConnectionState 表示 ACP 协议连接状态机阶段。
type ConnectionState string

const (
	ConnStateInit   ConnectionState = "init"
	ConnStateReady  ConnectionState = "ready"
	ConnStateClosed ConnectionState = "closed"

	// CancelGraceDuration 为发送 session/cancel 后等待远端收尾的最大宽限时长。
	CancelGraceDuration = 15 * time.Second
)

func defaultClientCapabilities() ClientCapabilities {
	return ClientCapabilities{
		FS:          ClientFSCapabilities{ReadTextFile: false, WriteTextFile: false},
		Terminal:    false,
		Elicitation: ClientElicitationCapabilities{Form: map[string]any{}},
	}
}

// ConfigOptionUpdate 描述单条待下发的 ACP 会话配置更新。
type ConfigOptionUpdate struct {
	ConfigID string
	Value    string
}

// ConnectionHandlers 聚合 ACP 连接上的入站通知与反向请求回调。
type ConnectionHandlers struct {
	OnSessionUpdate func(sessionID string, update RawSessionUpdate)
	OnPermission    func(ctx context.Context, req PermissionRequest) PermissionOutcome
	OnElicitation   func(ctx context.Context, req ElicitationRequest) ElicitationResult
	OnNotification  func(method string, params json.RawMessage)
	OnClose         func(CloseInfo)
}

// ConnectionOptions 配置单个 ACP 协议连接。
type ConnectionOptions struct {
	RPC        *RPCClient
	Dialect    Dialect
	ClientInfo ClientInfo
	Handlers   ConnectionHandlers
}

// Connection 封装单条 ACP 协议连接，负责握手、入站安全拦截与会话生命周期 RPC。
type Connection struct {
	rpc        *RPCClient
	dialect    Dialect
	clientInfo ClientInfo

	mu           sync.RWMutex
	state        ConnectionState
	protoVersion int
	initResult   *InitializeResult
	handlers     ConnectionHandlers
}

// NewConnection 基于已建立的 RPCClient 创建 ACP 协议连接并挂载入站安全闸。
func NewConnection(opts ConnectionOptions) (*Connection, error) {
	if opts.RPC == nil {
		return nil, errors.New("acpkit.NewConnection requires RPC")
	}
	dialect := opts.Dialect
	if dialect == nil {
		dialect = BaseDialect{}
	}
	info := opts.ClientInfo
	if strings.TrimSpace(info.Name) == "" {
		info.Name = "plume-acpkit"
	}
	if strings.TrimSpace(info.Version) == "" {
		info.Version = "2.2.0"
	}
	conn := &Connection{
		rpc:          opts.RPC,
		dialect:      dialect,
		clientInfo:   info,
		state:        ConnStateInit,
		protoVersion: 1,
		handlers:     opts.Handlers,
	}
	if opts.RPC.IsClosed() {
		conn.state = ConnStateClosed
	}
	opts.RPC.SetHandlers(conn.handleInboundRequest, conn.handleInboundNotification)
	return conn, nil
}

// State 返回当前连接状态。
func (c *Connection) State() ConnectionState {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.rpc.IsClosed() {
		return ConnStateClosed
	}
	return c.state
}

// RPC 返回底层 NDJSON JSON-RPC 客户端。
func (c *Connection) RPC() *RPCClient { return c.rpc }

// Dialect 返回当前连接绑定的方言扩展实现。
func (c *Connection) Dialect() Dialect { return c.dialect }

// ProtocolVersion 返回握手协商得到的 ACP 协议版本（1 或 2）。
func (c *Connection) ProtocolVersion() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.protoVersion
}

// InitResult 返回 initialize 握手结果副本；未握手返回 nil。
func (c *Connection) InitResult() *InitializeResult {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.initResult == nil {
		return nil
	}
	cp := *c.initResult
	return &cp
}

// IsClosed 报告连接或底层传输是否已关闭。
func (c *Connection) IsClosed() bool { return c.State() == ConnStateClosed }

// SetHandlers 更新入站事件与反向请求回调。
func (c *Connection) SetHandlers(h ConnectionHandlers) {
	c.mu.Lock()
	c.handlers = h
	c.mu.Unlock()
}

// NotifyClosed 由连接池在传输层关闭时调用，将状态机推进至 closed 并通知上层。
func (c *Connection) NotifyClosed(info CloseInfo) {
	c.mu.Lock()
	c.state = ConnStateClosed
	fn := c.handlers.OnClose
	c.mu.Unlock()
	if fn != nil {
		fn(info)
	}
}

// Initialize 执行标准 ACP initialize 握手并经 Dialect 判定协议版本。
func (c *Connection) Initialize(ctx context.Context, timeout time.Duration) (InitializeResult, error) {
	params := InitializeParams{
		ProtocolVersion:    2,
		ClientInfo:         c.clientInfo,
		ClientCapabilities: defaultClientCapabilities(),
	}
	raw, err := c.rpc.Request(ctx, "initialize", params, timeout)
	if err != nil {
		return InitializeResult{}, err
	}
	var res InitializeResult
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &res); err != nil {
			return InitializeResult{}, fmt.Errorf("failed to decode ACP initialize result: %w", err)
		}
	}
	protoVer := c.dialect.DetectProtocolVersion(res)
	if protoVer < 1 {
		protoVer = 1
	}
	cp := res
	c.mu.Lock()
	if c.state != ConnStateClosed && !c.rpc.IsClosed() {
		c.state = ConnStateReady
	}
	c.protoVersion = protoVer
	c.initResult = &cp
	c.mu.Unlock()
	return res, nil
}

// SupportsSessionResume 报告远端是否声明支持 session/resume。
func (c *Connection) SupportsSessionResume() bool { return c.hasSessionCapability("resume") }

// SupportsSessionLoad 报告远端是否声明支持 session/load。
func (c *Connection) SupportsSessionLoad() bool {
	c.mu.RLock()
	res := c.initResult
	c.mu.RUnlock()
	if res == nil {
		return false
	}
	if v, ok := res.AgentCapabilities["loadSession"].(bool); ok && v {
		return true
	}
	return c.hasSessionCapability("load")
}

// SupportsSessionClose 报告远端是否声明支持 session/close。
func (c *Connection) SupportsSessionClose() bool { return c.hasSessionCapability("close") }

// SupportsSessionFork 报告远端是否声明支持 session/fork。
func (c *Connection) SupportsSessionFork() bool { return c.hasSessionCapability("fork") }

func (c *Connection) hasSessionCapability(name string) bool {
	c.mu.RLock()
	res := c.initResult
	c.mu.RUnlock()
	if res == nil {
		return false
	}
	sc, ok := res.AgentCapabilities["sessionCapabilities"].(map[string]any)
	if !ok {
		return false
	}
	val, exists := sc[name]
	if !exists || val == nil || val == false {
		return false
	}
	return val == true || isJSONMap(val)
}

// CancelWithGrace 发送 session/cancel 并在宽限期内等待回合收敛；收敛返回 true，超时返回 false。
func (c *Connection) CancelWithGrace(ctx context.Context, sessionID string, turnDone <-chan struct{}, grace time.Duration) bool {
	if grace <= 0 {
		grace = CancelGraceDuration
	}
	cancelCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	// 取消通知属 best-effort，发送失败后仍按宽限等待确认回合状态。
	_ = c.SessionCancel(cancelCtx, sessionID)
	if turnDone == nil {
		return true
	}
	t := time.NewTimer(grace)
	defer t.Stop()
	select {
	case <-turnDone:
		return true
	case <-t.C:
		return false
	case <-ctx.Done():
		select {
		case <-turnDone:
			return true
		default:
			return false
		}
	}
}

// Dispose 主动关闭协议连接与底层 JSON-RPC 传输。
func (c *Connection) Dispose(reason string, err error) {
	c.mu.Lock()
	c.state = ConnStateClosed
	c.mu.Unlock()
	c.rpc.Dispose(reason, err)
}

func (c *Connection) handleInboundRequest(ctx context.Context, method string, params json.RawMessage) (any, error) {
	c.mu.RLock()
	h := c.handlers
	c.mu.RUnlock()

	switch method {
	case "session/request_permission":
		var req PermissionRequest
		if len(params) == 0 || json.Unmarshal(params, &req) != nil {
			return nil, &RPCError{Code: JSONRPCInvalidParams, Message: "session/request_permission params must be an object"}
		}
		if h.OnPermission == nil {
			return map[string]any{"outcome": PermissionOutcome{Outcome: "cancelled"}}, nil
		}
		return map[string]any{"outcome": normalizePermissionOutcome(req.Options, h.OnPermission(ctx, req))}, nil

	case "elicitation/create", "session/elicitation", "_session/elicitation":
		var req ElicitationRequest
		if len(params) == 0 || json.Unmarshal(params, &req) != nil {
			return nil, &RPCError{Code: JSONRPCInvalidParams, Message: method + " params must be an object"}
		}
		if h.OnElicitation == nil {
			return ElicitationResult{Action: "cancel"}, nil
		}
		return normalizeElicitationResult(h.OnElicitation(ctx, req)), nil

	default:
		// 显式拦截 fs/*、terminal/* 及所有未声明反向调用，确保零越权回调面。
		return nil, &RPCError{Code: JSONRPCMethodNotFound, Message: "Method not found: " + method}
	}
}

func (c *Connection) handleInboundNotification(method string, params json.RawMessage) {
	c.mu.RLock()
	h := c.handlers
	c.mu.RUnlock()
	if method == "session/update" {
		var body map[string]any
		if len(params) == 0 || json.Unmarshal(params, &body) != nil {
			return
		}
		sessionID, _ := body["sessionId"].(string)
		update := body
		if nested, ok := body["update"].(map[string]any); ok {
			update = nested
		}
		if h.OnSessionUpdate != nil {
			h.OnSessionUpdate(sessionID, update)
		}
		return
	}
	if h.OnNotification != nil {
		h.OnNotification(method, params)
	}
}

func normalizePermissionOutcome(options []PermissionOption, raw PermissionOutcome) PermissionOutcome {
	if raw.Outcome == "selected" && raw.OptionID != "" {
		return ValidateSelectedOption(options, raw.OptionID)
	}
	return PermissionOutcome{Outcome: "cancelled"}
}

func normalizeElicitationResult(res ElicitationResult) ElicitationResult {
	switch res.Action {
	case "accept":
		return ElicitationResult{Action: "accept", Content: res.Content}
	case "decline", "cancel":
		return ElicitationResult{Action: res.Action}
	default:
		return ElicitationResult{Action: "cancel"}
	}
}

const (
	maxEarlyBufferedSessions  = 16
	maxEarlyUpdatesPerSession = 64
)

type earlyUpdateBuffer struct {
	updates map[string][]RawSessionUpdate
	order   []string
}

func (b *earlyUpdateBuffer) push(sessionID string, update RawSessionUpdate) {
	if b.updates == nil {
		b.updates = make(map[string][]RawSessionUpdate)
	}
	list, exists := b.updates[sessionID]
	if !exists {
		for len(b.order) >= maxEarlyBufferedSessions {
			delete(b.updates, b.order[0])
			b.order = b.order[1:]
		}
		b.order = append(b.order, sessionID)
	}
	if len(list) >= maxEarlyUpdatesPerSession {
		return
	}
	b.updates[sessionID] = append(list, update)
}

func (b *earlyUpdateBuffer) pop(sessionID string) []RawSessionUpdate {
	list := b.updates[sessionID]
	if len(list) == 0 {
		return nil
	}
	delete(b.updates, sessionID)
	for i, id := range b.order {
		if id == sessionID {
			b.order = append(b.order[:i], b.order[i+1:]...)
			break
		}
	}
	return list
}

func (b *earlyUpdateBuffer) clear() {
	b.updates = nil
	b.order = nil
}
