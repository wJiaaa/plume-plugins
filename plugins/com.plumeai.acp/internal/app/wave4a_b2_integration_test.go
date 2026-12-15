// wave4a_b2_integration_test.go 验证同步点 B2（#161）全部 acpkit / enginekit 新增接口对接：
// 1. 5 槽位方言扩展接口（MCPPolicyDialect / AuthPolicyDialect / CompactionDialect / ModePolicyDialect / ModelPolicyDialect）与 SearchHintRootAppData；
// 2. Turn 2+ 动态 SystemPromptAppend 段落增量注入与退出清空后重进再注（TrackSystemPromptChanges=true）；
// 3. Qwen -32001 directory_not_trusted 友好中文提示，以及 Kiro 模型不可用 / Qwen workspace_change_in_progress 不误判为认证失效；
// 4. v1 ToolCallTracker 遇 null 不清空既有路径，以及切模型后 ReconcileThinkingUpdateAfterModelChange 严禁把 off 误升 low。
package app

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/presets"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func TestWave4AB2DialectExtensionInterfacesAndSearchHints(t *testing.T) {
	// 1. MCPPolicyDialect：仅 Antigravity 允许 AcceptsUnadvertisedHTTPMCP == true。
	for _, preset := range presets.All() {
		mp, ok := preset.Dialect.(acpkit.MCPPolicyDialect)
		if !ok {
			t.Fatalf("preset %s dialect must implement MCPPolicyDialect", preset.ID)
		}
		wantHTTP := preset.ID == presets.EngineAntigravity
		if mp.AcceptsUnadvertisedHTTPMCP() != wantHTTP {
			t.Fatalf("preset %s AcceptsUnadvertisedHTTPMCP()=%v, want %v", preset.ID, mp.AcceptsUnadvertisedHTTPMCP(), wantHTTP)
		}
	}

	// 2. OpenCode AuthPolicyDialect.DisableAutoAuthenticate == true。
	oc, _ := presets.ByID(presets.EngineOpenCode)
	ocAuth, ok := oc.Dialect.(acpkit.AuthPolicyDialect)
	if !ok || !ocAuth.DisableAutoAuthenticate() {
		t.Fatalf("opencode dialect must disable auto authenticate")
	}

	// 3. Kiro ModePolicyDialect + CompactionDialect + AuthPolicyDialect。
	kiro, _ := presets.ByID(presets.EngineKiro)
	if mp, ok := kiro.Dialect.(acpkit.ModePolicyDialect); !ok || !mp.ForbidsSetMode() {
		t.Fatal("kiro dialect must forbid session/set_mode")
	}
	if cp, ok := kiro.Dialect.(acpkit.CompactionDialect); !ok || cp.CompactMethod() != "_kiro/session/compact" {
		t.Fatal("kiro dialect must advertise _kiro/session/compact")
	}
	if ap, ok := kiro.Dialect.(acpkit.AuthPolicyDialect); !ok {
		t.Fatal("kiro dialect must implement AuthPolicyDialect")
	} else {
		isAuth, decided := ap.IsAuthRequiredError(&acpkit.RPCError{Code: -32000, Message: "requested model unavailable"})
		if !decided || isAuth {
			t.Fatalf("kiro model unavailable -32000 must be decided non-auth, got isAuth=%v decided=%v", isAuth, decided)
		}
	}

	// 4. Qwen ModelPolicyDialect + CompactionDialect + AuthPolicyDialect + SearchHintRootAppData。
	qwen, _ := presets.ByID(presets.EngineQwen)
	if mp, ok := qwen.Dialect.(acpkit.ModelPolicyDialect); !ok || !mp.ForbidsSetModel() {
		t.Fatal("qwen dialect must forbid legacy session/set_model")
	}
	if cp, ok := qwen.Dialect.(acpkit.CompactionDialect); !ok || cp.CompactSlashCommand() != "/compress" {
		t.Fatal("qwen dialect must advertise /compress")
	}
	if ap, ok := qwen.Dialect.(acpkit.AuthPolicyDialect); !ok {
		t.Fatal("qwen dialect must implement AuthPolicyDialect")
	} else {
		isAuth, decided := ap.IsAuthRequiredError(&acpkit.RPCError{Code: -32000, Message: "workspace_change_in_progress"})
		if !decided || isAuth {
			t.Fatalf("qwen workspace_change_in_progress must be decided non-auth, got isAuth=%v decided=%v", isAuth, decided)
		}
	}
	hasAppData := false
	for _, h := range qwen.SearchHints {
		if h.Root == enginekit.SearchHintRootAppData {
			hasAppData = true
			break
		}
	}
	if !hasAppData {
		t.Fatalf("expected Windows SearchHintRootAppData included in user CLI hints, got %+v", qwen.SearchHints)
	}
}

