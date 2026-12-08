// discovery.go 实现 Codex CLI 探测、模型目录分页发现与缓存，以及账号配额查询和 401 刷新令牌单次重试。
package engine

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/translator"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	cliNotFoundError      = "未在本机找到 codex CLI，请先安装并确认已加入 PATH。"
	authRequiredError     = "Codex 登录状态已失效或尚未登录，请在终端运行 `codex login` 重新登录后再试。"
	cliVersionTimeout     = 10 * time.Second
	modelListPageTimeout  = 15 * time.Second
	modelListMaxPages     = 10
	rateLimitsTimeout     = 15 * time.Second
	accountRefreshTimeout = 8 * time.Second
)

// KVStore 抽象插件级或会话级 KV 存储客户端。
type KVStore interface {
	Get(ctx context.Context, key string) (json.RawMessage, bool, error)
	Set(ctx context.Context, key string, value any) error
}

// DiscoveryHost 抽象发现服务依赖的宿主池能力。
type DiscoveryHost interface {
	EnsureStarted(ctx context.Context, codexVersion string) (protocol.InitializeResponse, error)
	Request(ctx context.Context, method string, params any, timeout time.Duration, codexVersion string) (json.RawMessage, error)
	GetLatestRateLimits() *protocol.AccountRateLimitSnapshot
}

// DiscoveryOptions 配置 DiscoveryService 所需依赖。
type DiscoveryOptions struct {
	ProcessStdio protocol.ProcessStdio
	Host         DiscoveryHost
	Store        KVStore
	GetSettings  func(ctx context.Context) (protocol.PluginSettings, error)
	Logger       protocol.Logger
}

// ListModelsResult 封装模型目录发现结果与缓存来源标记。
type ListModelsResult struct {
	Models    []pluginapi.EngineModel `json:"models"`
	FromCache bool                    `json:"fromCache"`
	CLI       CLIInfo                 `json:"cli"`
	Error     string                  `json:"error,omitempty"`
}

// RateLimitsResult 封装账号配额读取结果。
type RateLimitsResult struct {
	Snapshot     *protocol.AccountRateLimitSnapshot `json:"snapshot"`
	FetchedAtMs  int64                              `json:"fetchedAtMs"`
	AuthRequired bool                               `json:"authRequired"`
	IsThirdParty bool                               `json:"isThirdParty"`
	Error        string                             `json:"error,omitempty"`
}

// DiscoveryService 负责 CLI 探测、模型目录发现缓存与手动账号配额查询。
type DiscoveryService struct {
	stdio       protocol.ProcessStdio
	host        DiscoveryHost
	store       KVStore
	getSettings func(ctx context.Context) (protocol.PluginSettings, error)
	logger      protocol.Logger

	mu                 sync.Mutex
	versionByFP        map[string]string
	modelMetaByID      map[string]CachedModelMeta
	observedWindows    map[string]int
	metaHydrated       bool
	metaLoadInflightCh chan struct{}
	cachedCommands     []pluginapi.EngineSlashCommand
	commandsCachedAt   time.Time
	commandsCached     bool
	cwdCommands        map[string]cwdSkillsCacheEntry
	skillsCacheGen     uint64
	forceReloadSkills  bool
}

// NewDiscoveryService 创建新的 Codex 环境探测与发现服务。
func NewDiscoveryService(opts DiscoveryOptions) *DiscoveryService {
	return &DiscoveryService{
		stdio:           opts.ProcessStdio,
		host:            opts.Host,
		store:           opts.Store,
		getSettings:     opts.GetSettings,
		logger:          opts.Logger,
		versionByFP:     make(map[string]string),
		modelMetaByID:   make(map[string]CachedModelMeta),
		observedWindows: make(map[string]int),
	}
}

