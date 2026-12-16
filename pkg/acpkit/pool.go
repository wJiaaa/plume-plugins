// pool.go 实现构建在 enginekit.ProcessPool 之上的共享 ACP 服务器连接池生命周期管理：
// 按 profileKey 单飞复用直跑子进程、建连窗口租约保活、会话预注册/阶段切换与会话关闭/删除联动清理。
package acpkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

const (
	defaultPoolInitTimeout = 30 * time.Second
	maxTrackedClosedIDs    = 128
)

// SessionPhase 标识会话当前处于实时执行期（live）、历史回放期（replaying）还是回合外空闲期（idle）。
type SessionPhase string

const (
	SessionPhaseLive      SessionPhase = "live"
	SessionPhaseReplaying SessionPhase = "replaying"
	SessionPhaseIdle      SessionPhase = "idle"
)

// SessionHandlers 描述绑定到共享 ACP 服务器上单个 sessionId 的入站处理器集合。
type SessionHandlers struct {
	OnSessionUpdate       func(update RawSessionUpdate)
	OnChildSessionUpdate  func(childSessionID, label string, update RawSessionUpdate)
	OnPermission          func(ctx context.Context, req PermissionRequest) PermissionOutcome
	OnElicitation         func(ctx context.Context, req ElicitationRequest) ElicitationResult
	OnElicitationComplete func(notif ElicitationCompleteNotification)
	OnNotification        func(method string, params json.RawMessage)
	OnOversizedToolCall   func(toolCallID string)
	OnClose               func(CloseInfo)
}

// PoolOptions 配置 SharedServerPool。
type PoolOptions struct {
	Spawn               func(context.Context, enginekit.ProcessSpec) (enginekit.Process, error)
	Dialect             Dialect
	ClientInfo          ClientInfo
	ClientCapabilities  *ClientCapabilities
	MaxConcurrentStarts int
	IdleTimeout         time.Duration
	DisableIdleTimeout  bool
	GracefulStopWait    time.Duration
	InitTimeout         time.Duration
	MaxNDJSONLineBytes  int
	WireLogMaxBytes     int
	OnStderr            func(profileKey, chunk string)
	OnProtocolError     func(profileKey string, err error, rawLine string)
	OnRetire            func(profileKey, reason string)
}

// SharedServerEntry 暴露已初始化共享 ACP 连接与底层直跑进程信息的只读视图。
type SharedServerEntry struct {
	ProfileKey string
	PID        int
	TempDir    string
	Conn       *Connection
	InitResult InitializeResult
}

type taggedSessionUpdate struct {
	update    RawSessionUpdate
	replaying bool
	idle      bool
	createdAt time.Time
}

type childSessionRoute struct {
	parentSessionID string
	label           string
}

type sessionSlot struct {
	handlers      SessionHandlers
	phase         SessionPhase
	draining      bool
	pending       []taggedSessionUpdate
	replayedUsage RawSessionUpdate
	releaseLease  func()
}

type serverState struct {
	profileKey string
	conn       *Connection
	initResult InitializeResult

	mu              sync.Mutex
	retired         bool
	inFlightCreates int
	sessions        map[string]*sessionSlot
	childToParent   map[string]childSessionRoute
	closedOrder     []string
	closedSet       map[string]struct{}
	early           earlyUpdateBuffer
}

// SharedServerPool 基于 enginekit.ProcessPool 管理长驻直跑 ACP 子进程与严格单播会话路由。
type SharedServerPool struct {
	procPool    *enginekit.ProcessPool
	dialect     Dialect
	clientInfo  ClientInfo
	clientCaps  *ClientCapabilities
	initTimeout time.Duration
	maxLine     int
	wireLogMax  int
	onStderr    func(profileKey, chunk string)
	onProtoErr  func(profileKey string, err error, rawLine string)
	onRetire    func(profileKey, reason string)
}

