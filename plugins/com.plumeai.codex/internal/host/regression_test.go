// regression_test.go 覆盖 P0-6、P1-10 与 P2 宿主池启停、早到退出重试、回放顺序、参数过滤与无线程通知路由修复。
package host

import (
	"context"
	"encoding/json"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
)

func TestStartOnceEarlySqliteExitRetryAndDefaultTimeout(t *testing.T) {
	spawner := newMockHostSpawner()
	var spawnCount atomic.Int32
	spawner.onSpawn = func(p *mockDirectProcess, _ enginekit.ProcessSpec) {
		if spawnCount.Add(1) == 1 {
			// 模拟子进程刚启动尚未收到 initialize 即输出 sqlite 错误并退出。
			go func() {
				p.emitStderr("failed to initialize sqlite state runtime: locked")
				p.finish(mockExitError{code: 1})
			}()
		}
	}
	spawner.onWrite = func(p *mockDirectProcess, data []byte) {
		if p.id == "proc-1" {
			return
		}
		var frame map[string]any
		if json.Unmarshal(data, &frame) != nil {
			return
		}
		if frame["method"] == protocol.MethodInitialize {
			go p.emitJSON(map[string]any{"id": frame["id"], "result": map[string]any{"userAgent": "codex/0.174.0"}})
		}
	}

	h := New(Options{Spawn: spawner.Spawn, DisableIdleTimeout: true})
	defer h.Shutdown("done")

	if h.requestTimeout != defaultRequestTimeout {
		t.Fatalf("expected defaultRequestTimeout=%v, got %v", defaultRequestTimeout, h.requestTimeout)
	}
	resp, err := h.EnsureStarted(context.Background(), "0.174.0")
	if err != nil {
		t.Fatalf("expected sqlite retry to succeed after early exit, got err: %v", err)
	}
	if resp.UserAgent != "codex/0.174.0" || spawnCount.Load() != 2 {
		t.Fatalf("unexpected startup result: resp=%+v spawns=%d", resp, spawnCount.Load())
	}
}

func TestSubscribeThreadReplayOrderingAndThreadlessPlanRouting(t *testing.T) {
	h := New(Options{Spawn: newMockHostSpawner().Spawn, DisableIdleTimeout: true})
	defer h.Shutdown("done")

	// 1. 先缓冲两条早到通知。
	h.routeNotification("item/agentMessage/delta", map[string]any{"threadId": "thr-ord", "delta": "first"})
	h.routeNotification("item/agentMessage/delta", map[string]any{"threadId": "thr-ord", "delta": "second"})

	replayEntered := make(chan struct{})
	releaseReplay := make(chan struct{})
	liveSent := make(chan struct{})

	var mu sync.Mutex
	var got []string
	var subDone sync.WaitGroup
	subDone.Add(1)
	go func() {
		defer subDone.Done()
		dispose := h.SubscribeThread("thr-ord", protocol.ThreadSubscriptionHandlers{
			OnNotification: func(_ string, params map[string]any) {
				d, _ := params["delta"].(string)
				if d == "first" {
					close(replayEntered)
					<-releaseReplay
				}
				mu.Lock()
				got = append(got, d)
				mu.Unlock()
			},
		})
		defer dispose()
		<-liveSent
	}()

	<-replayEntered
	liveDone := make(chan struct{})
	go func() {
		h.routeNotification("item/agentMessage/delta", map[string]any{"threadId": "thr-ord", "delta": "live-third"})
		close(liveDone)
	}()
	// 给并发实时路由一个进入 deliverMu 等待的机会。
	time.Sleep(15 * time.Millisecond)
	close(releaseReplay)
	<-liveDone
	close(liveSent)
	subDone.Wait()

	mu.Lock()
	want := []string{"first", "second", "live-third"}
	if !reflect.DeepEqual(got, want) {
		mu.Unlock()
		t.Fatalf("expected strict replay-before-live order %v, got %v", want, got)
	}
	mu.Unlock()

	// 2. 无 threadId 的 turn/plan/updated 仅在单订阅时投递，多订阅时绝不广播串台。
	var singleHits, multiHits1, multiHits2 atomic.Int32
	unsub1 := h.SubscribeThread("thr-a", protocol.ThreadSubscriptionHandlers{
		OnNotification: func(method string, _ map[string]any) {
			if method == "turn/plan/updated" {
				singleHits.Add(1)
				multiHits1.Add(1)
			}
		},
	})
	h.routeNotification("turn/plan/updated", map[string]any{"explanation": "only sub"})
	if singleHits.Load() != 1 {
		t.Fatalf("expected 1 hit with single subscription, got %d", singleHits.Load())
	}

	unsub2 := h.SubscribeThread("thr-b", protocol.ThreadSubscriptionHandlers{
		OnNotification: func(method string, _ map[string]any) {
			if method == "turn/plan/updated" {
				multiHits2.Add(1)
			}
		},
	})
	h.routeNotification("turn/plan/updated", map[string]any{"explanation": "ambiguous"})
	unsub1()
	unsub2()
	if multiHits1.Load() != 1 || multiHits2.Load() != 0 {
		t.Fatalf("threadless turn/plan/updated must not broadcast to multiple subs: a=%d b=%d", multiHits1.Load(), multiHits2.Load())
	}
}

func TestFilterSafeExtraArgsBlocksConfigPolicyOverrides(t *testing.T) {
	got := FilterSafeExtraArgs([]string{
		"-c", "approval_policy=never",
		"--config", `sandbox_mode="danger-full-access"`,
		"--config=sandbox_workspace_write.network_access=true",
		"-capproval_policy=never",
		"-c=sandbox_mode=danger-full-access",
		"-c", "model=gpt-5",
		"--config=foo=bar",
	})
	want := []string{"-c", "model=gpt-5", "--config=foo=bar"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("FilterSafeExtraArgs got %v, want %v", got, want)
	}
}
