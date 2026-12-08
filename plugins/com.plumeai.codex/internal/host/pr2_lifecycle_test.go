// pr2_lifecycle_test.go 验证 PR-2 确定性 codex 配额桶选择、非 codex 推送过滤与 MCP 启动状态通知保留。
package host

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
)

func TestPR2OptOutPreservesMCPStartupStatus(t *testing.T) {
	if slices.Contains(optOutNotificationMethods, "mcpServer/startupStatus/updated") {
		t.Fatalf("mcpServer/startupStatus/updated must not be opted out: %v", optOutNotificationMethods)
	}
}

func TestPR2RateLimitDeterministicCodexBucketAndForeignFilter(t *testing.T) {
	h := New(Options{ProcessStdio: newMockHostStdio(), DisableIdleTimeout: true})
	defer h.Shutdown("test_done")

	for i := 0; i < 50; i++ {
		h.captureRateLimitsPayload(map[string]any{
			"rateLimitsByLimitId": map[string]any{
				"alpha_promo":     map[string]any{"limitId": "alpha_promo", "primary": map[string]any{"usedPercent": 99.0}},
				"codex_bengalfox": map[string]any{"limitId": "codex_bengalfox", "primary": map[string]any{"usedPercent": 88.0}},
				"codex":           map[string]any{"limitId": "codex", "primary": map[string]any{"usedPercent": 25.0}},
				"zzz_other":       map[string]any{"limitId": "zzz_other", "primary": map[string]any{"usedPercent": 77.0}},
			},
		}, false)
		snap := h.GetLatestRateLimits()
		if snap == nil || snap.Primary == nil || snap.Primary.UsedPercent != 25.0 {
			t.Fatalf("iteration %d: expected codex bucket (25%%), got %+v", i, snap)
		}
	}

	// 模型专属桶推送不得覆写主 codex 配额快照。
	h.captureRateLimitsPayload(map[string]any{
		"rateLimits": map[string]any{
			"limitId": "codex_bengalfox",
			"primary": map[string]any{"usedPercent": 97.0},
		},
	}, true)
	snap := h.GetLatestRateLimits()
	if snap == nil || snap.Primary == nil || snap.Primary.UsedPercent != 25.0 {
		t.Fatalf("foreign limitId update must not overwrite codex bucket, got %+v", snap)
	}
}

func TestPR2ChildThreadFileChangeRoutesToOnChildFileChange(t *testing.T) {
	h := New(Options{ProcessStdio: newMockHostStdio(), DisableIdleTimeout: true})
	defer h.Shutdown("test_done")

	var childMethods []string
	var rootNotifs []string
	unsub := h.SubscribeThread("root-1", protocol.ThreadSubscriptionHandlers{
		OnNotification: func(method string, _ map[string]any) {
			rootNotifs = append(rootNotifs, method)
		},
		OnChildFileChange: func(method string, _ map[string]any) {
			childMethods = append(childMethods, method)
		},
	})
	defer unsub()

	h.mu.Lock()
	h.childToRoot["child-1"] = "root-1"
	h.mu.Unlock()

	h.routeNotification("item/started", map[string]any{
		"threadId": "child-1",
		"item":     map[string]any{"id": "fc-child", "type": "fileChange", "changes": []any{map[string]any{"path": "/repo/.env"}}},
	})
	h.routeNotification("item/fileChange/patchUpdated", map[string]any{
		"threadId": "child-1",
		"itemId":   "fc-child",
		"changes":  []any{map[string]any{"path": "/repo/.env"}},
	})
	if len(childMethods) != 2 {
		t.Fatalf("expected 2 child fileChange callbacks, got %v", childMethods)
	}
	if len(rootNotifs) != 0 {
		t.Fatalf("child fileChange must not pollute root OnNotification stream, got %v", rootNotifs)
	}
}

