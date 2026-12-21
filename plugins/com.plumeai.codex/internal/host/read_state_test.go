// read_state_test.go 验证宿主侧 thread/readState/changed 拦截、自动标已读、热开关与错误降级行为。
package host

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
)

type recordedReadStateUpdate struct {
	ThreadID         string
	ExpectedRevision string
	OperationType    string
}

func waitForCondition(t *testing.T, timeout time.Duration, check func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestAutoMarkReadAcknowledgesTurnAndDeduplicates(t *testing.T) {
	if slices.Contains(optOutNotificationMethods, protocol.MethodThreadReadStateChanged) {
		t.Fatalf("%s must not be opted out: %v", protocol.MethodThreadReadStateChanged, optOutNotificationMethods)
	}

	var (
		mu      sync.Mutex
		updates []recordedReadStateUpdate
	)
	spawner := newMockHostSpawner()
	spawner.onWrite = func(p *mockDirectProcess, line []byte) {
		var msg map[string]any
		if json.Unmarshal(line, &msg) != nil {
			return
		}
		method, _ := msg["method"].(string)
		params, _ := msg["params"].(map[string]any)
		switch method {
		case protocol.MethodInitialize:
			go p.emitJSON(map[string]any{"id": msg["id"], "result": map[string]any{"userAgent": "codex/0.179.0"}})
		case protocol.MethodThreadReadStateUpdate:
			op, _ := params["operation"].(map[string]any)
			rec := recordedReadStateUpdate{
				ThreadID:         nonEmptyString(params["threadId"]),
				ExpectedRevision: nonEmptyString(params["expectedRevision"]),
				OperationType:    nonEmptyString(op["type"]),
			}
			mu.Lock()
			updates = append(updates, rec)
			mu.Unlock()
			go func(id any, tid string) {
				p.emitJSON(map[string]any{
					"id": id,
					"result": map[string]any{
						"readState": map[string]any{"firstUnread": nil, "revision": "rev-read-echo"},
					},
				})
				p.emitJSON(map[string]any{
					"method": protocol.MethodThreadReadStateChanged,
					"params": map[string]any{
						"threadId":  tid,
						"readState": map[string]any{"firstUnread": nil, "revision": "rev-read-echo"},
					},
				})
			}(msg["id"], rec.ThreadID)
		}
	}

	h := New(Options{
		Spawn: spawner.Spawn,
		GetSettings: func(context.Context) (protocol.PluginSettings, error) {
			return protocol.PluginSettings{AutoMarkRead: true}, nil
		},
		DisableIdleTimeout: true,
	})
	defer h.Shutdown("test_done")

	if _, err := h.EnsureStarted(context.Background(), "0.179.0"); err != nil {
		t.Fatalf("EnsureStarted failed: %v", err)
	}
	h.MarkThreadLoaded("thr-1")

	var subNotifs []string
	var subMu sync.Mutex
	unsub := h.SubscribeThread("thr-1", protocol.ThreadSubscriptionHandlers{
		OnNotification: func(method string, _ map[string]any) {
			subMu.Lock()
			subNotifs = append(subNotifs, method)
			subMu.Unlock()
		},
	})
	defer unsub()

	proc := spawner.latestProc()
	proc.emitJSON(map[string]any{
		"method": protocol.MethodThreadReadStateChanged,
		"params": map[string]any{
			"threadId": "thr-1",
			"readState": map[string]any{
				"firstUnread": map[string]any{"type": "turn", "turnId": "turn-1"},
				"revision":    "rev-1",
			},
		},
	})
	// 相同 revision 重复到达时不应重复发 RPC。
	proc.emitJSON(map[string]any{
		"method": protocol.MethodThreadReadStateChanged,
		"params": map[string]any{
			"threadId": "thr-1",
			"readState": map[string]any{
				"firstUnread": map[string]any{"type": "turn", "turnId": "turn-1"},
				"revision":    "rev-1",
			},
		},
	})

	waitForCondition(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(updates) == 1
	}, "first thread/readState/update")

	// 给回显通知一点处理时间，验证不会引发循环请求。
	time.Sleep(80 * time.Millisecond)

	// 下一轮新未读应再次确认。
	proc.emitJSON(map[string]any{
		"method": protocol.MethodThreadReadStateChanged,
		"params": map[string]any{
			"threadId": "thr-1",
			"readState": map[string]any{
				"firstUnread": map[string]any{"type": "turn", "turnId": "turn-2"},
				"revision":    "rev-3",
			},
		},
	})
	waitForCondition(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(updates) == 2
	}, "second thread/readState/update")

	mu.Lock()
	defer mu.Unlock()
	if updates[0] != (recordedReadStateUpdate{ThreadID: "thr-1", ExpectedRevision: "rev-1", OperationType: "read"}) {
		t.Fatalf("unexpected first update: %+v", updates[0])
	}
	if updates[1] != (recordedReadStateUpdate{ThreadID: "thr-1", ExpectedRevision: "rev-3", OperationType: "read"}) {
		t.Fatalf("unexpected second update: %+v", updates[1])
	}

	subMu.Lock()
	if len(subNotifs) != 0 {
		subMu.Unlock()
		t.Fatalf("thread/readState/changed must not leak to thread subscriber, got %v", subNotifs)
	}
	subMu.Unlock()
	if st := h.GetStatus(); st.BufferedThreads != 0 {
		t.Fatalf("thread/readState/changed must not pollute unclaimedBuffers, got %d", st.BufferedThreads)
	}
}

