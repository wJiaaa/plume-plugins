// pool_lifecycle.go 实现 ProcessPool 内部单飞启动/空闲回收/强杀流程与 RequestTracker 请求生命周期追踪器。
package enginekit

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func (p *ProcessPool) runFlight(key string, spawnReq pluginsdk.ProcessSpawnRequest, initFn ProcessInitFunc, flight *poolInFlight) {
	defer func() {
		if flight.startCancel != nil {
			flight.startCancel()
		}
	}()
	rec, err := p.startProcess(flight.startCtx, key, spawnReq, initFn, flight)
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
		pid         string
		cancelStart context.CancelFunc
	)
	p.mu.Lock()
	flight.mu.Lock()
	flight.waiters--
	if flight.waiters <= 0 && !flight.cancelled {
		flight.cancelled = true
		abort = true
		pid = flight.procID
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
		if pid != "" {
			p.killBestEffort(pid)
		}
	}
}

func (p *ProcessPool) startProcess(
	ctx context.Context,
	key string,
	spawnReq pluginsdk.ProcessSpawnRequest,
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

	reqCopy := spawnReq
	reqCopy.Args = StripDangerousCLIArgs(spawnReq.Args)
	spawnedAt := time.Now()
	spawned, err := p.bridge.Spawn(ctx, reqCopy)
	if err != nil {
		return nil, err
	}
	flight.mu.Lock()
	flight.procID = spawned.ProcID
	flight.mu.Unlock()
	if p.isAborted(flight) {
		p.killBestEffort(spawned.ProcID)
		return nil, fmt.Errorf("enginekit.ProcessPool: start cancelled after spawn for %q", key)
	}

	handle := &ProcessHandle{
		Key:         key,
		ProcID:      spawned.ProcID,
		PID:         spawned.PID,
		ResolvedCWD: spawned.ResolvedCWD,
		TempDir:     spawned.TempDir,
		SpawnedAt:   spawnedAt,
		closedCh:    make(chan struct{}),
	}
	if initFn != nil {
		meta, initErr := initFn(ctx, handle)
		if initErr != nil || p.isAborted(flight) || handle.IsClosed() {
			handle.MarkClosed(initErr)
			p.killBestEffort(spawned.ProcID)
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
		p.killBestEffort(spawned.ProcID)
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
	cctx, ccancel := context.WithTimeout(context.Background(), p.gracefulStopWait)
	// 关闭 stdin 属优雅通知，进程已退出时忽略错误。
	_ = p.bridge.CloseStdin(cctx, handle.ProcID)
	ccancel()
	p.killBestEffort(handle.ProcID)
}

func (p *ProcessPool) killBestEffort(procID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	// 退休或失败清理阶段强杀子进程，进程已提前退出时安全忽略错误。
	_, _ = p.bridge.Kill(ctx, procID, true)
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