func TestWave4AB2DynamicSystemPromptDeltaAndReenter(t *testing.T) {
	ws := t.TempDir()
	var (
		mu          sync.Mutex
		sentPrompts []string
	)

	srv, plug, err := NewServer(Options{
		IdleTimeout: time.Minute,
		Resolve:     resolveOnlyAntigravity("fp-sysdelta"),
		Spawn: func(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
			if len(spec.Args) == 1 && spec.Args[0] == "--version" {
				return newFakeOutputProcess("agy 1.6.0\n", "", nil), nil
			}
			return newFakeACPProcess(ws, func(msg map[string]any, emit func(any)) {
				rid := msg["id"]
				params, _ := msg["params"].(map[string]any)
				switch msg["method"] {
				case "initialize":
					// 故意不宣告 systemPrompt.append 以走文本回退动态增量路径。
					go emit(map[string]any{
						"jsonrpc": "2.0", "id": rid,
						"result": map[string]any{
							"protocolVersion":   1,
							"agentCapabilities": map[string]any{"sessionCapabilities": map[string]any{"resume": map[string]any{}}},
						},
					})
				case "session/new":
					go emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"sessionId": "nat-sys-1"}})
				case "session/resume":
					go emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"sessionId": params["sessionId"]}})
				case "session/prompt":
					rawBlocks, _ := params["prompt"].([]any)
					var txt string
					for _, b := range rawBlocks {
						if m, ok := b.(map[string]any); ok && m["type"] == "text" {
							txt += m["text"].(string)
						}
					}
					mu.Lock()
					sentPrompts = append(sentPrompts, txt)
					mu.Unlock()
					go emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"stopReason": "end_turn"}})
				}
			}), nil
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()

	h := plugintest.New(t, srv, plugintest.WithAllCapabilities(), plugintest.WithCWD(ws), plugintest.WithTimeout(8*time.Second))

	runTurn := func(turnID, sys, text string) {
		t.Helper()
		res, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
			EngineID: presets.EngineAntigravity, SessionID: "s-dyn", TurnID: turnID, CWD: ws,
			SystemPromptAppend: sys, Text: text,
		})
		if err != nil || res.StopReason != "done" {
			t.Fatalf("%s failed: err=%v res=%+v", turnID, err, res)
		}
	}

	// Turn 1: 初始指令 BASE。
	runTurn("t1", "BASE_RULE", "msg1")
	// Turn 2: 追加动态段落 PLAN_RULE -> 仅增量注入 PLAN_RULE，不重复灌 BASE_RULE。
	runTurn("t2", "BASE_RULE\n\nPLAN_RULE", "msg2")
	// Turn 3: 退出 Plan 清空 SystemPromptAppend -> 不注入且清空 hash。
	runTurn("t3", "", "msg3")
	// Turn 4: 重新进入 Plan -> 再次注入 PLAN_RULE。
	runTurn("t4", "PLAN_RULE", "msg4")

	mu.Lock()
	prompts := append([]string(nil), sentPrompts...)
	mu.Unlock()
	if len(prompts) != 4 {
		t.Fatalf("expected 4 prompts, got %d", len(prompts))
	}
	if !strings.Contains(prompts[0], "BASE_RULE") {
		t.Fatalf("turn 1 must include BASE_RULE, got %q", prompts[0])
	}
	if !strings.Contains(prompts[1], "PLAN_RULE") || strings.Contains(prompts[1], "BASE_RULE") {
		t.Fatalf("turn 2 must inject ONLY dynamic delta PLAN_RULE without repeating BASE_RULE, got %q", prompts[1])
	}
	if strings.Contains(prompts[2], "<plume_system_instructions>") {
		t.Fatalf("turn 3 with empty SystemPromptAppend must not inject instructions, got %q", prompts[2])
	}
	if !strings.Contains(prompts[3], "PLAN_RULE") {
		t.Fatalf("turn 4 after clearing must re-inject PLAN_RULE, got %q", prompts[3])
	}
}

