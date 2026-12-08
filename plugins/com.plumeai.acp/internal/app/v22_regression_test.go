// v22_regression_test.go 覆盖 Plume v2.2 精修契约的核心回归用例：
// 1. EngineModelsRequest{Force:true} 穿透版本与模型缓存、原样冒泡真实错误、报错/空列表绝不写正缓存；
// 2. 严禁拿 context_estimate 冒充 InputTokens（仅透传真实 session/prompt Usage）；
// 3. 标准 5 态 PreImageState（present/missing/empty/deleted/unknown）file_will_write/file_changed 事件顺序与严格解码校验；
// 4. action=oneshot / action=fork / action=revert(CodeUnsupported) 动作路由与 state.sync(scope=sessionStore) 缓存清理。
package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func TestEngineModelsForceBypassReprobesCLIAndBubblesRealError(t *testing.T) {
	var (
		mu             sync.Mutex
		bufs           = make(map[string]*bytes.Buffer)
		seq            atomic.Int32
		versionSpawns  atomic.Int32
		discoverSpawns atomic.Int32
		cliVersion     = "agy 1.5.25"
		modelID        = "gemini-2.5-pro"
		failDiscovery  = false
		h              *plugintest.Harness
	)

	srv, plug, err := NewServer(Options{
		CommandsWait: 30 * time.Millisecond,
		UsageWait:    20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()

	emit := func(procID string, msg any) {
		raw, _ := json.Marshal(msg)
		raw = append(raw, '\n')
		_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{
			ProcID:     procID,
			Kind:       "stdout",
			DataBase64: base64.StdEncoding.EncodeToString(raw),
		})
	}

	h = plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithTimeout(8*time.Second),
		plugintest.WithProcessStdioHandler(func(_ context.Context, op string, raw json.RawMessage) (json.RawMessage, error) {
			marshal := func(v any) (json.RawMessage, error) {
				b, err := json.Marshal(v)
				return b, err
			}
			switch op {
			case "resolve":
				return marshal(map[string]any{"found": true, "path": "/bin/agy", "fingerprint": "fp-models", "platform": "darwin"})
			case "spawn":
				var req pluginsdk.ProcessSpawnRequest
				_ = json.Unmarshal(raw, &req)
				id := fmt.Sprintf("pm-%d", seq.Add(1))
				mu.Lock()
				bufs[id] = &bytes.Buffer{}
				ver := cliVersion
				mu.Unlock()
				if len(req.Args) == 1 && req.Args[0] == "--version" {
					versionSpawns.Add(1)
					go func() {
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "stdout", DataBase64: base64.StdEncoding.EncodeToString([]byte(ver + "\n"))})
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "exit", ExitCode: 0})
					}()
				} else {
					discoverSpawns.Add(1)
				}
				return marshal(pluginsdk.ProcessSpawnResult{ProcID: id, PID: int(seq.Load()), ResolvedCWD: "/tmp/iso"})
			case "write":
				var req struct {
					ProcID     string `json:"procId"`
					DataBase64 string `json:"dataBase64"`
				}
				_ = json.Unmarshal(raw, &req)
				data, _ := base64.StdEncoding.DecodeString(req.DataBase64)
				mu.Lock()
				buf := bufs[req.ProcID]
				buf.Write(data)
				var lines [][]byte
				for {
					idx := bytes.IndexByte(buf.Bytes(), '\n')
					if idx < 0 {
						break
					}
					lines = append(lines, append([]byte(nil), buf.Bytes()[:idx]...))
					buf.Next(idx + 1)
				}
				curModel := modelID
				shouldFail := failDiscovery
				mu.Unlock()
				for _, line := range lines {
					var msg map[string]any
					if json.Unmarshal(line, &msg) != nil {
						continue
					}
					rid := msg["id"]
					switch msg["method"] {
					case "initialize":
						go emit(req.ProcID, map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"protocolVersion": 1}})
					case "session/new":
						if shouldFail {
							go emit(req.ProcID, map[string]any{
								"jsonrpc": "2.0",
								"id":      rid,
								"error":   map[string]any{"code": -32001, "message": "AUTH_EXPIRED: please login again"},
							})
							continue
						}
						var cfgOpts []any
						if curModel != "" {
							cfgOpts = []any{
								map[string]any{
									"id": "model", "category": "model", "currentValue": curModel,
									"options": []any{map[string]any{"value": curModel, "name": curModel}},
								},
							}
						}
						go emit(req.ProcID, map[string]any{
							"jsonrpc": "2.0", "id": rid,
							"result": map[string]any{"sessionId": "disc-1", "configOptions": cfgOpts},
						})
					}
				}
				return marshal(pluginsdk.ProcessWriteResult{BytesWritten: len(data)})
			case "kill":
				return marshal(pluginsdk.ProcessKillResult{OK: true, Exited: true})
			default:
				return marshal(map[string]any{"ok": true})
			}
		}),
	)

	// 1. 首次非强刷探测写正缓存。
	resp1, err := h.ListEngineModels(antigravity.EngineID)
	if err != nil {
		t.Fatalf("first ListEngineModels: %v", err)
	}
	if len(resp1.Models) != 1 || resp1.Models[0].ModelID != "gemini-2.5-pro" {
		t.Fatalf("unexpected first models: %+v", resp1.Models)
	}
	if versionSpawns.Load() != 1 || discoverSpawns.Load() != 1 {
		t.Fatalf("expected 1 version + 1 discover spawn, got ver=%d disc=%d", versionSpawns.Load(), discoverSpawns.Load())
	}

	// 2. 第二次 Force=false 命中缓存（零新增探测进程）。
	resp2, err := h.ListEngineModels(antigravity.EngineID)
	if err != nil || len(resp2.Models) != 1 || resp2.Models[0].ModelID != "gemini-2.5-pro" {
		t.Fatalf("cached ListEngineModels failed: err=%v resp=%+v", err, resp2)
	}
	if versionSpawns.Load() != 1 || discoverSpawns.Load() != 1 {
		t.Fatalf("Force=false should hit cache, got ver=%d disc=%d", versionSpawns.Load(), discoverSpawns.Load())
	}

	// 3. Force=true 必须穿透版本缓存与模型缓存并实时重探 CLI 与模型。
	mu.Lock()
	cliVersion = "agy 1.5.26"
	modelID = "gemini-3-pro"
	mu.Unlock()

	host := plug.bridge.Host()
	if host == nil {
		t.Fatal("expected bound host after ListEngineModels")
	}
	resp3, err := plug.listModels(context.Background(), pluginapi.EngineModelsRequest{
		EngineID: antigravity.EngineID,
		Force:    true,
	}, host)
	if err != nil {
		t.Fatalf("Force=true listModels failed: %v", err)
	}
	if len(resp3.Models) != 1 || resp3.Models[0].ModelID != "gemini-3-pro" {
		t.Fatalf("expected refreshed model gemini-3-pro, got %+v", resp3.Models)
	}
	if versionSpawns.Load() != 2 || discoverSpawns.Load() != 2 {
		t.Fatalf("Force=true must re-probe CLI version and models, got ver=%d disc=%d", versionSpawns.Load(), discoverSpawns.Load())
	}

	// 4. Force=true 遇真实错误时必须原样冒泡给宿主，绝不吞错返回静默空列表。
	mu.Lock()
	failDiscovery = true
	mu.Unlock()
	_, err = plug.listModels(context.Background(), pluginapi.EngineModelsRequest{
		EngineID: antigravity.EngineID,
		Force:    true,
	}, host)
	if err == nil || !strings.Contains(err.Error(), "AUTH_EXPIRED") {
		t.Fatalf("Force=true must bubble real error verbatim, got err=%v", err)
	}
}

