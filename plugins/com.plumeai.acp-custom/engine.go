// engine.go 实现通用自定义 ACP 插件的核心运行时：进程池、模型发现、标准回合（含主动代压）、
// 压缩、原生分叉、隔离单轮、回合取消与会话清理。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/acpruntime"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	sessionStoreKey = "acp_custom_session"
	catalogStoreKey = "acp_custom_models_v1"
	catalogSchemaV  = 1
)

// Options 允许单测注入二进制探测、子进程启动与时钟依赖。
type Options struct {
	Resolve        acpruntime.ResolveFunc
	Spawn          acpruntime.SpawnFunc
	NowFunc        func() time.Time
	SelfExecutable string
	IdleTimeout    time.Duration
}

type activeTurn struct {
	turnID          string
	profileKey      string
	nativeSessionID string
	conn            *acpkit.Connection
	promptDone      chan struct{}
	cancel          context.CancelFunc
	interactCancel  context.CancelFunc
	mu              sync.Mutex
	cancelled       bool
	cancelOnce      sync.Once
}

func (a *activeTurn) wasCancelled() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cancelled
}

type uiSurface struct {
	mounted   bool
	surfaceID string
	slotID    string
}

// Plugin 封装通用自定义 ACP 引擎插件的全部状态。
type Plugin struct {
	opts         Options
	router       enginekit.ActionRouter
	sessionStore *enginekit.SessionBindingStore[acpkit.PersistedSessionState]
	catalogCache *enginekit.ModelCatalogCache

	mu             sync.Mutex
	host           *pluginsdk.Host
	pool           *acpkit.SharedServerPool
	cachedSettings *CustomSettings
	lastResolve    *enginekit.ResolveResult
	lastResolveCmd string
	lastCatalog    *enginekit.CatalogResult
	modelsError    string
	modelsLoading  bool
	authWarning    string
	recheckRunning bool

	activeTurns    map[string]*activeTurn
	sessionProfile map[string]string
	lastSysPrompt  map[string]string

	ui          uiSurface
	formDraft   *customFormValues
	formError   string
	formSuccess string
	disposed    bool
	uiPublishMu sync.Mutex
	settingsRev atomic.Uint64
}

type kvAdapter struct{ p *Plugin }

func (k kvAdapter) Get(ctx context.Context, key string) (json.RawMessage, bool, error) {
	k.p.mu.Lock()
	h := k.p.host
	k.p.mu.Unlock()
	if h == nil {
		return nil, false, nil
	}
	return h.Store().Get(ctx, key)
}

func (k kvAdapter) Set(ctx context.Context, key string, val any) error {
	k.p.mu.Lock()
	h := k.p.host
	k.p.mu.Unlock()
	if h == nil {
		return nil
	}
	return h.Store().Set(ctx, key, val)
}

func (k kvAdapter) Delete(ctx context.Context, key string) error {
	k.p.mu.Lock()
	h := k.p.host
	k.p.mu.Unlock()
	if h == nil {
		return nil
	}
	return h.Store().Delete(ctx, key)
}

