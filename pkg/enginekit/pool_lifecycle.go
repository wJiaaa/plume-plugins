// pool_lifecycle.go 实现 ProcessPool 内部单飞启动/空闲回收/强杀流程与 RequestTracker 请求生命周期追踪器。
package enginekit

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

func (p *ProcessPool) runFlight(key string, spec ProcessSpec, initFn ProcessInitFunc, flight *poolInFlight) {
	defer func() {
		if flight.startCancel != nil {
			flight.startCancel()
		}
	}()
	rec, err := p.startProcess(flight.startCtx, key, spec, initFn, flight)
	p.mu.Lock()
	if p.starting[key] == flight {
		delete(p.starting, key)
	}
	p.mu.Unlock()
	flight.rec = rec
	flight.err = err
	close(flight.done)
}

func (p *ProcessPool) waitFlight(ctx context.Context, key string, flight *poolInFlight) (*ProcessHandle, error) {
	select {
	case <-flight.done:
		if flight.err != nil {
			return nil, flight.err
		}
		return flight.rec.handle, nil
	case <-ctx.Done():
		p.releaseWaiter(key, flight)
		return nil, ctx.Err()
	}
}

func (p *ProcessPool) releaseWaiter(key string, flight *poolInFlight) {
	var (
		abort       bool
		proc        Process
		cancelStart context.CancelFunc
	)
	p.mu.Lock()
	flight.mu.Lock()
	flight.waiters--
	if flight.waiters <= 0 && !flight.cancelled {
		flight.cancelled = true
		abort = true
		proc = flight.proc
		cancelStart = flight.startCancel
	}
	flight.mu.Unlock()
	if abort && p.starting[key] == flight {
		delete(p.starting, key)
	}
	p.mu.Unlock()
	if abort {
		if cancelStart != nil {
			cancelStart()
		}
		if proc != nil {
			p.killBestEffort(proc)
		}
	}
}

func (p *ProcessPool) startProcess(
	ctx context.Context,
	key string,
	spec ProcessSpec,
	initFn ProcessInitFunc,
	flight *poolInFlight,
) (*poolRecord, error) {
	select {
	case p.startSem <- struct{}{}:
		defer func() { <-p.startSem }()
	case <-p.dispCh:
		return nil, errors.New("enginekit.ProcessPool disposed")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if p.isAborted(flight) {
		return nil, fmt.Errorf("enginekit.ProcessPool: start cancelled for %q", key)
	}

	specCopy := spec
	specCopy.Args = StripDangerousCLIArgs(spec.Args)
	spawnedAt := time.Now()
	proc, err := p.spawn(ctx, specCopy)
	if err != nil {
		return nil, err
	}
	if proc == nil {
		return nil, fmt.Errorf("enginekit.ProcessPool: spawn returned nil Process for %q", key)
	}
	flight.mu.Lock()
	flight.proc = proc
	flight.mu.Unlock()
	if p.isAborted(flight) {
		p.killBestEffort(proc)
		return nil, fmt.Errorf("enginekit.ProcessPool: start cancelled after spawn for %q", key)
	}

	handle := &ProcessHandle{
		Key:         key,
		Proc:        proc,
		PID:         proc.PID(),
		ResolvedCWD: proc.ResolvedCWD(),
		TempDir:     proc.TempDir(),
		SpawnedAt:   spawnedAt,
		closedCh:    make(chan struct{}),
	}
	if initFn != nil {
		meta, initErr := initFn(ctx, handle)
		if initErr != nil || p.isAborted(flight) || handle.IsClosed() {
			handle.MarkClosed(initErr)
			p.killBestEffort(proc)
			if initErr != nil {
				return nil, initErr
			}
			return nil, fmt.Errorf("enginekit.ProcessPool: start aborted during init for %q", key)
		}
		handle.Meta = meta
	}

	rec := &poolRecord{handle: handle}
	p.mu.Lock()
	if p.disposed || flight.isCancelled() {
		p.mu.Unlock()
		handle.MarkClosed(errors.New("pool_disposed"))
		p.killBestEffort(proc)
		return nil, errors.New("enginekit.ProcessPool start aborted")
	}
	p.entries[key] = rec
	p.mu.Unlock()

	rec.mu.Lock()
	p.scheduleIdleLocked(rec)
	rec.mu.Unlock()
	return rec, nil
}

func (f *poolInFlight) isCancelled() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cancelled
}

func (p *ProcessPool) isAborted(flight *poolInFlight) bool {
	p.mu.Lock()
	disp := p.disposed
	p.mu.Unlock()
	return disp || flight.isCancelled()
}