func TestWave4AB2DirectoryNotTrustedAndNonAuth32000(t *testing.T) {
	plug := NewPlugin(Options{})

	// 1. Qwen -32001 directory_not_trusted -> 友好引导包含 cwd 且不标 authWarning。
	qwen, _ := presets.ByID(presets.EngineQwen)
	resTrust := plug.classifyTurnError(qwen, &acpkit.RPCError{Code: -32001, Message: "directory_not_trusted: folder is not trusted"}, "", "/repo/myproj")
	if resTrust.StopReason != "error" || !strings.Contains(resTrust.ErrorMessage, "/repo/myproj") || strings.Contains(strings.ToLower(resTrust.ErrorMessage), "unauthorized") {
		t.Fatalf("expected friendly directory_not_trusted hint without unauthorized, got %+v", resTrust)
	}

	// 2. Qwen -32000 workspace_change_in_progress -> 非认证错误，不标 unauthorized。
	resBusy := plug.classifyTurnError(qwen, &acpkit.RPCError{Code: -32000, Message: "workspace_change_in_progress"}, "", "/repo/myproj")
	if strings.Contains(strings.ToLower(resBusy.ErrorMessage), "unauthorized") {
		t.Fatalf("qwen workspace_change_in_progress must NOT be classified as unauthorized, got %+v", resBusy)
	}

	// 3. Kiro -32000 model unavailable -> 非认证错误，不标 unauthorized。
	kiro, _ := presets.ByID(presets.EngineKiro)
	resKiro := plug.classifyTurnError(kiro, &acpkit.RPCError{Code: -32000, Message: "requested model unavailable"}, "", "/repo/myproj")
	if strings.Contains(strings.ToLower(resKiro.ErrorMessage), "unauthorized") {
		t.Fatalf("kiro model unavailable -32000 must NOT be classified as unauthorized, got %+v", resKiro)
	}
}

