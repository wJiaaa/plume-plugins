// v22_contract_test.go 验证 manifest.json v2.3 直跑清单契约、线级 Force 模型探测穿透/错误冒泡、oneshot、state.sync 与纯手动配额刷新。
package plugin

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/engine"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func TestV22ManifestContractAndIdentityParity(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json failed: %v", err)
	}
	m, err := pluginapi.ParseManifest(raw)
	if err != nil {
		t.Fatalf("ParseManifest(manifest.json) failed: %v", err)
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("manifest.Validate() failed: %v", err)
	}

	if m.ID != PluginID || m.Version != "0.5.0" || PluginVersion != "0.5.0" {
		t.Fatalf("unexpected manifest identity: id=%q version=%q const=%q", m.ID, m.Version, PluginVersion)
	}
	if m.API != PluginAPIRange {
		t.Fatalf("expected manifest API=%+v, got %+v", PluginAPIRange, m.API)
	}
	if m.Execution != pluginapi.ExecutionDirect || m.EffectiveExecution() != pluginapi.ExecutionDirect {
		t.Fatalf("expected manifest execution=direct, got raw=%q effective=%q", m.Execution, m.EffectiveExecution())
	}

	rt := newFakeCodexRuntime()
	p, err := New(Options{ResolveBinary: rt.Resolve, SpawnProcess: rt.Spawn, DisableIdleTimeout: true})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Shutdown("test_done")
	h := plugintest.New(t, p.Server(), plugintest.WithAllCapabilities())
	if hello := h.Hello(); hello.PluginID != m.ID || hello.PluginVersion != m.Version || hello.Selected != (pluginapi.Version{Major: 2, Minor: 3}) {
		t.Fatalf("Hello identity mismatch manifest: hello=%+v manifest=(%s,%s,%+v)", hello, m.ID, m.Version, m.API)
	}

	// 验证 engines[0] 全显式 v2.2 能力与工具组。
	if len(m.Engines) != 1 {
		t.Fatalf("expected 1 engine decl, got %d", len(m.Engines))
	}
	eng := m.Engines[0]
	if eng.ID != EngineID || eng.Icon != "openai" || eng.ModelMode != pluginapi.EngineModelModeOwnModels {
		t.Fatalf("unexpected engine metadata: %+v", eng)
	}
	wantCaps := pluginapi.EngineCapabilities{
		Compact:             true,
		AutoTitle:           true,
		OneshotText:         true,
		Revert:              true,
		Fork:                true,
		Steer:               true,
		CWDCommands:         true,
		MCPBridge:           true,
		NativeSubagents:     true,
		ContextEstimate:     true,
		IdleCompaction:      false,
		SessionLock:         true,
		ApprovalGranularity: pluginapi.EngineApprovalTurnOnly,
	}
	if eng.Capabilities != wantCaps {
		t.Fatalf("unexpected engine capabilities:\ngot:  %+v\nwant: %+v", eng.Capabilities, wantCaps)
	}
	wantTools := []string{"fs", "shell", "search", "monitor", "subagents", "web", "interaction"}
	if !slices.Equal(eng.NativeTools, wantTools) {
		t.Fatalf("unexpected nativeTools: got %v, want %v", eng.NativeTools, wantTools)
	}
	if slices.Contains(eng.NativeTools, "schedule") {
		t.Fatal("codex nativeTools must not include schedule")
	}

	// 直跑插件不再声明 process.stdio 能力，跨平台搜索提示收归 protocol.CodexBinarySearchHints。
	for _, capGrant := range m.Capabilities {
		if capGrant.Name == pluginapi.CapProcessStdio {
			t.Fatal("direct execution manifest must NOT declare process.stdio capability")
		}
	}
	hints := protocol.CodexBinarySearchHints()
	if len(hints) == 0 {
		t.Fatal("expected non-empty CodexBinarySearchHints")
	}
	var sawDarwin, sawLinux, sawWindows bool
	for _, hint := range hints {
		if strings.Contains(hint.Subpath, "..") || strings.Contains(hint.Glob, "..") {
			t.Fatalf("searchHint must not contain '..': %+v", hint)
		}
		switch hint.OS {
		case "darwin":
			sawDarwin = true
		case "linux":
			sawLinux = true
		case "windows":
			sawWindows = true
		}
	}
	if !sawDarwin || !sawLinux || !sawWindows {
		t.Fatalf("CodexBinarySearchHints should cover darwin/linux/windows: darwin=%v linux=%v windows=%v", sawDarwin, sawLinux, sawWindows)
	}
}

