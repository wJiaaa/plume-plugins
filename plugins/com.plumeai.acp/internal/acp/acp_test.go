package acp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

type fakeDialect struct{}

func (fakeDialect) DetectProtocolVersion(initResult InitializeResult) int {
	if v, ok := initResult.ProtocolVersion.(float64); ok && int(v) >= 2 {
		return 2
	}
	return 1
}

func (fakeDialect) IsInteractionPermission(req PermissionRequest) bool {
	return req.ToolCall != nil && strings.HasPrefix(req.ToolCall.ToolCallID, "interaction_")
}

type fakeBridge struct {
	mu           sync.Mutex
	seq          int
	listeners    map[string]map[int]func(pluginapi.ProcessStdioEvent)
	onSpawn      func(req pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error)
	onWrite      func(procID string, data []byte) error
	killed       map[string]int
	killCh       chan string
	spawnedReqs  []pluginsdk.ProcessSpawnRequest
	writtenChunk [][]byte
}

func newFakeBridge() *fakeBridge {
	return &fakeBridge{
		listeners: make(map[string]map[int]func(pluginapi.ProcessStdioEvent)),
		killed:    make(map[string]int),
		killCh:    make(chan string, 32),
	}
}

func (b *fakeBridge) Resolve(_ context.Context, req pluginsdk.ProcessResolveRequest) (ResolveResult, error) {
	return ResolveResult{Found: true, Path: "/usr/local/bin/" + req.Binary, Fingerprint: "fp-1"}, nil
}

func (b *fakeBridge) Spawn(_ context.Context, req pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
	b.mu.Lock()
	b.spawnedReqs = append(b.spawnedReqs, req)
	fn := b.onSpawn
	b.seq++
	pid := fmt.Sprintf("proc-%d", b.seq)
	b.mu.Unlock()
	if fn != nil {
		return fn(req)
	}
	return pluginsdk.ProcessSpawnResult{ProcID: pid, PID: 1000 + b.seq, ResolvedCWD: "/tmp/empty"}, nil
}

func (b *fakeBridge) Write(_ context.Context, procID string, data []byte) (pluginsdk.ProcessWriteResult, error) {
	cp := append([]byte(nil), data...)
	b.mu.Lock()
	b.writtenChunk = append(b.writtenChunk, cp)
	fn := b.onWrite
	b.mu.Unlock()
	if fn != nil {
		if err := fn(procID, cp); err != nil {
			return pluginsdk.ProcessWriteResult{}, err
		}
	}
	return pluginsdk.ProcessWriteResult{BytesWritten: len(data)}, nil
}

func (b *fakeBridge) CloseStdin(_ context.Context, _ string) error { return nil }

func (b *fakeBridge) Kill(_ context.Context, procID string, _ bool) (pluginsdk.ProcessKillResult, error) {
	b.mu.Lock()
	b.killed[procID]++
	b.mu.Unlock()
	select {
	case b.killCh <- procID:
	default:
	}
	return pluginsdk.ProcessKillResult{OK: true, Exited: true}, nil
}

func (b *fakeBridge) OnEvent(procID string, fn func(pluginapi.ProcessStdioEvent)) func() {
	b.mu.Lock()
	b.seq++
	id := b.seq
	if b.listeners[procID] == nil {
		b.listeners[procID] = make(map[int]func(pluginapi.ProcessStdioEvent))
	}
	b.listeners[procID][id] = fn
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		delete(b.listeners[procID], id)
		b.mu.Unlock()
	}
}

func (b *fakeBridge) emitStdout(procID string, data []byte) {
	b.emit(pluginapi.ProcessStdioEvent{
		ProcID:     procID,
		Kind:       "stdout",
		DataBase64: base64.StdEncoding.EncodeToString(data),
	})
}

func (b *fakeBridge) emit(ev pluginapi.ProcessStdioEvent) {
	b.mu.Lock()
	subs := make([]func(pluginapi.ProcessStdioEvent), 0, len(b.listeners[ev.ProcID]))
	for _, fn := range b.listeners[ev.ProcID] {
		subs = append(subs, fn)
	}
	b.mu.Unlock()
	for _, fn := range subs {
		fn(ev)
	}
}

