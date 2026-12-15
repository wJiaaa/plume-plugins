// rpc_test.go 覆盖原生管道 NDJSON JSON-RPC 2.0 传输：Stderr 4 KiB UTF-8 脱敏、
// 超长行按 2048 字节前缀分级防误杀（通知/杂输出/入站请求 -32600/已知响应 ID/未知响应 ID 断连）与有序关联取消。
package acpkit

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func jsonID(id int64) string { return strconv.FormatInt(id, 10) }

func TestSanitizeStderrExcerptRedactionAnd4KiBUTF8Boundary(t *testing.T) {
	t.Setenv("HOME", "/home/alice-test")

	raw := strings.Join([]string{
		"Config at /home/alice-test/.config/acp/token.json",
		"Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.secretpayload",
		"Authorization: Basic dXNlcjpwYXNz",
		"Proxy Basic dGVzdDoxMjM0==",
		"Basic error message must stay readable",
		"x-api-key: my-super-secret-api-key",
		"openai=sk-proj-1234567890abcdef",
		"github=ghp_1234567890abcdef",
		"slack=xoxb-123456789-abcdefghij",
		"url=https://pair.example.test/pair#topsecretfragment",
		"oauth=https://accounts.google.com/o/oauth2/v2/auth?client_id=abc&code=secretcode",
	}, "\n")

	got := SanitizeStderrExcerpt(raw)
	for _, leaked := range []string{
		"/home/alice-test",
		"eyJhbGciOiJIUzI1NiJ9",
		"dXNlcjpwYXNz",
		"dGVzdDoxMjM0==",
		"my-super-secret-api-key",
		"sk-proj-1234567890abcdef",
		"ghp_1234567890abcdef",
		"xoxb-123456789-abcdefghij",
		"topsecretfragment",
		"client_id=abc",
		"secretcode",
	} {
		if strings.Contains(got, leaked) {
			t.Fatalf("SanitizeStderrExcerpt leaked secret %q in:\n%s", leaked, got)
		}
	}
	for _, want := range []string{
		"~/.config/acp/token.json",
		"Bearer [REDACTED]",
		"Authorization: Basic [REDACTED]",
		"Proxy Basic [REDACTED]",
		"Basic error message must stay readable",
		"x-api-key: [REDACTED]",
		"/pair#[REDACTED]",
		"accounts.google.com/o/oauth2/v2/auth?[REDACTED]",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("SanitizeStderrExcerpt missing expected %q in:\n%s", want, got)
		}
	}

	// 超过 4 KiB 的多字节 UTF-8 诊断尾部必须按合法 UTF-8 符界截断且上限 <= 4096 字节。
	big := "Bearer topsecret-before-cut " + strings.Repeat("诊断", 1000) + "-END"
	excerpt := SanitizeStderrExcerpt(big)
	if len(excerpt) > maxExitStderrBytes {
		t.Fatalf("excerpt len = %d, want <= %d", len(excerpt), maxExitStderrBytes)
	}
	if !utf8.ValidString(excerpt) {
		t.Fatal("excerpt is not valid UTF-8")
	}
	if !strings.HasSuffix(excerpt, "-END") || strings.Contains(excerpt, "topsecret-before-cut") {
		t.Fatalf("unexpected excerpt tail: len=%d", len(excerpt))
	}

	// 进程退出 CloseInfo 须携带脱敏后的 4 KiB 尾部。
	proc := newPipeTestProcess()
	closeCh := make(chan CloseInfo, 1)
	client, err := NewRPCClient(RPCClientOptions{
		Process: proc,
		OnClose: func(info CloseInfo) { closeCh <- info },
	})
	if err != nil {
		t.Fatalf("NewRPCClient: %v", err)
	}
	defer client.Dispose("done", nil)
	_, _ = io.WriteString(proc.stderrW, "path=/home/alice-test/x Authorization: Bearer tok123456 "+strings.Repeat("E", 2500))
	_ = proc.Kill()

	select {
	case info := <-closeCh:
		msg := info.Err.Error()
		if strings.Contains(msg, "/home/alice-test") || strings.Contains(msg, "tok123456") {
			t.Fatalf("CloseInfo leaked raw stderr secret: %s", msg)
		}
		if len(msg) < 2000 {
			t.Fatalf("expected >512B (up to 4 KiB) stderr preserved in CloseInfo, got len=%d", len(msg))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for CloseInfo")
	}
}

