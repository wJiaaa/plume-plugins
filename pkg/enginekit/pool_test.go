// pool_test.go 覆盖 ProcessPool 单飞启动/取消强杀/租约保活/空闲回收、WriteChunked 分片退避与 RequestTracker。
package enginekit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

type fakeBridge struct {
	mu           sync.Mutex
	nextProc     int
	spawnCalls   int
	spawnDelay   time.Duration
	spawnHook    func(ctx context.Context, req pluginsdk.ProcessSpawnRequest) error
	lastSpawnReq pluginsdk.ProcessSpawnRequest
	writes       [][]byte
	writeHook    func(call int, data []byte) error
	writeCalls   int
	killed       map[string]int
	closedStdin  map[string]int
	listeners    map[string][]func(pluginapi.ProcessStdioEvent)
}

func newFakeBridge() *fakeBridge {
	return &fakeBridge{
		killed:      make(map[string]int),
		closedStdin: make(map[string]int),
		listeners:   make(map[string][]func(pluginapi.ProcessStdioEvent)),
	}
}

func (f *fakeBridge) Resolve(context.Context, pluginsdk.ProcessResolveRequest) (ResolveResult, error) {
	return ResolveResult{Found: true, Path: "/usr/bin/fake"}, nil
}

func (f *fakeBridge) Spawn(ctx context.Context, req pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
	f.mu.Lock()
	f.spawnCalls++
	f.nextProc++
	id := fmt.Sprintf("proc-%d", f.nextProc)
	f.lastSpawnReq = req
	delay := f.spawnDelay
	hook := f.spawnHook
	f.mu.Unlock()

	if hook != nil {
		if err := hook(ctx, req); err != nil {
			return pluginsdk.ProcessSpawnResult{}, err
		}
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return pluginsdk.ProcessSpawnResult{}, ctx.Err()
		}
	}
	return pluginsdk.ProcessSpawnResult{ProcID: id, PID: 1000 + f.nextProc, ResolvedCWD: "/tmp"}, nil
}

func (f *fakeBridge) Write(_ context.Context, _ string, data []byte) (pluginsdk.ProcessWriteResult, error) {
	f.mu.Lock()
	f.writeCalls++
	call := f.writeCalls
	hook := f.writeHook
	f.mu.Unlock()
	if hook != nil {
		if err := hook(call, data); err != nil {
			return pluginsdk.ProcessWriteResult{}, err
		}
	}
	f.mu.Lock()
	f.writes = append(f.writes, append([]byte(nil), data...))
	f.mu.Unlock()
	return pluginsdk.ProcessWriteResult{BytesWritten: len(data)}, nil
}

func (f *fakeBridge) CloseStdin(_ context.Context, procID string) error {
	f.mu.Lock()
	f.closedStdin[procID]++
	f.mu.Unlock()
	return nil
}

func (f *fakeBridge) Kill(_ context.Context, procID string, _ bool) (pluginsdk.ProcessKillResult, error) {
	f.mu.Lock()
	f.killed[procID]++
	f.mu.Unlock()
	return pluginsdk.ProcessKillResult{OK: true, Exited: true}, nil
}

func (f *fakeBridge) OnEvent(procID string, fn func(pluginapi.ProcessStdioEvent)) func() {
	f.mu.Lock()
	f.listeners[procID] = append(f.listeners[procID], fn)
	f.mu.Unlock()
	return func() {}
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting: %s", msg)
}

func TestProcessPoolSingleflightAndLeaseIdleRecycle(t *testing.T) {
	bridge := newFakeBridge()
	bridge.spawnDelay = 30 * time.Millisecond

	retiredCh := make(chan string, 2)
	pool, err := NewProcessPool(ProcessPoolOptions{
		Bridge:      bridge,
		IdleTimeout: 60 * time.Millisecond,
		OnRetire: func(h *ProcessHandle, reason string) {
			retiredCh <- reason
		},
	})
	if err != nil {
		t.Fatalf("NewProcessPool failed: %v", err)
	}
	defer pool.DisposeAll()

	const workers = 6
	var wg sync.WaitGroup
	handles := make([]*ProcessHandle, workers)
	errs := make([]error, workers)
	req := pluginsdk.ProcessSpawnRequest{
		Binary: "agent",
		Args:   []string{"--yolo", "--approval-mode=yolo", "--safe", "ok"},
	}
	for i := 0; i < workers; i++ {
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			h, aerr := pool.Acquire(context.Background(), "profile-a", req, func(_ context.Context, h *ProcessHandle) (any, error) {
				return "meta-" + h.ProcID, nil
			})
			handles[idx] = h
			errs[idx] = aerr
		}()
	}
	wg.Wait()

	for i, e := range errs {
		if e != nil {
			t.Fatalf("worker %d acquire error: %v", i, e)
		}
		if handles[i].ProcID != handles[0].ProcID {
			t.Fatalf("expected shared procID, got %s vs %s", handles[i].ProcID, handles[0].ProcID)
		}
	}
	bridge.mu.Lock()
	spawns := bridge.spawnCalls
	spawnArgs := append([]string(nil), bridge.lastSpawnReq.Args...)
	bridge.mu.Unlock()
	if spawns != 1 {
		t.Fatalf("expected 1 singleflight spawn, got %d", spawns)
	}
	if len(spawnArgs) != 2 || spawnArgs[0] != "--safe" || spawnArgs[1] != "ok" {
		t.Fatalf("dangerous CLI args not stripped: %v", spawnArgs)
	}

	release, err := pool.AcquireLease("profile-a")
	if err != nil {
		t.Fatalf("AcquireLease failed: %v", err)
	}
	if pool.LeaseCount("profile-a") != 1 {
		t.Fatalf("expected lease count 1, got %d", pool.LeaseCount("profile-a"))
	}
	select {
	case r := <-retiredCh:
		t.Fatalf("process retired while lease active: %s", r)
	case <-time.After(90 * time.Millisecond):
	}
	release()
	if pool.LeaseCount("profile-a") != 0 {
		t.Fatalf("expected lease count 0 after release")
	}
	select {
	case reason := <-retiredCh:
		if reason != "idle_timeout" {
			t.Fatalf("expected idle_timeout retire, got %q", reason)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("expected process to retire after lease release")
	}
}