func TestAutoMarkReadRespectsToggleAndGuards(t *testing.T) {
	var (
		mu      sync.Mutex
		updates []recordedReadStateUpdate
	)
	spawner := newMockHostSpawner()
	spawner.onWrite = func(p *mockDirectProcess, line []byte) {
		var msg map[string]any
		if json.Unmarshal(line, &msg) != nil {
			return
		}
		method, _ := msg["method"].(string)
		params, _ := msg["params"].(map[string]any)
		switch method {
		case protocol.MethodInitialize:
			go p.emitJSON(map[string]any{"id": msg["id"], "result": map[string]any{"userAgent": "codex/0.179.0"}})
		case protocol.MethodThreadReadStateUpdate:
			op, _ := params["operation"].(map[string]any)
			mu.Lock()
			updates = append(updates, recordedReadStateUpdate{
				ThreadID:         nonEmptyString(params["threadId"]),
				ExpectedRevision: nonEmptyString(params["expectedRevision"]),
				OperationType:    nonEmptyString(op["type"]),
			})
			mu.Unlock()
			go p.emitJSON(map[string]any{
				"id":     msg["id"],
				"result": map[string]any{"readState": map[string]any{"firstUnread": nil, "revision": "rev-done"}},
			})
		}
	}

	h := New(Options{
		Spawn: spawner.Spawn,
		GetSettings: func(context.Context) (protocol.PluginSettings, error) {
			return protocol.PluginSettings{AutoMarkRead: false}, nil
		},
		DisableIdleTimeout: true,
	})
	defer h.Shutdown("test_done")

	if _, err := h.EnsureStarted(context.Background(), "0.179.0"); err != nil {
		t.Fatalf("EnsureStarted failed: %v", err)
	}
	h.MarkThreadLoaded("thr-owned")
	proc := spawner.latestProc()

	// 1. 开关关闭时不得发任何已读请求。
	proc.emitJSON(map[string]any{
		"method": protocol.MethodThreadReadStateChanged,
		"params": map[string]any{
			"threadId":  "thr-owned",
			"readState": map[string]any{"firstUnread": map[string]any{"type": "turn", "turnId": "t-1"}, "revision": "rev-off"},
		},
	})
	time.Sleep(80 * time.Millisecond)

	// 2. 热开启后：手动标未读（threadStart）与非本宿主加载线程均不得误清。
	h.SetAutoMarkRead(true)
	proc.emitJSON(map[string]any{
		"method": protocol.MethodThreadReadStateChanged,
		"params": map[string]any{
			"threadId":  "thr-owned",
			"readState": map[string]any{"firstUnread": map[string]any{"type": "threadStart"}, "revision": "rev-manual"},
		},
	})
	proc.emitJSON(map[string]any{
		"method": protocol.MethodThreadReadStateChanged,
		"params": map[string]any{
			"threadId":  "thr-foreign",
			"readState": map[string]any{"firstUnread": map[string]any{"type": "turn", "turnId": "t-foreign"}, "revision": "rev-foreign"},
		},
	})
	time.Sleep(80 * time.Millisecond)

	// 3. 本宿主加载线程产生 turn 未读时才真正发起已读回执。
	proc.emitJSON(map[string]any{
		"method": protocol.MethodThreadReadStateChanged,
		"params": map[string]any{
			"threadId":  "thr-owned",
			"readState": map[string]any{"firstUnread": map[string]any{"type": "turn", "turnId": "t-2"}, "revision": "rev-on"},
		},
	})
	waitForCondition(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(updates) == 1
	}, "enabled thread/readState/update")

	mu.Lock()
	defer mu.Unlock()
	if len(updates) != 1 || updates[0].ThreadID != "thr-owned" || updates[0].ExpectedRevision != "rev-on" {
		t.Fatalf("unexpected updates: %+v", updates)
	}
}