// ProbeCLI 探测本机 codex 二进制位置、指纹与版本；同指纹在非强制模式下复用内存版本缓存。
func (d *DiscoveryService) ProbeCLI(ctx context.Context, force bool) (CLIInfo, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var overridePath string
	if d.getSettings != nil {
		if st, err := d.getSettings(ctx); err == nil {
			overridePath = strings.TrimSpace(st.OverridePath)
		}
	}
	res, err := d.stdio.Resolve(ctx, pluginsdk.ProcessResolveRequest{
		Binary:       "codex",
		OverridePath: overridePath,
	})
	if err != nil {
		return CLIInfo{}, err
	}
	if !res.Found {
		return CLIInfo{Found: false, Error: cliNotFoundError}, nil
	}

	if !force && res.Fingerprint != "" {
		d.mu.Lock()
		cachedVer, ok := d.versionByFP[res.Fingerprint]
		d.mu.Unlock()
		if ok {
			return CLIInfo{
				Found:       true,
				Path:        res.Path,
				Version:     strPtrOrNil(cachedVer),
				Fingerprint: res.Fingerprint,
				Platform:    res.Platform,
			}, nil
		}
	}

	ver := d.readCLIVersion(ctx, overridePath)
	if res.Fingerprint != "" && ver != "" {
		d.mu.Lock()
		d.versionByFP[res.Fingerprint] = ver
		d.mu.Unlock()
	}
	return CLIInfo{
		Found:       true,
		Path:        res.Path,
		Version:     strPtrOrNil(ver),
		Fingerprint: res.Fingerprint,
		Platform:    res.Platform,
	}, nil
}

// ListModels 获取 Codex 可用模型目录：优先命中同指纹缓存，失败时降级为空列表返回错误文案不抛致命异常。
func (d *DiscoveryService) ListModels(ctx context.Context, forceRefresh bool) ListModelsResult {
	if forceRefresh {
		d.mu.Lock()
		d.commandsCached = false
		d.mu.Unlock()
	}
	cli, err := d.ProbeCLI(ctx, false)
	if err != nil {
		msg := translator.FormatErrorMessage(err)
		return ListModelsResult{Models: []pluginapi.EngineModel{}, CLI: CLIInfo{Found: false, Error: msg}, Error: msg}
	}
	if !cli.Found {
		msg := cli.Error
		if msg == "" {
			msg = cliNotFoundError
		}
		return ListModelsResult{Models: []pluginapi.EngineModel{}, CLI: cli, Error: msg}
	}

	if !forceRefresh && cli.Fingerprint != "" && d.store != nil {
		if raw, found, err := d.store.Get(ctx, ModelCacheStoreKey); err == nil && found && len(raw) > 0 {
			var cached StoredModelCatalogCache
			if json.Unmarshal(raw, &cached) == nil && cached.Fingerprint == cli.Fingerprint && len(cached.Models) > 0 {
				d.hydrateModelMeta(cached.ModelMeta, cached.Models, cached.ObservedWindows)
				models := d.applyObservedWindows(cached.Models)
				return ListModelsResult{Models: models, FromCache: true, CLI: cli}
			}
		}
	}

	d.ensureModelMetaLoaded(ctx)
	ver := derefStr(cli.Version)
	if _, err := d.host.EnsureStarted(ctx, ver); err != nil {
		return ListModelsResult{Models: []pluginapi.EngineModel{}, CLI: cli, Error: translator.FormatErrorMessage(err)}
	}
	rawItems, err := d.fetchAllModels(ctx, ver)
	if err != nil {
		return ListModelsResult{Models: []pluginapi.EngineModel{}, CLI: cli, Error: translator.FormatErrorMessage(err)}
	}

	models := d.applyObservedWindows(MapCodexModelsToEngineModels(rawItems))
	modelMeta := buildModelMetaRecord(rawItems)
	d.hydrateModelMeta(modelMeta, models, nil)
	observed := d.snapshotObservedWindows()

	if len(models) > 0 && d.store != nil {
		payload := StoredModelCatalogCache{
			Fingerprint:     cli.Fingerprint,
			Version:         cli.Version,
			CachedAtMs:      time.Now().UnixMilli(),
			Models:          models,
			ModelMeta:       modelMeta,
			ObservedWindows: observed,
		}
		if err := d.store.Set(ctx, ModelCacheStoreKey, payload); err != nil && d.logger != nil {
			d.logger.Warn("Failed to persist codex model catalog cache", "error", err.Error())
		}
	}
	return ListModelsResult{Models: models, FromCache: false, CLI: cli}
}