func TestEngineModelsEmptyListNeverWritesPositiveCache(t *testing.T) {
	var (
		mu             sync.Mutex
		bufs           = make(map[string]*bytes.Buffer)
		seq            atomic.Int32
		discoverSpawns atomic.Int32
		returnModel    = ""
		h              *plugintest.Harness
	)

	srv, plug, err := NewServer(Options{
		CommandsWait: 20 * time.Millisecond,
		UsageWait:    15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()

	emit := func(procID string, msg any) {
		raw, _ := json.Marshal(msg)
		raw = append(raw, '\n')
		_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{
			ProcID:     procID,
			Kind:       "stdout",
			DataBase64: base64.StdEncoding.EncodeToString(raw),
		})
	}

	h = plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithTimeout(8*time.Second),
		plugintest.WithProcessStdioHandler(func(_ context.Context, op string, raw json.RawMessage) (json.RawMessage, error) {
			marshal := func(v any) (json.RawMessage, error) {
				b, err := json.Marshal(v)
				return b, err
			}
			switch op {
			case "resolve":
				return marshal(map[string]any{"found": true, "path": "/bin/agy", "fingerprint": "fp-empty", "platform": "darwin"})
			case "spawn":
				var req pluginsdk.ProcessSpawnRequest
				_ = json.Unmarshal(raw, &req)
				id := fmt.Sprintf("pe-%d", seq.Add(1))
				mu.Lock()
				bufs[id] = &bytes.Buffer{}
				mu.Unlock()
				if len(req.Args) == 1 && req.Args[0] == "--version" {
					go func() {
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "stdout", DataBase64: base64.StdEncoding.EncodeToString([]byte("agy 1.5.25\n"))})
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "exit", ExitCode: 0})
					}()
				} else {
					discoverSpawns.Add(1)
				}
				return marshal(pluginsdk.ProcessSpawnResult{ProcID: id, PID: int(seq.Load()), ResolvedCWD: "/tmp/iso"})
			case "write":
				var req struct {
					ProcID     string `json:"procId"`
					DataBase64 string `json:"dataBase64"`
				}
				_ = json.Unmarshal(raw, &req)
				data, _ := base64.StdEncoding.DecodeString(req.DataBase64)
				mu.Lock()
				buf := bufs[req.ProcID]
				buf.Write(data)
				var lines [][]byte
				for {
					idx := bytes.IndexByte(buf.Bytes(), '\n')
					if idx < 0 {
						break
					}
					lines = append(lines, append([]byte(nil), buf.Bytes()[:idx]...))
					buf.Next(idx + 1)
				}
				m := returnModel
				mu.Unlock()
				for _, line := range lines {
					var msg map[string]any
					if json.Unmarshal(line, &msg) != nil {
						continue
					}
					rid := msg["id"]
					switch msg["method"] {
					case "initialize":
						go emit(req.ProcID, map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"protocolVersion": 1}})
					case "session/new":
						var cfgOpts []any
						if m != "" {
							cfgOpts = []any{
								map[string]any{
									"id": "model", "category": "model", "currentValue": m,
									"options": []any{map[string]any{"value": m, "name": m}},
								},
							}
						}
						go emit(req.ProcID, map[string]any{
							"jsonrpc": "2.0", "id": rid,
							"result": map[string]any{"sessionId": "disc-empty", "configOptions": cfgOpts},
						})
					}
				}
				return marshal(pluginsdk.ProcessWriteResult{BytesWritten: len(data)})
			case "kill":
				return marshal(pluginsdk.ProcessKillResult{OK: true, Exited: true})
			default:
				return marshal(map[string]any{"ok": true})
			}
		}),
	)

	// 1. 首次返回空模型列表 -> 绝不能写入内存或持久化正缓存。
	respEmpty, err := h.ListEngineModels(antigravity.EngineID)
	if err != nil {
		t.Fatalf("empty ListEngineModels: %v", err)
	}
	if len(respEmpty.Models) != 0 {
		t.Fatalf("expected 0 models initially, got %+v", respEmpty.Models)
	}
	if _, ok := plug.catalogCache.Peek(); ok {
		t.Fatal("empty model list must NOT populate in-memory positive cache")
	}
	if _, ok := h.StoreValue(antigravity.CatalogCacheStoreKey); ok {
		t.Fatal("empty model list must NOT persist positive catalog cache")
	}

	// 2. 下次非强刷调用仍须重新拉取并拿到恢复后的真实模型列表。
	mu.Lock()
	returnModel = "gemini-2.5-pro"
	mu.Unlock()
	respOk, err := h.ListEngineModels(antigravity.EngineID)
	if err != nil {
		t.Fatalf("recovered ListEngineModels: %v", err)
	}
	if len(respOk.Models) != 1 || respOk.Models[0].ModelID != "gemini-2.5-pro" {
		t.Fatalf("expected recovered model after uncached empty result, got %+v", respOk.Models)
	}
	if discoverSpawns.Load() != 2 {
		t.Fatalf("expected second call to re-fetch after empty list, discoverSpawns=%d", discoverSpawns.Load())
	}
}

