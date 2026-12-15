// session.go 实现 ACP 能力驱动建联状态机（预注册回放防污染 + 非终端自动认证重试 + resume -> load -> new）、
// 会话级生命周期 RPC、mode->model->thinking 有序配置更新、三档 MCP 装配与零凭据指纹复用。
package acpkit

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

// MCPTransportTier 表示当前会话选定的 MCP 传输层级（优先级：HTTP > ACP > Stdio）。
type MCPTransportTier string

const (
	MCPTierNone  MCPTransportTier = ""
	MCPTierHTTP  MCPTransportTier = "http"
	MCPTierACP   MCPTransportTier = "acp"
	MCPTierStdio MCPTransportTier = "stdio"
)

// MCPBuildOptions 描述按协议版本与对端能力构造 session/new|resume|load|fork mcpServers 载荷的输入。
type MCPBuildOptions struct {
	WireVersion    int
	SupportsHTTP   bool
	SupportsACP    bool
	SupportsStdio  bool
	Servers        []pluginapi.EngineMCPServer
	SelfExecutable string
	Router         *MCPBridgeRouter // 可选：命中 Tier 2（MCP-over-ACP）时自动注册唯一 serverId
}

// MCPBuildResult 汇总三档 MCP 协商结果、可直接序列化发送的线格式列表与已注册 serverId。
type MCPBuildResult struct {
	Tier        MCPTransportTier
	WireServers []any
	ServerIDs   []string
}

// MCPWireHeader 对应 ACP v1/v2 HttpHeader（name + value）。
type MCPWireHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// MCPWireEnvVar 对应 ACP v1/v2 EnvVariable（name + value）。
type MCPWireEnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// MCPWireHTTPServer 对应 ACP v1/v2 McpServer::Http（type:"http" + 必填 headers 数组）。
type MCPWireHTTPServer struct {
	Type    string          `json:"type"`
	Name    string          `json:"name"`
	URL     string          `json:"url"`
	Headers []MCPWireHeader `json:"headers"`
}

// MCPWireACPServer 对应 ACP v1/v2 McpServer::Acp（type:"acp" + name + serverId）。
type MCPWireACPServer struct {
	Type     string `json:"type"`
	Name     string `json:"name"`
	ServerID string `json:"serverId"`
}

// MCPWireStdioServer 对应 ACP McpServer::Stdio：v1 置空 Type（省略 type 字段），v2 显式置 Type="stdio"。
type MCPWireStdioServer struct {
	Type    string          `json:"type,omitempty"`
	Name    string          `json:"name"`
	Command string          `json:"command"`
	Args    []string        `json:"args"`
	Env     []MCPWireEnvVar `json:"env"`
}

// EstablishSessionInput 描述建立或恢复远端 ACP 会话的策略输入。
type EstablishSessionInput struct {
	EngineID                  string
	LaunchConfigFingerprint   string
	CWD                       string
	AdditionalDirectories     []string
	MCPServers                []MCPServer
	HostMCPServers            []pluginapi.EngineMCPServer // 若 MCPServers 为空则按三档优先级自动装配
	SelfExecutable            string
	MCPServerKeys             []string
	MCPFingerprint            string
	SystemPrompt              *SystemPromptParam
	Meta                      map[string]any
	PrevState                 *PersistedSessionState
	ResetSession              bool
	ReplayFrom                *ReplayFrom
	Dialect                   Dialect
	Timeout                   time.Duration
	AuthMethodID              string // 可选：指定协议内非 terminal 认证方式 ID（空则选取首个非 terminal 方式）
	AuthenticateBeforeSession bool   // 是否在首次建连/恢复前主动执行一次非 terminal 协议登录
	IsFatalAuthErr            func(error) bool
	// OnBeforeRecovery 在发出 session/resume 或 session/load 之前被调用，
	// 供调用方预注册 nativeSessionID 并将阶段切至 replaying，返回的函数在恢复返回后立即切回 live。
	OnBeforeRecovery func(nativeSessionID string) (finishReplay func())
}