// ReadRateLimits 手动查询账号配额，遇可恢复 401 token_expired 自动执行一次 account/read({refreshToken:true}) 重试。
func (d *DiscoveryService) ReadRateLimits(ctx context.Context) RateLimitsResult {
	cli, err := d.ProbeCLI(ctx, false)
	if err != nil {
		return RateLimitsResult{FetchedAtMs: time.Now().UnixMilli(), Error: translator.FormatErrorMessage(err)}
	}
	if !cli.Found {
		msg := cli.Error
		if msg == "" {
			msg = cliNotFoundError
		}
		return RateLimitsResult{FetchedAtMs: time.Now().UnixMilli(), Error: msg}
	}

	ver := derefStr(cli.Version)
	if _, err := d.host.EnsureStarted(ctx, ver); err != nil {
		return d.handleRateLimitsError(ctx, err)
	}
	if cfg, ok := d.readEffectiveConfig(ctx, ver); ok && cfg.IsThirdPartyProvider() {
		fetchedAt := time.Now().UnixMilli()
		if d.store != nil {
			_ = d.store.Set(ctx, RateLimitsStoreKey, StoredRateLimitsSnapshot{FetchedAtMs: fetchedAt, IsThirdParty: true})
		}
		return RateLimitsResult{FetchedAtMs: fetchedAt, IsThirdParty: true}
	}

	raw, err := d.host.Request(ctx, protocol.MethodAccountRateLimitsRead, nil, rateLimitsTimeout, ver)
	if err != nil && isRetryableTokenExpiredError(err) {
		if _, refErr := d.host.Request(ctx, protocol.MethodAccountRead, map[string]any{"refreshToken": true}, accountRefreshTimeout, ver); refErr != nil {
			return d.handleRateLimitsError(ctx, refErr)
		}
		raw, err = d.host.Request(ctx, protocol.MethodAccountRateLimitsRead, nil, rateLimitsTimeout, ver)
	}
	if err != nil {
		if d.isAPIKeyAccount(ctx, ver) {
			fetchedAt := time.Now().UnixMilli()
			if d.store != nil {
				_ = d.store.Set(ctx, RateLimitsStoreKey, StoredRateLimitsSnapshot{FetchedAtMs: fetchedAt, IsThirdParty: true})
			}
			return RateLimitsResult{FetchedAtMs: fetchedAt, IsThirdParty: true}
		}
		return d.handleRateLimitsError(ctx, err)
	}

	var respMap map[string]any
	_ = json.Unmarshal(raw, &respMap)
	var snap *protocol.AccountRateLimitSnapshot
	if rawEntry := extractRawRateLimitEntry(respMap); rawEntry != nil {
		snap = protocol.NormalizeAccountRateLimitSnapshot(rawEntry)
	}
	if snap == nil {
		snap = d.host.GetLatestRateLimits()
	}
	fetchedAt := time.Now().UnixMilli()
	if d.store != nil {
		if err := d.store.Set(ctx, RateLimitsStoreKey, StoredRateLimitsSnapshot{Snapshot: snap, FetchedAtMs: fetchedAt}); err != nil && d.logger != nil {
			d.logger.Warn("Failed to persist codex rate limits snapshot", "error", err.Error())
		}
	}
	return RateLimitsResult{Snapshot: snap, FetchedAtMs: fetchedAt}
}