func TestRPCClientFramingChunkingAndInboundGate(t *testing.T) {
	br := newFakeBridge()
	var writeBuf bytes.Buffer
	var writeMu sync.Mutex
	var busyOnce atomic.Int32
	inboundRespCh := make(chan map[string]any, 4)

	br.onWrite = func(procID string, data []byte) error {
		if busyOnce.Add(1) == 1 {
			return &pluginapi.Error{Code: pluginapi.CodeBusy, Message: "busy", RetryAfterMs: 1}
		}
		writeMu.Lock()
		writeBuf.Write(data)
		for {
			idx := bytes.IndexByte(writeBuf.Bytes(), '\n')
			if idx < 0 {
				break
			}
			line := append([]byte(nil), writeBuf.Bytes()[:idx]...)
			writeBuf.Next(idx + 1)
			var msg map[string]any
			if json.Unmarshal(line, &msg) == nil {
				if msg["method"] == "initialize" {
					resp := fmt.Sprintf(`{"jsonrpc":"2.0","id":%v,"result":{"protocolVersion":1}}`+"\n", msg["id"])
					// 模拟多字节 UTF-8 被按任意字节边界切碎。
					go func() {
						raw := []byte(resp)
						br.emitStdout(procID, raw[:10])
						br.emitStdout(procID, raw[10:])
					}()
				} else if msg["method"] == "session/prompt" {
					resp := fmt.Sprintf(`{"jsonrpc":"2.0","id":%v,"result":{"stopReason":"end_turn"}}`+"\n", msg["id"])
					go br.emitStdout(procID, []byte(resp))
				} else if msg["method"] == nil && msg["id"] != nil {
					inboundRespCh <- msg
				}
			}
		}
		writeMu.Unlock()
		return nil
	}

	rpc, err := NewRPCClient(RPCClientOptions{Bridge: br, ProcID: "p1", MaxLineBytes: 256 * 1024})
	if err != nil {
		t.Fatalf("NewRPCClient: %v", err)
	}
	defer rpc.Dispose("test_done", nil)

	conn, err := NewConnection(rpc, fakeDialect{}, ConnectionHandlers{})
	if err != nil {
		t.Fatalf("NewConnection: %v", err)
	}
	if _, err := conn.Initialize(context.Background(), "test", "1.0", 2*time.Second); err != nil {
		t.Fatalf("Initialize failed: %v", err)
	}

	// 验证超过 180 KiB 的多模态帧自动分片写入且成功返回。
	bigPayload := strings.Repeat("A", pluginapi.MaxStdioChunkBytes+4096)
	res, err := conn.SessionPrompt(context.Background(), "s1", []ContentBlock{{Type: "text", Text: bigPayload}}, 2*time.Second)
	if err != nil || res.StopReason != "end_turn" {
		t.Fatalf("large prompt failed: res=%+v err=%v", res, err)
	}
	br.mu.Lock()
	maxChunk := 0
	for _, ch := range br.writtenChunk {
		if len(ch) > maxChunk {
			maxChunk = len(ch)
		}
	}
	br.mu.Unlock()
	if maxChunk > pluginapi.MaxStdioChunkBytes {
		t.Fatalf("chunk exceeded MaxStdioChunkBytes: %d", maxChunk)
	}

	// 验证未声明反向方法 fs/read_text_file 返回 -32601。
	br.emitStdout("p1", []byte(`{"jsonrpc":"2.0","id":"srv-1","method":"fs/read_text_file","params":{"path":"/etc/passwd"}}`+"\n"))
	select {
	case resp := <-inboundRespCh:
		errObj, _ := resp["error"].(map[string]any)
		if errObj == nil || int(errObj["code"].(float64)) != JSONRPCMethodNotFound {
			t.Fatalf("expected -32601 for fs/read_text_file, got %#v", resp)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for -32601 response")
	}

	// 验证超长单行触发强杀。
	br.emitStdout("p1", bytes.Repeat([]byte("x"), 256*1024+1024))
	select {
	case killedID := <-br.killCh:
		if killedID != "p1" {
			t.Fatalf("unexpected killed proc %s", killedID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected oversized line to kill process")
	}
}

func TestPolicySecurityBoundaries(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(ws, "escape")); err != nil {
		t.Fatal(err)
	}

	if !IsSensitivePath(filepath.Join(ws, ".env"), nil) {
		t.Fatal(".env must be sensitive")
	}
	if IsSensitivePath(filepath.Join(ws, ".env.example"), nil) {
		t.Fatal(".env.example must NOT be sensitive")
	}
	if !IsSensitivePath("/custom/vault/key.txt", []string{"/custom/vault"}) {
		t.Fatal("extraBlockedRoots must block target")
	}
	if IsPathWithinWorkspace(filepath.Join(ws, "escape", "secret.txt"), ws) {
		t.Fatal("symlink escape must fail workspace check")
	}
	if !IsPathWithinWorkspace(filepath.Join(ws, "src", "main.go"), ws) {
		t.Fatal("normal child path should be within workspace")
	}

	// ReadOnly 模式下即便是 security_warning 或 chooser，对 mutating/execute 仍硬拒绝。
	mutReq := PermissionRequest{
		ToolCall: &PermissionToolCall{
			Kind:      "edit",
			Locations: []ToolLocation{{Path: filepath.Join(ws, "a.go")}},
			Meta:      map[string]any{"agy.security.warning": "warn"},
		},
		Options: []PermissionOption{
			{OptionID: "opt-1", Kind: "allow_once"},
			{OptionID: "opt-2", Kind: "allow_once"},
		},
	}
	dec := EvaluatePermission(mutReq, PermissionEvalContext{
		Dialect:        fakeDialect{},
		WorkspaceCWD:   ws,
		PermissionMode: "auto",
		ReadOnly:       true,
	})
	if dec.Decision != "deny" {
		t.Fatalf("readOnly mutation must hard-deny, got %+v", dec)
	}

	// auto 模式下工作区内安全写入放行 allow_once；未知选项 fail-closed。
	safeEdit := PermissionRequest{
		ToolCall: &PermissionToolCall{
			Kind:      "edit",
			Locations: []ToolLocation{{Path: filepath.Join(ws, "a.go")}},
		},
		Options: []PermissionOption{{OptionID: "allow-1", Kind: "allow_once"}},
	}
	dec2 := EvaluatePermission(safeEdit, PermissionEvalContext{
		Dialect:        fakeDialect{},
		WorkspaceCWD:   ws,
		PermissionMode: "auto",
	})
	if dec2.Decision != "auto_approve" || dec2.OptionID != "allow-1" {
		t.Fatalf("expected auto_approve allow-1, got %+v", dec2)
	}
	if o := ValidateSelectedOption(safeEdit.Options, "forged"); o.Outcome != "cancelled" {
		t.Fatalf("forged option must fail-closed, got %+v", o)
	}

	// ResolveDesiredACPMode 仅在 readOnly && 支持 plan 时返回 plan。
	planSess := &SessionNewResult{Modes: &SessionModes{AvailableModes: []SessionMode{{ID: "default"}, {ID: "plan"}}}}
	if got := ResolveDesiredACPMode(planSess, true); got != "plan" {
		t.Fatalf("expected plan, got %s", got)
	}
	if got := ResolveDesiredACPMode(planSess, false); got != LockedACPMode {
		t.Fatalf("expected default when not readOnly, got %s", got)
	}
}

func TestSharedServerPoolSingleflightRoutingAndIdleRetire(t *testing.T) {
	br := newFakeBridge()
	var spawnCount atomic.Int32
	retiredCh := make(chan string, 4)

	br.onSpawn = func(req pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
		n := spawnCount.Add(1)
		return pluginsdk.ProcessSpawnResult{ProcID: fmt.Sprintf("pool-%d", n), PID: int(n), ResolvedCWD: "/tmp/iso"}, nil
	}
	br.onWrite = func(procID string, data []byte) error {
		for _, line := range bytes.Split(data, []byte("\n")) {
			if len(bytes.TrimSpace(line)) == 0 {
				continue
			}
			var msg map[string]any
			if json.Unmarshal(line, &msg) == nil && msg["method"] == "initialize" {
				resp := fmt.Sprintf(`{"jsonrpc":"2.0","id":%v,"result":{"protocolVersion":1}}`+"\n", msg["id"])
				go br.emitStdout(procID, []byte(resp))
			}
		}
		return nil
	}

	pool, err := NewSharedServerPool(PoolOptions{
		Bridge:      br,
		IdleTimeout: 30 * time.Millisecond,
		OnServerRetired: func(key, reason string) {
			retiredCh <- key + ":" + reason
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.DisposeAll()

	spec := LaunchSpec{
		Binary: "agy",
		Args:   []string{"acp", "--yolo", "--approval-mode", "auto_edit", "--disable-telemetry"},
	}

	// 并发 Acquire 同一个 profileKey 必须去重，仅启动 1 个进程。
	var wg sync.WaitGroup
	entries := make([]*SharedServerEntry, 2)
	for i := 0; i < 2; i++ {
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			e, err := pool.Acquire(context.Background(), AcquireOptions{
				ProfileKey: "k1",
				Dialect:    fakeDialect{},
				LaunchSpec: spec,
			})
			if err != nil {
				t.Errorf("Acquire %d failed: %v", idx, err)
				return
			}
			entries[idx] = e
		}()
	}
	wg.Wait()
	if spawnCount.Load() != 1 || entries[0] != entries[1] {
		t.Fatalf("expected singleflight reuse, spawns=%d", spawnCount.Load())
	}
	// 验证危险参数被剥离且 CWDMode 强制 isolated-empty。
	br.mu.Lock()
	req0 := br.spawnedReqs[0]
	br.mu.Unlock()
	if req0.CWDMode != "isolated-empty" {
		t.Fatalf("expected isolated-empty, got %q", req0.CWDMode)
	}
	for _, a := range req0.Args {
		if strings.Contains(a, "yolo") || strings.Contains(a, "auto_edit") {
			t.Fatalf("dangerous arg leaked: %v", req0.Args)
		}
	}

	// 验证会话精确隔离路由与注销后空闲自动回收。
	gotS1 := make(chan string, 1)
	unreg, err := pool.RegisterSession("k1", "sess-1", SessionHandlers{
		OnSessionUpdate: func(upd RawSessionUpdate) {
			gotS1 <- fmt.Sprint(upd["val"])
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	br.emitStdout("pool-1", []byte(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-1","update":{"val":"ok"}}}`+"\n"))
	select {
	case v := <-gotS1:
		if v != "ok" {
			t.Fatalf("unexpected routed val: %s", v)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for routed update")
	}
	unreg()

	select {
	case retired := <-retiredCh:
		if retired != "k1:idle_timeout" {
			t.Fatalf("unexpected retire event: %s", retired)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected idle_timeout retirement")
	}
}
