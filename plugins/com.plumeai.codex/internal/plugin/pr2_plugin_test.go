// pr2_plugin_test.go 验证 PR-2/PR-5 插件层第三方配额隐藏、版本号、engine.ext.v1 握手、按目录技能与原生 fork/revert 端到端接线。
package plugin

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/engine"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func TestPR2RailMeterThirdPartyToggleAndVersion(t *testing.T) {
	if PluginVersion != "0.1.4" {
		t.Fatalf("expected PluginVersion=0.1.4, got %q", PluginVersion)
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

func TestRailMeterRefreshPreservesBadgeOnCustomProviderAndErrors(t *testing.T) {
	rt := newFakeCodexRuntime()
	var (
		mu            sync.Mutex
		modelProvider = "custom"
		rateLimitMode = "custom_ok"
		rateReadCount int
		releaseRateCh = make(chan struct{})
		blockNextRead bool
	)
	rt.onFrame = func(procID, method string, id any, _ map[string]any) bool {
		switch method {
		case protocol.MethodConfigRead:
			mu.Lock()
			mp := modelProvider
			mu.Unlock()
			cfg := map[string]any{}
			if mp != "" {
				cfg["model_provider"] = mp
			}
			rt.emitJSON(procID, map[string]any{
				"id":     id,
				"result": map[string]any{"config": cfg},
			})
			return true
		case protocol.MethodAccountRead:
			rt.emitJSON(procID, map[string]any{
				"id":     id,
				"result": map[string]any{"account": map[string]any{"type": "chatgpt"}},
			})
			return true
		case protocol.MethodAccountRateLimitsRead:
			mu.Lock()
			rateReadCount++
			mode := rateLimitMode
			shouldBlock := blockNextRead
			blockNextRead = false
			ch := releaseRateCh
			mu.Unlock()
			if shouldBlock {
				<-ch
			}
			switch mode {
			case "custom_ok":
				rt.emitJSON(procID, map[string]any{
					"id": id,
					"result": map[string]any{
						"rateLimits": map[string]any{
							"planType":  "plus",
							"primary":   map[string]any{"usedPercent": 36, "windowDurationMins": 300},
							"secondary": map[string]any{"usedPercent": 92, "windowDurationMins": 10080},
						},
					},
				})
			case "transient_err":
				rt.emitJSON(procID, map[string]any{
					"id":    id,
					"error": map[string]any{"code": -32000, "message": "upstream 502 bad gateway"},
				})
			case "auth_err":
				rt.emitJSON(procID, map[string]any{
					"id":    id,
					"error": map[string]any{"code": 401, "message": "HTTP 401 token_revoked"},
				})
			}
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
	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: RailMeterID,
		SlotID:    string(uischema.SlotRailMeter),
		Kind:      pluginapi.UISlotKind(uischema.SlotRailMeter),
	}); err != nil {
		t.Fatal(err)
	}

	// 模拟对话推送先建立有效配额快照（与录屏 00:12 一致）。
	plan := "plus"
	min5h, minWeek := 300.0, 10080.0
	p.onRateLimitsPush(&protocol.AccountRateLimitSnapshot{
		PlanType:  &plan,
		Primary:   &protocol.AccountRateLimitWindow{UsedPercent: 34, WindowDurationMins: &min5h},
		Secondary: &protocol.AccountRateLimitWindow{UsedPercent: 92, WindowDurationMins: &minWeek},
	})

	waitRailDoc := func(afterIdx int, pred func(uischema.Document) bool) (uischema.Document, int) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			pubs := h.PublishedUIs()
			for i := len(pubs) - 1; i >= afterIdx; i-- {
				if pubs[i].SurfaceID != RailMeterID {
					continue
				}
				doc, derr := uischema.DecodeDocument(pubs[i].Document)
				if derr == nil && pred(doc) {
					return doc, len(pubs)
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for rail_meter doc after index %d (total=%d)", afterIdx, len(h.PublishedUIs()))
		return uischema.Document{}, len(h.PublishedUIs())
	}

	hasRefreshBtn := func(doc uischema.Document, wantDisabled bool) bool {
		for _, n := range doc.Nodes {
			if n.Kind == uischema.NodeButton && n.ID == "refresh" && n.Disabled == wantDisabled {
				return true
			}
		}
		return false
	}

	_, baseIdx := waitRailDoc(0, func(doc uischema.Document) bool {
		return len(doc.Nodes) >= 3 && hasRefreshBtn(doc, false)
	})

	// 1. model_provider="custom" 手动刷新：刷新期间应先推 loading 态且全程不得推空文档，完成后更新为 64% 剩余。
	mu.Lock()
	blockNextRead = true
	releaseRateCh = make(chan struct{})
	mu.Unlock()
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: RailMeterID,
		SlotID:    string(uischema.SlotRailMeter),
		ActionID:  "refresh",
	}); err != nil {
		t.Fatal(err)
	}
	loadingDoc, afterLoadingIdx := waitRailDoc(baseIdx, func(doc uischema.Document) bool {
		return len(doc.Nodes) >= 3 && hasRefreshBtn(doc, true)
	})
	if len(loadingDoc.Nodes) == 0 {
		t.Fatalf("loading rail_meter doc must not hide badge")
	}
	close(releaseRateCh)

	refreshedDoc, afterRefreshIdx := waitRailDoc(afterLoadingIdx, func(doc uischema.Document) bool {
		if !hasRefreshBtn(doc, false) || len(doc.Nodes) < 3 {
			return false
		}
		for _, n := range doc.Nodes {
			if n.Kind == uischema.NodeProgress {
				if v, ok := n.NumberValue(); ok && v == 64 {
					return true
				}
			}
		}
		return false
	})
	if err := refreshedDoc.Validate(); err != nil {
		t.Fatalf("refreshed rail_meter doc invalid: %v", err)
	}
	for i := baseIdx; i < afterRefreshIdx; i++ {
		pub := h.PublishedUIs()[i]
		if pub.SurfaceID != RailMeterID {
			continue
		}
		doc, derr := uischema.DecodeDocument(pub.Document)
		if derr == nil && len(doc.Nodes) == 0 {
			t.Fatalf("publish[%d] hid rail_meter badge during custom-provider refresh", i)
		}
	}

	// 2. 临时 RPC 报错：保留原有配额环并展示错误告警与重试按钮，不得隐藏徽章。
	mu.Lock()
	rateLimitMode = "transient_err"
	mu.Unlock()
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: RailMeterID,
		SlotID:    string(uischema.SlotRailMeter),
		ActionID:  "refresh",
	}); err != nil {
		t.Fatal(err)
	}
	errDoc, afterErrIdx := waitRailDoc(afterRefreshIdx, func(doc uischema.Document) bool {
		if !hasRefreshBtn(doc, false) {
			return false
		}
		hasProgress, hasErr := false, false
		for _, n := range doc.Nodes {
			if n.Kind == uischema.NodeProgress {
				hasProgress = true
			}
			if n.Kind == uischema.NodeCallout && strings.Contains(n.Text, "502") {
				hasErr = true
			}
		}
		return hasProgress && hasErr
	})
	if err := errDoc.Validate(); err != nil {
		t.Fatalf("transient error rail_meter doc invalid: %v", err)
	}

	// 3. 曾经激活过表盘后遇到明确 401 鉴权错误：保留错误提示与重试按钮，不得静默消失。
	mu.Lock()
	modelProvider = ""
	rateLimitMode = "auth_err"
	mu.Unlock()
	// 清掉进程级 config 缓存以反映最新配置。
	if _, rerr := p.hostPool.Restart(context.Background(), "switch_to_official", "0.179.0"); rerr != nil {
		t.Fatalf("Restart failed: %v", rerr)
	}
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: RailMeterID,
		SlotID:    string(uischema.SlotRailMeter),
		ActionID:  "refresh",
	}); err != nil {
		t.Fatal(err)
	}
	authDoc, _ := waitRailDoc(afterErrIdx, func(doc uischema.Document) bool {
		if !hasRefreshBtn(doc, false) {
			return false
		}
		for _, n := range doc.Nodes {
			if n.Kind == uischema.NodeCallout && strings.Contains(n.Text, "codex login") {
				return true
			}
		}
		return false
	})
	if err := authDoc.Validate(); err != nil {
		t.Fatalf("auth error rail_meter doc invalid: %v", err)
	}
	mu.Lock()
	gotReads := rateReadCount
	mu.Unlock()
	if gotReads != 3 {
		t.Fatalf("expected 3 manual account/rateLimits/read RPCs, got %d", gotReads)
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
	if hello.PluginVersion != "0.1.4" {
		t.Fatalf("expected Hello.PluginVersion=0.1.4, got %q", hello.PluginVersion)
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