// NewSharedServerPool 创建共享 ACP 服务器连接池；未提供 Spawn 时默认使用 enginekit.SpawnDirectProcess。
func NewSharedServerPool(opts PoolOptions) (*SharedServerPool, error) {
	dialect := opts.Dialect
	if dialect == nil {
		dialect = BaseDialect{}
	}
	initTimeout := opts.InitTimeout
	if initTimeout <= 0 {
		initTimeout = defaultPoolInitTimeout
	}
	sp := &SharedServerPool{
		dialect:     dialect,
		clientInfo:  opts.ClientInfo,
		clientCaps:  opts.ClientCapabilities,
		initTimeout: initTimeout,
		maxLine:     opts.MaxNDJSONLineBytes,
		wireLogMax:  opts.WireLogMaxBytes,
		onStderr:    opts.OnStderr,
		onProtoErr:  opts.OnProtocolError,
		onRetire:    opts.OnRetire,
	}
	pp, err := enginekit.NewProcessPool(enginekit.ProcessPoolOptions{
		Spawn:               opts.Spawn,
		MaxConcurrentStarts: opts.MaxConcurrentStarts,
		IdleTimeout:         opts.IdleTimeout,
		DisableIdleTimeout:  opts.DisableIdleTimeout,
		GracefulStopWait:    opts.GracefulStopWait,
		OnRetire:            sp.handleProcessRetire,
	})
	if err != nil {
		return nil, err
	}
	sp.procPool = pp
	return sp, nil
}

// Acquire 获取或单飞启动指定 profileKey 的共享直跑 ACP 连接。
func (p *SharedServerPool) Acquire(ctx context.Context, profileKey string, spec enginekit.ProcessSpec) (*SharedServerEntry, error) {
	if profileKey == "" {
		return nil, errors.New("acpkit.SharedServerPool.Acquire requires profileKey")
	}
	handle, err := p.procPool.Acquire(ctx, profileKey, spec, func(initCtx context.Context, h *enginekit.ProcessHandle) (any, error) {
		return p.initServerState(initCtx, profileKey, h)
	})
	if err != nil {
		return nil, err
	}
	st, ok := handle.Meta.(*serverState)
	if !ok || st == nil {
		return nil, fmt.Errorf("acpkit.SharedServerPool: missing server state for %q", profileKey)
	}
	return newSharedEntry(profileKey, handle, st), nil
}

func (p *SharedServerPool) initServerState(initCtx context.Context, profileKey string, h *enginekit.ProcessHandle) (*serverState, error) {
	st := &serverState{
		profileKey:    profileKey,
		sessions:      make(map[string]*sessionSlot),
		childToParent: make(map[string]childSessionRoute),
		closedSet:     make(map[string]struct{}),
	}
	rpcClient, err := NewRPCClient(RPCClientOptions{
		Process:      h.Proc,
		MaxLineBytes: p.maxLine,
		OnStderr: func(chunk string) {
			if p.onStderr != nil {
				p.onStderr(profileKey, chunk)
			}
		},
		OnProtocolError: func(perr error, raw string) {
			if p.onProtoErr != nil {
				p.onProtoErr(profileKey, perr, raw)
			}
		},
		OnClose: func(info CloseInfo) { p.handleServerClosed(st, h.Proc, info) },
	})
	if err != nil {
		return nil, err
	}
	conn, err := NewConnection(ConnectionOptions{
		RPC:                rpcClient,
		Dialect:            p.dialect,
		ClientInfo:         p.clientInfo,
		ClientCapabilities: p.clientCaps,
		WireLogMaxBytes:    p.wireLogMax,
		Handlers: ConnectionHandlers{
			OnSessionUpdate:       st.dispatchSessionUpdate,
			OnPermission:          st.dispatchPermission,
			OnElicitation:         st.dispatchElicitation,
			OnElicitationComplete: st.dispatchElicitationComplete,
			OnNotification:        st.dispatchNotification,
			OnOversizedToolCall:   st.dispatchOversizedToolCall,
		},
	})
	if err != nil {
		rpcClient.Dispose("connection_init_failed", err)
		return nil, err
	}
	conn.setSessionCleanupHook(st.cleanupClosedSession)
	st.conn = conn
	res, err := conn.Initialize(initCtx, p.initTimeout)
	if err != nil {
		conn.Dispose("initialize_failed", err)
		return nil, err
	}
	st.initResult = res
	return st, nil
}