func TestTurnResultNeverFakesInputTokensFromContextEstimate(t *testing.T) {
	workDir := t.TempDir()
	var (
		mu          sync.Mutex
		bufs        = make(map[string]*bytes.Buffer)
		seq         atomic.Int32
		returnUsage atomic.Bool
		h           *plugintest.Harness
	)

	srv, plug, err := NewServer(Options{IdleTimeout: time.Minute})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()

	emit := func(procID string, msg any) {
		raw, _ := json.Marshal(msg)
		raw = append(raw, '\n')
		_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{
			ProcID:     procID,
			Kind:       "stdout",
			DataBase64: base64.StdEncoding.EncodeToString(raw),
		})
	}

	h = plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithCWD(workDir),
		plugintest.WithSessionID("sess-usage"),
		plugintest.WithTimeout(8*time.Second),
		plugintest.WithProcessStdioHandler(func(_ context.Context, op string, raw json.RawMessage) (json.RawMessage, error) {
			marshal := func(v any) (json.RawMessage, error) {
				b, err := json.Marshal(v)
				return b, err
			}
			switch op {
			case "resolve":
				return marshal(map[string]any{"found": true, "path": "/bin/agy", "fingerprint": "fp-usage", "platform": "darwin"})
			case "spawn":
				var req pluginsdk.ProcessSpawnRequest
				_ = json.Unmarshal(raw, &req)
				id := fmt.Sprintf("pu-%d", seq.Add(1))
				mu.Lock()
				bufs[id] = &bytes.Buffer{}
				mu.Unlock()
				if len(req.Args) == 1 && req.Args[0] == "--version" {
					go func() {
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "stdout", DataBase64: base64.StdEncoding.EncodeToString([]byte("agy 1.5.25\n"))})
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "exit", ExitCode: 0})
					}()
				}
				return marshal(pluginsdk.ProcessSpawnResult{ProcID: id, PID: int(seq.Load()), ResolvedCWD: workDir})
			case "write":
				var req struct {
					ProcID     string `json:"procId"`
					DataBase64 string `json:"dataBase64"`
				}
				_ = json.Unmarshal(raw, &req)
				data, _ := base64.StdEncoding.DecodeString(req.DataBase64)
				mu.Lock()
				buf := bufs[req.ProcID]
				buf.Write(data)
				var lines [][]byte
				for {
					idx := bytes.IndexByte(buf.Bytes(), '\n')
					if idx < 0 {
						break
					}
					lines = append(lines, append([]byte(nil), buf.Bytes()[:idx]...))
					buf.Next(idx + 1)
				}
				mu.Unlock()
				for _, line := range lines {
					var msg map[string]any
					if json.Unmarshal(line, &msg) != nil {
						continue
					}
					rid := msg["id"]
					params, _ := msg["params"].(map[string]any)
					switch msg["method"] {
					case "initialize":
						go emit(req.ProcID, map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"protocolVersion": 1}})
					case "session/new":
						go emit(req.ProcID, map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"sessionId": "nat-usage-1"}})
					case "session/resume":
						go emit(req.ProcID, map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"sessionId": params["sessionId"]}})
					case "session/prompt":
						withRealUsage := returnUsage.Load()
						go func(rpcID any, realUsage bool) {
							emit(req.ProcID, map[string]any{
								"jsonrpc": "2.0", "method": "session/update",
								"params": map[string]any{
									"sessionId": "nat-usage-1",
									"update":    map[string]any{"sessionUpdate": "usage_update", "used": 4321, "size": 500000},
								},
							})
							emit(req.ProcID, map[string]any{
								"jsonrpc": "2.0", "method": "session/update",
								"params": map[string]any{
									"sessionId": "nat-usage-1",
									"update":    map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"text": "answer"}},
								},
							})
							resBody := map[string]any{"stopReason": "end_turn"}
							if realUsage {
								resBody["usage"] = map[string]any{
									"inputTokens":       1200,
									"outputTokens":      345,
									"cachedReadTokens":  800,
									"cachedWriteTokens": 50,
								}
							}
							emit(req.ProcID, map[string]any{"jsonrpc": "2.0", "id": rpcID, "result": resBody})
						}(rid, withRealUsage)
					}
				}
				return marshal(pluginsdk.ProcessWriteResult{BytesWritten: len(data)})
			case "kill":
				return marshal(pluginsdk.ProcessKillResult{OK: true, Exited: true})
			default:
				return marshal(map[string]any{"ok": true})
			}
		}),
	)

	// 1. 无真实 Usage 时：context_estimate 照常发射，InputTokens 等真实用量字段必须严格为 0！
	res1, evs1, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID:  antigravity.EngineID,
		SessionID: "sess-usage",
		TurnID:    "turn-no-usage",
		CWD:       workDir,
		Text:      "estimate only",
	})
	if err != nil || res1.StopReason != "done" {
		t.Fatalf("turn 1 failed: err=%v res=%+v", err, res1)
	}
	if res1.InputTokens != 0 || res1.OutputTokens != 0 || res1.CacheReadTokens != 0 || res1.CacheWriteTokens != 0 {
		t.Fatalf("MUST NOT fake InputTokens from context_estimate; got %+v", res1)
	}
	sawEstimate := false
	for _, ev := range evs1 {
		if ev.Kind == "context_estimate" && ev.UsedTokens == 4321 && ev.WindowTokens == 500000 {
			sawEstimate = true
		}
	}
	if !sawEstimate {
		t.Fatalf("expected context_estimate(4321/500000) event, got %+v", evs1)
	}

	// 2. 回传真实 Usage 时：如实透传真实 token 用量（而非 context_estimate 的 4321）。
	returnUsage.Store(true)
	res2, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID:  antigravity.EngineID,
		SessionID: "sess-usage",
		TurnID:    "turn-real-usage",
		CWD:       workDir,
		Text:      "with real usage",
	})
	if err != nil || res2.StopReason != "done" {
		t.Fatalf("turn 2 failed: err=%v res=%+v", err, res2)
	}
	if res2.InputTokens != 1200 || res2.OutputTokens != 345 || res2.CacheReadTokens != 800 || res2.CacheWriteTokens != 50 {
		t.Fatalf("expected exact real usage passthrough (1200/345/800/50), got %+v", res2)
	}
}

