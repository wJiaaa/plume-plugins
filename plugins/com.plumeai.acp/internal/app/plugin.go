// plugin.go 定义 com.plumeai.acp v0.3.0 主控制器与 pluginsdk.Server 装配入口：
// 显式开启 ToolConcurrency=8、注册 5 个固定 ACP 引擎槽位、按 engineID 严格隔离连接池/缓存/会话存储，
// 并接入 session.deleted 钩子在不破坏 state.sync 边界的前提下按能力清理远端会话。
package app

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/presets"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/quota"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/ui"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	PluginID                 = "com.plumeai.acp"
	PluginVersion            = "0.3.0"
	ToolConcurrencyMax       = 8
	DefaultUsageAutoCooldown = 5 * time.Minute
)

// Options 允许测试覆写直跑子进程构造器、二进制解析器、池空闲超时、探测等待时长或静默看门狗参数。
type Options struct {
	IdleTimeout        time.Duration
	CommandsWait       time.Duration
	UsageWait          time.Duration
	UsageTimeout       time.Duration
	UsageAutoCooldown  time.Duration
	TitleTimeout       time.Duration
	StallTickInterval  time.Duration
	StallDiagThreshold time.Duration
	StallBackoffs      []time.Duration
	StallLogFunc       func(string)
	WatchdogClock      watchdogClock
	SelfExecutable     string
	NowFunc            func() time.Time
	Resolve            func(context.Context, enginekit.ResolveBinarySpec) (enginekit.ResolveResult, error)
	Spawn              func(context.Context, enginekit.ProcessSpec) (enginekit.Process, error)
}