func TestWave4AB2V1NullPreservationAndThinkingOffReconcile(t *testing.T) {
	// 1. v1 WireCodec 下 tool_call_update 带 locations: null 不清空既有 locations。
	var trackedAfterNull acpkit.ToolCall
	var trackedOK bool
	srv := newParityTestServer(t, func(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
		st := newTurnStreamState(ctx, run, presets.Default(), acpkit.ApprovalBridgeContext{})
		st.setCodec(acpkit.NewWireCodecForVersion(acpkit.ProtocolVersionV1))
		defer st.dispose()
		st.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "tool_call", "toolCallId": "tc-v1", "toolName": "edit_file", "kind": "edit", "status": "in_progress",
			"locations": []any{map[string]any{"path": "/repo/keep.go"}},
		})
		st.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "tool_call_update", "toolCallId": "tc-v1", "status": "in_progress",
			"locations": nil,
		})
		trackedAfterNull, trackedOK = st.tracker.Get("tc-v1")
		return pluginapi.EngineTurnResult{StopReason: "done"}, nil
	})
	h := plugintest.New(t, srv, plugintest.WithAllCapabilities())
	if _, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: presets.EngineAntigravity, Text: "go"}); err != nil {
		t.Fatalf("RunEngineTurn: %v", err)
	}
	if !trackedOK || len(trackedAfterNull.Locations) != 1 || trackedAfterNull.Locations[0].Path != "/repo/keep.go" {
		t.Fatalf("v1 null locations must NOT clear existing ToolCall locations, got ok=%v tc=%+v", trackedOK, trackedAfterNull)
	}

	// 2. 切模型后 ReconcileThinkingUpdateAfterModelChange：off 不得误升 low；high 在仅支持 low/medium 模型下安全降级至 medium。
	var (
		mu      sync.Mutex
		sentCfg []map[string]any
	)
	proc := newFakeACPProcess("/repo", func(msg map[string]any, emit func(any)) {
		if msg["method"] == "session/set_config_option" {
			params, _ := msg["params"].(map[string]any)
			mu.Lock()
			sentCfg = append(sentCfg, params)
			mu.Unlock()
			rawOpts := []any{
				map[string]any{"id": "model", "category": "model", "currentValue": params["value"]},
				map[string]any{
					"id": "thought_level", "category": "thought_level", "currentValue": "low",
					"options": []any{map[string]any{"value": "low"}, map[string]any{"value": "medium"}},
				},
			}
			go emit(map[string]any{"jsonrpc": "2.0", "id": msg["id"], "result": map[string]any{"configOptions": rawOpts}})
		}
	})
	rpc, _ := acpkit.NewRPCClient(acpkit.RPCClientOptions{Process: proc})
	defer rpc.Dispose("done", nil)
	conn, _ := acpkit.NewConnection(acpkit.ConnectionOptions{RPC: rpc})

	_, err := applySessionOptionsForPreset(context.Background(), applyOptionsInput{
		Preset: presets.Default(),
		Conn:   conn,
		SessionRes: &acpkit.SessionNewResult{
			SessionID: "s-off",
			ConfigOptions: []acpkit.ConfigOption{
				{ConfigID: "model", Category: "model", CurrentValue: "m1"},
				{ConfigID: "thought_level", Category: "thought_level", CurrentValue: "low", Options: []acpkit.ConfigOptionValue{{Value: "low"}, {Value: "medium"}}},
			},
		},
		ModelID:        "m2",
		ThinkingEffort: "off",
	})
	if err != nil {
		t.Fatalf("applySessionOptions off: %v", err)
	}
	mu.Lock()
	for _, c := range sentCfg {
		if c["configId"] == "thought_level" {
			mu.Unlock()
			t.Fatalf("ThinkingEffort=off must NEVER upgrade to low/medium when off unavailable, sent=%+v", c)
		}
	}
	sentCfg = nil
	mu.Unlock()

	_, err = applySessionOptionsForPreset(context.Background(), applyOptionsInput{
		Preset: presets.Default(),
		Conn:   conn,
		SessionRes: &acpkit.SessionNewResult{
			SessionID: "s-down",
			ConfigOptions: []acpkit.ConfigOption{
				{ConfigID: "model", Category: "model", CurrentValue: "m1"},
				{ConfigID: "thought_level", Category: "thought_level", CurrentValue: "low", Options: []acpkit.ConfigOptionValue{{Value: "low"}, {Value: "medium"}, {Value: "high"}}},
			},
		},
		ModelID:        "m2",
		ThinkingEffort: "high",
	})
	if err != nil {
		t.Fatalf("applySessionOptions downgrade: %v", err)
	}
	mu.Lock()
	var gotThinkVal string
	for _, c := range sentCfg {
		if c["configId"] == "thought_level" {
			b, _ := json.Marshal(c["value"])
			gotThinkVal = strings.Trim(string(b), `"`)
		}
	}
	mu.Unlock()
	if gotThinkVal != "medium" {
		t.Fatalf("expected high safely downgraded to medium after model change, got %q (sent=%+v)", gotThinkVal, sentCfg)
	}
}

