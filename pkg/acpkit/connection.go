// connection.go 实现 ACP v1/v2 协议连接核心状态机、Initialize 握手（双写 v2+v1 与 -32602 回退 v1）、
// WireCodec/WireLog 诊断挂接与入站安全闸（硬拦截 fs/terminal、绑定回合取消上下文的权限/征询、旧版 elicitation 外层包装与异步配置追踪）。
package acpkit

import (
	"context"
	"encoding/json"
	"errors"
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

	// CancelWriteTimeout 为阶段 A 发送 session/cancel 与等待前序 prompt 帧写出的最大有界等待时长。
	CancelWriteTimeout = 3 * time.Second
	// CancelGraceDuration 为发送 session/cancel 后等待远端收尾的最大宽限时长。
	CancelGraceDuration = 15 * time.Second

	sessionBusyMaxRetries = 2
)

var (
	cancelWriteTimeoutMu sync.RWMutex
	cancelWriteTimeout   = CancelWriteTimeout
)

func currentCancelWriteTimeout() time.Duration {
	cancelWriteTimeoutMu.RLock()
	d := cancelWriteTimeout
	cancelWriteTimeoutMu.RUnlock()
	if d <= 0 {
		return CancelWriteTimeout
	}
	return d
}

var sessionBusyRetryDelays = []time.Duration{
	200 * time.Millisecond,
	500 * time.Millisecond,
}

// ConnectionHandlers 聚合 ACP 连接上的入站通知与反向请求回调。
type ConnectionHandlers struct {
	OnSessionUpdate       func(sessionID string, update RawSessionUpdate)
	OnPermission          func(ctx context.Context, req PermissionRequest) PermissionOutcome
	OnElicitation         func(ctx context.Context, req ElicitationRequest) ElicitationResult
	OnElicitationComplete func(notif ElicitationCompleteNotification)
	OnNotification        func(method string, params json.RawMessage)
	OnOversizedToolCall   func(sessionID, toolCallID string)
	OnClose               func(CloseInfo)
}

// ConnectionOptions 配置单个 ACP 协议连接。
type ConnectionOptions struct {
	RPC                *RPCClient
	Dialect            Dialect
	ClientInfo         ClientInfo
	ClientCapabilities *ClientCapabilities
	WireLog            *WireLog
	WireLogMaxBytes    int
	MCPBridge          *MCPBridgeRouter
	ElicitationRouter  *ElicitationRouter
	Handlers           ConnectionHandlers
}

type sessionConfigSnapshot struct {
	seq     uint64
	options []ConfigOption
}

// Connection 封装单条 ACP 协议连接，负责握手、认证、入站安全闸、MCP-over-ACP 与会话生命周期 RPC。
type Connection struct {
	rpc         *RPCClient
	dialect     Dialect
	clientInfo  ClientInfo
	clientCaps  ClientCapabilities
	wireLog     *WireLog
	mcpBridge   *MCPBridgeRouter
	elicitation *ElicitationRouter

	mu                sync.RWMutex
	state             ConnectionState
	codec             WireCodec
	initResult        *InitializeResult
	handlers          ConnectionHandlers
	turnGen           uint64
	activeTurns       map[string]*TurnTracker
	awaitingStaleIdle map[string]bool
	staleDropSessions map[string]bool
	configSeq         uint64
	sessionConfigs    map[string]sessionConfigSnapshot
	sessionModes      map[string]string
	onSessionCleanup  func(sessionID string)
}

