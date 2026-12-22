// discovery.go 实现 Codex CLI 探测、基于 enginekit.ModelCatalogCache 的 Force 穿透模型目录缓存与手动账号配额查询。
package engine

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/translator"
	"github.com/wJiaaa/plume/pkg/pluginapi"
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

// KVStore 直接复用 enginekit.KVStore 抽象插件级或会话级 KV 存储客户端。
type KVStore = enginekit.KVStore

// DiscoveryHost 抽象发现服务依赖的宿主池能力。
type DiscoveryHost interface {
	EnsureStarted(ctx context.Context, codexVersion string) (protocol.InitializeResponse, error)
	Request(ctx context.Context, method string, params any, timeout time.Duration, codexVersion string) (json.RawMessage, error)
	GetLatestRateLimits() *protocol.AccountRateLimitSnapshot
}

// DiscoveryOptions 配置 DiscoveryService 所需依赖。
type DiscoveryOptions struct {
	ResolveBinary func(ctx context.Context, spec enginekit.ResolveBinarySpec) (enginekit.ResolveResult, error)
	SpawnProcess  func(ctx context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error)
	Host          DiscoveryHost
	Store         KVStore
	GetSettings   func(ctx context.Context) (protocol.PluginSettings, error)
	Logger        protocol.Logger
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

// DiscoveryService 负责 CLI 探测、基于 enginekit.ModelCatalogCache 的模型目录缓存与手动账号配额查询。
type DiscoveryService struct {
	resolveBinary func(ctx context.Context, spec enginekit.ResolveBinarySpec) (enginekit.ResolveResult, error)
	spawnProcess  func(ctx context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error)
	host          DiscoveryHost
	store         KVStore
	catalogCache  *enginekit.ModelCatalogCache
	getSettings   func(ctx context.Context) (protocol.PluginSettings, error)
	logger        protocol.Logger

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
	resolveFn := opts.ResolveBinary
	if resolveFn == nil {
		resolveFn = enginekit.ResolveBinary
	}
	spawnFn := opts.SpawnProcess
	if spawnFn == nil {
		spawnFn = enginekit.SpawnDirectProcess
	}
	return &DiscoveryService{
		resolveBinary: resolveFn,
		spawnProcess:  spawnFn,
		host:          opts.Host,
		store:         opts.Store,
		catalogCache: enginekit.NewModelCatalogCache(enginekit.ModelCatalogCacheOptions{
			Store:    opts.Store,
			StoreKey: ModelCacheStoreKey,
		}),
		getSettings:     opts.GetSettings,
		logger:          opts.Logger,
		versionByFP:     make(map[string]string),
		modelMetaByID:   make(map[string]CachedModelMeta),
		observedWindows: make(map[string]int),
	}
}

// PeekCachedCatalog 返回模型目录缓存器当前内存快照（不触发 IO 或探测）。
func (d *DiscoveryService) PeekCachedCatalog() (enginekit.CatalogSnapshot, bool) {
	if d.catalogCache == nil {
		return enginekit.CatalogSnapshot{}, false
	}
	return d.catalogCache.Peek()
}

// EvictModelCacheMemory 仅失效内存中的模型与元数据缓存，绝不删除持久化 KVStore（供 state.sync 回推响应使用）。
func (d *DiscoveryService) EvictModelCacheMemory() {
	if d.catalogCache != nil {
		d.catalogCache.EvictMemory()
	}
	d.mu.Lock()
	d.metaHydrated = false
	d.mu.Unlock()
}

// InvalidateModelCache 立即失效内存与持久化模型目录缓存，迫使下次查询重新拉取。
func (d *DiscoveryService) InvalidateModelCache(ctx context.Context) {
	if d.catalogCache != nil {
		_ = d.catalogCache.Invalidate(ctx)
	}
	d.mu.Lock()
	d.metaHydrated = false
	d.mu.Unlock()
}

// ProbeCLI 探测本机 codex 二进制位置、指纹与版本；非强制模式复用同指纹版本缓存。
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
	res, err := d.resolveBinary(ctx, enginekit.ResolveBinarySpec{
		Binary:       "codex",
		OverridePath: overridePath,
		SearchHints:  protocol.CodexBinarySearchHints(),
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

	ver := d.readCLIVersion(ctx, res.Path, overridePath)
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

// ListModels 获取 Codex 可用模型目录：
// - forceRefresh=true 时穿透版本与模型缓存并刷新命令缓存；
// - CLI 未找到、启动失败或 model/list 报错时原样返回真实错误（绝不吞错返回空列表，绝不写正缓存）；
// - 空模型列表由 enginekit.ModelCatalogCache 保证不写正缓存。
func (d *DiscoveryService) ListModels(ctx context.Context, forceRefresh bool) (ListModelsResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if forceRefresh {
		d.InvalidateCommandsCache()
	}
	cli, err := d.ProbeCLI(ctx, forceRefresh)
	if err != nil {
		msg := translator.FormatErrorMessage(err)
		return ListModelsResult{CLI: CLIInfo{Found: false, Error: msg}, Error: msg}, err
	}
	if !cli.Found {
		msg := cli.Error
		if msg == "" {
			msg = cliNotFoundError
		}
		missingErr := pluginapi.NewError(pluginapi.CodeDependencyMissing, msg)
		return ListModelsResult{CLI: cli, Error: msg}, missingErr
	}

	d.ensureModelMetaLoaded(ctx)
	ver := derefStr(cli.Version)
	catRes, err := d.catalogCache.GetOrFetch(ctx, cli.Fingerprint, forceRefresh, func(fctx context.Context) (enginekit.CatalogSnapshot, error) {
		if _, serr := d.host.EnsureStarted(fctx, ver); serr != nil {
			return enginekit.CatalogSnapshot{}, serr
		}
		rawItems, ferr := d.fetchAllModels(fctx, ver)
		if ferr != nil {
			return enginekit.CatalogSnapshot{}, ferr
		}
		models := d.applyObservedWindows(MapCodexModelsToEngineModels(rawItems))
		if len(models) > 0 {
			modelMeta := buildModelMetaRecord(rawItems)
			d.hydrateModelMeta(modelMeta, models, nil)
			d.persistModelMeta(fctx, cli, modelMeta)
		}
		return enginekit.CatalogSnapshot{
			Fingerprint: cli.Fingerprint,
			Version:     ver,
			Models:      models,
			FetchedAtMs: time.Now().UnixMilli(),
		}, nil
	})
	if err != nil {
		msg := translator.FormatErrorMessage(err)
		return ListModelsResult{CLI: cli, Error: msg}, err
	}

	models := d.applyObservedWindows(catRes.Snapshot.Models)
	if models == nil {
		models = []pluginapi.EngineModel{}
	}
	return ListModelsResult{Models: models, FromCache: catRes.FromCache, CLI: cli}, nil
}

// ReadRateLimits 手动查询账号配额，遇可恢复 401 token_expired 自动执行一次 account/read({refreshToken:true}) 重试。
// 优先直查 account/rateLimits/read，仅在接口失败或返回空配额窗口时再降级检查第三方 provider / apiKey 账号，
// 避免自定义 model_provider（如代理官方 ChatGPT 账号）被前置短路误隐藏配额。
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

	raw, err := d.host.Request(ctx, protocol.MethodAccountRateLimitsRead, nil, rateLimitsTimeout, ver)
	if err != nil && isRetryableTokenExpiredError(err) {
		if _, refErr := d.host.Request(ctx, protocol.MethodAccountRead, map[string]any{"refreshToken": true}, accountRefreshTimeout, ver); refErr != nil {
			err = refErr
		} else {
			raw, err = d.host.Request(ctx, protocol.MethodAccountRateLimitsRead, nil, rateLimitsTimeout, ver)
		}
	}
	if err != nil {
		if d.shouldTreatAsThirdPartyQuota(ctx, ver) {
			return d.persistThirdPartyRateLimits(ctx)
		}
		return d.handleRateLimitsError(ctx, err)
	}

	var respMap map[string]any
	_ = json.Unmarshal(raw, &respMap)
	var snap *protocol.AccountRateLimitSnapshot
	if rawEntry := extractRawRateLimitEntry(respMap); rawEntry != nil {
		snap = protocol.NormalizeAccountRateLimitSnapshot(rawEntry)
	}
	if !snap.HasValidWindow() {
		if d.shouldTreatAsThirdPartyQuota(ctx, ver) {
			return d.persistThirdPartyRateLimits(ctx)
		}
		if snap == nil {
			snap = d.host.GetLatestRateLimits()
		}
	}
	fetchedAt := time.Now().UnixMilli()
	if d.store != nil && snap.HasValidWindow() {
		if err := d.store.Set(ctx, RateLimitsStoreKey, StoredRateLimitsSnapshot{Snapshot: snap, FetchedAtMs: fetchedAt}); err != nil && d.logger != nil {
			d.logger.Warn("Failed to persist codex rate limits snapshot", "error", err.Error())
		}
	}
	return RateLimitsResult{Snapshot: snap, FetchedAtMs: fetchedAt}
}

func (d *DiscoveryService) shouldTreatAsThirdPartyQuota(ctx context.Context, codexVersion string) bool {
	accountType := d.readAccountType(ctx, codexVersion)
	if strings.EqualFold(accountType, "apiKey") {
		return true
	}
	// 因为自定义 model_provider 若使用 ChatGPT 账号登录，遇到临时网络/5xx 报错应保留配额并提示重试而非误判隐藏，
	// 所以仅在非 chatgpt 账号时才按第三方 model_provider 降级。
	if strings.EqualFold(accountType, "chatgpt") {
		return false
	}
	cfg, ok := d.readEffectiveConfig(ctx, codexVersion)
	return ok && cfg.IsThirdPartyProvider()
}

func (d *DiscoveryService) persistThirdPartyRateLimits(ctx context.Context) RateLimitsResult {
	fetchedAt := time.Now().UnixMilli()
	if d.store != nil {
		if err := d.store.Set(ctx, RateLimitsStoreKey, StoredRateLimitsSnapshot{FetchedAtMs: fetchedAt, IsThirdParty: true}); err != nil && d.logger != nil {
			d.logger.Warn("Failed to persist third-party codex rate limits marker", "error", err.Error())
		}
	}
	return RateLimitsResult{FetchedAtMs: fetchedAt, IsThirdParty: true}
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

// RecordObservedContextWindow 记录运行期实测到的模型上下文窗口并同步回写 enginekit.ModelCatalogCache 与元信息存储。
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
	metaSnap := make(map[string]CachedModelMeta, len(d.modelMetaByID))
	for k, v := range d.modelMetaByID {
		metaSnap[k] = v.Clone()
	}
	d.mu.Unlock()

	if d.catalogCache != nil {
		d.catalogCache.UpdateObservedContextWindow(ctx, id, windowTokens)
	}
	d.persistModelMeta(ctx, CLIInfo{}, metaSnap)
	return true
}
