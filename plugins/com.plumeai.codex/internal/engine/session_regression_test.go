// session_regression_test.go 覆盖 P0-5、P0-8、P1-5、P1-8、P1-9、P1-13 与 P2 引擎会话与探测修复。
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

type blockingApproveTurnRun struct {
	*fakeTurnRun
	approveStarted chan struct{}
	approveAborted chan struct{}
}

func (r *blockingApproveTurnRun) Approve(ctx context.Context, _ pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
	select {
	case r.approveStarted <- struct{}{}:
	default:
	}
	<-ctx.Done()
	select {
	case r.approveAborted <- struct{}{}:
	default:
	}
	return pluginsdk.ApproveResult{}, ctx.Err()
}

func TestCancelTurnAndContextDoneAbortApprovalImmediately(t *testing.T) {
	sh := newStubSessionHost()
	sh.onRequest = func(method string, params map[string]any) (json.RawMessage, error) {
		switch method {
		case protocol.MethodThreadStart:
			return json.RawMessage(`{"thread":{"id":"thr-abort","model":"gpt-5"}}`), nil
		case protocol.MethodTurnStart:
			tid, _ := params["threadId"].(string)
			go func() {
				sh.emitNotif(tid, "turn/started", map[string]any{"threadId": tid, "turn": map[string]any{"id": "ct-abort"}})
				sh.mu.Lock()
				sub := sh.subs[tid]
				sh.mu.Unlock()
				if sub.OnServerRequest != nil {
					_, _ = sub.OnServerRequest(context.Background(), protocol.MethodCommandExecutionRequestApproval, map[string]any{"command": "sleep 99"}, protocol.IntRPCID(1))
				}
			}()
			return json.RawMessage(`{"turn":{"id":"ct-abort"}}`), nil
		case protocol.MethodTurnInterrupt:
			tid, _ := params["threadId"].(string)
			go sh.emitNotif(tid, "turn/completed", map[string]any{"threadId": tid, "turn": map[string]any{"id": "ct-abort", "status": "interrupted"}})
			return json.RawMessage(`{}`), nil
		}
		return json.RawMessage(`{}`), nil
	}

	disc := NewDiscoveryService(DiscoveryOptions{
		ProcessStdio: &stubDiscoveryStdio{found: true, path: "/usr/bin/codex", fp: "fp-1", ver: "0.174.0"},
		Host:         sh,
	})
	coord := NewSessionCoordinator(SessionOptions{Host: sh, Discovery: disc})

	run := &blockingApproveTurnRun{
		fakeTurnRun: &fakeTurnRun{
			req:   pluginapi.EngineTurnRequest{TurnID: "t-abort", SessionID: "s-abort", Text: "run", CWD: "/repo"},
			store: newMemKV(),
		},
		approveStarted: make(chan struct{}, 1),
		approveAborted: make(chan struct{}, 1),
	}

	ctx, cancel := context.WithCancel(context.Background())
	doneCh := make(chan pluginapi.EngineTurnResult, 1)
	go func() { doneCh <- coord.RunTurn(ctx, run) }()

	select {
	case <-run.approveStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for approval to start")
	}

	start := time.Now()
	cancel()
	select {
	case <-run.approveAborted:
		if elapsed := time.Since(start); elapsed > 1*time.Second {
			t.Fatalf("approval abort took too long (%v), expected immediate abort", elapsed)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("pending approval was not aborted immediately on ctx.Done()")
	}
	res := <-doneCh
	if res.StopReason != "aborted" {
		t.Fatalf("expected aborted stop reason, got %+v", res)
	}
}

func TestAsyncObservedWindowAndUnboundedSerialWorkQueue(t *testing.T) {
	sh := newStubSessionHost()
	obsBlocked := make(chan struct{})
	obsEntered := make(chan struct{}, 1)

	sh.onRequest = func(method string, params map[string]any) (json.RawMessage, error) {
		switch method {
		case protocol.MethodThreadStart:
			return json.RawMessage(`{"thread":{"id":"thr-burst","model":"gpt-5"}}`), nil
		case protocol.MethodTurnStart:
			go func() {
				sh.emitNotif("thr-burst", "turn/started", map[string]any{"turn": map[string]any{"id": "ct-burst"}})
				sh.emitNotif("thr-burst", "thread/tokenUsage/updated", map[string]any{
					"turnId":     "ct-burst",
					"tokenUsage": map[string]any{"modelContextWindow": float64(256000), "last": map[string]any{"totalTokens": float64(100)}},
				})
				// 连续灌入 400 条通知（超过原 256 缓冲），验证绝不阻塞读协程且顺序完整。
				for i := 0; i < 400; i++ {
					sh.emitNotif("thr-burst", "item/agentMessage/delta", map[string]any{"turnId": "ct-burst", "itemId": "m1", "delta": "a"})
				}
				sh.emitNotif("thr-burst", "turn/completed", map[string]any{"turn": map[string]any{"id": "ct-burst", "status": "completed"}})
			}()
			return json.RawMessage(`{"turn":{"id":"ct-burst"}}`), nil
		}
		return json.RawMessage(`{}`), nil
	}

	disc := NewDiscoveryService(DiscoveryOptions{
		ProcessStdio: &stubDiscoveryStdio{found: true, path: "/usr/bin/codex", fp: "fp-1", ver: "0.174.0"},
		Host:         sh,
	})
	coord := NewSessionCoordinator(SessionOptions{
		Host:      sh,
		Discovery: disc,
		OnObservedContextWindow: func(_ context.Context, _ string, _ int) {
			select {
			case obsEntered <- struct{}{}:
			default:
			}
			<-obsBlocked
		},
	})
	defer close(obsBlocked)

	res := coord.RunTurn(context.Background(), &fakeTurnRun{
		req:   pluginapi.EngineTurnRequest{TurnID: "t-burst", SessionID: "s-burst", ModelID: "gpt-5", Text: "go", CWD: "/repo"},
		store: newMemKV(),
	})
	if res.StopReason != "done" || len(res.Text) != 400 {
		t.Fatalf("expected 400 chars completed without blocking on observed callback, got stop=%s len=%d", res.StopReason, len(res.Text))
	}
	select {
	case <-obsEntered:
	case <-time.After(1 * time.Second):
		t.Fatal("expected async onObservedContextWindow to be invoked")
	}
}

func TestSlashCommandFirstTurnDefersBriefingToSecondTurn(t *testing.T) {
	sh := newStubSessionHost()
	var mu sync.Mutex
	var turnInputs []string
	seq := 0
	sh.onRequest = func(method string, params map[string]any) (json.RawMessage, error) {
		switch method {
		case protocol.MethodThreadStart:
			return json.RawMessage(`{"thread":{"id":"thr-br","model":"gpt-5"}}`), nil
		case protocol.MethodTurnStart:
			mu.Lock()
			seq++
			ctid := fmt.Sprintf("ct-br-%d", seq)
			if arr, ok := params["input"].([]map[string]any); ok && len(arr) > 0 {
				turnInputs = append(turnInputs, strVal(arr[0]["text"]))
			}
			mu.Unlock()
			go func(id string) {
				sh.emitNotif("thr-br", "turn/completed", map[string]any{"turn": map[string]any{"id": id, "status": "completed"}})
			}(ctid)
			return json.RawMessage(`{"turn":{"id":"` + ctid + `"}}`), nil
		}
		return json.RawMessage(`{}`), nil
	}

	disc := NewDiscoveryService(DiscoveryOptions{
		ProcessStdio: &stubDiscoveryStdio{found: true, path: "/usr/bin/codex", fp: "fp-1", ver: "0.174.0"},
		Host:         sh,
	})
	coord := NewSessionCoordinator(SessionOptions{Host: sh, Discovery: disc})
	store := newMemKV()

	for i, text := range []string{"/help", "fix bug", "another follow up"} {
		res := coord.RunTurn(context.Background(), &fakeTurnRun{
			req: pluginapi.EngineTurnRequest{
				TurnID:    fmt.Sprintf("t-br-%d", i+1),
				SessionID: "s-br",
				ModelID:   "gpt-5",
				Text:      text,
				Briefing:  "[User] prior handoff",
				CWD:       "/repo",
			},
			store: store,
		})
		if res.StopReason != "done" {
			t.Fatalf("turn %d failed: %+v", i+1, res)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(turnInputs) != 3 {
		t.Fatalf("expected 3 turn inputs, got %d", len(turnInputs))
	}
	if strings.Contains(turnInputs[0], "<plume_context_briefing>") {
		t.Fatalf("turn 1 slash command must skip briefing: %q", turnInputs[0])
	}
	if !strings.Contains(turnInputs[1], "<plume_context_briefing>") || !strings.Contains(turnInputs[1], "prior handoff") {
		t.Fatalf("turn 2 first non-slash turn must deliver briefing: %q", turnInputs[1])
	}
	if strings.Contains(turnInputs[2], "<plume_context_briefing>") {
		t.Fatalf("turn 3 must not re-deliver briefing: %q", turnInputs[2])
	}
}

func TestCompactColdResumeNoPoisonMCPConfigAndThreadSourceFallback(t *testing.T) {
	// 1. MCP 配置：含点/空格名字加引号、去重重复名称、headers 纳入指纹哈希。
	cfg1, fp1 := BuildCodexMCPConfig([]pluginapi.EngineMCPServer{
		{Name: "my.srv", URL: "http://127.0.0.1:1/old"},
		{Name: "my.srv", URL: "http://127.0.0.1:1/new", Headers: map[string]string{"Authorization": "Bearer A"}},
	})
	_, fp2 := BuildCodexMCPConfig([]pluginapi.EngineMCPServer{
		{Name: "my.srv", URL: "http://127.0.0.1:1/new", Headers: map[string]string{"Authorization": "Bearer B"}},
	})
	if _, ok := cfg1[`mcp_servers."my.srv"`]; !ok {
		t.Fatalf("expected quoted key mcp_servers.\"my.srv\", got %+v", cfg1)
	}
	if fp1 == fp2 || fp1 == "" || strings.Contains(fp1, "Bearer") {
		t.Fatalf("headers must influence hashed fingerprint without plaintext: fp1=%q fp2=%q", fp1, fp2)
	}

	// 2. 冷恢复 compact 不标记线程已加载，后续正常回合重新 thread/resume 携带完整 MCP；从非空切空时下发 enabled=false。
	sh := newStubSessionHost()
	var mu sync.Mutex
	var resumeCalls []map[string]any
	var startCalls []map[string]any
	rejectThreadSource := true
	turnSeq := 0
	sh.onRequest = func(method string, params map[string]any) (json.RawMessage, error) {
		mu.Lock()
		cp, _ := json.Marshal(params)
		var cloned map[string]any
		_ = json.Unmarshal(cp, &cloned)
		mu.Unlock()
		switch method {
		case protocol.MethodThreadStart:
			mu.Lock()
			startCalls = append(startCalls, cloned)
			shouldReject := rejectThreadSource && params["threadSource"] != nil
			if shouldReject {
				rejectThreadSource = false
			}
			mu.Unlock()
			if shouldReject {
				return nil, &protocol.RPCError{Code: -32602, Message: "invalid params: unknown field threadSource"}
			}
			return json.RawMessage(`{"thread":{"id":"thr-src","model":"gpt-5"}}`), nil
		case protocol.MethodThreadResume:
			mu.Lock()
			resumeCalls = append(resumeCalls, cloned)
			mu.Unlock()
			return json.RawMessage(`{"thread":{"id":"thr-cmp","model":"gpt-5"}}`), nil
		case protocol.MethodThreadCompactStart:
			go func() {
				sh.emitNotif("thr-cmp", "thread/compacted", map[string]any{"threadId": "thr-cmp", "turnId": "cmp-turn-1"})
				sh.emitNotif("thr-cmp", "thread/tokenUsage/updated", map[string]any{
					"threadId":   "thr-cmp",
					"tokenUsage": map[string]any{"modelContextWindow": 200000, "last": map[string]any{"totalTokens": 4096}},
				})
				sh.emitNotif("thr-cmp", "turn/completed", map[string]any{"threadId": "thr-cmp", "turn": map[string]any{"id": "cmp-turn-1", "status": "completed"}})
			}()
			return json.RawMessage(`{}`), nil
		case protocol.MethodTurnStart:
			mu.Lock()
			turnSeq++
			ctid := fmt.Sprintf("ct-m-%d", turnSeq)
			tid, _ := params["threadId"].(string)
			mu.Unlock()
			go sh.emitNotif(tid, "turn/completed", map[string]any{"threadId": tid, "turn": map[string]any{"id": ctid, "status": "completed"}})
			return json.RawMessage(`{"turn":{"id":"` + ctid + `"}}`), nil
		}
		return json.RawMessage(`{}`), nil
	}

	disc := NewDiscoveryService(DiscoveryOptions{
		ProcessStdio: &stubDiscoveryStdio{found: true, path: "/usr/bin/codex", fp: "fp-1", ver: "0.174.0"},
		Host:         sh,
	})
	coord := NewSessionCoordinator(SessionOptions{Host: sh, Discovery: disc})
	store := newMemKV()
	_ = store.Set(context.Background(), SessionThreadStateKey, StoredThreadState{
		ThreadID:       "thr-cmp",
		CWD:            "/repo",
		MCPFingerprint: fp1,
		MCPServerNames: []string{"my.srv"},
		DevInstrHash:   hashShortString("inst"),
	})

	// 冷恢复执行 compact。
	cmpRes := coord.RunTurn(context.Background(), &fakeTurnRun{
		req:   pluginapi.EngineTurnRequest{TurnID: "t-c", SessionID: "s-c", Action: "compact", CWD: "/repo"},
		store: store,
	})
	if cmpRes.StopReason != "done" || cmpRes.InputTokens != 4096 {
		t.Fatalf("unexpected compact result: %+v", cmpRes)
	}
	if sh.IsThreadLoaded("thr-cmp") {
		t.Fatal("cold-resumed compact must NOT mark thread loaded for hot reuse")
	}

	// 下一正常回合：须重新 thread/resume 并携带 MCP 与 developerInstructions。
	_ = coord.RunTurn(context.Background(), &fakeTurnRun{
		req: pluginapi.EngineTurnRequest{
			TurnID: "t-n1", SessionID: "s-c", CWD: "/repo", Text: "hi",
			SystemPromptAppend: "inst",
			MCPServers:         []pluginapi.EngineMCPServer{{Name: "plume", URL: "http://127.0.0.1:2/mcp"}},
		},
		store: store,
	})
	// 再下一回合：MCPServers 从非空变空 -> thread/resume 须显式禁用旧 MCP server。
	_ = coord.RunTurn(context.Background(), &fakeTurnRun{
		req: pluginapi.EngineTurnRequest{
			TurnID: "t-n2", SessionID: "s-c", CWD: "/repo", Text: "read only",
			SystemPromptAppend: "inst",
			ReadOnly:           true,
		},
		store: store,
	})

	mu.Lock()
	if len(resumeCalls) < 3 {
		t.Fatalf("expected >=3 thread/resume calls (compact + full reload + disable MCP), got %d", len(resumeCalls))
	}
	lastCfg, _ := resumeCalls[len(resumeCalls)-1]["config"].(map[string]any)
	disabledEntry, _ := lastCfg["mcp_servers.plume"].(map[string]any)
	if disabledEntry == nil || disabledEntry["enabled"] != false {
		t.Fatalf("expected removed MCP server disabled on resume, got config=%+v", lastCfg)
	}
	mu.Unlock()

	// 3. thread/start 携带 threadSource="user" 且遇 -32602 自动降级重试。
	_ = coord.RunTurn(context.Background(), &fakeTurnRun{
		req:   pluginapi.EngineTurnRequest{TurnID: "t-src", SessionID: "s-src", CWD: "/repo", Text: "hello"},
		store: newMemKV(),
	})
	mu.Lock()
	if len(startCalls) != 2 || startCalls[0]["threadSource"] != "user" || startCalls[1]["threadSource"] != nil {
		t.Fatalf("expected threadSource='user' then fallback without threadSource, got %+v", startCalls)
	}
	mu.Unlock()
}

func TestSteerTurnGuardsAndCodexVersionPropagation(t *testing.T) {
	sh := newStubSessionHost()
	var capturedVer string
	var verMu sync.Mutex
	allowComplete := make(chan struct{})
	turnReady := make(chan struct{}, 1)

	sh.onRequest = func(method string, params map[string]any) (json.RawMessage, error) {
		switch method {
		case protocol.MethodThreadStart:
			return json.RawMessage(`{"thread":{"id":"thr-st","model":"gpt-5"}}`), nil
		case protocol.MethodTurnStart:
			go func() {
				sh.emitNotif("thr-st", "turn/started", map[string]any{"turn": map[string]any{"id": "ct-st"}})
				turnReady <- struct{}{}
				<-allowComplete
				sh.emitNotif("thr-st", "turn/completed", map[string]any{"turn": map[string]any{"id": "ct-st", "status": "completed"}})
			}()
			return json.RawMessage(`{"turn":{"id":"ct-st"}}`), nil
		case protocol.MethodTurnSteer:
			return json.RawMessage(`{"turnId":"ct-st"}`), nil
		}
		return json.RawMessage(`{}`), nil
	}

	wrappedHost := &versionCaptureHost{stubSessionHost: sh, onVer: func(method, ver string) {
		if method == protocol.MethodTurnSteer {
			verMu.Lock()
			capturedVer = ver
			verMu.Unlock()
		}
	}}

	disc := NewDiscoveryService(DiscoveryOptions{
		ProcessStdio: &stubDiscoveryStdio{found: true, path: "/usr/bin/codex", fp: "fp-1", ver: "0.174.0"},
		Host:         wrappedHost,
	})
	coord := NewSessionCoordinator(SessionOptions{Host: wrappedHost, Discovery: disc})

	done := make(chan pluginapi.EngineTurnResult, 1)
	go func() {
		done <- coord.RunTurn(context.Background(), &fakeTurnRun{
			req:   pluginapi.EngineTurnRequest{TurnID: "t-st", SessionID: "s-st", Text: "work", PermissionMode: "auto", ReadOnly: false, CWD: "/repo"},
			store: newMemKV(),
		})
	}()
	<-turnReady

	// 权限档位或 ReadOnly 变化时必须拒绝 steer。
	if r := coord.SteerTurn(context.Background(), pluginapi.EngineTurnSteerRequest{TurnID: "t-st", Text: "x", PermissionMode: "full"}); r.Accepted {
		t.Fatalf("expected steer rejected when PermissionMode changed, got %+v", r)
	}
	roTrue := true
	if r := coord.SteerTurn(context.Background(), pluginapi.EngineTurnSteerRequest{TurnID: "t-st", Text: "x", ReadOnly: &roTrue}); r.Accepted {
		t.Fatalf("expected steer rejected when ReadOnly changed, got %+v", r)
	}

	// 同权限模式 steer 成功并透传 codexVersion="0.174.0"。
	if r := coord.SteerTurn(context.Background(), pluginapi.EngineTurnSteerRequest{TurnID: "t-st", Text: "follow up", PermissionMode: "auto"}); !r.Accepted {
		t.Fatalf("expected steer accepted with matching mode, got %+v", r)
	}
	verMu.Lock()
	gotVer := capturedVer
	verMu.Unlock()
	if gotVer != "0.174.0" {
		t.Fatalf("expected steer to forward codexVersion 0.174.0, got %q", gotVer)
	}

	// CancelTurn 后再 steer 必须被拒绝。
	coord.CancelTurn(pluginapi.EngineTurnCancelBody{TurnID: "t-st"})
	if r := coord.SteerTurn(context.Background(), pluginapi.EngineTurnSteerRequest{TurnID: "t-st", Text: "late"}); r.Accepted {
		t.Fatalf("expected steer rejected after CancelTurn, got %+v", r)
	}

	close(allowComplete)
	<-done
}

type versionCaptureHost struct {
	*stubSessionHost
	onVer func(method, ver string)
}

func (v *versionCaptureHost) Request(ctx context.Context, method string, params any, timeout time.Duration, codexVersion string) (json.RawMessage, error) {
	if v.onVer != nil {
		v.onVer(method, codexVersion)
	}
	return v.stubSessionHost.Request(ctx, method, params, timeout, codexVersion)
}

type anyEventVersionStdio struct {
	mu       sync.Mutex
	handlers map[string][]func(pluginapi.ProcessStdioEvent)
	anyList  []func(pluginapi.ProcessStdioEvent)
}

func (a *anyEventVersionStdio) Resolve(context.Context, pluginsdk.ProcessResolveRequest) (pluginsdk.ProcessResolveResult, error) {
	return pluginsdk.ProcessResolveResult{Found: true, Path: "/usr/bin/codex", Fingerprint: "fp-race"}, nil
}
func (a *anyEventVersionStdio) Spawn(context.Context, pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
	go func() {
		a.emit(pluginapi.ProcessStdioEvent{ProcID: "vp-1", Kind: "stdout", Text: "codex-cli 0.175.0\n"})
		a.emit(pluginapi.ProcessStdioEvent{ProcID: "vp-1", Kind: "exit", ExitCode: 0})
	}()
	return pluginsdk.ProcessSpawnResult{ProcID: "vp-1", PID: 99}, nil
}
func (a *anyEventVersionStdio) Write(context.Context, string, []byte) (pluginsdk.ProcessWriteResult, error) {
	return pluginsdk.ProcessWriteResult{}, nil
}
func (a *anyEventVersionStdio) CloseStdin(context.Context, string) error { return nil }
func (a *anyEventVersionStdio) Kill(context.Context, string, bool) (pluginsdk.ProcessKillResult, error) {
	return pluginsdk.ProcessKillResult{}, nil
}
func (a *anyEventVersionStdio) OnEvent(procID string, fn func(pluginapi.ProcessStdioEvent)) func() {
	a.mu.Lock()
	a.handlers[procID] = append(a.handlers[procID], fn)
	a.mu.Unlock()
	return func() {}
}
func (a *anyEventVersionStdio) OnAnyEvent(fn func(pluginapi.ProcessStdioEvent)) func() {
	a.mu.Lock()
	a.anyList = append(a.anyList, fn)
	a.mu.Unlock()
	return func() {}
}
func (a *anyEventVersionStdio) emit(ev pluginapi.ProcessStdioEvent) {
	a.mu.Lock()
	l1 := append([]func(pluginapi.ProcessStdioEvent){}, a.handlers[ev.ProcID]...)
	l2 := append([]func(pluginapi.ProcessStdioEvent){}, a.anyList...)
	a.mu.Unlock()
	for _, fn := range l1 {
		fn(ev)
	}
	for _, fn := range l2 {
		fn(ev)
	}
}

type flakyOnceKV struct {
	*memKV
	failFirst atomic.Bool
}

func (f *flakyOnceKV) Get(ctx context.Context, key string) (json.RawMessage, bool, error) {
	if f.failFirst.CompareAndSwap(true, false) {
		return nil, false, errors.New("transient store timeout")
	}
	return f.memKV.Get(ctx, key)
}

func TestReadCLIVersionRaceMetaHydrateRetryPoisonWithoutCancelAndInputEdgeCases(t *testing.T) {
	// 1. readCLIVersion 在 AnyEventProcessStdio 并发下无数据竞争。
	stdio := &anyEventVersionStdio{handlers: make(map[string][]func(pluginapi.ProcessStdioEvent))}
	ds := NewDiscoveryService(DiscoveryOptions{ProcessStdio: stdio, Host: newStubSessionHost()})
	if ver := ds.readCLIVersion(context.Background(), ""); ver != "0.175.0" {
		t.Fatalf("expected 0.175.0, got %q", ver)
	}

	// 2. ensureModelMetaLoaded 首次 store.Get 瞬态失败不得锁死 metaHydrated，二次读取须成功水合。
	kv := &flakyOnceKV{memKV: newMemKV()}
	kv.failFirst.Store(true)
	_ = kv.Set(context.Background(), ModelCacheStoreKey, StoredModelCatalogCache{
		ModelMeta: map[string]CachedModelMeta{"gpt-5": {DefaultEffort: "high", SupportedEfforts: []string{"high"}}},
	})
	ds2 := NewDiscoveryService(DiscoveryOptions{ProcessStdio: stdio, Host: newStubSessionHost(), Store: kv})
	if _, ok := ds2.LoadCachedModelMeta(context.Background(), "gpt-5"); ok {
		t.Fatal("first call should miss due to transient store error")
	}
	if meta, ok := ds2.LoadCachedModelMeta(context.Background(), "gpt-5"); !ok || meta.DefaultEffort != "high" {
		t.Fatalf("second call should retry hydration and succeed, got ok=%v meta=%+v", ok, meta)
	}

	// 3. markThreadPoisoned 在已取消的 ctx 下仍能成功写入持久化状态。
	coord := NewSessionCoordinator(SessionOptions{Host: newStubSessionHost(), Discovery: ds})
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	ctxCheckStore := &ctxAwareKV{memKV: newMemKV()}
	coord.markThreadPoisoned(cancelCtx, ctxCheckStore, "thr-p", "/repo", "gpt-5", "", "")
	if raw, found, _ := ctxCheckStore.Get(context.Background(), SessionThreadStateKey); !found || !strings.Contains(string(raw), `"poisoned":true`) {
		t.Fatalf("expected poisoned state persisted even under cancelled ctx, found=%v raw=%s", found, string(raw))
	}

	// 4. config.go 拦截 -c / --config 策略覆盖。
	for _, bad := range [][]string{
		{"-c", "approval_policy=never"},
		{"--config", "sandbox_mode=danger-full-access"},
		{"--config=sandbox_workspace_write.network_access=true"},
		{"-capproval_policy=never"},
	} {
		if _, err := ValidateExtraArgs(bad); err == nil {
			t.Fatalf("expected ValidateExtraArgs to reject %v", bad)
		}
	}

	// 5. input.go Windows file://C:/... 转换与 MediaURI 回退说明。
	if p, ok := fileURIToLocalPath("file://C:/Users/alice/pic.png"); !ok || p != "C:/Users/alice/pic.png" {
		t.Fatalf("expected C:/Users/alice/pic.png, got ok=%v p=%q", ok, p)
	}
	note := formatFallbackAttachmentNote(pluginapi.MediaRef{MediaURI: "media://_session/doc.pdf", MimeType: "application/pdf"})
	if !strings.Contains(note, "media://_session/doc.pdf") {
		t.Fatalf("expected MediaURI fallback in attachment note, got %q", note)
	}
}

type ctxAwareKV struct{ *memKV }

func (c *ctxAwareKV) Set(ctx context.Context, key string, value any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.memKV.Set(ctx, key, value)
}

type slowStartHost struct {
	*stubSessionHost
	startDelay time.Duration
	startDead  time.Duration
}

func (s *slowStartHost) EnsureStarted(ctx context.Context, _ string) (protocol.InitializeResponse, error) {
	if dl, ok := ctx.Deadline(); ok {
		s.startDead = time.Until(dl)
	}
	timer := time.NewTimer(s.startDelay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return protocol.InitializeResponse{UserAgent: "codex/0.175.0"}, nil
	case <-ctx.Done():
		return protocol.InitializeResponse{}, ctx.Err()
	}
}

func TestListCommandsSeparateStartupBudgetAndTryResumeConfigFallback(t *testing.T) {
	sh := &slowStartHost{stubSessionHost: newStubSessionHost(), startDelay: 20 * time.Millisecond}
	sh.onRequest = func(method string, _ map[string]any) (json.RawMessage, error) {
		if method == protocol.MethodSkillsList {
			return json.RawMessage(`{"data":[{"skills":[{"name":"lint","description":"Run lint","enabled":true}]}]}`), nil
		}
		return json.RawMessage(`{}`), nil
	}
	ds := NewDiscoveryService(DiscoveryOptions{
		ProcessStdio: &stubDiscoveryStdio{found: true, path: "/usr/bin/codex", fp: "fp-sk", ver: "0.175.0"},
		Host:         sh,
	})
	cmds := ds.ListCommands(context.Background())
	if len(cmds) != 1 || cmds[0].Name != "lint" {
		t.Fatalf("expected skills/list command, got %+v", cmds)
	}
	if sh.startDead < 4*time.Second {
		t.Fatalf("expected dedicated startup budget >= 4s, got %v", sh.startDead)
	}

	// 验证 tryResumeThread 在 archived 与 closing 恢复路径上均走 config 降级重试。
	sh2 := newStubSessionHost()
	firstErrSent := map[string]bool{}
	sh2.onRequest = func(method string, params map[string]any) (json.RawMessage, error) {
		switch method {
		case protocol.MethodThreadResume:
			tid, _ := params["threadId"].(string)
			if !firstErrSent[tid] {
				firstErrSent[tid] = true
				if tid == "thr-arch" {
					return nil, &protocol.RPCError{Code: -32000, Message: "thread is archived"}
				}
				return nil, &protocol.RPCError{Code: -32000, Message: "thread is closing"}
			}
			if params["config"] != nil {
				return nil, &protocol.RPCError{Code: -32602, Message: "invalid params: config"}
			}
			return json.RawMessage(`{"thread":{"id":"` + tid + `"}}`), nil
		case protocol.MethodThreadUnarchive:
			return json.RawMessage(`{}`), nil
		}
		return json.RawMessage(`{}`), nil
	}
	coord := NewSessionCoordinator(SessionOptions{Host: sh2, Discovery: ds})
	if res, ok, err := coord.tryResumeThread(context.Background(), "thr-arch", map[string]any{"threadId": "thr-arch", "config": map[string]any{"a": 1}}, "0.175.0"); err != nil || !ok || res.threadID != "thr-arch" {
		t.Fatalf("archived resume config fallback failed: res=%+v ok=%v err=%v", res, ok, err)
	}
	if res, ok, err := coord.tryResumeThread(context.Background(), "thr-close", map[string]any{"threadId": "thr-close", "config": map[string]any{"a": 1}}, "0.175.0"); err != nil || !ok || res.threadID != "thr-close" {
		t.Fatalf("closing resume config fallback failed: res=%+v ok=%v err=%v", res, ok, err)
	}
}
