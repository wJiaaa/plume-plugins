// pr2_plugin_test.go 验证 PR-2/PR-5 插件层第三方配额隐藏、版本号、engine.ext.v1 握手、按目录技能与原生 fork/revert 端到端接线。
package plugin

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/engine"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func TestPR2RailMeterThirdPartyToggleAndVersion(t *testing.T) {
	if PluginVersion != "0.1.0" {
		t.Fatalf("expected PluginVersion=0.1.0, got %q", PluginVersion)
	}
	snap := &protocol.AccountRateLimitSnapshot{
		Primary: &protocol.AccountRateLimitWindow{UsedPercent: 20},
	}
	hidden := BuildRailMeterDocument(RailMeterInput{
		Locale:       "zh-CN",
		Snapshot:     snap,
		IsThirdParty: true,
	})
	if len(hidden.Nodes) != 0 {
		t.Fatalf("expected empty rail_meter nodes when IsThirdParty=true, got %d", len(hidden.Nodes))
	}
	visible := BuildRailMeterDocument(RailMeterInput{
		Locale:       "zh-CN",
		Snapshot:     snap,
		IsThirdParty: false,
	})
	if len(visible.Nodes) == 0 {
		t.Fatalf("expected visible rail_meter nodes when IsThirdParty=false with valid snapshot")
	}
}

