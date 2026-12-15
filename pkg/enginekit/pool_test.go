// pool_test.go 覆盖 ProcessPool 单飞启动/取消强杀/租约保活/空闲回收/过期句柄防护、危险参数剥离与 RequestTracker。
package enginekit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"
)

type fakeDirectProcess struct {
	pid         int
	resolvedCWD string
	tempDir     string
	stdinR      *io.PipeReader
	stdinW      *io.PipeWriter
	stdoutR     *io.PipeReader
	stdoutW     *io.PipeWriter
	stderrR     *io.PipeReader
	stderrW     *io.PipeWriter

	mu          sync.Mutex
	closedStdin int
	terminated  int
	killed      int
	doneCh      chan struct{}
	doneOnce    sync.Once
	waitErr     error
}

func newFakeDirectProcess(pid int) *fakeDirectProcess {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	return &fakeDirectProcess{
		pid:         pid,
		resolvedCWD: "/tmp",
		stdinR:      inR,
		stdinW:      inW,
		stdoutR:     outR,
		stdoutW:     outW,
		stderrR:     errR,
		stderrW:     errW,
		doneCh:      make(chan struct{}),
	}
}

func (p *fakeDirectProcess) finish(err error) {
	p.doneOnce.Do(func() {
		p.waitErr = err
		_ = p.stdoutW.Close()
		_ = p.stderrW.Close()
		_ = p.stdinR.Close()
		close(p.doneCh)
	})
}

func (p *fakeDirectProcess) Stdin() io.WriteCloser { return p.stdinW }
func (p *fakeDirectProcess) Stdout() io.ReadCloser { return p.stdoutR }
func (p *fakeDirectProcess) Stderr() io.ReadCloser { return p.stderrR }
func (p *fakeDirectProcess) PID() int              { return p.pid }
func (p *fakeDirectProcess) ResolvedCWD() string   { return p.resolvedCWD }
func (p *fakeDirectProcess) TempDir() string       { return p.tempDir }
func (p *fakeDirectProcess) Wait() error {
	<-p.doneCh
	return p.waitErr
}

func (p *fakeDirectProcess) CloseStdin() error {
	p.mu.Lock()
	p.closedStdin++
	p.mu.Unlock()
	return p.stdinW.Close()
}

func (p *fakeDirectProcess) Terminate(_ time.Duration) error {
	p.mu.Lock()
	p.terminated++
	p.mu.Unlock()
	_ = p.CloseStdin()
	p.finish(nil)
	return nil
}

func (p *fakeDirectProcess) Kill() error {
	p.mu.Lock()
	p.killed++
	p.mu.Unlock()
	_ = p.CloseStdin()
	p.finish(errors.New("killed"))
	return nil
}

type fakeSpawner struct {
	mu         sync.Mutex
	nextPID    int
	spawnCalls int
	spawnDelay time.Duration
	lastSpec   ProcessSpec
	procs      []*fakeDirectProcess
	hook       func(ctx context.Context, spec ProcessSpec) error
}

func (s *fakeSpawner) spawn(ctx context.Context, spec ProcessSpec) (Process, error) {
	s.mu.Lock()
	s.spawnCalls++
	s.nextPID++
	pid := 2000 + s.nextPID
	s.lastSpec = spec
	delay := s.spawnDelay
	hook := s.hook
	s.mu.Unlock()

	if hook != nil {
		if err := hook(ctx, spec); err != nil {
			return nil, err
		}
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	p := newFakeDirectProcess(pid)
	s.mu.Lock()
	s.procs = append(s.procs, p)
	s.mu.Unlock()
	return p, nil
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

func TestProcessPoolDefaultSpawner(t *testing.T) {
	pool, err := NewProcessPool(ProcessPoolOptions{})
	if err != nil {
		t.Fatalf("NewProcessPool with default spawner failed: %v", err)
	}
	defer pool.DisposeAll()
	if pool.Size() != 0 {
		t.Fatalf("expected empty pool, got %d", pool.Size())
	}
}

func TestProcessPoolSingleflightAndLeaseIdleRecycle(t *testing.T) {
	sp := &fakeSpawner{spawnDelay: 30 * time.Millisecond}

	retiredCh := make(chan string, 2)
	pool, err := NewProcessPool(ProcessPoolOptions{
		Spawn:       sp.spawn,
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
	spec := ProcessSpec{
		Binary: "agent",
		Args:   []string{"--yolo", "--approval-mode=yolo", "--safe", "ok"},
	}
	for i := 0; i < workers; i++ {
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			h, aerr := pool.Acquire(context.Background(), "profile-a", spec, func(_ context.Context, h *ProcessHandle) (any, error) {
				return fmt.Sprintf("meta-%d", h.PID), nil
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
		if handles[i].Proc != handles[0].Proc {
			t.Fatalf("expected shared Process handle across singleflight workers")
		}
	}
	sp.mu.Lock()
	spawns := sp.spawnCalls
	spawnArgs := append([]string(nil), sp.lastSpec.Args...)
	firstProc := sp.procs[0]
	sp.mu.Unlock()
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
	waitUntil(t, 300*time.Millisecond, func() bool {
		firstProc.mu.Lock()
		defer firstProc.mu.Unlock()
		return firstProc.terminated > 0
	}, "idle retired process terminated")
}

func TestProcessPoolAllWaitersCancelKillsSpawnedProc(t *testing.T) {
	sp := &fakeSpawner{}
	initStarted := make(chan struct{})
	pool, err := NewProcessPool(ProcessPoolOptions{Spawn: sp.spawn, DisableIdleTimeout: true})
	if err != nil {
		t.Fatalf("NewProcessPool failed: %v", err)
	}
	defer pool.DisposeAll()

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, aerr := pool.Acquire(ctx, "cancel-key", ProcessSpec{Binary: "agent"}, func(initCtx context.Context, _ *ProcessHandle) (any, error) {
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
		sp.mu.Lock()
		defer sp.mu.Unlock()
		if len(sp.procs) == 0 {
			return false
		}
		sp.procs[0].mu.Lock()
		defer sp.procs[0].mu.Unlock()
		return sp.procs[0].killed > 0
	}, "spawned proc killed after all waiters cancel")
}

func TestProcessPoolNotifyExitedIgnoresStaleProcess(t *testing.T) {
	sp := &fakeSpawner{}
	pool, err := NewProcessPool(ProcessPoolOptions{Spawn: sp.spawn, DisableIdleTimeout: true})
	if err != nil {
		t.Fatalf("NewProcessPool failed: %v", err)
	}
	defer pool.DisposeAll()

	h1, err := pool.Acquire(context.Background(), "k1", ProcessSpec{Binary: "agent"}, nil)
	if err != nil {
		t.Fatalf("acquire h1: %v", err)
	}
	pool.NotifyExited("k1", h1.Proc, "crashed", errors.New("boom"))
	if !h1.IsClosed() || pool.Get("k1") != nil {
		t.Fatalf("expected h1 evicted on NotifyExited")
	}

	h2, err := pool.Acquire(context.Background(), "k1", ProcessSpec{Binary: "agent"}, nil)
	if err != nil {
		t.Fatalf("acquire h2: %v", err)
	}
	// 迟到的旧进程退出通知不应驱逐新启动的 h2。
	pool.NotifyExited("k1", h1.Proc, "stale_exit", errors.New("old"))
	if h2.IsClosed() || pool.Get("k1") != h2 {
		t.Fatalf("stale NotifyExited wrongly evicted active h2")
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
