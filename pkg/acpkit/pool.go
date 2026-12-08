// pool.go 实现构建在 enginekit.ProcessPool 之上的共享 ACP 服务器连接池：
// 按 profileKey 单飞复用受控子进程、按 sessionId 多路路由通知/权限/征询，并提供建连期有界早期事件 FIFO 回放。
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

const (
	maxEarlyBufferedSessions  = 16
	maxEarlyUpdatesPerSession = 64
	defaultPoolInitTimeout    = 30 * time.Second
)

// SessionHandlers 描述绑定到共享 ACP 服务器上单个 sessionId 的入站处理器集合。
type SessionHandlers struct {
	OnSessionUpdate func(update RawSessionUpdate)
	OnPermission    func(ctx context.Context, req PermissionRequest) PermissionOutcome
	OnElicitation   func(ctx context.Context, req ElicitationRequest) ElicitationResult
	OnNotification  func(method string, params json.RawMessage)
	OnClose         func(CloseInfo)
}

// PoolOptions 配置 SharedServerPool。
type PoolOptions struct {
	Bridge              enginekit.StdioBridge
	Dialect             Dialect
	ClientInfo          ClientInfo
	MaxConcurrentStarts int
	IdleTimeout         time.Duration
	DisableIdleTimeout  bool
	GracefulStopWait    time.Duration
	InitTimeout         time.Duration
	MaxNDJSONLineBytes  int
	OnStderr            func(profileKey, chunk string)
	OnProtocolError     func(profileKey string, err error, rawLine string)
	OnRetire            func(profileKey, reason string)
}

// SharedServerEntry 暴露已初始化共享 ACP 连接与底层进程句柄的只读视图。
type SharedServerEntry struct {
	ProfileKey string
	ProcID     string
	TempDir    string
	Conn       *Connection
	InitResult InitializeResult
}

type sessionSlot struct {
	handlers  SessionHandlers
	replaying bool
	pending   []RawSessionUpdate
}

type serverState struct {
	profileKey string
	conn       *Connection
	initResult InitializeResult

	mu           sync.Mutex
	retired      bool
	sessions     map[string]*sessionSlot
	earlyUpdates map[string][]RawSessionUpdate
	earlyOrder   []string
}

// SharedServerPool 基于 enginekit.ProcessPool 管理长驻 ACP 子进程与按 sessionId 路由。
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
	spawnReq := spec.ToSpawnRequest()

	handle, err := p.procPool.Acquire(ctx, profileKey, spawnReq, func(initCtx context.Context, h *enginekit.ProcessHandle) (any, error) {
		st := &serverState{
			profileKey: profileKey,
			sessions:   make(map[string]*sessionSlot),
		}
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
			OnClose: func(info CloseInfo) {
				p.handleServerClosed(st, h.ProcID, info)
			},
		})
		if err != nil {
			return nil, err
		}
		conn, err := NewConnection(ConnectionOptions{
			RPC:        rpcClient,
			Dialect:    p.dialect,
			ClientInfo: p.clientInfo,
			Handlers: ConnectionHandlers{
				OnSessionUpdate: func(sid string, upd RawSessionUpdate) { st.dispatchSessionUpdate(sid, upd) },
				OnPermission: func(pctx context.Context, req PermissionRequest) PermissionOutcome {
					return st.dispatchPermission(pctx, req)
				},
				OnElicitation: func(ectx context.Context, req ElicitationRequest) ElicitationResult {
					return st.dispatchElicitation(ectx, req)
				},
				OnNotification: func(method string, params json.RawMessage) { st.dispatchNotification(method, params) },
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
	})
	if err != nil {
		return nil, err
	}
	st, ok := handle.Meta.(*serverState)
	if !ok || st == nil {
		return nil, fmt.Errorf("acpkit.SharedServerPool: missing server state for %q", profileKey)
	}
	return &SharedServerEntry{
		ProfileKey: profileKey,
		ProcID:     handle.ProcID,
		TempDir:    handle.TempDir,
		Conn:       st.conn,
		InitResult: st.initResult,
	}, nil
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
	handle := p.procPool.Get(profileKey)
	if handle == nil {
		return nil, fmt.Errorf("acpkit.SharedServerPool: no active server for %q", profileKey)
	}
	st, _ := handle.Meta.(*serverState)
	if st == nil {
		return nil, fmt.Errorf("acpkit.SharedServerPool: invalid server state for %q", profileKey)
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
	early := st.popEarlyUpdatesLocked(sessionID)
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
	handle := p.procPool.Get(profileKey)
	if handle == nil {
		return nil
	}
	st, _ := handle.Meta.(*serverState)
	if st == nil || st.conn.IsClosed() {
		return nil
	}
	return &SharedServerEntry{
		ProfileKey: profileKey,
		ProcID:     handle.ProcID,
		TempDir:    handle.TempDir,
		Conn:       st.conn,
		InitResult: st.initResult,
	}
}

// Size 返回当前池中活跃的共享 ACP 服务器数量。
func (p *SharedServerPool) Size() int { return p.procPool.Size() }

// ActiveSessionCount 返回指定 profileKey 当前已注册的活跃会话数。
func (p *SharedServerPool) ActiveSessionCount(profileKey string) int {
	handle := p.procPool.Get(profileKey)
	if handle == nil {
		return 0
	}
	st, _ := handle.Meta.(*serverState)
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
