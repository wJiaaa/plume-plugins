// mcp_stdio_bridge_test.go 覆盖 RunMCPStdioBridge 的回环地址强校验、禁重定向/禁代理、
// JSON/HTTP 202/Mcp-Session-Id 转发、拒绝原样输出 SSE 行以及 EOF/取消/写失败中止在途请求。
package enginekit

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestValidateMCPBridgeURLStrictLoopbackOnly(t *testing.T) {
	valid := []string{
		"http://127.0.0.1:43210/mcp/route-1",
		"http://[::1]:43210/mcp/route-2",
	}
	for _, raw := range valid {
		if _, err := validateMCPBridgeURL(raw); err != nil {
			t.Errorf("expected valid loopback URL %q, got err: %v", raw, err)
		}
	}

	invalid := []string{
		"",
		"https://127.0.0.1:43210/mcp/r",
		"http://localhost:43210/mcp/r",
		"http://0.0.0.0:43210/mcp/r",
		"http://127.0.0.2:43210/mcp/r",
		"http://169.254.169.254:80/latest/meta-data",
		"http://example.com:8080/mcp/r",
		"http://127.0.0.1/mcp/r",
		"http://127.0.0.1:0/mcp/r",
		"http://127.0.0.1:99999/mcp/r",
		"http://user:pass@127.0.0.1:8080/mcp/r",
		"http://127.0.0.1:8080",
		"http://127.0.0.1:8080/mcp/r#frag",
	}
	for _, raw := range invalid {
		if _, err := validateMCPBridgeURL(raw); err == nil {
			t.Errorf("expected invalid URL %q to be rejected", raw)
		}
	}
}

func TestRunMCPStdioBridgeJSON202SessionAndNoProxyNoRedirect(t *testing.T) {
	var redirectTargetHit atomic.Int32
	redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirectTargetHit.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":99,"result":{"hijacked":true}}`)
	}))
	defer redirectTarget.Close()

	var mu sync.Mutex
	var seenSessions []string
	var seenAuths []string
	notified := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenAuths = append(seenAuths, r.Header.Get("Authorization"))
		seenSessions = append(seenSessions, r.Header.Get("Mcp-Session-Id"))
		mu.Unlock()

		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		w.Header().Set("Mcp-Session-Id", "sess-route-42")
		switch req.Method {
		case "initialize":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, "{\n  \"jsonrpc\": \"2.0\",\n  \"id\": 1,\n  \"result\": {\"ok\": true}\n}\n")
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
			notified <- struct{}{}
		case "sse_attempt":
			// 模拟错误返回 SSE，桥接器严禁原样写到 stdout。
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{}}\n\n")
		case "redirect_attempt":
			http.Redirect(w, r, redirectTarget.URL, http.StatusTemporaryRedirect)
		case "ping":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":4,"result":{}}`)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	// 设置不可达代理，验证桥接器显式忽略 HTTP_PROXY 仅直连回环。
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("ALL_PROXY", "http://127.0.0.1:1")
	t.Setenv(EnvMCPBridgeURL, srv.URL+"/mcp/route-42")
	t.Setenv(EnvMCPBridgeToken, "secret-token-123")

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- RunMCPStdioBridge(context.Background(), inR, outW)
		_ = outW.Close()
	}()

	reader := bufio.NewReader(outR)
	readLine := func() string {
		t.Helper()
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read stdout line: %v", err)
		}
		return strings.TrimSpace(line)
	}

	// 1. initialize -> 单行压缩 JSON 响应，记录 Mcp-Session-Id。
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":1,"method":"initialize"}`+"\n")
	line1 := readLine()
	if line1 != `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}` {
		t.Fatalf("initialize response = %q", line1)
	}

	// 2. notifications/initialized -> HTTP 202，不产生 stdout 行，且携带 Mcp-Session-Id。
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n")
	// 通知没有响应行可等，而关闭 stdin 会取消在途请求，所以要先确认它已送达。
	select {
	case <-notified:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for notifications/initialized to reach server")
	}
	// 3. sse_attempt -> 不得把 event:/data: 写到 stdout，而应返回标准 JSON-RPC 错误。
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":2,"method":"sse_attempt"}`+"\n")
	line2 := readLine()
	if strings.Contains(line2, "event:") || strings.Contains(line2, "data:") {
		t.Fatalf("SSE payload leaked to stdout: %q", line2)
	}
	var errResp2 struct {
		ID    int `json:"id"`
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(line2), &errResp2); err != nil || errResp2.ID != 2 || errResp2.Error == nil {
		t.Fatalf("expected synthetic JSON-RPC error for SSE response, got %q", line2)
	}

	// 4. redirect_attempt -> 禁止跟随 307 重定向。
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":3,"method":"redirect_attempt"}`+"\n")
	line3 := readLine()
	if redirectTargetHit.Load() != 0 {
		t.Fatalf("bridge followed HTTP redirect (%d hits)", redirectTargetHit.Load())
	}
	if !strings.Contains(line3, "HTTP 307") {
		t.Fatalf("expected HTTP 307 error response, got %q", line3)
	}

	// 5. ping -> 正常转发且携带之前捕获的 Mcp-Session-Id。
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":4,"method":"ping"}`+"\n")
	line4 := readLine()
	if line4 != `{"jsonrpc":"2.0","id":4,"result":{}}` {
		t.Fatalf("ping response = %q", line4)
	}

	_ = inW.Close()
	if err := <-doneCh; err != nil {
		t.Fatalf("RunMCPStdioBridge exit err: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seenAuths) < 5 {
		t.Fatalf("expected 5 HTTP requests, got %d", len(seenAuths))
	}
	for i, auth := range seenAuths {
		if auth != "Bearer secret-token-123" {
			t.Fatalf("request %d auth = %q, want Bearer token", i, auth)
		}
	}
	// initialize 之后的请求必须携带服务端下发的 Mcp-Session-Id。
	hasSessionPropagated := false
	for _, sid := range seenSessions[1:] {
		if sid == "sess-route-42" {
			hasSessionPropagated = true
			break
		}
	}
	if !hasSessionPropagated {
		t.Fatalf("expected Mcp-Session-Id propagated, got %v", seenSessions)
	}
}

