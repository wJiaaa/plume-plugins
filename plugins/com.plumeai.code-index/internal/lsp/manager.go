// manager.go 实现按 (workspaceRoot, language) 懒启动的 LSP 进程池、10 分钟空闲自动回收与慢启动首问降级。
package lsp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

type poolKey struct {
	workspaceRoot string
	language      Language
}

// Options 配置 Manager 的超时、时钟、探测覆盖与退出回调行为。
type Options struct {
	Clock             func() time.Time
	IdleTimeout       time.Duration
	IdleCheckInterval time.Duration
	StartupTimeout    time.Duration
	InitHardTimeout   time.Duration
	RequestTimeout    time.Duration
	ShutdownTimeout   time.Duration
	PostWriteTimeout  time.Duration
	// AllowProjectBinaries 显式允许扫描工作区本地二进制目录（如 node_modules/.bin、.venv/bin）；默认 false。
	AllowProjectBinaries bool
	ServerOverrides      map[Language]ServerSpec
	EnvFunc              func() []string
	LookPath             LookPathFunc
	OnServerStopped      func(workspaceRoot string, lang Language, reason string)
	OnError              func(err error)
}

// ServerStatus 描述进程池中单个语言服务器的只读运行快照。
type ServerStatus struct {
	WorkspaceRoot string
	Language      Language
	ServerName    string
	PID           int
	Ready         bool
	LastUsed      time.Time
}

// Manager 维护所有工作区与语言的懒启动 LSP 进程池，并发安全且支持零泄漏回收。
type Manager struct {
	opts       Options
	lifeCtx    context.Context
	lifeCancel context.CancelFunc
	stopCh     chan struct{}
	doneCh     chan struct{}

	mu                sync.Mutex
	closed            bool
	clients           map[poolKey]*Client
	sessionWorkspace  map[string]string
	workspaceSessions map[string]map[string]struct{}
}

func defaultDur(v, fallback time.Duration) time.Duration {
	if v > 0 {
		return v
	}
	return fallback
}

// NewManager 创建语言服务进程池并启动受控后台空闲回收协程（需在插件退出时调用 CloseAll）。
func NewManager(opts Options) *Manager {
	if opts.Clock == nil {
		opts.Clock = time.Now
	}
	opts.IdleTimeout = defaultDur(opts.IdleTimeout, DefaultIdleTimeout)
	opts.IdleCheckInterval = defaultDur(opts.IdleCheckInterval, DefaultIdleCheckInterval)
	opts.StartupTimeout = defaultDur(opts.StartupTimeout, DefaultStartupTimeout)
	opts.InitHardTimeout = defaultDur(opts.InitHardTimeout, max(opts.StartupTimeout*4, 60*time.Second))
	opts.RequestTimeout = defaultDur(opts.RequestTimeout, DefaultRequestTimeout)
	opts.ShutdownTimeout = defaultDur(opts.ShutdownTimeout, DefaultShutdownTimeout)
	opts.PostWriteTimeout = defaultDur(opts.PostWriteTimeout, DefaultPostWriteTimeout)
	overrides := make(map[Language]ServerSpec, len(opts.ServerOverrides))
	for k, v := range opts.ServerOverrides {
		overrides[k] = v
	}
	opts.ServerOverrides = overrides

	lifeCtx, lifeCancel := context.WithCancel(context.Background())
	m := &Manager{
		opts:              opts,
		lifeCtx:           lifeCtx,
		lifeCancel:        lifeCancel,
		stopCh:            make(chan struct{}),
		doneCh:            make(chan struct{}),
		clients:           make(map[poolKey]*Client),
		sessionWorkspace:  make(map[string]string),
		workspaceSessions: make(map[string]map[string]struct{}),
	}
	go m.idleLoop()
	return m
}

func (m *Manager) idleLoop() {
	defer close(m.doneCh)
	ticker := time.NewTicker(m.opts.IdleCheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-m.stopCh:
			return
		case <-ticker.C:
			m.SweepIdle()
		}
	}
}

