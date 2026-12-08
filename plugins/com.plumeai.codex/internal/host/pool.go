// pool.go 定义单进程共享 codex app-server 宿主池核心状态与对外控制接口。
package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
)

const (
	defaultClientVersion       = "0.3.0"
	defaultIdleTimeout         = 10 * time.Minute
	defaultMaxStartAttempts    = 3
	defaultRequestTimeout      = 30 * time.Second
	defaultGracefulShutdown    = 2 * time.Second
	defaultLineageWaitTimeout  = 2 * time.Second
	defaultThreadClosedTimeout = 2 * time.Second
	unsubscribeShutdownTimeout = 300 * time.Millisecond
)

// Options 配置 AppServerHost 的受控子进程客户端、超时与回调。
type Options struct {
	ProcessStdio       protocol.ProcessStdio
	GetSettings        func(ctx context.Context) (protocol.PluginSettings, error)
	ClientVersion      string
	IdleTimeout        time.Duration
	DisableIdleTimeout bool
	MaxStartAttempts   int
	MaxLineBytes       int
	RequestTimeout     time.Duration
	GracefulShutdown   time.Duration
	LineageWaitTimeout time.Duration
	Logger             protocol.Logger
	OnRateLimitsUpdate func(snapshot *protocol.AccountRateLimitSnapshot)
	OnSkillsChanged    func()
	OnMCPStartupStatus func(status protocol.MCPStartupStatus)
}

// Status 描述共享 codex app-server 宿主池的实时运行状态。
type Status struct {
	State               string  `json:"state"`
	ProcID              *string `json:"procId"`
	PID                 *int    `json:"pid"`
	UserAgent           *string `json:"userAgent"`
	CodexHome           *string `json:"codexHome"`
	ActiveSubscriptions int     `json:"activeSubscriptions"`
	BufferedThreads     int     `json:"bufferedThreads"`
	HasRateLimits       bool    `json:"hasRateLimits"`
}

type activeSession struct {
	procID          string
	pid             int
	client          *protocol.Client
	initResp        protocol.InitializeResponse
	exitedCh        chan struct{}
	exitedOnce      sync.Once
	unsubscribeExit func()
}

func (s *activeSession) markExited() {
	s.exitedOnce.Do(func() { close(s.exitedCh) })
}

func (s *activeSession) isExited() bool {
	select {
	case <-s.exitedCh:
		return true
	default:
		return false
	}
}

type startFlight struct {
	done chan struct{}
	resp protocol.InitializeResponse
	err  error
}

// AppServerHost 管理单个共享 codex app-server 子进程及其多线程事件路由。
type AppServerHost struct {
	stdio              protocol.ProcessStdio
	getSettings        func(ctx context.Context) (protocol.PluginSettings, error)
	clientVersion      string
	idleTimeout        time.Duration
	maxStartAttempts   int
	maxLineBytes       int
	requestTimeout     time.Duration
	gracefulShutdown   time.Duration
	lineageWaitTimeout time.Duration
	logger             protocol.Logger
	onRateLimitsUpdate func(*protocol.AccountRateLimitSnapshot)
	onSkillsChanged    func()
	onMCPStartupStatus func(protocol.MCPStartupStatus)

	mu                  sync.Mutex
	session             *activeSession
	startingSession     *activeSession
	inflightStart       *startFlight
	generation          uint64
	idleTimer           *time.Timer
	shutdownCancel      context.CancelFunc
	shutdownCtx         context.Context
	subscriptions       map[string]*threadSubscription
	unclaimedBuffers    map[string][]bufferedThreadEvent
	unclaimedOrder      []string
	childToRoot         map[string]string
	lineageWaiters      map[string]map[uint64]chan struct{}
	loadedThreads       map[string]bool
	threadClosedWaiters map[string]map[uint64]chan bool
	nextWaiterID        uint64
	latestRateLimits    *protocol.AccountRateLimitSnapshot
	cachedConfig        *protocol.EffectiveConfigSummary
	mcpStartupStatuses  map[string]protocol.MCPStartupStatus
	threadStatuses      map[string]string
}

