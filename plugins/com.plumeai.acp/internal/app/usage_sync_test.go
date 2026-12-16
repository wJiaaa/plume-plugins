// usage_sync_test.go 验证事件驱动配额刷新契约：
// 1. 挂载 rail_meter 时若快照缺失或超过冷却期，仅在确认 Antigravity CLI 可用后自动刷一次；缓存仍在冷却内则零查询。
// 2. Antigravity 回合结束在冷却外立即刷新，在冷却内安排单次尾部延迟补刷，空闲期绝不持续空转；其他引擎回合零触发。
// 3. 手动点击刷新可立即跳过冷却与挂起保护；查询失败（429 / SignInHold / 熔断）不进入后台重试死循环。
package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/presets"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/quota"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/ui"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func TestQuotaAutoRefreshOnMountCooldownAndTurnEnd(t *testing.T) {
	workDir := t.TempDir()
	var (
		versionCalls atomic.Int32
		usageCalls   atomic.Int32
		mu           sync.Mutex
		nowVal       = time.Date(2026, 12, 16, 13, 30, 0, 0, time.UTC)
	)
	nowFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return nowVal
	}
	advanceNow := func(d time.Duration) {
		mu.Lock()
		nowVal = nowVal.Add(d)
		mu.Unlock()
	}

	usagePayloadFor := func(rem float64) string {
		return fmt.Sprintf(`{"status":"SUCCESS","num_turns":0,"command":{"data":{"groups":[{"name":"Gemini","buckets":[{"id":"b5h","window":"5h","remaining_fraction":%.2f}]}]}}}`, rem)
	}

	srv, plug, err := NewServer(Options{
		IdleTimeout:       time.Minute,
		UsageTimeout:      5 * time.Second,
		UsageAutoCooldown: 5 * time.Minute,
		NowFunc:           nowFn,
		Resolve:           resolveOnlyAntigravity("fp-auto"),
		Spawn: func(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
			if len(spec.Args) == 1 && spec.Args[0] == "--version" {
				versionCalls.Add(1)
				return newFakeOutputProcess("agy 1.5.25\n", "", nil), nil
			}
			if len(spec.Args) >= 1 && spec.Args[0] == "usage" {
				n := usageCalls.Add(1)
				rem := 0.88 - float64(n-1)*0.05
				return newFakeOutputProcess(usagePayloadFor(rem), "", nil), nil
			}
			return newFakeACPProcess(workDir, func(msg map[string]any, emit func(any)) {
				rid := msg["id"]
				params, _ := msg["params"].(map[string]any)
				switch msg["method"] {
				case "initialize":
					go emit(map[string]any{
						"jsonrpc": "2.0", "id": rid,
						"result": map[string]any{
							"protocolVersion":   1,
							"agentCapabilities": map[string]any{"sessionCapabilities": map[string]any{"resume": map[string]any{}}},
						},
					})
				case "session/new":
					go emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"sessionId": "nat-quota-1"}})
				case "session/resume":
					go emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"sessionId": params["sessionId"]}})
				case "session/prompt":
					go func(rpcID any) {
						emit(map[string]any{
							"jsonrpc": "2.0", "method": "session/update",
							"params": map[string]any{
								"sessionId": "nat-quota-1",
								"update":    map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"text": "turn ok"}},
							},
						})
						emit(map[string]any{"jsonrpc": "2.0", "id": rpcID, "result": map[string]any{"stopReason": "end_turn"}})
					}(rid)
				}
			}), nil
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()

	h := plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithCWD(workDir),
		plugintest.WithSessionID("sess-quota-auto"),
		plugintest.WithTimeout(8*time.Second),
	)

	// 1. 首次挂载 rail_meter 且无缓存快照：探测到 Antigravity 可用后自动刷新一次并发布 88%。
	if err := h.MountUI(pluginapi.UIMountRequest{SurfaceID: ui.RailMeterSlotID, SlotID: ui.RailMeterSlotID, Kind: pluginapi.UISlotRailMeter}); err != nil {
		t.Fatalf("MountUI rail_meter: %v", err)
	}
	if err := h.MountUI(pluginapi.UIMountRequest{SurfaceID: ui.SettingsSlotID, SlotID: ui.SettingsSlotID, Kind: pluginapi.UISlotNativeSettings}); err != nil {
		t.Fatalf("MountUI native_settings: %v", err)
	}
	waitCondition(t, 2*time.Second, func() bool {
		plug.mu.Lock()
		ok := versionCalls.Load() >= 1 && usageCalls.Load() == 1 && !plug.usageLoading && plug.lastUsage != nil
		plug.mu.Unlock()
		if !ok {
			return false
		}
		pubs := h.PublishedUIs()
		for i := len(pubs) - 1; i >= 0; i-- {
			if pubs[i].SurfaceID == ui.RailMeterSlotID && strings.Contains(string(pubs[i].Document), "88%") {
				return true
			}
		}
		return false
	}, "mount auto-refresh published 88%")

	// 2. 冷却期内连续完成 2 轮对话：不立刻额外拉起 agy usage，仅挂起单次延迟补刷定时器。
	advanceNow(1 * time.Minute)
	for i := 1; i <= 2; i++ {
		res, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
			EngineID:  presets.EngineAntigravity,
			SessionID: "sess-quota-auto",
			TurnID:    fmt.Sprintf("turn-cool-%d", i),
			CWD:       workDir,
			Text:      fmt.Sprintf("hello %d", i),
		})
		if err != nil || res.StopReason != "done" {
			t.Fatalf("turn %d failed: err=%v res=%+v", i, err, res)
		}
	}
	time.Sleep(60 * time.Millisecond)
	if got := usageCalls.Load(); got != 1 {
		t.Fatalf("turns within cooldown must not immediately spawn usage queries, got %d", got)
	}
	plug.mu.Lock()
	hasDeferred := plug.usageAutoTimer != nil
	plug.mu.Unlock()
	if !hasDeferred {
		t.Fatal("expected a single trailing deferred refresh timer after turn within cooldown")
	}

	// 3. 冷却期过后再次完成回合：立刻自动刷新（83%）并清理延迟定时器。
	advanceNow(5 * time.Minute)
	res3, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID:  presets.EngineAntigravity,
		SessionID: "sess-quota-auto",
		TurnID:    "turn-after-cooldown",
		CWD:       workDir,
		Text:      "after cooldown",
	})
	if err != nil || res3.StopReason != "done" {
		t.Fatalf("turn 3 failed: err=%v res=%+v", err, res3)
	}
	waitCondition(t, 2*time.Second, func() bool {
		plug.mu.Lock()
		ok := usageCalls.Load() == 2 && !plug.usageLoading && plug.usageAutoTimer == nil
		plug.mu.Unlock()
		if !ok {
			return false
		}
		pubs := h.PublishedUIs()
		for i := len(pubs) - 1; i >= 0; i-- {
			if pubs[i].SurfaceID == ui.RailMeterSlotID && strings.Contains(string(pubs[i].Document), "83%") {
				return true
			}
		}
		return false
	}, "turn-end auto-refresh after cooldown published 83%")

	// 4. 手动点击刷新即使刚刷完（冷却内）也立即执行，且产出合法 uischema 文档。
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: ui.RailMeterSlotID,
		SlotID:    ui.RailMeterSlotID,
		ActionID:  ui.RailMeterRefreshActionID,
	}); err != nil {
		t.Fatalf("TriggerUIAction manual refresh: %v", err)
	}
	waitCondition(t, 2*time.Second, func() bool {
		plug.mu.Lock()
		ok := usageCalls.Load() == 3 && !plug.usageLoading
		plug.mu.Unlock()
		return ok
	}, "manual refresh bypassed cooldown")

	pubs := h.PublishedUIs()
	for i := len(pubs) - 1; i >= 0; i-- {
		if pubs[i].SurfaceID != ui.RailMeterSlotID {
			continue
		}
		if _, err := uischema.DecodeDocument(pubs[i].Document); err != nil {
			t.Fatalf("invalid rail_meter doc: %v", err)
		}
	}

	// 5. 设置页手动查询同样立即跳过冷却。
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: ui.SettingsSlotID,
		SlotID:    ui.SettingsSlotID,
		ActionID:  ui.ActionQueryUsage,
	}); err != nil {
		t.Fatalf("TriggerUIAction ActionQueryUsage: %v", err)
	}
	waitCondition(t, 2*time.Second, func() bool {
		plug.mu.Lock()
		ok := usageCalls.Load() == 4 && !plug.usageLoading
		plug.mu.Unlock()
		return ok
	}, "manual settings ActionQueryUsage completed")
}

