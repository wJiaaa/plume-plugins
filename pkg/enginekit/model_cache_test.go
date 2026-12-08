// model_cache_test.go 覆盖 ModelCatalogCache 的 Force 穿透、真实错误冒泡、空列表不缓存与并发代际保护。
package enginekit

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func TestModelCatalogCacheForceBypassNoErrorOrEmptyCaching(t *testing.T) {
	kv := newMemKV()
	cache := NewModelCatalogCache(ModelCatalogCacheOptions{
		Store: kv,
		TTL:   5 * time.Minute,
	})

	// 1. 拉取报错必须原样冒泡，绝不写入缓存。
	sentinel := errors.New("upstream auth failed: 401")
	var calls atomic.Int32
	_, err := cache.GetOrFetch(context.Background(), "fp-1", false, func(context.Context) (CatalogSnapshot, error) {
		calls.Add(1)
		return CatalogSnapshot{}, sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected verbatim error %v, got %v", sentinel, err)
	}
	if _, ok := cache.Peek(); ok {
		t.Fatalf("error result must never populate cache")
	}

	// 2. 空模型列表绝不写入正缓存，后续 force=false 仍必须重试拉取。
	res, err := cache.GetOrFetch(context.Background(), "fp-1", false, func(context.Context) (CatalogSnapshot, error) {
		calls.Add(1)
		return CatalogSnapshot{Version: "1.0", Models: nil}, nil
	})
	if err != nil {
		t.Fatalf("unexpected error on empty list: %v", err)
	}
	if res.FromCache || len(res.Snapshot.Models) != 0 {
		t.Fatalf("unexpected empty result: %+v", res)
	}
	if _, ok := cache.Peek(); ok {
		t.Fatalf("empty model list must NEVER write positive cache")
	}

	// 3. 首次非空列表写入缓存，后续 force=false 命中缓存。
	res, err = cache.GetOrFetch(context.Background(), "fp-1", false, func(context.Context) (CatalogSnapshot, error) {
		calls.Add(1)
		return CatalogSnapshot{
			Version: "1.0",
			Models:  []pluginapi.EngineModel{{ModelID: "m1", Name: "Model 1", ContextWindow: 128000}},
		}, nil
	})
	if err != nil || res.FromCache || len(res.Snapshot.Models) != 1 {
		t.Fatalf("expected fresh fetch of 1 model, got res=%+v err=%v", res, err)
	}
	res2, err := cache.GetOrFetch(context.Background(), "fp-1", false, func(context.Context) (CatalogSnapshot, error) {
		t.Fatalf("fetch should not be called on warm cache hit")
		return CatalogSnapshot{}, nil
	})
	if err != nil || !res2.FromCache || res2.Snapshot.Models[0].ModelID != "m1" {
		t.Fatalf("expected warm cache hit, got res=%+v err=%v", res2, err)
	}

	// 4. force=true 强制穿透并更新缓存；若 force=true 报错则冒泡且不覆盖原缓存。
	res3, err := cache.GetOrFetch(context.Background(), "fp-1", true, func(context.Context) (CatalogSnapshot, error) {
		calls.Add(1)
		return CatalogSnapshot{
			Version: "1.1",
			Models:  []pluginapi.EngineModel{{ModelID: "m2", Name: "Model 2", ContextWindow: 200000}},
		}, nil
	})
	if err != nil || res3.FromCache || res3.Snapshot.Models[0].ModelID != "m2" {
		t.Fatalf("expected force bypass fetch of m2, got res=%+v err=%v", res3, err)
	}

	// 5. 新实例冷启动可从持久化 KVStore 恢复非空快照。
	coldCache := NewModelCatalogCache(ModelCatalogCacheOptions{Store: kv, TTL: 5 * time.Minute})
	res4, err := coldCache.GetOrFetch(context.Background(), "fp-1", false, func(context.Context) (CatalogSnapshot, error) {
		t.Fatalf("should load from persisted KVStore")
		return CatalogSnapshot{}, nil
	})
	if err != nil || !res4.FromCache || res4.Snapshot.Models[0].ModelID != "m2" {
		t.Fatalf("expected persisted cache hit, got res=%+v err=%v", res4, err)
	}
	if !coldCache.UpdateObservedContextWindow(context.Background(), "m2", 500000) {
		t.Fatalf("expected context window update to succeed")
	}
	snap, ok := coldCache.Peek()
	if !ok || snap.Models[0].ContextWindow != 500000 {
		t.Fatalf("expected updated context window 500000, got %+v", snap)
	}
	if err := coldCache.Invalidate(context.Background()); err != nil {
		t.Fatalf("Invalidate failed: %v", err)
	}
	if _, ok := coldCache.Peek(); ok {
		t.Fatalf("expected cache empty after Invalidate")
	}
}

func TestModelCatalogCacheConcurrentSingleflightAndForceGeneration(t *testing.T) {
	cache := NewModelCatalogCache(ModelCatalogCacheOptions{})
	var normalFetches atomic.Int32
	gate := make(chan struct{})
	started := make(chan struct{})

	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := cache.GetOrFetch(context.Background(), "fp-race", false, func(context.Context) (CatalogSnapshot, error) {
				if normalFetches.Add(1) == 1 {
					close(started)
				}
				<-gate
				return CatalogSnapshot{
					Models: []pluginapi.EngineModel{{ModelID: "stale-model", Name: "Stale"}},
				}, nil
			})
			if err != nil {
				t.Errorf("concurrent normal fetch failed: %v", err)
			}
		}()
	}

	<-started
	// 在普通单飞尚未完成时发起 force=true，更新代际号并写入更新快照。
	fresh, err := cache.GetOrFetch(context.Background(), "fp-race", true, func(context.Context) (CatalogSnapshot, error) {
		return CatalogSnapshot{
			Models: []pluginapi.EngineModel{{ModelID: "fresh-model", Name: "Fresh"}},
		}, nil
	})
	if err != nil || fresh.Snapshot.Models[0].ModelID != "fresh-model" {
		t.Fatalf("force refresh failed: %+v err=%v", fresh, err)
	}
	close(gate)
	wg.Wait()

	if normalFetches.Load() != 1 {
		t.Fatalf("expected coalesced singleflight fetch count 1, got %d", normalFetches.Load())
	}
	// 旧单飞不得覆盖新代际的 fresh-model 缓存。
	snap, ok := cache.Peek()
	if !ok || snap.Models[0].ModelID != "fresh-model" {
		t.Fatalf("stale singleflight overwrote newer force generation: %+v", snap)
	}
}
