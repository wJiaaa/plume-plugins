// pool.go 定义直跑外部 CLI 进程池对外 API 与进程句柄：
// 支持按 key 单飞去重启动、租约保活、空闲回收、优雅/强制退休与全量释放。
package enginekit

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

const (
	defaultMaxConcurrentStarts = 2
	defaultPoolIdleTimeout     = 5 * time.Minute
	// defaultGracefulStopWait 严格小于宿主 process_staging.go 的 1s 退出宽限，确保退休时来得及收尾。
	defaultGracefulStopWait = 500 * time.Millisecond
)

// ProcessHandle 表示进程池托管的单个已初始化直跑子进程句柄。
type ProcessHandle struct {
	Key         string
	Proc        Process
	PID         int
	ResolvedCWD string
	TempDir     string
	SpawnedAt   time.Time
	Meta        any

	mu       sync.Mutex
	closed   bool
	closeErr error
	closedCh chan struct{}
}

// Closed 返回子进程标记退出或退休时关闭的只读信号通道。
func (h *ProcessHandle) Closed() <-chan struct{} { return h.closedCh }

// IsClosed 报告该子进程句柄是否已退出或被退休。
func (h *ProcessHandle) IsClosed() bool {
	if h == nil {
		return true
	}
	h.mu.Lock()
	c := h.closed
	h.mu.Unlock()
	return c
}

// CloseErr 返回子进程关闭或退休时记录的错误原因。
func (h *ProcessHandle) CloseErr() error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	err := h.closeErr
	h.mu.Unlock()
	return err
}

// MarkClosed 幂等标记句柄已退出并唤醒全部等待方。
func (h *ProcessHandle) MarkClosed(err error) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return false
	}
	h.closed = true
	h.closeErr = err
	close(h.closedCh)
	h.mu.Unlock()
	return true
}

// ProcessInitFunc 在进程启动成功后执行协议握手或初始化，返回自定义运行态对象存入 ProcessHandle.Meta。
type ProcessInitFunc func(ctx context.Context, handle *ProcessHandle) (any, error)

// ProcessRetireFunc 在进程被退休或退出清理时回调，用于释放协议连接或反注册资源。
type ProcessRetireFunc func(handle *ProcessHandle, reason string)

// ProcessPoolOptions 配置 ProcessPool 的启动器、并发度与超时策略。
type ProcessPoolOptions struct {
	Spawn               func(context.Context, ProcessSpec) (Process, error)
	MaxConcurrentStarts int
	IdleTimeout         time.Duration
	DisableIdleTimeout  bool
	GracefulStopWait    time.Duration
	OnRetire            ProcessRetireFunc
}

type poolRecord struct {
	handle    *ProcessHandle
	mu        sync.Mutex
	leases    int
	idleTimer *time.Timer
	retired   bool
}

type poolInFlight struct {
	done        chan struct{}
	rec         *poolRecord
	err         error
	mu          sync.Mutex
	cancelled   bool
	waiters     int
	proc        Process
	startCtx    context.Context
	startCancel context.CancelFunc
}

// ProcessPool 管理按 key 复用的直跑子进程池，提供并发安全单飞启动与租约保活。
type ProcessPool struct {
	spawn            func(context.Context, ProcessSpec) (Process, error)
	idleTimeout      time.Duration
	gracefulStopWait time.Duration
	onRetire         ProcessRetireFunc
	startSem         chan struct{}

	mu       sync.Mutex
	entries  map[string]*poolRecord
	starting map[string]*poolInFlight
	retiring map[string]chan struct{}
	disposed bool
	dispCh   chan struct{}
}

