// mcp.go 实现双向 MCP-over-ACP 协议路由器 MCPBridgeRouter：
// 16 连接硬上限、首包 initialize 单飞门控、Mcp-Protocol-Version 缓存透传、
// 断连 5s 有界 HTTP DELETE、回环防代理/防重定向与 IsVerifiedConnection 零信任证明。
package acpkit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	mcpHeaderSessionID       = "Mcp-Session-Id"
	mcpHeaderProtocolVersion = "Mcp-Protocol-Version"
	mcpRouterMaxResponseSize = 16 * 1024 * 1024
	maxMCPBridgeConnections  = 16
	mcpDeleteTimeout         = 5 * time.Second
)

// MCPConnectParams 对应入站 ACP mcp/connect 请求参数。
type MCPConnectParams struct {
	ServerID string         `json:"serverId"`
	Meta     map[string]any `json:"_meta,omitempty"`
}

// MCPConnectResult 对应 mcp/connect 响应载荷。
type MCPConnectResult struct {
	ConnectionID string `json:"connectionId"`
}

// MCPDisconnectParams 对应入站 ACP mcp/disconnect 请求参数。
type MCPDisconnectParams struct {
	ConnectionID string         `json:"connectionId"`
	Meta         map[string]any `json:"_meta,omitempty"`
}

// MCPDisconnectResult 对应 mcp/disconnect 响应载荷（空对象）。
type MCPDisconnectResult struct{}

// MCPMessageParams 对应入站 ACP mcp/message 请求与通知参数。
type MCPMessageParams struct {
	ConnectionID string          `json:"connectionId"`
	Method       string          `json:"method"`
	Params       json.RawMessage `json:"params,omitempty"`
	Meta         map[string]any  `json:"_meta,omitempty"`
}

type registeredMCPServer struct {
	serverID  string
	name      string
	targetURL string
	headers   map[string]string
}

type activeMCPConn struct {
	connID          string
	serverID        string
	name            string
	targetURL       string
	headers         map[string]string
	ctx             context.Context
	cancel          context.CancelFunc
	initMu          sync.Mutex
	sessMu          sync.RWMutex
	sessionID       string
	protocolVersion string
}

func (c *activeMCPConn) sessionHeaders() (sessionID, protoVersion string) {
	c.sessMu.RLock()
	defer c.sessMu.RUnlock()
	return c.sessionID, c.protocolVersion
}

func (c *activeMCPConn) setSessionID(sid string) {
	c.sessMu.Lock()
	c.sessionID = sid
	c.sessMu.Unlock()
}

func (c *activeMCPConn) setProtocolVersion(ver string) {
	c.sessMu.Lock()
	c.protocolVersion = ver
	c.sessMu.Unlock()
}

func (c *activeMCPConn) isInitDone() bool {
	c.sessMu.RLock()
	defer c.sessMu.RUnlock()
	return c.protocolVersion != ""
}

// MCPBridgeRouter 维护 MCP-over-ACP 的 serverId 与 connectionId 状态表，
// 将对端发来的 mcp/connect、mcp/message、mcp/disconnect 转发至本机 Plume mcpbridge 回环端点，
// 并向 approval.go 提供结构性 IsVerifiedConnection 归属核验。
type MCPBridgeRouter struct {
	transport *http.Transport
	client    *http.Client

	serverSeq atomic.Uint64
	connSeq   atomic.Uint64
	innerSeq  atomic.Int64

	mu      sync.RWMutex
	closed  bool
	servers map[string]*registeredMCPServer
	conns   map[string]*activeMCPConn
}