// NewServer 构造并注册通用自定义 ACP 插件的 v2.13 pluginsdk.Server。
func NewServer(opts Options) (*pluginsdk.Server, *Plugin, error) {
	id := pluginapi.Identity{
		ID:      PluginID,
		Version: PluginVersion,
		API:     acpruntime.APIVersionRange,
	}
	srv := pluginsdk.New(id)
	if err := srv.WithToolConcurrency(acpruntime.DefaultToolConcurrency); err != nil {
		return nil, nil, err
	}
	p := &Plugin{
		opts:           opts,
		activeTurns:    make(map[string]*activeTurn),
		sessionProfile: make(map[string]string),
		lastSysPrompt:  make(map[string]string),
		ui:             uiSurface{surfaceID: SettingsSlotID, slotID: SettingsSlotID},
	}
	p.sessionStore = enginekit.NewSessionBindingStore[acpkit.PersistedSessionState](sessionStoreKey, nil)
	p.catalogCache = enginekit.NewModelCatalogCache(enginekit.ModelCatalogCacheOptions{
		Store:         kvAdapter{p: p},
		StoreKey:      catalogStoreKey,
		SchemaVersion: catalogSchemaV,
		Now:           opts.NowFunc,
	})
	p.router = enginekit.ActionRouter{
		Default: p.runStandardTurn,
		Oneshot: p.runOneshotTurn,
		Compact: p.runCompactTurn,
		Fork:    p.runForkTurn,
	}

	if err := srv.Engine(EngineID, pluginsdk.EngineHandler{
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
		p.publishIfMounted(ctx, host)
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

// DisposeAll 关闭共享常驻进程池并中止全部活跃回合。
func (p *Plugin) DisposeAll() {
	p.mu.Lock()
	p.disposed = true
	pool := p.pool
	p.pool = nil
	turns := make([]*activeTurn, 0, len(p.activeTurns))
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

func (p *Plugin) now() time.Time {
	if p.opts.NowFunc != nil {
		return p.opts.NowFunc()
	}
	return time.Now()
}

func (p *Plugin) bindHost(host *pluginsdk.Host) {
	if host == nil {
		return
	}
	p.mu.Lock()
	p.host = host
	p.mu.Unlock()
}

func (p *Plugin) resolveBinaryFn() acpruntime.ResolveFunc {
	if p.opts.Resolve != nil {
		return p.opts.Resolve
	}
	return enginekit.ResolveBinary
}

func (p *Plugin) spawnFn() acpruntime.SpawnFunc {
	if p.opts.Spawn != nil {
		return p.opts.Spawn
	}
	return enginekit.SpawnDirectProcess
}

func (p *Plugin) selfExec() string {
	if p.opts.SelfExecutable != "" {
		return p.opts.SelfExecutable
	}
	exe, _ := os.Executable()
	return exe
}

func (p *Plugin) dialectFor(s CustomSettings) CustomDialect {
	return CustomDialect{
		BaseDialect: acpkit.BaseDialect{ProviderName: EngineID},
		compactCmd:  s.CompactCommand,
	}
}

func (p *Plugin) ensurePool(dialect acpkit.Dialect) (*acpkit.SharedServerPool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.disposed {
		return nil, errors.New("custom ACP plugin disposed")
	}
	if p.pool != nil {
		return p.pool, nil
	}
	caps := acpkit.DefaultClientCapabilities()
	pool, err := acpkit.NewSharedServerPool(acpkit.PoolOptions{
		Spawn:              p.spawnFn(),
		Dialect:            dialect,
		ClientInfo:         acpkit.ClientInfo{Name: PluginID, Version: PluginVersion},
		ClientCapabilities: &caps,
		IdleTimeout:        p.opts.IdleTimeout,
	})
	if err != nil {
		return nil, err
	}
	p.pool = pool
	return pool, nil
}

func (p *Plugin) retirePool() int {
	p.mu.Lock()
	pool := p.pool
	p.pool = nil
	p.mu.Unlock()
	if pool == nil {
		return 0
	}
	n := pool.Size()
	pool.DisposeAll()
	return n
}

func (p *Plugin) probeCLI(ctx context.Context, settings CustomSettings) (enginekit.ResolveResult, error) {
	if strings.TrimSpace(settings.Command) == "" {
		res := enginekit.ResolveResult{Found: false}
		p.mu.Lock()
		p.lastResolve = &res
		p.lastResolveCmd = ""
		p.mu.Unlock()
		return res, nil
	}
	res, err := p.resolveBinaryFn()(ctx, settings.ResolveBinarySpec())
	if err != nil {
		return enginekit.ResolveResult{}, err
	}
	p.mu.Lock()
	cp := res
	p.lastResolve = &cp
	p.lastResolveCmd = settings.Command
	p.mu.Unlock()
	return res, nil
}

func (p *Plugin) validateEngineID(id string) error {
	clean := strings.ToLower(strings.TrimSpace(id))
	if clean == "" || clean == EngineID {
		return nil
	}
	return pluginapi.NewError(pluginapi.CodeInvalidArgument, fmt.Sprintf("unsupported engine %q for %s", id, PluginID))
}

func (p *Plugin) listModels(ctx context.Context, req pluginapi.EngineModelsRequest, host *pluginsdk.Host) (pluginapi.EngineModelsResponse, error) {
	p.bindHost(host)
	if err := p.validateEngineID(req.EngineID); err != nil {
		return pluginapi.EngineModelsResponse{}, err
	}
	settings := p.getSettings(ctx, host)
	if strings.TrimSpace(settings.Command) == "" {
		return pluginapi.EngineModelsResponse{}, pluginapi.NewError(pluginapi.CodeDependencyMissing, msgNotConfigured)
	}
	resolved, err := p.probeCLI(ctx, settings)
	if err != nil {
		return pluginapi.EngineModelsResponse{}, err
	}
	if !resolved.Found {
		return pluginapi.EngineModelsResponse{}, pluginapi.NewError(pluginapi.CodeDependencyMissing, msgCommandNotFound(settings.Command))
	}

	fp := settings.LaunchFingerprint(resolved.Fingerprint)
	cacheRes, err := p.catalogCache.GetOrFetch(ctx, fp, req.Force, func(fctx context.Context) (enginekit.CatalogSnapshot, error) {
		cli := acpruntime.VersionCheckResult{
			Found:       resolved.Found,
			Path:        resolved.Path,
			Fingerprint: resolved.Fingerprint,
			Platform:    resolved.Platform,
			Supported:   true,
		}
		caps := acpkit.DefaultClientCapabilities()
		discovered, derr := acpruntime.DiscoverModelsLive(fctx, acpruntime.DiscoverModelsOptions{
			EngineID:           EngineID,
			ProcessSpec:        settings.ProbeProcessSpec(),
			Dialect:            p.dialectFor(settings),
			ClientCapabilities: &caps,
			ClientName:         PluginID,
			ClientVersion:      PluginVersion,
			Spawn:              p.spawnFn(),
		}, cli)
		if derr != nil {
			return enginekit.CatalogSnapshot{}, derr
		}
		return enginekit.CatalogSnapshot{
			SchemaVersion: acpruntime.CatalogCacheSchemaVersion,
			Fingerprint:   fp,
			Version:       discovered.Version,
			Models:        acpruntime.ToEngineModels(EngineID, discovered.Models),
			Commands:      acpruntime.ToEngineSlashCommands(EngineID, p.dialectFor(settings), discovered.Commands),
			FetchedAtMs:   discovered.FetchedAtMs,
		}, nil
	})
	if err != nil {
		p.mu.Lock()
		p.modelsError = err.Error()
		p.mu.Unlock()
		var perr *pluginapi.Error
		if errors.As(err, &perr) {
			return pluginapi.EngineModelsResponse{}, err
		}
		if errors.Is(err, context.Canceled) {
			return pluginapi.EngineModelsResponse{}, pluginapi.NewError(pluginapi.CodeCancelled, err.Error())
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return pluginapi.EngineModelsResponse{}, pluginapi.NewError(pluginapi.CodeDeadlineExceeded, err.Error())
		}
		return pluginapi.EngineModelsResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, acpruntime.RedactVerificationTokens(err.Error()))
	}
	cp := cacheRes
	p.mu.Lock()
	p.lastCatalog = &cp
	p.modelsError = ""
	p.mu.Unlock()

	return pluginapi.EngineModelsResponse{
		Models:   cacheRes.Snapshot.Models,
		Commands: cacheRes.Snapshot.Commands,
	}, nil
}

func (p *Plugin) runTurn(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
	p.bindHost(run.Host)
	return p.router.Dispatch(ctx, run)
}

func (p *Plugin) steerTurn(_ context.Context, _ pluginapi.EngineTurnSteerRequest, _ *pluginsdk.Host) (pluginapi.EngineTurnSteerResponse, error) {
	return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: msgSteerUnsupported}, nil
}

func (p *Plugin) cancelTurn(_ context.Context, body pluginapi.EngineTurnCancelBody, _ *pluginsdk.Host) error {
	p.mu.Lock()
	rec := p.activeTurns[body.TurnID]
	pool := p.pool
	p.mu.Unlock()
	if rec != nil {
		p.triggerCancel(rec, pool)
	}
	return nil
}

func (p *Plugin) triggerCancel(rec *activeTurn, pool *acpkit.SharedServerPool) {
	rec.cancelOnce.Do(func() {
		rec.mu.Lock()
		rec.cancelled = true
		nativeID := rec.nativeSessionID
		conn := rec.conn
		profileKey := rec.profileKey
		promptDone := rec.promptDone
		cancelFn := rec.cancel
		interactCancel := rec.interactCancel
		rec.mu.Unlock()

		if interactCancel != nil {
			interactCancel()
		}
		if cancelFn != nil {
			cancelFn()
		}
		if conn == nil || nativeID == "" {
			return
		}
		go func() {
			var res acpkit.CancelResult
			if pool != nil {
				res = pool.CancelSessionWithCascade(context.Background(), profileKey, nativeID, promptDone, acpkit.CancelGraceDuration)
			} else {
				res = conn.CancelWithGrace(context.Background(), nativeID, promptDone, acpkit.CancelGraceDuration)
			}
			if !res.Converged() && pool != nil {
				pool.Retire(profileKey, acpkit.CloseReasonCancelGraceTimeout)
			}
		}()
	})
}

func (p *Plugin) runStandardTurn(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
	req := run.Request
	if err := p.validateEngineID(req.EngineID); err != nil {
		return pluginapi.EngineTurnResult{}, err
	}
	settings := p.getSettings(ctx, run.Host)
	if strings.TrimSpace(settings.Command) == "" {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: msgNotConfigured}, nil
	}
	resolved, err := p.probeCLI(ctx, settings)
	if err != nil {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, nil
	}
	if !resolved.Found {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: msgCommandNotFound(settings.Command)}, nil
	}

	dialect := p.dialectFor(settings)
	pool, err := p.ensurePool(dialect)
	if err != nil {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, nil
	}

	canonicalCWD := acpruntime.CanonicalizeWorkspaceCWD(req.CWD)
	extraRoots := acpruntime.NormalizeExtraRoots(canonicalCWD, req.ExtraRoots)
	launchFP := settings.LaunchFingerprint(resolved.Fingerprint)
	profileKey := acpruntime.BuildProfileKey(EngineID, launchFP, canonicalCWD, extraRoots)

	entry, err := pool.Acquire(ctx, profileKey, settings.ProcessSpec(canonicalCWD))
	if err != nil {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: acpruntime.RedactVerificationTokens(err.Error())}, nil
	}

	promptCtx, promptCancel := context.WithCancel(context.Background())
	defer promptCancel()
	interactCtx, interactCancel := context.WithCancel(promptCtx)
	defer interactCancel()
	promptDone := make(chan struct{})

	rec := &activeTurn{
		turnID:         req.TurnID,
		profileKey:     profileKey,
		conn:           entry.Conn,
		promptDone:     promptDone,
		cancel:         promptCancel,
		interactCancel: interactCancel,
	}
	p.mu.Lock()
	p.activeTurns[req.TurnID] = rec
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.activeTurns, req.TurnID)
		p.mu.Unlock()
	}()

	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go func() {
		select {
		case <-ctx.Done():
			p.triggerCancel(rec, pool)
		case <-stopWatch:
		}
	}()

	persisted := p.loadSessionState(ctx, req.SessionID, run.SessionStore())
	sysDelivery := acpruntime.ResolveSystemPromptDelivery(dialect, &entry.InitResult, req.SystemPromptAppend)

	stream := newCustomStreamState(promptCtx, interactCtx, run, dialect, acpkit.ApprovalBridgeContext{
		Dialect:      dialect,
		MCPBridge:    entry.Conn.MCPBridge(),
		WorkspaceCWD: canonicalCWD,
		Enforcement:  pluginsdk.EnforcementUnsandboxed,
	}, entry.Conn.Codec())
	stream.cancelCheck = rec.wasCancelled
	stream.seedContextWindow(p.knownContextWindow(req.ModelID))
	defer stream.dispose()

	handlers := acpkit.SessionHandlers{
		OnSessionUpdate:      stream.handleSessionUpdate,
		OnChildSessionUpdate: stream.handleChildSessionUpdate,
		OnPermission:         stream.handlePermission,
		OnElicitation:        stream.handleElicitation,
		OnNotification:       stream.handleNotification,
		OnOversizedToolCall:  stream.markOversizedTool,
	}

	sessCWD := canonicalCWD
	if sessCWD == "" {
		sessCWD = entry.TempDir
	}
	endSetup, err := pool.BeginSessionSetup(profileKey)
	if err != nil {
		close(promptDone)
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, nil
	}
	var (
		unreg      func()
		preRegSess string
	)
	defer func() {
		if unreg != nil {
			unreg()
		}
	}()

	est, err := acpkit.EstablishSession(ctx, entry.Conn, acpkit.EstablishSessionInput{
		EngineID:                EngineID,
		LaunchConfigFingerprint: launchFP,
		CWD:                     sessCWD,
		AdditionalDirectories:   extraRoots,
		HostMCPServers:          req.MCPServers,
		SelfExecutable:          p.selfExec(),
		MCPServerKeys:           acpkit.CollectMCPServerKeys(req.MCPServers),
		MCPFingerprint:          acpkit.ComputeMCPFingerprint(req.MCPServers),
		SystemPrompt:            sysDelivery.V2Param,
		Meta:                    sysDelivery.SessionMeta,
		PrevState:               persisted,
		ResetSession:            req.ResetSession,
		Dialect:                 dialect,
		AuthMethodID:            settings.AuthMethod,
		OnBeforeRecovery: func(nativeID string) func() {
			u, setPhase, rerr := pool.PreRegisterSession(profileKey, nativeID, handlers, acpkit.SessionPhaseReplaying)
			if rerr == nil {
				unreg = u
				preRegSess = nativeID
			}
			return func() {
				if setPhase != nil {
					setPhase(acpkit.SessionPhaseLive)
				}
			}
		},
	})
	if err != nil {
		endSetup()
		close(promptDone)
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: acpruntime.RedactVerificationTokens(err.Error())}, nil
	}
	sessRes := est.Session
	isNew := est.Action == "created"
	rec.mu.Lock()
	rec.nativeSessionID = sessRes.SessionID
	rec.mu.Unlock()
	if unreg != nil && preRegSess != sessRes.SessionID {
		unreg()
		unreg = nil
		preRegSess = ""
	}
	if unreg == nil {
		unreg, err = pool.RegisterSession(profileKey, sessRes.SessionID, handlers)
	}
	endSetup()
	if err != nil {
		close(promptDone)
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, nil
	}

	p.mu.Lock()
	p.sessionProfile[req.SessionID] = profileKey
	p.mu.Unlock()

	if !isNew && persisted != nil {
		stream.seedPeakTokens(persisted.PeakContextTokens)
	}
	p.applyOptions(ctx, entry.Conn, &sessRes, dialect, est.DefaultModeID, req.PermissionMode, req.ReadOnly, req.ModelID)

	// 可选：复用会话达到高水位阈值时，发送本轮用户消息前主动前置一次压缩。
	pendingReinject := persisted != nil && persisted.PendingCompactionReinject && !isNew
	if !isNew && !req.ResetSession && settings.AutoCompactEnabled && !strings.HasPrefix(strings.TrimSpace(req.Text), "/") {
		win := p.knownContextWindow(req.ModelID)
		if win > 0 && persisted != nil && persisted.PeakContextTokens*100 >= win*settings.AutoCompactThresholdPct {
			compacted, cmpErr := p.runPreTurnCompact(promptCtx, entry.Conn, sessRes.SessionID, dialect.CompactSlashCommand(), stream)
			if rec.wasCancelled() || errors.Is(cmpErr, context.Canceled) {
				close(promptDone)
				return acpruntime.SanitizeTurnResult(pluginapi.EngineTurnResult{StopReason: "aborted"}), nil
			}
			if cmpErr != nil {
				stream.emit(pluginapi.EngineTurnEvent{Kind: "warning", Text: fmt.Sprintf(msgAutoCompactFailed, cmpErr.Error())})
			} else if compacted {
				pendingReinject = true
			}
		}
	}

	prevSysHash := ""
	prevSysText := ""
	if persisted != nil && !isNew {
		prevSysHash = persisted.SystemPromptHash
		p.mu.Lock()
		prevSysText = p.lastSysPrompt[req.SessionID]
		p.mu.Unlock()
	}
	assembled := acpruntime.AssembleTurnPrompt(enginekit.PromptAssemblyInput{
		UserText:                      req.Text,
		Briefing:                      req.Briefing,
		SystemPromptAppend:            req.SystemPromptAppend,
		TurnContext:                   req.TurnContext,
		PreviousSystemPromptAppend:    prevSysText,
		PreviousSystemPromptHash:      prevSysHash,
		ResetSession:                  req.ResetSession,
		IsNewSession:                  isNew,
		BriefingAlreadyDelivered:      !isNew && persisted != nil && persisted.BriefingDelivered,
		PendingSystemReinject:         pendingReinject,
		SystemPromptSupportedNatively: sysDelivery.V2Param != nil || len(sysDelivery.SessionMeta) > 0,
	}, nil, nil)

	blocks, err := acpruntime.BuildPromptBlocksWithOptions(ctx, acpruntime.PromptBuildOptions{
		Host:          run.Host,
		UserText:      req.Text,
		PrefixText:    assembled.PrefixText,
		Attachments:   req.Attachments,
		Caps:          acpruntime.ResolvePromptCapabilities(&entry.InitResult),
		IsUserMessage: true,
		CanonicalCWD:  canonicalCWD,
		ExtraRoots:    extraRoots,
	})
	if err != nil {
		close(promptDone)
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, nil
	}

	if est.FallbackFromRecovery && !req.ResetSession && isNew {
		stream.emit(pluginapi.EngineTurnEvent{Kind: "warning", Text: msgSessionRebuilt})
	}

	promptRes, promptErr := entry.Conn.RunPromptTurn(promptCtx, sessRes.SessionID, blocks, nil, 0)
	close(promptDone)
	unreg()
	unreg = nil
	stream.finishAll()

	peak := stream.peakTokens()
	if !isNew && !stream.wasCompacted() && persisted != nil && persisted.PeakContextTokens > peak {
		peak = persisted.PeakContextTokens
	}
	turnOK := !rec.wasCancelled() && promptErr == nil && !errors.Is(promptErr, context.Canceled)
	nextSysHash := prevSysHash
	if turnOK {
		nextSysHash = assembled.NextSystemPromptHash
		p.mu.Lock()
		p.lastSysPrompt[req.SessionID] = assembled.NextSystemPromptAppend
		p.mu.Unlock()
	}
	completed := 0
	if persisted != nil && !isNew {
		completed = persisted.CompletedTurns
	}
	if turnOK {
		completed++
	}
	nextState := acpkit.PersistedSessionState{
		EngineID:                  EngineID,
		LaunchConfigFingerprint:   launchFP,
		NativeSessionID:           sessRes.SessionID,
		CanonicalCWD:              canonicalCWD,
		AdditionalDirectories:     extraRoots,
		ModelID:                   req.ModelID,
		BriefingDelivered:         assembled.NextBriefingDelivered || turnOK,
		SystemPromptHash:          nextSysHash,
		PeakContextTokens:         peak,
		PendingCompactionReinject: stream.wasCompacted() && !assembled.ConsumedReinject,
		MCPFingerprint:            acpkit.ComputeMCPFingerprint(req.MCPServers),
		MCPServerKeys:             acpkit.CollectMCPServerKeys(req.MCPServers),
		CompletedTurns:            completed,
		UpdatedAt:                 p.now().UnixMilli(),
	}
	p.saveSessionState(req.SessionID, run.SessionStore(), nextState)

	if rec.wasCancelled() || errors.Is(promptErr, context.Canceled) {
		return acpruntime.SanitizeTurnResult(pluginapi.EngineTurnResult{
			StopReason: "aborted", Text: stream.text(), Thinking: stream.thinking(),
		}), nil
	}
	if promptErr != nil {
		return acpruntime.SanitizeTurnResult(pluginapi.EngineTurnResult{
			StopReason: "error", ErrorMessage: acpruntime.RedactVerificationTokens(promptErr.Error()),
			Text: stream.text(), Thinking: stream.thinking(),
		}), nil
	}
	out := pluginapi.EngineTurnResult{
		StopReason: mapStopReason(promptRes.StopReason),
		Text:       stream.text(),
		Thinking:   stream.thinking(),
	}
	if out.StopReason == "error" && out.ErrorMessage == "" {
		if strings.EqualFold(strings.TrimSpace(promptRes.StopReason), "refusal") {
			out.ErrorMessage = msgEngineRefusal
		} else {
			out.ErrorMessage = msgEngineTurnFailed
		}
	}
	if promptRes.Usage != nil {
		inTok, outTok, cacheR, cacheW := normalizePromptUsage(promptRes.Usage)
		out.InputTokens = inTok
		out.OutputTokens = outTok
		out.CacheReadTokens = cacheR
		out.CacheWriteTokens = cacheW
	}
	return acpruntime.SanitizeTurnResult(out), nil
}

