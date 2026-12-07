// usage_sync_test.go 验证与 Orca 对齐的自动配额同步调度：
// 挂载自动同步、5 分钟冷却节流、全部卸载即停表、SignInHold 永久挂起与手动解除、失败指数退避。
package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/ui"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func waitCondition(t *testing.T, timeout time.Duration, cond func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", desc)
}

func TestUsageAutoSyncMountCooldownPollAndUnmountStops(t *testing.T) {
	var (
		clockMu sync.Mutex
		nowTime = time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return nowTime
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		nowTime = nowTime.Add(d)
		clockMu.Unlock()
	}

	var (
		seq        atomic.Int32
		usageCalls atomic.Int32
		h          *plugintest.Harness
	)
	usagePayload := `{"status":"SUCCESS","num_turns":0,"command":{"data":{"groups":[{"name":"Gemini","buckets":[{"id":"b5h","window":"5h","remaining_fraction":0.88}]}]}}}`

	srv, plug, err := NewServer(Options{
		MCPReadyWait:            -1,
		UsageStartupDelay:       15 * time.Millisecond,
		UsagePollInterval:       35 * time.Millisecond,
		UsageMinRefetchInterval: 5 * time.Minute,
		UsageFailureBackoffMin:  30 * time.Second,
		UsageFailureBackoffMax:  15 * time.Minute,
		NowFunc:                 getNow,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()

	h = plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithTimeout(5*time.Second),
		plugintest.WithProcessStdioHandler(func(_ context.Context, op string, raw json.RawMessage) (json.RawMessage, error) {
			marshal := func(v any) (json.RawMessage, error) {
				b, err := json.Marshal(v)
				return b, err
			}
			switch op {
			case "resolve":
				return marshal(map[string]any{"found": true, "path": "/bin/agy", "fingerprint": "fp-sync", "platform": "darwin"})
			case "spawn":
				var req pluginsdk.ProcessSpawnRequest
				_ = json.Unmarshal(raw, &req)
				id := fmt.Sprintf("p-%d", seq.Add(1))
				if len(req.Args) == 1 && req.Args[0] == "--version" {
					go func() {
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "stdout", DataBase64: base64.StdEncoding.EncodeToString([]byte("agy 1.5.25\n"))})
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "exit", ExitCode: 0})
					}()
				} else if len(req.Args) >= 2 && req.Args[0] == "usage" {
					usageCalls.Add(1)
					go func() {
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "stdout", DataBase64: base64.StdEncoding.EncodeToString([]byte(usagePayload))})
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "exit", ExitCode: 0})
					}()
				}
				return marshal(pluginsdk.ProcessSpawnResult{ProcID: id, PID: 1, ResolvedCWD: "/tmp"})
			case "kill":
				return marshal(pluginsdk.ProcessKillResult{OK: true, Exited: true})
			default:
				return marshal(map[string]any{"ok": true})
			}
		}),
	)

	// 1. 挂载 rail_meter 后自动触发首次同步。
	if err := h.MountUI(pluginapi.UIMountRequest{SurfaceID: ui.RailMeterSlotID, SlotID: ui.RailMeterSlotID, Kind: pluginapi.UISlotRailMeter}); err != nil {
		t.Fatalf("MountUI rail_meter: %v", err)
	}
	waitCondition(t, 2*time.Second, func() bool {
		return usageCalls.Load() == 1
	}, "initial auto usage sync on mount")
	waitCondition(t, 2*time.Second, func() bool {
		plug.mu.Lock()
		ok := !plug.usageLoading && plug.lastUsage != nil
		plug.mu.Unlock()
		return ok
	}, "initial usage snapshot stored")

	// 2. 修正快照时间为逻辑时钟，验证 5 分钟冷却期内多次 tick 与重挂不重复拉取。
	plug.mu.Lock()
	plug.lastUsage.FetchedAtMs = getNow().UnixMilli()
	plug.mu.Unlock()
	if err := h.MountUI(pluginapi.UIMountRequest{SurfaceID: ui.SettingsSlotID, SlotID: ui.SettingsSlotID, Kind: pluginapi.UISlotNativeSettings}); err != nil {
		t.Fatalf("MountUI settings: %v", err)
	}
	time.Sleep(90 * time.Millisecond)
	if got := usageCalls.Load(); got != 1 {
		t.Fatalf("expected 5m cooldown to suppress redundant polls, got %d calls", got)
	}

	// 3. 推进时钟超过 5 分钟，下一轮 poll 应自动拉取第 2 次。
	advance(6 * time.Minute)
	waitCondition(t, 2*time.Second, func() bool {
		return usageCalls.Load() == 2
	}, "second auto usage sync after cooldown")

	// 4. 卸载全部 UI 后后台轮询必须立刻停止，继续推进时钟也不再拉取。
	if err := h.UnmountUI(pluginapi.UIUnmountBody{SurfaceID: ui.RailMeterSlotID}); err != nil {
		t.Fatalf("UnmountUI rail: %v", err)
	}
	if err := h.UnmountUI(pluginapi.UIUnmountBody{SurfaceID: ui.SettingsSlotID}); err != nil {
		t.Fatalf("UnmountUI settings: %v", err)
	}
	plug.mu.Lock()
	plug.lastUsage.FetchedAtMs = getNow().UnixMilli()
	plug.mu.Unlock()
	advance(20 * time.Minute)
	time.Sleep(80 * time.Millisecond)
	if got := usageCalls.Load(); got != 2 {
		t.Fatalf("expected polling stopped when all UI unmounted, got %d calls", got)
	}
}

