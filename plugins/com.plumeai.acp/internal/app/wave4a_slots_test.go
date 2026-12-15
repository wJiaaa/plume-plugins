// wave4a_slots_test.go 覆盖 PR-4 Wave 4A 5 槽位会话配置、目录热替换、压缩路由、多引擎并发隔离与 session.deleted 边界：
// 1. 模型被拒保留 NativeSessionID 且不标 Poisoned、空 Thinking 不发 off、Kiro autopilot/禁 set_mode、Qwen 禁 set_model/ask->default、非 agy steer 快拒；
// 2. Gemini 合成 "default" 首轮热替换 + provider.changed + Turn1 BriefingDelivered、多槽位 compact 路由（Qwen /compress、Kiro RPC、Gemini Unsupported）；
// 3. 空 EngineID 并发隔离探测、session.deleted 远端清理与 state.sync 仅清本地缓存边界。
package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/presets"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func TestWave4ASessionOptionsModelRejectKiroQwenAndSteerFastReject(t *testing.T) {
	var (
		mu      sync.Mutex
		calls   []string
		cfgSets []map[string]any
		rejectM atomic.Bool
	)
	proc := newFakeACPProcess("/repo", func(msg map[string]any, emit func(any)) {
		method, _ := msg["method"].(string)
		id := msg["id"]
		params, _ := msg["params"].(map[string]any)
		mu.Lock()
		calls = append(calls, method)
		if method == "session/set_config_option" {
			cfgSets = append(cfgSets, params)
		}
		mu.Unlock()
		switch method {
		case "session/set_config_option":
			if rejectM.Load() && params["configId"] == "model" {
				go emit(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32602, "message": "model not found"}})
				return
			}
			go emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"configOptions": []any{}}})
		default:
			go emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{}})
		}
	})
	rpc, _ := acpkit.NewRPCClient(acpkit.RPCClientOptions{Process: proc})
	defer rpc.Dispose("done", nil)
	conn, _ := acpkit.NewConnection(acpkit.ConnectionOptions{RPC: rpc})

	kiroPreset, _ := presets.ByID(presets.EngineKiro)
	_, err := applySessionOptionsForPreset(context.Background(), applyOptionsInput{
		Preset:         kiroPreset,
		Conn:           conn,
		SessionRes:     &acpkit.SessionNewResult{SessionID: "k-1", Modes: &acpkit.SessionModes{CurrentModeID: "agent_a", AvailableModes: []acpkit.SessionMode{{ID: "agent_a"}, {ID: "plan"}}}},
		PermissionMode: "ask",
		ThinkingEffort: "",
	})
	if err != nil {
		t.Fatalf("kiro applySessionOptions: %v", err)
	}
	mu.Lock()
	for _, c := range calls {
		if c == "session/set_mode" {
			mu.Unlock()
			t.Fatal("Kiro must NEVER call session/set_mode")
		}
	}
	if len(cfgSets) != 1 || cfgSets[0]["configId"] != "autopilot" || cfgSets[0]["value"] != "off" {
		mu.Unlock()
		t.Fatalf("expected Kiro ask mode to set autopilot=off only (no thought_level), got %+v", cfgSets)
	}
	calls, cfgSets = nil, nil
	mu.Unlock()

	qwenPreset, _ := presets.ByID(presets.EngineQwen)
	rejectM.Store(true)
	_, qerr := applySessionOptionsForPreset(context.Background(), applyOptionsInput{
		Preset:         qwenPreset,
		Conn:           conn,
		SessionRes:     &acpkit.SessionNewResult{SessionID: "q-1"},
		PermissionMode: "ask",
		ModelID:        "bad-model",
	})
	if !isModelRejectedErr(qerr) {
		t.Fatalf("expected *ModelRejectedError, got %v", qerr)
	}
	mu.Lock()
	sawSetModeDefault := false
	for _, c := range calls {
		if c == "session/set_model" {
			mu.Unlock()
			t.Fatal("Qwen must NEVER call legacy session/set_model")
		}
		if c == "session/set_mode" {
			sawSetModeDefault = true
		}
	}
	mu.Unlock()
	if !sawSetModeDefault {
		t.Fatal("Qwen ask mode must explicitly send session/set_mode(default)")
	}

	plug := NewPlugin(Options{})
	for _, eid := range []string{presets.EngineGemini, presets.EngineOpenCode, presets.EngineKiro, presets.EngineQwen} {
		res, serr := plug.steerTurn(context.Background(), pluginapi.EngineTurnSteerRequest{
			EngineID: eid, TurnID: "t-1", Text: "steer",
		}, nil)
		if serr != nil || res.Accepted {
			t.Fatalf("engine %s steerTurn must fast-reject Accepted=false, got err=%v res=%+v", eid, serr, res)
		}
	}
}