func (p *Plugin) applyOptions(
	ctx context.Context,
	conn *acpkit.Connection,
	sessRes *acpkit.SessionNewResult,
	dialect acpkit.Dialect,
	defaultMode, permMode string,
	readOnly bool,
	modelID string,
) {
	desired := acpkit.ResolveDesiredACPMode(sessRes, acpkit.ResolveModeOptions{
		Dialect:                dialect,
		PreferredDefaultModeID: defaultMode,
		PermissionMode:         permMode,
		ReadOnly:               readOnly,
	})
	var updates []acpkit.ConfigOptionSetValue
	if desired.ModeID != "" && desired.Changed {
		if desired.ConfigID != "" {
			updates = append(updates, acpkit.NewSelectConfigValue(desired.ConfigID, desired.ModeID))
		} else {
			_ = conn.SessionSetMode(ctx, sessRes.SessionID, desired.ModeID, 10*time.Second)
		}
	}
	if modelID = strings.TrimSpace(modelID); modelID != "" {
		for _, opt := range sessRes.ConfigOptions {
			if strings.EqualFold(opt.Category, "model") || strings.EqualFold(opt.ConfigID, "model") {
				updates = append(updates, acpkit.NewSelectConfigValue(opt.ConfigID, modelID))
				break
			}
		}
	}
	if len(updates) > 0 {
		_, _ = conn.ApplyConfigOptionsOrdered(ctx, sessRes.SessionID, updates, sessRes.ConfigOptions, 10*time.Second)
	}
}

