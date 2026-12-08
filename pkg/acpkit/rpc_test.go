// rpc_test.go 覆盖 NDJSON JSON-RPC 2.0 的 32 MiB 帧封顶、180 KiB 分片写入、有序关联取消与并发安全。
package acpkit

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

type mockACPBridge struct {
	mu           sync.Mutex
	nextProc     int
	lastSpawnReq pluginsdk.ProcessSpawnRequest
	spawnCount   int
	writes       map[string][][]byte
	lineBuf      map[string][]byte
	killed       map[string]int
	listeners    map[string][]func(pluginapi.ProcessStdioEvent)
	onLine       func(procID string, line []byte)
	writeHook    func(procID string, call int, data []byte) error
	writeCalls   int
}

func newMockACPBridge() *mockACPBridge {
	return &mockACPBridge{
		writes:    make(map[string][][]byte),
		lineBuf:   make(map[string][]byte),
		killed:    make(map[string]int),
		listeners: make(map[string][]func(pluginapi.ProcessStdioEvent)),
	}
}

func (m *mockACPBridge) Resolve(context.Context, pluginsdk.ProcessResolveRequest) (enginekit.ResolveResult, error) {
	return enginekit.ResolveResult{Found: true, Path: "/usr/bin/acp-fake"}, nil
}

func (m *mockACPBridge) Spawn(_ context.Context, req pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
	m.mu.Lock()
	m.nextProc++
	m.spawnCount++
	id := fmt.Sprintf("acp-%d", m.nextProc)
	m.lastSpawnReq = req
	m.mu.Unlock()
	return pluginsdk.ProcessSpawnResult{ProcID: id, PID: 2000 + m.nextProc, ResolvedCWD: "/tmp/empty"}, nil
}

func (m *mockACPBridge) Write(_ context.Context, procID string, data []byte) (pluginsdk.ProcessWriteResult, error) {
	m.mu.Lock()
	m.writeCalls++
	call := m.writeCalls
	hook := m.writeHook
	m.mu.Unlock()
	if hook != nil {
		if err := hook(procID, call, data); err != nil {
			return pluginsdk.ProcessWriteResult{}, err
		}
	}

	var lines [][]byte
	m.mu.Lock()
	m.writes[procID] = append(m.writes[procID], append([]byte(nil), data...))
	buf := append(m.lineBuf[procID], data...)
	for {
		idx := bytes.IndexByte(buf, '\n')
		if idx < 0 {
			break
		}
		lines = append(lines, append([]byte(nil), buf[:idx]...))
		buf = buf[idx+1:]
	}
	m.lineBuf[procID] = buf
	handler := m.onLine
	m.mu.Unlock()

	if handler != nil {
		for _, line := range lines {
			handler(procID, line)
		}
	}
	return pluginsdk.ProcessWriteResult{BytesWritten: len(data)}, nil
}

func (m *mockACPBridge) CloseStdin(context.Context, string) error { return nil }

func (m *mockACPBridge) Kill(_ context.Context, procID string, _ bool) (pluginsdk.ProcessKillResult, error) {
	m.mu.Lock()
	m.killed[procID]++
	m.mu.Unlock()
	return pluginsdk.ProcessKillResult{OK: true, Exited: true}, nil
}

func (m *mockACPBridge) OnEvent(procID string, fn func(pluginapi.ProcessStdioEvent)) func() {
	m.mu.Lock()
	m.listeners[procID] = append(m.listeners[procID], fn)
	m.mu.Unlock()
	return func() {}
}

func (m *mockACPBridge) setOnLine(fn func(procID string, line []byte)) {
	m.mu.Lock()
	m.onLine = fn
	m.mu.Unlock()
}

func (m *mockACPBridge) emitStdout(procID string, raw []byte) {
	m.mu.Lock()
	cbs := append([]func(pluginapi.ProcessStdioEvent){}, m.listeners[procID]...)
	m.mu.Unlock()
	ev := pluginapi.ProcessStdioEvent{
		ProcID:     procID,
		Kind:       "stdout",
		DataBase64: base64.StdEncoding.EncodeToString(raw),
	}
	for _, fn := range cbs {
		fn(ev)
	}
}

func waitCond(t *testing.T, timeout time.Duration, fn func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for: %s", msg)
}

