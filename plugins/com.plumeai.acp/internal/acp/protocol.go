// protocol.go 实现 ACP v1/v2 协议状态机与反向请求安全闸：
// 禁用 fs/terminal 回调，仅放行 session/request_permission 与 elicitation/create，
// 提供严格有序配置下发（mode -> model -> other）及 15s 宽限取消强杀退休。
package acp

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"
)

// CancelGraceDuration 是 session/cancel 后等待在途 prompt 收口的最大宽限时间。
const CancelGraceDuration = 15 * time.Second

// DefaultClientCapabilities 硬编码禁用本地文件系统与终端回调，仅开放表单征询。
func DefaultClientCapabilities() ClientCapabilities {
	return ClientCapabilities{
		FS:          ClientFSCapabilities{ReadTextFile: false, WriteTextFile: false},
		Terminal:    false,
		Elicitation: ClientElicitationCapabilities{Form: map[string]any{}},
	}
}

// ConfigOptionUpdate 描述单条待下发的会话配置更新。
type ConfigOptionUpdate struct {
	ConfigID string
	Value    string
	Category string
}

// ConnectionHandlers 汇总协议层对上层暴露的事件与反向请求回调。
type ConnectionHandlers struct {
	OnSessionUpdate func(sessionID string, update RawSessionUpdate)
	OnPermission    func(ctx context.Context, req PermissionRequest) PermissionOutcome
	OnElicitation   func(ctx context.Context, req ElicitationRequest) ElicitationResult
	OnNotification  func(method string, params json.RawMessage)
}

// Connection 封装单条 ACP 子进程连接的协议状态机。
type Connection struct {
	rpc     *RPCClient
	dialect DialectBridge

	mu           sync.RWMutex
	protoVersion int
	initResult   *InitializeResult
	handlers     ConnectionHandlers
}

// NewConnection 构造协议状态机并挂载反向请求安全闸。
func NewConnection(rpc *RPCClient, dialect DialectBridge, handlers ConnectionHandlers) (*Connection, error) {
	if rpc == nil || dialect == nil {
		return nil, errors.New("acp.NewConnection requires rpc and dialect")
	}
	conn := &Connection{
		rpc:          rpc,
		dialect:      dialect,
		protoVersion: 1,
		handlers:     handlers,
	}
	rpc.SetHandlers(conn.handleInboundRequest, conn.handleInboundNotification)
	return conn, nil
}

// RPC 返回底层 JSON-RPC 客户端。
func (c *Connection) RPC() *RPCClient { return c.rpc }

// ProtocolVersion 返回按结构形状探测出的协商协议版本（1 或 2）。
func (c *Connection) ProtocolVersion() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.protoVersion
}

// InitResult 返回缓存的 initialize 响应快照。
func (c *Connection) InitResult() *InitializeResult {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.initResult
}

// IsClosed 报告底层连接是否已关闭。
func (c *Connection) IsClosed() bool { return c.rpc.IsClosed() }

// SetHandlers 更新协议事件回调。
func (c *Connection) SetHandlers(h ConnectionHandlers) {
	c.mu.Lock()
	c.handlers = h
	c.mu.Unlock()
}

// Initialize 执行 ACP initialize 握手并按方言结构判定协议版本。
func (c *Connection) Initialize(ctx context.Context, clientName, clientVersion string, timeout time.Duration) (InitializeResult, error) {
	if clientName == "" {
		clientName = "plume-acp"
	}
	if clientVersion == "" {
		clientVersion = "0.1.1"
	}
	params := InitializeParams{
		ProtocolVersion:    2,
		ClientInfo:         ClientInfo{Name: clientName, Version: clientVersion},
		ClientCapabilities: DefaultClientCapabilities(),
	}
	raw, err := c.rpc.Request(ctx, "initialize", params, timeout)
	if err != nil {
		return InitializeResult{}, err
	}
	var res InitializeResult
	if len(raw) > 0 {
		if uerr := json.Unmarshal(raw, &res); uerr != nil {
			return InitializeResult{}, uerr
		}
	}
	ver := c.dialect.DetectProtocolVersion(res)
	c.mu.Lock()
	cp := res
	c.initResult = &cp
	c.protoVersion = ver
	c.mu.Unlock()
	return res, nil
}

// SessionNew 调用 session/new 创建全新 ACP 原生会话。
func (c *Connection) SessionNew(ctx context.Context, params SessionNewParams, timeout time.Duration) (SessionNewResult, error) {
	if params.MCPServers == nil {
		params.MCPServers = []HTTPMCPServer{}
	}
	return c.callSessionResult(ctx, "session/new", params, timeout)
}

