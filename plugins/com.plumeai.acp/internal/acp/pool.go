// pool.go 实现共享 ACP 常驻子进程池对外 API：
// 危险参数剥离、同 profileKey 并发去重（singleflight）、会话路由注册与退休关闭。
package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	defaultMaxConcurrentStarts = 2
	defaultIdleTimeout         = 5 * time.Minute
)

var dangerousApprovalValues = map[string]bool{
	"yolo":      true,
	"auto_edit": true,
}

// StripDangerousArgs 剥离所有绕过权限审批的危险 CLI 参数（含分离形式的紧随值），不修改原切片。
func StripDangerousArgs(args []string) []string {
	if len(args) == 0 {
		return []string{}
	}
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		raw := args[i]
		lower := strings.ToLower(strings.TrimSpace(raw))
		if lower == "--dangerously-skip-permissions" || strings.HasPrefix(lower, "--dangerously-skip-permissions=") {
			continue
		}
		if lower == "--yolo" || strings.HasPrefix(lower, "--yolo=") {
			continue
		}
		if strings.HasPrefix(lower, "--approval-mode=") {
			val := strings.TrimSpace(strings.TrimPrefix(lower, "--approval-mode="))
			if dangerousApprovalValues[val] {
				continue
			}
			out = append(out, raw)
			continue
		}
		if lower == "--approval-mode" {
			if i+1 < len(args) && dangerousApprovalValues[strings.ToLower(strings.TrimSpace(args[i+1]))] {
				i++
				continue
			}
			out = append(out, raw)
			continue
		}
		out = append(out, raw)
	}
	return out
}

// SessionHandlers 描述单个原生会话的独立事件路由回调。
type SessionHandlers struct {
	OnSessionUpdate func(update RawSessionUpdate)
	OnPermission    func(ctx context.Context, req PermissionRequest) PermissionOutcome
	OnElicitation   func(ctx context.Context, req ElicitationRequest) ElicitationResult
	OnNotification  func(method string, params json.RawMessage)
}

// AcquireOptions 配置共享进程池获取/拉起参数。
type AcquireOptions struct {
	ProfileKey              string
	Dialect                 DialectBridge
	LaunchSpec              LaunchSpec
	ClientName              string
	ClientVersion           string
	InitTimeout             time.Duration
	RPCTimeout              time.Duration
	MaxLineBytes            int
	OnStderr                func(string)
	OnProtocolError         func(error, string)
	OnUnroutedSessionUpdate func(sessionID string, update RawSessionUpdate)
}

// SharedServerEntry 表示一条初始化完成的共享 ACP 常驻连接。
type SharedServerEntry struct {
	ProfileKey   string
	ProcID       string
	PID          int
	ResolvedCWD  string
	TempDir      string
	SpawnedAt    time.Time
	MCPReadyOnce sync.Once
	RPC          *RPCClient
	Connection   *Connection
	InitResult   InitializeResult
	Dialect      DialectBridge
}

// PoolOptions 配置 SharedServerPool 的并发与空闲参数。
type PoolOptions struct {
	Bridge              StdioBridge
	MaxConcurrentStarts int
	IdleTimeout         time.Duration
	OnServerRetired     func(profileKey, reason string)
}

type serverRecord struct {
	entry         *SharedServerEntry
	mu            sync.Mutex
	sessions      map[string]*sessionSlot
	creatingCount int
	earlyOrder    []string
	earlyUpdates  map[string][]RawSessionUpdate
	idleTimer     *time.Timer
	retired       bool
}

type inFlightStart struct {
	done        chan struct{}
	rec         *serverRecord
	err         error
	mu          sync.Mutex
	cancelled   bool
	waiters     int
	procID      string
	startCtx    context.Context
	startCancel context.CancelFunc
}

// SharedServerPool 管理按 profileKey 复用的常驻 ACP 子进程集合。
type SharedServerPool struct {
	bridge          StdioBridge
	idleTimeout     time.Duration
	onServerRetired func(profileKey, reason string)
	startSem        chan struct{}

	mu       sync.Mutex
	entries  map[string]*serverRecord
	starting map[string]*inFlightStart
	disposed bool
	dispCh   chan struct{}
}

