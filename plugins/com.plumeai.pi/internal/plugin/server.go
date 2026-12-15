// Package plugin 装配 com.plumeai.pi v2.2 原生外部引擎服务端、宿主能力桥接、原生设置页与生命周期同步。
//
// server.go 负责 Plugin 构造、pluginsdk.Server 回调注册与 engine.* 请求分派。
package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/engine"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/host"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	// PluginID 是本插件的唯一反向域名标识（与 manifest.json 与目录名严格一致）。
	PluginID = "com.plumeai.pi"
	// PluginVersion 是本插件的编译期 SemVer 版本（与 manifest.json 保持一致）。
	PluginVersion = "0.1.0"
	// EngineID 是 manifest.json 中声明的外部引擎 ID。
	EngineID = engine.EngineID
)

// Options 配置 Plugin 实例（测试可注入假 ProcessStdio、自定义桥接目录与超时）。
type Options struct {
	ProcessStdio       protocol.ProcessStdio
	BridgeDir          string
	Logger             protocol.Logger
	IdleTimeout        time.Duration
	DisableIdleTimeout bool
	// ExtUIDebounce 可覆盖 setStatus/setWidget 轻槽位节流窗口；nil 使用默认 60ms，指针指向 0 表示同步即时发布（用于测试）。
	ExtUIDebounce *time.Duration
}

type hostBridge struct {
	overrideStdio protocol.ProcessStdio
	sdkBridge     *enginekit.HostStdioBridge
}

func newHostBridge(override protocol.ProcessStdio) *hostBridge {
	return &hostBridge{
		overrideStdio: override,
		sdkBridge:     enginekit.NewHostStdioBridge(nil),
	}
}

func (b *hostBridge) bind(h *pluginsdk.Host) {
	if h != nil {
		b.sdkBridge.BindHost(h)
	}
}

func (b *hostBridge) currentHost() *pluginsdk.Host { return b.sdkBridge.Host() }

func (b *hostBridge) stdio() (protocol.ProcessStdio, error) {
	if b.overrideStdio != nil {
		return b.overrideStdio, nil
	}
	if b.sdkBridge.Host() == nil {
		return nil, errors.New("pi plugin host transport is not bound yet")
	}
	return b.sdkBridge, nil
}

func (b *hostBridge) Resolve(ctx context.Context, req pluginsdk.ProcessResolveRequest) (enginekit.ResolveResult, error) {
	s, err := b.stdio()
	if err != nil {
		return enginekit.ResolveResult{}, err
	}
	return s.Resolve(ctx, req)
}

func (b *hostBridge) Spawn(ctx context.Context, req pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
	s, err := b.stdio()
	if err != nil {
		return pluginsdk.ProcessSpawnResult{}, err
	}
	return s.Spawn(ctx, req)
}

func (b *hostBridge) Write(ctx context.Context, procID string, data []byte) (pluginsdk.ProcessWriteResult, error) {
	s, err := b.stdio()
	if err != nil {
		return pluginsdk.ProcessWriteResult{}, err
	}
	return s.Write(ctx, procID, data)
}

func (b *hostBridge) CloseStdin(ctx context.Context, procID string) error {
	s, err := b.stdio()
	if err != nil {
		return err
	}
	return s.CloseStdin(ctx, procID)
}

func (b *hostBridge) Kill(ctx context.Context, procID string, force bool) (pluginsdk.ProcessKillResult, error) {
	s, err := b.stdio()
	if err != nil {
		return pluginsdk.ProcessKillResult{}, err
	}
	return s.Kill(ctx, procID, force)
}

func (b *hostBridge) OnEvent(procID string, fn func(pluginapi.ProcessStdioEvent)) func() {
	s, err := b.stdio()
	if err != nil {
		return func() {}
	}
	return s.OnEvent(procID, fn)
}

func (b *hostBridge) Get(ctx context.Context, key string) (json.RawMessage, bool, error) {
	if h := b.currentHost(); h != nil {
		return h.Store().Get(ctx, key)
	}
	return nil, false, nil
}

func (b *hostBridge) Set(ctx context.Context, key string, value any) error {
	if h := b.currentHost(); h != nil {
		return h.Store().Set(ctx, key, value)
	}
	return nil
}

func (b *hostBridge) Delete(ctx context.Context, key string) error {
	if h := b.currentHost(); h != nil {
		return h.Store().Delete(ctx, key)
	}
	return nil
}