// Acquire 按 (workspaceRoot, language) 懒启动或复用已有的语言服务器客户端。
func (m *Manager) Acquire(ctx context.Context, workspaceRoot string, lang Language) (*Client, error) {
	return m.acquireWithPolicy(ctx, workspaceRoot, lang, m.opts.AllowProjectBinaries)
}

func (m *Manager) acquireWithPolicy(ctx context.Context, workspaceRoot string, lang Language, allowProjectBinaries bool) (*Client, error) {
	if strings.TrimSpace(workspaceRoot) == "" {
		return nil, errors.New("workspace root is empty")
	}
	canon := canonicalPath(workspaceRoot)
	key := poolKey{workspaceRoot: canon, language: lang}
	if cli, err := m.lookupOrClosed(key); err != nil {
		return nil, err
	} else if cli != nil {
		return m.waitForClient(ctx, key, cli)
	}
	spec, err := ResolveServerSpecWithOptions(canon, lang, m.opts.ServerOverrides, m.opts.EnvFunc, m.opts.LookPath, allowProjectBinaries)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, ErrClosed
	}
	if existing, ok := m.clients[key]; ok {
		m.mu.Unlock()
		return m.waitForClient(ctx, key, existing)
	}
	cli, err := startClient(m.lifeCtx, canon, spec, m.opts.Clock, m.opts.ShutdownTimeout, m.opts.InitHardTimeout, func(exited *Client) {
		m.removeExitedClient(key, exited)
	})
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	m.clients[key] = cli
	m.mu.Unlock()
	return m.waitForClient(ctx, key, cli)
}

func (m *Manager) startupTimeout() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.opts.StartupTimeout
}

func (m *Manager) lookupOrClosed(key poolKey) (*Client, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, ErrClosed
	}
	return m.clients[key], nil
}

func (m *Manager) waitForClient(ctx context.Context, key poolKey, cli *Client) (*Client, error) {
	err := cli.WaitReady(ctx, m.startupTimeout())
	if err == nil {
		cli.Touch()
		return cli, nil
	}
	if errors.Is(err, ErrServerStarting) {
		return cli, ErrServerStarting
	}
	if ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		return nil, err
	}
	m.evictClient(key, cli, "init_failed")
	return nil, err
}

// GetReadyClient 零阻塞查找已启动且已就绪的语言服务器；若尚未启动或仍在冷启动中返回 nil。
func (m *Manager) GetReadyClient(workspaceRoot string, lang Language) *Client {
	key := poolKey{workspaceRoot: canonicalPath(workspaceRoot), language: lang}
	m.mu.Lock()
	cli := m.clients[key]
	m.mu.Unlock()
	if cli == nil || !cli.IsReady() {
		return nil
	}
	return cli
}

// ProbeServers 探测指定工作区下 5 大语言服务器可用状态与运行中进程 PID，供设置页渲染。
func (m *Manager) ProbeServers(workspaceRoot string) []ProbeStatus {
	canonWS := canonicalPath(strings.TrimSpace(workspaceRoot))
	activePID := make(map[Language]int)
	if m != nil {
		for _, srv := range m.ActiveServers() {
			if srv.PID <= 0 {
				continue
			}
			if canonWS == "" || sameFilePath(srv.WorkspaceRoot, canonWS) {
				activePID[srv.Language] = srv.PID
			} else if activePID[srv.Language] == 0 {
				activePID[srv.Language] = srv.PID
			}
		}
	}

	var overrides map[Language]ServerSpec
	var envFn func() []string
	var lookFn LookPathFunc
	allowLocal := false
	if m != nil {
		m.mu.Lock()
		overrides = m.opts.ServerOverrides
		envFn = m.opts.EnvFunc
		lookFn = m.opts.LookPath
		allowLocal = m.opts.AllowProjectBinaries
		m.mu.Unlock()
	}

	out := make([]ProbeStatus, 0, len(AllLanguages))
	for _, lang := range AllLanguages {
		item := ProbeStatus{
			Language:    lang,
			DisplayName: LanguageDisplayName(lang),
			RunningPID:  activePID[lang],
		}
		spec, err := ResolveServerSpecWithOptions(canonWS, lang, overrides, envFn, lookFn, allowLocal)
		if err == nil {
			item.Found = true
			item.ServerName = spec.Name
			item.BinaryPath = spec.Command
		} else {
			item.Found = false
			item.InstallHint = InstallHint(lang)
		}
		out = append(out, item)
	}
	return out
}

