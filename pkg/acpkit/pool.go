// pool.go 实现构建在 enginekit.ProcessPool 之上的共享 ACP 服务器连接池：
// 按 profileKey 单飞复用直跑子进程、按 sessionId 严格单播路由并支持入队阶段回放打标（replaying vs live 防污染）、
// childSessionId 子代理路由归属（OnChildSessionUpdate + 权限/征询路由上下文）以及父回合取消级联 session/close。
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

// SessionPhase 标识会话当前处于历史回放期（replaying）还是实时执行期（live）。
type SessionPhase string

const (
	SessionPhaseLive      SessionPhase = "live"
	SessionPhaseReplaying SessionPhase = "replaying"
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
}

type childSessionRoute struct {
	parentSessionID string
	label           string
}

type sessionSlot struct {
	handlers SessionHandlers
	phase    SessionPhase
	draining bool
	pending  []taggedSessionUpdate
}

type serverState struct {
	profileKey string
	conn       *Connection
	initResult InitializeResult

	mu            sync.Mutex
	retired       bool
	sessions      map[string]*sessionSlot
	childToParent map[string]childSessionRoute
	early         earlyUpdateBuffer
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

	slot := &sessionSlot{handlers: handlers, phase: initialPhase}
	st.mu.Lock()
	if st.retired {
		st.mu.Unlock()
		releaseLease()
		return nil, nil, fmt.Errorf("acpkit.SharedServerPool: server for %q already retired", profileKey)
	}
	st.sessions[sessionID] = slot
	early := st.early.pop(sessionID)
	if len(early) > 0 && handlers.OnSessionUpdate != nil {
		slot.draining = true
	}
	st.mu.Unlock()

	if len(early) > 0 && handlers.OnSessionUpdate != nil {
		go st.drainSlotUpdates(slot, early)
	}

	setPhaseFn := func(next SessionPhase) {
		if next == "" {
			next = SessionPhaseLive
		}
		st.mu.Lock()
		if st.sessions[sessionID] == slot {
			slot.phase = next
		}
		st.mu.Unlock()
	}

	var once sync.Once
	unregFn := func() {
		once.Do(func() {
			st.mu.Lock()
			if st.sessions[sessionID] == slot {
				delete(st.sessions, sessionID)
				st.purgeChildrenForParentLocked(sessionID)
			}
			st.mu.Unlock()
			releaseLease()
		})
	}
	return unregFn, setPhaseFn, nil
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

func (s *serverState) purgeChildrenForParentLocked(parentID string) {
	for cid, route := range s.childToParent {
		if route.parentSessionID == parentID {
			delete(s.childToParent, cid)
		}
	}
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
	clear(s.sessions)
	clear(s.childToParent)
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
	if slot := s.sessions[sessionID]; slot != nil {
		// 入队/接收当下按会话当前阶段打标，确保回放与实时阶段边界精确无竞态串扰。
		tagged := taggedSessionUpdate{update: update, replaying: slot.phase == SessionPhaseReplaying}
		if slot.draining {
			slot.pending = append(slot.pending, tagged)
			s.mu.Unlock()
			return
		}
		fn := slot.handlers.OnSessionUpdate
		s.mu.Unlock()
		deliverTaggedSessionUpdate(fn, tagged)
		return
	}
	if route, isChild := s.childToParent[sessionID]; isChild {
		var childFn func(string, string, RawSessionUpdate)
		if parentSlot := s.sessions[route.parentSessionID]; parentSlot != nil {
			childFn = parentSlot.handlers.OnChildSessionUpdate
		}
		s.mu.Unlock()
		if childFn != nil {
			childFn(sessionID, route.label, update)
		}
		return
	}
	if sessionID != "" {
		s.early.push(sessionID, taggedSessionUpdate{update: update, replaying: false})
	}
	s.mu.Unlock()
}

func (s *serverState) dispatchPermission(ctx context.Context, req PermissionRequest) PermissionOutcome {
	s.mu.Lock()
	var fn func(context.Context, PermissionRequest) PermissionOutcome
	var route RouteContext
	hasRoute := false
	if slot := s.sessions[req.SessionID]; slot != nil {
		fn = slot.handlers.OnPermission
	} else if cr, ok := s.childToParent[req.SessionID]; ok {
		if parentSlot := s.sessions[cr.parentSessionID]; parentSlot != nil {
			fn = parentSlot.handlers.OnPermission
			route = RouteContext{ParentSessionID: cr.parentSessionID, SubagentID: req.SessionID, SubagentLabel: cr.label}
			hasRoute = true
		}
	}
	s.mu.Unlock()
	if fn == nil {
		return PermissionOutcome{Outcome: "cancelled"}
	}
	if hasRoute {
		ctx = WithRouteContext(ctx, route)
		req.Meta = attachSubagentMeta(req.Meta, route.SubagentID, route.SubagentLabel)
	}
	return fn(ctx, req)
}

func (s *serverState) dispatchElicitation(ctx context.Context, req ElicitationRequest) ElicitationResult {
	// 会话建立前带 requestId 的认证期征询直接交由 Connection.ElicitationRouter 请求作用域路由，
	// 避免用户主动 cancel 时误回落到无关活跃会话导致二次弹窗。
	if req.SessionID == "" && req.RequestID != "" && s.conn != nil && s.conn.ElicitationRouter() != nil {
		return s.conn.ElicitationRouter().Dispatch(ctx, req)
	}

	s.mu.Lock()
	var fn func(context.Context, ElicitationRequest) ElicitationResult
	var route RouteContext
	hasRoute := false
	if slot := s.sessions[req.SessionID]; slot != nil {
		fn = slot.handlers.OnElicitation
	} else if cr, ok := s.childToParent[req.SessionID]; ok {
		if parentSlot := s.sessions[cr.parentSessionID]; parentSlot != nil {
			fn = parentSlot.handlers.OnElicitation
			route = RouteContext{ParentSessionID: cr.parentSessionID, SubagentID: req.SessionID, SubagentLabel: cr.label}
			hasRoute = true
		}
	} else if req.SessionID == "" && len(s.sessions) == 1 {
		for _, only := range s.sessions {
			fn = only.handlers.OnElicitation
		}
	}
	s.mu.Unlock()

	if fn != nil {
		if hasRoute {
			ctx = WithRouteContext(ctx, route)
			req.Meta = attachSubagentMeta(req.Meta, route.SubagentID, route.SubagentLabel)
		}
		if s.conn != nil && s.conn.ElicitationRouter() != nil {
			return s.conn.ElicitationRouter().Track(ctx, req, fn)
		}
		return fn(ctx, req)
	}
	if s.conn != nil && s.conn.ElicitationRouter() != nil {
		return s.conn.ElicitationRouter().Dispatch(ctx, req)
	}
	return ElicitationResult{Action: "cancel"}
}

func (s *serverState) dispatchElicitationComplete(notif ElicitationCompleteNotification) {
	s.mu.Lock()
	cbs := make([]func(ElicitationCompleteNotification), 0, len(s.sessions))
	for _, slot := range s.sessions {
		if slot.handlers.OnElicitationComplete != nil {
			cbs = append(cbs, slot.handlers.OnElicitationComplete)
		}
	}
	s.mu.Unlock()
	for _, fn := range cbs {
		fn(notif)
	}
}

// dispatchNotification 严格按 rootSessionId -> parentSessionId -> sessionId（含 childToParent 回落）单播投递通知，
// 严禁向共享池内其他会话广播。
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
	} else if cr, ok := s.childToParent[target]; ok {
		if parentSlot := s.sessions[cr.parentSessionID]; parentSlot != nil {
			fn = parentSlot.handlers.OnNotification
		}
	}
	s.mu.Unlock()
	if fn != nil {
		fn(method, params)
	}
}

