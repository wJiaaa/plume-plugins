// session.go 实现 ACP 能力驱动建联状态机（预注册回放防污染 + 白名单非终端自动认证重试 + 瞬态保护 resume/load -> new）、
// mode->model->thinking 有序配置更新（含异步推送合并与切模型后失效思考档位重算）及三档 MCP 装配。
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
	WireVersion                int
	SupportsHTTP               bool
	AcceptsUnadvertisedHTTPMCP bool // 允许已核验方言（如 Antigravity）在未显式宣告 http 能力时仍走 Tier 1 HTTP MCP
	SupportsACP                bool
	SupportsStdio              bool
	Servers                    []pluginapi.EngineMCPServer
	SelfExecutable             string
	Router                     *MCPBridgeRouter // 可选：命中 Tier 2（MCP-over-ACP）时自动注册唯一 serverId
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

// PersistedSessionState 描述持久化在 session_store 中的 ACP 会话绑定状态（严禁含明文令牌）。
type PersistedSessionState struct {
	EngineID                  string   `json:"engineId,omitempty"`
	LaunchConfigFingerprint   string   `json:"launchConfigFingerprint,omitempty"`
	NativeSessionID           string   `json:"nativeSessionId"`
	CanonicalCWD              string   `json:"canonicalCwd"`
	AdditionalDirectories     []string `json:"additionalDirectories,omitempty"`
	Poisoned                  bool     `json:"poisoned,omitempty"`
	ModelID                   string   `json:"modelId,omitempty"`
	SupportsPlanMode          bool     `json:"supportsPlanMode,omitempty"`
	BriefingDelivered         bool     `json:"briefingDelivered,omitempty"`
	SystemPromptHash          string   `json:"systemPromptHash,omitempty"`
	PeakContextTokens         int      `json:"peakContextTokens,omitempty"`
	PendingCompactionReinject bool     `json:"pendingCompactionReinject,omitempty"`
	MCPFingerprint            string   `json:"mcpFingerprint,omitempty"`
	MCPServerKeys             []string `json:"mcpServerKeys,omitempty"`
	CompletedTurns            int      `json:"completedTurns,omitempty"`
	UpdatedAt                 int64    `json:"updatedAt,omitempty"`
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
	AuthMethodID              string // 可选：指定协议内非 terminal/env_var 认证方式 ID（空则按白名单选取首个 agent 方式）
	AuthenticateBeforeSession bool   // 是否在首次建连/恢复前主动执行一次非 terminal 协议登录
	DisableAutoAuthenticate   bool   // 设为 true 时禁用自动 auth/login 或 authenticate 重试
	IsFatalAuthErr            func(error) bool
	// OnBeforeRecovery 在发出 session/resume 或 session/load 之前被调用，
	// 供调用方预注册 nativeSessionID 并将阶段切至 replaying，返回的函数在恢复返回后立即切回 live。
	OnBeforeRecovery func(nativeSessionID string) (finishReplay func())
}

// EstablishSessionResult 描述会话建立状态机最终结果、采用的动作（"resumed"/"loaded"/"created"）、
// 是否因远端恢复失败而回落新建以及 MCP 传输层级。
type EstablishSessionResult struct {
	Session              SessionNewResult
	Action               string
	FallbackFromRecovery bool
	DefaultModeID        string
	MCPTier              MCPTransportTier
	MCPServerIDs         []string
	AppliedServers       []MCPServer
}