// EstablishSessionResult 描述会话建立状态机最终结果、采用的动作（"resumed"/"loaded"/"created"）与 MCP 传输层级。
type EstablishSessionResult struct {
	Session        SessionNewResult
	Action         string
	DefaultModeID  string
	MCPTier        MCPTransportTier
	MCPServerIDs   []string
	AppliedServers []MCPServer
}

// SessionNew 创建新的远端 ACP 会话。
func (c *Connection) SessionNew(ctx context.Context, params SessionNewParams, timeout time.Duration) (SessionNewResult, error) {
	body, err := EncodeSessionNewRequest(c.Codec(), c.agentCapabilities(), params)
	if err != nil {
		return SessionNewResult{}, err
	}
	return c.callSessionResult(ctx, "session/new", body, timeout)
}

// SessionResume 恢复已有远端 ACP 会话（支持 v2 replayFrom 与 additionalDirectories）。
func (c *Connection) SessionResume(ctx context.Context, params SessionResumeParams, timeout time.Duration) (SessionNewResult, error) {
	body, err := EncodeSessionResumeRequest(c.Codec(), c.agentCapabilities(), "session/resume", params)
	if err != nil {
		return SessionNewResult{}, err
	}
	return c.callSessionResult(ctx, "session/resume", body, timeout)
}

// SessionLoad 加载已有远端 ACP 会话历史（v1 能力驱动回退路径）。
func (c *Connection) SessionLoad(ctx context.Context, params SessionResumeParams, timeout time.Duration) (SessionNewResult, error) {
	body, err := EncodeSessionResumeRequest(c.Codec(), c.agentCapabilities(), "session/load", params)
	if err != nil {
		return SessionNewResult{}, err
	}
	return c.callSessionResult(ctx, "session/load", body, timeout)
}

// SessionFork 从指定远端会话分叉新会话。
func (c *Connection) SessionFork(ctx context.Context, params SessionForkRequest, timeout time.Duration) (SessionNewResult, error) {
	body, err := EncodeSessionForkRequest(c.Codec(), c.agentCapabilities(), params)
	if err != nil {
		return SessionNewResult{}, err
	}
	return c.callSessionResult(ctx, "session/fork", body, timeout)
}

// SessionList 按协商能力枚举远端持久会话列表。
func (c *Connection) SessionList(ctx context.Context, params SessionListParams, timeout time.Duration) (SessionListResult, error) {
	raw, err := c.rpc.Request(ctx, "session/list", EncodeSessionListRequest(params), timeout)
	if err != nil {
		return SessionListResult{}, err
	}
	return DecodeSessionListResponse(raw)
}

// SessionClose 显式关闭指定远端会话。
func (c *Connection) SessionClose(ctx context.Context, sessionID string, timeout time.Duration) error {
	body, err := EncodeSessionCloseRequest(sessionID, nil)
	if err != nil {
		return err
	}
	_, err = c.rpc.Request(ctx, "session/close", body, timeout)
	return err
}

// SessionDelete 显式删除指定远端会话。
func (c *Connection) SessionDelete(ctx context.Context, sessionID string, timeout time.Duration) error {
	body, err := EncodeSessionDeleteRequest(sessionID, nil)
	if err != nil {
		return err
	}
	_, err = c.rpc.Request(ctx, "session/delete", body, timeout)
	return err
}

// SessionSetMode 设置远端会话模式（兼容 v1 session/set_mode）。
func (c *Connection) SessionSetMode(ctx context.Context, sessionID, modeID string, timeout time.Duration) error {
	_, err := c.rpc.Request(ctx, "session/set_mode", map[string]any{
		"sessionId": strings.TrimSpace(sessionID),
		"modeId":    strings.TrimSpace(modeID),
	}, timeout)
	return err
}

// SessionSetConfigOption 经 WireCodec 设置单个会话配置项（同时支持 select/id 与 boolean）并返回最新配置快照。
func (c *Connection) SessionSetConfigOption(ctx context.Context, sessionID string, opt ConfigOptionSetValue, timeout time.Duration) ([]ConfigOption, error) {
	body, err := EncodeSetConfigOptionRequest(c.Codec(), sessionID, opt)
	if err != nil {
		return nil, err
	}
	raw, err := c.rpc.Request(ctx, "session/set_config_option", body, timeout)
	if err != nil {
		return nil, err
	}
	return DecodeSetConfigOptionResponse(raw)
}

