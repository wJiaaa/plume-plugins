// session_discovery_test.go 验证配置校验、模型映射、配额 401 刷新重试与会话线程绑定/恢复/fastMode 切换。
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/host"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

type memKV struct {
	mu   sync.Mutex
	data map[string]json.RawMessage
}

func newMemKV() *memKV { return &memKV{data: make(map[string]json.RawMessage)} }

func (m *memKV) Get(_ context.Context, key string) (json.RawMessage, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.data[key]
	return v, ok, nil
}

func (m *memKV) Set(_ context.Context, key string, value any) error {
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.data[key] = b
	m.mu.Unlock()
	return nil
}

func (m *memKV) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	delete(m.data, key)
	m.mu.Unlock()
	return nil
}

type nopWriteCloser struct{}

func (nopWriteCloser) Write(p []byte) (int, error) { return len(p), nil }
func (nopWriteCloser) Close() error                { return nil }

type stubOneShotProc struct {
	pid    int
	stdout io.ReadCloser
	stderr io.ReadCloser
}

func newStubVersionProc(ver string) enginekit.Process {
	return &stubOneShotProc{
		pid:    10,
		stdout: io.NopCloser(strings.NewReader("codex-cli " + ver + "\n")),
		stderr: io.NopCloser(strings.NewReader("")),
	}
}

func (p *stubOneShotProc) Stdin() io.WriteCloser         { return nopWriteCloser{} }
func (p *stubOneShotProc) Stdout() io.ReadCloser         { return p.stdout }
func (p *stubOneShotProc) Stderr() io.ReadCloser         { return p.stderr }
func (p *stubOneShotProc) PID() int                      { return p.pid }
func (p *stubOneShotProc) ResolvedCWD() string           { return "/tmp/isolated" }
func (p *stubOneShotProc) TempDir() string               { return "" }
func (p *stubOneShotProc) Wait() error                   { return nil }
func (p *stubOneShotProc) CloseStdin() error             { return nil }
func (p *stubOneShotProc) Terminate(time.Duration) error { return nil }
func (p *stubOneShotProc) Kill() error                   { return nil }

type stubDiscoveryRuntime struct {
	found bool
	path  string
	fp    string
	ver   string
}

func (s *stubDiscoveryRuntime) Resolve(context.Context, enginekit.ResolveBinarySpec) (enginekit.ResolveResult, error) {
	return enginekit.ResolveResult{Found: s.found, Path: s.path, Fingerprint: s.fp, Platform: "darwin"}, nil
}

func (s *stubDiscoveryRuntime) Spawn(context.Context, enginekit.ProcessSpec) (enginekit.Process, error) {
	return newStubVersionProc(s.ver), nil
}

func newTestDiscovery(rt *stubDiscoveryRuntime, sh DiscoveryHost, store KVStore) *DiscoveryService {
	return NewDiscoveryService(DiscoveryOptions{
		ResolveBinary: rt.Resolve,
		SpawnProcess:  rt.Spawn,
		Host:          sh,
		Store:         store,
	})
}

type stubSessionHost struct {
	mu          sync.Mutex
	loaded      map[string]bool
	subs        map[string]protocol.ThreadSubscriptionHandlers
	requests    []string
	reqParams   []map[string]any
	onRequest   func(method string, params map[string]any) (json.RawMessage, error)
	latestRL    *protocol.AccountRateLimitSnapshot
	restarted   int
	statusState string
}

func newStubSessionHost() *stubSessionHost {
	return &stubSessionHost{
		loaded:      make(map[string]bool),
		subs:        make(map[string]protocol.ThreadSubscriptionHandlers),
		statusState: "running",
	}
}