// NewConnection 基于已建立的 RPCClient 创建 ACP 协议连接并挂载 WireLog 钩子与入站安全闸。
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
		info.Version = "2.3.0"
	}
	caps := DefaultClientCapabilities()
	if opts.ClientCapabilities != nil {
		caps = *opts.ClientCapabilities
	}
	caps = MergeDialectClientCapabilitiesMeta(dialect, caps)
	wl := opts.WireLog
	if wl == nil {
		wl = NewWireLog(opts.WireLogMaxBytes)
	}
	mcpRouter := opts.MCPBridge
	if mcpRouter == nil {
		mcpRouter = NewMCPBridgeRouter()
	}
	elicitRouter := opts.ElicitationRouter
	if elicitRouter == nil {
		elicitRouter = NewElicitationRouter()
	}

	conn := &Connection{
		rpc:               opts.RPC,
		dialect:           dialect,
		clientInfo:        info,
		clientCaps:        caps,
		wireLog:           wl,
		mcpBridge:         mcpRouter,
		elicitation:       elicitRouter,
		state:             ConnStateInit,
		codec:             NewWireCodecForVersion(ProtocolVersionV1),
		handlers:          opts.Handlers,
		activeTurns:       make(map[string]*TurnTracker),
		awaitingStaleIdle: make(map[string]bool),
		staleDropSessions: make(map[string]bool),
		sessionConfigs:    make(map[string]sessionConfigSnapshot),
		sessionModes:      make(map[string]string),
	}
	if opts.RPC.IsClosed() {
		conn.state = ConnStateClosed
	}

	opts.RPC.SetWireHooks(
		func(dir string, raw []byte) {
			wl.RecordFrame(dir, raw, 0)
		},
		func(raw []byte) {
			// stderr 仅记录字节量摘要，绝不落盘明文 stderr 内容。
			wl.RecordEntry(WireLogEntry{
				Direction: WireDirectionIn,
				Kind:      "stderr",
				Bytes:     len(raw),
			})
		},
	)
	opts.RPC.SetHandlers(conn.handleInboundRequest, conn.handleInboundNotification)
	opts.RPC.SetOversizedToolCallHandler(conn.handleOversizedToolCall)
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

// Codec 返回握手协商得到的单一 v1/v2 线层编解码边界。
func (c *Connection) Codec() WireCodec {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.codec
}

// ProtocolVersion 返回握手协商得到的 ACP 协议版本（1 或 2）。
func (c *Connection) ProtocolVersion() int { return c.Codec().ProtoVersion }

// NegotiatedV2 报告当前连接是否以标准 ACP v2 协议语义运行。
func (c *Connection) NegotiatedV2() bool { return c.Codec().IsV2() }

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

// WireLog 返回连接绑定的 4 MiB 隐私安全协议诊断环。
func (c *Connection) WireLog() *WireLog { return c.wireLog }

// WireLogSnapshot 返回当前诊断环中的脱敏协议帧摘要快照。
func (c *Connection) WireLogSnapshot() []WireLogEntry {
	if c == nil || c.wireLog == nil {
		return nil
	}
	return c.wireLog.Snapshot()
}

// MCPBridge 返回本连接自持的 MCP-over-ACP 协议桥路由器（供审批桥做 IsVerifiedConnection 证明）。
func (c *Connection) MCPBridge() *MCPBridgeRouter { return c.mcpBridge }

// ElicitationRouter 返回本连接持有的征询路由器（支持会话建立前认证期按 requestId 路由）。
func (c *Connection) ElicitationRouter() *ElicitationRouter { return c.elicitation }

// IsClosed 报告连接或底层传输是否已关闭。
func (c *Connection) IsClosed() bool { return c.State() == ConnStateClosed }