func TestV22WireEngineModelsForceBypassAndErrorBubbling(t *testing.T) {
	rt := newFakeCodexRuntime()
	var (
		listCount atomic.Int32
		failMode  atomic.Bool
	)
	rt.onFrame = func(procID, method string, id any, _ map[string]any) bool {
		if method != protocol.MethodModelList {
			return false
		}
		n := listCount.Add(1)
		if failMode.Load() {
			rt.emitJSON(procID, map[string]any{
				"id":    id,
				"error": map[string]any{"code": -32000, "message": "codex daemon probe failed"},
			})
			return true
		}
		modelID := "gpt-5-codex"
		if n >= 2 {
			modelID = "gpt-5.4-codex"
		}
		rt.emitJSON(procID, map[string]any{
			"id": id,
			"result": map[string]any{
				"data": []any{map[string]any{"model": modelID, "displayName": modelID}},
			},
		})
		return true
	}

	p, err := New(Options{ResolveBinary: rt.Resolve, SpawnProcess: rt.Spawn, DisableIdleTimeout: true})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Shutdown("test_done")

	hostToPluginR, hostToPluginW := io.Pipe()
	pluginToHostR, pluginToHostW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	serveDone := make(chan struct{})
	var (
		serveErrMu sync.Mutex
		serveErr   error
	)
	go func() {
		err := p.Server().Serve(ctx, hostToPluginR, pluginToHostW)
		_ = pluginToHostW.Close()
		serveErrMu.Lock()
		serveErr = err
		serveErrMu.Unlock()
		close(serveDone)
	}()
	defer func() {
		cancel()
		_ = hostToPluginW.Close()
		_ = pluginToHostR.Close()
		<-serveDone
	}()

	reader := bufio.NewReader(pluginToHostR)
	var writeMu sync.Mutex
	sendEnvelope := func(env pluginapi.Envelope) {
		raw, err := json.Marshal(env)
		if err != nil {
			t.Fatal(err)
		}
		writeMu.Lock()
		_, err = hostToPluginW.Write(append(raw, '\n'))
		writeMu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
	}
	callPlugin := func(id string, op pluginapi.Op, body any) pluginapi.Envelope {
		rawBody, _ := json.Marshal(body)
		sendEnvelope(pluginapi.Envelope{
			V:         pluginapi.ProtocolVersion,
			Kind:      pluginapi.KindRequest,
			ID:        id,
			Op:        op,
			TimeoutMs: 5000,
			Body:      rawBody,
		})
		for {
			env, err := pluginapi.ReadFrame(reader)
			if err != nil {
				serveErrMu.Lock()
				serr := serveErr
				serveErrMu.Unlock()
				t.Fatalf("ReadFrame for %s failed: %v (serveErr=%v)", id, err, serr)
			}
			// 宿主模拟响应插件对 store/settings 的反向能力调用。
			if env.Kind == pluginapi.KindRequest && env.Op == pluginapi.OpCapabilityRequest {
				sendEnvelope(pluginapi.Envelope{
					V:    pluginapi.ProtocolVersion,
					Kind: pluginapi.KindResponse,
					ID:   env.ID,
					OK:   pluginapi.BoolPtr(true),
					Body: json.RawMessage(`{"data":{"found":false}}`),
				})
				continue
			}
			if env.Kind == pluginapi.KindResponse && env.ID == id {
				return env
			}
		}
	}

	// 1. Hello 握手（验证 v2.3 协商与版本对齐）。
	helloEnv := callPlugin("h:1", pluginapi.OpHello, pluginapi.HelloRequest{
		PluginID:       PluginID,
		PluginVersion:  PluginVersion,
		ManifestSHA256: strings.Repeat("a", 64),
		API:            pluginapi.V2_3Range,
		Nonce:          "0123456789abcdef0123456789abcdef",
	})
	if helloEnv.Error != nil {
		t.Fatalf("hello failed: %+v", helloEnv.Error)
	}

	// 2. 首次 engine.models(force=false) 拉取模型并缓存；第二次 force=false 命中缓存。
	resp1 := callPlugin("h:2", pluginapi.OpEngineModels, pluginapi.EngineModelsRequest{EngineID: EngineID, Force: false})
	if resp1.Error != nil {
		t.Fatalf("first engine.models failed: %+v", resp1.Error)
	}
	parsed1, err := pluginapi.DecodeEngineModelsResponse(resp1.Body)
	if err != nil || len(parsed1.Models) != 1 || parsed1.Models[0].ModelID != "gpt-5-codex" {
		t.Fatalf("unexpected first models response: %+v err=%v", parsed1, err)
	}

	resp2 := callPlugin("h:3", pluginapi.OpEngineModels, pluginapi.EngineModelsRequest{EngineID: EngineID, Force: false})
	if resp2.Error != nil || listCount.Load() != 1 {
		t.Fatalf("second force=false should hit cache (listCount=1), got count=%d err=%+v", listCount.Load(), resp2.Error)
	}

	// 3. engine.models(force=true) 穿透缓存重新拉取新模型列表。
	resp3 := callPlugin("h:4", pluginapi.OpEngineModels, pluginapi.EngineModelsRequest{EngineID: EngineID, Force: true})
	if resp3.Error != nil {
		t.Fatalf("force=true refresh failed: %+v", resp3.Error)
	}
	parsed3, err := pluginapi.DecodeEngineModelsResponse(resp3.Body)
	if err != nil || len(parsed3.Models) != 1 || parsed3.Models[0].ModelID != "gpt-5.4-codex" || listCount.Load() != 2 {
		t.Fatalf("force=true did not penetrate cache: %+v count=%d err=%v", parsed3, listCount.Load(), err)
	}

	// 4. engine.models(force=true) 遇到探测错误时必须通过线级 Error 返回真实错误，绝不吞错返回空列表。
	failMode.Store(true)
	respErr := callPlugin("h:5", pluginapi.OpEngineModels, pluginapi.EngineModelsRequest{EngineID: EngineID, Force: true})
	if respErr.Error == nil || !strings.Contains(respErr.Error.Message, "codex daemon probe failed") {
		t.Fatalf("expected wire error with real probe message, got env=%+v", respErr)
	}
}

