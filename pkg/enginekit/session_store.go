// session_store.go 实现类型安全的会话绑定存储（session_store 读写、删除与宿主 state.sync 清理响应）。
package enginekit

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"sort"
	"strings"
	"sync"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

// KVStore 抽象插件级持久化 KV 存储客户端（由 *pluginsdk.KVClient 直接满足）。
type KVStore interface {
	Get(ctx context.Context, key string) (json.RawMessage, bool, error)
	Set(ctx context.Context, key string, value any) error
	Delete(ctx context.Context, key string) error
}

// SessionKV 抽象会话级 KV 存储客户端（由 *pluginsdk.SessionKVClient 直接满足）。
type SessionKV interface {
	Get(ctx context.Context, key string) (json.RawMessage, bool, error)
	Set(ctx context.Context, key string, value any) error
	Delete(ctx context.Context, key string) error
}

// SessionBindingStore 管理单个绑定键在 session_store 中的读写、删除与内存镜像，
// 并自动响应宿主下发的 state.sync(scope="sessionStore") 清理或更新通知。
type SessionBindingStore[T any] struct {
	key           string
	onInvalidated func(sessionID string)
	onEvicted     func(sessionID string, prev T, hadPrev bool)

	mu    sync.RWMutex
	cache map[string]T
}

// NewSessionBindingStore 创建绑定到指定 session_store 键名的会话状态存储器。
// onInvalidated 可选，当会话绑定被 Delete 或宿主 state.sync 清理时调用（全量清理时传入 ""）。
func NewSessionBindingStore[T any](key string, onInvalidated func(sessionID string)) *SessionBindingStore[T] {
	return &SessionBindingStore[T]{
		key:           strings.TrimSpace(key),
		onInvalidated: onInvalidated,
		cache:         make(map[string]T),
	}
}

// SetOnEvicted 注册在缓存驱逐前取出旧记录并回调的处理器（供删会话时拿到旧 NativeSessionID 异步执行 session/close）。
// 单会话清理触发 fn(sid, prev, hadPrev)；全量清理按 key 排序逐条触发 fn(k, prev, true)。
func (s *SessionBindingStore[T]) SetOnEvicted(fn func(sessionID string, prev T, hadPrev bool)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.onEvicted = fn
	s.mu.Unlock()
}

// WithOnEvicted 以链式风格注册带旧记录参数的驱逐回调并返回当前存储器。
func (s *SessionBindingStore[T]) WithOnEvicted(fn func(sessionID string, prev T, hadPrev bool)) *SessionBindingStore[T] {
	s.SetOnEvicted(fn)
	return s
}

// Key 返回该存储器对应的 session_store 键名。
func (s *SessionBindingStore[T]) Key() string { return s.key }