// NewProcessPool 创建通用直跑子进程池；未提供 Spawn 时默认使用 SpawnDirectProcess。
func NewProcessPool(opts ProcessPoolOptions) (*ProcessPool, error) {
	spawnFn := opts.Spawn
	if spawnFn == nil {
		spawnFn = SpawnDirectProcess
	}
	maxStarts := opts.MaxConcurrentStarts
	if maxStarts <= 0 {
		maxStarts = defaultMaxConcurrentStarts
	}
	idle := opts.IdleTimeout
	if opts.DisableIdleTimeout {
		idle = 0
	} else if idle == 0 {
		idle = defaultPoolIdleTimeout
	}
	graceful := opts.GracefulStopWait
	if graceful <= 0 {
		graceful = defaultGracefulStopWait
	}
	return &ProcessPool{
		spawn:            spawnFn,
		idleTimeout:      idle,
		gracefulStopWait: graceful,
		onRetire:         opts.OnRetire,
		startSem:         make(chan struct{}, maxStarts),
		entries:          make(map[string]*poolRecord),
		starting:         make(map[string]*poolInFlight),
		retiring:         make(map[string]chan struct{}),
		dispCh:           make(chan struct{}),
	}, nil
}

// Acquire 获取或单飞启动 key 对应的直跑子进程句柄；同一 key 并发调用将共享启动过程。
func (p *ProcessPool) Acquire(
	ctx context.Context,
	key string,
	spec ProcessSpec,
	initFn ProcessInitFunc,
) (*ProcessHandle, error) {
	if key == "" {
		return nil, errors.New("enginekit.ProcessPool.Acquire requires non-empty key")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var flight *poolInFlight
	for {
		p.mu.Lock()
		if p.disposed {
			p.mu.Unlock()
			return nil, errors.New("enginekit.ProcessPool has been disposed")
		}
		// 若同 key 旧实例仍在退休等待退出，必须先等待旧进程真实退出后再放行新启动，防止并发争抢配置/锁文件。
		if waitRetire := p.retiring[key]; waitRetire != nil {
			p.mu.Unlock()
			select {
			case <-waitRetire:
				continue
			case <-p.dispCh:
				return nil, errors.New("enginekit.ProcessPool has been disposed")
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if existing := p.entries[key]; existing != nil {
			existing.mu.Lock()
			alive := !existing.retired && !existing.handle.IsClosed()
			if alive && existing.leases == 0 {
				p.scheduleIdleLocked(existing)
			}
			existing.mu.Unlock()
			if alive {
				p.mu.Unlock()
				return existing.handle, nil
			}
			delete(p.entries, key)
		}
		if existingFlight := p.starting[key]; existingFlight != nil {
			existingFlight.mu.Lock()
			canJoin := !existingFlight.cancelled
			if canJoin {
				existingFlight.waiters++
			}
			existingFlight.mu.Unlock()
			if canJoin {
				p.mu.Unlock()
				return p.waitFlight(ctx, key, existingFlight)
			}
		}

		startCtx, startCancel := context.WithCancel(context.Background())
		flight = &poolInFlight{
			done:        make(chan struct{}),
			waiters:     1,
			startCtx:    startCtx,
			startCancel: startCancel,
		}
		p.starting[key] = flight
		p.mu.Unlock()
		break
	}

	go p.runFlight(key, spec, initFn, flight)
	return p.waitFlight(ctx, key, flight)
}

// AcquireLease 为指定 key 增加活跃租约计数并暂停空闲回收，返回幂等释放函数。
func (p *ProcessPool) AcquireLease(key string) (func(), error) {
	p.mu.Lock()
	rec := p.entries[key]
	p.mu.Unlock()
	if rec == nil {
		return nil, fmt.Errorf("enginekit.ProcessPool: no active process for key %q", key)
	}
	rec.mu.Lock()
	if rec.retired || rec.handle.IsClosed() {
		rec.mu.Unlock()
		return nil, fmt.Errorf("enginekit.ProcessPool: process for key %q is closed", key)
	}
	rec.leases++
	stopIdleTimerLocked(rec)
	rec.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			rec.mu.Lock()
			if rec.leases > 0 {
				rec.leases--
			}
			if rec.leases == 0 && !rec.retired && !rec.handle.IsClosed() {
				p.scheduleIdleLocked(rec)
			}
			rec.mu.Unlock()
		})
	}, nil
}