func TestWave4AB2ACPv2RunPromptTurnACKAndSteerFastReject(t *testing.T) {
	ws := t.TempDir()
	promptEntered := make(chan struct{}, 2)
	releaseIdle := make(chan struct{})
	var releaseOnce sync.Once

	srv, plug, err := NewServer(Options{
		IdleTimeout: time.Minute,
		Resolve:     resolveOnlyAntigravity("fp-v2"),
		Spawn: func(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
			if len(spec.Args) == 1 && spec.Args[0] == "--version" {
				return newFakeOutputProcess("agy 1.6.5\n", "", nil), nil
			}
			return newFakeACPProcess(ws, func(msg map[string]any, emit func(any)) {
				rid := msg["id"]
				params, _ := msg["params"].(map[string]any)
				switch msg["method"] {
				case "initialize":
					go emit(map[string]any{
						"jsonrpc": "2.0", "id": rid,
						"result": map[string]any{
							"protocolVersion": 2,
							"capabilities":    map[string]any{"session": map[string]any{}},
						},
					})
				case "session/new":
					go emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"sessionId": "nat-v2-1"}})
				case "session/prompt":
					sid, _ := params["sessionId"].(string)
					isOneshot := spec.IsolatedTempDir
					go func() {
						// ACP v2：session/prompt 立即返回空 ACK {}，随后异步发内容块与 state_update(idle)。
						emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{}})
						if !isOneshot {
							select {
							case promptEntered <- struct{}{}:
							default:
							}
							<-releaseIdle
						}
						emit(map[string]any{
							"jsonrpc": "2.0", "method": "session/update",
							"params": map[string]any{
								"sessionId": sid,
								"update":    map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"text": "v2 streamed reply"}},
							},
						})
						emit(map[string]any{
							"jsonrpc": "2.0", "method": "session/update",
							"params": map[string]any{
								"sessionId": sid,
								"update": map[string]any{
									"sessionUpdate": "state_update",
									"state":         "idle",
									"stopReason":    "end_turn",
									"usage":         map[string]any{"inputTokens": 77, "outputTokens": 23},
								},
							},
						})
					}()
				}
			}), nil
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()

	h := plugintest.New(t, srv, plugintest.WithAllCapabilities(), plugintest.WithCWD(ws), plugintest.WithTimeout(8*time.Second))

	type outPair struct {
		res pluginapi.EngineTurnResult
		err error
	}
	doneCh := make(chan outPair, 1)
	go func() {
		res, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
			EngineID: presets.EngineAntigravity, SessionID: "s-v2", TurnID: "t-v2-1", CWD: ws, Text: "hello v2",
		})
		doneCh <- outPair{res: res, err: err}
	}()

	select {
	case <-promptEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for v2 session/prompt ACK")
	}

	// ACP v2 会话下 steerTurn 必须入口快拒，避免覆盖主回合 activeTurns[sid] 导致死锁。
	steerRes, steerErr := h.SteerEngineTurn(pluginapi.EngineTurnSteerRequest{
		EngineID: presets.EngineAntigravity, SessionID: "s-v2", TurnID: "t-v2-1", Text: "try steer",
	})
	if steerErr != nil || steerRes.Accepted {
		t.Fatalf("ACP v2 steerTurn must fast-reject Accepted=false, got err=%v res=%+v", steerErr, steerRes)
	}

	releaseOnce.Do(func() { close(releaseIdle) })
	out := <-doneCh
	if out.err != nil || out.res.StopReason != "done" || out.res.Text != "v2 streamed reply" || out.res.InputTokens != 77 || out.res.OutputTokens != 23 {
		t.Fatalf("ACP v2 turn must settle on state_update(idle) with full text+usage, got err=%v res=%+v", out.err, out.res)
	}

	// 同步验证 action=oneshot 经 RunPromptTurn 完整兼容 ACP v2 ACK + idle。
	oneRes, _, oneErr := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID: presets.EngineAntigravity, SessionID: "s-v2-one", TurnID: "t-v2-one", Action: "oneshot", Text: "summarize",
	})
	if oneErr != nil || oneRes.StopReason != "done" || oneRes.Text != "v2 streamed reply" || oneRes.InputTokens != 77 {
		t.Fatalf("ACP v2 oneshot failed: err=%v res=%+v", oneErr, oneRes)
	}
}