func TestQuotaMountFreshCacheSkipsAutoAndTrailingDeferredFiresOnce(t *testing.T) {
	workDir := t.TempDir()
	var usageCalls atomic.Int32
	usagePayload := `{"status":"SUCCESS","num_turns":0,"command":{"data":{"groups":[{"name":"Gemini","buckets":[{"id":"b5h","window":"5h","remaining_fraction":0.76}]}]}}}`

	srv, plug, err := NewServer(Options{
		IdleTimeout:       time.Minute,
		UsageTimeout:      5 * time.Second,
		UsageAutoCooldown: 120 * time.Millisecond,
		Resolve:           resolveOnlyAntigravity("fp-defer"),
		Spawn: func(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
			if len(spec.Args) == 1 && spec.Args[0] == "--version" {
				return newFakeOutputProcess("agy 1.5.25\n", "", nil), nil
			}
			if len(spec.Args) >= 1 && spec.Args[0] == "usage" {
				usageCalls.Add(1)
				return newFakeOutputProcess(usagePayload, "", nil), nil
			}
			return newFakeACPProcess(workDir, func(msg map[string]any, emit func(any)) {
				rid := msg["id"]
				switch msg["method"] {
				case "initialize":
					go emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"protocolVersion": 1}})
				case "session/new":
					go emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"sessionId": "nat-defer-1"}})
				case "session/prompt":
					go func(rpcID any) {
						emit(map[string]any{"jsonrpc": "2.0", "id": rpcID, "result": map[string]any{"stopReason": "end_turn"}})
					}(rid)
				}
			}), nil
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()

	// 预置仍在冷却期内的持久化缓存快照，挂载时不应自动发起查询。
	freshSnap := quota.UsageSnapshot{
		FetchedAtMs: time.Now().UnixMilli(),
		Windows:     []quota.UsageWindow{{ID: "b5h", Label: "5h", Group: "Gemini", RemainingPercent: 90, WindowHours: 5}},
	}
	h := plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithCWD(workDir),
		plugintest.WithSessionID("sess-defer"),
		plugintest.WithStore(map[string]any{StoreKeyUsageSnapshot: freshSnap}),
		plugintest.WithTimeout(5*time.Second),
	)

	if err := h.MountUI(pluginapi.UIMountRequest{SurfaceID: ui.RailMeterSlotID, SlotID: ui.RailMeterSlotID, Kind: pluginapi.UISlotRailMeter}); err != nil {
		t.Fatalf("MountUI: %v", err)
	}
	waitCondition(t, 2*time.Second, func() bool {
		plug.mu.Lock()
		done := plug.engineState(presets.EngineAntigravity).cachedCLI != nil
		plug.mu.Unlock()
		return done
	}, "CLI probe completed")
	time.Sleep(40 * time.Millisecond)
	if got := usageCalls.Load(); got != 0 {
		t.Fatalf("fresh cached snapshot on mount must trigger 0 auto queries, got %d", got)
	}

	// 冷却期内跑完一轮对话：触发单次尾部延迟补刷，在冷却到期后只刷 1 次，之后空闲期绝不再刷。
	res, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID:  presets.EngineAntigravity,
		SessionID: "sess-defer",
		TurnID:    "turn-defer-1",
		CWD:       workDir,
		Text:      "trigger trailing refresh",
	})
	if err != nil || res.StopReason != "done" {
		t.Fatalf("turn failed: err=%v res=%+v", err, res)
	}
	waitCondition(t, 2*time.Second, func() bool {
		plug.mu.Lock()
		ok := usageCalls.Load() == 1 && !plug.usageLoading && plug.usageAutoTimer == nil
		plug.mu.Unlock()
		return ok
	}, "trailing deferred refresh fired once after cooldown")

	// 再等待超过两个冷却周期，空闲期不应继续空转。
	time.Sleep(300 * time.Millisecond)
	if got := usageCalls.Load(); got != 1 {
		t.Fatalf("idle period after trailing refresh must stay at 1 call, got %d", got)
	}
}