func (h *stubSessionHost) EnsureStarted(context.Context, string) (protocol.InitializeResponse, error) {
	return protocol.InitializeResponse{UserAgent: "codex/0.155.0"}, nil
}
func (h *stubSessionHost) Request(_ context.Context, method string, params any, _ time.Duration, _ string) (json.RawMessage, error) {
	pm, _ := params.(map[string]any)
	h.mu.Lock()
	h.requests = append(h.requests, method)
	h.reqParams = append(h.reqParams, pm)
	fn := h.onRequest
	h.mu.Unlock()
	if fn != nil {
		return fn(method, pm)
	}
	return json.RawMessage(`{}`), nil
}
func (h *stubSessionHost) SubscribeThread(tid string, handlers protocol.ThreadSubscriptionHandlers) func() {
	h.mu.Lock()
	h.subs[tid] = handlers
	h.mu.Unlock()
	return func() {
		h.mu.Lock()
		delete(h.subs, tid)
		h.mu.Unlock()
	}
}
func (h *stubSessionHost) IsThreadLoaded(tid string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.loaded[tid]
}
func (h *stubSessionHost) MarkThreadLoaded(tid string) {
	h.mu.Lock()
	h.loaded[tid] = true
	h.mu.Unlock()
}
func (h *stubSessionHost) WaitForThreadClosed(context.Context, string, time.Duration) bool {
	return true
}
func (h *stubSessionHost) Restart(context.Context, string, string) (protocol.InitializeResponse, error) {
	h.mu.Lock()
	h.restarted++
	h.mu.Unlock()
	return protocol.InitializeResponse{}, nil
}
func (h *stubSessionHost) GetStatus() host.Status {
	return host.Status{State: h.statusState}
}
func (h *stubSessionHost) GetLatestRateLimits() *protocol.AccountRateLimitSnapshot {
	return h.latestRL
}
func (h *stubSessionHost) emitNotif(tid, method string, params map[string]any) {
	h.mu.Lock()
	sub := h.subs[tid]
	h.mu.Unlock()
	if sub.OnNotification != nil {
		sub.OnNotification(method, params)
	}
}

type fakeTurnRun struct {
	req   pluginapi.EngineTurnRequest
	store KVStore
	mu    sync.Mutex
	evs   []pluginapi.EngineTurnEvent
}

func (r *fakeTurnRun) Request() pluginapi.EngineTurnRequest { return r.req }
func (r *fakeTurnRun) Emit(_ context.Context, ev pluginapi.EngineTurnEvent) error {
	r.mu.Lock()
	r.evs = append(r.evs, ev)
	r.mu.Unlock()
	return nil
}
func (r *fakeTurnRun) Approve(context.Context, pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
	return pluginsdk.ApproveResult{Decision: pluginsdk.ApproveDecisionAllowOnce}, nil
}
func (r *fakeTurnRun) AskHuman(_ context.Context, req pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error) {
	if err := pluginapi.ValidateAskHumanRequest(req); err != nil {
		return pluginsdk.AskHumanResult{}, err
	}
	return pluginsdk.AskHumanResult{
		Outcome: pluginsdk.AskHumanOutcomeAnswered,
		Answers: []pluginsdk.AskHumanAnswer{{QuestionID: "q1", CustomText: "ok"}},
	}, nil
}
func (r *fakeTurnRun) SessionStore() KVStore { return r.store }

func TestConfigValidationHardBoundaries(t *testing.T) {
	if _, err := ValidateOverridePath("/usr/local/bin/codex"); err != nil {
		t.Fatalf("valid codex path rejected: %v", err)
	}
	if _, err := ValidateOverridePath(`C:\tools\codex.exe`); err != nil {
		t.Fatalf("valid windows codex.exe rejected: %v", err)
	}
	for _, bad := range []string{"/bin/sh", "/usr/bin/../bin/codex", "/usr/bin/codex\x00"} {
		if _, err := ValidateOverridePath(bad); err == nil {
			t.Fatalf("expected invalid overridePath %q to fail", bad)
		}
	}

	args, err := ParseExtraArgsInput(`--profile "work env" -c foo=bar`)
	if err != nil || len(args) != 4 || args[1] != "work env" {
		t.Fatalf("ParseExtraArgsInput failed: args=%v err=%v", args, err)
	}
	if _, err := ParseExtraArgsInput(`--profile "unclosed`); err == nil {
		t.Fatal("expected unclosed quote to fail")
	}

	for _, badArgs := range [][]string{
		{"--yolo"},
		{"-s", "danger-full-access"},
		{"--sandbox=danger-full-access"},
		{"-anever"},
		{"--ask-for-approval=never"},
		{"--dangerously-bypass-approvals-and-sandbox"},
	} {
		if _, err := ValidateExtraArgs(badArgs); err == nil {
			t.Fatalf("expected blocked extraArgs %v to be rejected", badArgs)
		}
	}
}

func TestDiscoveryReadRateLimits401TokenExpiredRetry(t *testing.T) {
	sh := newStubSessionHost()
	calls := 0
	sh.onRequest = func(method string, params map[string]any) (json.RawMessage, error) {
		switch method {
		case protocol.MethodAccountRateLimitsRead:
			calls++
			if calls == 1 {
				return nil, &protocol.RPCError{Code: 401, Message: "HTTP 401 token_expired"}
			}
			return json.RawMessage(`{"rateLimits":{"planType":"plus","primary":{"usedPercent":35,"windowDurationMins":300}}}`), nil
		case protocol.MethodAccountRead:
			if params["refreshToken"] != true {
				return nil, errors.New("expected refreshToken=true")
			}
			return json.RawMessage(`{"ok":true}`), nil
		}
		return json.RawMessage(`{}`), nil
	}

	ds := newTestDiscovery(&stubDiscoveryRuntime{found: true, path: "/usr/bin/codex", fp: "fp-1", ver: "0.155.0"}, sh, newMemKV())

	res := ds.ReadRateLimits(context.Background())
	if res.Error != "" || res.AuthRequired || res.Snapshot == nil || res.Snapshot.Primary == nil || res.Snapshot.Primary.UsedPercent != 35 {
		t.Fatalf("expected successful 401 retry, got %+v", res)
	}
	if calls != 2 {
		t.Fatalf("expected 2 rateLimits/read attempts, got %d", calls)
	}
}