func (d *DiscoveryService) handleRateLimitsError(ctx context.Context, err error) RateLimitsResult {
	fetchedAt := time.Now().UnixMilli()
	if IsAuthError(err) {
		if d.store != nil {
			if serr := d.store.Set(ctx, RateLimitsStoreKey, StoredRateLimitsSnapshot{Snapshot: nil, FetchedAtMs: fetchedAt}); serr != nil && d.logger != nil {
				d.logger.Warn("Failed to clear stale codex rate limits cache after auth error", "error", serr.Error())
			}
		}
		return RateLimitsResult{FetchedAtMs: fetchedAt, AuthRequired: true, Error: authRequiredError}
	}
	return RateLimitsResult{FetchedAtMs: fetchedAt, Error: translator.FormatErrorMessage(err)}
}

// LoadCachedModelMeta 按模型 ID 读取缓存元数据；冷启动时单飞从持久化 store 懒水合一次。
func (d *DiscoveryService) LoadCachedModelMeta(ctx context.Context, modelID string) (CachedModelMeta, bool) {
	key := strings.TrimSpace(modelID)
	if key == "" {
		return CachedModelMeta{}, false
	}
	d.ensureModelMetaLoaded(ctx)
	return d.GetCachedModelMeta(key)
}

// GetCachedModelMeta 从内存读取已缓存的模型元数据副本。
func (d *DiscoveryService) GetCachedModelMeta(modelID string) (CachedModelMeta, bool) {
	key := strings.TrimSpace(modelID)
	if key == "" {
		return CachedModelMeta{}, false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	m, ok := d.modelMetaByID[key]
	if !ok {
		return CachedModelMeta{}, false
	}
	return m.Clone(), true
}

func (d *DiscoveryService) applyObservedWindows(models []pluginapi.EngineModel) []pluginapi.EngineModel {
	if len(models) == 0 {
		return models
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]pluginapi.EngineModel, len(models))
	copy(out, models)
	for i := range out {
		if out[i].ContextWindow <= 0 {
			if win := d.observedWindows[strings.TrimSpace(out[i].ModelID)]; win > 0 {
				out[i].ContextWindow = win
			}
		}
	}
	return out
}

func (d *DiscoveryService) snapshotObservedWindows() map[string]int {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.observedWindows) == 0 {
		return nil
	}
	out := make(map[string]int, len(d.observedWindows))
	for k, v := range d.observedWindows {
		out[k] = v
	}
	return out
}

// RecordObservedContextWindow 记录运行期实测到的模型上下文窗口并回写模型目录缓存；窗口有新增或变更时返回 true。
func (d *DiscoveryService) RecordObservedContextWindow(ctx context.Context, modelID string, windowTokens int) bool {
	id := strings.TrimSpace(modelID)
	if id == "" || windowTokens <= 0 || windowTokens > 1<<30 {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	d.ensureModelMetaLoaded(ctx)

	d.mu.Lock()
	if d.observedWindows[id] == windowTokens {
		d.mu.Unlock()
		return false
	}
	d.observedWindows[id] = windowTokens
	observedSnap := make(map[string]int, len(d.observedWindows))
	for k, v := range d.observedWindows {
		observedSnap[k] = v
	}
	d.mu.Unlock()

	if d.store == nil {
		return true
	}
	raw, found, err := d.store.Get(ctx, ModelCacheStoreKey)
	if err != nil || !found || len(raw) == 0 {
		return true
	}
	var cached StoredModelCatalogCache
	if json.Unmarshal(raw, &cached) != nil {
		return true
	}
	cached.ObservedWindows = observedSnap
	for i := range cached.Models {
		if strings.TrimSpace(cached.Models[i].ModelID) == id {
			cached.Models[i].ContextWindow = windowTokens
		}
	}
	if err := d.store.Set(ctx, ModelCacheStoreKey, cached); err != nil && d.logger != nil {
		d.logger.Warn("Failed to persist observed codex context window", "model", id, "window", windowTokens, "error", err.Error())
	}
	return true
}
