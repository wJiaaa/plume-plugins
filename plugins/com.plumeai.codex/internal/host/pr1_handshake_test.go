// pr1_handshake_test.go 验证 PR-1 initialize requiredHumanApproval 能力位与隔离进程 originator 环境变量。
package host

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
)

func TestInitializeCapabilitiesAndOriginatorEnv(t *testing.T) {
	spawner := newMockHostSpawner()
	var (
		mu         sync.Mutex
		initParams map[string]any
	)
	spawner.onWrite = func(p *mockDirectProcess, line []byte) {
		var msg map[string]any
		if json.Unmarshal(line, &msg) != nil {
			return
		}
		if msg["method"] == "initialize" {
			mu.Lock()
			initParams, _ = msg["params"].(map[string]any)
			mu.Unlock()
			go p.emitJSON(map[string]any{
				"id":     msg["id"],
				"result": map[string]any{"userAgent": "codex/0.174.0"},
			})
		}
	}

	h := New(Options{Spawn: spawner.Spawn, DisableIdleTimeout: true})
	defer h.Shutdown("test_done")

	if _, err := h.EnsureStarted(context.Background(), "0.174.0"); err != nil {
		t.Fatalf("EnsureStarted failed: %v", err)
	}

	spawner.mu.Lock()
	if len(spawner.spawnCalls) != 1 {
		spawner.mu.Unlock()
		t.Fatalf("expected 1 spawn call, got %d", len(spawner.spawnCalls))
	}
	env := spawner.spawnCalls[0].Env
	spawner.mu.Unlock()

	if env["CODEX_INTERNAL_ORIGINATOR_OVERRIDE"] != "Plume Codex" {
		t.Fatalf("expected CODEX_INTERNAL_ORIGINATOR_OVERRIDE=Plume Codex, got %q", env["CODEX_INTERNAL_ORIGINATOR_OVERRIDE"])
	}

	mu.Lock()
	caps, _ := initParams["capabilities"].(map[string]any)
	mu.Unlock()
	if caps == nil || caps["requiredHumanApproval"] != true {
		t.Fatalf("expected initialize.capabilities.requiredHumanApproval=true, got %+v", caps)
	}
}
