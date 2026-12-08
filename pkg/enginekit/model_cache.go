// model_cache.go 实现带 Force 穿透、真实错误冒泡与空列表防正缓存的模型与斜杠命令目录缓存器。
package enginekit

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	defaultCatalogStoreKey      = "engine_model_catalog"
	defaultCatalogSchemaVersion = 1
	defaultCatalogFetchTimeout  = 2 * time.Minute
)

// CatalogSnapshot 描述可按 CLI 指纹持久化的模型与斜杠命令目录快照。
type CatalogSnapshot struct {
	SchemaVersion int                            `json:"schemaVersion"`
	Fingerprint   string                         `json:"fingerprint"`
	Version       string                         `json:"version,omitempty"`
	Models        []pluginapi.EngineModel        `json:"models"`
	Commands      []pluginapi.EngineSlashCommand `json:"commands,omitempty"`
	FetchedAtMs   int64                          `json:"fetchedAtMs"`
}

// Clone 返回快照的深拷贝，避免并发读写引发切片或嵌套选项数据竞争。
func (s CatalogSnapshot) Clone() CatalogSnapshot {
	out := s
	out.Models = nil
	if len(s.Models) > 0 {
		out.Models = make([]pluginapi.EngineModel, len(s.Models))
		for i, m := range s.Models {
			if len(m.ThinkingOptions) > 0 {
				m.ThinkingOptions = append([]pluginapi.EngineThinkingOption(nil), m.ThinkingOptions...)
			}
			out.Models[i] = m
		}
	}
	out.Commands = nil
	if len(s.Commands) > 0 {
		out.Commands = append([]pluginapi.EngineSlashCommand(nil), s.Commands...)
	}
	return out
}

// CatalogResult 封装目录查询输出及是否命中缓存标记。
type CatalogResult struct {
	Snapshot  CatalogSnapshot
	FromCache bool
}

// ModelCatalogCacheOptions 配置模型目录缓存器的持久化存储、TTL、单飞超时上限与时钟源。
type ModelCatalogCacheOptions struct {
	Store         KVStore
	StoreKey      string
	SchemaVersion int
	TTL           time.Duration
	FetchTimeout  time.Duration
	Now           func() time.Time
}

type catalogFlight struct {
	done        chan struct{}
	res         CatalogResult
	err         error
	mu          sync.Mutex
	waiters     int
	cancelled   bool
	fetchCtx    context.Context
	fetchCancel context.CancelFunc
}

// ModelCatalogCache 提供内存 + 持久化 KV 两级模型目录缓存：
// 1. force=true 强制穿透并触发真实拉取，绝不回退陈旧缓存；
// 2. 拉取失败时原样冒泡真实错误，绝不吞错也不写入负/正缓存；
// 3. 拉取结果模型列表为空时绝不写入正缓存，避免瞬时异常锁死空列表。
type ModelCatalogCache struct {
	store         KVStore
	storeKey      string
	schemaVersion int
	ttl           time.Duration
	fetchTimeout  time.Duration
	now           func() time.Time

	mu       sync.Mutex
	cached   *CatalogSnapshot
	gen      uint64
	inflight map[string]*catalogFlight
}