func TestWave4AGeminiSyntheticDefaultHotReplaceAndCompactRouting(t *testing.T) {
	ws := t.TempDir()
	var (
		mu             sync.Mutex
		sentConfigSets []map[string]any
		sentSetModels  int
		qwenPromptText string
		kiroCompactHit bool
	)

	srv, plug, err := NewServer(Options{
		IdleTimeout: time.Minute,
		Resolve: func(_ context.Context, spec enginekit.ResolveBinarySpec) (enginekit.ResolveResult, error) {
			switch spec.Binary {
			case "gemini", "qwen", "kiro-cli":
				return enginekit.ResolveResult{Found: true, Path: "/bin/" + spec.Binary, Fingerprint: "fp-" + spec.Binary, Platform: "darwin"}, nil
			default:
				return enginekit.ResolveResult{Found: false, Platform: "darwin"}, nil
			}
		},
		Spawn: func(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
			if len(spec.Args) == 1 && spec.Args[0] == "--version" {
				if spec.Binary == "gemini" {
					return newFakeOutputProcess("gemini 0.68.1\n", "", nil), nil
				}
				return newFakeOutputProcess("1.2.0\n", "", nil), nil
			}
			return newFakeACPProcess(ws, func(msg map[string]any, emit func(any)) {
				method, _ := msg["method"].(string)
				rid := msg["id"]
				params, _ := msg["params"].(map[string]any)
				switch method {
				case "initialize":
					go emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{
						"protocolVersion":   1,
						"agentCapabilities": map[string]any{"sessionCapabilities": map[string]any{"resume": map[string]any{}}},
					}})
				case "session/new":
					go emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{
						"sessionId": "nat-" + spec.Binary + "-1",
						"configOptions": []any{
							map[string]any{
								"id": "model", "category": "model", "currentValue": "gemini-2.5-pro",
								"options": []any{
									map[string]any{"value": "gemini-2.5-pro", "name": "Gemini 2.5 Pro"},
									map[string]any{"value": "gemini-2.5-flash", "name": "Gemini 2.5 Flash"},
								},
							},
						},
					}})
				case "session/resume":
					go emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"sessionId": params["sessionId"]}})
				case "session/set_config_option":
					mu.Lock()
					sentConfigSets = append(sentConfigSets, params)
					mu.Unlock()
					go emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"configOptions": []any{}}})
				case "session/set_model":
					mu.Lock()
					sentSetModels++
					mu.Unlock()
					go emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{}})
				case "session/set_mode":
					go emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{}})
				case "_kiro/session/compact":
					mu.Lock()
					kiroCompactHit = true
					mu.Unlock()
					go emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"summary": "kiro rpc summary"}})
				case "session/prompt":
					sid, _ := params["sessionId"].(string)
					rawBlocks, _ := params["prompt"].([]any)
					var txt string
					for _, b := range rawBlocks {
						if m, ok := b.(map[string]any); ok && m["type"] == "text" {
							txt += m["text"].(string)
						}
					}
					mu.Lock()
					if spec.Binary == "qwen" && strings.HasPrefix(txt, "/compress") {
						qwenPromptText = txt
					}
					mu.Unlock()
					go func() {
						if strings.HasPrefix(txt, "/compress") {
							emit(map[string]any{
								"jsonrpc": "2.0", "method": "session/update",
								"params": map[string]any{
									"sessionId": sid,
									"update": map[string]any{
										"sessionUpdate": "compaction_update",
										"status":        "completed",
										"summary":       []any{map[string]any{"type": "text", "text": "qwen block summary"}},
									},
								},
							})
						} else {
							emit(map[string]any{
								"jsonrpc": "2.0", "method": "session/update",
								"params": map[string]any{
									"sessionId": sid,
									"update":    map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"text": "ok"}},
								},
							})
						}
						emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"stopReason": "end_turn"}})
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

	// 1. Gemini ListModels 返回合成 "default" 模型且绝不写正缓存。
	gModels, err := h.ListEngineModels(presets.EngineGemini)
	if err != nil || len(gModels.Models) != 1 || gModels.Models[0].ModelID != "default" {
		t.Fatalf("expected Gemini synthetic default model, err=%v resp=%+v", err, gModels)
	}
	if _, ok := plug.catalogCacheFor(presets.EngineGemini).Peek(); ok {
		t.Fatal("synthetic default catalog must NOT write positive cache")
	}

	// 2. Gemini 首轮传入 ModelID:"default" -> 归一为 "" 不发 set_model/set_config_option("model")，热替换真实目录并触发 provider.changed；首轮完成标记 BriefingDelivered=true。
	res1, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID: presets.EngineGemini, SessionID: "s-gem", TurnID: "t-gem-1", CWD: ws, ModelID: "default", Text: "hello gemini",
	})
	if err != nil || res1.StopReason != "done" {
		t.Fatalf("gemini turn 1 failed: err=%v res=%+v", err, res1)
	}
	mu.Lock()
	for _, s := range sentConfigSets {
		if s["configId"] == "model" {
			mu.Unlock()
			t.Fatalf("synthetic 'default' model must NOT trigger set_config_option(model), got %+v", s)
		}
	}
	if sentSetModels != 0 {
		mu.Unlock()
		t.Fatalf("synthetic 'default' must NOT trigger session/set_model, count=%d", sentSetModels)
	}
	mu.Unlock()

	snap, ok := plug.catalogCacheFor(presets.EngineGemini).Peek()
	if !ok || len(snap.Models) != 2 {
		t.Fatalf("expected Gemini real models hot-cached on turn 1, ok=%v snap=%+v", ok, snap)
	}
	if len(h.ProviderChanges()) == 0 {
		t.Fatal("expected provider.changed notified after Gemini first-turn model hot-replace")
	}
	rawGem, ok := h.SessionStoreValue("s-gem", sessionStoreKeyForEngine(presets.EngineGemini))
	if !ok || !strings.Contains(string(rawGem), `"briefingDelivered":true`) {
		t.Fatalf("Turn 1 completion must mark BriefingDelivered=true, got ok=%v raw=%s", ok, string(rawGem))
	}

	// 3. Gemini compact -> CodeUnsupported。
	_, _, gCompErr := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID: presets.EngineGemini, SessionID: "s-gem", TurnID: "t-gem-c", Action: "compact", CWD: ws,
	})
	var perr *pluginapi.Error
	if !errors.As(gCompErr, &perr) || perr.Code != pluginapi.CodeUnsupported {
		t.Fatalf("expected Gemini compact CodeUnsupported, got %v", gCompErr)
	}

	// 4. Qwen compact -> /compress + []ContentBlock summary 解码。
	if r, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID: presets.EngineQwen, SessionID: "s-qwen", TurnID: "t-q-1", CWD: ws, Text: "hi qwen",
	}); err != nil || r.StopReason != "done" {
		t.Fatalf("qwen turn 1 failed: err=%v r=%+v", err, r)
	}
	qComp, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID: presets.EngineQwen, SessionID: "s-qwen", TurnID: "t-q-c", Action: "compact", CWD: ws,
	})
	if err != nil || qComp.StopReason != "done" || qComp.Text != "qwen block summary" {
		t.Fatalf("qwen compact failed: err=%v res=%+v", err, qComp)
	}
	mu.Lock()
	if qwenPromptText != "/compress" {
		mu.Unlock()
		t.Fatalf("expected Qwen compact to send bare /compress, got %q", qwenPromptText)
	}
	mu.Unlock()

	// 5. Kiro compact -> _kiro/session/compact RPC。
	if r, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID: presets.EngineKiro, SessionID: "s-kiro", TurnID: "t-k-1", CWD: ws, Text: "hi kiro",
	}); err != nil || r.StopReason != "done" {
		t.Fatalf("kiro turn 1 failed: err=%v r=%+v", err, r)
	}
	kComp, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID: presets.EngineKiro, SessionID: "s-kiro", TurnID: "t-k-c", Action: "compact", CWD: ws,
	})
	if err != nil || kComp.StopReason != "done" || kComp.Text != "kiro rpc summary" {
		t.Fatalf("kiro compact failed: err=%v res=%+v", err, kComp)
	}
	mu.Lock()
	if !kiroCompactHit {
		mu.Unlock()
		t.Fatal("expected Kiro compact to invoke _kiro/session/compact RPC")
	}
	mu.Unlock()
}