func (p *Plugin) runPreTurnCompact(
	promptCtx context.Context,
	conn *acpkit.Connection,
	nativeSessionID, slashCmd string,
	stream *customStreamState,
) (bool, error) {
	stream.beginPreTurnCompact()
	_, rpcErr := conn.RunPromptTurn(promptCtx, nativeSessionID, []acpkit.ContentBlock{
		{Type: "text", Text: slashCmd},
	}, nil, 180*time.Second)
	summary, errMsg, alreadyEmitted, win := stream.endPreTurnCompact()
	if rpcErr != nil {
		return false, rpcErr
	}
	if errMsg != "" {
		return false, errors.New(errMsg)
	}
	stream.markCompacted()
	if !alreadyEmitted {
		stream.emit(pluginapi.EngineTurnEvent{Kind: "compaction", Text: summary, WindowTokens: win})
	}
	return true, nil
}

func (p *Plugin) runCompactTurn(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
	req := run.Request
	if err := p.validateEngineID(req.EngineID); err != nil {
		return pluginapi.EngineTurnResult{}, err
	}
	settings := p.getSettings(ctx, run.Host)
	if strings.TrimSpace(settings.Command) == "" {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: msgNotConfigured}, nil
	}
	persisted := p.loadSessionState(ctx, req.SessionID, run.SessionStore())
	if persisted == nil || persisted.NativeSessionID == "" {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: msgCompactNoSession}, nil
	}
	resolved, err := p.probeCLI(ctx, settings)
	if err != nil || !resolved.Found {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: msgCommandNotFound(settings.Command)}, nil
	}

	dialect := p.dialectFor(settings)
	pool, err := p.ensurePool(dialect)
	if err != nil {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, nil
	}
	cwd := persisted.CanonicalCWD
	if cwd == "" {
		cwd = acpruntime.CanonicalizeWorkspaceCWD(req.CWD)
	}
	launchFP := settings.LaunchFingerprint(resolved.Fingerprint)
	profileKey := acpruntime.BuildProfileKey(EngineID, launchFP, cwd, persisted.AdditionalDirectories)
	entry, err := pool.Acquire(ctx, profileKey, settings.ProcessSpec(cwd))
	if err != nil {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, nil
	}

	promptCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream := newCustomStreamState(promptCtx, promptCtx, run, dialect, acpkit.ApprovalBridgeContext{Dialect: dialect}, entry.Conn.Codec())
	defer stream.dispose()
	handlers := acpkit.SessionHandlers{OnSessionUpdate: stream.handleSessionUpdate}
	endSetup, err := pool.BeginSessionSetup(profileKey)
	if err != nil {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, nil
	}
	sessCWD := cwd
	if sessCWD == "" {
		sessCWD = entry.TempDir
	}
	est, err := acpkit.EstablishSession(ctx, entry.Conn, acpkit.EstablishSessionInput{
		EngineID:                EngineID,
		LaunchConfigFingerprint: launchFP,
		CWD:                     sessCWD,
		AdditionalDirectories:   persisted.AdditionalDirectories,
		PrevState:               persisted,
		Dialect:                 dialect,
		AuthMethodID:            settings.AuthMethod,
	})
	if err != nil {
		endSetup()
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, nil
	}
	unreg, err := pool.RegisterSession(profileKey, est.Session.SessionID, handlers)
	endSetup()
	if err != nil {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, nil
	}
	defer unreg()

	_, cmpErr := p.runPreTurnCompact(promptCtx, entry.Conn, est.Session.SessionID, dialect.CompactSlashCommand(), stream)
	if cmpErr != nil {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: cmpErr.Error()}, nil
	}
	updated := *persisted
	updated.NativeSessionID = est.Session.SessionID
	updated.PendingCompactionReinject = true
	updated.PeakContextTokens = 0
	updated.UpdatedAt = p.now().UnixMilli()
	p.saveSessionState(req.SessionID, run.SessionStore(), updated)
	return acpruntime.SanitizeTurnResult(pluginapi.EngineTurnResult{StopReason: "done"}), nil
}