func (p *ProcessPool) scheduleIdleLocked(rec *poolRecord) {
	stopIdleTimerLocked(rec)
	if rec.retired || p.idleTimeout <= 0 || rec.leases > 0 {
		return
	}
	key := rec.handle.Key
	rec.idleTimer = time.AfterFunc(p.idleTimeout, func() {
		rec.mu.Lock()
		empty := !rec.retired && rec.leases == 0
		rec.mu.Unlock()
		if !empty {
			return
		}
		p.mu.Lock()
		same := p.entries[key] == rec
		p.mu.Unlock()
		if same {
			p.Retire(key, "idle_timeout")
		}
	})
}

func stopIdleTimerLocked(rec *poolRecord) {
	if rec.idleTimer != nil {
		rec.idleTimer.Stop()
		rec.idleTimer = nil
	}
}

func (p *ProcessPool) teardownRecord(rec *poolRecord, reason string, shouldKill bool) {
	rec.mu.Lock()
	if rec.retired {
		rec.mu.Unlock()
		return
	}
	rec.retired = true
	stopIdleTimerLocked(rec)
	handle := rec.handle
	rec.mu.Unlock()

	if p.onRetire != nil {
		p.onRetire(handle, reason)
	}
	handle.MarkClosed(errors.New(reason))
	if shouldKill {
		p.stopGracefullyThenKill(handle)
	}
}

func (p *ProcessPool) stopGracefullyThenKill(handle *ProcessHandle) {
	if handle == nil || handle.Proc == nil {
		return
	}
	// Terminate 负责优雅关闭 stdin、发终止信号并在宽限后升级强杀，已退出时安全忽略错误。
	_ = handle.Proc.Terminate(p.gracefulStopWait)
}

func (p *ProcessPool) killBestEffort(proc Process) {
	if proc == nil {
		return
	}
	// 退休或失败清理阶段强杀子进程，已提前退出时安全忽略错误。
	_ = proc.Kill()
}

// RequestTracker 管理活跃请求/回合的取消上下文，支持按 requestID、sessionID 或全量幂等中止。
type RequestTracker struct {
	mu      sync.Mutex
	entries map[string]trackedRequest
}

type trackedRequest struct {
	sessionID string
	cancel    context.CancelFunc
}

// NewRequestTracker 创建请求/回合生命周期追踪器。
func NewRequestTracker() *RequestTracker {
	return &RequestTracker{entries: make(map[string]trackedRequest)}
}

// Register 注册新的活跃请求并返回派生 context 与幂等注销函数。
func (t *RequestTracker) Register(parent context.Context, reqID, sessionID string) (context.Context, func(), error) {
	if reqID == "" {
		return nil, nil, errors.New("enginekit.RequestTracker.Register requires non-empty reqID")
	}
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	t.mu.Lock()
	if _, exists := t.entries[reqID]; exists {
		t.mu.Unlock()
		cancel()
		return nil, nil, fmt.Errorf("enginekit.RequestTracker: duplicate active request %q", reqID)
	}
	t.entries[reqID] = trackedRequest{sessionID: sessionID, cancel: cancel}
	t.mu.Unlock()

	var once sync.Once
	return ctx, func() {
		once.Do(func() {
			t.mu.Lock()
			delete(t.entries, reqID)
			t.mu.Unlock()
			cancel()
		})
	}, nil
}

// Cancel 取消指定 reqID 的活跃请求，返回是否命中。
func (t *RequestTracker) Cancel(reqID string) bool {
	t.mu.Lock()
	entry, ok := t.entries[reqID]
	t.mu.Unlock()
	if ok && entry.cancel != nil {
		entry.cancel()
	}
	return ok
}

// CancelSession 取消归属指定 sessionID 的全部活跃请求，返回取消数量。
func (t *RequestTracker) CancelSession(sessionID string) int {
	if sessionID == "" {
		return 0
	}
	t.mu.Lock()
	var cancels []context.CancelFunc
	for _, entry := range t.entries {
		if entry.sessionID == sessionID && entry.cancel != nil {
			cancels = append(cancels, entry.cancel)
		}
	}
	t.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
	return len(cancels)
}

// CancelAll 取消所有活跃请求。
func (t *RequestTracker) CancelAll() {
	t.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(t.entries))
	for _, entry := range t.entries {
		if entry.cancel != nil {
			cancels = append(cancels, entry.cancel)
		}
	}
	t.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
}

// Count 返回当前活跃请求总数。
func (t *RequestTracker) Count() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.entries)
}
