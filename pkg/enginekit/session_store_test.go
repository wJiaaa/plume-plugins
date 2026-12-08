// session_store_test.go 覆盖 SessionBindingStore 读写、删除、state.sync 清理/更新与并发竞态安全。
package enginekit

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

type memKV struct {
	mu   sync.Mutex
	data map[string]json.RawMessage
}

func newMemKV() *memKV {
	return &memKV{data: make(map[string]json.RawMessage)}
}

func (m *memKV) Get(_ context.Context, key string) (json.RawMessage, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.data[key]
	if !ok {
		return nil, false, nil
	}
	return append(json.RawMessage(nil), v...), true, nil
}

func (m *memKV) Set(_ context.Context, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.data[key] = raw
	m.mu.Unlock()
	return nil
}

func (m *memKV) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	delete(m.data, key)
	m.mu.Unlock()
	return nil
}

type sampleBinding struct {
	NativeID string `json:"nativeId"`
	Model    string `json:"model"`
}

func TestSessionBindingStoreStateSyncCleanupAndUpdate(t *testing.T) {
	var invMu sync.Mutex
	var invalidated []string
	store := NewSessionBindingStore[sampleBinding]("binding", func(sid string) {
		invMu.Lock()
		invalidated = append(invalidated, sid)
		invMu.Unlock()
	})
	kv := newMemKV()

	if err := store.Save(context.Background(), "s1", kv, sampleBinding{NativeID: "n1", Model: "m1"}); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	got, ok, err := store.Load(context.Background(), "s1", kv)
	if err != nil || !ok || got.NativeID != "n1" {
		t.Fatalf("Load got (%+v, %v, %v)", got, ok, err)
	}

	// 单键 found=true 更新镜像。
	handled, cleared := store.HandleStateSync(pluginapi.StateSyncBody{
		Scope:     "sessionStore",
		SessionID: "s1",
		Data:      json.RawMessage(`{"key":"binding","found":true,"value":{"nativeId":"n2","model":"m2"}}`),
	})
	if !handled || cleared != "" {
		t.Fatalf("expected handled update, got handled=%v cleared=%q", handled, cleared)
	}
	if cur, ok := store.Cached("s1"); !ok || cur.NativeID != "n2" {
		t.Fatalf("expected updated cache n2, got %+v (%v)", cur, ok)
	}

	// 无关键应忽略。
	if handled, _ := store.HandleStateSync(pluginapi.StateSyncBody{
		Scope:     "sessionStore",
		SessionID: "s1",
		Data:      json.RawMessage(`{"key":"other","found":false}`),
	}); handled {
		t.Fatalf("unrelated key should be ignored")
	}

	// 宿主整会话清理下发 key==""。
	handled, cleared = store.HandleStateSync(pluginapi.StateSyncBody{
		Scope:     "sessionStore",
		SessionID: "s1",
		Data:      json.RawMessage(`{"scope":"sessionStore","key":"","sessionId":"s1"}`),
	})
	if !handled || cleared != "s1" {
		t.Fatalf("expected session clear for s1, got handled=%v cleared=%q", handled, cleared)
	}
	if _, ok := store.Cached("s1"); ok {
		t.Fatalf("expected s1 evicted after state.sync clear")
	}

	// truncated=true 与 found=false 均应驱逐。
	_ = store.Save(context.Background(), "s2", kv, sampleBinding{NativeID: "n3"})
	handled, cleared = store.HandleStateSync(pluginapi.StateSyncBody{
		Scope:     "sessionStore",
		SessionID: "s2",
		Data:      json.RawMessage(`{"key":"binding","found":true,"truncated":true}`),
	})
	if !handled || cleared != "s2" {
		t.Fatalf("expected truncated eviction for s2, got handled=%v cleared=%q", handled, cleared)
	}
	if _, ok := store.Cached("s2"); ok {
		t.Fatalf("expected s2 evicted on truncated sync")
	}

	// 非 sessionStore 作用域应忽略。
	if handled, _ := store.HandleStateSync(pluginapi.StateSyncBody{Scope: "settings", Data: json.RawMessage(`{}`)}); handled {
		t.Fatalf("non-sessionStore scope should be ignored")
	}

	invMu.Lock()
	defer invMu.Unlock()
	if len(invalidated) != 2 || invalidated[0] != "s1" || invalidated[1] != "s2" {
		t.Fatalf("unexpected invalidated callbacks: %v", invalidated)
	}
}

func TestSessionBindingStoreConcurrentRace(t *testing.T) {
	store := NewSessionBindingStore[sampleBinding]("binding", nil)
	kv := newMemKV()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				_ = store.Save(context.Background(), "s-race", kv, sampleBinding{NativeID: "x"})
				_, _, _ = store.Load(context.Background(), "s-race", kv)
				store.HandleStateSync(pluginapi.StateSyncBody{
					Scope:     "sessionStore",
					SessionID: "s-race",
					Data:      json.RawMessage(`{"key":"","sessionId":"s-race"}`),
				})
			}
		}(i)
	}
	wg.Wait()
}