func (p *Plugin) runForkTurn(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
	req := run.Request
	if err := p.validateEngineID(req.EngineID); err != nil {
		return pluginapi.EngineTurnResult{}, err
	}
	settings := p.getSettings(ctx, run.Host)
	if strings.TrimSpace(settings.Command) == "" {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: msgNotConfigured}, nil
	}
	var srcStore *pluginsdk.SessionKVClient
	if run.Host != nil {
		srcStore = run.Host.SessionStore(req.SourceSessionID)
	}
	srcState := p.loadSessionState(ctx, req.SourceSessionID, srcStore)
	if srcState == nil || srcState.NativeSessionID == "" {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: msgForkNoSession}, nil
	}
	resolved, err := p.probeCLI(ctx, settings)
	if err != nil || !resolved.Found {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: msgCommandNotFound(settings.Command)}, nil
	}
	dialect := p.dialectFor(settings)
	pool, err := p.ensurePool(dialect)
	if err != nil {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, nil
	}
	cwd := acpruntime.CanonicalizeWorkspaceCWD(req.CWD)
	if cwd == "" {
		cwd = srcState.CanonicalCWD
	}
	launchFP := settings.LaunchFingerprint(resolved.Fingerprint)
	profileKey := acpruntime.BuildProfileKey(EngineID, launchFP, cwd, srcState.AdditionalDirectories)
	entry, err := pool.Acquire(ctx, profileKey, settings.ProcessSpec(cwd))
	if err != nil {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, nil
	}
	if !entry.Conn.SupportsSessionFork() {
		return pluginapi.EngineTurnResult{}, pluginapi.NewError(pluginapi.CodeUnsupported, msgForkUnsupported)
	}
	assembledMCP, _, err := acpkit.BuildSessionMCPServers(entry.Conn, req.MCPServers, p.selfExec())
	if err != nil {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, nil
	}
	sessCWD := cwd
	if sessCWD == "" {
		sessCWD = entry.TempDir
	}
	forkRes, err := entry.Conn.SessionFork(ctx, acpkit.SessionForkRequest{
		SessionID:             srcState.NativeSessionID,
		CWD:                   sessCWD,
		AdditionalDirectories: srcState.AdditionalDirectories,
		MCPServers:            assembledMCP,
	}, 10*time.Second)
	if err != nil {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, nil
	}
	next := *srcState
	next.NativeSessionID = strings.TrimSpace(forkRes.SessionID)
	next.BriefingDelivered = true
	next.UpdatedAt = p.now().UnixMilli()
	p.saveSessionState(req.SessionID, run.SessionStore(), next)
	return pluginapi.EngineTurnResult{StopReason: "done"}, nil
}