func TestUsageAutoSyncSignInHoldAndBackoff(t *testing.T) {
	var (
		clockMu sync.Mutex
		nowTime = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return nowTime
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		nowTime = nowTime.Add(d)
		clockMu.Unlock()
	}

	var (
		seq        atomic.Int32
		usageCalls atomic.Int32
		mode       atomic.Int32 // 0=signInHold, 1=rateLimit(429), 2=ok
		h          *plugintest.Harness
	)
	okPayload := `{"status":"SUCCESS","num_turns":0,"command":{"data":{"groups":[{"name":"Gemini","buckets":[{"id":"b5h","window":"5h","remaining_fraction":0.90}]}]}}}`

	srv, plug, err := NewServer(Options{
		MCPReadyWait:            -1,
		UsageStartupDelay:       15 * time.Millisecond,
		UsagePollInterval:       25 * time.Millisecond,
		UsageMinRefetchInterval: 5 * time.Minute,
		UsageFailureBackoffMin:  30 * time.Second,
		UsageFailureBackoffMax:  15 * time.Minute,
		NowFunc:                 getNow,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()

	h = plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithTimeout(5*time.Second),
		plugintest.WithProcessStdioHandler(func(_ context.Context, op string, raw json.RawMessage) (json.RawMessage, error) {
			marshal := func(v any) (json.RawMessage, error) {
				b, err := json.Marshal(v)
				return b, err
			}
			switch op {
			case "resolve":
				return marshal(map[string]any{"found": true, "path": "/bin/agy", "fingerprint": "fp-hold", "platform": "darwin"})
			case "spawn":
				var req pluginsdk.ProcessSpawnRequest
				_ = json.Unmarshal(raw, &req)
				id := fmt.Sprintf("ph-%d", seq.Add(1))
				if len(req.Args) == 1 && req.Args[0] == "--version" {
					go func() {
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "stdout", DataBase64: base64.StdEncoding.EncodeToString([]byte("agy 1.5.25\n"))})
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "exit", ExitCode: 0})
					}()
				} else if len(req.Args) >= 2 && req.Args[0] == "usage" {
					usageCalls.Add(1)
					curMode := mode.Load()
					go func() {
						switch curMode {
						case 0:
							_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "stderr", DataBase64: base64.StdEncoding.EncodeToString([]byte("Authentication required. Please visit the URL https://example.com"))})
							_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "exit", ExitCode: 1})
						case 1:
							_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "stderr", DataBase64: base64.StdEncoding.EncodeToString([]byte("AGY_ERROR: {\"status\":\"RESOURCE_EXHAUSTED\",\"error_code\":429}\nRetry-After: 90"))})
							_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "exit", ExitCode: 1})
						default:
							_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "stdout", DataBase64: base64.StdEncoding.EncodeToString([]byte(okPayload))})
							_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "exit", ExitCode: 0})
						}
					}()
				}
				return marshal(pluginsdk.ProcessSpawnResult{ProcID: id, PID: 1, ResolvedCWD: "/tmp"})
			case "kill":
				return marshal(pluginsdk.ProcessKillResult{OK: true, Exited: true})
			default:
				return marshal(map[string]any{"ok": true})
			}
		}),
	)

	// 1. 首次自动查询返回需要登录，必须进入 SignInHold，后续推进 1 小时也不得自动重复弹窗。
	if err := h.MountUI(pluginapi.UIMountRequest{SurfaceID: ui.RailMeterSlotID, SlotID: ui.RailMeterSlotID, Kind: pluginapi.UISlotRailMeter}); err != nil {
		t.Fatalf("MountUI: %v", err)
	}
	waitCondition(t, 2*time.Second, func() bool {
		plug.mu.Lock()
		held := plug.usageSignInHold && !plug.usageLoading
		plug.mu.Unlock()
		return held
	}, "SignInHold latched")
	advance(time.Hour)
	time.Sleep(75 * time.Millisecond)
	if got := usageCalls.Load(); got != 1 {
		t.Fatalf("SignInHold must suspend automated polls indefinitely, got %d calls", got)
	}

	// 2. 用户手动点击刷新可解除 SignInHold；遇到 429 Retry-After: 90 时按 90s 退避。
	mode.Store(1)
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{SurfaceID: ui.RailMeterSlotID, SlotID: ui.RailMeterSlotID, ActionID: ui.RailMeterRefreshActionID}); err != nil {
		t.Fatalf("TriggerUIAction refresh: %v", err)
	}
	waitCondition(t, 2*time.Second, func() bool {
		plug.mu.Lock()
		ok := usageCalls.Load() == 2 && !plug.usageLoading && !plug.usageNextAutoAt.IsZero()
		plug.mu.Unlock()
		return ok
	}, "manual refresh hit 429 with Retry-After")

	mode.Store(2)
	advance(45 * time.Second) // 仍小于 90s Retry-After，不能自动重试。
	time.Sleep(60 * time.Millisecond)
	if got := usageCalls.Load(); got != 2 {
		t.Fatalf("must respect 90s Retry-After backoff, got %d calls", got)
	}

	advance(60 * time.Second) // 超过 90s，自动恢复并成功拿到快照。
	waitCondition(t, 2*time.Second, func() bool {
		plug.mu.Lock()
		ok := usageCalls.Load() == 3 && !plug.usageLoading && plug.lastUsage != nil && plug.usageError == ""
		plug.mu.Unlock()
		return ok
	}, "auto retry succeeded after Retry-After")
}