// New 创建单进程共享 codex app-server 宿主池。
func New(opts Options) *AppServerHost {
	clientVer := opts.ClientVersion
	if clientVer == "" {
		clientVer = defaultClientVersion
	}
	idle := opts.IdleTimeout
	if idle == 0 && !opts.DisableIdleTimeout {
		idle = defaultIdleTimeout
	}
	if opts.DisableIdleTimeout {
		idle = 0
	}
	attempts := opts.MaxStartAttempts
	if attempts < 1 {
		attempts = defaultMaxStartAttempts
	}
	maxLine := opts.MaxLineBytes
	if maxLine <= 0 {
		maxLine = protocol.DefaultMaxLineBytes
	}
	reqTimeout := opts.RequestTimeout
	if reqTimeout <= 0 {
		reqTimeout = defaultRequestTimeout
	}
	graceful := opts.GracefulShutdown
	if graceful <= 0 {
		graceful = defaultGracefulShutdown
	}
	lineageWait := opts.LineageWaitTimeout
	if lineageWait == 0 {
		lineageWait = defaultLineageWaitTimeout
	}
	sctx, scancel := context.WithCancel(context.Background())
	return &AppServerHost{
		stdio:               opts.ProcessStdio,
		getSettings:         opts.GetSettings,
		clientVersion:       clientVer,
		idleTimeout:         idle,
		maxStartAttempts:    attempts,
		maxLineBytes:        maxLine,
		requestTimeout:      reqTimeout,
		gracefulShutdown:    graceful,
		lineageWaitTimeout:  lineageWait,
		logger:              opts.Logger,
		onRateLimitsUpdate:  opts.OnRateLimitsUpdate,
		onSkillsChanged:     opts.OnSkillsChanged,
		onMCPStartupStatus:  opts.OnMCPStartupStatus,
		shutdownCtx:         sctx,
		shutdownCancel:      scancel,
		subscriptions:       make(map[string]*threadSubscription),
		unclaimedBuffers:    make(map[string][]bufferedThreadEvent),
		childToRoot:         make(map[string]string),
		lineageWaiters:      make(map[string]map[uint64]chan struct{}),
		loadedThreads:       make(map[string]bool),
		threadClosedWaiters: make(map[string]map[uint64]chan bool),
		mcpStartupStatuses:  make(map[string]protocol.MCPStartupStatus),
		threadStatuses:      make(map[string]string),
	}
}

// EnsureStarted 单飞确保共享 codex app-server 已完成启动与 initialize 握手。
func (h *AppServerHost) EnsureStarted(ctx context.Context, codexVersion string) (protocol.InitializeResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return protocol.InitializeResponse{}, err
	}

	h.mu.Lock()
	if h.session != nil && !h.session.client.IsClosed() {
		resp := h.session.initResp
		h.mu.Unlock()
		return resp, nil
	}
	flight := h.inflightStart
	if flight == nil {
		gen := h.generation
		sctx := h.shutdownCtx
		flight = &startFlight{done: make(chan struct{})}
		h.inflightStart = flight
		go func() {
			resp, err := h.startWithRetry(sctx, gen, codexVersion)
			h.mu.Lock()
			flight.resp = resp
			flight.err = err
			if h.inflightStart == flight {
				h.inflightStart = nil
			}
			close(flight.done)
			h.mu.Unlock()
		}()
	}
	h.mu.Unlock()

	select {
	case <-flight.done:
		return flight.resp, flight.err
	case <-ctx.Done():
		return protocol.InitializeResponse{}, ctx.Err()
	}
}

// Request 在共享 app-server 上发起一次 JSON-RPC 请求。
func (h *AppServerHost) Request(ctx context.Context, method string, params any, timeout time.Duration, codexVersion string) (json.RawMessage, error) {
	if _, err := h.EnsureStarted(ctx, codexVersion); err != nil {
		return nil, err
	}
	h.mu.Lock()
	sess := h.session
	h.mu.Unlock()
	if sess == nil || sess.client.IsClosed() {
		return nil, fmt.Errorf("Codex app-server is not running (method=%s)", method)
	}
	h.touchActivity()
	if timeout <= 0 {
		timeout = h.requestTimeout
	}
	raw, err := sess.client.Request(ctx, method, params, timeout)
	if err != nil {
		return nil, err
	}
	if method == protocol.MethodAccountRateLimitsRead {
		var payload map[string]any
		if json.Unmarshal(raw, &payload) == nil && payload != nil {
			h.captureRateLimitsPayload(payload, false)
		}
	}
	return raw, nil
}