// Plugin 封装 Pi Coding Agent 原生插件的全部运行态组件。
type Plugin struct {
	server     *pluginsdk.Server
	bridge     *hostBridge
	pool       *host.PiPool
	discovery  *engine.DiscoveryService
	packages   *engine.PackageService
	sessions   *engine.SessionCoordinator
	extUI      *extUIStateManager
	turnRouter enginekit.ActionRouter
	logger     protocol.Logger

	mu               sync.Mutex
	settingsRev      uint64
	settingsMounted  bool
	lastCLI          engine.CLIInfo
	lastModels       []pluginapi.EngineModel
	lastModelsCache  bool
	lastModelsErr    string
	lastRuntimeErr   string
	draft            *SettingsFormDraft
	refreshingModels bool
	restartingPool   bool

	lastPackages    []engine.PiPackage
	packagesLoaded  bool
	packagesLoading bool
	packagesErr     string
	pkgOpRunning    bool
	pkgSourceInput  string
	pkgSourceErr    string
	pkgFeedbackTone uischema.Tone
	pkgFeedbackMsg  string
	pendingPkgOp    *PendingPackageOp
}

// New 构造并装配 com.plumeai.pi v2.2 原生插件服务端。
func New(opts Options) (*Plugin, error) {
	logger := opts.Logger
	if logger == nil {
		logger = protocol.NewStderrLogger(PluginID)
	}
	hb := newHostBridge(opts.ProcessStdio)
	p := &Plugin{bridge: hb, logger: logger}

	extDebounce := defaultExtUIDebounce
	if opts.ExtUIDebounce != nil {
		extDebounce = *opts.ExtUIDebounce
	}
	p.extUI = newExtUIStateManager(hb.currentHost, logger, extDebounce)

	p.pool = host.New(host.Options{
		ProcessStdio:       hb,
		GetSettings:        p.readSettings,
		BridgeDir:          opts.BridgeDir,
		IdleTimeout:        opts.IdleTimeout,
		DisableIdleTimeout: opts.DisableIdleTimeout,
		Logger:             logger,
	})
	p.discovery = engine.NewDiscoveryService(engine.DiscoveryOptions{
		ProcessStdio: hb,
		Pool:         p.pool,
		Store:        hb,
		GetSettings:  p.readSettings,
		Logger:       logger,
	})
	p.packages = engine.NewPackageService(engine.PackageServiceOptions{
		ProcessStdio: hb,
		GetSettings:  p.readSettings,
		Logger:       logger,
	})
	p.sessions = engine.NewSessionCoordinator(engine.SessionOptions{
		Pool:              p.pool,
		Discovery:         p.discovery,
		GetSettings:       p.readSettings,
		Logger:            logger,
		OnExtensionStatus: p.extUI.SetStatus,
		OnExtensionWidget: p.extUI.SetWidget,
		OnSessionCleared:  p.extUI.ClearSession,
	})

	wrapTurn := func(fn func(context.Context, engine.TurnRun) pluginapi.EngineTurnResult) enginekit.TurnActionFunc {
		return func(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
			return fn(ctx, engine.SDKTurnRun{Run: run}), nil
		}
	}
	p.turnRouter = enginekit.ActionRouter{
		Default: wrapTurn(p.sessions.RunStandardTurn),
		Oneshot: wrapTurn(p.sessions.RunOneshotTurn),
		Title:   wrapTurn(p.sessions.RunTitleTurn),
		Compact: wrapTurn(p.sessions.RunCompactTurn),
		Revert:  wrapTurn(p.sessions.RunRevertTurn),
		Fork:    wrapTurn(p.sessions.RunForkTurn),
	}

	srv := pluginsdk.New(pluginapi.Identity{
		ID:      PluginID,
		Version: PluginVersion,
		API:     pluginapi.V2_2Range,
	})
	if err := srv.Engine(EngineID, pluginsdk.EngineHandler{
		ListModels: p.handleListModels,
		RunTurn:    p.handleRunTurn,
		SteerTurn:  p.handleSteerTurn,
		CancelTurn: p.handleCancelTurn,
	}); err != nil {
		return nil, err
	}
	if err := srv.OnUIMount(p.handleUIMount); err != nil {
		return nil, err
	}
	if err := srv.OnUIUnmount(p.handleUIUnmount); err != nil {
		return nil, err
	}
	if err := srv.OnUIAction(p.handleUIAction); err != nil {
		return nil, err
	}
	if err := srv.OnLocaleChanged(p.handleLocaleChanged); err != nil {
		return nil, err
	}
	if err := srv.OnStateSync(p.handleStateSync); err != nil {
		return nil, err
	}
	if err := srv.OnHook(string(pluginapi.EventSessionDeleted), p.handleSessionCleanupHook); err != nil {
		return nil, err
	}
	if err := srv.OnHook(string(pluginapi.EventSessionClosed), p.handleSessionCleanupHook); err != nil {
		return nil, err
	}
	p.server = srv
	return p, nil
}

