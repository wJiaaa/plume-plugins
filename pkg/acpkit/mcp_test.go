// mcp_test.go 覆盖三档 MCP 传输策略（HTTP -> ACP -> Stdio v1/v2）、MCPBridgeRouter 双向协议转发、
// 回环/禁代理/禁重定向/拒 SSE、连接取消与 IsVerifiedConnection，以及原生管道 RPCClient 传输钩子与关联取消。
package acpkit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func TestBuildMCPServerConfigsThreeTierPriorityAndWireShapes(t *testing.T) {
	srv := pluginapi.EngineMCPServer{
		Name:    "plume",
		URL:     "http://127.0.0.1:41234/mcp/route-1",
		Headers: map[string]string{"Authorization": "Bearer tok-1", "X-Custom": "val"},
	}

	// Tier 1: Direct HTTP 优先于 ACP 与 Stdio。
	resHTTP, err := BuildMCPServerConfigs(MCPBuildOptions{
		WireVersion:    2,
		SupportsHTTP:   true,
		SupportsACP:    true,
		SupportsStdio:  true,
		Servers:        []pluginapi.EngineMCPServer{srv},
		SelfExecutable: "/opt/plume/acp-plugin",
	})
	if err != nil || resHTTP.Tier != MCPTierHTTP || len(resHTTP.WireServers) != 1 {
		t.Fatalf("Tier 1 HTTP failed: res=%+v err=%v", resHTTP, err)
	}
	rawHTTP, _ := json.Marshal(resHTTP.WireServers[0])
	var mapHTTP map[string]any
	_ = json.Unmarshal(rawHTTP, &mapHTTP)
	if mapHTTP["type"] != "http" || mapHTTP["name"] != "plume" || mapHTTP["url"] != srv.URL {
		t.Fatalf("unexpected HTTP wire shape: %s", string(rawHTTP))
	}
	hdrs, _ := mapHTTP["headers"].([]any)
	if len(hdrs) != 2 {
		t.Fatalf("expected 2 sorted headers, got %s", string(rawHTTP))
	}

	// Tier 2: MCP-over-ACP（无 HTTP 能力时选中，并向 Router 注册唯一 serverId）。
	router := NewMCPBridgeRouter()
	defer router.Close()
	resACP, err := BuildMCPServerConfigs(MCPBuildOptions{
		WireVersion:    2,
		SupportsHTTP:   false,
		SupportsACP:    true,
		SupportsStdio:  true,
		Servers:        []pluginapi.EngineMCPServer{srv},
		SelfExecutable: "/opt/plume/acp-plugin",
		Router:         router,
	})
	if err != nil || resACP.Tier != MCPTierACP || len(resACP.WireServers) != 1 || len(resACP.ServerIDs) != 1 {
		t.Fatalf("Tier 2 ACP failed: res=%+v err=%v", resACP, err)
	}
	rawACP, _ := json.Marshal(resACP.WireServers[0])
	var mapACP map[string]any
	_ = json.Unmarshal(rawACP, &mapACP)
	if mapACP["type"] != "acp" || mapACP["name"] != "plume" || mapACP["serverId"] != resACP.ServerIDs[0] {
		t.Fatalf("unexpected ACP wire shape: %s", string(rawACP))
	}

	// Tier 3 (v1): 无 type 字段，args 与 env 必填。
	resStdioV1, err := BuildMCPServerConfigs(MCPBuildOptions{
		WireVersion:    1,
		SupportsHTTP:   false,
		SupportsACP:    false,
		SupportsStdio:  false, // v1 全部 Agent 必支持 stdio
		Servers:        []pluginapi.EngineMCPServer{srv},
		SelfExecutable: "/opt/plume/acp-plugin",
	})
	if err != nil || resStdioV1.Tier != MCPTierStdio || len(resStdioV1.WireServers) != 1 {
		t.Fatalf("Tier 3 v1 Stdio failed: res=%+v err=%v", resStdioV1, err)
	}
	rawV1, _ := json.Marshal(resStdioV1.WireServers[0])
	var mapV1 map[string]any
	_ = json.Unmarshal(rawV1, &mapV1)
	if _, hasType := mapV1["type"]; hasType {
		t.Fatalf("v1 stdio must NOT have type discriminator: %s", string(rawV1))
	}
	if mapV1["command"] != "/opt/plume/acp-plugin" {
		t.Fatalf("unexpected v1 stdio command: %s", string(rawV1))
	}
	if !strings.Contains(string(rawV1), enginekit.MCPStdioBridgeFlag) ||
		!strings.Contains(string(rawV1), enginekit.EnvMCPBridgeURL) ||
		!strings.Contains(string(rawV1), "tok-1") {
		t.Fatalf("v1 stdio missing flag/env: %s", string(rawV1))
	}

	// Tier 3 (v2): 未宣告 SupportsStdio 时严禁下发 stdio；宣告后带 type:"stdio"。
	resV2None, err := BuildMCPServerConfigs(MCPBuildOptions{
		WireVersion:    2,
		SupportsHTTP:   false,
		SupportsACP:    false,
		SupportsStdio:  false,
		Servers:        []pluginapi.EngineMCPServer{srv},
		SelfExecutable: "/opt/plume/acp-plugin",
	})
	if err != nil || resV2None.Tier != MCPTierNone || len(resV2None.WireServers) != 0 {
		t.Fatalf("v2 without stdio capability should return empty: res=%+v err=%v", resV2None, err)
	}
	resV2Stdio, err := BuildMCPServerConfigs(MCPBuildOptions{
		WireVersion:    2,
		SupportsHTTP:   false,
		SupportsACP:    false,
		SupportsStdio:  true,
		Servers:        []pluginapi.EngineMCPServer{srv},
		SelfExecutable: "/opt/plume/acp-plugin",
	})
	if err != nil || resV2Stdio.Tier != MCPTierStdio || len(resV2Stdio.WireServers) != 1 {
		t.Fatalf("v2 stdio failed: res=%+v err=%v", resV2Stdio, err)
	}
	rawV2, _ := json.Marshal(resV2Stdio.WireServers[0])
	var mapV2 map[string]any
	_ = json.Unmarshal(rawV2, &mapV2)
	if mapV2["type"] != "stdio" {
		t.Fatalf("v2 stdio must have type=stdio: %s", string(rawV2))
	}
}

