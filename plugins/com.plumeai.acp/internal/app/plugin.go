// plugin.go 定义 Antigravity 插件主控制器与 pluginsdk.Server 装配入口，
// 统一复用 pkg/acpkit 与 pkg/enginekit 管理共享进程池、会话存储、模型目录缓存与动作路由。
package app

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/quota"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/ui"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	PluginID      = "com.plumeai.acp"
	PluginVersion = "0.2.0"
)

// Options 允许测试覆写连接池空闲超时或探测等待时长。
type Options struct {
	IdleTimeout  time.Duration
	CommandsWait time.Duration
	UsageWait    time.Duration
	UsageTimeout time.Duration
	TitleTimeout time.Duration
	NowFunc      func() time.Time
}

type activeTurnRecord struct {
	turnID          string
	sessionID       string
	profileKey      string
	nativeSessionID string
	permissionMode  string
	readOnly        bool
	conn            *acpkit.Connection
	promptDone      chan struct{}
	cancel          context.CancelFunc
	interactCtx     context.Context
	interactCancel  context.CancelFunc
	promptCtx       context.Context
	flight          *turnFlight
	cancelOnce      sync.Once
	mu              sync.Mutex
	cancelRequested bool
	closed          bool
}

type uiSurfaceBinding struct {
	mounted   bool
	surfaceID string
	slotID    string
}

// Plugin 持有 com.plumeai.acp 的全部运行时状态，支持并发回合、手动按需配额查询与多槽位原生 UI 推送。
type Plugin struct {
	opts Options

	bridge       *enginekit.HostStdioBridge
	sessionStore *enginekit.SessionBindingStore[acpkit.PersistedSessionState]
	catalogCache *enginekit.ModelCatalogCache
	router       enginekit.ActionRouter

	mu               sync.Mutex
	pool             *acpkit.SharedServerPool
	poolHost         *pluginsdk.Host
	activeTurns      map[string]*activeTurnRecord
	cachedCLI        *antigravity.VersionCheckResult
	cachedCLIOver    string
	cachedCLIAt      time.Time
	cachedSettings   *NormalizedSettings
	lastDiscovery    *antigravity.DiscoverModelsResult
	modelsError      string
	modelsLoading    bool
	lastUsage        *quota.UsageSnapshot
	usageError       string
	usageLoading     bool
	recheckRunning   bool
	usageCircuitOpen bool
	usageCircuitMsg  string
	authWarning      string
	hadActiveMeter   bool
	formDraft        *ui.SettingsFormValues
	formError        string
	formSuccess      string
	settingsUI       uiSurfaceBinding
	railMeterUI      uiSurfaceBinding

	settingsRev  atomic.Uint64
	railMeterRev atomic.Uint64
	uiPublishMu  sync.Mutex
}

// NewPlugin 构造插件控制器实例并装配 enginekit 通用组件。
func NewPlugin(opts Options) *Plugin {
	bridge := enginekit.NewHostStdioBridge(nil)
	p := &Plugin{
		opts:         opts,
		bridge:       bridge,
		sessionStore: enginekit.NewSessionBindingStore[acpkit.PersistedSessionState](SessionKeyACPSession, nil),
		catalogCache: enginekit.NewModelCatalogCache(enginekit.ModelCatalogCacheOptions{
			Store:         &bridgeKVStore{bridge: bridge},
			StoreKey:      antigravity.CatalogCacheStoreKey,
			SchemaVersion: antigravity.CatalogCacheSchemaVersion,
			Now:           opts.NowFunc,
		}),
		activeTurns: make(map[string]*activeTurnRecord),
		settingsUI:  uiSurfaceBinding{surfaceID: ui.SettingsSlotID, slotID: ui.SettingsSlotID},
		railMeterUI: uiSurfaceBinding{surfaceID: ui.RailMeterSlotID, slotID: ui.RailMeterSlotID},
	}
	p.router = enginekit.ActionRouter{
		Default: p.runStandardTurn,
		Oneshot: p.runOneshotTurn,
		Title:   p.runTitleTurn,
		Compact: p.runCompactTurn,
		Fork:    p.runForkTurn,
	}
	return p
}

// NewServer 构造并完整注册 com.plumeai.acp 的 v2.2 pluginsdk.Server。
func NewServer(opts Options) (*pluginsdk.Server, *Plugin, error) {
	srv := pluginsdk.New(pluginapi.Identity{
		ID:      PluginID,
		Version: PluginVersion,
		API:     pluginapi.V2_2Range,
	})
	p := NewPlugin(opts)

	if err := srv.Engine(antigravity.EngineID, pluginsdk.EngineHandler{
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
	if err := srv.OnLocaleChanged(func(ctx context.Context, _ string, host *pluginsdk.Host) error {
		p.publishAllMountedUI(ctx, host)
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

// DisposeAll 关闭全部共享常驻子进程并清理活跃状态。
func (p *Plugin) DisposeAll() {
	p.mu.Lock()
	pool := p.pool
	p.pool = nil
	p.poolHost = nil
	turns := make([]*activeTurnRecord, 0, len(p.activeTurns))
	for _, t := range p.activeTurns {
		turns = append(turns, t)
	}
	clear(p.activeTurns)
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

func (p *Plugin) bindHost(host *pluginsdk.Host) {
	if host != nil {
		p.bridge.BindHost(host)
	}
}

func (p *Plugin) now() time.Time {
	if p.opts.NowFunc != nil {
		return p.opts.NowFunc()
	}
	return time.Now()
}

func (p *Plugin) ensurePool(host *pluginsdk.Host) (*acpkit.SharedServerPool, error) {
	p.bindHost(host)
	p.mu.Lock()
	if p.pool != nil && p.poolHost == host {
		pool := p.pool
		p.mu.Unlock()
		return pool, nil
	}
	oldPool := p.pool
	p.pool = nil
	p.poolHost = nil
	p.mu.Unlock()

	if oldPool != nil {
		oldPool.DisposeAll()
	}

	pool, err := acpkit.NewSharedServerPool(acpkit.PoolOptions{
		Bridge:      p.bridge,
		Dialect:     antigravity.DefaultDialect,
		ClientInfo:  acpkit.ClientInfo{Name: PluginID, Version: PluginVersion},
		IdleTimeout: p.opts.IdleTimeout,
	})
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	if p.pool == nil {
		p.pool = pool
		p.poolHost = host
		p.mu.Unlock()
		return pool, nil
	}
	existing := p.pool
	p.mu.Unlock()
	pool.DisposeAll()
	return existing, nil
}

func (p *Plugin) retireAllPools() int {
	p.mu.Lock()
	pool := p.pool
	p.pool = nil
	p.poolHost = nil
	p.mu.Unlock()
	if pool == nil {
		return 0
	}
	n := pool.Size()
	pool.DisposeAll()
	return n
}

func (p *Plugin) handleStateSync(_ context.Context, body pluginapi.StateSyncBody) error {
	switch body.Scope {
	case "sessionStore":
		p.sessionStore.HandleStateSync(body)
	case "settings":
		p.mu.Lock()
		p.cachedSettings = nil
		p.mu.Unlock()
		p.invalidateVersionCache()
	case "store":
		var data struct {
			Key string `json:"key"`
		}
		_ = json.Unmarshal(body.Data, &data)
		key := strings.TrimSpace(data.Key)
		// 仅驱逐内存镜像，绝不反向删除已落盘的宿主 KV 缓存。
		if key == "" || key == antigravity.CatalogCacheStoreKey {
			p.catalogCache.EvictMemory()
		}
	}
	return nil
}