func TestPreImageFileEventsAllFiveStatesAndDecoderValidation(t *testing.T) {
	srv := newParityTestServer(t, func(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
		st := newTurnStreamState(ctx, run, antigravity.DefaultDialect, acpkit.PermissionEvalContext{})
		defer st.dispose()

		cases := []struct {
			id   string
			diff map[string]any
		}{
			{
				id:   "tc-present",
				diff: map[string]any{"type": "diff", "path": "/repo/present.go", "oldText": "old", "newText": "new"},
			},
			{
				id:   "tc-missing",
				diff: map[string]any{"type": "diff", "path": "/repo/missing.go", "oldText": nil, "newText": "created"},
			},
			{
				id:   "tc-empty",
				diff: map[string]any{"type": "diff", "path": "/repo/empty.go", "oldText": "", "newText": "filled"},
			},
			{
				id:   "tc-deleted",
				diff: map[string]any{"type": "diff", "path": "/repo/deleted.go", "oldText": "bye", "newText": "ignored", "deleted": true},
			},
			{
				id:   "tc-unknown",
				diff: map[string]any{"type": "diff", "path": "/repo/unknown.go", "newText": "partial"},
			},
		}
		for _, tc := range cases {
			st.handleSessionUpdate(acpkit.RawSessionUpdate{
				"sessionUpdate": "tool_call",
				"toolCallId":    tc.id,
				"toolName":      "replace_file_content",
				"kind":          "edit",
				"status":        "in_progress",
				"content":       []any{tc.diff},
			})
			st.handleSessionUpdate(acpkit.RawSessionUpdate{
				"sessionUpdate": "tool_call_update",
				"toolCallId":    tc.id,
				"status":        "completed",
			})
		}
		return pluginapi.EngineTurnResult{StopReason: "done"}, nil
	})

	h := plugintest.New(t, srv, plugintest.WithAllCapabilities())
	_, evs, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID:  antigravity.EngineID,
		SessionID: "sess-preimage",
		TurnID:    "turn-preimage",
		Text:      "mutate 5 files",
	})
	if err != nil {
		t.Fatalf("RunEngineTurn: %v", err)
	}

	want := map[string]pluginapi.EngineFilePreImageState{
		"/repo/present.go": pluginapi.EngineFilePreImagePresent,
		"/repo/missing.go": pluginapi.EngineFilePreImageMissing,
		"/repo/empty.go":   pluginapi.EngineFilePreImageEmpty,
		"/repo/deleted.go": pluginapi.EngineFilePreImageDeleted,
		"/repo/unknown.go": pluginapi.EngineFilePreImageUnknown,
	}
	wantID := map[string]string{
		"/repo/present.go": "tc-present",
		"/repo/missing.go": "tc-missing",
		"/repo/empty.go":   "tc-empty",
		"/repo/deleted.go": "tc-deleted",
		"/repo/unknown.go": "tc-unknown",
	}
	willWriteIdx := map[string]int{}
	changedEv := map[string]pluginapi.EngineTurnEvent{}
	doneIDByPath := map[string]string{}

	for i, ev := range evs {
		raw, err := json.Marshal(ev)
		if err != nil {
			t.Fatalf("marshal event #%d: %v", i, err)
		}
		if _, err := pluginapi.DecodeEngineTurnEvent(raw); err != nil {
			t.Fatalf("event #%d (%s) failed v2.2 DecodeEngineTurnEvent: %v", i, ev.Kind, err)
		}
		switch ev.Kind {
		case "file_will_write":
			willWriteIdx[ev.DiffPath] = i
			if ev.ToolCallID != wantID[ev.DiffPath] {
				t.Fatalf("file_will_write(%s) toolCallId=%q, want %q", ev.DiffPath, ev.ToolCallID, wantID[ev.DiffPath])
			}
			if ev.PreImageState != want[ev.DiffPath] {
				t.Fatalf("file_will_write(%s) state=%q, want %q", ev.DiffPath, ev.PreImageState, want[ev.DiffPath])
			}
		case "file_changed":
			wwIdx, ok := willWriteIdx[ev.DiffPath]
			if !ok || wwIdx >= i {
				t.Fatalf("file_will_write must precede file_changed for %s (ww=%v changed=%d)", ev.DiffPath, ok, i)
			}
			if ev.ToolCallID != wantID[ev.DiffPath] {
				t.Fatalf("file_changed(%s) toolCallId=%q, want %q", ev.DiffPath, ev.ToolCallID, wantID[ev.DiffPath])
			}
			changedEv[ev.DiffPath] = ev
		case "tool_done":
			if ev.DiffPath != "" {
				doneIDByPath[ev.DiffPath] = ev.ToolCallID
			}
		}
	}

	for p, wantState := range want {
		ev, ok := changedEv[p]
		if !ok {
			t.Fatalf("missing file_changed for %s", p)
		}
		if doneIDByPath[p] != ev.ToolCallID {
			t.Fatalf("file_changed(%s) toolCallId=%q must match tool_done toolCallId=%q", p, ev.ToolCallID, doneIDByPath[p])
		}
		if ev.PreImageState != wantState {
			t.Fatalf("file_changed(%s) state=%q, want %q", p, ev.PreImageState, wantState)
		}
		if wantState == pluginapi.EngineFilePreImageDeleted && ev.DiffNew != "" {
			t.Fatalf("deleted file_changed must have empty DiffNew, got %q", ev.DiffNew)
		}
	}
}