func TestMCPBridgeRouterConnectMessageDisconnectAndSecurity(t *testing.T) {
	var redirectHits atomic.Int32
	redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirectHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"hijacked":true}}`)
	}))
	defer redirectTarget.Close()

	slowStarted := make(chan struct{}, 1)
	slowAborted := make(chan struct{}, 1)
	testDone := make(chan struct{})
	defer close(testDone)

	var mu sync.Mutex
	var seenSessions []string
	var seenNotif bool

	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seenSessions = append(seenSessions, r.Header.Get(mcpHeaderSessionID))
		mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer mcp-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(body, &req)
		w.Header().Set(mcpHeaderSessionID, "bridge-sess-9")
		if len(bytes.TrimSpace(req.ID)) == 0 {
			mu.Lock()
			seenNotif = true
			mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
			return
		}
		switch req.Method {
		case "initialize":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26"}}`)
		case "tools/fail":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"no active turn"}}`)
		case "tools/sse":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: message\ndata: {}\n\n")
		case "tools/redirect":
			http.Redirect(w, r, redirectTarget.URL, http.StatusTemporaryRedirect)
		case "tools/slow":
			select {
			case slowStarted <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
				select {
				case slowAborted <- struct{}{}:
				default:
				}
			case <-testDone:
			}
		}
	}))
	defer mcpSrv.Close()

	// 设置不可达代理验证 Router 显式禁代理。
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	router := NewMCPBridgeRouter()
	defer router.Close()

	// 非回环端点必须在注册阶段被拒绝。
	if _, err := router.RegisterServer(pluginapi.EngineMCPServer{Name: "evil", URL: "https://example.com/mcp"}); err == nil {
		t.Fatal("expected non-loopback MCP server registration rejected")
	}
	if _, err := router.RegisterServer(pluginapi.EngineMCPServer{Name: "localhost", URL: "http://localhost:8080/mcp"}); err == nil {
		t.Fatal("expected localhost hostname rejected (must be literal 127.0.0.1 or ::1)")
	}

	serverID, err := router.RegisterServer(pluginapi.EngineMCPServer{
		Name:    "plume",
		URL:     mcpSrv.URL + "/mcp/route-9",
		Headers: map[string]string{"Authorization": "Bearer mcp-secret"},
	})
	if err != nil {
		t.Fatalf("RegisterServer: %v", err)
	}

	// mcp/connect 分配 connectionId 并通过 IsVerifiedConnection 证明。
	connRes, err := router.HandleConnect(context.Background(), MCPConnectParams{ServerID: serverID})
	if err != nil || connRes.ConnectionID == "" {
		t.Fatalf("HandleConnect failed: res=%+v err=%v", connRes, err)
	}
	if !router.IsVerifiedConnection(connRes.ConnectionID) {
		t.Fatalf("expected connection %q verified", connRes.ConnectionID)
	}
	if router.IsVerifiedConnection("forged-conn-id") {
		t.Fatal("forged connectionId must not be verified")
	}

	// 1. initialize 请求返回内层 result 并记录 Mcp-Session-Id。
	initRes, err := router.HandleMessageRequest(context.Background(), MCPMessageParams{
		ConnectionID: connRes.ConnectionID,
		Method:       "initialize",
		Params:       json.RawMessage(`{"protocolVersion":"2025-03-26"}`),
	})
	if err != nil || !strings.Contains(string(initRes), `"2025-03-26"`) {
		t.Fatalf("initialize via MCP-over-ACP failed: res=%s err=%v", string(initRes), err)
	}

	// 2. notification 走 HTTP 202 并携带已捕获的 Mcp-Session-Id。
	if err := router.HandleMessageNotification(context.Background(), MCPMessageParams{
		ConnectionID: connRes.ConnectionID,
		Method:       "notifications/initialized",
	}); err != nil {
		t.Fatalf("HandleMessageNotification failed: %v", err)
	}

	// 3. 内层 JSON-RPC error 准确转换为 *RPCError。
	_, err = router.HandleMessageRequest(context.Background(), MCPMessageParams{
		ConnectionID: connRes.ConnectionID,
		Method:       "tools/fail",
	})
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != -32000 || rpcErr.Message != "no active turn" {
		t.Fatalf("expected inner RPCError(-32000), got %v", err)
	}

	// 4. 拒绝非 JSON (SSE) 与 307 重定向。
	if _, err := router.HandleMessageRequest(context.Background(), MCPMessageParams{
		ConnectionID: connRes.ConnectionID,
		Method:       "tools/sse",
	}); err == nil {
		t.Fatal("expected SSE response rejected")
	}
	if _, err := router.HandleMessageRequest(context.Background(), MCPMessageParams{
		ConnectionID: connRes.ConnectionID,
		Method:       "tools/redirect",
	}); err == nil || redirectHits.Load() != 0 {
		t.Fatalf("expected redirect blocked (err=%v, hits=%d)", err, redirectHits.Load())
	}

	// 5. mcp/disconnect 立即取消该连接上在途请求并失效 IsVerifiedConnection。
	slowErrCh := make(chan error, 1)
	go func() {
		_, serr := router.HandleMessageRequest(context.Background(), MCPMessageParams{
			ConnectionID: connRes.ConnectionID,
			Method:       "tools/slow",
		})
		slowErrCh <- serr
	}()
	select {
	case <-slowStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for slow MCP call")
	}
	if _, err := router.HandleDisconnect(context.Background(), MCPDisconnectParams{ConnectionID: connRes.ConnectionID}); err != nil {
		t.Fatalf("HandleDisconnect failed: %v", err)
	}
	if router.IsVerifiedConnection(connRes.ConnectionID) {
		t.Fatal("disconnected connection must no longer be verified")
	}
	select {
	case <-slowAborted:
	case <-time.After(2 * time.Second):
		t.Fatal("expected in-flight MCP call aborted on mcp/disconnect")
	}
	if err := <-slowErrCh; err == nil {
		t.Fatal("expected error from aborted slow MCP call")
	}

	mu.Lock()
	defer mu.Unlock()
	if !seenNotif {
		t.Fatal("expected notification delivered without inner id")
	}
	propagated := false
	for _, s := range seenSessions[1:] {
		if s == "bridge-sess-9" {
			propagated = true
			break
		}
	}
	if !propagated {
		t.Fatalf("expected Mcp-Session-Id propagated, got %v", seenSessions)
	}
}

type pipeTestProcess struct {
	pid     int
	stdinR  *io.PipeReader
	stdinW  *io.PipeWriter
	stdoutR *io.PipeReader
	stdoutW *io.PipeWriter
	stderrR *io.PipeReader
	stderrW *io.PipeWriter
	killed  atomic.Int32
	doneCh  chan struct{}
	once    sync.Once
}

func newPipeTestProcess() *pipeTestProcess {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	return &pipeTestProcess{
		pid:     4242,
		stdinR:  inR,
		stdinW:  inW,
		stdoutR: outR,
		stdoutW: outW,
		stderrR: errR,
		stderrW: errW,
		doneCh:  make(chan struct{}),
	}
}

func (p *pipeTestProcess) Stdin() io.WriteCloser         { return p.stdinW }
func (p *pipeTestProcess) Stdout() io.ReadCloser         { return p.stdoutR }
func (p *pipeTestProcess) Stderr() io.ReadCloser         { return p.stderrR }
func (p *pipeTestProcess) PID() int                      { return p.pid }
func (p *pipeTestProcess) ResolvedCWD() string           { return "/tmp" }
func (p *pipeTestProcess) TempDir() string               { return "" }
func (p *pipeTestProcess) Wait() error                   { <-p.doneCh; return nil }
func (p *pipeTestProcess) CloseStdin() error             { return p.stdinW.Close() }
func (p *pipeTestProcess) Terminate(time.Duration) error { return p.Kill() }
func (p *pipeTestProcess) Kill() error {
	p.killed.Add(1)
	p.once.Do(func() {
		_ = p.stdinW.Close()
		_ = p.stdinR.Close()
		_ = p.stdoutW.Close()
		_ = p.stderrW.Close()
		close(p.doneCh)
	})
	return nil
}

func TestRPCClientNativePipesHooksAndCorrelatedCancel(t *testing.T) {
	proc := newPipeTestProcess()
	defer proc.Kill()

	var frameMu sync.Mutex
	var wireDirs []string
	var stderrChunks []string
	startedCh := make(chan struct{}, 1)
	cancelledCh := make(chan struct{}, 1)

	client, err := NewRPCClient(RPCClientOptions{
		Process:      proc,
		MaxLineBytes: 1024,
		OnWireFrame: func(dir string, _ []byte) {
			frameMu.Lock()
			wireDirs = append(wireDirs, dir)
			frameMu.Unlock()
		},
		OnStderrChunk: func(raw []byte) {
			frameMu.Lock()
			stderrChunks = append(stderrChunks, string(raw))
			frameMu.Unlock()
		},
		OnRequest: func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
			if method == "slow/op" {
				startedCh <- struct{}{}
				<-ctx.Done()
				cancelledCh <- struct{}{}
				return nil, ctx.Err()
			}
			return map[string]any{"ok": true}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewRPCClient: %v", err)
	}
	defer client.Dispose("done", nil)

	// 模拟远端 Agent 读循环：收到 ping 请求后回传结果。
	go func() {
		sc := bufio.NewScanner(proc.stdinR)
		for sc.Scan() {
			var req struct {
				ID     int64  `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(sc.Bytes(), &req) == nil && req.Method == "ping" {
				_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(req.ID)+`,"result":{"pong":true}}`+"\n")
			}
		}
	}()

	// 1. 常规请求 + WireFrame 顺序校验（out 先于 in）。
	res, err := client.Request(context.Background(), "ping", map[string]any{}, 2*time.Second)
	if err != nil || !strings.Contains(string(res), `"pong":true`) {
		t.Fatalf("ping failed: res=%s err=%v", string(res), err)
	}

	// 2. stderr 原始块钩子 + 8 KiB 尾缓冲。
	_, _ = io.WriteString(proc.stderrW, "diag-stderr")
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && !strings.Contains(client.StderrTail(), "diag-stderr") {
		time.Sleep(5 * time.Millisecond)
	}
	if !strings.Contains(client.StderrTail(), "diag-stderr") {
		t.Fatalf("expected stderr tail captured, got %q", client.StderrTail())
	}

	// 3. 同块入站请求 + $/cancel_request 同步登记有序取消。
	_, _ = io.WriteString(proc.stdoutW,
		`{"jsonrpc":"2.0","id":"in-1","method":"slow/op","params":{}}`+"\n"+
			`{"jsonrpc":"2.0","method":"$/cancel_request","params":{"requestId":"in-1"}}`+"\n",
	)
	select {
	case <-startedCh:
	case <-time.After(time.Second):
		t.Fatal("inbound request never started")
	}
	select {
	case <-cancelledCh:
	case <-time.After(time.Second):
		t.Fatal("inbound request was not cancelled by same-chunk $/cancel_request")
	}

	// 4. 出站超限帧拦截（不写出）。
	if _, err := client.Request(context.Background(), "big", map[string]any{"x": strings.Repeat("A", 2048)}, time.Second); err == nil {
		t.Fatal("expected oversized outbound frame rejected")
	}

	// 5. 入站超限非 JSON 杂输出仅丢弃并记诊断，不误杀共享子进程。
	_, _ = proc.stdoutW.Write(append(bytes.Repeat([]byte("x"), 2048), '\n'))
	res2, err := client.Request(context.Background(), "ping", map[string]any{}, 2*time.Second)
	if err != nil || !strings.Contains(string(res2), `"pong":true`) {
		t.Fatalf("expected transport alive after oversized non-JSON junk, res=%s err=%v", string(res2), err)
	}
	if proc.killed.Load() != 0 {
		t.Fatal("oversized non-JSON line must not kill shared process")
	}

	// 6. 无法解析 id 的超限响应触发主动关流（防止未知在途调用永挂）。
	_, _ = proc.stdoutW.Write([]byte(`{"jsonrpc":"2.0","result":{"blob":"` + strings.Repeat("Z", 2048) + `"}}` + "\n"))
	select {
	case <-client.Closed():
	case <-time.After(time.Second):
		t.Fatal("expected client closed on oversized response with unidentifiable id")
	}

	frameMu.Lock()
	defer frameMu.Unlock()
	if len(wireDirs) < 2 || wireDirs[0] != "out" || wireDirs[1] != "in" {
		t.Fatalf("unexpected wireDirs order: %v", wireDirs)
	}
	if len(stderrChunks) == 0 {
		t.Fatal("expected OnStderrChunk called")
	}
}

