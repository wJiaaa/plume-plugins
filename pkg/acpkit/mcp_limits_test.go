// mcp_limits_test.go 承接 MCPBridgeRouter 16 连接上限、首包 initialize 单飞门控、
// Mcp-Protocol-Version 缓存透传与断连 HTTP DELETE 回归测试，保持单文件 ≤ 650 行。
package acpkit

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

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