func TestRPCOversizedNDJSONLineClassification(t *testing.T) {
	if MaxNDJSONLineBytes != 32*1024*1024 {
		t.Fatalf("MaxNDJSONLineBytes = %d, want 32 MiB", MaxNDJSONLineBytes)
	}

	proc := newPipeTestProcess()
	defer proc.Kill()

	type oversizedTC struct {
		sessionID  string
		toolCallID string
	}
	oversizedTCCh := make(chan oversizedTC, 4)
	protoErrCh := make(chan error, 16)
	inboundErrRespCh := make(chan map[string]any, 4)

	client, err := NewRPCClient(RPCClientOptions{
		Process:      proc,
		MaxLineBytes: 512,
		OnProtocolError: func(err error, _ string) {
			protoErrCh <- err
		},
		OnOversizedToolCall: func(sessionID, toolCallID string) {
			oversizedTCCh <- oversizedTC{sessionID: sessionID, toolCallID: toolCallID}
		},
	})
	if err != nil {
		t.Fatalf("NewRPCClient: %v", err)
	}
	defer client.Dispose("done", nil)

	// 模拟远端进程：捕获客户端回写的 -32600 响应，并响应 ping/slow 请求。
	go func() {
		sc := bufio.NewScanner(proc.stdinR)
		for sc.Scan() {
			var frame map[string]any
			if json.Unmarshal(sc.Bytes(), &frame) != nil {
				continue
			}
			if _, hasErr := frame["error"]; hasErr {
				inboundErrRespCh <- frame
				continue
			}
			method, _ := frame["method"].(string)
			idFloat, _ := frame["id"].(float64)
			id := int64(idFloat)
			switch method {
			case "ping":
				_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(id)+`,"result":{"ok":true}}`+"\n")
			case "big_resp":
				_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(id)+`,"result":{"blob":"`+strings.Repeat("R", 800)+`"}}`+"\n")
			case "unknown_id_resp":
				_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","result":{"blob":"`+strings.Repeat("U", 2400)+`"},"id":`+jsonID(id)+`}`+"\n")
			}
		}
	}()

	// 1. 超长非 JSON 杂输出（分片写入）：丢弃记诊断、不杀进程。
	_, _ = io.WriteString(proc.stdoutW, "WARN: "+strings.Repeat("J", 400))
	_, _ = io.WriteString(proc.stdoutW, strings.Repeat("K", 400)+"\n")
	select {
	case <-protoErrCh:
	case <-time.After(time.Second):
		t.Fatal("expected OnProtocolError for oversized non-JSON line")
	}

	// 2. 超长通知（内含嵌套 id、sessionId、toolCallId）：不误判为入站请求，回调标记 toolCallId unreadable，连接存活。
	notif := `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-9","update":{"id":"nested-id","sessionUpdate":"tool_call_update","toolCallId":"tc-over-1","rawOutput":"` + strings.Repeat("N", 900) + `"}}}` + "\n"
	_, _ = io.WriteString(proc.stdoutW, notif)
	select {
	case got := <-oversizedTCCh:
		if got.sessionID != "sess-9" || got.toolCallID != "tc-over-1" {
			t.Fatalf("unexpected oversized toolCall callback: %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("expected OnOversizedToolCall callback")
	}

	// 3. 超长入站反向请求：回写 -32600（JSONRPCInvalidRequest），不杀进程。
	inReq := `{"jsonrpc":"2.0","id":"req-big-7","method":"session/request_permission","params":{"huge":"` + strings.Repeat("Q", 800) + `"}}` + "\n"
	_, _ = io.WriteString(proc.stdoutW, inReq)
	select {
	case resp := <-inboundErrRespCh:
		if resp["id"] != "req-big-7" {
			t.Fatalf("unexpected error response id: %+v", resp)
		}
		errObj, _ := resp["error"].(map[string]any)
		if int(errObj["code"].(float64)) != JSONRPCInvalidRequest {
			t.Fatalf("expected -32600 error code, got %+v", resp)
		}
	case <-time.After(time.Second):
		t.Fatal("expected -32600 response for oversized inbound request")
	}

	// 4. 已知 id 的超长响应：仅精准失败该 pendingRPC，连接仍保持存活且后续 ping 成功。
	if _, err := client.Request(context.Background(), "big_resp", map[string]any{}, 2*time.Second); err == nil {
		t.Fatal("expected oversized known-id response to fail pending RPC")
	} else {
		var rpcErr *RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != JSONRPCInternalError {
			t.Fatalf("expected RPCError(JSONRPCInternalError), got %v", err)
		}
	}
	if _, err := client.Request(context.Background(), "ping", map[string]any{}, 2*time.Second); err != nil {
		t.Fatalf("expected connection alive after known-id oversized response, got %v", err)
	}
	if proc.killed.Load() != 0 {
		t.Fatal("process must not be killed for droppable/classified oversized frames")
	}

	// 5. 未知 id 的超长响应（id 位于 2048 字节前缀之外）：触发主动断连以防 pending 永挂。
	if _, err := client.Request(context.Background(), "unknown_id_resp", map[string]any{}, 2*time.Second); err == nil {
		t.Fatal("expected unknown-id oversized response to close transport and fail request")
	}
	select {
	case <-client.Closed():
	case <-time.After(time.Second):
		t.Fatal("expected client closed on unknown-id oversized response")
	}
}

func TestRPCOrderedCorrelatedCancellationNativePipes(t *testing.T) {
	proc := newPipeTestProcess()
	defer proc.Kill()

	startedCh := make(chan struct{}, 1)
	cancelledCh := make(chan struct{}, 1)
	cancelSent := make(chan int64, 1)

	client, err := NewRPCClient(RPCClientOptions{
		Process: proc,
		OnRequest: func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
			startedCh <- struct{}{}
			<-ctx.Done()
			cancelledCh <- struct{}{}
			return nil, ctx.Err()
		},
	})
	if err != nil {
		t.Fatalf("NewRPCClient: %v", err)
	}
	defer client.Dispose("done", nil)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		sc := bufio.NewScanner(proc.stdinR)
		for sc.Scan() {
			var msg struct {
				Method string `json:"method"`
				Params struct {
					RequestID int64 `json:"requestId"`
				} `json:"params"`
			}
			if json.Unmarshal(sc.Bytes(), &msg) == nil && msg.Method == "$/cancel_request" {
				cancelSent <- msg.Params.RequestID
			}
		}
	}()

	// 同块投递入站请求与 $/cancel_request。
	sameChunk := `{"jsonrpc":"2.0","id":"req-99","method":"slow/op","params":{}}` + "\n" +
		`{"jsonrpc":"2.0","method":"$/cancel_request","params":{"requestId":"req-99"}}` + "\n"
	_, _ = io.WriteString(proc.stdoutW, sameChunk)

	select {
	case <-startedCh:
	case <-time.After(time.Second):
		t.Fatal("inbound handler never started")
	}
	select {
	case <-cancelledCh:
	case <-time.After(time.Second):
		t.Fatal("correlated $/cancel_request in same chunk failed to cancel inbound ctx")
	}

	// 出站请求取消后发送 $/cancel_request。
	reqCtx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	_, err = client.Request(reqCtx, "long/call", map[string]any{}, 5*time.Second)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	select {
	case rid := <-cancelSent:
		if rid <= 0 {
			t.Fatalf("expected positive requestId, got %d", rid)
		}
	case <-time.After(time.Second):
		t.Fatal("expected outbound $/cancel_request")
	}

	_ = proc.Kill()
	wg.Wait()
}