// Notify 在共享 app-server 上发送一条 JSON-RPC 通知。
func (h *AppServerHost) Notify(ctx context.Context, method string, params any, codexVersion string) error {
	if _, err := h.EnsureStarted(ctx, codexVersion); err != nil {
		return err
	}
	h.mu.Lock()
	sess := h.session
	h.mu.Unlock()
	if sess == nil || sess.client.IsClosed() {
		return fmt.Errorf("Codex app-server is not running (notify=%s)", method)
	}
	h.touchActivity()
	return sess.client.Notify(method, params)
}

// GetLatestRateLimits 返回内存缓存的最新配额快照副本。
func (h *AppServerHost) GetLatestRateLimits() *protocol.AccountRateLimitSnapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.latestRateLimits.Clone()
}

// GetStatus 返回共享宿主池的实时运行状态摘要。
func (h *AppServerHost) GetStatus() Status {
	h.mu.Lock()
	defer h.mu.Unlock()
	running := h.session != nil && !h.session.client.IsClosed()
	st := Status{
		State:               "idle",
		ActiveSubscriptions: len(h.subscriptions),
		BufferedThreads:     len(h.unclaimedBuffers),
		HasRateLimits:       h.latestRateLimits != nil,
	}
	if running {
		st.State = "running"
		procID := h.session.procID
		pid := h.session.pid
		st.ProcID = &procID
		st.PID = &pid
		if h.session.initResp.UserAgent != "" {
			ua := h.session.initResp.UserAgent
			st.UserAgent = &ua
		}
		if h.session.initResp.CodexHome != "" {
			home := h.session.initResp.CodexHome
			st.CodexHome = &home
		}
	} else if h.inflightStart != nil {
		st.State = "starting"
	}
	return st
}

// Restart 优雅关闭旧进程并立刻重新拉起新共享进程。
func (h *AppServerHost) Restart(ctx context.Context, reason, codexVersion string) (protocol.InitializeResponse, error) {
	if reason == "" {
		reason = "restart"
	}
	h.Shutdown(reason)
	return h.EnsureStarted(ctx, codexVersion)
}

// Shutdown 优雅卸载已加载线程、唤醒在途订阅者并回收共享进程与定时器。
func (h *AppServerHost) Shutdown(reason string) {
	if reason == "" {
		reason = "shutdown"
	}
	h.mu.Lock()
	h.generation++
	oldCancel := h.shutdownCancel
	h.shutdownCtx, h.shutdownCancel = context.WithCancel(context.Background())
	h.cancelIdleTimerLocked()

	active := h.session
	starting := h.startingSession
	inflight := h.inflightStart
	h.session = nil

	subsToNotify := make([]*threadSubscription, 0, len(h.subscriptions))
	if active != nil || starting != nil || inflight != nil {
		for _, sub := range h.subscriptions {
			subsToNotify = append(subsToNotify, sub)
		}
	}
	threadsToUnload := make([]string, 0, len(h.loadedThreads))
	for tid := range h.loadedThreads {
		threadsToUnload = append(threadsToUnload, tid)
	}
	h.clearSessionScopedStateLocked()
	h.mu.Unlock()

	if oldCancel != nil {
		oldCancel()
	}
	if len(subsToNotify) > 0 {
		err := fmt.Errorf("Codex app-server %s", reason)
		for _, sub := range subsToNotify {
			if sub.handlers.OnTransportError != nil {
				sub.handlers.OnTransportError(err)
			}
		}
	}
	if starting != nil {
		starting.client.Close(errors.New(reason))
	}
	if inflight != nil {
		<-inflight.done
	}
	if active != nil {
		h.stopSessionGracefully(active, reason, threadsToUnload)
	}
}
