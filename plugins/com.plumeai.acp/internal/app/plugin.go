// plugin.go 定义 Antigravity 插件主控制器与 pluginsdk.Server 装配入口，
// 统一复用 pkg/acpkit 与 pkg/enginekit 管理共享进程池、会话存储、模型目录缓存与动作路由。
package app

import (
	"context"
	"encoding/json"
	"fmt"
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

	versionSuccessTTL = 60 * time.Second
	versionFailureTTL = 10 * time.Second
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
		ListModelsForRequest: p.listModelsForRequest,
		ListModels:           p.listModels,
		ListCommands:         p.listCommands,
		RunTurn:              p.runTurn,
		SteerTurn:            p.steerTurn,
		CancelTurn:           p.cancelTurn,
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

func (p *Plugin) checkCLIVersion(ctx context.Context, host *pluginsdk.Host, overridePath string, force bool) (antigravity.VersionCheckResult, error) {
	p.bindHost(host)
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
		Bridge:       p.bridge,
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

// runDiscovery 使用 enginekit.ModelCatalogCache 管理模型目录缓存：
// Force=true 时穿透版本与模型缓存并实时重探 CLI 与模型；任何报错原样冒泡且绝不写正缓存，空模型列表亦不写正缓存。
func (p *Plugin) runDiscovery(ctx context.Context, host *pluginsdk.Host, force bool) (antigravity.DiscoverModelsResult, error) {
	p.bindHost(host)
	settings := p.getSettings(ctx, host)

	var (
		fingerprint string
		resolvedCLI antigravity.VersionCheckResult
		hasCLI      bool
	)
	if force {
		cli, err := p.checkCLIVersion(ctx, host, settings.OverridePath, true)
		if err != nil {
			p.recordDiscoveryFailure(err, antigravity.VersionCheckResult{}, settings.OverridePath)
			return antigravity.DiscoverModelsResult{}, err
		}
		if !cli.Found || !cli.Supported {
			msg := strings.TrimSpace(cli.Error)
			if msg == "" {
				msg = fmt.Sprintf("agy CLI 不可用或版本低于 %s。", antigravity.MinVersion)
			}
			err := pluginapi.NewError(pluginapi.CodeDependencyMissing, msg)
			p.recordDiscoveryFailure(err, cli, settings.OverridePath)
			return antigravity.DiscoverModelsResult{CLI: cli}, err
		}
		resolvedCLI = cli
		fingerprint = cli.Fingerprint
		hasCLI = true
	} else {
		resolved, err := p.bridge.Resolve(ctx, pluginsdk.ProcessResolveRequest{
			Binary:       antigravity.BinaryName,
			OverridePath: strings.TrimSpace(settings.OverridePath),
		})
		if err != nil {
			p.recordDiscoveryFailure(err, antigravity.VersionCheckResult{}, settings.OverridePath)
			return antigravity.DiscoverModelsResult{}, err
		}
		if !resolved.Found {
			msg := fmt.Sprintf("未在本机找到 agy CLI，请安装 Antigravity CLI (>= %s) 并确认已加入 PATH。", antigravity.MinVersion)
			cli := antigravity.VersionCheckResult{Found: false, Error: msg}
			err := pluginapi.NewError(pluginapi.CodeDependencyMissing, msg)
			p.recordDiscoveryFailure(err, cli, settings.OverridePath)
			return antigravity.DiscoverModelsResult{CLI: cli}, err
		}
		fingerprint = resolved.Fingerprint
		resolvedCLI = antigravity.VersionCheckResult{
			Found:         true,
			Path:          resolved.Path,
			Fingerprint:   resolved.Fingerprint,
			SSHEnvVar:     resolved.SSHEnvVar,
			Platform:      resolved.Platform,
			ProtectedDirs: resolved.ProtectedDirs,
		}
	}

	var (
		liveCatalog *antigravity.DiscoveredCatalog
		liveCLI     *antigravity.VersionCheckResult
	)
	catRes, err := p.catalogCache.GetOrFetch(ctx, fingerprint, force, func(fctx context.Context) (enginekit.CatalogSnapshot, error) {
		cli := resolvedCLI
		if !hasCLI {
			checked, cerr := p.checkCLIVersion(fctx, host, settings.OverridePath, false)
			if cerr != nil {
				return enginekit.CatalogSnapshot{}, cerr
			}
			if !checked.Found || !checked.Supported {
				msg := strings.TrimSpace(checked.Error)
				if msg == "" {
					msg = fmt.Sprintf("agy CLI 不可用或版本低于 %s。", antigravity.MinVersion)
				}
				cliCp := checked
				liveCLI = &cliCp
				return enginekit.CatalogSnapshot{}, pluginapi.NewError(pluginapi.CodeDependencyMissing, msg)
			}
			cli = checked
		}
		cliCp := cli
		liveCLI = &cliCp

		cat, derr := antigravity.DiscoverModelsLive(fctx, antigravity.DiscoverModelsOptions{
			Bridge:        p.bridge,
			OverridePath:  settings.OverridePath,
			ClientName:    PluginID,
			ClientVersion: PluginVersion,
			CommandsWait:  p.opts.CommandsWait,
			UsageWait:     p.opts.UsageWait,
		}, cli)
		if derr != nil {
			return enginekit.CatalogSnapshot{}, derr
		}
		catCp := cat
		liveCatalog = &catCp
		return enginekit.CatalogSnapshot{
			SchemaVersion: antigravity.CatalogCacheSchemaVersion,
			Fingerprint:   cli.Fingerprint,
			Version:       cli.Version,
			Models:        toEngineModels(cat.Models),
			Commands:      toEngineSlashCommands(cat.Commands),
			FetchedAtMs:   cat.FetchedAtMs,
		}, nil
	})
	if err != nil {
		errCLI := resolvedCLI
		if liveCLI != nil {
			errCLI = *liveCLI
		}
		p.recordDiscoveryFailure(err, errCLI, settings.OverridePath)
		return antigravity.DiscoverModelsResult{CLI: errCLI}, err
	}

	// 兼容从持久缓存命中的旧版本记录：若版本号低于最低要求则穿透重探。
	if catRes.FromCache {
		if cmp, cerr := antigravity.CompareSemver(catRes.Snapshot.Version, antigravity.MinVersion); cerr != nil || cmp < 0 {
			return p.runDiscovery(ctx, host, true)
		}
	}

	finalCLI := resolvedCLI
	if liveCLI != nil {
		finalCLI = *liveCLI
	} else {
		finalCLI.Version = catRes.Snapshot.Version
		finalCLI.Supported = true
	}

	var finalCat antigravity.DiscoveredCatalog
	if liveCatalog != nil {
		finalCat = *liveCatalog
	} else {
		finalCat = catalogFromSnapshot(catRes.Snapshot)
	}
	res := antigravity.DiscoverModelsResult{
		Catalog:   finalCat,
		CLI:       finalCLI,
		FromCache: catRes.FromCache,
	}

	p.mu.Lock()
	p.modelsError = ""
	cp := res
	p.lastDiscovery = &cp
	cliCp := finalCLI
	p.cachedCLI = &cliCp
	p.cachedCLIOver = settings.OverridePath
	p.cachedCLIAt = time.Now()
	p.mu.Unlock()
	return res, nil
}

func (p *Plugin) recordDiscoveryFailure(err error, cli antigravity.VersionCheckResult, overridePath string) {
	p.mu.Lock()
	p.modelsError = err.Error()
	if cli.Found || cli.Error != "" {
		cp := cli
		p.cachedCLI = &cp
		p.cachedCLIOver = overridePath
		p.cachedCLIAt = time.Now()
	}
	p.mu.Unlock()
}

func (p *Plugin) listModelsForRequest(ctx context.Context, req pluginapi.EngineModelsRequest, host *pluginsdk.Host) (pluginapi.EngineModelsResponse, error) {
	force := req.Force || pluginsdk.EngineModelsForceFromContext(ctx)
	res, err := p.runDiscovery(ctx, host, force)
	if err != nil {
		return pluginapi.EngineModelsResponse{}, err
	}
	return pluginapi.EngineModelsResponse{
		Models:   toEngineModels(res.Catalog.Models),
		Commands: toEngineSlashCommands(res.Catalog.Commands),
	}, nil
}

func (p *Plugin) listModels(ctx context.Context, host *pluginsdk.Host) ([]pluginapi.EngineModel, error) {
	resp, err := p.listModelsForRequest(ctx, pluginapi.EngineModelsRequest{
		EngineID: antigravity.EngineID,
		Force:    pluginsdk.EngineModelsForceFromContext(ctx),
	}, host)
	if err != nil {
		return nil, err
	}
	return resp.Models, nil
}

func (p *Plugin) listCommands(ctx context.Context, host *pluginsdk.Host) ([]pluginapi.EngineSlashCommand, error) {
	cmds := p.resolveKnownSlashCommands(ctx, host)
	return toEngineSlashCommands(cmds), nil
}

func (p *Plugin) resolveKnownSlashCommands(ctx context.Context, host *pluginsdk.Host) []acpkit.SlashCommand {
	p.bindHost(host)
	p.mu.Lock()
	if p.lastDiscovery != nil && len(p.lastDiscovery.Catalog.Commands) > 0 {
		cmds := append([]acpkit.SlashCommand(nil), p.lastDiscovery.Catalog.Commands...)
		p.mu.Unlock()
		return antigravity.FilterSlashCommands(cmds)
	}
	p.mu.Unlock()

	if snap, ok := p.catalogCache.Peek(); ok && len(snap.Commands) > 0 {
		return antigravity.FilterSlashCommands(slashCommandsFromEngine(snap.Commands))
	}
	if host != nil {
		if raw, found, err := host.Store().Get(ctx, antigravity.CatalogCacheStoreKey); err == nil && found && len(raw) > 0 {
			var snap enginekit.CatalogSnapshot
			if json.Unmarshal(raw, &snap) == nil && len(snap.Commands) > 0 {
				return antigravity.FilterSlashCommands(slashCommandsFromEngine(snap.Commands))
			}
		}
	}
	return nil
}

func (p *Plugin) updateCachedSlashCommands(cmds []acpkit.SlashCommand) {
	filtered := antigravity.FilterSlashCommands(cmds)
	p.mu.Lock()
	if p.lastDiscovery == nil {
		p.lastDiscovery = &antigravity.DiscoverModelsResult{}
	}
	p.lastDiscovery.Catalog.Commands = filtered
	p.mu.Unlock()
}

func (p *Plugin) handleStateSync(ctx context.Context, body pluginapi.StateSyncBody) error {
	switch body.Scope {
	case "sessionStore":
		p.sessionStore.HandleStateSync(body)
	case "settings":
		p.mu.Lock()
		p.cachedSettings = nil
		p.mu.Unlock()
		p.invalidateVersionCache()
	}
	return nil
}