// SessionSetModel 仅在已核验方言显式允许（SupportsLegacySetModel）时调用旧版 session/set_model。
func (c *Connection) SessionSetModel(ctx context.Context, sessionID, modelID string, timeout time.Duration) error {
	if !c.dialect.SupportsLegacySetModel(c.InitResult()) {
		return fmt.Errorf("acpkit: dialect %q does not permit legacy session/set_model", c.dialect.Name())
	}
	_, err := c.rpc.Request(ctx, "session/set_model", map[string]any{
		"sessionId": strings.TrimSpace(sessionID),
		"modelId":   strings.TrimSpace(modelID),
	}, timeout)
	return err
}

// BuildMCPServerConfigs 按「1. Direct HTTP -> 2. MCP-over-ACP -> 3. 纯 Go Stdio Bridge」优先级生成 mcpServers 线格式。
// v1 协议下 stdio 为所有 Agent 必选基础传输；v2 协议下仅在对端显式宣告 SupportsStdio 时启用 Tier 3。
func BuildMCPServerConfigs(opts MCPBuildOptions) (MCPBuildResult, error) {
	servers := filterValidMCPServers(opts.Servers)
	if len(servers) == 0 {
		return MCPBuildResult{Tier: MCPTierNone, WireServers: []any{}}, nil
	}
	if opts.SupportsHTTP {
		wire := make([]any, 0, len(servers))
		for _, srv := range servers {
			wire = append(wire, MCPWireHTTPServer{Type: "http", Name: srv.Name, URL: srv.URL, Headers: buildSortedMCPHeaders(srv.Headers)})
		}
		return MCPBuildResult{Tier: MCPTierHTTP, WireServers: wire}, nil
	}
	if opts.SupportsACP {
		wire := make([]any, 0, len(servers))
		ids := make([]string, 0, len(servers))
		for i, srv := range servers {
			sid := fmt.Sprintf("plume-mcp-%d", i+1)
			if opts.Router != nil {
				var err error
				if sid, err = opts.Router.RegisterServer(srv); err != nil {
					opts.Router.UnregisterServers(ids)
					return MCPBuildResult{}, err
				}
			}
			ids = append(ids, sid)
			wire = append(wire, MCPWireACPServer{Type: "acp", Name: srv.Name, ServerID: sid})
		}
		return MCPBuildResult{Tier: MCPTierACP, WireServers: wire, ServerIDs: ids}, nil
	}
	isV2 := opts.WireVersion >= 2
	if isV2 && !opts.SupportsStdio {
		return MCPBuildResult{Tier: MCPTierNone, WireServers: []any{}}, nil
	}
	exe := strings.TrimSpace(opts.SelfExecutable)
	if exe == "" {
		resolved, err := os.Executable()
		if err != nil || strings.TrimSpace(resolved) == "" {
			return MCPBuildResult{}, errors.New("acpkit: SelfExecutable is required for stdio MCP bridge")
		}
		exe = resolved
	}
	if !filepath.IsAbs(exe) {
		return MCPBuildResult{}, fmt.Errorf("acpkit: SelfExecutable %q must be an absolute path", exe)
	}
	wireType := ""
	if isV2 {
		wireType = "stdio"
	}
	wire := make([]any, 0, len(servers))
	for _, srv := range servers {
		wire = append(wire, MCPWireStdioServer{
			Type: wireType, Name: srv.Name, Command: exe,
			Args: []string{enginekit.MCPStdioBridgeFlag}, Env: buildMCPStdioBridgeEnv(srv),
		})
	}
	return MCPBuildResult{Tier: MCPTierStdio, WireServers: wire}, nil
}

