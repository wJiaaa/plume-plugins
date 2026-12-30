// hostcalls_test.go 覆盖对宿主调用的两层保护：KV 读过就走缓存、写入同步更新缓存；宿主超限时等一等再试。
package bots

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

// countingKV 是记读取次数的内存 KV；quota 大于 0 时接下来的几次调用先回超限。
type countingKV struct {
	mu    sync.Mutex
	data  map[string]json.RawMessage
	gets  map[string]int
	quota int
}

func newCountingKV() *countingKV {
	return &countingKV{data: map[string]json.RawMessage{}, gets: map[string]int{}}
}

func (k *countingKV) handle(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
	var in struct {
		Key   string          `json:"key"`
		Value json.RawMessage `json:"value"`
	}
	_ = json.Unmarshal(req.Payload, &in)
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.quota > 0 {
		k.quota--
		return pluginapi.CapabilityResult{}, pluginapi.NewRetryableError(pluginapi.CodeQuotaExceeded, "capability rate limit exceeded", 1)
	}
	var out any = map[string]any{"ok": true}
	switch req.Action {
	case "get":
		k.gets[in.Key]++
		v, ok := k.data[in.Key]
		out = map[string]any{"found": ok, "value": v}
	case "set":
		k.data[in.Key] = append(json.RawMessage(nil), in.Value...)
	case "delete":
		delete(k.data, in.Key)
	}
	raw, _ := json.Marshal(out)
	return pluginapi.CapabilityResult{Data: raw}, nil
}

// failNext 让接下来的 n 次调用先回超限。
func (k *countingKV) failNext(n int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.quota = n
}

func (k *countingKV) reads(key string) int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.gets[key]
}

func TestStoreReadsComeFromCacheAndWritesKeepItCurrent(t *testing.T) {
	kv := newCountingKV()
	srv, _ := NewServer(pluginapi.Identity{ID: PluginID}, Options{HomeRoot: t.TempDir()})
	h := plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsSubsession, (&fakeSessions{}).launch),
		plugintest.WithCapabilityHandler(pluginapi.CapStoreRead, kv.handle),
		plugintest.WithCapabilityHandler(pluginapi.CapStoreWrite, kv.handle),
	)
	// 第一次写入撞上超限：等一等再试，新建照样成功。
	kv.failNext(1)
	var created struct{ Bot Bot }
	if err := callRPC(t, h, "s1", RPCCreate, map[string]any{"name": "狐狸", "avatar": "fox", "model": "opus", "permission": "ask"}, &created); err != nil {
		t.Fatalf("超限一次后应重试成功：%v", err)
	}
	for range 5 {
		var list struct{ Bots []Bot }
		if err := callRPC(t, h, "s1", RPCList, struct{}{}, &list); err != nil || len(list.Bots) != 1 {
			t.Fatalf("list: %v %+v", err, list)
		}
	}
	if n := kv.reads(RecordsKVKey); n != 1 {
		t.Fatalf("记录只应向宿主读一次，之后走缓存；读了 %d 次", n)
	}
	// 写入后缓存跟着变，不再回宿主读。
	if err := callRPC(t, h, "s1", RPCUpdate, map[string]any{"id": created.Bot.ID, "name": "小狐"}, nil); err != nil {
		t.Fatalf("update: %v", err)
	}
	var list struct{ Bots []Bot }
	if err := callRPC(t, h, "s1", RPCList, struct{}{}, &list); err != nil || list.Bots[0].Name != "小狐" {
		t.Fatalf("改名后列表应是新名字：%v %+v", err, list)
	}
	if n := kv.reads(RecordsKVKey); n != 1 {
		t.Fatalf("写入后不应再向宿主读记录；读了 %d 次", n)
	}
}
