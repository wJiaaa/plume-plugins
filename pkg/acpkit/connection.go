// connection.go 实现 ACP v1/v2 协议连接状态机、入站安全闸（禁用 fs/terminal 反向回调）、
// 会话建立/恢复/加载/分叉/关闭、有序配置项下发与取消宽限等待。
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

// DefaultClientCapabilities 返回标准安全客户端能力：显式禁用本地文件系统与终端回调，仅启用表单征询。
func DefaultClientCapabilities() ClientCapabilities {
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
		ClientCapabilities: DefaultClientCapabilities(),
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

// SessionNew 创建新的远端 ACP 会话。
func (c *Connection) SessionNew(ctx context.Context, params SessionNewParams, timeout time.Duration) (SessionNewResult, error) {
	if params.MCPServers == nil {
		params.MCPServers = []HTTPMCPServer{}
	}
	return c.callSessionResult(ctx, "session/new", params, timeout)
}

// SessionResume 恢复已有远端 ACP 会话。
func (c *Connection) SessionResume(ctx context.Context, params SessionResumeParams, timeout time.Duration) (SessionNewResult, error) {
	if params.MCPServers == nil {
		params.MCPServers = []HTTPMCPServer{}
	}
	return c.callSessionResult(ctx, "session/resume", params, timeout)
}

// SessionLoad 加载已有远端 ACP 会话历史。
func (c *Connection) SessionLoad(ctx context.Context, params SessionResumeParams, timeout time.Duration) (SessionNewResult, error) {
	if params.MCPServers == nil {
		params.MCPServers = []HTTPMCPServer{}
	}
	return c.callSessionResult(ctx, "session/load", params, timeout)
}

// SessionFork 从指定远端会话分叉新会话。
func (c *Connection) SessionFork(ctx context.Context, params SessionForkRequest, timeout time.Duration) (SessionNewResult, error) {
	if params.MCPServers == nil {
		params.MCPServers = []HTTPMCPServer{}
	}
	return c.callSessionResult(ctx, "session/fork", params, timeout)
}

func (c *Connection) callSessionResult(ctx context.Context, method string, params any, timeout time.Duration) (SessionNewResult, error) {
	raw, err := c.rpc.Request(ctx, method, params, timeout)
	if err != nil {
		return SessionNewResult{}, err
	}
	var res SessionNewResult
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &res); err != nil {
			return SessionNewResult{}, fmt.Errorf("failed to decode ACP %s result: %w", method, err)
		}
	}
	return res, nil
}

// SessionClose 显式关闭指定远端会话。
func (c *Connection) SessionClose(ctx context.Context, sessionID string, timeout time.Duration) error {
	_, err := c.rpc.Request(ctx, "session/close", map[string]any{"sessionId": sessionID}, timeout)
	return err
}

// SessionSetMode 设置远端会话权限模式。
func (c *Connection) SessionSetMode(ctx context.Context, sessionID, modeID string, timeout time.Duration) error {
	_, err := c.rpc.Request(ctx, "session/set_mode", map[string]any{
		"sessionId": sessionID,
		"modeId":    modeID,
	}, timeout)
	return err
}

// SessionSetConfigOption 设置单个会话配置项并返回远端回传的最新配置快照。
func (c *Connection) SessionSetConfigOption(ctx context.Context, sessionID, configID, value string, timeout time.Duration) ([]ConfigOption, error) {
	raw, err := c.rpc.Request(ctx, "session/set_config_option", map[string]any{
		"sessionId": sessionID,
		"configId":  configID,
		"value":     value,
	}, timeout)
	if err != nil {
		return nil, err
	}
	var resp struct {
		ConfigOptions []ConfigOption `json:"configOptions,omitempty"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &resp) == nil {
		return resp.ConfigOptions, nil
	}
	return nil, nil
}

// SessionPrompt 向远端会话发起单回合推理请求。
func (c *Connection) SessionPrompt(ctx context.Context, sessionID string, prompt []ContentBlock, timeout time.Duration) (PromptResult, error) {
	raw, err := c.rpc.Request(ctx, "session/prompt", map[string]any{
		"sessionId": sessionID,
		"prompt":    prompt,
	}, timeout)
	if err != nil {
		return PromptResult{}, err
	}
	var res PromptResult
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &res); err != nil {
			return PromptResult{}, fmt.Errorf("failed to decode ACP session/prompt result: %w", err)
		}
	}
	return res, nil
}

// SessionCancel 向远端会话发送单向取消通知。
func (c *Connection) SessionCancel(ctx context.Context, sessionID string) error {
	return c.rpc.Notify(ctx, "session/cancel", map[string]any{"sessionId": sessionID})
}

// Dispose 主动关闭协议连接与底层 JSON-RPC 传输。
func (c *Connection) Dispose(reason string, err error) {
	c.mu.Lock()
	c.state = ConnStateClosed
	c.mu.Unlock()
	c.rpc.Dispose(reason, err)
}
