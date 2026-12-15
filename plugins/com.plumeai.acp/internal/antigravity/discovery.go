// discovery.go 实现 ACP 引擎模型目录、思考档位、上下文窗口与斜杠命令的直跑隔离探测与指纹缓存。
package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

const (
	CatalogCacheStoreKey      = "catalog_cache"
	CatalogCacheSchemaVersion = 2
	DefaultCommandsWait       = 1500 * time.Millisecond
	DefaultUsageWait          = 60 * time.Millisecond
)

// StoreBridge 抽象插件持久化 KV 存取，便于探测与配额模块零耦合复用。
type StoreBridge interface {
	Get(ctx context.Context, key string) (json.RawMessage, bool, error)
	Set(ctx context.Context, key string, val any) error
}

// DiscoveredModel 描述单个探测到的 ACP 模型及其思考档位和上下文窗口。
type DiscoveredModel struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Description     string   `json:"description,omitempty"`
	ThinkingOptions []string `json:"thinkingOptions,omitempty"`
	DefaultThinking string   `json:"defaultThinking,omitempty"`
	ContextWindow   int      `json:"contextWindow,omitempty"`
	SupportsVision  bool     `json:"supportsVision"`
}

// DiscoveredCatalog 描述可按 CLI 指纹持久化的模型与斜杠命令目录快照。
type DiscoveredCatalog struct {
	SchemaVersion  int                   `json:"schemaVersion"`
	EngineID       string                `json:"engineId,omitempty"`
	Fingerprint    string                `json:"fingerprint"`
	Version        string                `json:"version"`
	Models         []DiscoveredModel     `json:"models"`
	DefaultModelID string                `json:"defaultModelId,omitempty"`
	Commands       []acpkit.SlashCommand `json:"commands"`
	FetchedAtMs    int64                 `json:"fetchedAtMs"`
}

// DiscoverModelsOptions 配置模型目录探测参数（支持任意 ACP 预设复用与测试注入）。
type DiscoverModelsOptions struct {
	EngineID           string
	Store              StoreBridge
	StoreKey           string
	OverridePath       string
	ProcessSpec        *enginekit.ProcessSpec
	ResolveSpec        *enginekit.ResolveBinarySpec
	Dialect            acpkit.Dialect
	ClientCapabilities *acpkit.ClientCapabilities
	SkipVersionGate    bool
	DeleteSessionAfter bool
	Force              bool
	VersionResult      *VersionCheckResult
	ClientName         string
	ClientVersion      string
	CommandsWait       time.Duration
	UsageWait          time.Duration
	Resolve            func(context.Context, enginekit.ResolveBinarySpec) (enginekit.ResolveResult, error)
	Spawn              func(context.Context, enginekit.ProcessSpec) (enginekit.Process, error)
}

// DiscoverModelsResult 表示模型目录探测的最终输出。
type DiscoverModelsResult struct {
	Catalog   DiscoveredCatalog
	CLI       VersionCheckResult
	FromCache bool
}