// BeginSessionSetup 在调用 session/new 或恢复会话前持有进程池租约并开启早期更新创建窗口，
// 既防止建连窗口触发空闲回收，又将 earlyUpdateBuffer 限制在合法创建窗口内。
func (p *SharedServerPool) BeginSessionSetup(profileKey string) (func(), error) {
	releaseLease, err := p.procPool.AcquireLease(profileKey)
	if err != nil {
		return nil, err
	}
	_, st := p.activeState(profileKey)
	if st != nil {
		st.mu.Lock()
		st.inFlightCreates++
		st.mu.Unlock()
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			if st != nil {
				st.mu.Lock()
				if st.inFlightCreates > 0 {
					st.inFlightCreates--
				}
				st.mu.Unlock()
			}
			releaseLease()
		})
	}, nil
}

// RegisterSession 将 sessionID 以 live 阶段绑定至共享服务器路由表，并按 FIFO 顺序回放建连期已缓冲的早期更新。
func (p *SharedServerPool) RegisterSession(profileKey, sessionID string, handlers SessionHandlers) (func(), error) {
	unreg, _, err := p.PreRegisterSession(profileKey, sessionID, handlers, SessionPhaseLive)
	return unreg, err
}

// PreRegisterSession 预注册指定 sessionID 并指定初始阶段（如恢复会话前先设为 SessionPhaseReplaying），
// 返回幂等注销函数与线程安全的阶段切换函数 setPhase（注销时自动清理该父会话名下全部 childSessionId 映射）。
func (p *SharedServerPool) PreRegisterSession(
	profileKey, sessionID string,
	handlers SessionHandlers,
	initialPhase SessionPhase,
) (unregister func(), setPhase func(SessionPhase), err error) {
	if sessionID == "" {
		return nil, nil, errors.New("acpkit.SharedServerPool.PreRegisterSession requires sessionID")
	}
	if initialPhase == "" {
		initialPhase = SessionPhaseLive
	}
	_, st := p.activeState(profileKey)
	if st == nil {
		return nil, nil, fmt.Errorf("acpkit.SharedServerPool: no active server for %q", profileKey)
	}
	releaseLease, err := p.procPool.AcquireLease(profileKey)
	if err != nil {
		return nil, nil, err
	}

	var leaseOnce sync.Once
	safeReleaseLease := func() {
		leaseOnce.Do(releaseLease)
	}
	slot := &sessionSlot{handlers: handlers, phase: initialPhase, releaseLease: safeReleaseLease}
	st.mu.Lock()
	if st.retired {
		st.mu.Unlock()
		safeReleaseLease()
		return nil, nil, fmt.Errorf("acpkit.SharedServerPool: server for %q already retired", profileKey)
	}
	st.clearSessionClosedLocked(sessionID)
	st.sessions[sessionID] = slot
	early := st.early.pop(sessionID, time.Now())
	if len(early) > 0 {
		// 将建连窗口缓冲的早期帧按当前注册阶段重新修正标记，防止 replaying/idle 阶段被 replaying:false 绕过。
		early = st.prepareEarlyUpdatesLocked(slot, early)
	}
	if len(early) > 0 && handlers.OnSessionUpdate != nil {
		slot.draining = true
	}
	st.mu.Unlock()

	if len(early) > 0 && handlers.OnSessionUpdate != nil {
		go st.drainSlotUpdates(slot, early)
	}

	setPhaseFn := func(next SessionPhase) {
		st.setSlotPhase(sessionID, slot, next)
	}

	var once sync.Once
	unregFn := func() {
		once.Do(func() {
			st.mu.Lock()
			if st.sessions[sessionID] == slot {
				delete(st.sessions, sessionID)
				st.purgeChildrenForParentLocked(sessionID)
				st.markSessionClosedLocked(sessionID)
			}
			st.mu.Unlock()
			safeReleaseLease()
		})
	}
	return unregFn, setPhaseFn, nil
}

// SetSessionPhase 按 sessionID 切换已注册会话槽的阶段（live / replaying / idle）；
// 从 replaying 切回 live 时自动刷出回放期合并保留的最新 usage_update。
func (p *SharedServerPool) SetSessionPhase(profileKey, sessionID string, phase SessionPhase) bool {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return false
	}
	_, st := p.activeState(profileKey)
	if st == nil {
		return false
	}
	st.mu.Lock()
	slot := st.sessions[sid]
	st.mu.Unlock()
	if slot == nil {
		return false
	}
	st.setSlotPhase(sid, slot, phase)
	return true
}