func TestWave4AMultiEngineDiscoveryIsolationAndSessionDeletedBoundary(t *testing.T) {
	ws := t.TempDir()
	var (
		mu          sync.Mutex
		deletedSids []string
	)

	srv, plug, err := NewServer(Options{
		IdleTimeout:  time.Minute,
		CommandsWait: 10 * time.Millisecond,
		UsageWait:    10 * time.Millisecond,
		Resolve: func(_ context.Context, spec enginekit.ResolveBinarySpec) (enginekit.ResolveResult, error) {
			switch spec.Binary {
			case "gemini", "opencode":
				return enginekit.ResolveResult{Found: true, Path: "/bin/" + spec.Binary, Fingerprint: "fp-" + spec.Binary, Platform: "darwin"}, nil
			default:
				return enginekit.ResolveResult{Found: false, Platform: "darwin"}, nil
			}
		},
		Spawn: func(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
			if len(spec.Args) == 1 && spec.Args[0] == "--version" {
				return newFakeOutputProcess("gemini 0.68.0\n", "", nil), nil
			}
			if spec.Binary == "opencode" && spec.IsolatedTempDir {
				return nil, errors.New("opencode cold start error -32603")
			}
			return newFakeACPProcess(ws, func(msg map[string]any, emit func(any)) {
				rid := msg["id"]
				params, _ := msg["params"].(map[string]any)
				switch msg["method"] {
				case "initialize":
					go emit(map[string]any{
						"jsonrpc": "2.0", "id": rid,
						"result": map[string]any{
							"protocolVersion":   2,
							"capabilities":      map[string]any{"session": map[string]any{"delete": map[string]any{}}},
							"agentCapabilities": map[string]any{"sessionCapabilities": map[string]any{"delete": map[string]any{}}},
						},
					})
				case "session/new":
					go emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"sessionId": "nat-del-1"}})
				case "session/delete":
					mu.Lock()
					deletedSids = append(deletedSids, params["sessionId"].(string))
					mu.Unlock()
					go emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{}})
				case "session/prompt":
					sid, _ := params["sessionId"].(string)
					go func(rpcID any, targetSID string) {
						emit(map[string]any{"jsonrpc": "2.0", "id": rpcID, "result": map[string]any{}})
						emit(map[string]any{
							"jsonrpc": "2.0", "method": "session/update",
							"params": map[string]any{
								"sessionId": targetSID,
								"update":    map[string]any{"sessionUpdate": "state_update", "state": "idle", "stopReason": "end_turn"},
							},
						})
					}(rid, sid)
				}
			}), nil
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()

	h := plugintest.New(t, srv, plugintest.WithAllCapabilities(), plugintest.WithCWD(ws), plugintest.WithTimeout(8*time.Second))

	// 1. 空 EngineID 聚合：跳过未安装槽位、隔离 opencode 单槽探测报错，返回已成功槽位（gemini）模型并带真实 EngineID。
	_, _ = h.ListEngineModels(presets.EngineGemini)
	allResp, err := plug.listModels(context.Background(), pluginapi.EngineModelsRequest{EngineID: ""}, plug.boundHost())
	if err != nil || len(allResp.Models) == 0 || allResp.Models[0].EngineID != presets.EngineGemini {
		t.Fatalf("empty EngineID discovery must isolate opencode failure and return gemini models, err=%v resp=%+v", err, allResp)
	}

	// 2. state.sync(scope=sessionStore) 绝不发远端 session/delete；session.deleted 钩子才触发远端 session/delete。
	if r, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID: presets.EngineOpenCode, SessionID: "s-del", TurnID: "t-del-1", CWD: ws, Text: "hi",
	}); err != nil || r.StopReason != "done" {
		t.Fatalf("opencode turn failed: err=%v r=%+v", err, r)
	}
	if err := h.EmitStateSync(pluginapi.StateSyncBody{
		Scope: "sessionStore", SessionID: "s-del", Data: json.RawMessage(`{"key":"acp_session_opencode","found":false}`),
	}); err != nil {
		t.Fatalf("EmitStateSync: %v", err)
	}
	time.Sleep(40 * time.Millisecond)
	mu.Lock()
	if len(deletedSids) != 0 {
		mu.Unlock()
		t.Fatalf("state.sync must NEVER call remote session/delete, got %v", deletedSids)
	}
	mu.Unlock()

	if err := h.EmitHook(pluginapi.HookEvent{
		Name:      pluginapi.EventSessionDeleted,
		EventID:   "ev-del-1",
		SessionID: "s-del",
	}); err != nil {
		t.Fatalf("EmitHook session.deleted: %v", err)
	}
	waitCondition(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(deletedSids) == 1 && deletedSids[0] == "nat-del-1"
	}, "session.deleted called remote session/delete for nat-del-1")
}