type activeTurnRecord struct {
	turnID          string
	engineID        string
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

type engineRuntimeState struct {
	cachedCLI            *antigravity.VersionCheckResult
	cachedCLIOver        string
	cachedCLIAt          time.Time
	lastDigest           string
	lastDiscovery        *antigravity.DiscoverModelsResult
	modelsError          string
	modelsLoading        bool
	authWarning          string
	sessionProfile       map[string]string // Plume sessionID -> last profileKey (供 session.deleted 定位远端池)
	lastSysPrompt        map[string]string // Plume sessionID -> 上一轮已投递 SystemPromptAppend 原文（用于动态增量）
	remoteDeleteSessions map[string]bool   // 仅由 session.deleted 置位，授权 WithOnEvicted 调远端 Delete/CloseSession
}

// Plugin 持有 com.plumeai.acp 的 5 槽位运行时状态，支持并发回合、按引擎隔离池与缓存、
// 按冷却自动与手动配额查询及分组原生 UI。
type Plugin struct {
	opts Options

	sessionStores map[string]*enginekit.SessionBindingStore[acpkit.PersistedSessionState]
	catalogCaches map[string]*enginekit.ModelCatalogCache
	router        enginekit.ActionRouter

	mu                   sync.Mutex
	disposed             bool
	host                 *pluginsdk.Host
	pools                map[string]*acpkit.SharedServerPool
	engines              map[string]*engineRuntimeState
	activeTurns          map[string]*activeTurnRecord
	bgGuards             map[*acpkit.Connection]*antigravity.BackgroundTaskGuard
	cachedSettings       *NormalizedSettings
	lastUsage            *quota.UsageSnapshot
	lastUsageAttemptAt   time.Time
	usageRetryAfter      time.Time
	usageSignInHold      bool
	usageManualRequested bool
	usageAutoTimer       *time.Timer
	usageError           string
	usageLoading         bool
	recheckRunning       bool
	usageCircuitOpen     bool
	usageCircuitMsg      string
	hadActiveMeter       bool
	formDraft            *ui.SettingsFormValues
	formError            string
	formSuccess          string
	settingsUI           uiSurfaceBinding
	railMeterUI          uiSurfaceBinding

	settingsRev  atomic.Uint64
	railMeterRev atomic.Uint64
	uiPublishMu  sync.Mutex
}

// NewPlugin 构造插件控制器实例，按 5 个固定引擎槽位独立初始化缓存与会话绑定表。
func NewPlugin(opts Options) *Plugin {
	p := &Plugin{
		opts:          opts,
		sessionStores: make(map[string]*enginekit.SessionBindingStore[acpkit.PersistedSessionState], 5),
		catalogCaches: make(map[string]*enginekit.ModelCatalogCache, 5),
		pools:         make(map[string]*acpkit.SharedServerPool, 5),
		engines:       make(map[string]*engineRuntimeState, 5),
		activeTurns:   make(map[string]*activeTurnRecord),
		bgGuards:      make(map[*acpkit.Connection]*antigravity.BackgroundTaskGuard),
		settingsUI:    uiSurfaceBinding{surfaceID: ui.SettingsSlotID, slotID: ui.SettingsSlotID},
		railMeterUI:   uiSurfaceBinding{surfaceID: ui.RailMeterSlotID, slotID: ui.RailMeterSlotID},
	}
	kv := &pluginKVStore{plugin: p}
	for _, preset := range presets.All() {
		eid := preset.ID
		p.sessionStores[eid] = enginekit.NewSessionBindingStore[acpkit.PersistedSessionState](sessionStoreKeyForEngine(eid), nil).
			WithOnEvicted(func(sessionID string, prev acpkit.PersistedSessionState, hadPrev bool) {
				p.onSessionStoreEvicted(eid, sessionID, prev, hadPrev)
			})
		p.catalogCaches[eid] = enginekit.NewModelCatalogCache(enginekit.ModelCatalogCacheOptions{
			Store:         kv,
			StoreKey:      catalogStoreKeyForEngine(eid),
			SchemaVersion: antigravity.CatalogCacheSchemaVersion,
			Now:           opts.NowFunc,
		})
		p.engines[eid] = &engineRuntimeState{
			sessionProfile:       make(map[string]string),
			lastSysPrompt:        make(map[string]string),
			remoteDeleteSessions: make(map[string]bool),
		}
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

// NewServer 构造并完整注册 com.plumeai.acp 的 v2.3 直跑 pluginsdk.Server（5 固定槽位 + ToolConcurrency=8）。
func NewServer(opts Options) (*pluginsdk.Server, *Plugin, error) {
	srv := pluginsdk.New(pluginapi.Identity{
		ID:      PluginID,
		Version: PluginVersion,
		API:     pluginapi.VersionRange{Major: 2, MinMinor: 3, MaxMinor: 3},
	})
	if err := srv.WithToolConcurrency(ToolConcurrencyMax); err != nil {
		return nil, nil, err
	}
	p := NewPlugin(opts)

	for _, preset := range presets.All() {
		if err := srv.Engine(preset.ID, pluginsdk.EngineHandler{
			ListModels: p.listModels,
			RunTurn:    p.runTurn,
			SteerTurn:  p.steerTurn,
			CancelTurn: p.cancelTurn,
		}); err != nil {
			return nil, nil, err
		}
	}
	if err := srv.OnStateSync(p.handleStateSync); err != nil {
		return nil, nil, err
	}
	if err := srv.OnHook(string(pluginapi.EventSessionDeleted), p.handleSessionDeleted); err != nil {
		return nil, nil, err
	}
	if err := srv.OnLocaleChanged(func(ctx context.Context, _ string, host *pluginsdk.Host) error {
		p.bindHost(host)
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

// DisposeAll 关闭全部 5 个引擎槽位的共享常驻子进程并清理活跃状态。
func (p *Plugin) DisposeAll() {
	p.mu.Lock()
	p.disposed = true
	if p.usageAutoTimer != nil {
		p.usageAutoTimer.Stop()
		p.usageAutoTimer = nil
	}
	pools := make([]*acpkit.SharedServerPool, 0, len(p.pools))
	for id, pool := range p.pools {
		if pool != nil {
			pools = append(pools, pool)
		}
		delete(p.pools, id)
	}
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
	for _, pool := range pools {
		pool.DisposeAll()
	}
}

func (p *Plugin) bindHost(host *pluginsdk.Host) {
	if host == nil {
		return
	}
	p.mu.Lock()
	p.host = host
	p.mu.Unlock()
}

func (p *Plugin) boundHost() *pluginsdk.Host {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.host
}

func (p *Plugin) now() time.Time {
	if p.opts.NowFunc != nil {
		return p.opts.NowFunc()
	}
	return time.Now()
}

func (p *Plugin) resolveBinaryFn() func(context.Context, enginekit.ResolveBinarySpec) (enginekit.ResolveResult, error) {
	if p.opts.Resolve != nil {
		return p.opts.Resolve
	}
	return enginekit.ResolveBinary
}

func (p *Plugin) spawnProcessFn() func(context.Context, enginekit.ProcessSpec) (enginekit.Process, error) {
	if p.opts.Spawn != nil {
		return p.opts.Spawn
	}
	return enginekit.SpawnDirectProcess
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

func (p *Plugin) engineState(engineID string) *engineRuntimeState {
	id := strings.ToLower(strings.TrimSpace(engineID))
	if id == "" {
		id = presets.EngineAntigravity
	}
	st, ok := p.engines[id]
	if !ok {
		st = &engineRuntimeState{
			sessionProfile:       make(map[string]string),
			lastSysPrompt:        make(map[string]string),
			remoteDeleteSessions: make(map[string]bool),
		}
		p.engines[id] = st
	}
	return st
}

func (p *Plugin) sessionStoreFor(engineID string) *enginekit.SessionBindingStore[acpkit.PersistedSessionState] {
	id := strings.ToLower(strings.TrimSpace(engineID))
	if st, ok := p.sessionStores[id]; ok {
		return st
	}
	return p.sessionStores[presets.EngineAntigravity]
}

func (p *Plugin) catalogCacheFor(engineID string) *enginekit.ModelCatalogCache {
	id := strings.ToLower(strings.TrimSpace(engineID))
	if c, ok := p.catalogCaches[id]; ok {
		return c
	}
	return p.catalogCaches[presets.EngineAntigravity]
}

func (p *Plugin) ensurePoolFor(preset presets.Preset) (*acpkit.SharedServerPool, error) {
	p.mu.Lock()
	if pool := p.pools[preset.ID]; pool != nil {
		p.mu.Unlock()
		return pool, nil
	}
	p.mu.Unlock()

	pool, err := acpkit.NewSharedServerPool(acpkit.PoolOptions{
		Spawn:              p.spawnProcessFn(),
		Dialect:            preset.Dialect,
		ClientInfo:         acpkit.ClientInfo{Name: PluginID, Version: PluginVersion},
		ClientCapabilities: preset.BuildClientCapabilities(),
		IdleTimeout:        p.opts.IdleTimeout,
		OnRetire: func(_ string, _ string) {
			p.pruneClosedBackgroundGuards()
		},
	})
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	if existing := p.pools[preset.ID]; existing != nil {
		p.mu.Unlock()
		pool.DisposeAll()
		return existing, nil
	}
	p.pools[preset.ID] = pool
	p.mu.Unlock()
	return pool, nil
}

func (p *Plugin) getPoolFor(engineID string) *acpkit.SharedServerPool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pools[strings.ToLower(strings.TrimSpace(engineID))]
}

func (p *Plugin) backgroundGuardFor(conn *acpkit.Connection) *antigravity.BackgroundTaskGuard {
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
		g = antigravity.NewBackgroundTaskGuard()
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

func (p *Plugin) retireEnginePools(engineIDs []string) int {
	if len(engineIDs) == 0 {
		return 0
	}
	var toDispose []*acpkit.SharedServerPool
	p.mu.Lock()
	for _, rawID := range engineIDs {
		id := strings.ToLower(strings.TrimSpace(rawID))
		if pool := p.pools[id]; pool != nil {
			toDispose = append(toDispose, pool)
			delete(p.pools, id)
		}
	}
	p.mu.Unlock()
	total := 0
	for _, pool := range toDispose {
		total += pool.Size()
		pool.DisposeAll()
	}
	return total
}

func (p *Plugin) handleStateSync(_ context.Context, body pluginapi.StateSyncBody) error {
	switch body.Scope {
	case "sessionStore":
		// 仅清理本地内存镜像，绝不向远端 CLI 发 session/delete 或 session/close。
		for _, store := range p.sessionStores {
			store.HandleStateSync(body)
		}
	case "settings":
		p.mu.Lock()
		p.cachedSettings = nil
		p.mu.Unlock()
		p.invalidateAllVersionCaches()
	case "store":
		var data struct {
			Key string `json:"key"`
		}
		_ = json.Unmarshal(body.Data, &data)
		key := strings.TrimSpace(data.Key)
		// 仅驱逐内存镜像，绝不反向删除已落盘的宿主 KV 缓存。
		for eid, cache := range p.catalogCaches {
			if key == "" || key == catalogStoreKeyForEngine(eid) {
				cache.EvictMemory()
			}
		}
	}
	return nil
}

// onSessionStoreEvicted 作为 SessionBindingStore.WithOnEvicted 回调：
// - state.sync 触发驱逐时仅清本地内存态（lastSysPrompt），严禁调用远端 DeleteSession/CloseSession；
// - session.deleted 显式置位 remoteDeleteSessions 时，对在池活跃连接 best-effort 调 pool.DeleteSession / CloseSession。
func (p *Plugin) onSessionStoreEvicted(engineID, sessionID string, prev acpkit.PersistedSessionState, hadPrev bool) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return
	}
	p.mu.Lock()
	es := p.engineState(engineID)
	delete(es.lastSysPrompt, sid)
	allowRemote := es.remoteDeleteSessions[sid]
	delete(es.remoteDeleteSessions, sid)
	var (
		profileKey string
		pool       *acpkit.SharedServerPool
	)
	if allowRemote {
		profileKey = es.sessionProfile[sid]
		delete(es.sessionProfile, sid)
		pool = p.pools[engineID]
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

func (p *Plugin) lastSystemPromptFor(engineID, sessionID string) string {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.engineState(engineID).lastSysPrompt[sid]
}

func (p *Plugin) rememberSystemPrompt(engineID, sessionID, text string) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return
	}
	p.mu.Lock()
	es := p.engineState(engineID)
	if strings.TrimSpace(text) == "" {
		delete(es.lastSysPrompt, sid)
	} else {
		es.lastSysPrompt[sid] = text
	}
	p.mu.Unlock()
}

// handleSessionDeleted 响应宿主 session.deleted 事件：
// 确保旧绑定加载进缓存后，经 SessionBindingStore.Evict -> WithOnEvicted 对在池活跃连接 best-effort 清理远端会话。
func (p *Plugin) handleSessionDeleted(ctx context.Context, ev pluginapi.HookEvent) error {
	sessionID := strings.TrimSpace(ev.SessionID)
	if sessionID == "" {
		return nil
	}
	host := p.boundHost()

	for _, preset := range presets.All() {
		eid := preset.ID
		store := p.sessionStoreFor(eid)
		if _, cached := store.Cached(sessionID); !cached && host != nil {
			_, _, _ = store.Load(ctx, sessionID, host.SessionStore(sessionID))
		}
		p.mu.Lock()
		p.engineState(eid).remoteDeleteSessions[sessionID] = true
		p.mu.Unlock()

		store.Evict(sessionID)

		p.mu.Lock()
		es := p.engineState(eid)
		delete(es.remoteDeleteSessions, sessionID)
		delete(es.sessionProfile, sessionID)
		p.mu.Unlock()
	}
	return nil
}
