package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

func TestSessionResumeAndLoadBackfillMissingSessionID(t *testing.T) {
	br := newFakeBridge()
	br.onWrite = func(procID string, data []byte) error {
		for _, line := range bytes.Split(data, []byte{'\n'}) {
			line = bytes.TrimSpace(line)
			if len(line) == 0 {
				continue
			}
			var msg map[string]any
			if json.Unmarshal(line, &msg) != nil {
				continue
			}
			switch msg["method"] {
			case "session/resume", "session/load":
				// 按 ACP 规范响应省略 sessionId 字段。
				resp := fmt.Sprintf(`{"jsonrpc":"2.0","id":%v,"result":{"modes":{"currentModeId":"default"}}}`+"\n", msg["id"])
				go br.emitStdout(procID, []byte(resp))
			}
		}
		return nil
	}
	rpc, err := NewRPCClient(RPCClientOptions{Bridge: br, ProcID: "p-resume"})
	if err != nil {
		t.Fatal(err)
	}
	defer rpc.Dispose("done", nil)
	conn, err := NewConnection(rpc, fakeDialect{}, ConnectionHandlers{})
	if err != nil {
		t.Fatal(err)
	}

	res, err := conn.SessionResume(context.Background(), SessionResumeParams{SessionID: "nat-123", CWD: "/repo"}, 2*time.Second)
	if err != nil || res.SessionID != "nat-123" {
		t.Fatalf("SessionResume must backfill SessionID, got res=%+v err=%v", res, err)
	}
	res2, err := conn.SessionLoad(context.Background(), SessionResumeParams{SessionID: "nat-456", CWD: "/repo"}, 2*time.Second)
	if err != nil || res2.SessionID != "nat-456" {
		t.Fatalf("SessionLoad must backfill SessionID, got res=%+v err=%v", res2, err)
	}
}