// SessionResume 调用 session/resume 恢复既有原生会话；按 ACP 规范响应省略 sessionId 时自动回填请求参数。
func (c *Connection) SessionResume(ctx context.Context, params SessionResumeParams, timeout time.Duration) (SessionNewResult, error) {
	if params.MCPServers == nil {
		params.MCPServers = []HTTPMCPServer{}
	}
	res, err := c.callSessionResult(ctx, "session/resume", params, timeout)
	if err == nil && res.SessionID == "" {
		res.SessionID = params.SessionID
	}
	return res, err
}

// SessionLoad 调用 session/load 加载既有原生会话；按 ACP 规范响应省略 sessionId 时自动回填请求参数。
func (c *Connection) SessionLoad(ctx context.Context, params SessionResumeParams, timeout time.Duration) (SessionNewResult, error) {
	if params.MCPServers == nil {
		params.MCPServers = []HTTPMCPServer{}
	}
	res, err := c.callSessionResult(ctx, "session/load", params, timeout)
	if err == nil && res.SessionID == "" {
		res.SessionID = params.SessionID
	}
	return res, err
}

func (c *Connection) callSessionResult(ctx context.Context, method string, params any, timeout time.Duration) (SessionNewResult, error) {
	raw, err := c.rpc.Request(ctx, method, params, timeout)
	if err != nil {
		return SessionNewResult{}, err
	}
	var res SessionNewResult
	if len(raw) > 0 {
		if uerr := json.Unmarshal(raw, &res); uerr != nil {
			return SessionNewResult{}, uerr
		}
	}
	return res, nil
}

// SessionSetMode 调用 session/set_mode 设置目标模式。
func (c *Connection) SessionSetMode(ctx context.Context, sessionID, modeID string, timeout time.Duration) error {
	_, err := c.rpc.Request(ctx, "session/set_mode", map[string]string{
		"sessionId": sessionID,
		"modeId":    modeID,
	}, timeout)
	return err
}

// SessionSetConfigOption 调用 session/set_config_option 修改单个配置项并返回解析后的新 configOptions。
func (c *Connection) SessionSetConfigOption(ctx context.Context, sessionID, configID, value string, timeout time.Duration) ([]ConfigOption, error) {
	raw, err := c.rpc.Request(ctx, "session/set_config_option", map[string]string{
		"sessionId": sessionID,
		"configId":  configID,
		"value":     value,
	}, timeout)
	if err != nil {
		return nil, err
	}
	var wrapper struct {
		ConfigOptions []ConfigOption `json:"configOptions"`
		Result        *struct {
			ConfigOptions []ConfigOption `json:"configOptions"`
		} `json:"result"`
	}
	if len(raw) > 0 {
		if uerr := json.Unmarshal(raw, &wrapper); uerr != nil {
			return nil, uerr
		}
	}
	if len(wrapper.ConfigOptions) > 0 {
		return wrapper.ConfigOptions, nil
	}
	if wrapper.Result != nil && len(wrapper.Result.ConfigOptions) > 0 {
		return wrapper.Result.ConfigOptions, nil
	}
	return nil, nil
}

// ApplyConfigOptionsOrdered 按 mode -> model -> other 严格串行下发配置项，防切换 mode 重置模型/思考档位。
func (c *Connection) ApplyConfigOptionsOrdered(ctx context.Context, sessionID string, updates []ConfigOptionUpdate, timeout time.Duration) error {
	if len(updates) == 0 {
		return nil
	}
	type ranked struct {
		item  ConfigOptionUpdate
		index int
		rank  int
	}
	list := make([]ranked, len(updates))
	for i, u := range updates {
		list[i] = ranked{item: u, index: i, rank: configOptionRank(u)}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].rank != list[j].rank {
			return list[i].rank < list[j].rank
		}
		return list[i].index < list[j].index
	})
	var latestOpts []ConfigOption
	for _, entry := range list {
		if shouldSkipConfigOptionAfterCascade(latestOpts, entry.item) {
			continue
		}
		nextOpts, err := c.SessionSetConfigOption(ctx, sessionID, entry.item.ConfigID, entry.item.Value, timeout)
		if err != nil {
			return err
		}
		if len(nextOpts) > 0 {
			latestOpts = nextOpts
		}
	}
	return nil
}

func configOptionRank(u ConfigOptionUpdate) int {
	cat := strings.ToLower(strings.TrimSpace(u.Category))
	id := strings.ToLower(strings.TrimSpace(u.ConfigID))
	if cat == "mode" || id == "mode" {
		return 0
	}
	if cat == "model" || id == "model" {
		return 1
	}
	return 2
}

