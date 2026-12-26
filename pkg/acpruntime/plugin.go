// plugin.go 实现单引擎可信直跑 ACP 插件的生命周期、连接池、状态同步、会话删除清理与 main 入口。
package acpruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

type activeTurnRecord struct {
	turnID          string
	sessionID       string
	profileKey      string
	nativeSessionID string
	permissionMode  string
	readOnly        bool
	conn            *acpkit.Connection
	procPID         int
	procBaselineCh  <-chan map[int]struct{}
	bgGuard         *BackgroundTaskGuard
	promptDone      chan struct{}
	cancel          context.CancelFunc
	interactCtx     context.Context
	interactCancel  context.CancelFunc
	promptCtx       context.Context
	flight          *turnFlight

	mu              sync.Mutex
	cancelRequested bool
	closed          bool
	cancelOnce      sync.Once
}

type uiSurfaceBinding struct {
	mounted   bool
	surfaceID string
	slotID    string
}

// Plugin 封装单个 ACP 引擎插件的完整运行态（零跨引擎共享状态）。
type Plugin struct {
	cfg          Config
	opts         Options
	router       enginekit.ActionRouter
	sessionStore *enginekit.SessionBindingStore[acpkit.PersistedSessionState]
	catalogCache *enginekit.ModelCatalogCache

	mu             sync.Mutex
	host           *pluginsdk.Host
	pool           *acpkit.SharedServerPool
	cachedSettings *NormalizedSettings
	cachedCLI      *VersionCheckResult
	cachedCLIOver  string
	cachedCLIAt    time.Time
	lastDigest     string
	lastDiscovery  *DiscoverModelsResult
	modelsError    string
	modelsLoading  bool
	authWarning    string

	activeTurns          map[string]*activeTurnRecord
	sessionProfile       map[string]string
	lastSysPrompt        map[string]string
	remoteDeleteSessions map[string]bool
	bgGuards             map[*acpkit.Connection]*BackgroundTaskGuard

	settingsUI     uiSurfaceBinding
	recheckRunning bool
	formDraft      *SettingsFormValues
	formError      string
	formSuccess    string
	disposed       bool

	uiPublishMu sync.Mutex
	settingsRev atomic.Uint64
}

// NewPlugin 构造单引擎 ACP 插件运行时并绑定会话存储、目录缓存与可选配额扩展。
func NewPlugin(cfg Config) *Plugin {
	if cfg.ToolConcurrency <= 0 {
		cfg.ToolConcurrency = DefaultToolConcurrency
	}
	if cfg.SettingsSlotID == "" {
		cfg.SettingsSlotID = cfg.Engine.ID + "-settings"
	}
	if cfg.SettingsPriority <= 0 {
		cfg.SettingsPriority = 20
	}
	if cfg.Engine.Dialect == nil {
		cfg.Engine.Dialect = acpkit.BaseDialect{ProviderName: cfg.Engine.ID}
	}
	p := &Plugin{
		cfg:                  cfg,
		opts:                 cfg.Options,
		activeTurns:          make(map[string]*activeTurnRecord),
		sessionProfile:       make(map[string]string),
		lastSysPrompt:        make(map[string]string),
		remoteDeleteSessions: make(map[string]bool),
		bgGuards:             make(map[*acpkit.Connection]*BackgroundTaskGuard),
		settingsUI:           uiSurfaceBinding{surfaceID: cfg.SettingsSlotID, slotID: cfg.SettingsSlotID},
	}
	kv := &pluginKVStore{plugin: p}
	p.sessionStore = enginekit.NewSessionBindingStore[acpkit.PersistedSessionState](SessionKeyACPSession, nil).
		WithOnEvicted(p.onSessionStoreEvicted)
	p.catalogCache = enginekit.NewModelCatalogCache(enginekit.ModelCatalogCacheOptions{
		Store:         kv,
		StoreKey:      CatalogCacheStoreKey,
		SchemaVersion: CatalogCacheSchemaVersion,
		Now:           cfg.Options.NowFunc,
	})
	p.router = enginekit.ActionRouter{
		Default: p.runStandardTurn,
		Oneshot: p.runOneshotTurn,
		Title:   p.runTitleTurn,
		Compact: p.runCompactTurn,
		Fork:    p.runForkTurn,
	}
	if cfg.Quota != nil {
		cfg.Quota.Bind(p)
	}
	return p
}

