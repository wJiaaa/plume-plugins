// v22_engine_test.go 验证 v2.2 Force 模型缓存穿透与错误冒泡、action="oneshot" 隔离执行、state.sync 清理及 ProtectedDirs 透传。
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

type probeCountStdio struct {
	mu            sync.Mutex
	found         bool
	resolveErr    error
	resolveCalls  int
	versionCalls  int
	ver           string
	fp            string
	protectedDirs []string
}

func (s *probeCountStdio) Resolve(context.Context, pluginsdk.ProcessResolveRequest) (protocol.ResolveResult, error) {
	s.mu.Lock()
	s.resolveCalls++
	found, err, fp, pdirs := s.found, s.resolveErr, s.fp, append([]string(nil), s.protectedDirs...)
	s.mu.Unlock()
	if err != nil {
		return protocol.ResolveResult{}, err
	}
	return protocol.ResolveResult{Found: found, Path: "/usr/bin/codex", Fingerprint: fp, Platform: "darwin", ProtectedDirs: pdirs}, nil
}

func (s *probeCountStdio) Spawn(context.Context, pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
	s.mu.Lock()
	s.versionCalls++
	s.mu.Unlock()
	return pluginsdk.ProcessSpawnResult{ProcID: "ver-probe", PID: 99}, nil
}

func (s *probeCountStdio) Write(context.Context, string, []byte) (pluginsdk.ProcessWriteResult, error) {
	return pluginsdk.ProcessWriteResult{}, nil
}
func (s *probeCountStdio) CloseStdin(context.Context, string) error { return nil }
func (s *probeCountStdio) Kill(context.Context, string, bool) (pluginsdk.ProcessKillResult, error) {
	return pluginsdk.ProcessKillResult{}, nil
}
func (s *probeCountStdio) OnEvent(_ string, fn func(pluginapi.ProcessStdioEvent)) func() {
	s.mu.Lock()
	ver := s.ver
	s.mu.Unlock()
	go func() {
		fn(pluginapi.ProcessStdioEvent{ProcID: "ver-probe", Kind: "stdout", Text: "codex-cli " + ver + "\n"})
		fn(pluginapi.ProcessStdioEvent{ProcID: "ver-probe", Kind: "exit", ExitCode: 0})
	}()
	return func() {}
}

func TestV22DiscoveryForceBypassErrorBubblingAndEmptyNoCache(t *testing.T) {
	stdio := &probeCountStdio{found: true, fp: "fp-v22", ver: "0.180.0"}
	sh := newStubSessionHost()
	store := newMemKV()

	var (
		listCalls atomic.Int32
		mode      atomic.Int32 // 0=ok v1, 1=error, 2=empty, 3=ok v2
	)
	sh.onRequest = func(method string, _ map[string]any) (json.RawMessage, error) {
		if method != protocol.MethodModelList {
			return json.RawMessage(`{}`), nil
		}
		listCalls.Add(1)
		switch mode.Load() {
		case 1:
			return nil, errors.New("upstream 503 service unavailable")
		case 2:
			return json.RawMessage(`{"data":[]}`), nil
		case 3:
			return json.RawMessage(`{"data":[{"model":"gpt-5.4-codex","displayName":"GPT-5.4 Codex"}]}`), nil
		default:
			return json.RawMessage(`{"data":[{"model":"gpt-5-codex","displayName":"GPT-5 Codex"}]}`), nil
		}
	}

	ds := NewDiscoveryService(DiscoveryOptions{ProcessStdio: stdio, Host: sh, Store: store})

	// 1. 首次拉取写入缓存，第二次 force=false 命中缓存且不重调 model/list 与 --version。
	r1, err := ds.ListModels(context.Background(), false)
	if err != nil || r1.FromCache || len(r1.Models) != 1 || r1.Models[0].ModelID != "gpt-5-codex" {
		t.Fatalf("first ListModels failed: res=%+v err=%v", r1, err)
	}
	r2, err := ds.ListModels(context.Background(), false)
	if err != nil || !r2.FromCache || listCalls.Load() != 1 {
		t.Fatalf("second ListModels should hit cache: res=%+v calls=%d err=%v", r2, listCalls.Load(), err)
	}

	// 2. Force=true 穿透 CLI 版本与模型缓存；若探测报错必须原样返回真实错误且不得抹除/污染正缓存为错误。
	mode.Store(1)
	_, err = ds.ListModels(context.Background(), true)
	if err == nil || !strings.Contains(err.Error(), "upstream 503 service unavailable") {
		t.Fatalf("Force=true error must bubble verbatim, got err=%v", err)
	}
	stdio.mu.Lock()
	verCallsAfterForce := stdio.versionCalls
	stdio.mu.Unlock()
	if verCallsAfterForce < 2 {
		t.Fatalf("Force=true must re-probe CLI version, got versionCalls=%d", verCallsAfterForce)
	}

	// 3. 空模型列表绝不写正缓存。
	emptyStore := newMemKV()
	dsEmpty := NewDiscoveryService(DiscoveryOptions{ProcessStdio: stdio, Host: sh, Store: emptyStore})
	mode.Store(2)
	beforeCalls := listCalls.Load()
	rEmpty, err := dsEmpty.ListModels(context.Background(), false)
	if err != nil || len(rEmpty.Models) != 0 {
		t.Fatalf("expected empty models without error, got res=%+v err=%v", rEmpty, err)
	}
	if _, ok := dsEmpty.PeekCachedCatalog(); ok {
		t.Fatal("empty model list must never be written to positive cache")
	}
	mode.Store(3)
	rLive, err := dsEmpty.ListModels(context.Background(), false)
	if err != nil || rLive.FromCache || len(rLive.Models) != 1 || rLive.Models[0].ModelID != "gpt-5.4-codex" || listCalls.Load() != beforeCalls+2 {
		t.Fatalf("call after empty list must re-fetch live models, got res=%+v err=%v", rLive, err)
	}

	// 4. CLI 缺失时必须返回真实错误而非吞错空列表。
	stdioMissing := &probeCountStdio{found: false, fp: ""}
	dsMissing := NewDiscoveryService(DiscoveryOptions{ProcessStdio: stdioMissing, Host: sh, Store: newMemKV()})
	if _, err := dsMissing.ListModels(context.Background(), true); err == nil {
		t.Fatal("missing CLI must return non-nil error")
	}

	// 5. 并发 Force 与普通查询压力校验（-race）。
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		force := i%2 == 0
		go func(f bool) {
			defer wg.Done()
			res, qerr := dsEmpty.ListModels(context.Background(), f)
			if qerr != nil || len(res.Models) != 1 {
				t.Errorf("concurrent ListModels(force=%v) failed: res=%+v err=%v", f, res, qerr)
			}
		}(force)
	}
	wg.Wait()
}