// Get 返回指定 key 当前活跃的进程句柄，不存在或已关闭则返回 nil。
func (p *ProcessPool) Get(key string) *ProcessHandle {
	p.mu.Lock()
	rec := p.entries[key]
	p.mu.Unlock()
	if rec == nil {
		return nil
	}
	rec.mu.Lock()
	retired := rec.retired
	rec.mu.Unlock()
	if retired || rec.handle.IsClosed() {
		return nil
	}
	return rec.handle
}

// Size 返回当前活跃进程数量。
func (p *ProcessPool) Size() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.entries)
}

// LeaseCount 返回指定 key 当前持有的租约数。
func (p *ProcessPool) LeaseCount(key string) int {
	p.mu.Lock()
	rec := p.entries[key]
	p.mu.Unlock()
	if rec == nil {
		return 0
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.leases
}

// NotifyExited 在底层子进程自行退出时由外部协议层调用，摘除匹配句柄并触发 OnRetire。
func (p *ProcessPool) NotifyExited(key string, proc Process, reason string, err error) {
	p.mu.Lock()
	rec := p.entries[key]
	if rec != nil && (proc == nil || rec.handle.Proc == proc) {
		delete(p.entries, key)
	} else {
		rec = nil
	}
	p.mu.Unlock()
	if rec != nil {
		rec.handle.MarkClosed(err)
		p.teardownRecord(rec, reason, false)
	}
}

// Retire 优雅关闭并退休指定 key 的活跃或在途启动进程，并在旧实例真实退出后才放行同 key 的新 Acquire。
func (p *ProcessPool) Retire(key, reason string) {
	if reason == "" {
		reason = "retired"
	}
	p.mu.Lock()
	flight := p.starting[key]
	if flight != nil {
		delete(p.starting, key)
	}
	rec := p.entries[key]
	if rec != nil {
		delete(p.entries, key)
	}
	var prevRetire, myRetire chan struct{}
	if flight != nil || rec != nil {
		prevRetire = p.retiring[key]
		myRetire = make(chan struct{})
		p.retiring[key] = myRetire
	}
	p.mu.Unlock()

	if myRetire != nil {
		defer func() {
			p.mu.Lock()
			if p.retiring[key] == myRetire {
				delete(p.retiring, key)
			}
			p.mu.Unlock()
			close(myRetire)
		}()
	}
	if prevRetire != nil {
		<-prevRetire
	}

	if flight != nil {
		flight.mu.Lock()
		flight.cancelled = true
		proc := flight.proc
		cancelStart := flight.startCancel
		flight.mu.Unlock()
		if cancelStart != nil {
			cancelStart()
		}
		if proc != nil {
			p.killBestEffort(proc)
		}
		// 等待在途启动协程完成取消清理与进程强杀，避免旧 spawn 残留与新 Acquire 并存。
		<-flight.done
	}
	if rec != nil {
		p.teardownRecord(rec, reason, true)
	}
}

// DisposeAll 关闭整个进程池并回收全部活跃、启动中与退休中的直跑子进程。
func (p *ProcessPool) DisposeAll() {
	p.mu.Lock()
	if !p.disposed {
		p.disposed = true
		close(p.dispCh)
	}
	keys := make([]string, 0, len(p.entries)+len(p.starting))
	seen := make(map[string]bool)
	for k := range p.entries {
		keys = append(keys, k)
		seen[k] = true
	}
	for k := range p.starting {
		if !seen[k] {
			keys = append(keys, k)
		}
	}
	inFlightRetires := make([]chan struct{}, 0, len(p.retiring))
	for _, ch := range p.retiring {
		inFlightRetires = append(inFlightRetires, ch)
	}
	p.mu.Unlock()

	var wg sync.WaitGroup
	for _, k := range keys {
		key := k
		wg.Add(1)
		go func() {
			defer wg.Done()
			p.Retire(key, "pool_disposed")
		}()
	}
	wg.Wait()
	for _, ch := range inFlightRetires {
		<-ch
	}
}