// NewServer 构造并完整注册单引擎 ACP 插件的 v2.3 直跑 pluginsdk.Server。
func NewServer(cfg Config) (*pluginsdk.Server, *Plugin, error) {
	id := cfg.Identity
	if id.API.Major == 0 {
		id.API = APIVersionRange
	}
	srv := pluginsdk.New(id)
	concurrency := cfg.ToolConcurrency
	if concurrency <= 0 {
		concurrency = DefaultToolConcurrency
	}
	if err := srv.WithToolConcurrency(concurrency); err != nil {
		return nil, nil, err
	}
	p := NewPlugin(cfg)

	if err := srv.Engine(cfg.Engine.ID, pluginsdk.EngineHandler{
		ListModels: p.listModels,
		RunTurn:    p.runTurn,
		SteerTurn:  p.steerTurn,
		CancelTurn: p.cancelTurn,
	}); err != nil {
		return nil, nil, err
	}
	if err := srv.OnStateSync(p.handleStateSync); err != nil {
		return nil, nil, err
	}
	if err := srv.OnHook(string(pluginapi.EventSessionDeleted), p.handleSessionDeleted); err != nil {
		return nil, nil, err
	}
	if err := srv.OnLocaleChanged(func(ctx context.Context, _ string, host *pluginsdk.Host) error {
		p.bindHost(host)
		p.PublishAllMountedUI(ctx, host)
		return nil
	}); err != nil {
		return nil, nil, err
	}
	if err := srv.OnUIMount(p.handleUIMount); err != nil {
		return nil, nil, err
	}
	if err := srv.OnUIUnmount(p.handleUIUnmount); err != nil {
		return nil, nil, err
	}
	if err := srv.OnUIAction(p.handleUIAction); err != nil {
		return nil, nil, err
	}
	return srv, p, nil
}

// RunMain 作为各薄 ACP 插件 main() 的标准入口：优先拦截 MCP Stdio Bridge 子进程模式，否则启动 v2.3 插件服务。
func RunMain(cfg Config) {
	if HasMCPStdioBridgeFlag(os.Args[1:]) {
		if err := enginekit.RunMCPStdioBridge(context.Background(), os.Stdin, os.Stdout); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "[%s] mcp stdio bridge error: %v\n", cfg.Identity.ID, err)
			os.Exit(1)
		}
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv, plugin, err := NewServer(cfg)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "[%s] init server failed: %v\n", cfg.Identity.ID, err)
		os.Exit(1)
	}
	defer plugin.DisposeAll()

	if err := srv.Serve(ctx, os.Stdin, os.Stdout); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "[%s] serve error: %v\n", cfg.Identity.ID, err)
		os.Exit(1)
	}
}

// HasMCPStdioBridgeFlag 判断启动参数是否请求进入内置 MCP Stdio 桥接模式。
func HasMCPStdioBridgeFlag(args []string) bool {
	for _, a := range args {
		if a == enginekit.MCPStdioBridgeFlag {
			return true
		}
	}
	return false
}

// DisposeAll 关闭共享常驻子进程并清理活跃回合、后台任务守卫与可选配额扩展状态。
func (p *Plugin) DisposeAll() {
	if p.cfg.Quota != nil {
		p.cfg.Quota.Dispose()
	}

	p.mu.Lock()
	p.disposed = true
	pool := p.pool
	p.pool = nil
	turns := make([]*activeTurnRecord, 0, len(p.activeTurns))
	for _, t := range p.activeTurns {
		turns = append(turns, t)
	}
	clear(p.activeTurns)
	for _, g := range p.bgGuards {
		g.ResetAll()
	}
	clear(p.bgGuards)
	p.mu.Unlock()

	for _, t := range turns {
		if t.interactCancel != nil {
			t.interactCancel()
		}
		if t.cancel != nil {
			t.cancel()
		}
	}
	if pool != nil {
		pool.DisposeAll()
	}
}