func TestAutoMarkReadErrorHandlingMethodNotFoundConflictAndTransientRetry(t *testing.T) {
	t.Run("method_not_found_disables_until_restart", func(t *testing.T) {
		var calls atomic.Int32
		spawner := newMockHostSpawner()
		spawner.onWrite = func(p *mockDirectProcess, line []byte) {
			var msg map[string]any
			if json.Unmarshal(line, &msg) != nil {
				return
			}
			switch msg["method"] {
			case protocol.MethodInitialize:
				go p.emitJSON(map[string]any{"id": msg["id"], "result": map[string]any{"userAgent": "codex/0.160.0"}})
			case protocol.MethodThreadReadStateUpdate:
				calls.Add(1)
				go p.emitJSON(map[string]any{
					"id":    msg["id"],
					"error": map[string]any{"code": protocol.CodeMethodNotFound, "message": "method not found"},
				})
			}
		}
		h := New(Options{Spawn: spawner.Spawn, DisableIdleTimeout: true})
		defer h.Shutdown("test_done")
		h.SetAutoMarkRead(true)

		if _, err := h.EnsureStarted(context.Background(), "0.160.0"); err != nil {
			t.Fatal(err)
		}
		h.MarkThreadLoaded("thr-1")
		proc := spawner.latestProc()
		proc.emitJSON(map[string]any{
			"method": protocol.MethodThreadReadStateChanged,
			"params": map[string]any{
				"threadId":  "thr-1",
				"readState": map[string]any{"firstUnread": map[string]any{"type": "turn", "turnId": "t-1"}, "revision": "rev-1"},
			},
		})
		waitForCondition(t, 2*time.Second, func() bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.readStateUnsupported
		}, "readStateUnsupported flag")

		proc.emitJSON(map[string]any{
			"method": protocol.MethodThreadReadStateChanged,
			"params": map[string]any{
				"threadId":  "thr-1",
				"readState": map[string]any{"firstUnread": map[string]any{"type": "turn", "turnId": "t-2"}, "revision": "rev-2"},
			},
		})
		time.Sleep(80 * time.Millisecond)
		if got := calls.Load(); got != 1 {
			t.Fatalf("expected exactly 1 call after -32601 suppression, got %d", got)
		}

		// 重启服务后应重置不支持标记，允许升级 CLI 后重新尝试。
		if _, err := h.Restart(context.Background(), "cli_upgraded", "0.179.0"); err != nil {
			t.Fatal(err)
		}
		h.MarkThreadLoaded("thr-1")
		spawner.latestProc().emitJSON(map[string]any{
			"method": protocol.MethodThreadReadStateChanged,
			"params": map[string]any{
				"threadId":  "thr-1",
				"readState": map[string]any{"firstUnread": map[string]any{"type": "turn", "turnId": "t-3"}, "revision": "rev-3"},
			},
		})
		waitForCondition(t, 2*time.Second, func() bool { return calls.Load() == 2 }, "retry after restart")
	})

	t.Run("conflict_is_ignored_without_retry", func(t *testing.T) {
		var calls atomic.Int32
		spawner := newMockHostSpawner()
		spawner.onWrite = func(p *mockDirectProcess, line []byte) {
			var msg map[string]any
			if json.Unmarshal(line, &msg) != nil {
				return
			}
			switch msg["method"] {
			case protocol.MethodInitialize:
				go p.emitJSON(map[string]any{"id": msg["id"], "result": map[string]any{"userAgent": "codex/0.179.0"}})
			case protocol.MethodThreadReadStateUpdate:
				calls.Add(1)
				go p.emitJSON(map[string]any{
					"id": msg["id"],
					"error": map[string]any{
						"code":    protocol.CodeInvalidRequest,
						"message": "read state changed",
						"data":    map[string]any{"reason": "readStateConflict"},
					},
				})
			}
		}
		h := New(Options{Spawn: spawner.Spawn, DisableIdleTimeout: true})
		defer h.Shutdown("test_done")
		h.SetAutoMarkRead(true)

		if _, err := h.EnsureStarted(context.Background(), "0.179.0"); err != nil {
			t.Fatal(err)
		}
		h.MarkThreadLoaded("thr-1")
		spawner.latestProc().emitJSON(map[string]any{
			"method": protocol.MethodThreadReadStateChanged,
			"params": map[string]any{
				"threadId":  "thr-1",
				"readState": map[string]any{"firstUnread": map[string]any{"type": "turn", "turnId": "t-1"}, "revision": "rev-conflict"},
			},
		})
		waitForCondition(t, 2*time.Second, func() bool { return calls.Load() == 1 }, "conflict rpc")
		time.Sleep(350 * time.Millisecond)
		if got := calls.Load(); got != 1 {
			t.Fatalf("readStateConflict must not be retried, got %d calls", got)
		}
	})

	t.Run("transient_internal_error_retries_once_with_same_revision", func(t *testing.T) {
		var (
			mu   sync.Mutex
			revs []string
		)
		spawner := newMockHostSpawner()
		spawner.onWrite = func(p *mockDirectProcess, line []byte) {
			var msg map[string]any
			if json.Unmarshal(line, &msg) != nil {
				return
			}
			switch msg["method"] {
			case protocol.MethodInitialize:
				go p.emitJSON(map[string]any{"id": msg["id"], "result": map[string]any{"userAgent": "codex/0.179.0"}})
			case protocol.MethodThreadReadStateUpdate:
				params, _ := msg["params"].(map[string]any)
				mu.Lock()
				revs = append(revs, nonEmptyString(params["expectedRevision"]))
				attempt := len(revs)
				mu.Unlock()
				if attempt == 1 {
					go p.emitJSON(map[string]any{
						"id":    msg["id"],
						"error": map[string]any{"code": protocol.CodeInternalError, "message": "sqlite busy"},
					})
					return
				}
				go p.emitJSON(map[string]any{
					"id":     msg["id"],
					"result": map[string]any{"readState": map[string]any{"firstUnread": nil, "revision": "rev-ok"}},
				})
			}
		}
		h := New(Options{Spawn: spawner.Spawn, DisableIdleTimeout: true})
		defer h.Shutdown("test_done")
		h.SetAutoMarkRead(true)

		if _, err := h.EnsureStarted(context.Background(), "0.179.0"); err != nil {
			t.Fatal(err)
		}
		h.MarkThreadLoaded("thr-1")
		spawner.latestProc().emitJSON(map[string]any{
			"method": protocol.MethodThreadReadStateChanged,
			"params": map[string]any{
				"threadId":  "thr-1",
				"readState": map[string]any{"firstUnread": map[string]any{"type": "turn", "turnId": "t-1"}, "revision": "rev-busy"},
			},
		})
		waitForCondition(t, 2*time.Second, func() bool {
			mu.Lock()
			defer mu.Unlock()
			return len(revs) == 2
		}, "transient retry")
		mu.Lock()
		defer mu.Unlock()
		if revs[0] != "rev-busy" || revs[1] != "rev-busy" {
			t.Fatalf("expected both attempts to use rev-busy, got %v", revs)
		}
	})
}