func TestSessionCoordinatorThreadReuseAndFastModeToggle(t *testing.T) {
	sh := newStubSessionHost()
	store := newMemKV()
	fastEnabled := true

	supportsFast := true
	ds := newTestDiscovery(&stubDiscoveryRuntime{found: true, path: "/usr/bin/codex", fp: "fp-1", ver: "0.155.0"}, sh, store)
	ds.hydrateModelMeta(map[string]CachedModelMeta{
		"gpt-5-codex": {DefaultEffort: "medium", SupportedEfforts: []string{"low", "medium", "high"}, SupportsFast: &supportsFast},
	}, nil, nil)

	turnSeq := 0
	sh.onRequest = func(method string, params map[string]any) (json.RawMessage, error) {
		switch method {
		case protocol.MethodThreadStart:
			return json.RawMessage(`{"thread":{"id":"thr-1","model":"gpt-5-codex"}}`), nil
		case protocol.MethodTurnStart:
			turnSeq++
			tid := "turn-codex-1"
			if turnSeq == 2 {
				tid = "turn-codex-2"
			}
			go func(codexTurnID string) {
				sh.emitNotif("thr-1", "turn/started", map[string]any{"turn": map[string]any{"id": codexTurnID}})
				sh.emitNotif("thr-1", "item/agentMessage/delta", map[string]any{"turnId": codexTurnID, "itemId": "m1", "delta": "done:" + codexTurnID})
				sh.emitNotif("thr-1", "turn/completed", map[string]any{"turn": map[string]any{"id": codexTurnID, "status": "completed"}})
			}(tid)
			return json.RawMessage(`{"turn":{"id":"` + tid + `"}}`), nil
		}
		return json.RawMessage(`{}`), nil
	}

	coord := NewSessionCoordinator(SessionOptions{
		Host:      sh,
		Discovery: ds,
		GetSettings: func(context.Context) (protocol.PluginSettings, error) {
			return protocol.PluginSettings{DefaultEffort: "high", FastMode: fastEnabled}, nil
		},
	})

	sessStore := newMemKV()
	// 第一回合：fastMode=true，应传 serviceTier="fast"，新建线程 thr-1。
	run1 := &fakeTurnRun{
		req:   pluginapi.EngineTurnRequest{TurnID: "p1", SessionID: "s1", ModelID: "gpt-5-codex", CWD: "/repo", Text: "hi"},
		store: sessStore,
	}
	res1 := coord.RunTurn(context.Background(), run1)
	if res1.StopReason != "done" || !strings.Contains(res1.Text, "done:turn-codex-1") {
		t.Fatalf("turn 1 failed: %+v", res1)
	}

	// 第二回合：fastMode=false，同会话热复用 thr-1（不调 thread/start 或 thread/resume），且 turn/start 显式传 serviceTier=nil 复位。
	fastEnabled = false
	run2 := &fakeTurnRun{
		req:   pluginapi.EngineTurnRequest{TurnID: "p2", SessionID: "s1", ModelID: "gpt-5-codex", CWD: "/repo", Text: "next"},
		store: sessStore,
	}
	res2 := coord.RunTurn(context.Background(), run2)
	if res2.StopReason != "done" || !strings.Contains(res2.Text, "done:turn-codex-2") {
		t.Fatalf("turn 2 failed: %+v", res2)
	}

	sh.mu.Lock()
	defer sh.mu.Unlock()
	startCount := 0
	var turnStartTiers []any
	for i, m := range sh.requests {
		if m == protocol.MethodThreadStart {
			startCount++
		}
		if m == protocol.MethodTurnStart {
			turnStartTiers = append(turnStartTiers, sh.reqParams[i]["serviceTier"])
		}
	}
	if startCount != 1 {
		t.Fatalf("expected thread/start called once (hot reuse on turn 2), got %d", startCount)
	}
	if len(turnStartTiers) != 2 || turnStartTiers[0] != "fast" || turnStartTiers[1] != nil {
		t.Fatalf("expected serviceTier ['fast', nil], got %#v", turnStartTiers)
	}
}