// NewModelCatalogCache 创建模型目录缓存器。
func NewModelCatalogCache(opts ModelCatalogCacheOptions) *ModelCatalogCache {
	key := strings.TrimSpace(opts.StoreKey)
	if key == "" {
		key = defaultCatalogStoreKey
	}
	ver := opts.SchemaVersion
	if ver <= 0 {
		ver = defaultCatalogSchemaVersion
	}
	fetchTimeout := opts.FetchTimeout
	if fetchTimeout <= 0 {
		fetchTimeout = defaultCatalogFetchTimeout
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &ModelCatalogCache{
		store:         opts.Store,
		storeKey:      key,
		schemaVersion: ver,
		ttl:           opts.TTL,
		fetchTimeout:  fetchTimeout,
		now:           nowFn,
		inflight:      make(map[string]*catalogFlight),
	}
}

// GetOrFetch 获取模型与命令目录：
// - force=false 时按指纹与 TTL 优先命中内存或持久化缓存，同指纹并发未命中时单飞合并；
// - force=true 时强制绕过缓存并发起新鲜拉取，且以代际号保护缓存不被旧在途请求覆盖。
func (c *ModelCatalogCache) GetOrFetch(
	ctx context.Context,
	fingerprint string,
	force bool,
	fetch func(context.Context) (CatalogSnapshot, error),
) (CatalogResult, error) {
	if fetch == nil {
		return CatalogResult{}, errors.New("enginekit.ModelCatalogCache: fetch callback is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return CatalogResult{}, err
	}
	fp := strings.TrimSpace(fingerprint)

	if !force {
		if hit, ok := c.loadValidCache(ctx, fp); ok {
			return CatalogResult{Snapshot: hit, FromCache: true}, nil
		}
		return c.fetchCoalesced(ctx, fp, fetch)
	}
	return c.fetchFresh(ctx, fp, fetch)
}

// Peek 返回当前内存缓存快照副本（不触发 IO 或拉取）。
func (c *ModelCatalogCache) Peek() (CatalogSnapshot, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cached == nil || len(c.cached.Models) == 0 {
		return CatalogSnapshot{}, false
	}
	return c.cached.Clone(), true
}

// EvictMemory 仅清理内存缓存并递增代际号，不删除持久化 KVStore 中的数据（供 state.sync 通知响应使用）。
func (c *ModelCatalogCache) EvictMemory() {
	c.mu.Lock()
	c.gen++
	c.cached = nil
	c.mu.Unlock()
}

// Invalidate 立即失效内存缓存（并尽力删除持久化缓存键），迫使下次查询重新拉取。
func (c *ModelCatalogCache) Invalidate(ctx context.Context) error {
	c.EvictMemory()
	if c.store == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return c.store.Delete(ctx, c.storeKey)
}

// UpdateObservedContextWindow 将运行期观测到的模型上下文窗口回写到内存及持久化缓存。
func (c *ModelCatalogCache) UpdateObservedContextWindow(ctx context.Context, modelID string, windowTokens int) bool {
	id := strings.TrimSpace(modelID)
	if id == "" || windowTokens <= 0 || windowTokens > 1<<30 {
		return false
	}
	c.mu.Lock()
	if c.cached == nil || len(c.cached.Models) == 0 {
		c.mu.Unlock()
		return false
	}
	changed := false
	for i := range c.cached.Models {
		if strings.TrimSpace(c.cached.Models[i].ModelID) == id && c.cached.Models[i].ContextWindow != windowTokens {
			c.cached.Models[i].ContextWindow = windowTokens
			changed = true
		}
	}
	if !changed {
		c.mu.Unlock()
		return false
	}
	snap := c.cached.Clone()
	c.mu.Unlock()

	if c.store != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		// 运行期窗口回写属优化性持久化，失败不影响内存已更新快照。
		_ = c.store.Set(ctx, c.storeKey, snap)
	}
	return true
}

func (c *ModelCatalogCache) loadValidCache(ctx context.Context, fp string) (CatalogSnapshot, bool) {
	now := c.now()
	c.mu.Lock()
	if c.cached != nil && c.isSnapshotValid(*c.cached, fp, now) {
		snap := c.cached.Clone()
		c.mu.Unlock()
		return snap, true
	}
	gen := c.gen
	c.mu.Unlock()

	if c.store == nil {
		return CatalogSnapshot{}, false
	}
	raw, found, err := c.store.Get(ctx, c.storeKey)
	if err != nil || !found || len(raw) == 0 {
		return CatalogSnapshot{}, false
	}
	var stored CatalogSnapshot
	if json.Unmarshal(raw, &stored) != nil || !c.isSnapshotValid(stored, fp, now) {
		return CatalogSnapshot{}, false
	}
	clean := stored.Clone()
	c.mu.Lock()
	if c.gen == gen {
		cp := clean.Clone()
		c.cached = &cp
	}
	c.mu.Unlock()
	return clean, true
}

func (c *ModelCatalogCache) isSnapshotValid(snap CatalogSnapshot, fp string, now time.Time) bool {
	if snap.SchemaVersion != c.schemaVersion || len(snap.Models) == 0 {
		return false
	}
	if (fp != "" && snap.Fingerprint != fp) || (fp == "" && c.ttl <= 0) {
		return false
	}
	if c.ttl > 0 && (snap.FetchedAtMs <= 0 || now.Sub(time.UnixMilli(snap.FetchedAtMs)) >= c.ttl) {
		return false
	}
	return true
}

func (c *ModelCatalogCache) fetchCoalesced(
	ctx context.Context,
	fp string,
	fetch func(context.Context) (CatalogSnapshot, error),
) (CatalogResult, error) {
	c.mu.Lock()
	if f, ok := c.inflight[fp]; ok {
		f.mu.Lock()
		canJoin := !f.cancelled
		if canJoin {
			f.waiters++
		}
		f.mu.Unlock()
		if canJoin {
			c.mu.Unlock()
			return c.waitCatalogFlight(ctx, fp, f)
		}
	}
	fetchCtx, fetchCancel := context.WithTimeout(context.Background(), c.fetchTimeout)
	f := &catalogFlight{
		done:        make(chan struct{}),
		waiters:     1,
		fetchCtx:    fetchCtx,
		fetchCancel: fetchCancel,
	}
	gen := c.gen
	c.inflight[fp] = f
	c.mu.Unlock()

	go func() {
		// 共享单飞上下文与单个调用方解耦：仅当全部等待方离开或达到独立超时上限时才取消。
		defer f.fetchCancel()
		res, err := c.executeFetchAndStore(f.fetchCtx, fp, gen, fetch)
		c.mu.Lock()
		if c.inflight[fp] == f {
			delete(c.inflight, fp)
		}
		c.mu.Unlock()
		f.res = res
		f.err = err
		close(f.done)
	}()

	return c.waitCatalogFlight(ctx, fp, f)
}

func (c *ModelCatalogCache) fetchFresh(
	ctx context.Context,
	fp string,
	fetch func(context.Context) (CatalogSnapshot, error),
) (CatalogResult, error) {
	c.mu.Lock()
	c.gen++
	gen := c.gen
	c.mu.Unlock()
	return c.executeFetchAndStore(ctx, fp, gen, fetch)
}

func (c *ModelCatalogCache) executeFetchAndStore(
	ctx context.Context,
	fp string,
	gen uint64,
	fetch func(context.Context) (CatalogSnapshot, error),
) (CatalogResult, error) {
	snap, err := fetch(ctx)
	if err != nil {
		// 严禁吞错，严禁写入缓存。
		return CatalogResult{}, err
	}
	clean := snap.Clone()
	clean.SchemaVersion = c.schemaVersion
	if clean.Fingerprint == "" {
		clean.Fingerprint = fp
	}
	if clean.FetchedAtMs <= 0 {
		clean.FetchedAtMs = c.now().UnixMilli()
	}
	// 空模型列表绝不写入正缓存，避免瞬时异常或未登录状态锁死空目录。
	if len(clean.Models) == 0 {
		return CatalogResult{Snapshot: clean, FromCache: false}, nil
	}

	shouldPersist := false
	c.mu.Lock()
	if c.gen == gen {
		cp := clean.Clone()
		c.cached = &cp
		shouldPersist = true
	}
	c.mu.Unlock()

	if shouldPersist && c.store != nil {
		// 缓存落盘失败不阻断本次已成功拉取的模型目录返回。
		_ = c.store.Set(ctx, c.storeKey, clean)
	}
	return CatalogResult{Snapshot: clean, FromCache: false}, nil
}

func (c *ModelCatalogCache) waitCatalogFlight(ctx context.Context, fp string, f *catalogFlight) (CatalogResult, error) {
	select {
	case <-f.done:
		if f.err != nil {
			return CatalogResult{}, f.err
		}
		return CatalogResult{Snapshot: f.res.Snapshot.Clone(), FromCache: f.res.FromCache}, nil
	case <-ctx.Done():
		c.releaseCatalogWaiter(fp, f)
		return CatalogResult{}, ctx.Err()
	}
}

func (c *ModelCatalogCache) releaseCatalogWaiter(fp string, f *catalogFlight) {
	var cancelFetch context.CancelFunc
	c.mu.Lock()
	f.mu.Lock()
	f.waiters--
	if f.waiters <= 0 && !f.cancelled {
		f.cancelled = true
		cancelFetch = f.fetchCancel
	}
	cancelled := f.cancelled
	f.mu.Unlock()
	if cancelled && c.inflight[fp] == f {
		delete(c.inflight, fp)
	}
	c.mu.Unlock()
	if cancelFetch != nil {
		cancelFetch()
	}
}