// DiscoverModels 优先命中指纹缓存；缓存失效或 Force=true 时拉起隔离直跑 ACP 进程探测全部模型、思考档位、窗口与斜杠命令。
// 报错或空模型列表绝不写入正缓存，且所有真实错误原样返回。
func DiscoverModels(ctx context.Context, opts DiscoverModelsOptions) (DiscoverModelsResult, error) {
	if !opts.Force && opts.Store != nil {
		if hit, ok := tryLoadCachedCatalog(ctx, opts); ok {
			return hit, nil
		}
	}

	resolveFn := opts.Resolve
	if resolveFn == nil {
		resolveFn = enginekit.ResolveBinary
	}

	var cli VersionCheckResult
	if opts.VersionResult != nil {
		cli = *opts.VersionResult
	} else if opts.SkipVersionGate {
		rSpec := resolveSpecForDiscovery(opts)
		resolved, err := resolveFn(ctx, rSpec)
		if err != nil {
			return DiscoverModelsResult{}, err
		}
		cli = VersionCheckResult{
			Found:       resolved.Found,
			Path:        resolved.Path,
			Fingerprint: resolved.Fingerprint,
			SSHEnvVar:   resolved.SSHEnvVar,
			Platform:    resolved.Platform,
			Supported:   resolved.Found,
		}
		if !resolved.Found {
			cli.Error = "CLI binary not found on PATH: " + rSpec.Binary
		}
	} else {
		var err error
		cli, err = CheckVersion(ctx, VersionCheckOptions{
			OverridePath: opts.OverridePath,
			Resolve:      opts.Resolve,
			Spawn:        opts.Spawn,
		})
		if err != nil {
			return DiscoverModelsResult{}, err
		}
	}
	if !cli.Found || !cli.Supported {
		msg := cli.Error
		if msg == "" {
			msg = MsgCLIUnavailable(MinVersion)
		}
		return DiscoverModelsResult{CLI: cli}, errors.New(msg)
	}

	cat, err := DiscoverModelsLive(ctx, opts, cli)
	if err != nil {
		return DiscoverModelsResult{CLI: cli}, err
	}
	if opts.Store != nil && len(cat.Models) > 0 {
		// 仅非空模型目录写入缓存；缓存持久化失败不阻断本次探测返回。
		_ = opts.Store.Set(ctx, discoveryStoreKey(opts), cat)
	}
	return DiscoverModelsResult{Catalog: cat, CLI: cli, FromCache: false}, nil
}

func discoveryStoreKey(opts DiscoverModelsOptions) string {
	if k := strings.TrimSpace(opts.StoreKey); k != "" {
		return k
	}
	return CatalogCacheStoreKey
}

func discoveryEngineID(opts DiscoverModelsOptions) string {
	if id := strings.TrimSpace(opts.EngineID); id != "" {
		return id
	}
	return EngineID
}

func resolveSpecForDiscovery(opts DiscoverModelsOptions) enginekit.ResolveBinarySpec {
	if opts.ResolveSpec != nil {
		return *opts.ResolveSpec
	}
	if opts.ProcessSpec != nil {
		return enginekit.ResolveBinarySpec{
			Binary:       opts.ProcessSpec.Binary,
			OverridePath: opts.ProcessSpec.OverridePath,
			SearchHints:  opts.ProcessSpec.SearchHints,
		}
	}
	return enginekit.ResolveBinarySpec{
		Binary:       BinaryName,
		OverridePath: strings.TrimSpace(opts.OverridePath),
		SearchHints:  BinarySearchHints(),
	}
}

func tryLoadCachedCatalog(ctx context.Context, opts DiscoverModelsOptions) (DiscoverModelsResult, bool) {
	resolveFn := opts.Resolve
	if resolveFn == nil {
		resolveFn = enginekit.ResolveBinary
	}
	resolved, err := resolveFn(ctx, resolveSpecForDiscovery(opts))
	if err != nil || !resolved.Found || resolved.Fingerprint == "" {
		return DiscoverModelsResult{}, false
	}
	raw, exists, err := opts.Store.Get(ctx, discoveryStoreKey(opts))
	if err != nil || !exists || len(raw) == 0 {
		return DiscoverModelsResult{}, false
	}
	var cached DiscoveredCatalog
	if err := json.Unmarshal(raw, &cached); err != nil {
		return DiscoverModelsResult{}, false
	}
	if cached.SchemaVersion != CatalogCacheSchemaVersion || cached.Fingerprint != resolved.Fingerprint || len(cached.Models) == 0 {
		return DiscoverModelsResult{}, false
	}
	if !opts.SkipVersionGate {
		if cmp, err := CompareSemver(cached.Version, MinVersion); err != nil || cmp < 0 {
			return DiscoverModelsResult{}, false
		}
	}
	dialect := opts.Dialect
	if dialect == nil {
		dialect = DefaultDialect
	}
	cached.Commands = dialect.FilterSlashCommands(cached.Commands)
	if cached.EngineID == "" {
		cached.EngineID = discoveryEngineID(opts)
	}
	cli := VersionCheckResult{
		Found:       true,
		Path:        resolved.Path,
		Fingerprint: resolved.Fingerprint,
		SSHEnvVar:   resolved.SSHEnvVar,
		Platform:    resolved.Platform,
		Version:     cached.Version,
		Supported:   true,
	}
	return DiscoverModelsResult{Catalog: cached, CLI: cli, FromCache: true}, true
}