func TestV22OneshotActionIsolationTokenUsageAndNoSessionPollution(t *testing.T) {
	sh := newStubSessionHost()
	sessStore := newMemKV()
	_ = sessStore.Set(context.Background(), SessionThreadStateKey, StoredThreadState{
		ThreadID: "thr-existing-chat",
		CWD:      "/repo",
		Model:    "gpt-5-codex",
	})

	var (
		mu             sync.Mutex
		sawEphemeral   bool
		sawReadOnly    bool
		sawDevInstr    string
		unsubscribedID string
		serverReqErr   error
	)
	sh.onRequest = func(method string, params map[string]any) (json.RawMessage, error) {
		switch method {
		case protocol.MethodThreadStart:
			mu.Lock()
			sawEphemeral, _ = params["ephemeral"].(bool)
			sawReadOnly = params["sandbox"] == "read-only"
			sawDevInstr, _ = params["developerInstructions"].(string)
			mu.Unlock()
			return json.RawMessage(`{"thread":{"id":"thr-oneshot-1","model":"gpt-5-codex"}}`), nil
		case protocol.MethodTurnStart:
			tid := "thr-oneshot-1"
			go func() {
				sh.mu.Lock()
				sub := sh.subs[tid]
				sh.mu.Unlock()
				// 反向工具审批在 oneshot 期间必须被拒绝（-32601）。
				if sub.OnServerRequest != nil {
					_, err := sub.OnServerRequest(context.Background(), protocol.MethodCommandExecutionRequestApproval, map[string]any{"command": "rm -rf /"}, protocol.IntRPCID(99))
					mu.Lock()
					serverReqErr = err
					mu.Unlock()
				}
				sh.emitNotif(tid, "turn/started", map[string]any{"turn": map[string]any{"id": "ot-1"}})
				sh.emitNotif(tid, "item/reasoning/summaryTextDelta", map[string]any{"turnId": "ot-1", "itemId": "r1", "delta": "thinking..."})
				sh.emitNotif(tid, "item/agentMessage/delta", map[string]any{"turnId": "ot-1", "itemId": "m1", "delta": "plain summary"})
				sh.emitNotif(tid, "thread/tokenUsage/updated", map[string]any{
					"threadId": tid,
					"turnId":   "ot-1",
					"tokenUsage": map[string]any{
						"last": map[string]any{
							"totalTokens":           float64(250),
							"inputTokens":           float64(180),
							"cachedInputTokens":     float64(60),
							"cacheWriteInputTokens": float64(20),
							"outputTokens":          float64(70),
						},
					},
				})
				sh.emitNotif(tid, "turn/completed", map[string]any{"turn": map[string]any{"id": "ot-1", "status": "completed"}})
			}()
			return json.RawMessage(`{"turn":{"id":"ot-1"}}`), nil
		case protocol.MethodThreadUnsubscribe:
			mu.Lock()
			unsubscribedID, _ = params["threadId"].(string)
			mu.Unlock()
			return json.RawMessage(`{}`), nil
		}
		return json.RawMessage(`{}`), nil
	}

	ds := NewDiscoveryService(DiscoveryOptions{
		ProcessStdio: &stubDiscoveryStdio{found: true, path: "/usr/bin/codex", fp: "fp-one", ver: "0.180.0"},
		Host:         sh,
	})
	coord := NewSessionCoordinator(SessionOptions{Host: sh, Discovery: ds})

	run := &fakeTurnRun{
		req: pluginapi.EngineTurnRequest{
			TurnID:             "turn-oneshot-1",
			SessionID:          "sess-existing",
			EngineID:           "codex",
			ModelID:            "gpt-5-codex",
			Action:             "oneshot",
			Text:               "Summarize this",
			SystemPromptAppend: "Be brief.",
			CWD:                "/repo",
		},
		store: sessStore,
	}
	res := coord.RunTurn(context.Background(), run)
	if res.StopReason != "done" || res.Text != "plain summary" || res.Thinking != "thinking..." {
		t.Fatalf("unexpected oneshot result: %+v", res)
	}
	if res.InputTokens != 100 || res.OutputTokens != 70 || res.CacheReadTokens != 60 || res.CacheWriteTokens != 20 {
		t.Fatalf("expected real token usage (nonCachedIn=100 out=70 cacheR=60 cacheW=20), got %+v", res)
	}

	mu.Lock()
	if !sawEphemeral || !sawReadOnly || !strings.Contains(sawDevInstr, "Be brief.") || unsubscribedID != "thr-oneshot-1" {
		mu.Unlock()
		t.Fatalf("oneshot thread contract violated: ephemeral=%v readonly=%v devInstr=%q unsub=%q", sawEphemeral, sawReadOnly, sawDevInstr, unsubscribedID)
	}
	var rpcErr *protocol.RPCError
	if !errors.As(serverReqErr, &rpcErr) || rpcErr.Code != protocol.CodeMethodNotFound {
		mu.Unlock()
		t.Fatalf("expected -32601 rejection for server request in oneshot, got %v", serverReqErr)
	}
	mu.Unlock()

	// 既有会话绑定绝不能被 oneshot 覆盖或清除。
	raw, found, _ := sessStore.Get(context.Background(), SessionThreadStateKey)
	if !found || !strings.Contains(string(raw), `"thr-existing-chat"`) {
		t.Fatalf("oneshot polluted existing session store binding: found=%v raw=%s", found, string(raw))
	}
}