func TestWave4AB2NativeSystemPromptTurn2DeltaAndPostCompactReinject(t *testing.T) {
	ws := t.TempDir()
	var (
		mu          sync.Mutex
		sentPrompts []string
	)

	srv, plug, err := NewServer(Options{
		IdleTimeout: time.Minute,
		Resolve:     resolveOnlyAntigravity("fp-native-sys"),
		Spawn: func(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
			if len(spec.Args) == 1 && spec.Args[0] == "--version" {
				return newFakeOutputProcess("agy 1.6.5\n", "", nil), nil
			}
			return newFakeACPProcess(ws, func(msg map[string]any, emit func(any)) {
				rid := msg["id"]
				params, _ := msg["params"].(map[string]any)
				switch msg["method"] {
				case "initialize":
					go emit(map[string]any{
						"jsonrpc": "2.0", "id": rid,
						"result": map[string]any{
							"protocolVersion":   1,
							"agentCapabilities": map[string]any{"sessionCapabilities": map[string]any{"resume": map[string]any{}}},
							"_meta": map[string]any{
								"antigravity": map[string]any{
									"capabilities": map[string]any{"systemPrompt": map[string]any{"append": true}},
								},
							},
						},
					})
				case "session/new":
					go emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"sessionId": "nat-nsys-1"}})
				case "session/resume":
					go emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"sessionId": params["sessionId"]}})
				case "session/prompt":
					rawBlocks, _ := params["prompt"].([]any)
					var txt string
					for _, b := range rawBlocks {
						if m, ok := b.(map[string]any); ok && m["type"] == "text" {
							txt += m["text"].(string)
						}
					}
					mu.Lock()
					sentPrompts = append(sentPrompts, txt)
					mu.Unlock()
					go emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"stopReason": "end_turn"}})
				}
			}), nil
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()

	h := plugintest.New(t, srv, plugintest.WithAllCapabilities(), plugintest.WithCWD(ws), plugintest.WithTimeout(8*time.Second))

	runTurn := func(turnID, action, sys, text string) {
		t.Helper()
		res, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
			EngineID: presets.EngineAntigravity, SessionID: "s-nsys", TurnID: turnID, Action: action, CWD: ws,
			SystemPromptAppend: sys, Text: text,
		})
		if err != nil || res.StopReason != "done" {
			t.Fatalf("%s failed: err=%v res=%+v", turnID, err, res)
		}
	}

	runTurn("t1", "", "BASE_SYS", "m1")               // Turn 1: 原生 _meta，正文不重复
	runTurn("t2", "", "BASE_SYS", "m2")               // Turn 2: 未变，正文零重复
	runTurn("t3", "", "BASE_SYS\n\nPLAN_DELTA", "m3") // Turn 3: 仅注增量 PLAN_DELTA
	runTurn("tc", "compact", "BASE_SYS", "")          // /compact: 置 PendingCompactionReinject=true
	runTurn("t4", "", "BASE_SYS", "m4")               // Turn 4: 压缩后重注 BASE_SYS 并消费 PendingCompactionReinject
	runTurn("t5", "", "BASE_SYS", "m5")               // Turn 5: 重注已消费，不再重复注入

	mu.Lock()
	ps := append([]string(nil), sentPrompts...)
	mu.Unlock()
	if len(ps) != 6 {
		t.Fatalf("expected 6 prompts (5 turns + 1 compact), got %d: %q", len(ps), ps)
	}
	if strings.Contains(ps[0], "BASE_SYS") {
		t.Fatalf("turn 1 native systemPrompt must not duplicate in prompt text, got %q", ps[0])
	}
	if strings.Contains(ps[1], "BASE_SYS") {
		t.Fatalf("turn 2 unchanged systemPrompt must not duplicate, got %q", ps[1])
	}
	if !strings.Contains(ps[2], "PLAN_DELTA") || strings.Contains(ps[2], "BASE_SYS") {
		t.Fatalf("turn 3 must inject ONLY dynamic delta PLAN_DELTA, got %q", ps[2])
	}
	if ps[3] != "/compact" {
		t.Fatalf("compact prompt = %q, want /compact", ps[3])
	}
	if !strings.Contains(ps[4], "BASE_SYS") {
		t.Fatalf("turn 4 after /compact must reinject BASE_SYS, got %q", ps[4])
	}
	if strings.Contains(ps[5], "BASE_SYS") {
		t.Fatalf("turn 5 must not reinject after ConsumedReinject, got %q", ps[5])
	}
}