func TestV22RailMeterManualOnlyAndStateSyncAndOneshotE2E(t *testing.T) {
	rt := newFakeCodexRuntime()
	var (
		quotaReads   atomic.Int32
		threadStarts atomic.Int32
	)
	rt.onFrame = func(procID, method string, id any, params map[string]any) bool {
		switch method {
		case protocol.MethodAccountRateLimitsRead:
			quotaReads.Add(1)
			return false
		case protocol.MethodThreadStart:
			n := threadStarts.Add(1)
			tid := "thr-main-1"
			if ep, _ := params["ephemeral"].(bool); ep {
				tid = "thr-oneshot-e2e"
			} else if n > 1 {
				tid = "thr-main-after-sync"
			}
			rt.emitJSON(procID, map[string]any{"id": id, "result": map[string]any{"thread": map[string]any{"id": tid, "model": "gpt-5-codex"}}})
			return true
		case protocol.MethodTurnStart:
			tid, _ := params["threadId"].(string)
			ctid := "ct-" + tid
			rt.emitJSON(procID, map[string]any{"id": id, "result": map[string]any{"turn": map[string]any{"id": ctid}}})
			rt.emitJSON(procID, map[string]any{"method": "turn/started", "params": map[string]any{"threadId": tid, "turn": map[string]any{"id": ctid}}})
			rt.emitJSON(procID, map[string]any{"method": "thread/tokenUsage/updated", "params": map[string]any{
				"threadId": tid, "turnId": ctid,
				"tokenUsage": map[string]any{"last": map[string]any{"totalTokens": 100, "inputTokens": 60, "outputTokens": 40}},
			}})
			rt.emitJSON(procID, map[string]any{"method": "item/agentMessage/delta", "params": map[string]any{"threadId": tid, "turnId": ctid, "itemId": "m1", "delta": "reply:" + tid}})
			rt.emitJSON(procID, map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": tid, "turn": map[string]any{"id": ctid, "status": "completed"}}})
			return true
		}
		return false
	}

	p, err := New(Options{ResolveBinary: rt.Resolve, SpawnProcess: rt.Spawn, DisableIdleTimeout: true})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Shutdown("test_done")
	h := plugintest.New(t, p.Server(), plugintest.WithAllCapabilities())

	// 1. 挂载 rail_meter 并执行一轮正常对话，绝不得触发任何后台或回合末配额查询。
	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: RailMeterID,
		SlotID:    string(uischema.SlotRailMeter),
		Kind:      pluginapi.UISlotKind(uischema.SlotRailMeter),
	}); err != nil {
		t.Fatal(err)
	}
	res1, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		TurnID: "t-1", SessionID: "s-manual", EngineID: EngineID, ModelID: "gpt-5-codex", Text: "hello", CWD: "/repo",
	})
	if err != nil || res1.StopReason != "done" || res1.Text != "reply:thr-main-1" {
		t.Fatalf("normal turn failed: res=%+v err=%v", res1, err)
	}
	if quotaReads.Load() != 0 {
		t.Fatalf("normal turn or rail_meter mount must NOT auto-read quota, got %d calls", quotaReads.Load())
	}

	// 2. action="oneshot" 不触发配额查询、返回真实用量且不污染 s-manual 会话绑定。
	oneRes, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		TurnID: "t-one", SessionID: "s-manual", EngineID: EngineID, ModelID: "gpt-5-codex", Action: "oneshot", Text: "one-liner", CWD: "/repo",
	})
	if err != nil || oneRes.StopReason != "done" || oneRes.Text != "reply:thr-oneshot-e2e" || oneRes.InputTokens != 60 || oneRes.OutputTokens != 40 {
		t.Fatalf("oneshot e2e failed: res=%+v err=%v", oneRes, err)
	}
	rawBind, ok := h.SessionStoreValue("s-manual", engine.SessionThreadStateKey)
	if !ok || !strings.Contains(string(rawBind), `"thr-main-1"`) {
		t.Fatalf("oneshot polluted s-manual session binding: ok=%v raw=%s", ok, string(rawBind))
	}
	if quotaReads.Load() != 0 {
		t.Fatalf("oneshot must NOT auto-read quota, got %d calls", quotaReads.Load())
	}

	// 3. 仅在用户点击 rail_meter 手动刷新按钮时才查询配额。
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: RailMeterID,
		SlotID:    string(uischema.SlotRailMeter),
		ActionID:  "refresh",
	}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && quotaReads.Load() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if quotaReads.Load() != 1 {
		t.Fatalf("expected exactly 1 manual quota read after clicking refresh, got %d", quotaReads.Load())
	}

	// 4. state.sync(scope="sessionStore") 清理缓存绑定。
	if err := h.EmitStateSync(pluginapi.StateSyncBody{
		Scope:     "sessionStore",
		SessionID: "s-manual",
		Data:      json.RawMessage(`{"key":""}`),
	}); err != nil {
		t.Fatal(err)
	}
	syncDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(syncDeadline) {
		if _, cached := p.sessions.CachedSessionBinding("s-manual"); !cached {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, cached := p.sessions.CachedSessionBinding("s-manual"); cached {
		t.Fatal("expected state.sync to evict s-manual cached session binding")
	}

	// 5. state.sync(scope="store") 收到自身缓存键回推时仅清内存缓存，绝不反向删除已落盘宿主 KV。
	if _, err := h.ListEngineModels(EngineID); err != nil {
		t.Fatalf("ListEngineModels failed: %v", err)
	}
	if _, persisted := h.StoreValue(engine.ModelCacheStoreKey); !persisted {
		t.Fatal("expected model catalog persisted in host store")
	}
	if err := h.EmitStateSync(pluginapi.StateSyncBody{
		Scope: "store",
		Data:  json.RawMessage(`{"key":"` + engine.ModelCacheStoreKey + `","found":true}`),
	}); err != nil {
		t.Fatalf("EmitStateSync(store) failed: %v", err)
	}
	storeSyncDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(storeSyncDeadline) {
		if _, ok := p.discovery.PeekCachedCatalog(); !ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, ok := p.discovery.PeekCachedCatalog(); ok {
		t.Fatal("expected state.sync(store) to evict in-memory model catalog cache")
	}
	if _, persisted := h.StoreValue(engine.ModelCacheStoreKey); !persisted {
		t.Fatal("state.sync(store) must NOT delete persisted host KV model catalog")
	}
}