// Load 从会话 KV 存储加载绑定记录并刷新内存镜像；若远端记录已不存在则同步驱逐旧镜像。
func (s *SessionBindingStore[T]) Load(ctx context.Context, sessionID string, kv SessionKV) (T, bool, error) {
	var zero T
	sid := strings.TrimSpace(sessionID)
	if s.key == "" {
		return zero, false, errors.New("enginekit.SessionBindingStore: empty key")
	}
	if kv == nil {
		if sid == "" {
			return zero, false, nil
		}
		v, ok := s.Cached(sid)
		return v, ok, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	raw, found, err := kv.Get(ctx, s.key)
	if err != nil {
		return zero, false, err
	}
	if !found || len(raw) == 0 {
		if sid != "" {
			s.mu.Lock()
			delete(s.cache, sid)
			s.mu.Unlock()
		}
		return zero, false, nil
	}
	var val T
	if err := json.Unmarshal(raw, &val); err != nil {
		return zero, false, err
	}
	if sid != "" {
		s.mu.Lock()
		s.cache[sid] = val
		s.mu.Unlock()
	}
	return val, true, nil
}

// Save 将会话绑定记录持久化至 session_store 并在成功后更新内存镜像。
func (s *SessionBindingStore[T]) Save(ctx context.Context, sessionID string, kv SessionKV, val T) error {
	if s.key == "" {
		return errors.New("enginekit.SessionBindingStore: empty key")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if kv != nil {
		if err := kv.Set(ctx, s.key, val); err != nil {
			return err
		}
	}
	if sid := strings.TrimSpace(sessionID); sid != "" {
		s.mu.Lock()
		s.cache[sid] = val
		s.mu.Unlock()
	}
	return nil
}

// Delete 从 session_store 删除指定会话的绑定记录、清理内存镜像并通知失活回调。
func (s *SessionBindingStore[T]) Delete(ctx context.Context, sessionID string, kv SessionKV) error {
	if s.key == "" {
		return errors.New("enginekit.SessionBindingStore: empty key")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if kv != nil {
		if err := kv.Delete(ctx, s.key); err != nil {
			return err
		}
	}
	sid := strings.TrimSpace(sessionID)
	s.evictAndNotify(sid)
	return nil
}

// Cached 返回指定会话当前内存镜像中的绑定副本。
func (s *SessionBindingStore[T]) Cached(sessionID string) (T, bool) {
	var zero T
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return zero, false
	}
	s.mu.RLock()
	val, ok := s.cache[sid]
	s.mu.RUnlock()
	return val, ok
}

// Evict 仅驱逐内存镜像并触发失活回调（sessionID 为空时驱逐全部会话）。
func (s *SessionBindingStore[T]) Evict(sessionID string) {
	s.evictAndNotify(strings.TrimSpace(sessionID))
}

type stateSyncSessionData struct {
	Key       string          `json:"key"`
	SessionID string          `json:"sessionId"`
	Found     *bool           `json:"found"`
	Value     json.RawMessage `json:"value"`
	Truncated bool            `json:"truncated"`
}

// HandleStateSync 处理宿主推送的 state.sync 通知；当 scope="sessionStore" 且命中整会话清理或本键变更时，
// 同步清理或刷新内存镜像，返回是否消费了该通知及被清理的 sessionID（全量清理时为空串）。
func (s *SessionBindingStore[T]) HandleStateSync(body pluginapi.StateSyncBody) (handled bool, clearedSessionID string) {
	if body.Scope != "sessionStore" {
		return false, ""
	}
	var data stateSyncSessionData
	if len(body.Data) > 0 {
		_ = json.Unmarshal(body.Data, &data)
	}
	sid := strings.TrimSpace(body.SessionID)
	if sid == "" {
		sid = strings.TrimSpace(data.SessionID)
	}
	key := strings.TrimSpace(data.Key)

	// 宿主调用 ClearSessionStore / ClearPluginSessionStoreForPlugin 时下发 key == "" 表示整会话清空。
	if key == "" {
		s.evictAndNotify(sid)
		return true, sid
	}
	if key != s.key {
		return false, ""
	}
	if data.Found != nil && *data.Found && !data.Truncated && len(data.Value) > 0 && sid != "" {
		var val T
		if json.Unmarshal(data.Value, &val) == nil {
			s.mu.Lock()
			s.cache[sid] = val
			s.mu.Unlock()
			return true, ""
		}
	}
	// found=false、truncated 或解码失败均按失效驱逐，迫使下回合重新从宿主读取权威状态。
	s.evictAndNotify(sid)
	return true, sid
}

func (s *SessionBindingStore[T]) evictAndNotify(sid string) {
	var (
		prev      T
		hadPrev   bool
		allPrev   map[string]T
		evictFn   func(sessionID string, prev T, hadPrev bool)
		invalidFn func(sessionID string)
	)
	s.mu.Lock()
	if sid == "" {
		if len(s.cache) > 0 && s.onEvicted != nil {
			allPrev = maps.Clone(s.cache)
		}
		clear(s.cache)
	} else {
		prev, hadPrev = s.cache[sid]
		delete(s.cache, sid)
	}
	evictFn = s.onEvicted
	invalidFn = s.onInvalidated
	s.mu.Unlock()

	if evictFn != nil {
		if sid == "" {
			if len(allPrev) > 0 {
				keys := make([]string, 0, len(allPrev))
				for k := range allPrev {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					evictFn(k, allPrev[k], true)
				}
			}
		} else {
			evictFn(sid, prev, hadPrev)
		}
	}
	if invalidFn != nil {
		invalidFn(sid)
	}
}