func TestQuotaErrorAndSignInHoldPauseAutoAndRecoverOnManual(t *testing.T) {
	var (
		usageCalls atomic.Int32
		mode       atomic.Int32 // 0=429 error, 1=sign-in hold, 2=success
	)
	okPayload := `{"status":"SUCCESS","num_turns":0,"command":{"data":{"groups":[{"name":"Gemini","buckets":[{"id":"b5h","window":"5h","remaining_fraction":0.91}]}]}}}`

	srv, plug, err := NewServer(Options{
		UsageTimeout:      5 * time.Second,
		UsageAutoCooldown: 5 * time.Minute,
		Resolve:           resolveOnlyAntigravity("fp-err"),
		Spawn: func(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
			if len(spec.Args) == 1 && spec.Args[0] == "--version" {
				return newFakeOutputProcess("agy 1.5.25\n", "", nil), nil
			}
			if len(spec.Args) >= 1 && spec.Args[0] == "usage" {
				usageCalls.Add(1)
				switch mode.Load() {
				case 0:
					return newFakeOutputProcess("", `AGY_ERROR: {"status":"RESOURCE_EXHAUSTED","error_code":429}`, errors.New("exit status 1")), nil
				case 1:
					return newFakeOutputProcess("", "please sign in to continue", errors.New("exit status 1")), nil
				default:
					return newFakeOutputProcess(okPayload, "", nil), nil
				}
			}
			return newFakeOutputProcess("", "", nil), nil
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()

	h := plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithTimeout(5*time.Second),
	)

	// 1. 挂载触发首次自动查询（此时返回 429），无历史快照时暴露错误且绝不自动重试。
	if err := h.MountUI(pluginapi.UIMountRequest{SurfaceID: ui.RailMeterSlotID, SlotID: ui.RailMeterSlotID, Kind: pluginapi.UISlotRailMeter}); err != nil {
		t.Fatalf("MountUI: %v", err)
	}
	waitCondition(t, 2*time.Second, func() bool {
		plug.mu.Lock()
		ok := usageCalls.Load() == 1 && !plug.usageLoading && plug.usageError != ""
		plug.mu.Unlock()
		return ok
	}, "initial 429 error surfaced")

	mode.Store(2)
	time.Sleep(80 * time.Millisecond)
	if got := usageCalls.Load(); got != 1 {
		t.Fatalf("failed usage query must never auto-retry in background, got %d calls", got)
	}

	// 2. 手动刷新立刻恢复，并清除错误。
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{SurfaceID: ui.RailMeterSlotID, SlotID: ui.RailMeterSlotID, ActionID: ui.RailMeterRefreshActionID}); err != nil {
		t.Fatalf("TriggerUIAction recovery refresh: %v", err)
	}
	waitCondition(t, 2*time.Second, func() bool {
		plug.mu.Lock()
		ok := usageCalls.Load() == 2 && !plug.usageLoading && plug.lastUsage != nil && plug.usageError == ""
		plug.mu.Unlock()
		return ok
	}, "manual refresh recovered quota")

	// 3. 模拟遇登录态挂起（SignInHold）后，即使冷却已过也不再自动触发，只有手动刷新可解除并恢复。
	mode.Store(1)
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{SurfaceID: ui.RailMeterSlotID, SlotID: ui.RailMeterSlotID, ActionID: ui.RailMeterRefreshActionID}); err != nil {
		t.Fatalf("TriggerUIAction sign-in hold: %v", err)
	}
	waitCondition(t, 2*time.Second, func() bool {
		plug.mu.Lock()
		ok := usageCalls.Load() == 3 && !plug.usageLoading && plug.usageSignInHold
		plug.mu.Unlock()
		return ok
	}, "sign-in hold latched")

	plug.mu.Lock()
	plug.lastUsageAttemptAt = time.Now().Add(-time.Hour)
	plug.lastUsage.FetchedAtMs = time.Now().Add(-time.Hour).UnixMilli()
	plug.mu.Unlock()
	plug.maybeAutoRefreshUsageAsync(context.Background(), plug.boundHost(), true)
	time.Sleep(50 * time.Millisecond)
	if got := usageCalls.Load(); got != 3 {
		t.Fatalf("sign-in hold must block automatic refresh, got %d calls", got)
	}

	mode.Store(2)
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{SurfaceID: ui.RailMeterSlotID, SlotID: ui.RailMeterSlotID, ActionID: ui.RailMeterRefreshActionID}); err != nil {
		t.Fatalf("TriggerUIAction lift sign-in hold: %v", err)
	}
	waitCondition(t, 2*time.Second, func() bool {
		plug.mu.Lock()
		ok := usageCalls.Load() == 4 && !plug.usageLoading && !plug.usageSignInHold && plug.usageError == ""
		plug.mu.Unlock()
		return ok
	}, "manual refresh lifted sign-in hold and recovered")
}