func (s *serverState) dispatchOversizedToolCall(sessionID, toolCallID string) {
	if toolCallID == "" {
		return
	}
	s.mu.Lock()
	if s.retired {
		s.mu.Unlock()
		return
	}
	var fn func(string)
	if slot := s.sessions[sessionID]; slot != nil {
		fn = slot.handlers.OnOversizedToolCall
	} else if cr, ok := s.childToParent[sessionID]; ok {
		if parentSlot := s.sessions[cr.parentSessionID]; parentSlot != nil {
			fn = parentSlot.handlers.OnOversizedToolCall
		}
	} else if sessionID == "" && len(s.sessions) == 1 {
		for _, only := range s.sessions {
			fn = only.handlers.OnOversizedToolCall
		}
	}
	s.mu.Unlock()
	if fn != nil {
		fn(toolCallID)
	}
}

func (s *serverState) drainSlotUpdates(slot *sessionSlot, batch []taggedSessionUpdate) {
	fn := slot.handlers.OnSessionUpdate
	for {
		for _, item := range batch {
			deliverTaggedSessionUpdate(fn, item)
		}
		s.mu.Lock()
		if len(slot.pending) == 0 || s.retired {
			slot.pending = nil
			slot.draining = false
			s.mu.Unlock()
			return
		}
		batch = slot.pending
		slot.pending = nil
		s.mu.Unlock()
	}
}