func (p *Plugin) pluginID() string {
	return p.cfg.Identity.ID
}

func (p *Plugin) pluginVersion() string {
	return p.cfg.Identity.Version
}

func (p *Plugin) bindHost(host *pluginsdk.Host) {
	if host == nil {
		return
	}
	p.mu.Lock()
	p.host = host
	p.mu.Unlock()
}

// Host 返回当前已绑定的宿主句柄。
func (p *Plugin) Host() *pluginsdk.Host {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.host
}

// Now 返回当前时间（支持测试注入时钟）。
func (p *Plugin) Now() time.Time {
	if p.opts.NowFunc != nil {
		return p.opts.NowFunc()
	}
	return time.Now()
}

// ResolveFunc 返回二进制解析函数。
func (p *Plugin) resolveBinaryFn() ResolveFunc {
	if p.opts.Resolve != nil {
		return p.opts.Resolve
	}
	return enginekit.ResolveBinary
}

// SpawnFunc 返回直跑子进程启动函数。
func (p *Plugin) SpawnFunc() SpawnFunc {
	if p.opts.Spawn != nil {
		return p.opts.Spawn
	}
	return enginekit.SpawnDirectProcess
}

// ActiveTurnCount 返回当前正在执行中的回合数。
func (p *Plugin) ActiveTurnCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.activeTurns)
}

// HasMountedSettingsUI 返回原生设置页是否处于挂载可见状态。
func (p *Plugin) HasMountedSettingsUI() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.settingsUI.mounted
}

// CurrentOverridePath 返回当前生效的 CLI 覆盖路径配置。
func (p *Plugin) CurrentOverridePath(ctx context.Context, host *pluginsdk.Host) string {
	return p.getSettings(ctx, host).OverridePath
}

// CheckCLI 执行本引擎的 CLI 检测与版本门禁检查。
func (p *Plugin) CheckCLI(ctx context.Context, host *pluginsdk.Host, overridePath string, force bool) (VersionCheckResult, error) {
	return p.checkCLIVersion(ctx, host, overridePath, force)
}

func (p *Plugin) selfExecutable() string {
	if strings.TrimSpace(p.opts.SelfExecutable) != "" {
		return strings.TrimSpace(p.opts.SelfExecutable)
	}
	if exe, err := os.Executable(); err == nil {
		return exe
	}
	return ""
}

func (p *Plugin) ensurePool() (*acpkit.SharedServerPool, error) {
	p.mu.Lock()
	if p.pool != nil {
		pool := p.pool
		p.mu.Unlock()
		return pool, nil
	}
	p.mu.Unlock()

	pool, err := acpkit.NewSharedServerPool(acpkit.PoolOptions{
		Spawn:              p.SpawnFunc(),
		Dialect:            p.cfg.Engine.Dialect,
		ClientInfo:         acpkit.ClientInfo{Name: p.pluginID(), Version: p.pluginVersion()},
		ClientCapabilities: p.cfg.Engine.BuildClientCapabilities(),
		IdleTimeout:        p.opts.IdleTimeout,
		OnRetire: func(_ string, _ string) {
			p.pruneClosedBackgroundGuards()
		},
	})
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	if p.pool != nil {
		existing := p.pool
		p.mu.Unlock()
		pool.DisposeAll()
		return existing, nil
	}
	p.pool = pool
	p.mu.Unlock()
	return pool, nil
}

func (p *Plugin) getPool() *acpkit.SharedServerPool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pool
}

func (p *Plugin) retirePool() int {
	p.mu.Lock()
	pool := p.pool
	p.pool = nil
	p.mu.Unlock()
	if pool == nil {
		return 0
	}
	size := pool.Size()
	pool.DisposeAll()
	return size
}

func (p *Plugin) backgroundGuardFor(conn *acpkit.Connection) *BackgroundTaskGuard {
	if conn == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for c, g := range p.bgGuards {
		if c == nil || c.IsClosed() {
			g.ResetAll()
			delete(p.bgGuards, c)
		}
	}
	g := p.bgGuards[conn]
	if g == nil {
		g = NewBackgroundTaskGuard()
		p.bgGuards[conn] = g
	}
	return g
}