// DiscoverModelsLive 强制拉起隔离临时直跑 ACP 子进程执行实时模型、思考档位、上下文窗口与斜杠命令探测。
func DiscoverModelsLive(ctx context.Context, opts DiscoverModelsOptions, cli VersionCheckResult) (DiscoveredCatalog, error) {
	commandsWait := opts.CommandsWait
	if commandsWait <= 0 {
		commandsWait = DefaultCommandsWait
	}
	usageWait := opts.UsageWait
	if usageWait <= 0 {
		usageWait = DefaultUsageWait
	}
	spawnFn := opts.Spawn
	if spawnFn == nil {
		spawnFn = enginekit.SpawnDirectProcess
	}
	dialect := opts.Dialect
	if dialect == nil {
		dialect = DefaultDialect
	}
	var spec enginekit.ProcessSpec
	if opts.ProcessSpec != nil {
		spec = *opts.ProcessSpec
	} else {
		spec = BuildIsolatedProbeProcessSpec(opts.OverridePath)
	}
	proc, err := spawnFn(ctx, spec)
	if err != nil {
		return DiscoveredCatalog{}, err
	}

	var rpc *acpkit.RPCClient
	defer func() {
		if rpc != nil {
			rpc.Dispose("discovery_done", nil)
		}
		_ = proc.Terminate(3 * time.Second)
	}()

	rpc, err = acpkit.NewRPCClient(acpkit.RPCClientOptions{
		Process:        proc,
		DefaultTimeout: 20 * time.Second,
	})
	if err != nil {
		return DiscoveredCatalog{}, err
	}

	var (
		mu            sync.Mutex
		commands      []acpkit.SlashCommand
		gotCommands   bool
		commandsCh    = make(chan struct{})
		commandsOnce  sync.Once
		lastUsageSize int
		usageSeq      int
		usageNotify   = make(chan int, 16)
		latestCfgOpts []acpkit.ConfigOption
	)
	conn, err := acpkit.NewConnection(acpkit.ConnectionOptions{
		RPC:                rpc,
		Dialect:            dialect,
		ClientInfo:         acpkit.ClientInfo{Name: opts.ClientName, Version: opts.ClientVersion},
		ClientCapabilities: opts.ClientCapabilities,
		Handlers: acpkit.ConnectionHandlers{
			OnSessionUpdate: func(_ string, upd acpkit.RawSessionUpdate) {
				switch firstString(upd, "sessionUpdate", "type") {
				case "available_commands_update":
					parsed := ParseSlashCommands(upd["availableCommands"])
					mu.Lock()
					commands = parsed
					gotCommands = true
					mu.Unlock()
					commandsOnce.Do(func() { close(commandsCh) })
				case "usage_update":
					if sz, ok := finitePosInt(upd["size"]); ok {
						mu.Lock()
						lastUsageSize = sz
						usageSeq++
						seq := usageSeq
						mu.Unlock()
						select {
						case usageNotify <- seq:
						default:
						}
					}
				case "config_option_update":
					if rawOpts, ok := upd["configOptions"]; ok {
						if b, err := json.Marshal(rawOpts); err == nil {
							if parsed, err := acpkit.DecodeConfigOptions(b); err == nil && len(parsed) > 0 {
								mu.Lock()
								latestCfgOpts = parsed
								mu.Unlock()
							}
						}
					}
				}
			},
		},
	})
	if err != nil {
		return DiscoveredCatalog{}, err
	}

	if _, err := conn.Initialize(ctx, 20*time.Second); err != nil {
		return DiscoveredCatalog{}, err
	}
	sessStart := time.Now()
	sessRes, err := conn.SessionNew(ctx, acpkit.SessionNewParams{
		CWD:        proc.ResolvedCWD(),
		MCPServers: []acpkit.MCPServer{},
	}, 20*time.Second)
	if err != nil {
		return DiscoveredCatalog{}, err
	}

	waitForUsageAfter := func(prevSeq int) int {
		mu.Lock()
		if usageSeq > prevSeq {
			sz := lastUsageSize
			mu.Unlock()
			return sz
		}
		mu.Unlock()
		timer := time.NewTimer(usageWait)
		defer timer.Stop()
		for {
			select {
			case seq := <-usageNotify:
				if seq > prevSeq {
					mu.Lock()
					sz := lastUsageSize
					mu.Unlock()
					return sz
				}
			case <-timer.C:
				// 超时说明切换后的模型未上报新 usage_update，严禁复用上一模型的过期窗口大小。
				return 0
			case <-ctx.Done():
				return 0
			}
		}
	}

	initialWindow := waitForUsageAfter(0)
	mu.Lock()
	cfgOpts := sessRes.ConfigOptions
	if len(cfgOpts) == 0 && len(latestCfgOpts) > 0 {
		cfgOpts = latestCfgOpts
	}
	mu.Unlock()

	models, modelOptID, defaultModelID := extractInitialModels(sessRes, cfgOpts)
	initThinkOpts, initThinkDef := extractThinkingOption(cfgOpts)

	currentModelID := defaultModelID
	for i := range models {
		if err := ctx.Err(); err != nil {
			return DiscoveredCatalog{}, err
		}
		m := &models[i]
		if m.ID == currentModelID {
			m.ThinkingOptions = initThinkOpts
			m.DefaultThinking = initThinkDef
			if initialWindow > 0 {
				m.ContextWindow = initialWindow
			}
			continue
		}
		if modelOptID == "" || sessRes.SessionID == "" {
			continue
		}
		mu.Lock()
		prevSeq := usageSeq
		mu.Unlock()
		updatedOpts, err := conn.SessionSetConfigOption(ctx, sessRes.SessionID, acpkit.NewSelectConfigValue(modelOptID, m.ID), 15*time.Second)
		if err != nil {
			if ctx.Err() != nil {
				return DiscoveredCatalog{}, ctx.Err()
			}
			continue
		}
		currentModelID = m.ID
		m.ThinkingOptions, m.DefaultThinking = extractThinkingOption(updatedOpts)
		if w := waitForUsageAfter(prevSeq); w > 0 {
			m.ContextWindow = w
		}
	}
	if err := ctx.Err(); err != nil {
		return DiscoveredCatalog{}, err
	}
	if modelOptID != "" && defaultModelID != "" && currentModelID != defaultModelID && sessRes.SessionID != "" {
		// 探测完毕切回默认模型，失败不影响目录返回。
		_, _ = conn.SessionSetConfigOption(ctx, sessRes.SessionID, acpkit.NewSelectConfigValue(modelOptID, defaultModelID), 10*time.Second)
	}
	if opts.DeleteSessionAfter && sessRes.SessionID != "" && conn.SupportsSessionDelete() {
		// OpenCode 等持久会话型 CLI 探测结束后主动清理临时会话，忽略失败不阻断目录返回。
		dctx, dcancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = conn.SessionDelete(dctx, sessRes.SessionID, 3*time.Second)
		dcancel()
	}
	fillFamilyContextWindows(models, defaultModelID)

	mu.Lock()
	alreadyGotCmds := gotCommands
	mu.Unlock()
	if !alreadyGotCmds {
		rem := commandsWait - time.Since(sessStart)
		if rem > 0 {
			t := time.NewTimer(rem)
			select {
			case <-commandsCh:
			case <-t.C:
			case <-ctx.Done():
				t.Stop()
				return DiscoveredCatalog{}, ctx.Err()
			}
			t.Stop()
		}
	}
	if err := ctx.Err(); err != nil {
		return DiscoveredCatalog{}, err
	}

	mu.Lock()
	finalCmds := dialect.FilterSlashCommands(commands)
	mu.Unlock()

	return DiscoveredCatalog{
		SchemaVersion:  CatalogCacheSchemaVersion,
		EngineID:       discoveryEngineID(opts),
		Fingerprint:    cli.Fingerprint,
		Version:        cli.Version,
		Models:         models,
		DefaultModelID: defaultModelID,
		Commands:       finalCmds,
		FetchedAtMs:    time.Now().UnixMilli(),
	}, nil
}