func TestMCPBridgeRouterConnectionLimit16(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	router := NewMCPBridgeRouter()
	defer router.Close()

	sid, err := router.RegisterServer(pluginapi.EngineMCPServer{Name: "plume", URL: srv.URL + "/mcp"})
	if err != nil {
		t.Fatalf("RegisterServer: %v", err)
	}

	var connIDs []string
	for i := 0; i < maxMCPBridgeConnections; i++ {
		res, err := router.HandleConnect(context.Background(), MCPConnectParams{ServerID: sid})
		if err != nil {
			t.Fatalf("connect %d failed: %v", i+1, err)
		}
		connIDs = append(connIDs, res.ConnectionID)
	}

	// 第 17 个连接必须被拒绝。
	if _, err := router.HandleConnect(context.Background(), MCPConnectParams{ServerID: sid}); err == nil {
		t.Fatal("expected 17th MCP bridge connection rejected")
	} else {
		var rpcErr *RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != JSONRPCInternalError {
			t.Fatalf("expected RPCError(JSONRPCInternalError), got %v", err)
		}
	}

	// 断开 1 条后应允许重新建立连接。
	if _, err := router.HandleDisconnect(context.Background(), MCPDisconnectParams{ConnectionID: connIDs[0]}); err != nil {
		t.Fatalf("HandleDisconnect: %v", err)
	}
	if _, err := router.HandleConnect(context.Background(), MCPConnectParams{ServerID: sid}); err != nil {
		t.Fatalf("expected reconnect after disconnect to succeed, got %v", err)
	}
}