// NewMCPBridgeRouter 构造禁代理、禁重定向、严格回环的 MCP-over-ACP 协议桥路由器。
func NewMCPBridgeRouter() *MCPBridgeRouter {
	tr := &http.Transport{
		Proxy:               nil,
		DialContext:         (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     30 * time.Second,
	}
	client := &http.Client{
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &MCPBridgeRouter{
		transport: tr,
		client:    client,
		servers:   make(map[string]*registeredMCPServer),
		conns:     make(map[string]*activeMCPConn),
	}
}

// RegisterServer 校验回环端点并分配当前连接内唯一的 serverId，供 session/new 等声明 McpServer::Acp。
func (r *MCPBridgeRouter) RegisterServer(srv pluginapi.EngineMCPServer) (string, error) {
	if r == nil {
		return "", errors.New("acpkit: nil MCPBridgeRouter")
	}
	name := strings.TrimSpace(srv.Name)
	if name == "" {
		return "", errors.New("acpkit: MCP server name must be non-empty")
	}
	validatedURL, err := validateLoopbackMCPEndpoint(srv.URL)
	if err != nil {
		return "", err
	}
	for k, v := range srv.Headers {
		if strings.ContainsAny(k, "\r\n\x00") || strings.ContainsAny(v, "\r\n\x00") {
			return "", fmt.Errorf("acpkit: invalid MCP header %q", k)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return "", errors.New("acpkit: MCPBridgeRouter is closed")
	}
	sid := fmt.Sprintf("plume-mcp-%d", r.serverSeq.Add(1))
	r.servers[sid] = &registeredMCPServer{serverID: sid, name: name, targetURL: validatedURL.String(), headers: maps.Clone(srv.Headers)}
	return sid, nil
}

// UnregisterServer 注销指定 serverId 并断开该服务下所有活跃 connectionId。
func (r *MCPBridgeRouter) UnregisterServer(serverID string) {
	if r == nil || serverID == "" {
		return
	}
	var removed []*activeMCPConn
	r.mu.Lock()
	delete(r.servers, serverID)
	for cid, conn := range r.conns {
		if conn.serverID == serverID {
			delete(r.conns, cid)
			removed = append(removed, conn)
		}
	}
	r.mu.Unlock()
	r.teardownConns(removed)
}

// UnregisterServers 批量注销一组 serverId 及其活跃连接。
func (r *MCPBridgeRouter) UnregisterServers(serverIDs []string) {
	for _, id := range serverIDs {
		r.UnregisterServer(id)
	}
}

// HandleConnect 处理对端发起的 mcp/connect 请求，校验 16 连接上限后为已注册 serverId 分配唯一 connectionId。
func (r *MCPBridgeRouter) HandleConnect(_ context.Context, params MCPConnectParams) (MCPConnectResult, error) {
	sid := strings.TrimSpace(params.ServerID)
	if sid == "" {
		return MCPConnectResult{}, &RPCError{Code: JSONRPCInvalidParams, Message: "mcp/connect requires serverId"}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return MCPConnectResult{}, &RPCError{Code: JSONRPCInternalError, Message: "MCP bridge router is closed"}
	}
	srv := r.servers[sid]
	if srv == nil {
		return MCPConnectResult{}, &RPCError{Code: JSONRPCInvalidParams, Message: fmt.Sprintf("unknown MCP serverId %q", sid)}
	}
	if len(r.conns) >= maxMCPBridgeConnections {
		return MCPConnectResult{}, &RPCError{Code: JSONRPCInternalError, Message: fmt.Sprintf("MCP bridge connection limit reached (max %d)", maxMCPBridgeConnections)}
	}
	connCtx, connCancel := context.WithCancel(context.Background())
	cid := fmt.Sprintf("plume-mcp-conn-%d", r.connSeq.Add(1))
	r.conns[cid] = &activeMCPConn{
		connID: cid, serverID: srv.serverID, name: srv.name,
		targetURL: srv.targetURL, headers: srv.headers, ctx: connCtx, cancel: connCancel,
	}
	return MCPConnectResult{ConnectionID: cid}, nil
}

// HandleMessageRequest 处理带外层 JSON-RPC id 的 mcp/message 请求，
// 对首包 initialize 加单飞门控并缓存 Mcp-Protocol-Version，将内层 result 直接返回或映射错误为 *RPCError。
func (r *MCPBridgeRouter) HandleMessageRequest(ctx context.Context, params MCPMessageParams) (json.RawMessage, error) {
	conn, method, resp, cleanup, err := r.sendMCPCall(ctx, params, true)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, mcpRouterMaxResponseSize+1))
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if conn.ctx.Err() != nil {
			return nil, conn.ctx.Err()
		}
		return nil, &RPCError{Code: JSONRPCInternalError, Message: "failed to read MCP bridge response"}
	}
	if len(body) > mcpRouterMaxResponseSize {
		return nil, &RPCError{Code: JSONRPCInternalError, Message: "MCP bridge response exceeded size limit"}
	}
	if !isMCPJSONMediaType(resp.Header.Get("Content-Type")) {
		return nil, &RPCError{Code: JSONRPCInternalError, Message: fmt.Sprintf("MCP bridge returned unsupported HTTP %d non-JSON response", resp.StatusCode)}
	}
	var envelope struct {
		Result json.RawMessage `json:"result"`
		Error  *RPCError       `json:"error"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(body), &envelope); err != nil {
		return nil, &RPCError{Code: JSONRPCInternalError, Message: fmt.Sprintf("MCP bridge returned invalid JSON (HTTP %d)", resp.StatusCode)}
	}
	if envelope.Error != nil {
		return nil, envelope.Error
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &RPCError{Code: JSONRPCInternalError, Message: fmt.Sprintf("MCP bridge returned HTTP %d", resp.StatusCode)}
	}
	if method == "initialize" {
		if pv := extractMCPProtocolVersion(envelope.Result); pv != "" {
			conn.setProtocolVersion(pv)
		}
	}
	if len(bytes.TrimSpace(envelope.Result)) == 0 {
		return json.RawMessage(`{}`), nil
	}
	return envelope.Result, nil
}

// HandleMessageNotification 处理不带外层 id 的 mcp/message 单向通知，转发至本机 mcpbridge（期望 HTTP 202/204）。
func (r *MCPBridgeRouter) HandleMessageNotification(ctx context.Context, params MCPMessageParams) error {
	_, _, resp, cleanup, err := r.sendMCPCall(ctx, params, false)
	if err != nil {
		return err
	}
	defer cleanup()
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		return fmt.Errorf("acpkit: MCP bridge rejected notification with HTTP %d", resp.StatusCode)
	}
	return nil
}

// HandleDisconnect 处理对端发起的 mcp/disconnect 请求，取消在途调用并向回环端点补发 5s 有界 HTTP DELETE 释放会话。
func (r *MCPBridgeRouter) HandleDisconnect(_ context.Context, params MCPDisconnectParams) (MCPDisconnectResult, error) {
	cid := strings.TrimSpace(params.ConnectionID)
	if cid == "" {
		return MCPDisconnectResult{}, &RPCError{Code: JSONRPCInvalidParams, Message: "mcp/disconnect requires connectionId"}
	}
	r.mu.Lock()
	conn := r.conns[cid]
	delete(r.conns, cid)
	r.mu.Unlock()
	if conn == nil {
		return MCPDisconnectResult{}, &RPCError{Code: JSONRPCInvalidParams, Message: fmt.Sprintf("unknown MCP connectionId %q", cid)}
	}
	conn.cancel()
	r.deleteLoopbackSession(conn)
	return MCPDisconnectResult{}, nil
}

// IsVerifiedConnection 返回指定 connectionId 是否为本路由器自持且当前仍活跃的 MCP-over-ACP 连接，
// 供审批桥向宿主提供结构性归属证明（严禁凭自由服务名免审）。
func (r *MCPBridgeRouter) IsVerifiedConnection(connectionID string) bool {
	_, ok := r.ConnectionServerName(connectionID)
	return ok
}

// ConnectionServerName 返回已验证活跃连接对应的 MCP 服务名（仅作展示/诊断用途）。
func (r *MCPBridgeRouter) ConnectionServerName(connectionID string) (string, bool) {
	cid := strings.TrimSpace(connectionID)
	if r == nil || cid == "" {
		return "", false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.closed {
		return "", false
	}
	if conn, ok := r.conns[cid]; ok {
		return conn.name, true
	}
	return "", false
}

// ActiveConnectionCount 返回当前活跃的 MCP-over-ACP 连接数。
func (r *MCPBridgeRouter) ActiveConnectionCount() int {
	if r == nil {
		return 0
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.conns)
}

// Close 关闭路由器、取消全部活跃连接、向回环端点补发有界 HTTP DELETE 并释放空闲回环连接。
func (r *MCPBridgeRouter) Close() {
	if r == nil {
		return
	}
	var removed []*activeMCPConn
	r.mu.Lock()
	r.closed = true
	for _, conn := range r.conns {
		removed = append(removed, conn)
	}
	clear(r.conns)
	clear(r.servers)
	r.mu.Unlock()
	r.teardownConns(removed)
	if r.transport != nil {
		r.transport.CloseIdleConnections()
	}
}

func (r *MCPBridgeRouter) teardownConns(conns []*activeMCPConn) {
	for _, conn := range conns {
		conn.cancel()
	}
	var wg sync.WaitGroup
	for _, c := range conns {
		if sid, _ := c.sessionHeaders(); sid == "" {
			continue
		}
		conn := c
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.deleteLoopbackSession(conn)
		}()
	}
	wg.Wait()
}

func (r *MCPBridgeRouter) sendMCPCall(ctx context.Context, params MCPMessageParams, withID bool) (*activeMCPConn, string, *http.Response, func(), error) {
	conn, method, err := r.prepareMessageCall(params)
	if err != nil {
		return nil, "", nil, nil, err
	}
	reqCtx, stop := deriveConnContext(ctx, conn.ctx)
	var unlockInit func()
	if withID && method == "initialize" {
		conn.initMu.Lock()
		unlockInit = conn.initMu.Unlock
	} else if !conn.isInitDone() {
		// 首包 initialize 尚在途时阻塞等待其拿回 Mcp-Session-Id 与 Mcp-Protocol-Version。
		conn.initMu.Lock()
		conn.initMu.Unlock()
	}
	cleanup := func() {
		if unlockInit != nil {
			unlockInit()
		}
		stop()
	}
	if err := reqCtx.Err(); err != nil {
		cleanup()
		return nil, "", nil, nil, err
	}
	id := int64(0)
	if withID {
		id = r.innerSeq.Add(1)
	}
	payload, err := marshalInnerMCPFrame(id, withID, method, params.Params)
	if err != nil {
		cleanup()
		return nil, "", nil, nil, &RPCError{Code: JSONRPCInvalidParams, Message: "failed to encode inner MCP request"}
	}
	resp, err := r.postLoopback(reqCtx, conn, payload)
	if err != nil {
		cleanup()
		if reqCtx.Err() != nil {
			return nil, "", nil, nil, reqCtx.Err()
		}
		return nil, "", nil, nil, &RPCError{Code: JSONRPCInternalError, Message: "MCP bridge HTTP transport error: " + err.Error()}
	}
	return conn, method, resp, cleanup, nil
}

func (r *MCPBridgeRouter) prepareMessageCall(params MCPMessageParams) (*activeMCPConn, string, error) {
	cid := strings.TrimSpace(params.ConnectionID)
	if cid == "" {
		return nil, "", &RPCError{Code: JSONRPCInvalidParams, Message: "mcp/message requires connectionId"}
	}
	method := strings.TrimSpace(params.Method)
	if method == "" {
		return nil, "", &RPCError{Code: JSONRPCInvalidParams, Message: "mcp/message requires method"}
	}
	r.mu.RLock()
	closed, conn := r.closed, r.conns[cid]
	r.mu.RUnlock()
	if closed {
		return nil, "", &RPCError{Code: JSONRPCInternalError, Message: "MCP bridge router is closed"}
	}
	if conn == nil {
		return nil, "", &RPCError{Code: JSONRPCInvalidParams, Message: fmt.Sprintf("unknown MCP connectionId %q", cid)}
	}
	return conn, method, nil
}

func marshalInnerMCPFrame(id int64, includeID bool, method string, params json.RawMessage) ([]byte, error) {
	inner := map[string]any{"jsonrpc": "2.0", "method": method}
	if includeID {
		inner["id"] = id
	}
	if trimmed := bytes.TrimSpace(params); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		inner["params"] = params
	}
	return json.Marshal(inner)
}

func (r *MCPBridgeRouter) newLoopbackRequest(ctx context.Context, httpMethod string, conn *activeMCPConn, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, httpMethod, conn.targetURL, body)
	if err != nil {
		return nil, err
	}
	for k, v := range conn.headers {
		req.Header.Set(k, v)
	}
	sid, pv := conn.sessionHeaders()
	if sid != "" {
		req.Header.Set(mcpHeaderSessionID, sid)
	}
	if pv != "" {
		req.Header.Set(mcpHeaderProtocolVersion, pv)
	}
	return req, nil
}

func (r *MCPBridgeRouter) postLoopback(ctx context.Context, conn *activeMCPConn, payload []byte) (*http.Response, error) {
	req, err := r.newLoopbackRequest(ctx, http.MethodPost, conn, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := r.client.Do(req)
	if err == nil {
		if sid := strings.TrimSpace(resp.Header.Get(mcpHeaderSessionID)); sid != "" {
			conn.setSessionID(sid)
		}
	}
	return resp, err
}

func (r *MCPBridgeRouter) deleteLoopbackSession(conn *activeMCPConn) {
	if r == nil || conn == nil {
		return
	}
	if sid, _ := conn.sessionHeaders(); sid == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), mcpDeleteTimeout)
	defer cancel()
	req, err := r.newLoopbackRequest(ctx, http.MethodDelete, conn, nil)
	if err != nil {
		return
	}
	// 断连 DELETE 属 best-effort 宿主会话资源回收，忽略 404 或传输已关闭错误。
	resp, err := r.client.Do(req)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
}

func extractMCPProtocolVersion(result json.RawMessage) string {
	if len(bytes.TrimSpace(result)) == 0 {
		return ""
	}
	var initRes struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if json.Unmarshal(result, &initRes) != nil {
		return ""
	}
	pv := strings.TrimSpace(initRes.ProtocolVersion)
	if pv == "" || strings.ContainsAny(pv, "\r\n\x00") {
		return ""
	}
	return pv
}

func deriveConnContext(reqCtx, connCtx context.Context) (context.Context, func()) {
	if reqCtx == nil {
		reqCtx = context.Background()
	}
	ctx, cancel := context.WithCancel(reqCtx)
	stopWatch := context.AfterFunc(connCtx, cancel)
	return ctx, func() {
		stopWatch()
		cancel()
	}
}

func validateLoopbackMCPEndpoint(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, "\r\n\x00") {
		return nil, errors.New("acpkit: MCP bridge URL must be a valid loopback HTTP URL")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("acpkit: invalid MCP bridge URL: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "http") || u.User != nil || u.Fragment != "" {
		return nil, errors.New("acpkit: MCP bridge URL must be plain loopback http without userinfo or fragment")
	}
	host, portStr, err := net.SplitHostPort(u.Host)
	if err != nil || (host != "127.0.0.1" && host != "::1") {
		return nil, fmt.Errorf("acpkit: MCP bridge URL host %q must be literal 127.0.0.1 or ::1 with port", u.Host)
	}
	if port, perr := strconv.Atoi(portStr); perr != nil || port < 1 || port > 65535 {
		return nil, fmt.Errorf("acpkit: MCP bridge URL has invalid port %q", portStr)
	}
	if u.Path == "" || !strings.HasPrefix(u.Path, "/") {
		return nil, errors.New("acpkit: MCP bridge URL requires path starting with '/'")
	}
	return u, nil
}

func isMCPJSONMediaType(header string) bool {
	mt, _, err := mime.ParseMediaType(strings.TrimSpace(header))
	if err != nil {
		return false
	}
	low := strings.ToLower(strings.TrimSpace(mt))
	return low == "application/json" || strings.HasSuffix(low, "+json")
}

// CollectMCPServerKeys 返回排序去重后的 MCP 服务器标识列表（仅 name\x00url，绝不含任何请求头或认证令牌）。
func CollectMCPServerKeys(servers []pluginapi.EngineMCPServer) []string {
	if len(servers) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(servers))
	entries := make([]string, 0, len(servers))
	for _, s := range servers {
		name, u := strings.TrimSpace(s.Name), strings.TrimSpace(s.URL)
		if name == "" || u == "" {
			continue
		}
		key := name + "\x00" + u
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		entries = append(entries, key)
	}
	if len(entries) == 0 {
		return nil
	}
	sort.Strings(entries)
	return entries
}

// ComputeMCPFingerprint 仅对排序后的 name + url 取 SHA-256 前 8 字节摘要，绝不持久化任何请求头或令牌。
func ComputeMCPFingerprint(servers []pluginapi.EngineMCPServer) string {
	entries := CollectMCPServerKeys(servers)
	if len(entries) == 0 {
		return ""
	}
	sum := sha256.Sum256([]byte(strings.Join(entries, "\n")))
	return hex.EncodeToString(sum[:8])
}

// CanReuseMCPServers 判定既有持久化会话是否可复用当前 MCP 配置：
// 仅当先前绑定的 MCP 被移除或改 URL 时拒绝复用，纯新增 MCP 允许继续复用上下文。
func CanReuseMCPServers(prevKeys []string, prevFP string, curKeys []string, curFP string) bool {
	if len(prevKeys) > 0 {
		curSet := make(map[string]struct{}, len(curKeys))
		for _, k := range curKeys {
			curSet[k] = struct{}{}
		}
		for _, prev := range prevKeys {
			if _, ok := curSet[prev]; !ok {
				return false
			}
		}
		return true
	}
	return prevFP == "" || prevFP == curFP
}