// SweepIdle 扫描并回收空闲超时的已就绪服务器以及长期未就绪/初始化超时的卡死客户端。
func (m *Manager) SweepIdle() int {
	now := m.opts.Clock()
	var idleExpired, stuckExpired []*Client
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return 0
	}
	for k, cli := range m.clients {
		if cli.IsReady() {
			if now.Sub(cli.LastUsed()) >= m.opts.IdleTimeout {
				delete(m.clients, k)
				idleExpired = append(idleExpired, cli)
			}
			continue
		}
		if cli.InitFailed() || now.Sub(cli.StartedAt()) >= cli.InitHardTimeout() || now.Sub(cli.StartedAt()) >= m.opts.IdleTimeout {
			delete(m.clients, k)
			stuckExpired = append(stuckExpired, cli)
		}
	}
	m.mu.Unlock()
	m.reportErr(m.shutdownClients(context.Background(), idleExpired, "idle_timeout"))
	m.reportErr(m.shutdownClients(context.Background(), stuckExpired, "init_timeout"))
	return len(idleExpired) + len(stuckExpired)
}

// CloseAll 停止空闲巡检协程并在 ctx 预算内关闭全部 LSP 子进程（超时强杀进程组并关闭管道）。
func (m *Manager) CloseAll(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		<-m.doneCh
		return nil
	}
	m.closed = true
	m.lifeCancel()
	close(m.stopCh)
	clients := make([]*Client, 0, len(m.clients))
	for k, cli := range m.clients {
		delete(m.clients, k)
		clients = append(clients, cli)
	}
	clear(m.sessionWorkspace)
	clear(m.workspaceSessions)
	m.mu.Unlock()
	<-m.doneCh
	return m.shutdownClients(ctx, clients, "manager_closed")
}

func (m *Manager) evictClient(key poolKey, cli *Client, reason string) {
	m.mu.Lock()
	if cur, ok := m.clients[key]; ok && cur == cli {
		delete(m.clients, key)
	}
	m.mu.Unlock()
	m.reportErr(m.shutdownClients(context.Background(), []*Client{cli}, reason))
}

func (m *Manager) reportErr(err error) {
	if err != nil && m.opts.OnError != nil {
		m.opts.OnError(err)
	}
}

func (m *Manager) removeExitedClient(key poolKey, exited *Client) {
	m.mu.Lock()
	removed := false
	if cur, ok := m.clients[key]; ok && cur == exited {
		delete(m.clients, key)
		removed = true
	}
	cb := m.opts.OnServerStopped
	m.mu.Unlock()
	if removed && cb != nil {
		cb(key.workspaceRoot, key.language, "process_exited")
	}
}

func (m *Manager) shutdownClients(parentCtx context.Context, clients []*Client, reason string) error {
	if len(clients) == 0 {
		return nil
	}
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	var wg sync.WaitGroup
	var errMu sync.Mutex
	var errs []error
	for _, cli := range clients {
		wg.Add(1)
		target := cli
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(parentCtx, m.opts.ShutdownTimeout*2)
			err := target.Shutdown(ctx)
			cancel()
			if err != nil {
				errMu.Lock()
				errs = append(errs, fmt.Errorf("shutdown %s: %w", target.Spec().Name, err))
				errMu.Unlock()
			}
			if m.opts.OnServerStopped != nil {
				m.opts.OnServerStopped(target.workspaceRoot, target.Spec().Language, reason)
			}
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}