func TestDiscoveryObservedContextWindowBackfillAndRefresh(t *testing.T) {
	sh := newStubSessionHost()
	store := newMemKV()
	sh.onRequest = func(method string, _ map[string]any) (json.RawMessage, error) {
		switch method {
		case protocol.MethodModelList:
			// 模拟真实 codex-cli model/list：不包含 contextWindow 字段。
			return json.RawMessage(`{"data":[{"model":"gpt-6.2-sol","displayName":"GPT-6.2-Sol","defaultReasoningEffort":"high","supportedReasoningEfforts":[{"reasoningEffort":"high"}]}]}`), nil
		case protocol.MethodThreadStart:
			return json.RawMessage(`{"thread":{"id":"thr-win","model":"gpt-6.2-sol"}}`), nil
		case protocol.MethodTurnStart:
			go func() {
				sh.emitNotif("thr-win", "turn/started", map[string]any{"turn": map[string]any{"id": "turn-win-1"}})
				sh.emitNotif("thr-win", "thread/tokenUsage/updated", map[string]any{
					"threadId": "thr-win",
					"turnId":   "turn-win-1",
					"tokenUsage": map[string]any{
						"modelContextWindow": float64(380000),
						"last":               map[string]any{"totalTokens": float64(87917), "inputTokens": float64(84000), "outputTokens": float64(3917)},
						"total":              map[string]any{"totalTokens": float64(598793), "inputTokens": float64(594856), "outputTokens": float64(3937), "cachedInputTokens": float64(508928)},
					},
				})
				sh.emitNotif("thr-win", "item/agentMessage/delta", map[string]any{"turnId": "turn-win-1", "itemId": "m1", "delta": "ok"})
				sh.emitNotif("thr-win", "turn/completed", map[string]any{"turn": map[string]any{"id": "turn-win-1", "status": "completed"}})
			}()
			return json.RawMessage(`{"turn":{"id":"turn-win-1"}}`), nil
		}
		return json.RawMessage(`{}`), nil
	}

	ds := newTestDiscovery(&stubDiscoveryRuntime{found: true, path: "/usr/bin/codex", fp: "fp-win", ver: "0.174.0"}, sh, store)

	// 1. 初次拉取 model/list 无 contextWindow，模型窗口应为 0（不填假值）。
	initial, err := ds.ListModels(context.Background(), true)
	if err != nil || initial.Error != "" || len(initial.Models) != 1 || initial.Models[0].ContextWindow != 0 {
		t.Fatalf("expected initial ContextWindow=0, got %+v err=%v", initial, err)
	}

	// 2. 运行一轮观测到 modelContextWindow=380000 后自动写入缓存，且同值不重复触发回调。
	var obsMu sync.Mutex
	var observed []int
	obsCh := make(chan int, 2)
	coord := NewSessionCoordinator(SessionOptions{
		Host:      sh,
		Discovery: ds,
		OnObservedContextWindow: func(ctx context.Context, modelID string, windowTokens int) {
			if ds.RecordObservedContextWindow(ctx, modelID, windowTokens) {
				obsMu.Lock()
				observed = append(observed, windowTokens)
				obsMu.Unlock()
				obsCh <- windowTokens
			}
		},
	})
	res := coord.RunTurn(context.Background(), &fakeTurnRun{
		req:   pluginapi.EngineTurnRequest{TurnID: "p-win", SessionID: "s-win", ModelID: "gpt-6.2-sol", CWD: "/repo", Text: "hi"},
		store: newMemKV(),
	})
	if res.StopReason != "done" {
		t.Fatalf("turn failed: %+v", res)
	}
	select {
	case <-obsCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for async observed context window callback")
	}
	obsMu.Lock()
	gotObserved := append([]int(nil), observed...)
	obsMu.Unlock()
	if len(gotObserved) != 1 || gotObserved[0] != 380000 {
		t.Fatalf("expected observed window [380000], got %v", gotObserved)
	}

	// 3. 缓存读取与强制刷新 model/list 均须保留已观测的 380000 上限。
	fromCache, err := ds.ListModels(context.Background(), false)
	if err != nil || !fromCache.FromCache || len(fromCache.Models) != 1 || fromCache.Models[0].ContextWindow != 380000 {
		t.Fatalf("expected cached ContextWindow=380000, got %+v err=%v", fromCache, err)
	}
	refreshed, err := ds.ListModels(context.Background(), true)
	if err != nil || refreshed.FromCache || len(refreshed.Models) != 1 || refreshed.Models[0].ContextWindow != 380000 {
		t.Fatalf("expected force-refreshed ContextWindow=380000, got %+v err=%v", refreshed, err)
	}
}