// BuildMCPServerConfigs 按「1. Direct HTTP -> 2. MCP-over-ACP -> 3. 纯 Go Stdio Bridge」优先级生成 mcpServers 线格式。
// 支持 AcceptsUnadvertisedHTTPMCP 供已核验方言（如 Antigravity）在未宣告 http 能力时仍走 HTTP 而不退化 Stdio。
func BuildMCPServerConfigs(opts MCPBuildOptions) (MCPBuildResult, error) {
	servers := filterValidMCPServers(opts.Servers)
	if len(servers) == 0 {
		return MCPBuildResult{Tier: MCPTierNone, WireServers: []any{}}, nil
	}
	if opts.SupportsHTTP || opts.AcceptsUnadvertisedHTTPMCP {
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

// BuildSessionMCPServers 按对端协商能力与方言 MCPPolicyDialect（AcceptsUnadvertisedHTTPMCP）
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
	acceptsUnadvertisedHTTP := false
	if mp, ok := conn.Dialect().(MCPPolicyDialect); ok && mp != nil {
		acceptsUnadvertisedHTTP = mp.AcceptsUnadvertisedHTTPMCP()
	}
	buildRes, err := BuildMCPServerConfigs(MCPBuildOptions{
		WireVersion:                conn.ProtocolVersion(),
		SupportsHTTP:               mcpCaps.HTTP,
		AcceptsUnadvertisedHTTPMCP: acceptsUnadvertisedHTTP,
		SupportsACP:                mcpCaps.ACP,
		SupportsStdio:              mcpCaps.Stdio,
		Servers:                    servers,
		SelfExecutable:             selfExecutable,
		Router:                     conn.MCPBridge(),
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

// EstablishSession 按能力驱动与瞬态保护策略执行 resume -> load -> new 状态机：
//   - 严格过滤 * / ? 非法 AdditionalDirectories；
//   - 自动认证重试 4 道防线：禁用方言开关 + 白名单仅放行非 terminal/env_var 的 agent + 过滤非认证 -32000；
//   - 恢复失败仅在确认会话无效/不存在/跨目录不兼容（ErrCatSessionInvalid / -32601 / -32602）时回落 session/new，
//     超时 / session_busy / 断连保留原 NativeSessionID 不清空历史。
func EstablishSession(ctx context.Context, conn *Connection, in EstablishSessionInput) (EstablishSessionResult, error) {
	if conn == nil {
		return EstablishSessionResult{}, errors.New("acpkit.EstablishSession requires non-nil Connection")
	}
	if ctx == nil {
		ctx = context.Background()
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
		extraDirs = NormalizeAdditionalDirectories(in.AdditionalDirectories)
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
	disableAutoAuth := in.DisableAutoAuthenticate
	if !disableAutoAuth {
		if ap, ok := dialect.(AuthPolicyDialect); ok && ap != nil && ap.DisableAutoAuthenticate() {
			disableAutoAuth = true
		}
	}

	authAttempted := false
	runAuthOnce := func(triggerErr error) (bool, error) {
		if disableAutoAuth || authAttempted {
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
				return false, fmt.Errorf("acpkit: requested auth method %q not advertised or not eligible for protocol login", in.AuthMethodID)
			}
			return false, nil
		}
		if _, err := conn.AuthLogin(ctx, method, nil, in.Timeout); err != nil {
			return false, err
		}
		return true, nil
	}

	if in.AuthenticateBeforeSession && !disableAutoAuth {
		if _, err := runAuthOnce(nil); err != nil {
			cleanupMCP()
			return EstablishSessionResult{}, err
		}
	}

	for {
		res, action, fallbackFromRecovery, authRetryErr, err := establishSessionOnce(ctx, conn, in, dialect, canReuse, extraDirs, mcpServers)
		if err == nil {
			return EstablishSessionResult{
				Session:              res,
				Action:               action,
				FallbackFromRecovery: fallbackFromRecovery,
				DefaultModeID:        DetectDefaultNonPlanMode(&res, dialect),
				MCPTier:              mcpTier,
				MCPServerIDs:         mcpServerIDs,
				AppliedServers:       mcpServers,
			}, nil
		}
		if authRetryErr != nil && !disableAutoAuth && !authAttempted && ctx.Err() == nil {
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
	dialect Dialect,
	canReuse bool,
	extraDirs []string,
	mcpServers []MCPServer,
) (res SessionNewResult, action string, fallbackFromRecovery bool, authRetryErr error, err error) {
	attemptedRecovery := false
	if canReuse {
		prevID := strings.TrimSpace(in.PrevState.NativeSessionID)
		// 因为在 session/resume 与 session/load 中重复下发 SystemPrompt 或方言 Meta 会覆写/叠写会话级前缀并击穿 Prompt Cache，
		// 所以仅在新建会话（session/new）时冻结写入原生系统前缀；续轮动态变更统一由 enginekit 以 append-only 方式随本轮输入投递。
		resumeParams := SessionResumeParams{
			SessionID:             prevID,
			CWD:                   in.CWD,
			AdditionalDirectories: extraDirs,
			MCPServers:            mcpServers,
			ReplayFrom:            in.ReplayFrom,
		}
		for _, method := range SelectSessionRecoveryMethods(conn.agentCapabilities()) {
			attemptedRecovery = true
			res, err = invokeSessionOpWithBusyRetry(ctx, conn, func() (SessionNewResult, error) {
				var finishReplay func()
				if in.OnBeforeRecovery != nil {
					finishReplay = in.OnBeforeRecovery(prevID)
				}
				var callRes SessionNewResult
				var callErr error
				if method == "session/resume" {
					callRes, callErr = conn.SessionResume(ctx, resumeParams, in.Timeout)
				} else {
					callRes, callErr = conn.SessionLoad(ctx, resumeParams, in.Timeout)
				}
				if finishReplay != nil {
					finishReplay()
				}
				return callRes, callErr
			})
			if err == nil {
				if res.SessionID == "" {
					res.SessionID = prevID
				}
				if method == "session/resume" {
					return res, "resumed", false, nil, nil
				}
				return res, "loaded", false, nil, nil
			}
			if isAuthRequiredError(err, dialect) {
				return SessionNewResult{}, "", false, err, err
			}
			if ctx.Err() != nil || (in.IsFatalAuthErr != nil && in.IsFatalAuthErr(err)) {
				return SessionNewResult{}, "", false, nil, err
			}
			if !shouldFallbackToNewSession(err, dialect) {
				// 瞬态恢复保护：超时、session_busy、断连等非会话失效错误严禁回落 session/new 清空原历史。
				return SessionNewResult{}, "", false, nil, err
			}
		}
	}

	res, err = invokeSessionOpWithBusyRetry(ctx, conn, func() (SessionNewResult, error) {
		return conn.SessionNew(ctx, SessionNewParams{
			CWD:                   in.CWD,
			AdditionalDirectories: extraDirs,
			MCPServers:            mcpServers,
			SystemPrompt:          in.SystemPrompt,
			Meta:                  in.Meta,
		}, in.Timeout)
	})
	if err != nil {
		if isAuthRequiredError(err, dialect) {
			return SessionNewResult{}, "", false, err, err
		}
		return SessionNewResult{}, "", false, nil, err
	}
	return res, "created", attemptedRecovery, nil, nil
}

func invokeSessionOpWithBusyRetry(ctx context.Context, conn *Connection, fn func() (SessionNewResult, error)) (SessionNewResult, error) {
	for attempt := 0; ; attempt++ {
		res, err := fn()
		if err == nil || ctx.Err() != nil || conn.IsClosed() {
			return res, err
		}
		if attempt >= sessionBusyMaxRetries || !IsSessionBusyError(err) {
			return res, err
		}
		if !waitBackoffContext(ctx, sessionBusyRetryDelays[attempt]) {
			return SessionNewResult{}, ctx.Err()
		}
	}
}

func shouldFallbackToNewSession(err error, dialect Dialect) bool {
	if err == nil {
		return false
	}
	var rpcErr *RPCError
	rpcCode := 0
	if errors.As(err, &rpcErr) {
		rpcCode = rpcErr.Code
	}
	if rpcCode == JSONRPCMethodNotFound || rpcCode == JSONRPCInvalidParams {
		return true
	}
	return ClassifyErrorWithDialect(err, rpcCode, dialect) == ErrCatSessionInvalid
}

func isAuthRequiredError(err error, dialect Dialect) bool {
	if err == nil {
		return false
	}
	if ap, ok := dialect.(AuthPolicyDialect); ok && ap != nil {
		if isAuth, decided := ap.IsAuthRequiredError(err); decided {
			return isAuth
		}
	}
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) {
		return false
	}
	if rpcErr.Code != JSONRPCAuthRequired {
		return false
	}
	return ClassifyErrorWithDialect(err, rpcErr.Code, dialect) == ErrCatAuthRequired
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
				if !m.IsAutoLoginEligible() {
					return AuthMethod{}, false, false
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
		if m.IsAutoLoginEligible() {
			return m, true, false
		}
	}
	return AuthMethod{}, false, sawTerminal
}
