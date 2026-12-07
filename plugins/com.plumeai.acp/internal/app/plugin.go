// plugin.go 定义 Antigravity 插件主控制器与 pluginsdk.Server 装配入口，
// 管理共享进程池、CLI 版本指纹缓存、模型/命令目录缓存与原生 UI 发布状态。
package app

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/acp"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/quota"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/ui"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	PluginID      = "com.plumeai.acp"
	PluginVersion = "0.1.1"

	versionSuccessTTL = 60 * time.Second
	versionFailureTTL = 10 * time.Second
)

// Options 允许测试覆写连接池空闲超时或探测等待时长。
type Options struct {
	IdleTimeout             time.Duration
	CommandsWait            time.Duration
	UsageWait               time.Duration
	UsageTimeout            time.Duration
	TitleTimeout            time.Duration
	MCPReadyWait            time.Duration
	ChildObserverInterval   time.Duration
	DisableUsageAutoSync    bool
	UsagePollInterval       time.Duration
	UsageMinRefetchInterval time.Duration
	UsageStartupDelay       time.Duration
	UsageFailureBackoffMin  time.Duration
	UsageFailureBackoffMax  time.Duration
	NowFunc                 func() time.Time
}

type activeTurnRecord struct {
	turnID          string
	sessionID       string
	profileKey      string
	nativeSessionID string
	permissionMode  string
	readOnly        bool
	conn            *acp.Connection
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

// Plugin 持有 com.plumeai.acp 的全部运行时状态，支持并发回合与多槽位原生 UI 推送。
type Plugin struct {
	opts Options

	mu                 sync.Mutex
	pool               *acp.SharedServerPool
	poolHost           *pluginsdk.Host
	activeTurns        map[string]*activeTurnRecord
	cachedCLI          *antigravity.VersionCheckResult
	cachedCLIOver      string
	cachedCLIAt        time.Time
	cachedSettings     *NormalizedSettings
	lastDiscovery      *antigravity.DiscoverModelsResult
	modelsError        string
	modelsLoading      bool
	lastUsage          *quota.UsageSnapshot
	usageError         string
	usageLoading       bool
	recheckRunning     bool
	usageCircuitOpen   bool
	usageCircuitMsg    string
	usageSignInHold    bool
	usageFailureStreak int
	usageNextAutoAt    time.Time
	usageHost          *pluginsdk.Host
	usagePollCancel    context.CancelFunc
	usagePollDone      chan struct{}
	usagePollKick      chan struct{}
	usageDisposed      bool
	authWarning        string
	hadActiveMeter     bool
	formDraft          *ui.SettingsFormValues
	formError          string
	formSuccess        string
	settingsUI         uiSurfaceBinding
	railMeterUI        uiSurfaceBinding

	settingsRev  atomic.Uint64
	railMeterRev atomic.Uint64
	uiPublishMu  sync.Mutex
}

// NewPlugin 构造插件控制器实例。
func NewPlugin(opts Options) *Plugin {
	return &Plugin{
		opts:        opts,
		activeTurns: make(map[string]*activeTurnRecord),
		settingsUI:  uiSurfaceBinding{surfaceID: ui.SettingsSlotID, slotID: ui.SettingsSlotID},
		railMeterUI: uiSurfaceBinding{surfaceID: ui.RailMeterSlotID, slotID: ui.RailMeterSlotID},
	}
}

// NewServer 构造并完整注册 com.plumeai.acp 的 pluginsdk.Server。
func NewServer(opts Options) (*pluginsdk.Server, *Plugin, error) {
	srv := pluginsdk.New(pluginapi.Identity{
		ID:      PluginID,
		Version: PluginVersion,
		API:     pluginapi.V2_1Range,
	})
	p := NewPlugin(opts)

	if err := srv.Engine(antigravity.EngineID, pluginsdk.EngineHandler{
		ListModels:   p.listModels,
		ListCommands: p.listCommands,
		RunTurn:      p.runTurn,
		SteerTurn:    p.steerTurn,
		CancelTurn:   p.cancelTurn,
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
	if err := srv.OnUIRPC(p.handleUIRPC); err != nil {
		return nil, nil, err
	}
	return srv, p, nil
}

// DisposeAll 关闭全部共享常驻子进程并清理活跃状态。
func (p *Plugin) DisposeAll() {
	p.mu.Lock()
	p.usageDisposed = true
	pool := p.pool
	p.pool = nil
	p.poolHost = nil
	turns := make([]*activeTurnRecord, 0, len(p.activeTurns))
	for _, t := range p.activeTurns {
		turns = append(turns, t)
	}
	clear(p.activeTurns)
	p.mu.Unlock()

	p.stopUsageAutoSync()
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

func (p *Plugin) ensurePool(host *pluginsdk.Host) (*acp.SharedServerPool, error) {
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

	pool, err := acp.NewSharedServerPool(acp.PoolOptions{
		Bridge:      newHostStdioAdapter(host),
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

func (p *Plugin) checkCLIVersion(ctx context.Context, host *pluginsdk.Host, overridePath string, force bool) (antigravity.VersionCheckResult, error) {
	normOver := strings.TrimSpace(overridePath)
	if !force {
		p.mu.Lock()
		if p.cachedCLI != nil && p.cachedCLIOver == normOver {
			ttl := versionFailureTTL
			if p.cachedCLI.Found && p.cachedCLI.Supported {
				ttl = versionSuccessTTL
			}
			if time.Since(p.cachedCLIAt) < ttl {
				cached := *p.cachedCLI
				p.mu.Unlock()
				return cached, nil
			}
		}
		p.mu.Unlock()
	}

	res, err := antigravity.CheckVersion(ctx, antigravity.VersionCheckOptions{
		Bridge:       newHostStdioAdapter(host),
		OverridePath: normOver,
	})
	if err != nil {
		return antigravity.VersionCheckResult{}, err
	}
	p.mu.Lock()
	cp := res
	p.cachedCLI = &cp
	p.cachedCLIOver = normOver
	p.cachedCLIAt = time.Now()
	p.mu.Unlock()
	return res, nil
}

func (p *Plugin) invalidateVersionCache() {
	p.mu.Lock()
	p.cachedCLI = nil
	p.cachedCLIAt = time.Time{}
	p.mu.Unlock()
}

func (p *Plugin) runDiscovery(ctx context.Context, host *pluginsdk.Host, force bool) (antigravity.DiscoverModelsResult, error) {
	settings := p.getSettings(ctx, host)
	var preCLI *antigravity.VersionCheckResult
	if force {
		cli, err := p.checkCLIVersion(ctx, host, settings.OverridePath, true)
		if err != nil {
			return antigravity.DiscoverModelsResult{}, err
		}
		preCLI = &cli
	}
	res, err := antigravity.DiscoverModels(ctx, antigravity.DiscoverModelsOptions{
		Bridge:        newHostStdioAdapter(host),
		Store:         newHostStoreAdapter(host),
		OverridePath:  settings.OverridePath,
		Force:         force,
		VersionResult: preCLI,
		ClientName:    PluginID,
		ClientVersion: PluginVersion,
		CommandsWait:  p.opts.CommandsWait,
		UsageWait:     p.opts.UsageWait,
	})
	p.mu.Lock()
	if err != nil {
		p.modelsError = err.Error()
		if res.CLI.Found || res.CLI.Error != "" {
			cp := res.CLI
			p.cachedCLI = &cp
			p.cachedCLIOver = settings.OverridePath
			p.cachedCLIAt = time.Now()
		}
	} else {
		p.modelsError = ""
		cp := res
		p.lastDiscovery = &cp
		cliCp := res.CLI
		p.cachedCLI = &cliCp
		p.cachedCLIOver = settings.OverridePath
		p.cachedCLIAt = time.Now()
	}
	p.mu.Unlock()
	return res, err
}

func (p *Plugin) listModels(ctx context.Context, host *pluginsdk.Host) ([]pluginapi.EngineModel, error) {
	res, err := p.runDiscovery(ctx, host, false)
	if err != nil {
		return []pluginapi.EngineModel{}, nil
	}
	return toEngineModels(res.Catalog.Models), nil
}

func (p *Plugin) listCommands(ctx context.Context, host *pluginsdk.Host) ([]pluginapi.EngineSlashCommand, error) {
	cmds := p.resolveKnownSlashCommands(ctx, host)
	return toEngineSlashCommands(cmds), nil
}

func (p *Plugin) resolveKnownSlashCommands(ctx context.Context, host *pluginsdk.Host) []acp.SlashCommand {
	p.mu.Lock()
	if p.lastDiscovery != nil && len(p.lastDiscovery.Catalog.Commands) > 0 {
		cmds := append([]acp.SlashCommand(nil), p.lastDiscovery.Catalog.Commands...)
		p.mu.Unlock()
		return antigravity.FilterSlashCommands(cmds)
	}
	p.mu.Unlock()

	if host != nil {
		if raw, found, err := host.Store().Get(ctx, antigravity.CatalogCacheStoreKey); err == nil && found && len(raw) > 0 {
			var cat antigravity.DiscoveredCatalog
			if json.Unmarshal(raw, &cat) == nil && len(cat.Commands) > 0 {
				return antigravity.FilterSlashCommands(cat.Commands)
			}
		}
	}
	return nil
}

func (p *Plugin) updateCachedSlashCommands(cmds []acp.SlashCommand) {
	filtered := antigravity.FilterSlashCommands(cmds)
	p.mu.Lock()
	if p.lastDiscovery == nil {
		p.lastDiscovery = &antigravity.DiscoverModelsResult{}
	}
	p.lastDiscovery.Catalog.Commands = filtered
	p.mu.Unlock()
}

func (p *Plugin) handleStateSync(ctx context.Context, body pluginapi.StateSyncBody) error {
	if body.Scope == "settings" {
		p.mu.Lock()
		p.cachedSettings = nil
		p.mu.Unlock()
		p.invalidateVersionCache()
	}
	return nil
}
