// server.go 装配 Codex 纯 Go 原生插件服务端，统一接入 enginekit 桥接、动作路由、Force 模型探测与 state.sync 响应。
package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/engine"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/host"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	// PluginID 是本插件的唯一反向域名标识。
	PluginID = "com.plumeai.codex"
	// PluginVersion 是本插件编译期语义版本（与 manifest.json 保持一致）。
	PluginVersion = "0.4.0"
	// EngineID 是 manifest.json 中声明的外部引擎 ID。
	EngineID = "codex"
	// defaultHostRequestTimeout 为共享 app-server 的默认单次 RPC 超时，防止零超时永久挂起。
	defaultHostRequestTimeout = 30 * time.Second
)

// Options 配置 Plugin 实例（测试可注入自定义 ProcessStdio 或空闲超时）。
type Options struct {
	ProcessStdio       protocol.ProcessStdio
	Logger             protocol.Logger
	IdleTimeout        time.Duration
	DisableIdleTimeout bool
	SteerReadyWait     time.Duration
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
		return nil, errors.New("Codex plugin host transport is not bound yet")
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

func (b *hostBridge) OnAnyEvent(fn func(pluginapi.ProcessStdioEvent)) func() {
	s, err := b.stdio()
	if err != nil {
		return func() {}
	}
	if anyStdio, ok := s.(protocol.AnyEventProcessStdio); ok {
		return anyStdio.OnAnyEvent(fn)
	}
	return func() {}
}

func (b *hostBridge) Get(ctx context.Context, key string) (json.RawMessage, bool, error) {
	h := b.currentHost()
	if h == nil {
		return nil, false, nil
	}
	return h.Store().Get(ctx, key)
}

func (b *hostBridge) Set(ctx context.Context, key string, value any) error {
	h := b.currentHost()
	if h == nil {
		return nil
	}
	return h.Store().Set(ctx, key, value)
}

func (b *hostBridge) Delete(ctx context.Context, key string) error {
	h := b.currentHost()
	if h == nil {
		return nil
	}
	return h.Store().Delete(ctx, key)
}

// Plugin 封装 Codex CLI 原生插件的全部运行时组件与状态。
type Plugin struct {
	server     *pluginsdk.Server
	bridge     *hostBridge
	hostPool   *host.AppServerHost
	discovery  *engine.DiscoveryService
	sessions   *engine.SessionCoordinator
	turnRouter enginekit.ActionRouter
	logger     protocol.Logger

	mu                   sync.Mutex
	settingsRev          uint64
	railMeterRev         uint64
	settingsMounted      bool
	railMeterMounted     bool
	lastCLI              engine.CLIInfo
	lastModels           []pluginapi.EngineModel
	lastModelsCache      bool
	lastModelsCachedAt   int64
	lastModelsErr        string
	lastRateLimits       *protocol.AccountRateLimitSnapshot
	lastRateLimitsAt     int64
	lastRateAuthReq      bool
	lastRateIsThirdParty bool
	lastRateErr          string
	lastRuntimeErr       string
	draft                *SettingsFormDraft
	refreshingModels     bool
	readingQuota         bool
	restartingServer     bool
	ratePushRunning      bool
	ratePushPending      bool
}

// New 构造并注册 Codex 原生插件服务端（对齐 Plume v2.2 协议契约）。
func New(opts Options) (*Plugin, error) {
	logger := opts.Logger
	if logger == nil {
		logger = protocol.NewStderrLogger(PluginID)
	}
	bridge := newHostBridge(opts.ProcessStdio)

	p := &Plugin{
		bridge: bridge,
		logger: logger,
	}

	p.hostPool = host.New(host.Options{
		ProcessStdio:       bridge,
		GetSettings:        p.readSettings,
		ClientVersion:      PluginVersion,
		IdleTimeout:        opts.IdleTimeout,
		DisableIdleTimeout: opts.DisableIdleTimeout,
		RequestTimeout:     defaultHostRequestTimeout,
		Logger:             logger,
		OnRateLimitsUpdate: p.onRateLimitsPush,
		OnSkillsChanged:    p.onSkillsChanged,
	})
	p.discovery = engine.NewDiscoveryService(engine.DiscoveryOptions{
		ProcessStdio: bridge,
		Host:         p.hostPool,
		Store:        bridge,
		GetSettings:  p.readSettings,
		Logger:       logger,
	})
	p.sessions = engine.NewSessionCoordinator(engine.SessionOptions{
		Host:                    p.hostPool,
		Discovery:               p.discovery,
		GetSettings:             p.readSettings,
		OnObservedContextWindow: p.onObservedContextWindow,
		Logger:                  logger,
		SteerReadyWait:          opts.SteerReadyWait,
	})
	dispatchTurn := func(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
		return p.sessions.RunTurn(ctx, engine.SDKTurnRun{Run: run}), nil
	}
	p.turnRouter = enginekit.ActionRouter{
		Default: dispatchTurn,
		Oneshot: dispatchTurn,
		Title:   dispatchTurn,
		Compact: dispatchTurn,
		Revert:  dispatchTurn,
		Fork:    dispatchTurn,
	}

	srv := pluginsdk.New(pluginapi.Identity{
		ID:      PluginID,
		Version: PluginVersion,
		API:     pluginapi.V2_2Range,
	})
	if err := srv.Engine(EngineID, pluginsdk.EngineHandler{
		ListModelsForRequest: p.handleListModelsForRequest,
		ListModels:           p.handleListModels,
		ListCommands:         p.handleListCommands,
		ListCommandsForCWD:   p.handleListCommandsForCWD,
		RunTurn:              p.handleRunTurn,
		SteerTurn:            p.handleSteerTurn,
		CancelTurn:           p.handleCancelTurn,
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
	if err := srv.OnUIRPC(p.handleUIRPC); err != nil {
		return nil, err
	}
	if err := srv.OnLocaleChanged(p.handleLocaleChanged); err != nil {
		return nil, err
	}
	if err := srv.OnStateSync(p.handleStateSync); err != nil {
		return nil, err
	}
	p.server = srv
	return p, nil
}

// Server 返回底层 pluginsdk.Server。
func (p *Plugin) Server() *pluginsdk.Server { return p.server }

// Shutdown 优雅释放共享 codex app-server 进程。
func (p *Plugin) Shutdown(reason string) {
	if p.hostPool != nil {
		p.hostPool.Shutdown(reason)
	}
}

func (p *Plugin) handleListModelsForRequest(ctx context.Context, req pluginapi.EngineModelsRequest, h *pluginsdk.Host) (pluginapi.EngineModelsResponse, error) {
	p.bridge.bind(h)
	force := req.Force || pluginsdk.EngineModelsForceFromContext(ctx)
	res, err := p.discovery.ListModels(ctx, force)
	p.recordModelsDiscovery(ctx, h, res, err)
	if err != nil {
		return pluginapi.EngineModelsResponse{}, wrapModelDiscoveryError(err, res.Error)
	}
	var cmds []pluginapi.EngineSlashCommand
	if strings.TrimSpace(req.CWD) != "" {
		cmds = p.discovery.ListCommandsForCWD(ctx, req.CWD)
	} else {
		cmds = p.discovery.ListCommands(ctx)
	}
	return pluginapi.EngineModelsResponse{Models: res.Models, Commands: cmds}, nil
}

func (p *Plugin) handleListModels(ctx context.Context, h *pluginsdk.Host) ([]pluginapi.EngineModel, error) {
	p.bridge.bind(h)
	force := pluginsdk.EngineModelsForceFromContext(ctx)
	res, err := p.discovery.ListModels(ctx, force)
	p.recordModelsDiscovery(ctx, h, res, err)
	if err != nil {
		return nil, wrapModelDiscoveryError(err, res.Error)
	}
	return res.Models, nil
}

// wrapModelDiscoveryError 将模型探测原始错误封装为结构化 pluginapi.Error，避免被 pluginsdk 脱敏成笼统的 handler_error。
func wrapModelDiscoveryError(err error, fallbackMsg string) error {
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
		msg = "codex model discovery failed"
	}
	return pluginapi.NewError(pluginapi.CodeHandlerError, msg)
}

func (p *Plugin) recordModelsDiscovery(ctx context.Context, h *pluginsdk.Host, res engine.ListModelsResult, err error) {
	p.mu.Lock()
	p.lastCLI = res.CLI
	p.lastModelsErr = res.Error
	if err == nil {
		p.lastModels = append([]pluginapi.EngineModel(nil), res.Models...)
		p.lastModelsCache = res.FromCache
		p.lastModelsCachedAt = time.Now().UnixMilli()
	}
	settingsMounted := p.settingsMounted
	p.mu.Unlock()
	if settingsMounted {
		p.publishNativeSettings(ctx, h)
	}
}

func (p *Plugin) handleListCommands(ctx context.Context, h *pluginsdk.Host) ([]pluginapi.EngineSlashCommand, error) {
	p.bridge.bind(h)
	return p.discovery.ListCommands(ctx), nil
}

func (p *Plugin) handleListCommandsForCWD(ctx context.Context, cwd string, h *pluginsdk.Host) ([]pluginapi.EngineSlashCommand, error) {
	p.bridge.bind(h)
	return p.discovery.ListCommandsForCWD(ctx, cwd), nil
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

func (p *Plugin) handleStateSync(ctx context.Context, body pluginapi.StateSyncBody) error {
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
		if key == "" || key == engine.ModelCacheStoreKey || key == engine.ModelMetaStoreKey {
			p.discovery.InvalidateModelCache(ctx)
		}
	}
	return nil
}

func (p *Plugin) onRateLimitsPush(snap *protocol.AccountRateLimitSnapshot) {
	p.mu.Lock()
	p.lastRateLimits = snap.Clone()
	p.lastRateLimitsAt = time.Now().UnixMilli()
	p.lastRateAuthReq = false
	p.lastRateIsThirdParty = false
	p.lastRateErr = ""
	p.ratePushPending = true
	shouldStart := !p.ratePushRunning
	if shouldStart {
		p.ratePushRunning = true
	}
	p.mu.Unlock()

	if shouldStart {
		go p.drainRateLimitsPush()
	}
}

func (p *Plugin) readSettings(ctx context.Context) (protocol.PluginSettings, error) {
	h := p.bridge.currentHost()
	out := protocol.PluginSettings{DefaultEffort: "auto"}
	if h == nil {
		return out, nil
	}
	rawMap := map[string]json.RawMessage{}
	if res, err := h.Capability(ctx, pluginapi.CapSettingsRead, "all", "", "", json.RawMessage(`{}`)); err == nil && len(res.Data) > 0 {
		var parsed struct {
			Values map[string]json.RawMessage `json:"values"`
		}
		if json.Unmarshal(res.Data, &parsed) == nil && parsed.Values != nil {
			rawMap = parsed.Values
		}
	} else {
		sc := h.Settings()
		for _, k := range []string{engine.SettingsKeyOverridePath, engine.SettingsKeyDefaultEffort, engine.SettingsKeyFastMode, engine.SettingsKeyExtraArgs} {
			if raw, ok, err := sc.Get(ctx, k); err == nil && ok {
				rawMap[k] = raw
			}
		}
	}
	if raw := rawMap[engine.SettingsKeyOverridePath]; len(raw) > 0 {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			out.OverridePath = s
		}
	}
	if raw := rawMap[engine.SettingsKeyDefaultEffort]; len(raw) > 0 {
		var s string
		if json.Unmarshal(raw, &s) == nil && s != "" {
			out.DefaultEffort = s
		}
	}
	if raw := rawMap[engine.SettingsKeyFastMode]; len(raw) > 0 {
		var b bool
		if json.Unmarshal(raw, &b) == nil {
			out.FastMode = b
		}
	}
	if raw := rawMap[engine.SettingsKeyExtraArgs]; len(raw) > 0 {
		var list []string
		if json.Unmarshal(raw, &list) == nil {
			out.ExtraArgs = list
		}
	}
	return out, nil
}