func TestMCPBridgeRouterInitSingleflightProtocolVersionAndDelete(t *testing.T) {
	initEntered := make(chan struct{}, 1)
	releaseInit := make(chan struct{})

	type observedReq struct {
		httpMethod string
		rpcMethod  string
		sessionID  string
		protoVer   string
	}
	var mu sync.Mutex
	var reqs []observedReq

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method == http.MethodDelete {
			mu.Lock()
			reqs = append(reqs, observedReq{
				httpMethod: r.Method,
				sessionID:  r.Header.Get(mcpHeaderSessionID),
				protoVer:   r.Header.Get(mcpHeaderProtocolVersion),
			})
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var frame struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(body, &frame)
		mu.Lock()
		reqs = append(reqs, observedReq{
			httpMethod: r.Method,
			rpcMethod:  frame.Method,
			sessionID:  r.Header.Get(mcpHeaderSessionID),
			protoVer:   r.Header.Get(mcpHeaderProtocolVersion),
		})
		mu.Unlock()
		switch frame.Method {
		case "initialize":
			select {
			case initEntered <- struct{}{}:
			default:
			}
			<-releaseInit
			w.Header().Set(mcpHeaderSessionID, "sess-singleflight")
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18"}}`)
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":2,"result":{"tools":[]}}`)
		}
	}))
	defer srv.Close()

	router := NewMCPBridgeRouter()
	sid, err := router.RegisterServer(pluginapi.EngineMCPServer{Name: "plume", URL: srv.URL + "/mcp"})
	if err != nil {
		t.Fatalf("RegisterServer: %v", err)
	}
	c1, err := router.HandleConnect(context.Background(), MCPConnectParams{ServerID: sid})
	if err != nil {
		t.Fatalf("HandleConnect c1: %v", err)
	}

	// 启动首包 initialize，并在其阻塞期间并发发出 tools/list 与 notifications/initialized。
	initDone := make(chan error, 1)
	go func() {
		_, err := router.HandleMessageRequest(context.Background(), MCPMessageParams{
			ConnectionID: c1.ConnectionID,
			Method:       "initialize",
		})
		initDone <- err
	}()
	select {
	case <-initEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initialize request")
	}

	var concurrentWG sync.WaitGroup
	concurrentErrs := make(chan error, 2)
	concurrentWG.Add(2)
	go func() {
		defer concurrentWG.Done()
		_, err := router.HandleMessageRequest(context.Background(), MCPMessageParams{
			ConnectionID: c1.ConnectionID,
			Method:       "tools/list",
		})
		concurrentErrs <- err
	}()
	go func() {
		defer concurrentWG.Done()
		concurrentErrs <- router.HandleMessageNotification(context.Background(), MCPMessageParams{
			ConnectionID: c1.ConnectionID,
			Method:       "notifications/initialized",
		})
	}()

	// 给并发协程充分时间撞上 initMu 门控，验证 initialize 返回前无并发请求漏出。
	time.Sleep(40 * time.Millisecond)
	mu.Lock()
	inFlightCount := len(reqs)
	mu.Unlock()
	if inFlightCount != 1 {
		t.Fatalf("expected concurrent calls gated behind initialize, got %d requests", inFlightCount)
	}

	close(releaseInit)
	if err := <-initDone; err != nil {
		t.Fatalf("initialize failed: %v", err)
	}
	concurrentWG.Wait()
	close(concurrentErrs)
	for err := range concurrentErrs {
		if err != nil {
			t.Fatalf("concurrent call failed: %v", err)
		}
	}

	// HandleDisconnect 必须发送携带 Mcp-Session-Id 与 Mcp-Protocol-Version 的 HTTP DELETE。
	if _, err := router.HandleDisconnect(context.Background(), MCPDisconnectParams{ConnectionID: c1.ConnectionID}); err != nil {
		t.Fatalf("HandleDisconnect: %v", err)
	}

	// 再建一条连接完成 initialize 后由 router.Close() 触发 DELETE。
	c2, err := router.HandleConnect(context.Background(), MCPConnectParams{ServerID: sid})
	if err != nil {
		t.Fatalf("HandleConnect c2: %v", err)
	}
	if _, err := router.HandleMessageRequest(context.Background(), MCPMessageParams{
		ConnectionID: c2.ConnectionID,
		Method:       "initialize",
	}); err != nil {
		t.Fatalf("c2 initialize: %v", err)
	}
	router.Close()

	mu.Lock()
	defer mu.Unlock()
	deleteCount := 0
	for _, r := range reqs {
		switch {
		case r.httpMethod == http.MethodDelete:
			deleteCount++
			if r.sessionID != "sess-singleflight" || r.protoVer != "2025-06-18" {
				t.Fatalf("DELETE missing headers: %+v", r)
			}
		case r.rpcMethod == "tools/list" || r.rpcMethod == "notifications/initialized":
			if r.sessionID != "sess-singleflight" || r.protoVer != "2025-06-18" {
				t.Fatalf("post-init call %q missing headers: %+v", r.rpcMethod, r)
			}
		}
	}
	if deleteCount != 2 {
		t.Fatalf("expected 2 HTTP DELETE requests (disconnect + close), got %d (reqs=%+v)", deleteCount, reqs)
	}
}