// Closed 返回底层传输关闭时即刻关闭的只读通道。
func (c *Connection) Closed() <-chan struct{} {
	if c == nil || c.rpc == nil {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	return c.rpc.Closed()
}

// CloseInfo 返回底层传输关闭诊断信息；未关闭返回 false。
func (c *Connection) CloseInfo() (CloseInfo, bool) {
	if c == nil || c.rpc == nil {
		return CloseInfo{}, false
	}
	return c.rpc.CloseInfo()
}

// WriteState 返回当前出站 stdin 写入的瞬时只读状态快照。
func (c *Connection) WriteState() WriteStateSnapshot {
	if c == nil || c.rpc == nil {
		return WriteStateSnapshot{}
	}
	return c.rpc.WriteState()
}

// ActiveTurnCount 返回当前连接上正在执行中的活跃回合数量。
func (c *Connection) ActiveTurnCount() int {
	if c == nil {
		return 0
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.activeTurns)
}

// SetHandlers 更新入站事件与反向请求回调。
func (c *Connection) SetHandlers(h ConnectionHandlers) {
	c.mu.Lock()
	c.handlers = h
	c.mu.Unlock()
}

func (c *Connection) setSessionCleanupHook(fn func(sessionID string)) {
	c.mu.Lock()
	c.onSessionCleanup = fn
	c.mu.Unlock()
}

// Initialize 通过 WireCodec 执行标准 ACP initialize 握手并归一化 v1/v2 能力与协议形态：
// 支持方言指定 InitProtocolVersion；默认发送双写 v2+v1 帧，若遇严格 v1 CLI 返回 -32602 拒绝 protocolVersion=2 则自动回退 v1 重试一次。
func (c *Connection) Initialize(ctx context.Context, timeout time.Duration) (InitializeResult, error) {
	targetVer := ProtocolVersionV2
	if ipd, ok := c.dialect.(InitProtocolDialect); ok && ipd != nil {
		if v := ipd.InitProtocolVersion(); v == ProtocolVersionV1 || v == ProtocolVersionV2 {
			targetVer = v
		}
	}
	body, err := EncodeInitializeRequestForDialect(targetVer, c.clientInfo, c.clientCaps, c.dialect, nil)
	if err != nil {
		return InitializeResult{}, err
	}
	raw, err := c.rpc.Request(ctx, "initialize", body, timeout)
	if err != nil && targetVer >= ProtocolVersionV2 && shouldRetryInitWithV1(err) && !c.IsClosed() && (ctx == nil || ctx.Err() == nil) {
		v1Body, encErr := EncodeInitializeRequestForDialect(ProtocolVersionV1, c.clientInfo, c.clientCaps, c.dialect, nil)
		if encErr == nil {
			raw, err = c.rpc.Request(ctx, "initialize", v1Body, timeout)
		}
	}
	if err != nil {
		return InitializeResult{}, err
	}
	res, err := DecodeInitializeResponse(raw)
	if err != nil {
		return InitializeResult{}, err
	}
	cp := res
	codec := NewWireCodec(res)
	c.mu.Lock()
	if c.state != ConnStateClosed && !c.rpc.IsClosed() {
		c.state = ConnStateReady
	}
	c.codec = codec
	c.initResult = &cp
	c.mu.Unlock()
	return res, nil
}

func shouldRetryInitWithV1(err error) bool {
	var rpcErr *RPCError
	return errors.As(err, &rpcErr) && rpcErr.Code == JSONRPCInvalidParams
}

// AuthLogin 经 WireCodec 发起协议内登录（v2 -> auth/login，v1 -> authenticate），严格拒绝 terminal 与非 agent 类型。
func (c *Connection) AuthLogin(ctx context.Context, method AuthMethod, meta map[string]any, timeout time.Duration) (json.RawMessage, error) {
	rpcMethod, body, err := EncodeAuthLoginRequest(c.Codec(), method, meta)
	if err != nil {
		return nil, err
	}
	return c.rpc.Request(ctx, rpcMethod, body, timeout)
}

// AuthLogout 经 WireCodec 发起协议登出（v2 auth/logout）。
func (c *Connection) AuthLogout(ctx context.Context, meta map[string]any, timeout time.Duration) error {
	rpcMethod, body, err := EncodeAuthLogoutRequest(c.Codec(), meta)
	if err != nil {
		return err
	}
	_, err = c.rpc.Request(ctx, rpcMethod, body, timeout)
	return err
}

func (c *Connection) agentCapabilities() AgentCapabilities {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.initResult == nil {
		return AgentCapabilities{}
	}
	return c.initResult.Capabilities
}

// SupportsSessionResume 报告远端是否声明支持 session/resume。
func (c *Connection) SupportsSessionResume() bool { return c.agentCapabilities().Session.Resume }

// SupportsSessionLoad 报告远端是否声明支持 session/load。
func (c *Connection) SupportsSessionLoad() bool { return c.agentCapabilities().Session.Load }

// SupportsSessionList 报告远端是否声明支持 session/list。
func (c *Connection) SupportsSessionList() bool { return c.agentCapabilities().Session.List }

// SupportsSessionClose 报告远端是否声明支持 session/close。
func (c *Connection) SupportsSessionClose() bool { return c.agentCapabilities().Session.Close }

// SupportsSessionDelete 报告远端是否声明支持 session/delete。
func (c *Connection) SupportsSessionDelete() bool { return c.agentCapabilities().Session.Delete }

// SupportsSessionFork 报告远端是否声明支持 session/fork。
func (c *Connection) SupportsSessionFork() bool { return c.agentCapabilities().Session.Fork }

// SupportsAdditionalDirectories 报告远端是否声明支持多工作区 additionalDirectories。
func (c *Connection) SupportsAdditionalDirectories() bool {
	return c.agentCapabilities().Session.AdditionalDirectories
}

// MCPCapabilities 返回远端协商得到的 MCP 传输能力集合（stdio / http / sse / acp）。
func (c *Connection) MCPCapabilities() MCPCapabilities { return c.agentCapabilities().Session.MCP }

func (c *Connection) handleInboundRequest(ctx context.Context, method string, params json.RawMessage) (any, error) {
	// 安全红线：无论方言是否实现扩展钩子，永久无条件硬拦截 fs/* 与 terminal/* 反向回调。
	lowMethod := strings.ToLower(strings.TrimSpace(method))
	if strings.HasPrefix(lowMethod, "fs/") || strings.HasPrefix(lowMethod, "terminal/") {
		return nil, &RPCError{Code: JSONRPCMethodNotFound, Message: "Method not found: " + method}
	}

	c.mu.RLock()
	h := c.handlers
	c.mu.RUnlock()

	switch method {
	case "session/request_permission":
		req, err := DecodePermissionRequest(params)
		if err != nil {
			return nil, &RPCError{Code: JSONRPCInvalidParams, Message: err.Error()}
		}
		boundCtx, releaseTurnCtx, rejecting := c.bindTurnContext(ctx, req.SessionID)
		if rejecting {
			return EncodePermissionResponse(PermissionOutcome{Outcome: "cancelled"})
		}
		defer releaseTurnCtx()
		var outcome PermissionOutcome
		if h.OnPermission == nil {
			outcome = PermissionOutcome{Outcome: "cancelled"}
		} else {
			outcome = validatePermissionOptionSelection(req.Options, h.OnPermission(boundCtx, req))
		}
		return EncodePermissionResponse(outcome)

	case "elicitation/create", "session/elicitation", "_session/elicitation":
		req, err := DecodeElicitationCreateRequest(params)
		if err != nil {
			return nil, &RPCError{Code: JSONRPCInvalidParams, Message: err.Error()}
		}
		var res ElicitationResult
		boundCtx, releaseTurnCtx, rejecting := c.bindTurnContext(ctx, req.SessionID)
		if rejecting {
			res = ElicitationResult{Action: "cancel"}
		} else {
			defer releaseTurnCtx()
			switch {
			case h.OnElicitation != nil:
				res = h.OnElicitation(boundCtx, req)
			case c.elicitation != nil:
				res = c.elicitation.Dispatch(boundCtx, req)
			default:
				res = ElicitationResult{Action: "cancel"}
			}
		}
		if method == "session/elicitation" || method == "_session/elicitation" {
			return EncodeLegacySessionElicitationResponse(res)
		}
		return EncodeElicitationCreateResponse(res)

	case "mcp/connect":
		var p MCPConnectParams
		if len(params) == 0 || json.Unmarshal(params, &p) != nil {
			return nil, &RPCError{Code: JSONRPCInvalidParams, Message: "mcp/connect params must be an object"}
		}
		return c.mcpBridge.HandleConnect(ctx, p)

	case "mcp/message":
		var p MCPMessageParams
		if len(params) == 0 || json.Unmarshal(params, &p) != nil {
			return nil, &RPCError{Code: JSONRPCInvalidParams, Message: "mcp/message params must be an object"}
		}
		return c.mcpBridge.HandleMessageRequest(ctx, p)

	case "mcp/disconnect":
		var p MCPDisconnectParams
		if len(params) == 0 || json.Unmarshal(params, &p) != nil {
			return nil, &RPCError{Code: JSONRPCInvalidParams, Message: "mcp/disconnect params must be an object"}
		}
		return c.mcpBridge.HandleDisconnect(ctx, p)

	default:
		if ext, ok := c.dialect.(InboundExtensionDialect); ok && ext != nil {
			reply, handled, err := ext.HandleDialectRequest(ctx, method, params)
			if handled {
				return reply, err
			}
		}
		return nil, &RPCError{Code: JSONRPCMethodNotFound, Message: "Method not found: " + method}
	}
}

func (c *Connection) handleOversizedToolCall(sessionID, toolCallID string) {
	c.mu.RLock()
	fn := c.handlers.OnOversizedToolCall
	c.mu.RUnlock()
	if fn != nil {
		fn(sessionID, toolCallID)
	}
}

func (c *Connection) handleInboundNotification(method string, params json.RawMessage) {
	c.mu.RLock()
	h := c.handlers
	c.mu.RUnlock()

	switch method {
	case "session/update":
		var body map[string]any
		if len(params) == 0 || json.Unmarshal(params, &body) != nil {
			return
		}
		sessionID, _ := body["sessionId"].(string)
		update := body
		if nested, ok := body["update"].(map[string]any); ok {
			update = nested
		}
		c.observeSessionConfigAndModeNotification(sessionID, update)
		if upd, ok := ExtractStateUpdate(update); ok && sessionID != "" {
			c.observeSessionStateUpdate(sessionID, upd)
		}
		if c.shouldDropStaleTurnUpdate(sessionID, update) {
			return
		}
		if h.OnSessionUpdate != nil {
			h.OnSessionUpdate(sessionID, update)
		}

	case "mcp/message":
		var p MCPMessageParams
		if len(params) == 0 || json.Unmarshal(params, &p) != nil {
			return
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			// 单向 MCP 通知属 best-effort，不阻塞 JSON-RPC 主读循环。
			_ = c.mcpBridge.HandleMessageNotification(ctx, p)
		}()

	case "elicitation/complete":
		notif, err := DecodeElicitationCompleteNotification(params)
		if err != nil {
			return
		}
		if c.elicitation != nil {
			c.elicitation.HandleComplete(notif)
		}
		if h.OnElicitationComplete != nil {
			h.OnElicitationComplete(notif)
		}

	default:
		if h.OnNotification != nil {
			h.OnNotification(method, params)
		}
	}
}

func validatePermissionOptionSelection(options []PermissionOption, raw PermissionOutcome) PermissionOutcome {
	if raw.Outcome == "selected" && raw.OptionID != "" {
		for _, opt := range options {
			if opt.OptionID == raw.OptionID {
				return PermissionOutcome{
					Outcome:     "selected",
					OptionID:    raw.OptionID,
					Meta:        raw.Meta,
					ExtraFields: raw.ExtraFields,
				}
			}
		}
	}
	return PermissionOutcome{Outcome: "cancelled"}
}