func (p *Plugin) pruneClosedBackgroundGuards() {
	p.mu.Lock()
	for c, g := range p.bgGuards {
		if c == nil || c.IsClosed() {
			g.ResetAll()
			delete(p.bgGuards, c)
		}
	}
	p.mu.Unlock()
}

func (p *Plugin) otherActiveTurnsOnProfile(profileKey, excludeTurnID string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	count := 0
	for id, rec := range p.activeTurns {
		if id == excludeTurnID || rec == nil {
			continue
		}
		if rec.profileKey == profileKey {
			count++
		}
	}
	return count
}

func (p *Plugin) handleStateSync(_ context.Context, body pluginapi.StateSyncBody) error {
	switch body.Scope {
	case "sessionStore":
		// 仅清理本地内存镜像，绝不向远端 CLI 发 session/delete 或 session/close。
		p.sessionStore.HandleStateSync(body)
	case "settings":
		p.mu.Lock()
		p.cachedSettings = nil
		p.cachedCLI = nil
		p.cachedCLIAt = time.Time{}
		p.mu.Unlock()
	case "store":
		var data struct {
			Key string `json:"key"`
		}
		_ = json.Unmarshal(body.Data, &data)
		key := strings.TrimSpace(data.Key)
		if key == "" || key == CatalogCacheStoreKey {
			p.catalogCache.EvictMemory()
		}
	}
	return nil
}

func (p *Plugin) onSessionStoreEvicted(sessionID string, prev acpkit.PersistedSessionState, hadPrev bool) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return
	}
	p.mu.Lock()
	delete(p.lastSysPrompt, sid)
	allowRemote := p.remoteDeleteSessions[sid]
	delete(p.remoteDeleteSessions, sid)
	var (
		profileKey string
		pool       *acpkit.SharedServerPool
	)
	if allowRemote {
		profileKey = p.sessionProfile[sid]
		delete(p.sessionProfile, sid)
		pool = p.pool
	}
	p.mu.Unlock()

	if !allowRemote || !hadPrev || strings.TrimSpace(prev.NativeSessionID) == "" || pool == nil || profileKey == "" {
		return
	}
	entry := pool.Get(profileKey)
	if entry == nil || entry.Conn == nil || entry.Conn.IsClosed() {
		return
	}
	if guard := p.backgroundGuardFor(entry.Conn); guard != nil {
		guard.ClearSession(prev.NativeSessionID)
	}
	cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if entry.Conn.SupportsSessionDelete() {
		_ = pool.DeleteSession(cleanCtx, profileKey, prev.NativeSessionID, 5*time.Second)
	} else if entry.Conn.SupportsSessionClose() {
		_ = pool.CloseSession(cleanCtx, profileKey, prev.NativeSessionID, 5*time.Second)
	}
}

func (p *Plugin) lastSystemPromptFor(sessionID string) string {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lastSysPrompt[sid]
}

func (p *Plugin) rememberSystemPrompt(sessionID, text string) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return
	}
	p.mu.Lock()
	if strings.TrimSpace(text) == "" {
		delete(p.lastSysPrompt, sid)
	} else {
		p.lastSysPrompt[sid] = text
	}
	p.mu.Unlock()
}

func (p *Plugin) handleSessionDeleted(ctx context.Context, ev pluginapi.HookEvent) error {
	sessionID := strings.TrimSpace(ev.SessionID)
	if sessionID == "" {
		return nil
	}
	host := p.Host()
	if _, cached := p.sessionStore.Cached(sessionID); !cached && host != nil {
		_, _, _ = p.sessionStore.Load(ctx, sessionID, host.SessionStore(sessionID))
	}
	p.mu.Lock()
	p.remoteDeleteSessions[sessionID] = true
	p.mu.Unlock()

	p.sessionStore.Evict(sessionID)

	p.mu.Lock()
	delete(p.remoteDeleteSessions, sessionID)
	delete(p.sessionProfile, sessionID)
	p.mu.Unlock()
	return nil
}