func TestRPCNDJSONFrameLimitAnd180KiBChunking(t *testing.T) {
	if MaxNDJSONLineBytes != 32*1024*1024 {
		t.Fatalf("MaxNDJSONLineBytes = %d, want 32 MiB", MaxNDJSONLineBytes)
	}

	// 1. 180 KiB 自动分片写入：420 KiB 请求在底层拆成 >=3 片写入并完整拼装。
	bridge := newMockACPBridge()
	gotPayloadLen := 0
	bridge.onLine = func(procID string, line []byte) {
		var req struct {
			ID     int64          `json:"id"`
			Params map[string]any `json:"params"`
		}
		if json.Unmarshal(line, &req) == nil && req.ID > 0 {
			if s, ok := req.Params["blob"].(string); ok {
				gotPayloadLen = len(s)
			}
			resp := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"ok":true}}`+"\n", req.ID)
			go bridge.emitStdout(procID, []byte(resp))
		}
	}

	client, err := NewRPCClient(RPCClientOptions{Bridge: bridge, ProcID: "p-chunk"})
	if err != nil {
		t.Fatalf("NewRPCClient: %v", err)
	}
	defer client.Dispose("test_done", nil)

	bigBlob := strings.Repeat("Z", 420*1024)
	if _, err := client.Request(context.Background(), "echo", map[string]any{"blob": bigBlob}, 5*time.Second); err != nil {
		t.Fatalf("large chunked request failed: %v", err)
	}
	if gotPayloadLen != len(bigBlob) {
		t.Fatalf("server got blob len %d, want %d", gotPayloadLen, len(bigBlob))
	}
	bridge.mu.Lock()
	chunks := bridge.writes["p-chunk"]
	bridge.mu.Unlock()
	if len(chunks) < 3 {
		t.Fatalf("expected >=3 write chunks at 180 KiB, got %d", len(chunks))
	}
	for i, c := range chunks {
		if len(c) > pluginapi.MaxStdioChunkBytes {
			t.Fatalf("chunk %d exceeded 180 KiB: %d", i, len(c))
		}
	}

	// 2. 出站超限帧拦截（不写出）。
	limited, err := NewRPCClient(RPCClientOptions{Bridge: bridge, ProcID: "p-lim", MaxLineBytes: 128})
	if err != nil {
		t.Fatalf("NewRPCClient: %v", err)
	}
	defer limited.Dispose("test_done", nil)
	_, err = limited.Request(context.Background(), "big", map[string]any{"x": strings.Repeat("A", 200)}, time.Second)
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != JSONRPCInvalidParams {
		t.Fatalf("expected JSONRPCInvalidParams on oversized outbound frame, got %v", err)
	}

	// 3. 入站超限行触发关流并强杀子进程。
	closeCh := make(chan CloseInfo, 1)
	inClient, err := NewRPCClient(RPCClientOptions{
		Bridge:       bridge,
		ProcID:       "p-over",
		MaxLineBytes: 64,
		OnClose:      func(info CloseInfo) { closeCh <- info },
	})
	if err != nil {
		t.Fatalf("NewRPCClient: %v", err)
	}
	bridge.emitStdout("p-over", append(bytes.Repeat([]byte("x"), 80), '\n'))
	select {
	case info := <-closeCh:
		if info.Reason != "line_too_large" {
			t.Fatalf("expected line_too_large close reason, got %q", info.Reason)
		}
	case <-time.After(time.Second):
		t.Fatalf("expected close callback on oversized inbound line")
	}
	if !inClient.IsClosed() {
		t.Fatalf("expected client closed")
	}
	waitCond(t, time.Second, func() bool {
		bridge.mu.Lock()
		defer bridge.mu.Unlock()
		return bridge.killed["p-over"] > 0
	}, "oversized line should kill process")
}

func TestRPCOrderedCorrelatedCancellationSameChunk(t *testing.T) {
	bridge := newMockACPBridge()
	cancelledCh := make(chan struct{}, 1)
	startedCh := make(chan struct{}, 1)

	client, err := NewRPCClient(RPCClientOptions{
		Bridge: bridge,
		ProcID: "p-cancel",
		OnRequest: func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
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

	// 同一 stdout 块中紧邻投递入站请求与 $/cancel_request，同步登记保证必命中取消而不竞态丢失。
	sameChunk := []byte(
		`{"jsonrpc":"2.0","id":"req-99","method":"slow/op","params":{}}` + "\n" +
			`{"jsonrpc":"2.0","method":"$/cancel_request","params":{"requestId":"req-99"}}` + "\n",
	)
	bridge.emitStdout("p-cancel", sameChunk)

	select {
	case <-startedCh:
	case <-time.After(time.Second):
		t.Fatalf("inbound handler never started")
	}
	select {
	case <-cancelledCh:
	case <-time.After(time.Second):
		t.Fatalf("correlated $/cancel_request in same stdout chunk failed to cancel inbound ctx")
	}

	// 出站请求 ctx 取消后向对端发送有序 $/cancel_request。
	cancelSent := make(chan int64, 1)
	bridge.setOnLine(func(_ string, line []byte) {
		var msg struct {
			Method string `json:"method"`
			Params struct {
				RequestID int64 `json:"requestId"`
			} `json:"params"`
		}
		if json.Unmarshal(line, &msg) == nil && msg.Method == "$/cancel_request" {
			cancelSent <- msg.Params.RequestID
		}
	})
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
			t.Fatalf("expected positive requestId in $/cancel_request, got %d", rid)
		}
	case <-time.After(time.Second):
		t.Fatalf("expected outbound $/cancel_request notification")
	}
}
