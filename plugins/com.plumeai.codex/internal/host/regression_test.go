// regression_test.go 覆盖 P0-6、P1-10 与 P2 宿主池启停、回放顺序、参数过滤与无线程通知路由修复。
package host

import (
	"context"
	"encoding/json"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

// sdkLikeEarlyDrainStdio 模拟 pluginsdk.ProcessStdioClient 行为：缓冲 Spawn 后的早到事件，仅向首个 OnEvent 订阅者回放并清空。
type sdkLikeEarlyDrainStdio struct {
	mu          sync.Mutex
	nextProc    int
	earlyByProc map[string][]pluginapi.ProcessStdioEvent
	handlers    map[string][]func(pluginapi.ProcessStdioEvent)
	onSpawn     func(procID string) []pluginapi.ProcessStdioEvent
	onWrite     func(procID string, data []byte)
}

func newSDKLikeStdio() *sdkLikeEarlyDrainStdio {
	return &sdkLikeEarlyDrainStdio{
		earlyByProc: make(map[string][]pluginapi.ProcessStdioEvent),
		handlers:    make(map[string][]func(pluginapi.ProcessStdioEvent)),
	}
}

func (s *sdkLikeEarlyDrainStdio) Resolve(context.Context, pluginsdk.ProcessResolveRequest) (pluginsdk.ProcessResolveResult, error) {
	return pluginsdk.ProcessResolveResult{Found: true, Path: "/usr/bin/codex"}, nil
}

func (s *sdkLikeEarlyDrainStdio) Spawn(_ context.Context, _ pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
	s.mu.Lock()
	s.nextProc++
	id := "sdk-proc-" + string(rune('0'+s.nextProc))
	var early []pluginapi.ProcessStdioEvent
	if s.onSpawn != nil {
		early = s.onSpawn(id)
	}
	if len(early) > 0 {
		s.earlyByProc[id] = append([]pluginapi.ProcessStdioEvent(nil), early...)
	}
	s.mu.Unlock()
	return pluginsdk.ProcessSpawnResult{ProcID: id, PID: 2000 + s.nextProc}, nil
}

func (s *sdkLikeEarlyDrainStdio) Write(_ context.Context, procID string, data []byte) (pluginsdk.ProcessWriteResult, error) {
	if s.onWrite != nil {
		s.onWrite(procID, append([]byte(nil), data...))
	}
	return pluginsdk.ProcessWriteResult{BytesWritten: len(data)}, nil
}

func (s *sdkLikeEarlyDrainStdio) CloseStdin(_ context.Context, procID string) error {
	go s.emit(pluginapi.ProcessStdioEvent{ProcID: procID, Kind: "exit", ExitCode: 0})
	return nil
}

func (s *sdkLikeEarlyDrainStdio) Kill(context.Context, string, bool) (pluginsdk.ProcessKillResult, error) {
	return pluginsdk.ProcessKillResult{}, nil
}

func (s *sdkLikeEarlyDrainStdio) OnEvent(procID string, fn func(pluginapi.ProcessStdioEvent)) func() {
	s.mu.Lock()
	s.handlers[procID] = append(s.handlers[procID], fn)
	early := s.earlyByProc[procID]
	delete(s.earlyByProc, procID)
	s.mu.Unlock()
	for _, ev := range early {
		fn(ev)
	}
	return func() {}
}

func (s *sdkLikeEarlyDrainStdio) emit(ev pluginapi.ProcessStdioEvent) {
	s.mu.Lock()
	list := append([]func(pluginapi.ProcessStdioEvent){}, s.handlers[ev.ProcID]...)
	s.mu.Unlock()
	for _, fn := range list {
		fn(ev)
	}
}

func TestStartOnceFirstSubscriberReceivesEarlySqliteExitAndDefaultTimeout(t *testing.T) {
	stdio := newSDKLikeStdio()
	var spawnCount atomic.Int32
	stdio.onSpawn = func(procID string) []pluginapi.ProcessStdioEvent {
		if spawnCount.Add(1) == 1 {
			return []pluginapi.ProcessStdioEvent{
				{ProcID: procID, Kind: "stderr", Text: "failed to initialize sqlite state runtime: locked"},
				{ProcID: procID, Kind: "exit", ExitCode: 1},
			}
		}
		return nil
	}
	stdio.onWrite = func(procID string, data []byte) {
		var frame map[string]any
		if json.Unmarshal(data, &frame) != nil {
			return
		}
		if frame["method"] == protocol.MethodInitialize {
			raw, _ := json.Marshal(map[string]any{"id": frame["id"], "result": map[string]any{"userAgent": "codex/0.174.0"}})
			go stdio.emit(pluginapi.ProcessStdioEvent{ProcID: procID, Kind: "stdout", Text: string(raw) + "\n"})
		}
	}

	h := New(Options{ProcessStdio: stdio, DisableIdleTimeout: true})
	defer h.Shutdown("done")

	if h.requestTimeout != defaultRequestTimeout {
		t.Fatalf("expected defaultRequestTimeout=%v, got %v", defaultRequestTimeout, h.requestTimeout)
	}
	resp, err := h.EnsureStarted(context.Background(), "0.174.0")
	if err != nil {
		t.Fatalf("expected sqlite retry to succeed after early drain, got err: %v", err)
	}
	if resp.UserAgent != "codex/0.174.0" || spawnCount.Load() != 2 {
		t.Fatalf("unexpected startup result: resp=%+v spawns=%d", resp, spawnCount.Load())
	}
}

func TestSubscribeThreadReplayOrderingAndThreadlessPlanRouting(t *testing.T) {
	h := New(Options{ProcessStdio: newMockHostStdio(), DisableIdleTimeout: true})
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
