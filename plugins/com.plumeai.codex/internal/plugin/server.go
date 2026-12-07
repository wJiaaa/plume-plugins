// server.go 装配 Codex 纯 Go 原生插件服务端，统一绑定引擎回调、宿主池、发现服务与原生 UI 槽位发布。
package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/engine"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/host"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	// PluginID 是本插件的唯一反向域名标识。
	PluginID = "com.plumeai.codex"
	// PluginVersion 是本插件编译期语义版本。
	PluginVersion = "0.1.0"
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
	mu            sync.RWMutex
	host          *pluginsdk.Host
	sdkStdio      *protocol.SDKProcessStdio
}

func (b *hostBridge) bind(h *pluginsdk.Host) {
	if h == nil {
		return
	}
	b.mu.Lock()
	if b.host != h {
		b.host = h
		if b.sdkStdio == nil {
			b.sdkStdio = protocol.NewSDKProcessStdio(h)
		} else {
			b.sdkStdio.BindHost(h)
		}
	}
	b.mu.Unlock()
}

func (b *hostBridge) currentHost() *pluginsdk.Host {
	b.mu.RLock()
	h := b.host
	b.mu.RUnlock()
	return h
}

func (b *hostBridge) stdio() (protocol.ProcessStdio, error) {
	if b.overrideStdio != nil {
		return b.overrideStdio, nil
	}
	b.mu.RLock()
	s := b.sdkStdio
	b.mu.RUnlock()
	if s == nil {
		return nil, errors.New("Codex plugin host transport is not bound yet")
	}
	return s, nil
}

func (b *hostBridge) Resolve(ctx context.Context, req pluginsdk.ProcessResolveRequest) (pluginsdk.ProcessResolveResult, error) {
	s, err := b.stdio()
	if err != nil {
		return pluginsdk.ProcessResolveResult{}, err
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

// Plugin 封装 Codex CLI 原生插件的全部运行时组件与状态。
type Plugin struct {
	server    *pluginsdk.Server
	bridge    *hostBridge
	hostPool  *host.AppServerHost
	discovery *engine.DiscoveryService
	sessions  *engine.SessionCoordinator
	logger    protocol.Logger

	mu                 sync.Mutex
	settingsRev        uint64
	railMeterRev       uint64
	settingsMounted    bool
	railMeterMounted   bool
	lastCLI            engine.CLIInfo
	lastModels         []pluginapi.EngineModel
	lastModelsCache    bool
	lastModelsCachedAt int64
	lastModelsErr      string
	lastRateLimits     *protocol.AccountRateLimitSnapshot
	lastRateLimitsAt   int64
	lastRateAuthReq    bool
	lastRateErr        string
	lastRuntimeErr     string
	draft              *SettingsFormDraft
	refreshingModels   bool
	readingQuota       bool
	restartingServer   bool
	ratePushRunning    bool
	ratePushPending    bool
}

// New 构造并注册 Codex 原生插件服务端。
func New(opts Options) (*Plugin, error) {
	logger := opts.Logger
	if logger == nil {
		logger = protocol.NewStderrLogger(PluginID)
	}
	bridge := &hostBridge{overrideStdio: opts.ProcessStdio}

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

	srv := pluginsdk.New(pluginapi.Identity{
		ID:      PluginID,
		Version: PluginVersion,
		API:     pluginapi.VersionRange{Major: 2, MinMinor: 1, MaxMinor: 1},
	})
	if err := srv.Engine(EngineID, pluginsdk.EngineHandler{
		ListModels:   p.handleListModels,
		ListCommands: p.handleListCommands,
		RunTurn:      p.handleRunTurn,
		SteerTurn:    p.handleSteerTurn,
		CancelTurn:   p.handleCancelTurn,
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

func (p *Plugin) handleListModels(ctx context.Context, h *pluginsdk.Host) ([]pluginapi.EngineModel, error) {
	p.bridge.bind(h)
	res := p.discovery.ListModels(ctx, false)
	p.mu.Lock()
	p.lastCLI = res.CLI
	p.lastModels = append([]pluginapi.EngineModel(nil), res.Models...)
	p.lastModelsCache = res.FromCache
	p.lastModelsErr = res.Error
	settingsMounted := p.settingsMounted
	p.mu.Unlock()
	if settingsMounted {
		p.publishNativeSettings(ctx, h)
	}
	return res.Models, nil
}

func (p *Plugin) handleListCommands(ctx context.Context, h *pluginsdk.Host) ([]pluginapi.EngineSlashCommand, error) {
	p.bridge.bind(h)
	return p.discovery.ListCommands(ctx), nil
}

func (p *Plugin) handleRunTurn(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
	p.bridge.bind(run.Host)
	return p.sessions.RunTurn(ctx, engine.SDKTurnRun{Run: run}), nil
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

func (p *Plugin) onRateLimitsPush(snap *protocol.AccountRateLimitSnapshot) {
	p.mu.Lock()
	p.lastRateLimits = snap.Clone()
	p.lastRateLimitsAt = time.Now().UnixMilli()
	p.lastRateAuthReq = false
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

func (p *Plugin) publishDocumentExplicit(h *pluginsdk.Host, surfaceID, slotID string, rev uint64, doc uischema.Document) error {
	if h == nil {
		return nil
	}
	if err := doc.Validate(); err != nil {
		return fmt.Errorf("validate ui document %s: %w", doc.ID, err)
	}
	rawDoc, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	if len(rawDoc) > uischema.MaxDocumentBytes {
		return fmt.Errorf("ui document %s exceeds 64 KiB limit (%d bytes)", doc.ID, len(rawDoc))
	}
	// 使用无 callScope 的 Background 上下文，防止跨槽位发布时被当前请求 surfaceId/slotId 覆盖。
	return h.PublishUI(context.Background(), pluginapi.UIPublishBody{
		SurfaceID: surfaceID,
		SlotID:    slotID,
		Revision:  rev,
		Document:  rawDoc,
	})
}