func filterValidMCPServers(servers []pluginapi.EngineMCPServer) []pluginapi.EngineMCPServer {
	out := make([]pluginapi.EngineMCPServer, 0, len(servers))
	for _, s := range servers {
		name, u := strings.TrimSpace(s.Name), strings.TrimSpace(s.URL)
		if name == "" || u == "" {
			continue
		}
		out = append(out, pluginapi.EngineMCPServer{Name: name, URL: u, Headers: maps.Clone(s.Headers)})
	}
	return out
}

func buildSortedMCPHeaders(headers map[string]string) []MCPWireHeader {
	if len(headers) == 0 {
		return []MCPWireHeader{}
	}
	keys := make([]string, 0, len(headers))
	for k := range headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]MCPWireHeader, 0, len(keys))
	for _, k := range keys {
		out = append(out, MCPWireHeader{Name: k, Value: headers[k]})
	}
	return out
}

func buildMCPStdioBridgeEnv(srv pluginapi.EngineMCPServer) []MCPWireEnvVar {
	env := make([]MCPWireEnvVar, 0, 2)
	for k, v := range srv.Headers {
		if !strings.EqualFold(strings.TrimSpace(k), "Authorization") {
			continue
		}
		trimmed := strings.TrimSpace(v)
		if len(trimmed) >= 7 && strings.EqualFold(trimmed[:7], "bearer ") {
			if tok := strings.TrimSpace(trimmed[7:]); tok != "" {
				env = append(env, MCPWireEnvVar{Name: enginekit.EnvMCPBridgeToken, Value: tok})
			}
		}
		break
	}
	return append(env, MCPWireEnvVar{Name: enginekit.EnvMCPBridgeURL, Value: srv.URL})
}

// BuildSessionMCPServers 按对端协商能力（1. Direct HTTP -> 2. MCP-over-ACP -> 3. 纯 Go Stdio Bridge）
// 构造领域 []MCPServer 并自动向 conn.MCPBridge() 注册 Tier 2 serverId。
func BuildSessionMCPServers(
	conn *Connection,
	servers []pluginapi.EngineMCPServer,
	selfExecutable string,
) ([]MCPServer, MCPBuildResult, error) {
	if conn == nil {
		return []MCPServer{}, MCPBuildResult{Tier: MCPTierNone, WireServers: []any{}}, nil
	}
	mcpCaps := conn.MCPCapabilities()
	buildRes, err := BuildMCPServerConfigs(MCPBuildOptions{
		WireVersion:    conn.ProtocolVersion(),
		SupportsHTTP:   mcpCaps.HTTP,
		SupportsACP:    mcpCaps.ACP,
		SupportsStdio:  mcpCaps.Stdio,
		Servers:        servers,
		SelfExecutable: selfExecutable,
		Router:         conn.MCPBridge(),
	})
	if err != nil {
		return nil, MCPBuildResult{}, err
	}
	domain := make([]MCPServer, 0, len(buildRes.WireServers))
	for _, item := range buildRes.WireServers {
		switch s := item.(type) {
		case MCPWireHTTPServer:
			hdrs := make([]HTTPMCPHeader, 0, len(s.Headers))
			for _, h := range s.Headers {
				hdrs = append(hdrs, HTTPMCPHeader{Name: h.Name, Value: h.Value})
			}
			domain = append(domain, NewHTTPMCPServer(s.Name, s.URL, hdrs))
		case MCPWireACPServer:
			domain = append(domain, NewACPMCPServer(s.Name, s.ServerID))
		case MCPWireStdioServer:
			envs := make([]EnvVariable, 0, len(s.Env))
			for _, e := range s.Env {
				envs = append(envs, EnvVariable{Name: e.Name, Value: e.Value})
			}
			domain = append(domain, NewStdioMCPServer(s.Name, s.Command, s.Args, envs))
		}
	}
	return domain, buildRes, nil
}