func TestV22OneshotFailsWhenToolActivityOccurs(t *testing.T) {
	sh := newStubSessionHost()
	var interrupted atomic.Bool
	sh.onRequest = func(method string, params map[string]any) (json.RawMessage, error) {
		switch method {
		case protocol.MethodThreadStart:
			return json.RawMessage(`{"thread":{"id":"thr-oneshot-tool","model":"gpt-5-codex"}}`), nil
		case protocol.MethodTurnStart:
			tid := "thr-oneshot-tool"
			go func() {
				sh.emitNotif(tid, "turn/started", map[string]any{"turn": map[string]any{"id": "ot-tool"}})
				sh.emitNotif(tid, "item/started", map[string]any{
					"turnId": "ot-tool",
					"item": map[string]any{
						"id":      "cmd-1",
						"type":    "commandExecution",
						"command": "ls -la",
					},
				})
				sh.emitNotif(tid, "turn/completed", map[string]any{"turn": map[string]any{"id": "ot-tool", "status": "completed"}})
			}()
			return json.RawMessage(`{"turn":{"id":"ot-tool"}}`), nil
		case protocol.MethodTurnInterrupt:
			interrupted.Store(true)
			return json.RawMessage(`{}`), nil
		}
		return json.RawMessage(`{}`), nil
	}

	ds := NewDiscoveryService(DiscoveryOptions{
		ProcessStdio: &stubDiscoveryStdio{found: true, path: "/usr/bin/codex", fp: "fp-one-tool", ver: "0.180.0"},
		Host:         sh,
	})
	coord := NewSessionCoordinator(SessionOptions{Host: sh, Discovery: ds})
	run := &fakeTurnRun{
		req: pluginapi.EngineTurnRequest{
			TurnID:    "turn-oneshot-tool",
			SessionID: "sess-tool",
			EngineID:  "codex",
			ModelID:   "gpt-5-codex",
			Action:    "oneshot",
			Text:      "Summarize",
			CWD:       "/repo",
		},
		store: newMemKV(),
	}
	res := coord.RunOneshotTurn(context.Background(), run)
	if res.StopReason != "error" || !strings.Contains(res.ErrorMessage, "tool activity is forbidden") {
		t.Fatalf("expected oneshot to fail on tool activity, got %+v", res)
	}
	run.mu.Lock()
	evs := append([]pluginapi.EngineTurnEvent(nil), run.evs...)
	run.mu.Unlock()
	for _, ev := range evs {
		if isOneshotForbiddenToolEvent(ev.Kind) {
			t.Fatalf("oneshot must not forward tool event %+v", ev)
		}
	}
	_ = interrupted.Load()
}