func (p *Plugin) runOneshotTurn(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
	req := run.Request
	if err := p.validateEngineID(req.EngineID); err != nil {
		return pluginapi.EngineTurnResult{}, err
	}
	settings := p.getSettings(ctx, run.Host)
	if strings.TrimSpace(settings.Command) == "" {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: msgNotConfigured}, nil
	}
	resolved, err := p.probeCLI(ctx, settings)
	if err != nil || !resolved.Found {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: msgCommandNotFound(settings.Command)}, nil
	}
	caps := acpkit.DefaultClientCapabilities()
	res, err := acpruntime.RunOneshot(ctx, acpruntime.OneshotOptions{
		ProcessSpec:        settings.ProbeProcessSpec(),
		Dialect:            p.dialectFor(settings),
		ClientCapabilities: &caps,
		ModelID:            req.ModelID,
		Prompt:             req.Text,
		SystemPromptAppend: req.SystemPromptAppend,
		TurnContext:        req.TurnContext,
		ClientName:         PluginID,
		ClientVersion:      PluginVersion,
		Spawn:              p.spawnFn(),
		OnTextDelta: func(chunk string) {
			if run.Host != nil && chunk != "" {
				_ = run.Emit(ctx, acpruntime.SanitizeTurnEvent(pluginapi.EngineTurnEvent{Kind: "text", Text: chunk}))
			}
		},
	})
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return acpruntime.SanitizeTurnResult(pluginapi.EngineTurnResult{StopReason: "aborted", Text: res.Text}), nil
		}
		return acpruntime.SanitizeTurnResult(pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error(), Text: res.Text}), nil
	}
	out := pluginapi.EngineTurnResult{StopReason: mapStopReason(res.StopReason), Text: res.Text}
	if res.Usage != nil {
		inTok, outTok, cacheR, cacheW := normalizePromptUsage(res.Usage)
		out.InputTokens = inTok
		out.OutputTokens = outTok
		out.CacheReadTokens = cacheR
		out.CacheWriteTokens = cacheW
	}
	return acpruntime.SanitizeTurnResult(out), nil
}

