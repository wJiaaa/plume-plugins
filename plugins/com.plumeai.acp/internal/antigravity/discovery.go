// discovery.go 实现 Antigravity 模型目录、思考档位、上下文窗口与斜杠命令的隔离探测与指纹缓存。
package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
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

// DiscoveredModel 描述单个探测到的 Antigravity 模型及其思考档位和上下文窗口。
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
	Fingerprint    string                `json:"fingerprint"`
	Version        string                `json:"version"`
	Models         []DiscoveredModel     `json:"models"`
	DefaultModelID string                `json:"defaultModelId,omitempty"`
	Commands       []acpkit.SlashCommand `json:"commands"`
	FetchedAtMs    int64                 `json:"fetchedAtMs"`
}

// DiscoverModelsOptions 配置模型目录探测参数。
type DiscoverModelsOptions struct {
	Bridge        enginekit.StdioBridge
	Store         StoreBridge
	OverridePath  string
	Force         bool
	VersionResult *VersionCheckResult
	ClientName    string
	ClientVersion string
	CommandsWait  time.Duration
	UsageWait     time.Duration
}

// DiscoverModelsResult 表示模型目录探测的最终输出。
type DiscoverModelsResult struct {
	Catalog   DiscoveredCatalog
	CLI       VersionCheckResult
	FromCache bool
}

// DiscoverModels 优先命中指纹缓存；缓存失效或 Force=true 时拉起只读隔离 agy 探测全部模型、思考档位、窗口与斜杠命令。
// 报错或空模型列表绝不写入正缓存，且所有真实错误原样返回。
func DiscoverModels(ctx context.Context, opts DiscoverModelsOptions) (DiscoverModelsResult, error) {
	if opts.Bridge == nil {
		return DiscoverModelsResult{}, errors.New("DiscoverModels requires Bridge")
	}
	if !opts.Force && opts.Store != nil {
		if hit, ok := tryLoadCachedCatalog(ctx, opts); ok {
			return hit, nil
		}
	}

	var cli VersionCheckResult
	if opts.VersionResult != nil {
		cli = *opts.VersionResult
	} else {
		var err error
		cli, err = CheckVersion(ctx, VersionCheckOptions{Bridge: opts.Bridge, OverridePath: opts.OverridePath})
		if err != nil {
			return DiscoverModelsResult{}, err
		}
	}
	if !cli.Found || !cli.Supported {
		msg := cli.Error
		if msg == "" {
			msg = fmt.Sprintf("agy CLI 不可用或版本低于 %s。", MinVersion)
		}
		return DiscoverModelsResult{CLI: cli}, errors.New(msg)
	}

	cat, err := DiscoverModelsLive(ctx, opts, cli)
	if err != nil {
		return DiscoverModelsResult{CLI: cli}, err
	}
	if opts.Store != nil && len(cat.Models) > 0 {
		// 仅非空模型目录写入缓存；缓存持久化失败不阻断本次探测返回。
		_ = opts.Store.Set(ctx, CatalogCacheStoreKey, cat)
	}
	return DiscoverModelsResult{Catalog: cat, CLI: cli, FromCache: false}, nil
}

func tryLoadCachedCatalog(ctx context.Context, opts DiscoverModelsOptions) (DiscoverModelsResult, bool) {
	resolved, err := opts.Bridge.Resolve(ctx, pluginsdk.ProcessResolveRequest{
		Binary:       BinaryName,
		OverridePath: strings.TrimSpace(opts.OverridePath),
	})
	if err != nil || !resolved.Found || resolved.Fingerprint == "" {
		return DiscoverModelsResult{}, false
	}
	raw, exists, err := opts.Store.Get(ctx, CatalogCacheStoreKey)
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
	if cmp, err := CompareSemver(cached.Version, MinVersion); err != nil || cmp < 0 {
		return DiscoverModelsResult{}, false
	}
	cached.Commands = FilterSlashCommands(cached.Commands)
	cli := VersionCheckResult{
		Found:         true,
		Path:          resolved.Path,
		Fingerprint:   resolved.Fingerprint,
		SSHEnvVar:     resolved.SSHEnvVar,
		Platform:      resolved.Platform,
		ProtectedDirs: sanitizeProtectedDirs(resolved.ProtectedDirs),
		Version:       cached.Version,
		Supported:     true,
	}
	return DiscoverModelsResult{Catalog: cached, CLI: cli, FromCache: true}, true
}

// DiscoverModelsLive 强制拉起隔离临时 agy 子进程执行实时模型、思考档位、上下文窗口与斜杠命令探测。
func DiscoverModelsLive(ctx context.Context, opts DiscoverModelsOptions, cli VersionCheckResult) (DiscoveredCatalog, error) {
	if opts.Bridge == nil {
		return DiscoveredCatalog{}, errors.New("DiscoverModelsLive requires Bridge")
	}
	commandsWait := opts.CommandsWait
	if commandsWait <= 0 {
		commandsWait = DefaultCommandsWait
	}
	usageWait := opts.UsageWait
	if usageWait <= 0 {
		usageWait = DefaultUsageWait
	}
	spec := BuildIsolatedProbeLaunchSpec(opts.OverridePath)
	spawned, err := opts.Bridge.Spawn(ctx, spec.ToSpawnRequest())
	if err != nil {
		return DiscoveredCatalog{}, err
	}

	var rpc *acpkit.RPCClient
	defer func() {
		if rpc != nil {
			rpc.Dispose("discovery_done", nil)
		}
		kctx, kcancel := context.WithTimeout(context.Background(), 3*time.Second)
		// 探测子进程退出清理，若已退出则忽略 kill 错误。
		_, _ = opts.Bridge.Kill(kctx, spawned.ProcID, true)
		kcancel()
	}()

	rpc, err = acpkit.NewRPCClient(acpkit.RPCClientOptions{
		Bridge:         opts.Bridge,
		ProcID:         spawned.ProcID,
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
		RPC:        rpc,
		Dialect:    DefaultDialect,
		ClientInfo: acpkit.ClientInfo{Name: opts.ClientName, Version: opts.ClientVersion},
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
							var parsed []acpkit.ConfigOption
							if json.Unmarshal(b, &parsed) == nil && len(parsed) > 0 {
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
		CWD:        spawned.ResolvedCWD,
		MCPServers: []acpkit.HTTPMCPServer{},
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
		updatedOpts, err := conn.SessionSetConfigOption(ctx, sessRes.SessionID, modelOptID, m.ID, 15*time.Second)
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
		_, _ = conn.SessionSetConfigOption(ctx, sessRes.SessionID, modelOptID, defaultModelID, 10*time.Second)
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
	finalCmds := FilterSlashCommands(commands)
	mu.Unlock()

	return DiscoveredCatalog{
		SchemaVersion:  CatalogCacheSchemaVersion,
		Fingerprint:    cli.Fingerprint,
		Version:        cli.Version,
		Models:         models,
		DefaultModelID: defaultModelID,
		Commands:       finalCmds,
		FetchedAtMs:    time.Now().UnixMilli(),
	}, nil
}