func TestWave4AB2QwenForceDefaultAndWarningKeyAndOpenCodeOwnerGuard(t *testing.T) {
	// 1. Qwen 在 ConfigOptions.CurrentValue=="default" 且 PermissionMode 为 "" 或 "ask" 时，仍跳过 PlanOrderedConfigUpdates 去重直发 set_config_option(mode, default)。
	var (
		mu       sync.Mutex
		modeSets []string
	)
	proc := newFakeACPProcess("/repo", func(msg map[string]any, emit func(any)) {
		if msg["method"] == "session/set_config_option" {
			params, _ := msg["params"].(map[string]any)
			if params["configId"] == "mode" {
				mu.Lock()
				modeSets = append(modeSets, params["value"].(string))
				mu.Unlock()
			}
			go emit(map[string]any{"jsonrpc": "2.0", "id": msg["id"], "result": map[string]any{"configOptions": []any{}}})
		}
	})
	rpc, _ := acpkit.NewRPCClient(acpkit.RPCClientOptions{Process: proc})
	defer rpc.Dispose("done", nil)
	conn, _ := acpkit.NewConnection(acpkit.ConnectionOptions{RPC: rpc})

	qwen, _ := presets.ByID(presets.EngineQwen)
	sessRes := &acpkit.SessionNewResult{
		SessionID: "q-cfg-1",
		ConfigOptions: []acpkit.ConfigOption{
			{ConfigID: "mode", Category: "mode", CurrentValue: "default", Options: []acpkit.ConfigOptionValue{{Value: "default"}, {Value: "plan"}}},
		},
	}
	for _, perm := range []string{"", "ask"} {
		if _, err := applySessionOptionsForPreset(context.Background(), applyOptionsInput{
			Preset: qwen, Conn: conn, SessionRes: sessRes, PermissionMode: perm,
		}); err != nil {
			t.Fatalf("qwen perm=%q failed: %v", perm, err)
		}
	}
	mu.Lock()
	if len(modeSets) != 2 || modeSets[0] != "default" || modeSets[1] != "default" {
		mu.Unlock()
		t.Fatalf("Qwen ForceExplicitDefaultOnAsk must bypass dedup for both '' and 'ask', got %v", modeSets)
	}
	mu.Unlock()

	// 2. Qwen user_question 带 warningText 时 answers 保持原始问题键名；res.Expired==true 返回 cancelled。
	var askPromptSeen string
	qReq := acpkit.PermissionRequest{
		ToolCall: &acpkit.ToolCall{
			ToolCallID: "uq-1",
			Meta:       map[string]any{"qwenInteractionKind": "user_question"},
			RawInput:   map[string]any{"questions": []any{map[string]any{"question": "Deploy env?", "options": []any{"staging", "prod"}}}},
		},
		Options: []acpkit.PermissionOption{{OptionID: "proceed_once", Kind: "allow_once"}},
	}
	outWarn, handled := presets.HandleQwenUserQuestion(context.Background(), &qwenTestActor{fn: func(r pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error) {
		askPromptSeen = r.Question
		return pluginsdk.AskHumanResult{Answered: true, Answer: "prod"}, nil
	}}, qReq, "WARN_BANNER")
	if !handled || outWarn.Outcome != "selected" || !strings.Contains(askPromptSeen, "WARN_BANNER") {
		t.Fatalf("expected warning displayed in AskHuman prompt, handled=%v out=%+v prompt=%q", handled, outWarn, askPromptSeen)
	}
	ansMap, _ := outWarn.ExtraFields["answers"].(map[string]any)
	if ansMap["Deploy env?"] != "prod" {
		t.Fatalf("answers key must stay raw question without warningText prefix, got %#v", ansMap)
	}
	outExp, _ := presets.HandleQwenUserQuestion(context.Background(), &qwenTestActor{fn: func(pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error) {
		return pluginsdk.AskHumanResult{Answered: true, Answer: "prod", Expired: true}, nil
	}}, qReq, "")
	if outExp.Outcome != "cancelled" {
		t.Fatalf("Expired AskHumanResult must return cancelled, got %+v", outExp)
	}

	// 3. OpenCode handleNotification 跨会话通知前置拦截（绝不误归属到当前会话）。
	srv := newParityTestServer(t, func(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
		oc, _ := presets.ByID(presets.EngineOpenCode)
		st := newTurnStreamState(ctx, run, oc, acpkit.ApprovalBridgeContext{})
		st.nativeSessionID = "sess-mine"
		defer st.dispose()
		st.handleNotification("opencode/session/child_update", json.RawMessage(`{"parentSessionId":"sess-other","childSessionId":"child-x","title":"Explorer","line":"leaked"}`))
		st.finishAll()
		return pluginapi.EngineTurnResult{StopReason: "done"}, nil
	})
	h := plugintest.New(t, srv, plugintest.WithAllCapabilities())
	_, evs, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: presets.EngineAntigravity, Text: "go"})
	if err != nil {
		t.Fatalf("RunEngineTurn: %v", err)
	}
	for _, ev := range evs {
		if strings.HasPrefix(ev.ToolCallID, "subagent-") {
			t.Fatalf("cross-session OpenCode child_update leaked into wrong session: %+v", ev)
		}
	}
}

type qwenTestActor struct {
	fn func(pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error)
}

func (a *qwenTestActor) Approve(context.Context, pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
	return pluginsdk.ApproveResult{Decision: pluginapi.ApproveDecisionAllowOnce}, nil
}

func (a *qwenTestActor) AskHuman(_ context.Context, req pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error) {
	return a.fn(req)
}