// NewSharedServerPool 创建通用共享 ACP 子进程池。
func NewSharedServerPool(opts PoolOptions) (*SharedServerPool, error) {
	if opts.Bridge == nil {
		return nil, errors.New("acp.NewSharedServerPool requires Bridge")
	}
	maxStarts := opts.MaxConcurrentStarts
	if maxStarts <= 0 {
		maxStarts = defaultMaxConcurrentStarts
	}
	idle := opts.IdleTimeout
	if idle == 0 {
		idle = defaultIdleTimeout
	}
	return &SharedServerPool{
		bridge:          opts.Bridge,
		idleTimeout:     idle,
		onServerRetired: opts.OnServerRetired,
		startSem:        make(chan struct{}, maxStarts),
		entries:         make(map[string]*serverRecord),
		starting:        make(map[string]*inFlightStart),
		dispCh:          make(chan struct{}),
	}, nil
}

// Get 返回指定 profileKey 当前活跃的共享连接（若不存在或已关闭则返回 nil）。
func (p *SharedServerPool) Get(profileKey string) *SharedServerEntry {
	p.mu.Lock()
	rec := p.entries[profileKey]
	p.mu.Unlock()
	if rec == nil {
		return nil
	}
	rec.mu.Lock()
	retired := rec.retired
	rec.mu.Unlock()
	if retired || rec.entry.RPC.IsClosed() {
		return nil
	}
	return rec.entry
}

// Size 返回当前连接池中活跃的 profileKey 数量。
func (p *SharedServerPool) Size() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.entries)
}

// ActiveSessionCount 返回指定 profileKey 当前挂载的会话路由数。
func (p *SharedServerPool) ActiveSessionCount(profileKey string) int {
	p.mu.Lock()
	rec := p.entries[profileKey]
	p.mu.Unlock()
	if rec == nil {
		return 0
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return len(rec.sessions)
}

// Acquire 获取或拉起 profileKey 对应的共享 ACP 常驻进程（同 key 并发去重）。
func (p *SharedServerPool) Acquire(ctx context.Context, opts AcquireOptions) (*SharedServerEntry, error) {
	if opts.ProfileKey == "" {
		return nil, errors.New("SharedServerPool.Acquire requires ProfileKey")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	p.mu.Lock()
	if p.disposed {
		p.mu.Unlock()
		return nil, errors.New("SharedServerPool has been disposed")
	}
	if existing := p.entries[opts.ProfileKey]; existing != nil {
		existing.mu.Lock()
		alive := !existing.retired && !existing.entry.RPC.IsClosed()
		if alive {
			p.clearIdleTimerLocked(existing)
			if len(existing.sessions) == 0 {
				p.scheduleIdleTimerLocked(existing)
			}
		}
		existing.mu.Unlock()
		if alive {
			p.mu.Unlock()
			return existing.entry, nil
		}
		delete(p.entries, opts.ProfileKey)
	}
	if inflight := p.starting[opts.ProfileKey]; inflight != nil {
		inflight.mu.Lock()
		canJoin := !inflight.cancelled
		if canJoin {
			inflight.waiters++
		}
		inflight.mu.Unlock()
		if canJoin {
			p.mu.Unlock()
			return p.waitInFlight(ctx, opts.ProfileKey, inflight)
		}
	}

	startCtx, startCancel := context.WithCancel(context.Background())
	holder := &inFlightStart{
		done:        make(chan struct{}),
		waiters:     1,
		startCtx:    startCtx,
		startCancel: startCancel,
	}
	p.starting[opts.ProfileKey] = holder
	p.mu.Unlock()

	go p.runInFlightStart(opts, holder)
	return p.waitInFlight(ctx, opts.ProfileKey, holder)
}

// BeginSessionSetup 标记指定 profileKey 正处于建连/恢复窗口，
// 使 session/new 返回前提前到达的 session/update 先按 sessionId 有界缓存，待 RegisterSession 时严格按序回放。
func (p *SharedServerPool) BeginSessionSetup(profileKey string) func() {
	p.mu.Lock()
	rec := p.entries[profileKey]
	p.mu.Unlock()
	if rec == nil {
		return func() {}
	}
	rec.mu.Lock()
	if rec.retired || rec.entry.RPC.IsClosed() {
		rec.mu.Unlock()
		return func() {}
	}
	rec.creatingCount++
	p.clearIdleTimerLocked(rec)
	rec.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			rec.mu.Lock()
			if rec.creatingCount > 0 {
				rec.creatingCount--
			}
			if rec.creatingCount == 0 {
				clear(rec.earlyUpdates)
				rec.earlyOrder = nil
				if !rec.retired && !rec.entry.RPC.IsClosed() && len(rec.sessions) == 0 {
					p.scheduleIdleTimerLocked(rec)
				}
			}
			rec.mu.Unlock()
		})
	}
}