// CloseSession 通过能力门控关闭远端会话并联动清理连接池中对应会话槽、子会话与早期缓冲。
func (p *SharedServerPool) CloseSession(ctx context.Context, profileKey, sessionID string, timeout time.Duration) error {
	_, st := p.activeState(profileKey)
	if st == nil || st.conn == nil {
		return fmt.Errorf("acpkit.SharedServerPool: no active server for %q", profileKey)
	}
	return st.conn.SessionClose(ctx, sessionID, timeout)
}

// DeleteSession 通过能力门控删除远端会话并联动清理连接池中对应会话槽、子会话与早期缓冲。
func (p *SharedServerPool) DeleteSession(ctx context.Context, profileKey, sessionID string, timeout time.Duration) error {
	_, st := p.activeState(profileKey)
	if st == nil || st.conn == nil {
		return fmt.Errorf("acpkit.SharedServerPool: no active server for %q", profileKey)
	}
	return st.conn.SessionDelete(ctx, sessionID, timeout)
}

// Get 返回指定 profileKey 当前活跃的共享连接条目；不存在返回 nil。
func (p *SharedServerPool) Get(profileKey string) *SharedServerEntry {
	handle, st := p.activeState(profileKey)
	if st == nil || st.conn.IsClosed() {
		return nil
	}
	return newSharedEntry(profileKey, handle, st)
}

// Size 返回当前池中活跃的共享 ACP 服务器数量。
func (p *SharedServerPool) Size() int { return p.procPool.Size() }

// ActiveSessionCount 返回指定 profileKey 当前已注册的活跃父会话数。
func (p *SharedServerPool) ActiveSessionCount(profileKey string) int {
	_, st := p.activeState(profileKey)
	if st == nil {
		return 0
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.sessions)
}

// ActiveTurnCount 返回指定 profileKey 共享连接上当前正在执行中的活跃回合数。
func (p *SharedServerPool) ActiveTurnCount(profileKey string) int {
	_, st := p.activeState(profileKey)
	if st == nil || st.conn == nil {
		return 0
	}
	return st.conn.ActiveTurnCount()
}

// Retire 主动退休并回收指定 profileKey 的共享服务器。
func (p *SharedServerPool) Retire(profileKey, reason string) { p.procPool.Retire(profileKey, reason) }

// DisposeAll 关闭整个共享连接池并回收全部底层直跑子进程。
func (p *SharedServerPool) DisposeAll() { p.procPool.DisposeAll() }

func (p *SharedServerPool) activeState(profileKey string) (*enginekit.ProcessHandle, *serverState) {
	handle := p.procPool.Get(profileKey)
	if handle == nil {
		return nil, nil
	}
	st, _ := handle.Meta.(*serverState)
	return handle, st
}

func newSharedEntry(profileKey string, h *enginekit.ProcessHandle, st *serverState) *SharedServerEntry {
	return &SharedServerEntry{
		ProfileKey: profileKey,
		PID:        h.PID,
		TempDir:    h.TempDir,
		Conn:       st.conn,
		InitResult: st.initResult,
	}
}

func (p *SharedServerPool) handleProcessRetire(handle *enginekit.ProcessHandle, reason string) {
	if st, ok := handle.Meta.(*serverState); ok && st != nil {
		info := CloseInfo{Reason: reason, Err: handle.CloseErr()}
		st.markRetiredAndNotify(info)
		if st.conn != nil && !st.conn.IsClosed() {
			st.conn.Dispose(reason, handle.CloseErr())
		}
	}
	if p.onRetire != nil {
		p.onRetire(handle.Key, reason)
	}
}

func (p *SharedServerPool) handleServerClosed(st *serverState, proc enginekit.Process, info CloseInfo) {
	st.markRetiredAndNotify(info)
	if st.conn != nil {
		st.conn.NotifyClosed(info)
	}
	p.procPool.NotifyExited(st.profileKey, proc, info.Reason, info.Err)
}
