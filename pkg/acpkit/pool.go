// pool.go 实现构建在 enginekit.ProcessPool 之上的共享 ACP 服务器连接池与按原生会话 ID 的严格单播路由：
// 按 profileKey 单飞复用受控子进程、按 sessionId/rootSessionId/parentSessionId 单播投递通知并禁止广播串流、
// 提供建连期有界早期 session/update FIFO 回放。
package acpkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

const defaultPoolInitTimeout = 30 * time.Second

type sessionSlot struct {
	handlers  SessionHandlers
	replaying bool
	pending   []RawSessionUpdate
}

type serverState struct {
	profileKey string
	conn       *Connection
	initResult InitializeResult

	mu       sync.Mutex
	retired  bool
	sessions map[string]*sessionSlot
	early    earlyUpdateBuffer
}

// SharedServerPool 基于 enginekit.ProcessPool 管理长驻 ACP 子进程与按原生会话 ID 单播路由。
type SharedServerPool struct {
	bridge      enginekit.StdioBridge
	procPool    *enginekit.ProcessPool
	dialect     Dialect
	clientInfo  ClientInfo
	initTimeout time.Duration
	maxLine     int
	onStderr    func(profileKey, chunk string)
	onProtoErr  func(profileKey string, err error, rawLine string)
	onRetire    func(profileKey, reason string)
}