// EstablishSession 按能力驱动（SelectSessionRecoveryMethods）与 MCP 复用规则执行 resume -> load -> new 状态机；
// 支持显式配置或在收到 -32000 认证错误时对非 terminal 认证方式自动调用一次 AuthLogin 重试，
// 并在任何失败路径统一回收本轮新注册的 Tier 2 MCP serverId。
func EstablishSession(ctx context.Context, conn *Connection, in EstablishSessionInput) (EstablishSessionResult, error) {
	if conn == nil {
		return EstablishSessionResult{}, errors.New("acpkit.EstablishSession requires non-nil Connection")
	}
	mcpServers := in.MCPServers
	var mcpTier MCPTransportTier
	var mcpServerIDs []string
	if len(mcpServers) == 0 && len(in.HostMCPServers) > 0 {
		built, buildRes, err := BuildSessionMCPServers(conn, in.HostMCPServers, in.SelfExecutable)
		if err != nil {
			return EstablishSessionResult{}, err
		}
		mcpServers = built
		mcpTier = buildRes.Tier
		mcpServerIDs = buildRes.ServerIDs
	}
	cleanupMCP := func() {
		if len(mcpServerIDs) > 0 && conn.MCPBridge() != nil {
			conn.MCPBridge().UnregisterServers(mcpServerIDs)
		}
	}

	var extraDirs []string
	if conn.SupportsAdditionalDirectories() && len(in.AdditionalDirectories) > 0 {
		extraDirs = append([]string(nil), in.AdditionalDirectories...)
	}

	canonicalCWD := enginekit.CanonicalizeWorkspacePath(in.CWD)
	prevCWD := ""
	if in.PrevState != nil && strings.TrimSpace(in.PrevState.CanonicalCWD) != "" {
		prevCWD = enginekit.CanonicalizeWorkspacePath(in.PrevState.CanonicalCWD)
	}
	canReuse := canReusePersistedSession(in, canonicalCWD, prevCWD)

	dialect := in.Dialect
	if dialect == nil {
		dialect = conn.Dialect()
	}

	authAttempted := false
	runAuthOnce := func(triggerErr error) (bool, error) {
		if authAttempted {
			return false, triggerErr
		}
		authAttempted = true
		method, found, terminalOnly := selectNonTerminalAuthMethod(conn.InitResult(), in.AuthMethodID)
		if terminalOnly {
			if triggerErr != nil {
				return false, fmt.Errorf("acpkit: authentication requires terminal login (protocol auth/login does not support terminal auth methods): %w", triggerErr)
			}
			return false, errors.New("acpkit: authentication requires terminal login (protocol auth/login does not support terminal auth methods)")
		}
		if !found {
			if triggerErr != nil {
				return false, triggerErr
			}
			if strings.TrimSpace(in.AuthMethodID) != "" {
				return false, fmt.Errorf("acpkit: requested auth method %q not advertised by agent", in.AuthMethodID)
			}
			return false, nil
		}
		if _, err := conn.AuthLogin(ctx, method, nil, in.Timeout); err != nil {
			return false, err
		}
		return true, nil
	}

	if in.AuthenticateBeforeSession {
		if _, err := runAuthOnce(nil); err != nil {
			cleanupMCP()
			return EstablishSessionResult{}, err
		}
	}

	for {
		res, action, authRetryErr, err := establishSessionOnce(ctx, conn, in, canReuse, extraDirs, mcpServers)
		if err == nil {
			return EstablishSessionResult{
				Session:        res,
				Action:         action,
				DefaultModeID:  DetectDefaultNonPlanMode(&res, dialect),
				MCPTier:        mcpTier,
				MCPServerIDs:   mcpServerIDs,
				AppliedServers: mcpServers,
			}, nil
		}
		if authRetryErr != nil && !authAttempted && ctx.Err() == nil {
			retried, authErr := runAuthOnce(authRetryErr)
			if authErr != nil {
				cleanupMCP()
				return EstablishSessionResult{}, authErr
			}
			if retried {
				continue
			}
		}
		cleanupMCP()
		return EstablishSessionResult{}, err
	}
}