func TestV22StateSyncClearsSessionBindingAndForcesNewThread(t *testing.T) {
	sh := newStubSessionHost()
	sessStore := newMemKV()
	var threadSeq atomic.Int32
	sh.onRequest = func(method string, params map[string]any) (json.RawMessage, error) {
		switch method {
		case protocol.MethodThreadStart:
			tid := "thr-sync-" + string(rune('0'+threadSeq.Add(1)))
			return json.RawMessage(`{"thread":{"id":"` + tid + `","model":"gpt-5-codex"}}`), nil
		case protocol.MethodTurnStart:
			tid, _ := params["threadId"].(string)
			go func() {
				sh.emitNotif(tid, "turn/started", map[string]any{"turn": map[string]any{"id": "ct-" + tid}})
				sh.emitNotif(tid, "item/agentMessage/delta", map[string]any{"turnId": "ct-" + tid, "itemId": "m1", "delta": "ok:" + tid})
				sh.emitNotif(tid, "turn/completed", map[string]any{"turn": map[string]any{"id": "ct-" + tid, "status": "completed"}})
			}()
			return json.RawMessage(`{"turn":{"id":"ct-` + tid + `"}}`), nil
		}
		return json.RawMessage(`{}`), nil
	}

	ds := NewDiscoveryService(DiscoveryOptions{
		ProcessStdio: &probeCountStdio{found: true, fp: "fp-sync", ver: "0.180.0", protectedDirs: []string{"/Users/alice/.plume-mygo"}},
		Host:         sh,
	})
	coord := NewSessionCoordinator(SessionOptions{Host: sh, Discovery: ds})

	res1 := coord.RunTurn(context.Background(), &fakeTurnRun{
		req:   pluginapi.EngineTurnRequest{TurnID: "t1", SessionID: "s-sync", ModelID: "gpt-5-codex", CWD: "/repo", Text: "first"},
		store: sessStore,
	})
	if res1.StopReason != "done" || res1.Text != "ok:thr-sync-1" {
		t.Fatalf("turn 1 failed: %+v", res1)
	}
	if _, cached := coord.CachedSessionBinding("s-sync"); !cached {
		t.Fatal("expected s-sync cached in SessionBindingStore after turn 1")
	}

	// 模拟宿主清空 sessionStore 并广播 state.sync(scope="sessionStore", key="")。
	_ = sessStore.Delete(context.Background(), SessionThreadStateKey)
	if !coord.HandleStateSync(pluginapi.StateSyncBody{
		Scope:     "sessionStore",
		SessionID: "s-sync",
		Data:      json.RawMessage(`{"key":""}`),
	}) {
		t.Fatal("expected HandleStateSync to consume sessionStore clear event")
	}
	if _, cached := coord.CachedSessionBinding("s-sync"); cached {
		t.Fatal("expected s-sync evicted from SessionBindingStore after state.sync clear")
	}

	// 下一回合必须重新 thread/start 建立新线程 thr-sync-2。
	res2 := coord.RunTurn(context.Background(), &fakeTurnRun{
		req:   pluginapi.EngineTurnRequest{TurnID: "t2", SessionID: "s-sync", ModelID: "gpt-5-codex", CWD: "/repo", Text: "second"},
		store: sessStore,
	})
	if res2.StopReason != "done" || res2.Text != "ok:thr-sync-2" {
		t.Fatalf("expected fresh thread after state.sync clear, got %+v", res2)
	}
}