// NewSharedServerPool 创建共享 ACP 服务器连接池。
func NewSharedServerPool(opts PoolOptions) (*SharedServerPool, error) {
	if opts.Bridge == nil {
		return nil, errors.New("acpkit.NewSharedServerPool requires Bridge")
	}
	dialect := opts.Dialect
	if dialect == nil {
		dialect = BaseDialect{}
	}
	initTimeout := opts.InitTimeout
	if initTimeout <= 0 {
		initTimeout = defaultPoolInitTimeout
	}
	sp := &SharedServerPool{
		bridge:      opts.Bridge,
		dialect:     dialect,
		clientInfo:  opts.ClientInfo,
		initTimeout: initTimeout,
		maxLine:     opts.MaxNDJSONLineBytes,
		onStderr:    opts.OnStderr,
		onProtoErr:  opts.OnProtocolError,
		onRetire:    opts.OnRetire,
	}
	pp, err := enginekit.NewProcessPool(enginekit.ProcessPoolOptions{
		Bridge:              opts.Bridge,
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

// Acquire 获取或单飞启动指定 profileKey 的共享 ACP 连接，自动强制 CWDMode="isolated-empty" 与危险参数清洗。
func (p *SharedServerPool) Acquire(ctx context.Context, profileKey string, spec LaunchSpec) (*SharedServerEntry, error) {
	if profileKey == "" {
		return nil, errors.New("acpkit.SharedServerPool.Acquire requires profileKey")
	}
	spec.CWDMode = "isolated-empty"
	handle, err := p.procPool.Acquire(ctx, profileKey, spec.ToSpawnRequest(), func(initCtx context.Context, h *enginekit.ProcessHandle) (any, error) {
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
	st := &serverState{profileKey: profileKey, sessions: make(map[string]*sessionSlot)}
	rpcClient, err := NewRPCClient(RPCClientOptions{
		Bridge:       p.bridge,
		ProcID:       h.ProcID,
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
		OnClose: func(info CloseInfo) { p.handleServerClosed(st, h.ProcID, info) },
	})
	if err != nil {
		return nil, err
	}
	conn, err := NewConnection(ConnectionOptions{
		RPC:        rpcClient,
		Dialect:    p.dialect,
		ClientInfo: p.clientInfo,
		Handlers: ConnectionHandlers{
			OnSessionUpdate: st.dispatchSessionUpdate,
			OnPermission:    st.dispatchPermission,
			OnElicitation:   st.dispatchElicitation,
			OnNotification:  st.dispatchNotification,
		},
	})
	if err != nil {
		rpcClient.Dispose("connection_init_failed", err)
		return nil, err
	}
	st.conn = conn
	res, err := conn.Initialize(initCtx, p.initTimeout)
	if err != nil {
		conn.Dispose("initialize_failed", err)
		return nil, err
	}
	st.initResult = res
	return st, nil
}

// BeginSessionSetup 在调用 session/new 前持有进程池租约，防止建连窗口触发空闲回收。
func (p *SharedServerPool) BeginSessionSetup(profileKey string) (func(), error) {
	return p.procPool.AcquireLease(profileKey)
}

// RegisterSession 将 sessionID 绑定至共享服务器路由表，并严格按 FIFO 顺序回放建连期已缓冲的早期 session/update。
func (p *SharedServerPool) RegisterSession(profileKey, sessionID string, handlers SessionHandlers) (func(), error) {
	if sessionID == "" {
		return nil, errors.New("acpkit.SharedServerPool.RegisterSession requires sessionID")
	}
	_, st := p.activeState(profileKey)
	if st == nil {
		return nil, fmt.Errorf("acpkit.SharedServerPool: no active server for %q", profileKey)
	}
	releaseLease, err := p.procPool.AcquireLease(profileKey)
	if err != nil {
		return nil, err
	}

	slot := &sessionSlot{handlers: handlers}
	st.mu.Lock()
	if st.retired {
		st.mu.Unlock()
		releaseLease()
		return nil, fmt.Errorf("acpkit.SharedServerPool: server for %q already retired", profileKey)
	}
	st.sessions[sessionID] = slot
	early := st.early.pop(sessionID)
	if len(early) > 0 && handlers.OnSessionUpdate != nil {
		slot.replaying = true
	}
	st.mu.Unlock()

	if len(early) > 0 && handlers.OnSessionUpdate != nil {
		go st.replaySlotUpdates(slot, early)
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			st.mu.Lock()
			if st.sessions[sessionID] == slot {
				delete(st.sessions, sessionID)
			}
			st.mu.Unlock()
			releaseLease()
		})
	}, nil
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

// ActiveSessionCount 返回指定 profileKey 当前已注册的活跃会话数。
func (p *SharedServerPool) ActiveSessionCount(profileKey string) int {
	_, st := p.activeState(profileKey)
	if st == nil {
		return 0
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.sessions)
}

// Retire 主动退休并回收指定 profileKey 的共享服务器。
func (p *SharedServerPool) Retire(profileKey, reason string) { p.procPool.Retire(profileKey, reason) }

// DisposeAll 关闭整个共享连接池并回收全部底层受控子进程。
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
		ProcID:     h.ProcID,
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

func (p *SharedServerPool) handleServerClosed(st *serverState, procID string, info CloseInfo) {
	st.markRetiredAndNotify(info)
	if st.conn != nil {
		st.conn.NotifyClosed(info)
	}
	p.procPool.NotifyExited(st.profileKey, procID, info.Reason, info.Err)
}

func (s *serverState) markRetiredAndNotify(info CloseInfo) {
	s.mu.Lock()
	if s.retired {
		s.mu.Unlock()
		return
	}
	s.retired = true
	cbs := make([]func(CloseInfo), 0, len(s.sessions))
	for _, slot := range s.sessions {
		if slot.handlers.OnClose != nil {
			cbs = append(cbs, slot.handlers.OnClose)
		}
	}
	s.sessions = make(map[string]*sessionSlot)
	s.early.clear()
	s.mu.Unlock()
	for _, fn := range cbs {
		fn(info)
	}
}

func (s *serverState) dispatchSessionUpdate(sessionID string, update RawSessionUpdate) {
	s.mu.Lock()
	if s.retired {
		s.mu.Unlock()
		return
	}
	slot := s.sessions[sessionID]
	if slot == nil {
		if sessionID != "" {
			s.early.push(sessionID, update)
		}
		s.mu.Unlock()
		return
	}
	if slot.replaying {
		slot.pending = append(slot.pending, update)
		s.mu.Unlock()
		return
	}
	fn := slot.handlers.OnSessionUpdate
	s.mu.Unlock()
	if fn != nil {
		fn(update)
	}
}

func (s *serverState) dispatchPermission(ctx context.Context, req PermissionRequest) PermissionOutcome {
	s.mu.Lock()
	var fn func(context.Context, PermissionRequest) PermissionOutcome
	if slot := s.sessions[req.SessionID]; slot != nil {
		fn = slot.handlers.OnPermission
	}
	s.mu.Unlock()
	if fn == nil {
		return PermissionOutcome{Outcome: "cancelled"}
	}
	return fn(ctx, req)
}

func (s *serverState) dispatchElicitation(ctx context.Context, req ElicitationRequest) ElicitationResult {
	s.mu.Lock()
	var fn func(context.Context, ElicitationRequest) ElicitationResult
	if slot := s.sessions[req.SessionID]; slot != nil {
		fn = slot.handlers.OnElicitation
	} else if req.SessionID == "" && len(s.sessions) == 1 {
		for _, only := range s.sessions {
			fn = only.handlers.OnElicitation
		}
	}
	s.mu.Unlock()
	if fn == nil {
		return ElicitationResult{Action: "cancel"}
	}
	return fn(ctx, req)
}

// dispatchNotification 严格按 rootSessionId -> parentSessionId -> sessionId 单播投递通知，
// 严禁向共享池内其他会话广播，无法归属或未注册会话的通知直接丢弃。
func (s *serverState) dispatchNotification(method string, params json.RawMessage) {
	var obj map[string]any
	if len(params) == 0 || json.Unmarshal(params, &obj) != nil {
		return
	}
	target := firstStringMap(obj, "rootSessionId", "parentSessionId", "sessionId")
	if target == "" {
		return
	}
	s.mu.Lock()
	if s.retired {
		s.mu.Unlock()
		return
	}
	var fn func(string, json.RawMessage)
	if slot := s.sessions[target]; slot != nil {
		fn = slot.handlers.OnNotification
	}
	s.mu.Unlock()
	if fn != nil {
		fn(method, params)
	}
}

func (s *serverState) replaySlotUpdates(slot *sessionSlot, batch []RawSessionUpdate) {
	fn := slot.handlers.OnSessionUpdate
	for {
		if fn != nil {
			for _, upd := range batch {
				fn(upd)
			}
		}
		s.mu.Lock()
		if len(slot.pending) == 0 || s.retired {
			slot.pending = nil
			slot.replaying = false
			s.mu.Unlock()
			return
		}
		batch = slot.pending
		slot.pending = nil
		s.mu.Unlock()
	}
}