func TestProcessPoolAllWaitersCancelKillsSpawnedProc(t *testing.T) {
	bridge := newFakeBridge()
	initStarted := make(chan struct{})
	pool, err := NewProcessPool(ProcessPoolOptions{Bridge: bridge, DisableIdleTimeout: true})
	if err != nil {
		t.Fatalf("NewProcessPool failed: %v", err)
	}
	defer pool.DisposeAll()

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, aerr := pool.Acquire(ctx, "cancel-key", pluginsdk.ProcessSpawnRequest{Binary: "agent"}, func(initCtx context.Context, _ *ProcessHandle) (any, error) {
			close(initStarted)
			<-initCtx.Done()
			return nil, initCtx.Err()
		})
		errCh <- aerr
	}()

	<-initStarted
	cancel()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	waitUntil(t, 500*time.Millisecond, func() bool {
		bridge.mu.Lock()
		defer bridge.mu.Unlock()
		return bridge.killed["proc-1"] > 0
	}, "spawned proc killed after all waiters cancel")
}

func TestWriteChunkedSplittingRetryAndPartialError(t *testing.T) {
	bridge := newFakeBridge()
	var failOnce atomic.Int32
	bridge.writeHook = func(call int, _ []byte) error {
		if call == 2 && failOnce.Add(1) == 1 {
			return pluginapi.NewError(pluginapi.CodeQuotaExceeded, "rate limited")
		}
		return nil
	}

	payload := bytes.Repeat([]byte("a"), 400*1024) // > 2 * 180 KiB
	partial, err := WriteChunked(context.Background(), bridge, "p1", payload, nil, WriteRetryOptions{
		BaseBackoff: 5 * time.Millisecond,
		MaxBackoff:  10 * time.Millisecond,
		MaxWait:     200 * time.Millisecond,
	})
	if err != nil || partial {
		t.Fatalf("expected clean chunked write, got partial=%v err=%v", partial, err)
	}
	if len(bridge.writes) != 3 {
		t.Fatalf("expected 3 chunks for 400 KiB payload at 180 KiB chunk size, got %d", len(bridge.writes))
	}
	var joined []byte
	for _, chunk := range bridge.writes {
		if len(chunk) > pluginapi.MaxStdioChunkBytes {
			t.Fatalf("chunk exceeded 180 KiB: %d", len(chunk))
		}
		joined = append(joined, chunk...)
	}
	if !bytes.Equal(joined, payload) {
		t.Fatalf("reassembled payload mismatch")
	}

	// 验证第二片永久失败时上报 partial=true。
	bridge2 := newFakeBridge()
	bridge2.writeHook = func(call int, _ []byte) error {
		if call == 2 {
			return errors.New("broken pipe")
		}
		return nil
	}
	partial, err = WriteChunked(context.Background(), bridge2, "p2", payload, nil, WriteRetryOptions{})
	if err == nil || !partial {
		t.Fatalf("expected partial=true and non-nil error on second-chunk failure, got partial=%v err=%v", partial, err)
	}
}

func TestRequestTrackerCancelScopes(t *testing.T) {
	tr := NewRequestTracker()
	ctx1, done1, err := tr.Register(context.Background(), "r1", "s1")
	if err != nil {
		t.Fatalf("register r1: %v", err)
	}
	defer done1()
	ctx2, done2, err := tr.Register(context.Background(), "r2", "s1")
	if err != nil {
		t.Fatalf("register r2: %v", err)
	}
	defer done2()
	ctx3, done3, err := tr.Register(context.Background(), "r3", "s2")
	if err != nil {
		t.Fatalf("register r3: %v", err)
	}
	defer done3()
	if _, _, dupErr := tr.Register(context.Background(), "r1", "s1"); dupErr == nil {
		t.Fatalf("expected duplicate request id to fail")
	}
	if tr.Count() != 3 {
		t.Fatalf("expected 3 active requests, got %d", tr.Count())
	}
	if n := tr.CancelSession("s1"); n != 2 {
		t.Fatalf("expected 2 cancelled for s1, got %d", n)
	}
	if ctx1.Err() == nil || ctx2.Err() == nil {
		t.Fatalf("expected s1 contexts cancelled")
	}
	if ctx3.Err() != nil {
		t.Fatalf("expected s2 context still active")
	}
	if !tr.Cancel("r3") || ctx3.Err() == nil {
		t.Fatalf("expected r3 cancelled")
	}
}

func TestStripDangerousCLIArgs(t *testing.T) {
	in := []string{
		"--model", "gpt-5",
		"--yolo",
		"--approval-mode", "yolo",
		"--approval-mode=auto_edit",
		"--dangerously-bypass-approvals-and-sandbox",
		"-a", "never",
		"--sandbox", "danger-full-access",
		"-s=danger-full-access",
		"--sandbox", "workspace-write",
	}
	got := StripDangerousCLIArgs(in)
	want := []string{"--model", "gpt-5", "--sandbox", "workspace-write"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("StripDangerousCLIArgs = %v, want %v", got, want)
	}
}