// SessionPrompt 发起 session/prompt 推理回合；timeout==0 时不设短超时。
func (c *Connection) SessionPrompt(ctx context.Context, sessionID string, prompt []ContentBlock, timeout time.Duration) (PromptResult, error) {
	if prompt == nil {
		prompt = []ContentBlock{}
	}
	raw, err := c.rpc.Request(ctx, "session/prompt", map[string]any{
		"sessionId": sessionID,
		"prompt":    prompt,
	}, timeout)
	if err != nil {
		return PromptResult{}, err
	}
	var res PromptResult
	if len(raw) > 0 {
		if uerr := json.Unmarshal(raw, &res); uerr != nil {
			return PromptResult{}, uerr
		}
	}
	return res, nil
}

// SessionCancel 发送单向 session/cancel 通知。
func (c *Connection) SessionCancel(ctx context.Context, sessionID string) error {
	return c.rpc.Notify(ctx, "session/cancel", map[string]string{"sessionId": sessionID})
}

// SessionClose 调用 session/close 单独关闭指定原生会话，避免多会话共享进程被连坐强杀。
func (c *Connection) SessionClose(ctx context.Context, sessionID string, timeout time.Duration) error {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return nil
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	_, err := c.rpc.Request(ctx, "session/close", map[string]string{"sessionId": sid}, timeout)
	return err
}

// SessionFork 调用标准 ACP session/fork 从已有原生会话克隆出独立新会话。
func (c *Connection) SessionFork(ctx context.Context, req SessionForkRequest, timeout time.Duration) (SessionNewResult, error) {
	if req.MCPServers == nil {
		req.MCPServers = []HTTPMCPServer{}
	}
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return c.callSessionResult(ctx, "session/fork", req, timeout)
}

// SupportsSessionClose 报告远端 Agent 是否宣告支持 session/close。
func (c *Connection) SupportsSessionClose() bool { return c.hasSessionCapability("close") }

// SupportsSessionFork 报告远端 Agent 是否宣告支持 session/fork。
func (c *Connection) SupportsSessionFork() bool { return c.hasSessionCapability("fork") }

func (c *Connection) hasSessionCapability(name string) bool {
	initRes := c.InitResult()
	if initRes == nil {
		return false
	}
	for _, capRoot := range []map[string]any{initRes.AgentCapabilities, initRes.Capabilities} {
		if len(capRoot) == 0 {
			continue
		}
		for _, k := range []string{"sessionCapabilities", "session_capabilities"} {
			if sc, ok := capRoot[k].(map[string]any); ok {
				if _, exists := sc[name]; exists {
					return true
				}
			}
		}
	}
	return false
}

// CancelWithGrace 发送 session/cancel 并在 grace 时间内等待 promptDone 收口，超时则调用 onRetire 强杀退休进程。
func (c *Connection) CancelWithGrace(ctx context.Context, sessionID string, promptDone <-chan struct{}, onRetire func(), grace time.Duration) (settled bool, retired bool) {
	if grace < 0 {
		grace = CancelGraceDuration
	}
	cancelCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	_ = c.SessionCancel(cancelCtx, sessionID)
	cancel()

	timer := time.NewTimer(grace)
	defer timer.Stop()

	select {
	case <-promptDone:
		return true, false
	case <-timer.C:
		if onRetire != nil {
			onRetire()
		}
		return false, true
	case <-ctx.Done():
		if onRetire != nil {
			onRetire()
		}
		return false, true
	}
}

// Dispose 主动关闭底层 JSON-RPC 连接。
func (c *Connection) Dispose(reason string) {
	c.rpc.Dispose(reason, nil)
}

// shouldSkipConfigOptionAfterCascade 依据服务端最新返回的 configOptions 校验后续配置项（如 thought_level）是否仍合法。
func shouldSkipConfigOptionAfterCascade(latest []ConfigOption, upd ConfigOptionUpdate) bool {
	if len(latest) == 0 || configOptionRank(upd) < 2 {
		return false
	}
	wantID := strings.ToLower(strings.TrimSpace(upd.ConfigID))
	wantCat := strings.ToLower(strings.TrimSpace(upd.Category))
	for _, opt := range latest {
		id := strings.ToLower(strings.TrimSpace(opt.ID))
		cat := strings.ToLower(strings.TrimSpace(opt.Category))
		if id != wantID && (wantCat == "" || cat != wantCat) {
			continue
		}
		if opt.CurrentValue == upd.Value {
			return true
		}
		if len(opt.Options) == 0 {
			return false
		}
		for _, item := range opt.Options {
			if item.Value == upd.Value {
				return false
			}
		}
		return true
	}
	return true
}