// Server 返回底层 pluginsdk.Server。
func (p *Plugin) Server() *pluginsdk.Server { return p.server }

// Shutdown 优雅释放全部运行中的 Pi 子进程与已发布的扩展轻槽位。
func (p *Plugin) Shutdown(_ string) {
	if p.extUI != nil {
		p.extUI.Close()
	}
	if p.pool != nil {
		p.pool.Dispose()
	}
}

func (p *Plugin) handleSessionCleanupHook(_ context.Context, ev pluginapi.HookEvent) error {
	if p.extUI != nil && strings.TrimSpace(ev.SessionID) != "" {
		p.extUI.ClearSession(ev.SessionID)
	}
	return nil
}

func (p *Plugin) handleListModels(ctx context.Context, req pluginapi.EngineModelsRequest, h *pluginsdk.Host) (pluginapi.EngineModelsResponse, error) {
	p.bridge.bind(h)
	res, err := p.discovery.ListModels(ctx, req.Force)
	p.recordModelsDiscovery(ctx, h, res, err)
	if err != nil {
		return pluginapi.EngineModelsResponse{}, wrapDiscoveryError(err, res.Error)
	}
	cmds := res.Commands
	if strings.TrimSpace(req.CWD) != "" {
		cmds = p.discovery.ListCommandsForCWD(ctx, req.CWD)
	}
	return pluginapi.EngineModelsResponse{
		Models:   res.Models,
		Commands: cmds,
	}, nil
}

func (p *Plugin) recordModelsDiscovery(ctx context.Context, h *pluginsdk.Host, res engine.ListModelsResult, err error) {
	p.mu.Lock()
	p.lastCLI = res.CLI
	p.lastModelsErr = res.Error
	if err == nil {
		p.lastModels = append([]pluginapi.EngineModel(nil), res.Models...)
		p.lastModelsCache = res.FromCache
	}
	mounted := p.settingsMounted
	p.mu.Unlock()
	if mounted {
		p.publishNativeSettings(ctx, h)
	}
}

func (p *Plugin) handleRunTurn(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
	p.bridge.bind(run.Host)
	return p.turnRouter.Dispatch(ctx, run)
}

func (p *Plugin) handleSteerTurn(ctx context.Context, req pluginapi.EngineTurnSteerRequest, h *pluginsdk.Host) (pluginapi.EngineTurnSteerResponse, error) {
	p.bridge.bind(h)
	return p.sessions.SteerTurn(ctx, req), nil
}

func (p *Plugin) handleCancelTurn(_ context.Context, body pluginapi.EngineTurnCancelBody, h *pluginsdk.Host) error {
	p.bridge.bind(h)
	p.sessions.CancelTurn(body)
	return nil
}

func (p *Plugin) handleStateSync(_ context.Context, body pluginapi.StateSyncBody) error {
	if body.Scope == "sessionStore" {
		p.sessions.HandleStateSync(body)
		return nil
	}
	if body.Scope == "store" {
		var data struct {
			Key string `json:"key"`
		}
		_ = json.Unmarshal(body.Data, &data)
		key := strings.TrimSpace(data.Key)
		if key == "" || key == engine.ModelCacheStoreKey {
			p.discovery.EvictModelCacheMemory()
		}
	}
	return nil
}

func wrapDiscoveryError(err error, fallbackMsg string) error {
	if err == nil {
		return nil
	}
	var perr *pluginapi.Error
	if errors.As(err, &perr) {
		return perr
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return pluginapi.NewError(pluginapi.CodeDeadlineExceeded, "request deadline exceeded")
	}
	if errors.Is(err, context.Canceled) {
		return pluginapi.NewError(pluginapi.CodeCancelled, "request cancelled")
	}
	msg := strings.TrimSpace(fallbackMsg)
	if msg == "" {
		msg = strings.TrimSpace(err.Error())
	}
	if msg == "" {
		msg = "pi model discovery failed"
	}
	return pluginapi.NewError(pluginapi.CodeHandlerError, msg)
}