// RegisterSession 为指定 profileKey 下的 sessionId 注册独立路由处理器，回放建连期缓存事件并返回幂等注销函数。
func (p *SharedServerPool) RegisterSession(profileKey, sessionID string, handlers SessionHandlers) (func(), error) {
	if sessionID == "" {
		return nil, errors.New("RegisterSession requires a non-empty sessionID")
	}
	p.mu.Lock()
	rec := p.entries[profileKey]
	p.mu.Unlock()
	if rec == nil {
		return nil, fmt.Errorf("no active shared ACP server for profileKey %q", profileKey)
	}
	rec.mu.Lock()
	if rec.retired || rec.entry.RPC.IsClosed() {
		rec.mu.Unlock()
		return nil, fmt.Errorf("no active shared ACP server for profileKey %q", profileKey)
	}
	p.clearIdleTimerLocked(rec)
	buffered := popEarlyUpdatesLocked(rec, sessionID)
	slot := &sessionSlot{
		handlers:  handlers,
		replaying: len(buffered) > 0,
	}
	rec.sessions[sessionID] = slot
	rec.mu.Unlock()

	if len(buffered) > 0 {
		replaySessionSlotUpdates(rec, slot, buffered)
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			rec.mu.Lock()
			if rec.sessions[sessionID] == slot {
				delete(rec.sessions, sessionID)
			}
			if !rec.retired && !rec.entry.RPC.IsClosed() && len(rec.sessions) == 0 && rec.creatingCount == 0 {
				p.scheduleIdleTimerLocked(rec)
			}
			rec.mu.Unlock()
		})
	}, nil
}

// Retire 强杀并退休指定 profileKey 的共享进程（含正在启动中的进程）。
func (p *SharedServerPool) Retire(profileKey, reason string) {
	if reason == "" {
		reason = "retired"
	}
	p.mu.Lock()
	inflight := p.starting[profileKey]
	if inflight != nil {
		delete(p.starting, profileKey)
	}
	rec := p.entries[profileKey]
	if rec != nil {
		delete(p.entries, profileKey)
	}
	p.mu.Unlock()

	if inflight != nil {
		inflight.mu.Lock()
		inflight.cancelled = true
		pid := inflight.procID
		cancelStart := inflight.startCancel
		inflight.mu.Unlock()
		if cancelStart != nil {
			cancelStart()
		}
		if pid != "" {
			p.killBestEffort(pid)
		}
	}
	if rec != nil {
		p.teardownRecord(rec, reason, true)
	}
}

// DisposeAll 关闭整个连接池并强杀全部活跃及启动中的子进程。
func (p *SharedServerPool) DisposeAll() {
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
	p.mu.Unlock()

	var wg sync.WaitGroup
	for _, key := range keys {
		k := key
		wg.Add(1)
		go func() {
			defer wg.Done()
			p.Retire(k, "pool_disposed")
		}()
	}
	wg.Wait()
}