func TestPolicyPathsSecurityBypassesAndDanglingSymlink(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	outsideSub := filepath.Join(outside, "sub")
	if err := os.MkdirAll(outsideSub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("top-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 1. 软链指向工作区外子目录：link/../secret.txt 在 OS 展开后落在 /outside/secret.txt，禁止词法先折叠逃逸。
	if err := os.Symlink(outsideSub, filepath.Join(ws, "link")); err != nil {
		t.Fatal(err)
	}
	if IsPathWithinWorkspace(ws+"/link/../secret.txt", ws) {
		t.Fatal("symlink + .. traversal escaped workspace but was allowed")
	}
	if IsPathWithinWorkspace("link/../secret.txt", ws) {
		t.Fatal("relative symlink + .. traversal escaped workspace but was allowed")
	}

	// 2. 悬空软链必须 fail-closed 拒绝（即使指向工作区内或外尚未创建的路径）。
	if err := os.Symlink(filepath.Join(outside, "future.txt"), filepath.Join(ws, "dangling_out")); err != nil {
		t.Fatal(err)
	}
	if IsPathWithinWorkspace(filepath.Join(ws, "dangling_out"), ws) {
		t.Fatal("dangling symlink pointing outside must be rejected")
	}
	if IsPathWithinWorkspace("dangling_out/nested", ws) {
		t.Fatal("path through dangling symlink must be rejected")
	}

	// 3. URL scheme 与 POSIX 相对反斜杠路径必须拒绝。
	for _, bad := range []string{
		"file:///etc/passwd",
		"file://" + filepath.Join(ws, "ok.txt"),
		"http://example.com/a",
		`..\secret.txt`,
		`sub\file.txt`,
	} {
		if IsPathWithinWorkspace(bad, ws) {
			t.Fatalf("expected %q to be rejected by IsPathWithinWorkspace", bad)
		}
	}

	// 4. file:// URI 不能绕过 IsSensitivePath 与 extraBlockedRoots。
	if !IsSensitivePath("file:///etc/passwd", []string{"/etc"}) {
		t.Fatal("file:///etc/passwd must be blocked by extraBlockedRoots /etc")
	}
	if !IsSensitivePath("file:///repo/.env", nil) {
		t.Fatal("file:///repo/.env must be detected as sensitive")
	}

	// 5. 合法工作区内文件仍正常放行。
	if !IsPathWithinWorkspace("src/main.go", ws) {
		t.Fatal("normal relative path inside workspace must be allowed")
	}

	// 6. PermissionToolCall.Content 中的路径与 old_path/new_path 必须纳入评估。
	dec := EvaluatePermission(PermissionRequest{
		ToolCall: &PermissionToolCall{
			ToolCallID: "tc-diff-escape",
			Kind:       "edit",
			Content: []any{
				map[string]any{"type": "diff", "path": "/etc/hosts"},
			},
		},
		Options: []PermissionOption{{OptionID: "allow_once", Name: "Allow", Kind: "allow_once"}},
	}, PermissionEvalContext{
		Dialect:        fakeDialect{},
		WorkspaceCWD:   ws,
		PermissionMode: "auto",
	})
	if dec.Decision != "ask" || dec.Reason != "path_outside_workspace" {
		t.Fatalf("expected content[].path outside workspace to force ask, got %+v", dec)
	}
}

func TestRPCClientLineBufNoRaceAndCancelRequestAndPartialWrite(t *testing.T) {
	// 1. 并发 consumeStdout 与 Dispose 零数据竞争。
	br := newFakeBridge()
	rpc, err := NewRPCClient(RPCClientOptions{Bridge: br, ProcID: "p-race"})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			br.emitStdout("p-race", []byte(`{"jsonrpc":"2.0","method":"session/update","params":{}}`+"\n"))
		}
	}()
	go func() {
		defer wg.Done()
		time.Sleep(time.Millisecond)
		rpc.Dispose("race_close", nil)
	}()
	wg.Wait()

	// 2. 出站 $/cancel_request 使用 requestId，入站 $/cancel_request 取消对应入站处理器 ctx。
	br2 := newFakeBridge()
	cancelSent := make(chan map[string]any, 2)
	br2.onWrite = func(_ string, data []byte) error {
		for _, line := range bytes.Split(data, []byte{'\n'}) {
			var msg map[string]any
			if json.Unmarshal(bytes.TrimSpace(line), &msg) == nil && msg["method"] == "$/cancel_request" {
				cancelSent <- msg
			}
		}
		return nil
	}
	inboundCanceled := make(chan struct{}, 1)
	rpc2, err := NewRPCClient(RPCClientOptions{
		Bridge: br2,
		ProcID: "p-cancel",
		OnRequest: func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
			<-ctx.Done()
			inboundCanceled <- struct{}{}
			return nil, ctx.Err()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer rpc2.Dispose("done", nil)

	reqCtx, reqCancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(15 * time.Millisecond)
		reqCancel()
	}()
	_, _ = rpc2.Request(reqCtx, "session/prompt", map[string]any{"sessionId": "s1"}, 5*time.Second)
	select {
	case msg := <-cancelSent:
		params, _ := msg["params"].(map[string]any)
		if params["requestId"] == nil {
			t.Fatalf("expected $/cancel_request to use requestId, got %#v", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for outbound $/cancel_request")
	}

	br2.emitStdout("p-cancel", []byte(`{"jsonrpc":"2.0","id":"in-7","method":"session/request_permission","params":{}}`+"\n"))
	time.Sleep(15 * time.Millisecond)
	br2.emitStdout("p-cancel", []byte(`{"jsonrpc":"2.0","method":"$/cancel_request","params":{"requestId":"in-7"}}`+"\n"))
	select {
	case <-inboundCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("expected inbound $/cancel_request to cancel in-flight request ctx")
	}

	// 3. 分片半帧写入失败立即关闭连接；超长出站帧拒绝写入。
	br3 := newFakeBridge()
	var writeCalls atomic.Int32
	br3.onWrite = func(_ string, _ []byte) error {
		if writeCalls.Add(1) == 2 {
			return errors.New("broken pipe mid-frame")
		}
		return nil
	}
	rpc3, err := NewRPCClient(RPCClientOptions{Bridge: br3, ProcID: "p-partial", MaxLineBytes: 512 * 1024})
	if err != nil {
		t.Fatal(err)
	}
	if err := rpc3.Notify(context.Background(), "too/big", map[string]any{"x": strings.Repeat("A", 600*1024)}); err == nil {
		t.Fatal("expected outbound frame exceeding maxLineBytes to fail")
	}
	err = rpc3.Notify(context.Background(), "big/chunked", map[string]any{"x": strings.Repeat("B", pluginapi.MaxStdioChunkBytes+4096)})
	if err == nil || !rpc3.IsClosed() {
		t.Fatalf("expected mid-frame write failure to close transport, err=%v closed=%v", err, rpc3.IsClosed())
	}
}

func TestElicitationAliasesAndPoolSingleflightCallerCancelIsolation(t *testing.T) {
	// 1. session/elicitation 与 _session/elicitation 别名放行。
	br := newFakeBridge()
	respCh := make(chan map[string]any, 4)
	br.onWrite = func(_ string, data []byte) error {
		var msg map[string]any
		if json.Unmarshal(bytes.TrimSpace(data), &msg) == nil && msg["id"] != nil {
			respCh <- msg
		}
		return nil
	}
	rpc, _ := NewRPCClient(RPCClientOptions{Bridge: br, ProcID: "p-el"})
	defer rpc.Dispose("done", nil)
	_, _ = NewConnection(rpc, fakeDialect{}, ConnectionHandlers{
		OnElicitation: func(_ context.Context, _ ElicitationRequest) ElicitationResult {
			return ElicitationResult{Action: "accept", Content: map[string]any{"ok": true}}
		},
	})
	for i, method := range []string{"session/elicitation", "_session/elicitation"} {
		br.emitStdout("p-el", []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q,"params":{"sessionId":"s1"}}`+"\n", i+1, method)))
		select {
		case resp := <-respCh:
			if resp["error"] != nil {
				t.Fatalf("expected %s accepted, got error %#v", method, resp)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timeout waiting response for %s", method)
		}
	}

	// 2. Singleflight 中调用方 1 取消，调用方 2 仍能成功获得共享连接。
	pbr := newFakeBridge()
	spawnStarted := make(chan struct{})
	releaseInit := make(chan struct{})
	pbr.onSpawn = func(_ pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
		close(spawnStarted)
		return pluginsdk.ProcessSpawnResult{ProcID: "sf-1", PID: 99, ResolvedCWD: "/tmp"}, nil
	}
	pbr.onWrite = func(procID string, data []byte) error {
		var msg map[string]any
		if json.Unmarshal(bytes.TrimSpace(data), &msg) == nil && msg["method"] == "initialize" {
			go func() {
				<-releaseInit
				pbr.emitStdout(procID, []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%v,"result":{"protocolVersion":1}}`+"\n", msg["id"])))
			}()
		}
		return nil
	}
	pool, err := NewSharedServerPool(PoolOptions{Bridge: pbr, IdleTimeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.DisposeAll()

	ctx1, cancel1 := context.WithCancel(context.Background())
	opts := AcquireOptions{ProfileKey: "sf-key", Dialect: fakeDialect{}, LaunchSpec: LaunchSpec{Binary: "agy"}}
	err1Ch := make(chan error, 1)
	go func() {
		_, e := pool.Acquire(ctx1, opts)
		err1Ch <- e
	}()
	<-spawnStarted

	res2Ch := make(chan *SharedServerEntry, 1)
	err2Ch := make(chan error, 1)
	go func() {
		ent, e := pool.Acquire(context.Background(), opts)
		res2Ch <- ent
		err2Ch <- e
	}()
	time.Sleep(20 * time.Millisecond)
	cancel1()
	if e1 := <-err1Ch; !errors.Is(e1, context.Canceled) {
		t.Fatalf("expected caller 1 canceled, got %v", e1)
	}
	close(releaseInit)
	select {
	case e2 := <-err2Ch:
		ent := <-res2Ch
		if e2 != nil || ent == nil || ent.ProcID != "sf-1" {
			t.Fatalf("caller 2 must succeed despite caller 1 cancel, ent=%+v err=%v", ent, e2)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for caller 2")
	}
}
