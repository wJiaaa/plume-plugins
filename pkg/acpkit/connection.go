// connection.go 实现 ACP v1/v2 协议连接状态机、WireCodec 编解码、WireLog 诊断挂接、
// 入站安全闸（禁用 fs/terminal 反向回调，放行 permission/elicitation/mcp）、TurnTracker 回合驱动与取消宽限等待。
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

	// CancelGraceDuration 为发送 session/cancel 后等待远端收尾的最大宽限时长。
	CancelGraceDuration = 15 * time.Second
)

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

// Connection 封装单条 ACP 协议连接，负责握手、认证、入站安全闸、MCP-over-ACP 与会话生命周期 RPC。
type Connection struct {
	rpc         *RPCClient
	dialect     Dialect
	clientInfo  ClientInfo
	clientCaps  ClientCapabilities
	wireLog     *WireLog
	mcpBridge   *MCPBridgeRouter
	elicitation *ElicitationRouter

	mu          sync.RWMutex
	state       ConnectionState
	codec       WireCodec
	initResult  *InitializeResult
	handlers    ConnectionHandlers
	activeTurns map[string]*TurnTracker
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
		rpc:         opts.RPC,
		dialect:     dialect,
		clientInfo:  info,
		clientCaps:  caps,
		wireLog:     wl,
		mcpBridge:   mcpRouter,
		elicitation: elicitRouter,
		state:       ConnStateInit,
		codec:       NewWireCodecForVersion(ProtocolVersionV1),
		handlers:    opts.Handlers,
		activeTurns: make(map[string]*TurnTracker),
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
func (c *Connection) ProtocolVersion() int {
	return c.Codec().ProtoVersion
}

// NegotiatedV2 报告当前连接是否以标准 ACP v2 协议语义运行。
func (c *Connection) NegotiatedV2() bool {
	return c.Codec().IsV2()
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

// SetHandlers 更新入站事件与反向请求回调。
func (c *Connection) SetHandlers(h ConnectionHandlers) {
	c.mu.Lock()
	c.handlers = h
	c.mu.Unlock()
}

// NotifyClosed 由连接池在传输层关闭时调用，推进状态机至 closed、唤醒全部在途 TurnTracker 并释放 MCP 桥连接。
func (c *Connection) NotifyClosed(info CloseInfo) {
	c.mu.Lock()
	c.state = ConnStateClosed
	fn := c.handlers.OnClose
	turns := make([]*TurnTracker, 0, len(c.activeTurns))
	for _, tr := range c.activeTurns {
		turns = append(turns, tr)
	}
	clear(c.activeTurns)
	c.mu.Unlock()

	for _, tr := range turns {
		tr.OnDisconnect(info.Err)
	}
	if c.mcpBridge != nil {
		c.mcpBridge.Close()
	}
	if fn != nil {
		fn(info)
	}
}

// Initialize 通过 WireCodec 执行标准 ACP initialize 握手并归一化 v1/v2 能力与协议形态。
func (c *Connection) Initialize(ctx context.Context, timeout time.Duration) (InitializeResult, error) {
	body, err := EncodeInitializeRequestForDialect(ProtocolVersionV2, c.clientInfo, c.clientCaps, c.dialect, nil)
	if err != nil {
		return InitializeResult{}, err
	}
	raw, err := c.rpc.Request(ctx, "initialize", body, timeout)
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

// AuthLogin 经 WireCodec 发起协议内登录（v2 -> auth/login，v1 -> authenticate），严格拒绝 terminal 类型。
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

// SessionPrompt 向远端会话发起单次 session/prompt RPC 并按当前协议版本解码响应（v1 为终态，v2 为 ACK）。
func (c *Connection) SessionPrompt(
	ctx context.Context,
	sessionID string,
	prompt []ContentBlock,
	meta map[string]any,
	timeout time.Duration,
) (PromptResult, error) {
	body, err := EncodePromptRequest(sessionID, prompt, meta)
	if err != nil {
		return PromptResult{}, err
	}
	raw, err := c.rpc.Request(ctx, "session/prompt", body, timeout)
	if err != nil {
		return PromptResult{}, err
	}
	return DecodePromptResponse(c.Codec(), raw)
}

// AttachTurnTracker 在发送 session/prompt 之前挂载单回合终态状态机，确保捕获早于 ACK 到达的 state_update 与断连。
func (c *Connection) AttachTurnTracker(sessionID string) (*TurnTracker, func()) {
	sid := strings.TrimSpace(sessionID)
	tracker := NewTurnTracker(c.NegotiatedV2())
	c.mu.Lock()
	if c.state == ConnStateClosed || c.rpc.IsClosed() {
		c.mu.Unlock()
		tracker.OnDisconnect(ErrTurnDisconnected)
		return tracker, func() {}
	}
	c.activeTurns[sid] = tracker
	c.mu.Unlock()

	var once sync.Once
	return tracker, func() {
		once.Do(func() {
			c.mu.Lock()
			if c.activeTurns[sid] == tracker {
				delete(c.activeTurns, sid)
			}
			c.mu.Unlock()
		})
	}
}

// RunPromptTurn 使用统一 TurnTracker 驱动整轮 session/prompt：
// 发请求前先挂接 state_update 监听；v1 由 PromptResponse 终结，v2 由 PromptResponse ACK + state_update(idle) 驱动终态。
func (c *Connection) RunPromptTurn(
	ctx context.Context,
	sessionID string,
	prompt []ContentBlock,
	meta map[string]any,
	rpcTimeout time.Duration,
) (PromptResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	tracker, detach := c.AttachTurnTracker(sessionID)
	defer detach()

	promptCtx, promptCancel := context.WithCancel(context.Background())
	defer promptCancel()
	go func() {
		res, err := c.SessionPrompt(promptCtx, sessionID, prompt, meta, rpcTimeout)
		tracker.OnPromptResponse(res, err)
	}()

	res, err := tracker.Wait(ctx)
	if err == nil {
		return res, nil
	}
	if ctx.Err() != nil {
		tracker.MarkCancelling()
		cancelCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = c.SessionCancel(cancelCtx, sessionID)
		cancel()
		graceCtx, graceCancel := context.WithTimeout(context.Background(), CancelGraceDuration)
		graceRes, graceErr := tracker.Wait(graceCtx)
		graceCancel()
		if graceErr == nil {
			return graceRes, nil
		}
		return PromptResult{}, ctx.Err()
	}
	return PromptResult{}, err
}

// SessionCancel 向远端会话发送单向取消通知。
func (c *Connection) SessionCancel(ctx context.Context, sessionID string) error {
	return c.rpc.Notify(ctx, "session/cancel", map[string]any{"sessionId": strings.TrimSpace(sessionID)})
}

// CancelWithGrace 发送 session/cancel 并在宽限期内等待回合收敛；收敛返回 true，超时返回 false。
func (c *Connection) CancelWithGrace(ctx context.Context, sessionID string, turnDone <-chan struct{}, grace time.Duration) bool {
	if grace <= 0 {
		grace = CancelGraceDuration
	}
	cancelCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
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

// Dispose 主动关闭协议连接、释放 MCP-over-ACP 路由器与在途 TurnTracker 并关闭底层 JSON-RPC 传输。
func (c *Connection) Dispose(reason string, err error) {
	c.mu.Lock()
	c.state = ConnStateClosed
	turns := make([]*TurnTracker, 0, len(c.activeTurns))
	for _, tr := range c.activeTurns {
		turns = append(turns, tr)
	}
	clear(c.activeTurns)
	c.mu.Unlock()

	for _, tr := range turns {
		tr.OnDisconnect(err)
	}
	if c.mcpBridge != nil {
		c.mcpBridge.Close()
	}
	c.rpc.Dispose(reason, err)
}

func (c *Connection) callSessionResult(ctx context.Context, method string, params any, timeout time.Duration) (SessionNewResult, error) {
	raw, err := c.rpc.Request(ctx, method, params, timeout)
	if err != nil {
		return SessionNewResult{}, err
	}
	return DecodeSessionResult(raw)
}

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
		var outcome PermissionOutcome
		if h.OnPermission == nil {
			outcome = PermissionOutcome{Outcome: "cancelled"}
		} else {
			outcome = validatePermissionOptionSelection(req.Options, h.OnPermission(ctx, req))
		}
		return EncodePermissionResponse(outcome)

	case "elicitation/create", "session/elicitation", "_session/elicitation":
		req, err := DecodeElicitationCreateRequest(params)
		if err != nil {
			return nil, &RPCError{Code: JSONRPCInvalidParams, Message: err.Error()}
		}
		var res ElicitationResult
		switch {
		case h.OnElicitation != nil:
			res = h.OnElicitation(ctx, req)
		case c.elicitation != nil:
			res = c.elicitation.Dispatch(ctx, req)
		default:
			res = ElicitationResult{Action: "cancel"}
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
		if upd, ok := ExtractStateUpdate(update); ok && sessionID != "" {
			c.mu.RLock()
			tr := c.activeTurns[sessionID]
			c.mu.RUnlock()
			if tr != nil {
				tr.ObserveStateUpdate(upd)
			}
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