func TestPR5PluginExtV1HandshakeCWDCommandsAndBranchActions(t *testing.T) {
	rt := newFakeCodexRuntime()
	var (
		mu              sync.Mutex
		gotSkillsCWDs   []string
		gotWritableRoot []string
		serverTurns     = []map[string]any{{"id": "ct-1", "status": "completed"}, {"id": "ct-2", "status": "completed"}}
	)
	rt.onFrame = func(procID, method string, id any, params map[string]any) bool {
		switch method {
		case protocol.MethodSkillsList:
			if cwds, ok := params["cwds"].([]any); ok && len(cwds) > 0 {
				if c, ok := cwds[0].(string); ok {
					mu.Lock()
					gotSkillsCWDs = append(gotSkillsCWDs, c)
					mu.Unlock()
					if c == "/ws/proj-x" {
						rt.emitJSON(procID, map[string]any{
							"id": id,
							"result": map[string]any{
								"data": []any{map[string]any{"cwd": c, "skills": []any{map[string]any{"name": "proj-x-skill", "description": "Local X", "enabled": true}}}},
							},
						})
						return true
					}
				}
			}
		case protocol.MethodTurnStart:
			if sp, ok := params["sandboxPolicy"].(map[string]any); ok {
				if roots, ok := sp["writableRoots"].([]any); ok {
					mu.Lock()
					for _, r := range roots {
						if s, ok := r.(string); ok {
							gotWritableRoot = append(gotWritableRoot, s)
						}
					}
					mu.Unlock()
				}
			}
			rt.mu.Lock()
			rt.nextTurn++
			ctid := "ct-" + string(rune('0'+rt.nextTurn))
			rt.mu.Unlock()
			rt.emitJSON(procID, map[string]any{"id": id, "result": map[string]any{"turn": map[string]any{"id": ctid}}})
			rt.emitJSON(procID, map[string]any{"method": "turn/started", "params": map[string]any{"threadId": "thr-e2e", "turn": map[string]any{"id": ctid}}})
			rt.emitJSON(procID, map[string]any{"method": "warning", "params": map[string]any{"threadId": "thr-e2e", "turnId": ctid, "message": "upstream notice"}})
			rt.emitJSON(procID, map[string]any{"method": "item/agentMessage/delta", "params": map[string]any{"threadId": "thr-e2e", "turnId": ctid, "itemId": "m-" + ctid, "delta": "ok"}})
			rt.emitJSON(procID, map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": "thr-e2e", "turn": map[string]any{"id": ctid, "status": "completed"}}})
			return true
		case protocol.MethodThreadTurnsList:
			mu.Lock()
			turnsCopy := append([]map[string]any(nil), serverTurns...)
			mu.Unlock()
			rt.emitJSON(procID, map[string]any{"id": id, "result": map[string]any{"data": turnsCopy}})
			return true
		case protocol.MethodThreadFork:
			rt.emitJSON(procID, map[string]any{"id": id, "result": map[string]any{"thread": map[string]any{"id": "thr-forked-e2e"}, "model": "gpt-5-codex"}})
			return true
		case protocol.MethodThreadRevert:
			mu.Lock()
			serverTurns = serverTurns[:1]
			mu.Unlock()
			rt.emitJSON(procID, map[string]any{"id": id, "result": map[string]any{}})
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
	hello := h.Hello()
	if hello.PluginVersion != "0.1.0" {
		t.Fatalf("expected Hello.PluginVersion=0.1.0, got %q", hello.PluginVersion)
	}
	if !slices.Contains(hello.Features, pluginapi.FeatureEngineExtV1) {
		t.Fatalf("expected FeatureEngineExtV1 in Hello.Features, got %v", hello.Features)
	}

	// 验证按目录 engine.models(cwd) 斜杠命令接线。
	modelsResp, err := p.handleListModels(context.Background(), pluginapi.EngineModelsRequest{EngineID: EngineID, CWD: "/ws/proj-x"}, nil)
	if err != nil || len(modelsResp.Commands) != 1 || modelsResp.Commands[0].Name != "proj-x-skill" {
		t.Fatalf("handleListModels(CWD) failed: resp=%+v err=%v", modelsResp, err)
	}
	mu.Lock()
	if len(gotSkillsCWDs) != 1 || gotSkillsCWDs[0] != "/ws/proj-x" {
		mu.Unlock()
		t.Fatalf("expected skills/list cwds=[/ws/proj-x], got %+v", gotSkillsCWDs)
	}
	mu.Unlock()

	// 验证 ExtraRoots + warning 流式事件 + SDKTurnRun.SessionStoreFor 跨会话 fork + 原地 revert。
	for i := 1; i <= 2; i++ {
		res, evs, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
			TurnID: "turn-" + string(rune('0'+i)), SessionID: "sess-src", EngineID: EngineID, ModelID: "gpt-5-codex",
			Text: "hello", CWD: "/ws/proj-x", ExtraRoots: []string{"/extra/shared"},
		})
		if err != nil || res.StopReason != "done" {
			t.Fatalf("turn %d failed: res=%+v err=%v", i, res, err)
		}
		foundWarn := false
		for _, ev := range evs {
			if ev.Kind == "warning" && ev.Text == "upstream notice" {
				foundWarn = true
			}
		}
		if !foundWarn {
			t.Fatalf("turn %d missing warning event: %+v", i, evs)
		}
	}
	mu.Lock()
	if len(gotWritableRoot) == 0 || gotWritableRoot[0] != "/extra/shared" {
		mu.Unlock()
		t.Fatalf("expected ExtraRoots forwarded to sandboxPolicy.writableRoots, got %+v", gotWritableRoot)
	}
	mu.Unlock()

	forkRes, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		TurnID: "turn-fork", SessionID: "sess-dst", SourceSessionID: "sess-src",
		EngineID: EngineID, Action: "fork", KeepTurns: 1,
	})
	if err != nil || forkRes.StopReason != "done" {
		t.Fatalf("RunEngineTurn(fork) failed: res=%+v err=%v", forkRes, err)
	}
	rawDst, ok := h.SessionStoreValue("sess-dst", engine.SessionThreadStateKey)
	if !ok {
		t.Fatal("expected forked thread state persisted to sess-dst")
	}
	var dstSt engine.StoredThreadState
	if err := json.Unmarshal(rawDst, &dstSt); err != nil || dstSt.ThreadID != "thr-forked-e2e" || !dstSt.BriefingDelivered || len(dstSt.TurnIDs) != 1 {
		t.Fatalf("unexpected sess-dst stored state: %+v err=%v", dstSt, err)
	}

	revRes, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		TurnID: "turn-revert", SessionID: "sess-src", EngineID: EngineID, Action: "revert", KeepTurns: 1,
	})
	if err != nil || revRes.StopReason != "done" {
		t.Fatalf("RunEngineTurn(revert) failed: res=%+v err=%v", revRes, err)
	}
	rawSrc, ok := h.SessionStoreValue("sess-src", engine.SessionThreadStateKey)
	if !ok {
		t.Fatal("expected reverted thread state in sess-src")
	}
	var srcSt engine.StoredThreadState
	if err := json.Unmarshal(rawSrc, &srcSt); err != nil || len(srcSt.TurnIDs) != 1 || srcSt.TurnIDs[0] != "ct-1" {
		t.Fatalf("unexpected sess-src stored state after revert: %+v err=%v", srcSt, err)
	}
}