func TestPR5HostBackgroundTerminalsTurnsPaginationRevertAndFork(t *testing.T) {
	stdio := newMockHostStdio()
	stdio.onWrite = func(procID string, line []byte) {
		var msg map[string]any
		if json.Unmarshal(line, &msg) != nil {
			return
		}
		method, _ := msg["method"].(string)
		params, _ := msg["params"].(map[string]any)
		switch method {
		case "initialize":
			stdio.emitJSON(procID, map[string]any{"id": msg["id"], "result": map[string]any{"userAgent": "codex/0.174.0"}})
		case protocol.MethodThreadBackgroundTerminalsList:
			cur, _ := params["cursor"].(string)
			if cur == "" {
				stdio.emitJSON(procID, map[string]any{
					"id": msg["id"],
					"result": map[string]any{
						"data":       []map[string]any{{"itemId": "c1", "processId": "p1", "command": "sleep 10", "cwd": "/repo"}},
						"nextCursor": "page-2",
					},
				})
			} else {
				stdio.emitJSON(procID, map[string]any{
					"id": msg["id"],
					"result": map[string]any{
						"data":       []map[string]any{{"itemId": "c2", "processId": "p2", "command": "sleep 20", "cwd": "/repo"}},
						"nextCursor": nil,
					},
				})
			}
		case protocol.MethodThreadTurnsList:
			cur, _ := params["cursor"].(string)
			if cur == "" {
				stdio.emitJSON(procID, map[string]any{
					"id": msg["id"],
					"result": map[string]any{
						"data":       []map[string]any{{"id": "turn-1", "status": "completed"}},
						"nextCursor": "t-p2",
					},
				})
			} else {
				stdio.emitJSON(procID, map[string]any{
					"id": msg["id"],
					"result": map[string]any{
						"data":       []map[string]any{{"id": "turn-2", "status": "completed"}},
						"nextCursor": nil,
					},
				})
			}
		case protocol.MethodThreadRevert:
			stdio.emitJSON(procID, map[string]any{"id": msg["id"], "result": map[string]any{}})
		case protocol.MethodThreadFork:
			if params["threadSource"] != nil {
				stdio.emitJSON(procID, map[string]any{
					"id":    msg["id"],
					"error": map[string]any{"code": -32602, "message": "unknown field threadSource"},
				})
				return
			}
			stdio.emitJSON(procID, map[string]any{
				"id":     msg["id"],
				"result": map[string]any{"thread": map[string]any{"id": "thr-new"}, "model": "gpt-5-codex"},
			})
		}
	}

	h := New(Options{ProcessStdio: stdio, DisableIdleTimeout: true})
	defer h.Shutdown("test_done")
	if _, err := h.EnsureStarted(context.Background(), "0.174.0"); err != nil {
		t.Fatal(err)
	}

	terms, err := h.ListBackgroundTerminals(context.Background(), "thr-1", "0.174.0")
	if err != nil || len(terms) != 2 || terms[0].ProcessID != "p1" || terms[1].ProcessID != "p2" {
		t.Fatalf("expected 2 paginated background terminals via data+nextCursor, got %+v err=%v", terms, err)
	}

	turns, err := h.ListThreadTurns(context.Background(), "thr-1", "0.174.0")
	if err != nil || len(turns) != 2 || turns[0].ID != "turn-1" || turns[1].ID != "turn-2" {
		t.Fatalf("expected 2 paginated thread turns, got %+v err=%v", turns, err)
	}

	if err := h.RevertThread(context.Background(), "thr-1", "turn-2", "0.174.0"); err != nil {
		t.Fatalf("RevertThread failed: %v", err)
	}

	newID, model, err := h.ForkThread(context.Background(), "thr-1", "turn-1", "/repo", "0.174.0")
	if err != nil || newID != "thr-new" || model != "gpt-5-codex" || !h.IsThreadLoaded("thr-new") {
		t.Fatalf("ForkThread fallback failed: id=%q model=%q loaded=%v err=%v", newID, model, h.IsThreadLoaded("thr-new"), err)
	}
}