func establishSessionOnce(
	ctx context.Context,
	conn *Connection,
	in EstablishSessionInput,
	canReuse bool,
	extraDirs []string,
	mcpServers []MCPServer,
) (res SessionNewResult, action string, authRetryErr error, err error) {
	if canReuse {
		prevID := strings.TrimSpace(in.PrevState.NativeSessionID)
		resumeParams := SessionResumeParams{
			SessionID:             prevID,
			CWD:                   in.CWD,
			AdditionalDirectories: extraDirs,
			MCPServers:            mcpServers,
			ReplayFrom:            in.ReplayFrom,
			SystemPrompt:          in.SystemPrompt,
			Meta:                  in.Meta,
		}
		for _, method := range SelectSessionRecoveryMethods(conn.agentCapabilities()) {
			var finishReplay func()
			if in.OnBeforeRecovery != nil {
				finishReplay = in.OnBeforeRecovery(prevID)
			}
			if method == "session/resume" {
				res, err = conn.SessionResume(ctx, resumeParams, in.Timeout)
			} else {
				res, err = conn.SessionLoad(ctx, resumeParams, in.Timeout)
			}
			if finishReplay != nil {
				finishReplay()
			}
			if err == nil {
				if res.SessionID == "" {
					res.SessionID = prevID
				}
				if method == "session/resume" {
					return res, "resumed", nil, nil
				}
				return res, "loaded", nil, nil
			}
			if isAuthRequiredError(err) {
				return SessionNewResult{}, "", err, err
			}
			if ctx.Err() != nil || (in.IsFatalAuthErr != nil && in.IsFatalAuthErr(err)) {
				return SessionNewResult{}, "", nil, err
			}
		}
	}

	res, err = conn.SessionNew(ctx, SessionNewParams{
		CWD:                   in.CWD,
		AdditionalDirectories: extraDirs,
		MCPServers:            mcpServers,
		SystemPrompt:          in.SystemPrompt,
		Meta:                  in.Meta,
	}, in.Timeout)
	if err != nil {
		if isAuthRequiredError(err) {
			return SessionNewResult{}, "", err, err
		}
		return SessionNewResult{}, "", nil, err
	}
	return res, "created", nil, nil
}

func isAuthRequiredError(err error) bool {
	var rpcErr *RPCError
	return errors.As(err, &rpcErr) && rpcErr.Code == JSONRPCAuthRequired
}

func selectNonTerminalAuthMethod(initRes *InitializeResult, preferredID string) (method AuthMethod, found bool, terminalOnly bool) {
	if initRes == nil || len(initRes.AuthMethods) == 0 {
		return AuthMethod{}, false, false
	}
	preferred := strings.TrimSpace(preferredID)
	if preferred != "" {
		for _, m := range initRes.AuthMethods {
			if strings.EqualFold(strings.TrimSpace(m.MethodID), preferred) {
				if m.IsTerminal() {
					return AuthMethod{}, false, true
				}
				return m, true, false
			}
		}
		return AuthMethod{}, false, false
	}
	sawTerminal := false
	for _, m := range initRes.AuthMethods {
		if m.IsTerminal() {
			sawTerminal = true
			continue
		}
		if strings.TrimSpace(m.MethodID) != "" {
			return m, true, false
		}
	}
	return AuthMethod{}, false, sawTerminal
}

// ApplyConfigOptionsOrdered 复用 PlanOrderedConfigUpdates 按 mode -> model -> thinking -> other 确定性顺序下发配置项，
// 若前序变更已级联使目标项等于目标值则自动跳过冗余请求（同时支持 select/id 与 boolean 配置项）。
func (c *Connection) ApplyConfigOptionsOrdered(
	ctx context.Context,
	sessionID string,
	updates []ConfigOptionSetValue,
	current []ConfigOption,
	timeout time.Duration,
) ([]ConfigOption, error) {
	if len(updates) == 0 {
		return current, nil
	}
	latest := append([]ConfigOption(nil), current...)
	planned := PlanOrderedConfigUpdates(latest, updates)
	for _, upd := range planned {
		// 每次前序更新可能级联修改其他选项，逐项再次比对 latest 跳过冗余下发。
		if len(PlanOrderedConfigUpdates(latest, []ConfigOptionSetValue{upd})) == 0 {
			continue
		}
		next, err := c.SessionSetConfigOption(ctx, sessionID, upd, timeout)
		if err != nil {
			return latest, err
		}
		if len(next) > 0 {
			latest = next
		}
	}
	return latest, nil
}