func (p *Plugin) handleStateSync(_ context.Context, body pluginapi.StateSyncBody) error {
	switch body.Scope {
	case "sessionStore":
		p.sessionStore.HandleStateSync(body)
	case "settings":
		p.mu.Lock()
		p.cachedSettings = nil
		p.lastResolve = nil
		p.lastResolveCmd = ""
		p.mu.Unlock()
	}
	return nil
}

func (p *Plugin) handleSessionDeleted(ctx context.Context, ev pluginapi.HookEvent) error {
	sid := strings.TrimSpace(ev.SessionID)
	if sid == "" {
		return nil
	}
	p.sessionStore.Evict(sid)
	p.mu.Lock()
	delete(p.sessionProfile, sid)
	delete(p.lastSysPrompt, sid)
	host := p.host
	p.mu.Unlock()
	if host != nil {
		_ = host.SessionStore(sid).Delete(ctx, sessionStoreKey)
	}
	return nil
}

func (p *Plugin) loadSessionState(ctx context.Context, sid string, ss *pluginsdk.SessionKVClient) *acpkit.PersistedSessionState {
	if ss == nil {
		return nil
	}
	st, ok, err := p.sessionStore.Load(ctx, sid, ss)
	if err != nil || !ok {
		return nil
	}
	return &st
}

func (p *Plugin) saveSessionState(sid string, ss *pluginsdk.SessionKVClient, st acpkit.PersistedSessionState) {
	if ss == nil {
		return
	}
	_ = p.sessionStore.Save(context.Background(), sid, ss, st)
}

func (p *Plugin) knownContextWindow(modelID string) int {
	p.mu.Lock()
	cat := p.lastCatalog
	p.mu.Unlock()
	if cat == nil {
		return 0
	}
	for _, m := range cat.Snapshot.Models {
		if strings.EqualFold(m.ModelID, strings.TrimSpace(modelID)) && m.ContextWindow > 0 {
			return m.ContextWindow
		}
	}
	if len(cat.Snapshot.Models) > 0 {
		return cat.Snapshot.Models[0].ContextWindow
	}
	return 0
}

func mapStopReason(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "cancelled", "canceled", "aborted":
		return "aborted"
	case "max_tokens", "max_turns":
		return "max_turns"
	case "error", "refusal":
		return "error"
	default:
		return "done"
	}
}