func TestRunMCPStdioBridgeIPv6Loopback(t *testing.T) {
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"v6":true}}`)
	}))
	srv.Listener = ln
	srv.Start()
	defer srv.Close()

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- runMCPStdioBridgeWithConfig(context.Background(), mcpStdioBridgeConfig{
			URL: srv.URL + "/mcp/v6",
		}, inR, outW)
		_ = outW.Close()
	}()

	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n")
	line, err := bufio.NewReader(outR).ReadString('\n')
	if err != nil {
		t.Fatalf("read ipv6 response: %v", err)
	}
	if strings.TrimSpace(line) != `{"jsonrpc":"2.0","id":1,"result":{"v6":true}}` {
		t.Fatalf("ipv6 response = %q", line)
	}
	_ = inW.Close()
	if err := <-doneCh; err != nil {
		t.Fatalf("ipv6 bridge err: %v", err)
	}
}

func TestRunMCPStdioBridgeEOFAbortsInFlightRequests(t *testing.T) {
	reqStarted := make(chan struct{}, 1)
	reqAborted := make(chan struct{}, 1)
	testDone := make(chan struct{})
	defer close(testDone)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 先排空请求体，使 net/http 启动后台读循环以即时感知客户端断开（r.Context().Done()）。
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case reqStarted <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
			select {
			case reqAborted <- struct{}{}:
			default:
			}
		case <-testDone:
		}
	}))
	defer srv.Close()

	inR, inW := io.Pipe()
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- runMCPStdioBridgeWithConfig(context.Background(), mcpStdioBridgeConfig{
			URL: srv.URL + "/mcp/slow",
		}, inR, io.Discard)
	}()

	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":1,"method":"tools/call"}`+"\n")
	select {
	case <-reqStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for HTTP request to reach server")
	}

	// 关闭 stdin（EOF）应立即取消在途 HTTP 请求并干净退出。
	_ = inW.Close()
	select {
	case <-reqAborted:
	case <-time.After(2 * time.Second):
		t.Fatal("expected in-flight HTTP request aborted on stdin EOF")
	}
	select {
	case err := <-doneCh:
		if err != nil {
			t.Fatalf("expected clean nil exit on EOF, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("bridge did not exit promptly after EOF")
	}
}

type failingWriter struct {
	err error
}

func (f failingWriter) Write(_ []byte) (int, error) { return 0, f.err }

func TestRunMCPStdioBridgeCancelAndWriteErrorAbortInFlight(t *testing.T) {
	// 1. 验证 context 取消立即中止在途 HTTP 请求并退出。
	reqStarted := make(chan struct{}, 1)
	reqAborted := make(chan struct{}, 1)
	testDone := make(chan struct{})
	defer close(testDone)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = io.Copy(io.Discard, r.Body)
		if body.Method == "fast" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":2,"result":{}}`)
			return
		}
		select {
		case reqStarted <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
			select {
			case reqAborted <- struct{}{}:
			default:
			}
		case <-testDone:
		}
	}))
	defer srv.Close()

	inR, inW := io.Pipe()
	defer inW.Close()
	ctx, cancel := context.WithCancel(context.Background())
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- runMCPStdioBridgeWithConfig(ctx, mcpStdioBridgeConfig{
			URL: srv.URL + "/mcp/cancel",
		}, inR, io.Discard)
	}()

	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":1,"method":"slow"}`+"\n")
	<-reqStarted
	cancel()
	select {
	case <-reqAborted:
	case <-time.After(2 * time.Second):
		t.Fatal("expected in-flight request aborted on context cancel")
	}
	if err := <-doneCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// 2. 验证 stdout 写入失败时立即取消其他在途请求并返回写错误。
	inR2, inW2 := io.Pipe()
	defer inW2.Close()
	writeFail := errors.New("broken stdout pipe")
	doneCh2 := make(chan error, 1)
	go func() {
		doneCh2 <- runMCPStdioBridgeWithConfig(context.Background(), mcpStdioBridgeConfig{
			URL: srv.URL + "/mcp/werr",
		}, inR2, failingWriter{err: writeFail})
	}()
	_, _ = io.WriteString(inW2, `{"jsonrpc":"2.0","id":1,"method":"slow"}`+"\n")
	<-reqStarted
	_, _ = io.WriteString(inW2, `{"jsonrpc":"2.0","id":2,"method":"fast"}`+"\n")
	select {
	case <-reqAborted:
	case <-time.After(2 * time.Second):
		t.Fatal("expected slow in-flight request aborted after stdout write error")
	}
	if err := <-doneCh2; !errors.Is(err, writeFail) {
		t.Fatalf("expected write error %v, got %v", writeFail, err)
	}
}
