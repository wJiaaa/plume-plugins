package acp

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"
)

func TestPoolEarlyUpdatesReplayedInOrderOnRegisterSession(t *testing.T) {
	b := newFakeBridge()
	emitJSON := func(procID string, msg any) {
		raw, _ := json.Marshal(msg)
		b.emitStdout(procID, append(raw, '\n'))
	}
	var (
		mu          sync.Mutex
		seenInitVer float64
		seenCloseID string
	)
	b.onWrite = func(procID string, data []byte) error {
		var msg map[string]any
		if json.Unmarshal(data, &msg) != nil {
			return nil
		}
		method, _ := msg["method"].(string)
		id := msg["id"]
		switch method {
		case "initialize":
			params, _ := msg["params"].(map[string]any)
			mu.Lock()
			seenInitVer, _ = params["protocolVersion"].(float64)
			mu.Unlock()
			go emitJSON(procID, map[string]any{
				"jsonrpc": "2.0",
				"id":      id,
				"result": map[string]any{
					"protocolVersion": 1,
					"agentCapabilities": map[string]any{
						"sessionCapabilities": map[string]any{"close": map[string]any{}, "resume": map[string]any{}},
					},
				},
			})
		case "session/new":
			// 在 session/new 响应发出前先推送两条 session/update，验证早期缓冲与按序回放。
			go func() {
				emitJSON(procID, map[string]any{
					"jsonrpc": "2.0", "method": "session/update",
					"params": map[string]any{"sessionId": "s-early", "update": map[string]any{"sessionUpdate": "usage_update", "size": 500000}},
				})
				emitJSON(procID, map[string]any{
					"jsonrpc": "2.0", "method": "session/update",
					"params": map[string]any{"sessionId": "s-early", "update": map[string]any{"sessionUpdate": "available_commands_update", "availableCommands": []any{map[string]any{"name": "plan"}}}},
				})
				time.Sleep(15 * time.Millisecond)
				emitJSON(procID, map[string]any{
					"jsonrpc": "2.0", "id": id,
					"result": map[string]any{"sessionId": "s-early"},
				})
			}()
		case "session/close":
			params, _ := msg["params"].(map[string]any)
			mu.Lock()
			seenCloseID, _ = params["sessionId"].(string)
			mu.Unlock()
			go emitJSON(procID, map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{}})
		}
		return nil
	}

	pool, err := NewSharedServerPool(PoolOptions{Bridge: b, IdleTimeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.DisposeAll()

	entry, err := pool.Acquire(context.Background(), AcquireOptions{
		ProfileKey: "p-early",
		Dialect:    fakeDialect{},
		LaunchSpec: LaunchSpec{Binary: "agy", Args: []string{"acp"}},
	})
	if err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}

	mu.Lock()
	gotVer := seenInitVer
	mu.Unlock()
	if gotVer != 2 {
		t.Fatalf("expected Initialize to negotiate protocolVersion=2, got %v", gotVer)
	}
	if !entry.Connection.SupportsSessionClose() {
		t.Fatal("expected SupportsSessionClose=true")
	}

	endSetup := pool.BeginSessionSetup("p-early")
	defer endSetup()
	sess, err := entry.Connection.SessionNew(context.Background(), SessionNewParams{CWD: "/repo"}, 5*time.Second)
	if err != nil || sess.SessionID != "s-early" {
		t.Fatalf("SessionNew failed: sess=%+v err=%v", sess, err)
	}

	var gotKinds []string
	var gotMu sync.Mutex
	unreg, err := pool.RegisterSession("p-early", sess.SessionID, SessionHandlers{
		OnSessionUpdate: func(upd RawSessionUpdate) {
			gotMu.Lock()
			if k, ok := upd["sessionUpdate"].(string); ok {
				gotKinds = append(gotKinds, k)
			}
			gotMu.Unlock()
		},
	})
	endSetup()
	if err != nil {
		t.Fatalf("RegisterSession failed: %v", err)
	}
	defer unreg()

	gotMu.Lock()
	defer gotMu.Unlock()
	if len(gotKinds) != 2 || gotKinds[0] != "usage_update" || gotKinds[1] != "available_commands_update" {
		t.Fatalf("expected 2 early updates replayed in FIFO order, got %v", gotKinds)
	}

	if err := entry.Connection.SessionClose(context.Background(), "s-early", 2*time.Second); err != nil {
		t.Fatalf("SessionClose failed: %v", err)
	}
	mu.Lock()
	closed := seenCloseID
	mu.Unlock()
	if closed != "s-early" {
		t.Fatalf("expected session/close for s-early, got %q", closed)
	}
}