func TestActionOneshotForkRevertUnsupportedAndStateSync(t *testing.T) {
	workDir := t.TempDir()
	var (
		mu          sync.Mutex
		bufs        = make(map[string]*bytes.Buffer)
		seq         atomic.Int32
		oneshotCWDs []string
		h           *plugintest.Harness
	)

	srv, plug, err := NewServer(Options{IdleTimeout: time.Minute})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()

	emit := func(procID string, msg any) {
		raw, _ := json.Marshal(msg)
		raw = append(raw, '\n')
		_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{
			ProcID:     procID,
			Kind:       "stdout",
			DataBase64: base64.StdEncoding.EncodeToString(raw),
		})
	}

	h = plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithCWD(workDir),
		plugintest.WithSessionID("sess-main"),
		plugintest.WithTimeout(8*time.Second),
		plugintest.WithProcessStdioHandler(func(_ context.Context, op string, raw json.RawMessage) (json.RawMessage, error) {
			marshal := func(v any) (json.RawMessage, error) {
				b, err := json.Marshal(v)
				return b, err
			}
			switch op {
			case "resolve":
				return marshal(map[string]any{"found": true, "path": "/bin/agy", "fingerprint": "fp-act", "platform": "darwin"})
			case "spawn":
				var req pluginsdk.ProcessSpawnRequest
				_ = json.Unmarshal(raw, &req)
				id := fmt.Sprintf("pa-%d", seq.Add(1))
				mu.Lock()
				bufs[id] = &bytes.Buffer{}
				if req.TempDir && req.CWDMode == "isolated-empty" {
					oneshotCWDs = append(oneshotCWDs, req.CWDMode)
				}
				mu.Unlock()
				if len(req.Args) == 1 && req.Args[0] == "--version" {
					go func() {
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "stdout", DataBase64: base64.StdEncoding.EncodeToString([]byte("agy 1.5.25\n"))})
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "exit", ExitCode: 0})
					}()
				}
				return marshal(pluginsdk.ProcessSpawnResult{ProcID: id, PID: int(seq.Load()), ResolvedCWD: "/tmp/iso"})
			case "write":
				var req struct {
					ProcID     string `json:"procId"`
					DataBase64 string `json:"dataBase64"`
				}
				_ = json.Unmarshal(raw, &req)
				data, _ := base64.StdEncoding.DecodeString(req.DataBase64)
				mu.Lock()
				buf := bufs[req.ProcID]
				buf.Write(data)
				var lines [][]byte
				for {
					idx := bytes.IndexByte(buf.Bytes(), '\n')
					if idx < 0 {
						break
					}
					lines = append(lines, append([]byte(nil), buf.Bytes()[:idx]...))
					buf.Next(idx + 1)
				}
				mu.Unlock()
				for _, line := range lines {
					var msg map[string]any
					if json.Unmarshal(line, &msg) != nil {
						continue
					}
					rid := msg["id"]
					switch msg["method"] {
					case "initialize":
						go emit(req.ProcID, map[string]any{
							"jsonrpc": "2.0", "id": rid,
							"result": map[string]any{
								"protocolVersion": 1,
								"agentCapabilities": map[string]any{
									"sessionCapabilities": map[string]any{"resume": map[string]any{}, "fork": map[string]any{}},
								},
							},
						})
					case "session/new":
						go emit(req.ProcID, map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"sessionId": "nat-main-1"}})
					case "session/fork":
						go emit(req.ProcID, map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"sessionId": "nat-fork-2"}})
					case "session/prompt":
						go func(rpcID any) {
							emit(req.ProcID, map[string]any{
								"jsonrpc": "2.0", "method": "session/update",
								"params": map[string]any{
									"sessionId": "nat-main-1",
									"update":    map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"text": "oneshot reply"}},
								},
							})
							emit(req.ProcID, map[string]any{
								"jsonrpc": "2.0", "id": rpcID,
								"result": map[string]any{
									"stopReason": "end_turn",
									"usage":      map[string]any{"inputTokens": 42, "outputTokens": 11},
								},
							})
						}(rid)
					}
				}
				return marshal(pluginsdk.ProcessWriteResult{BytesWritten: len(data)})
			case "kill":
				return marshal(pluginsdk.ProcessKillResult{OK: true, Exited: true})
			default:
				return marshal(map[string]any{"ok": true})
			}
		}),
	)

	// 1. action="oneshot"：隔离临时目录运行、流式文本、透传真实 Usage、绝不写 session_store。
	oneRes, oneEvs, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID:  antigravity.EngineID,
		SessionID: "sess-oneshot",
		TurnID:    "turn-oneshot",
		Action:    "oneshot",
		Text:      "Summarize in one sentence",
	})
	if err != nil || oneRes.StopReason != "done" || oneRes.Text != "oneshot reply" {
		t.Fatalf("action=oneshot failed: err=%v res=%+v", err, oneRes)
	}
	if oneRes.InputTokens != 42 || oneRes.OutputTokens != 11 {
		t.Fatalf("expected oneshot real usage 42/11, got %+v", oneRes)
	}
	if _, persisted := h.SessionStoreValue("sess-oneshot", SessionKeyACPSession); persisted {
		t.Fatal("action=oneshot must NOT persist session_store state")
	}
	sawTextEv := false
	for _, ev := range oneEvs {
		if ev.Kind == "text" && ev.Text == "oneshot reply" {
			sawTextEv = true
		}
	}
	if !sawTextEv {
		t.Fatalf("expected streamed text event for action=oneshot, got %+v", oneEvs)
	}
	mu.Lock()
	if len(oneshotCWDs) == 0 {
		mu.Unlock()
		t.Fatal("expected action=oneshot to spawn with isolated tempDir placeholder")
	}
	mu.Unlock()

	// 2. action="revert"：明确返回 pluginapi.CodeUnsupported。
	_, _, revErr := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID:  antigravity.EngineID,
		SessionID: "sess-main",
		TurnID:    "turn-revert",
		Action:    "revert",
	})
	var perr *pluginapi.Error
	if !errors.As(revErr, &perr) || perr.Code != pluginapi.CodeUnsupported {
		t.Fatalf("expected action=revert to return CodeUnsupported, got %v", revErr)
	}

	// 3. 标准回合 + action="fork" 通过 engine.turn_start 路由落地分叉并绑定目标会话。
	mainRes, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID:  antigravity.EngineID,
		SessionID: "sess-main",
		TurnID:    "turn-main-1",
		CWD:       workDir,
		Text:      "hello main",
	})
	if err != nil || mainRes.StopReason != "done" {
		t.Fatalf("main turn failed: err=%v res=%+v", err, mainRes)
	}
	forkRes, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID:        antigravity.EngineID,
		SessionID:       "sess-forked",
		SourceSessionID: "sess-main",
		TurnID:          "turn-fork-1",
		Action:          "fork",
		CWD:             workDir,
		KeepTurns:       1,
	})
	if err != nil || forkRes.StopReason != "done" {
		t.Fatalf("action=fork failed: err=%v res=%+v", err, forkRes)
	}
	rawFork, ok := h.SessionStoreValue("sess-forked", SessionKeyACPSession)
	if !ok || !strings.Contains(string(rawFork), `"nativeSessionId":"nat-fork-2"`) {
		t.Fatalf("expected sess-forked bound to nat-fork-2, got ok=%v raw=%s", ok, string(rawFork))
	}

	// 4. state.sync(scope=sessionStore) 必须清理内存会话绑定缓存。
	if _, cached := plug.sessionStore.Cached("sess-forked"); !cached {
		t.Fatal("expected sess-forked cached in sessionStore before state.sync")
	}
	if err := h.EmitStateSync(pluginapi.StateSyncBody{
		Scope:     "sessionStore",
		SessionID: "sess-forked",
		Data:      json.RawMessage(`{"key":"acp_session","found":false}`),
	}); err != nil {
		t.Fatalf("EmitStateSync: %v", err)
	}
	waitCondition(t, 2*time.Second, func() bool {
		_, cached := plug.sessionStore.Cached("sess-forked")
		return !cached
	}, "state.sync(scope=sessionStore) evicted cached session binding")
}
