// stall_recovery_test.go 覆盖 Phase 3 全部核心行为契约：
// 1. 120s 脱敏标量诊断日志（零正文/路径泄漏）与系统休眠/时钟跳变基准重算；
// 2. 三道安全门禁（默认关、非 Antigravity、前台工具、待审批/征询、后台任务、写阻塞、并发 steer、回放）；
// 3. 软取消续跑、单会话硬重启 + session/load 防重续接、session/load 失败安全止损、多会话共享进程不误杀、预算耗尽返回 stalled；
// 4. 设置持久化校验、不退休活跃池与原生 UI 控件校验。
package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/presets"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/ui"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
	"github.com/wJiaaa/plume/pkg/uischema"
)

type fakeWatchdogClock struct {
	mu   sync.Mutex
	wall time.Time
	mono time.Duration
}

func newFakeWatchdogClock() *fakeWatchdogClock {
	return &fakeWatchdogClock{
		wall: time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC),
	}
}

func (c *fakeWatchdogClock) Now() (time.Time, time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wall, c.mono
}

func (c *fakeWatchdogClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.wall = c.wall.Add(d)
	c.mono += d
	c.mu.Unlock()
}

func (c *fakeWatchdogClock) SleepJump(wallJump, monoStep time.Duration) {
	c.mu.Lock()
	c.wall = c.wall.Add(wallJump)
	c.mono += monoStep
	c.mu.Unlock()
}

func TestStallWatchdogDiagnosticsSleepRebaseAndSafetyGates(t *testing.T) {
	clk := newFakeWatchdogClock()
	var logs []string
	probeState := stallProbeState{
		EngineID:        presets.EngineAntigravity,
		InFlightPrompts: 1,
		RecoveryEnabled: false,
		MaxRetries:      2,
	}

	wd := newStallWatchdog(stallWatchdogConfig{
		Clock:               clk,
		TickInterval:        5 * time.Second,
		DiagnosticThreshold: 120 * time.Second,
		RecoveryThreshold:   180 * time.Second,
		Probe:               func() stallProbeState { return probeState },
		LogFunc:             func(line string) { logs = append(logs, line) },
	})

	// 1. 静默 115s 不记诊断，达到 120s 恰好输出 1 条纯标量脱敏日志（默认关闭时 skipReason=disabled）。
	for i := 0; i < 23; i++ {
		clk.Advance(5 * time.Second)
		if act := wd.Step(); act != stallActionNone {
			t.Fatalf("unexpected action at %ds: %v", (i+1)*5, act)
		}
	}
	if len(logs) != 0 {
		t.Fatalf("expected 0 diagnostic logs before 120s, got %v", logs)
	}
	clk.Advance(5 * time.Second) // 120s
	if act := wd.Step(); act != stallActionNone {
		t.Fatalf("disabled recovery must not trigger action, got %v", act)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "stall_diagnostic") || !strings.Contains(logs[0], "skipReason=disabled") {
		t.Fatalf("expected 1 scalar diagnostic line with skipReason=disabled, got %v", logs)
	}
	// 同一静默窗口不重复刷屏。
	clk.Advance(5 * time.Second)
	wd.Step()
	if len(logs) != 1 {
		t.Fatalf("diagnostic log must fire once per quiet window, got %d", len(logs))
	}

	// 2. 系统合盖休眠 30 分钟后唤醒（wallDelta=30m, monoDelta=5s）：基准重算，不触发误报。
	probeState.RecoveryEnabled = true
	clk.SleepJump(30*time.Minute, 5*time.Second)
	if act := wd.Step(); act != stallActionNone {
		t.Fatalf("sleep/wake jump must rebase instead of triggering recovery, got %v", act)
	}
	if len(logs) != 2 || !strings.Contains(logs[1], "clock_jump_rebased") {
		t.Fatalf("expected clock_jump_rebased log, got %v", logs)
	}

	// 3. 验证每一道安全门禁在达到 180s 时都精确拦截。
	gateCases := []struct {
		name   string
		mutate func(*stallProbeState)
		want   stallSkipReason
	}{
		{"non-antigravity", func(s *stallProbeState) { s.EngineID = presets.EngineGemini }, stallSkipUnsupportedEngine},
		{"active-tool", func(s *stallProbeState) { s.ActiveToolCount = 1 }, stallSkipActiveTool},
		{"pending-perm", func(s *stallProbeState) { s.PendingPermissions = 1 }, stallSkipPendingInteract},
		{"pending-elicit", func(s *stallProbeState) { s.PendingElicitations = 1 }, stallSkipPendingInteract},
		{"bg-turn", func(s *stallProbeState) { s.BackgroundScope = antigravity.BackgroundGuardTurn }, stallSkipBackgroundTask},
		{"bg-transport", func(s *stallProbeState) { s.BackgroundScope = antigravity.BackgroundGuardTransport }, stallSkipBackgroundTask},
		{"write-in-flight", func(s *stallProbeState) {
			s.WriteState = acpkit.WriteStateSnapshot{InFlight: true, Method: "session/prompt"}
		}, stallSkipWriteInFlight},
		{"multi-prompt", func(s *stallProbeState) { s.InFlightPrompts = 2 }, stallSkipMultiPrompt},
		{"replaying", func(s *stallProbeState) { s.Replaying = true }, stallSkipReplaying},
	}
	for _, tc := range gateCases {
		st := stallProbeState{
			EngineID:        presets.EngineAntigravity,
			InFlightPrompts: 1,
			RecoveryEnabled: true,
			MaxRetries:      2,
		}
		tc.mutate(&st)
		if got := evaluateStallSkipReason(st); got != tc.want {
			t.Fatalf("gate %s: got skipReason=%q, want %q", tc.name, got, tc.want)
		}
	}

	// 4. 全部门禁通过且静默推进至 180s：触发 stallActionTriggerRecovery。
	wd.ResetForNextAttempt()
	for i := 0; i < 36; i++ {
		clk.Advance(5 * time.Second)
		act := wd.Step()
		if i < 35 && act != stallActionNone {
			t.Fatalf("triggered early at step %d: %v", i, act)
		}
		if i == 35 && act != stallActionTriggerRecovery {
			t.Fatalf("expected stallActionTriggerRecovery at 180s, got %v", act)
		}
	}

	// 5. 预算耗尽后再次静默至 180s：触发 stallActionBudgetExhausted。
	probeState.AttemptsUsed = 2
	wd.ResetForNextAttempt()
	for i := 0; i < 36; i++ {
		clk.Advance(5 * time.Second)
		act := wd.Step()
		if i == 35 && act != stallActionBudgetExhausted {
			t.Fatalf("expected stallActionBudgetExhausted when budget exhausted, got %v", act)
		}
	}
}

type stallMockConfig struct {
	spawnCount         *atomic.Int32
	promptCalls        *atomic.Int32
	loadCalls          *atomic.Int32
	cancelCalls        *atomic.Int32
	failLoad           bool
	ignoreSoftCancel   bool
	stallAttempts      int // 前 N 次 prompt 静默挂死；第 N+1 次正常回复
	respondOtherSessOK bool
	siblingRelease     <-chan struct{}
	mu                 *sync.Mutex
	seenPrompts        *[]string
}

func newVersionOutputProc(stdout string) enginekit.Process {
	p := newFakeACPProcess("", nil)
	go func() {
		_, _ = p.stdoutW.Write([]byte(stdout))
		_ = p.stdoutW.Close()
		_ = p.stderrW.Close()
		p.once.Do(func() {
			p.waitCh <- nil
			close(p.waitCh)
		})
	}()
	return p
}

func newStallMockSpawn(cfg stallMockConfig) func(context.Context, enginekit.ProcessSpec) (enginekit.Process, error) {
	return func(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
		if len(spec.Args) == 1 && spec.Args[0] == "--version" {
			return newVersionOutputProc("agy 1.6.1\n"), nil
		}
		spawnNum := cfg.spawnCount.Add(1)
		var (
			pendingMu       sync.Mutex
			stalledPromptID = map[string]any{}
		)
		proc := newFakeACPProcess("", func(req map[string]any, emit func(any)) {
			method, _ := req["method"].(string)
			reqID := req["id"]
			params, _ := req["params"].(map[string]any)
			switch method {
			case "initialize":
				emit(map[string]any{
					"jsonrpc": "2.0",
					"id":      reqID,
					"result": map[string]any{
						"protocolVersion": 1,
						"agentInfo":       map[string]any{"name": "agy-mock", "version": "1.6.0"},
						"agentCapabilities": map[string]any{
							"loadSession": true,
							"sessionCapabilities": map[string]any{
								"close": map[string]any{},
							},
						},
					},
				})
			case "session/new":
				sid := "agy-sess-1"
				if spawnNum > 1 && cfg.failLoad {
					sid = "agy-sess-blank-new"
				} else if cfg.respondOtherSessOK {
					sid = "agy-multi-" + jsonIDString(reqID)
				}
				emit(map[string]any{
					"jsonrpc": "2.0",
					"id":      reqID,
					"result": map[string]any{
						"sessionId": sid,
						"models": map[string]any{
							"currentModelId": "claude-sonnet-4",
							"availableModels": []map[string]any{
								{"modelId": "claude-sonnet-4", "name": "Claude Sonnet 4"},
							},
						},
					},
				})
			case "session/load":
				cfg.loadCalls.Add(1)
				if cfg.failLoad {
					emit(map[string]any{
						"jsonrpc": "2.0",
						"id":      reqID,
						"error":   map[string]any{"code": -32002, "message": "session not found"},
					})
					return
				}
				sid, _ := params["sessionId"].(string)
				emit(map[string]any{
					"jsonrpc": "2.0",
					"id":      reqID,
					"result": map[string]any{
						"sessionId": sid,
					},
				})
			case "session/prompt":
				sid, _ := params["sessionId"].(string)
				var text string
				if arr, ok := params["prompt"].([]any); ok && len(arr) > 0 {
					if blk, ok2 := arr[0].(map[string]any); ok2 {
						text, _ = blk["text"].(string)
					}
				}
				if cfg.mu != nil && cfg.seenPrompts != nil {
					cfg.mu.Lock()
					*cfg.seenPrompts = append(*cfg.seenPrompts, text)
					cfg.mu.Unlock()
				}

				if cfg.respondOtherSessOK && strings.Contains(text, "healthy-sibling") {
					// 兄弟会话保持一个进行中的前景工具，直到主会话安全退出后再完成，验证前景工具门禁与共享进程防误杀。
					go func(s string, id any) {
						emit(map[string]any{
							"jsonrpc": "2.0",
							"method":  "session/update",
							"params": map[string]any{
								"sessionId": s,
								"update": map[string]any{
									"sessionUpdate": "tool_call",
									"toolCallId":    "sibling-tool-1",
									"name":          "run_command",
									"status":        "in_progress",
								},
							},
						})
						if cfg.siblingRelease != nil {
							<-cfg.siblingRelease
						}
						emit(map[string]any{
							"jsonrpc": "2.0",
							"method":  "session/update",
							"params": map[string]any{
								"sessionId": s,
								"update": map[string]any{
									"sessionUpdate": "tool_call_update",
									"toolCallId":    "sibling-tool-1",
									"status":        "completed",
								},
							},
						})
						emit(map[string]any{
							"jsonrpc": "2.0",
							"method":  "session/update",
							"params": map[string]any{
								"sessionId": s,
								"update": map[string]any{
									"sessionUpdate": "agent_message_chunk",
									"content":       map[string]any{"type": "text", "text": "sibling-ok"},
								},
							},
						})
						emit(map[string]any{
							"jsonrpc": "2.0",
							"id":      id,
							"result":  map[string]any{"stopReason": "end_turn"},
						})
					}(sid, reqID)
					return
				}

				callNum := int(cfg.promptCalls.Add(1))
				if callNum == 1 {
					// 首轮先流出一部分内容后再静默挂死，验证已流出文本在续跑或 stalled 时保留。
					emit(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": sid,
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk",
								"content":       map[string]any{"type": "text", "text": "partial-before-stall"},
							},
						},
					})
				}
				if callNum <= cfg.stallAttempts {
					pendingMu.Lock()
					stalledPromptID[sid] = reqID
					pendingMu.Unlock()
					// 刻意不回包，模拟上游 SSE 静默挂死。
					return
				}
				emit(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": sid,
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "resumed-finish"},
						},
					},
				})
				emit(map[string]any{
					"jsonrpc": "2.0",
					"id":      reqID,
					"result":  map[string]any{"stopReason": "end_turn"},
				})
			case "session/cancel":
				cfg.cancelCalls.Add(1)
				if cfg.ignoreSoftCancel {
					return
				}
				sid, _ := params["sessionId"].(string)
				pendingMu.Lock()
				id, ok := stalledPromptID[sid]
				delete(stalledPromptID, sid)
				pendingMu.Unlock()
				if ok {
					emit(map[string]any{
						"jsonrpc": "2.0",
						"id":      id,
						"result":  map[string]any{"stopReason": "cancelled"},
					})
				}
			}
		})
		return proc, nil
	}
}

func jsonIDString(id any) string {
	b, _ := json.Marshal(id)
	return strings.Trim(string(b), `"`)
}

type autoSteppingClock struct {
	mu      sync.Mutex
	wall    time.Time
	mono    time.Duration
	step    time.Duration
	running bool
}

func newAutoSteppingClock(step time.Duration) *autoSteppingClock {
	return &autoSteppingClock{
		wall:    time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC),
		step:    step,
		running: true,
	}
}

func (c *autoSteppingClock) Now() (time.Time, time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running {
		c.wall = c.wall.Add(c.step)
		c.mono += c.step
	}
	return c.wall, c.mono
}

func newTestPluginHarnessForStall(t *testing.T, opts Options, enabled bool, maxRetries int) (*plugintest.Harness, *Plugin) {
	t.Helper()
	opts.WatchdogClock = newAutoSteppingClock(1 * time.Second)
	if opts.StallTickInterval == 0 {
		opts.StallTickInterval = 2 * time.Millisecond
	}
	if opts.StallDiagThreshold == 0 {
		opts.StallDiagThreshold = 120 * time.Second
	}
	if opts.StallBackoffs == nil {
		opts.StallBackoffs = []time.Duration{5 * time.Millisecond}
	}
	opts.Resolve = func(_ context.Context, spec enginekit.ResolveBinarySpec) (enginekit.ResolveResult, error) {
		if spec.Binary == "agy" {
			return enginekit.ResolveResult{Found: true, Path: "/mock/agy", Fingerprint: "fp-agy", Platform: "darwin"}, nil
		}
		return enginekit.ResolveResult{Found: false, Platform: "darwin"}, nil
	}
	srv, p, err := NewServer(opts)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(p.DisposeAll)

	h := plugintest.New(t, srv, plugintest.WithAllCapabilities(), plugintest.WithTimeout(15*time.Second))
	if enabled || maxRetries > 0 {
		if maxRetries <= 0 {
			maxRetries = 2
		}
		payload, _ := json.Marshal(uischema.ActionEvent{
			DocumentID: ui.SettingsSlotID,
			Slot:       uischema.SlotNativeSettings,
			Revision:   1,
			ActionID:   ui.ActionSaveSettings,
			Values: map[string]json.RawMessage{
				ui.FieldAutoTitleMode:           json.RawMessage(`"native_only"`),
				ui.FieldSSEStallRecoveryEnabled: json.RawMessage(fmt.Sprintf("%t", enabled)),
				ui.FieldSSEStallThresholdSec:    json.RawMessage(`"sec_180"`),
				ui.FieldSSEStallMaxRetries:      json.RawMessage(fmt.Sprintf(`"retry_%d"`, maxRetries)),
			},
		})
		if err := h.TriggerUIAction(pluginapi.UIActionRequest{
			SurfaceID: ui.SettingsSlotID,
			SlotID:    ui.SettingsSlotID,
			ActionID:  ui.ActionSaveSettings,
			Payload:   payload,
		}); err != nil {
			t.Fatalf("TriggerUIAction save settings: %v", err)
		}
	}
	return h, p
}

func TestSSEStallRecoverySoftCancelAndResume(t *testing.T) {
	var spawns, prompts, loads, cancels atomic.Int32
	var seenMu sync.Mutex
	var seenPrompts []string

	h, _ := newTestPluginHarnessForStall(t, Options{
		StallLogFunc: func(string) {},
		Spawn: newStallMockSpawn(stallMockConfig{
			spawnCount:       &spawns,
			promptCalls:      &prompts,
			loadCalls:        &loads,
			cancelCalls:      &cancels,
			stallAttempts:    1,
			ignoreSoftCancel: false,
			mu:               &seenMu,
			seenPrompts:      &seenPrompts,
		}),
	}, true, 2)

	res, events, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID:  presets.EngineAntigravity,
		SessionID: "plume-soft-1",
		TurnID:    "turn-soft-1",
		Text:      "solve task",
	})
	if err != nil {
		t.Fatalf("RunEngineTurn: %v", err)
	}
	if res.StopReason != "done" {
		t.Fatalf("StopReason = %q, want done (err=%q)", res.StopReason, res.ErrorMessage)
	}
	if !strings.Contains(res.Text, "partial-before-stall") || !strings.Contains(res.Text, "resumed-finish") {
		t.Fatalf("expected merged partial + resumed text, got %q", res.Text)
	}
	if spawns.Load() != 1 {
		t.Fatalf("soft cancel succeeded, must reuse same process without respawn; spawns=%d", spawns.Load())
	}
	if cancels.Load() == 0 {
		t.Fatal("expected session/cancel sent during soft recovery")
	}
	sawRetry := false
	for _, ev := range events {
		if ev.Kind == "retry" && ev.Attempt == 1 && ev.MaxAttempts == 2 {
			sawRetry = true
		}
	}
	if !sawRetry {
		t.Fatalf("expected retry event emitted during recovery, got events=%+v", events)
	}
	seenMu.Lock()
	defer seenMu.Unlock()
	if len(seenPrompts) < 2 || seenPrompts[1] != antigravity.SSEStallResumePrompt {
		t.Fatalf("expected anti-duplication resume prompt on attempt 2, got %v", seenPrompts)
	}
}

func TestSSEStallRecoveryHardRestartWithSessionLoad(t *testing.T) {
	var spawns, prompts, loads, cancels atomic.Int32
	h, _ := newTestPluginHarnessForStall(t, Options{
		StallLogFunc: func(string) {},
		Spawn: newStallMockSpawn(stallMockConfig{
			spawnCount:       &spawns,
			promptCalls:      &prompts,
			loadCalls:        &loads,
			cancelCalls:      &cancels,
			stallAttempts:    1,
			ignoreSoftCancel: true,
		}),
	}, true, 2)

	res, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID:  presets.EngineAntigravity,
		SessionID: "plume-hard-1",
		TurnID:    "turn-hard-1",
		Text:      "hard stall task",
	})
	if err != nil {
		t.Fatalf("RunEngineTurn: %v", err)
	}
	if res.StopReason != "done" {
		t.Fatalf("StopReason = %q, want done (err=%q)", res.StopReason, res.ErrorMessage)
	}
	if spawns.Load() != 2 {
		t.Fatalf("expected hard restart spawning 2nd process, got spawns=%d", spawns.Load())
	}
	if loads.Load() < 1 {
		t.Fatalf("expected session/load called on restarted process, got loads=%d", loads.Load())
	}
	if !strings.Contains(res.Text, "partial-before-stall") || !strings.Contains(res.Text, "resumed-finish") {
		t.Fatalf("expected merged text after restart+load, got %q", res.Text)
	}
}

func TestSSEStallRecoveryAbortsWhenSessionLoadFails(t *testing.T) {
	var spawns, prompts, loads, cancels atomic.Int32
	h, _ := newTestPluginHarnessForStall(t, Options{
		StallLogFunc: func(string) {},
		Spawn: newStallMockSpawn(stallMockConfig{
			spawnCount:       &spawns,
			promptCalls:      &prompts,
			loadCalls:        &loads,
			cancelCalls:      &cancels,
			stallAttempts:    1,
			ignoreSoftCancel: true,
			failLoad:         true,
		}),
	}, true, 2)

	res, events, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID:  presets.EngineAntigravity,
		SessionID: "plume-fail-load",
		TurnID:    "turn-fail-load",
		Text:      "reload fail task",
	})
	if err != nil {
		t.Fatalf("RunEngineTurn: %v", err)
	}
	if res.StopReason != "stalled" {
		t.Fatalf("StopReason = %q, want stalled when session/load fails", res.StopReason)
	}
	if !strings.Contains(res.Text, "partial-before-stall") {
		t.Fatalf("must preserve streamed text on reload failure, got %q", res.Text)
	}
	if prompts.Load() != 1 {
		t.Fatalf("must NOT send resume prompt onto blank fallback session; prompts=%d", prompts.Load())
	}
	sawWarn := false
	for _, ev := range events {
		if ev.Kind == "warning" {
			sawWarn = true
		}
	}
	if !sawWarn {
		t.Fatal("expected warning event when session/load failed")
	}
}

func TestSSEStallRecoveryExhaustsBudgetAndReturnsStalled(t *testing.T) {
	var spawns, prompts, loads, cancels atomic.Int32
	h, _ := newTestPluginHarnessForStall(t, Options{
		StallLogFunc: func(string) {},
		Spawn: newStallMockSpawn(stallMockConfig{
			spawnCount:       &spawns,
			promptCalls:      &prompts,
			loadCalls:        &loads,
			cancelCalls:      &cancels,
			stallAttempts:    10, // 持续静默直到耗尽预算
			ignoreSoftCancel: false,
		}),
	}, true, 1)

	res, events, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID:  presets.EngineAntigravity,
		SessionID: "plume-exhaust",
		TurnID:    "turn-exhaust",
		Text:      "forever stall",
	})
	if err != nil {
		t.Fatalf("RunEngineTurn: %v", err)
	}
	if res.StopReason != "stalled" {
		t.Fatalf("StopReason = %q, want stalled after retry budget exhausted", res.StopReason)
	}
	if !strings.Contains(res.Text, "partial-before-stall") {
		t.Fatalf("must preserve partial streamed text when exhausted, got %q", res.Text)
	}
	if prompts.Load() != 2 {
		t.Fatalf("maxRetries=1 should execute 1 initial + 1 recovery = 2 prompts, got %d", prompts.Load())
	}
	sawWarn := false
	for _, ev := range events {
		if ev.Kind == "warning" {
			sawWarn = true
		}
	}
	if !sawWarn {
		t.Fatal("expected warning event on budget exhaustion")
	}
}

func TestSSEStallRecoverySkipsHardRestartWhenSiblingTurnActive(t *testing.T) {
	var spawns, prompts, loads, cancels atomic.Int32
	siblingRelease := make(chan struct{})
	h, _ := newTestPluginHarnessForStall(t, Options{
		StallLogFunc: func(string) {},
		Spawn: newStallMockSpawn(stallMockConfig{
			spawnCount:         &spawns,
			promptCalls:        &prompts,
			loadCalls:          &loads,
			cancelCalls:        &cancels,
			stallAttempts:      5,
			ignoreSoftCancel:   true,
			respondOtherSessOK: true,
			siblingRelease:     siblingRelease,
		}),
	}, true, 2)

	var (
		wg         sync.WaitGroup
		resStalled pluginapi.EngineTurnResult
		resSibling pluginapi.EngineTurnResult
		err1, err2 error
	)

	wg.Add(2)
	go func() {
		defer wg.Done()
		resSibling, _, err2 = h.RunEngineTurn(pluginapi.EngineTurnRequest{
			EngineID:  presets.EngineAntigravity,
			SessionID: "plume-sibling",
			TurnID:    "turn-sibling",
			Text:      "healthy-sibling",
		})
	}()
	// 稍等兄弟会话注册活跃后再发卡死会话，模拟同共享进程双会话并发。
	time.Sleep(30 * time.Millisecond)
	go func() {
		defer wg.Done()
		defer close(siblingRelease)
		resStalled, _, err1 = h.RunEngineTurn(pluginapi.EngineTurnRequest{
			EngineID:  presets.EngineAntigravity,
			SessionID: "plume-stalled",
			TurnID:    "turn-stalled",
			Text:      "stalled-primary",
		})
	}()

	wg.Wait()

	if err1 != nil || err2 != nil {
		t.Fatalf("unexpected RPC errors: err1=%v err2=%v", err1, err2)
	}
	if resSibling.StopReason != "done" || !strings.Contains(resSibling.Text, "sibling-ok") {
		t.Fatalf("sibling turn on shared process must NOT be killed, got %+v", resSibling)
	}
	if resStalled.StopReason != "stalled" {
		t.Fatalf("stalled turn should safely exit stalled without killing shared process, got %+v", resStalled)
	}
	if spawns.Load() != 1 {
		t.Fatalf("must NOT respawn shared process while sibling turn active; spawns=%d", spawns.Load())
	}
}

func TestSSEStallSettingsValidationPersistenceNoRetireAndNativeUI(t *testing.T) {
	var spawns atomic.Int32
	srv, p, err := NewServer(Options{
		Resolve: func(_ context.Context, spec enginekit.ResolveBinarySpec) (enginekit.ResolveResult, error) {
			if spec.Binary == "agy" {
				return enginekit.ResolveResult{Found: true, Path: "/mock/agy", Fingerprint: "fp", Platform: "darwin"}, nil
			}
			return enginekit.ResolveResult{Found: false, Platform: "darwin"}, nil
		},
		Spawn: func(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
			if len(spec.Args) == 1 && spec.Args[0] == "--version" {
				return newVersionOutputProc("agy 1.6.1\n"), nil
			}
			spawns.Add(1)
			return newFakeACPProcess("", func(req map[string]any, emit func(any)) {
				if m, _ := req["method"].(string); m == "initialize" {
					emit(map[string]any{"jsonrpc": "2.0", "id": req["id"], "result": map[string]any{"protocolVersion": 1}})
				}
			}), nil
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer p.DisposeAll()
	h := plugintest.New(t, srv, plugintest.WithAllCapabilities())
	if err := h.MountUI(pluginapi.UIMountRequest{SurfaceID: ui.SettingsSlotID, SlotID: ui.SettingsSlotID, Kind: pluginapi.UISlotNativeSettings}); err != nil {
		t.Fatalf("MountUI: %v", err)
	}
	host := p.boundHost()
	if host == nil {
		t.Fatal("expected bound host after MountUI")
	}

	// 预热共享连接池，验证仅修改 SSE 自动恢复设置绝不退休活跃连接池。
	pool, err := p.ensurePoolFor(presets.Default())
	if err != nil {
		t.Fatalf("ensurePoolFor: %v", err)
	}
	if _, err := pool.Acquire(context.Background(), "antigravity:test", enginekit.ProcessSpec{Binary: "/mock/agy"}); err != nil {
		t.Fatalf("Acquire: %v", err)
	}

	// 越界参数拦截。
	if _, _, err := p.applySaveSettings(context.Background(), host, saveSettingsInput{
		SSEStallRecoveryEnabled: true,
		SSEStallThresholdSec:    30,
		SSEStallMaxRetries:      2,
	}); err == nil {
		t.Fatal("expected threshold=30s rejected")
	}
	if _, _, err := p.applySaveSettings(context.Background(), host, saveSettingsInput{
		SSEStallRecoveryEnabled: true,
		SSEStallThresholdSec:    180,
		SSEStallMaxRetries:      9,
	}); err == nil {
		t.Fatal("expected maxRetries=9 rejected")
	}

	// 通过真实 UIAction 保存：不退休连接池，且持久化重读一致。
	savePayload, _ := json.Marshal(uischema.ActionEvent{
		DocumentID: ui.SettingsSlotID,
		Slot:       uischema.SlotNativeSettings,
		Revision:   1,
		ActionID:   ui.ActionSaveSettings,
		Values: map[string]json.RawMessage{
			ui.FieldAutoTitleMode:           json.RawMessage(`"native_only"`),
			ui.FieldSSEStallRecoveryEnabled: json.RawMessage(`true`),
			ui.FieldSSEStallThresholdSec:    json.RawMessage(`"sec_300"`),
			ui.FieldSSEStallMaxRetries:      json.RawMessage(`"retry_3"`),
		},
	})
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: ui.SettingsSlotID,
		SlotID:    ui.SettingsSlotID,
		ActionID:  ui.ActionSaveSettings,
		Payload:   savePayload,
	}); err != nil {
		t.Fatalf("TriggerUIAction save: %v", err)
	}
	if pool.Size() != 1 {
		t.Fatalf("changing SSE recovery settings must NOT retire pool: poolSize=%d", pool.Size())
	}

	// 清空内存缓存后从宿主 Settings Store 重新读回验证持久化。
	p.mu.Lock()
	p.cachedSettings = nil
	p.mu.Unlock()
	reloaded := p.getSettings(context.Background(), host)
	if !reloaded.SSEStallRecoveryEnabled || reloaded.SSEStallThresholdSec != 300 || reloaded.SSEStallMaxRetries != 3 {
		t.Fatalf("reloaded settings mismatch: %+v", reloaded)
	}

	// 校验中英文原生设置文档 Schema 合法性及 Action 校验。
	for _, loc := range []string{"zh-CN", "en"} {
		st := p.buildSettingsState(context.Background(), host)
		st.Locale = loc
		doc := ui.BuildNativeSettingsDocument(st)
		if err := doc.Validate(); err != nil {
			t.Fatalf("locale %s doc.Validate: %v", loc, err)
		}
		raw, _ := json.Marshal(doc)
		if _, err := uischema.DecodeDocument(raw); err != nil {
			t.Fatalf("locale %s DecodeDocument: %v", loc, err)
		}
		if err := uischema.ValidateAction(doc, uischema.ActionEvent{
			DocumentID: doc.ID,
			Slot:       doc.Slot,
			Revision:   1,
			ActionID:   ui.ActionSaveSettings,
			Values: map[string]json.RawMessage{
				ui.FieldOverridePath:            json.RawMessage(`""`),
				ui.FieldOverridePathGemini:      json.RawMessage(`""`),
				ui.FieldOverridePathOpenCode:    json.RawMessage(`""`),
				ui.FieldOverridePathKiro:        json.RawMessage(`""`),
				ui.FieldOverridePathQwen:        json.RawMessage(`""`),
				ui.FieldAutoTitleMode:           json.RawMessage(`"native_only"`),
				ui.FieldSSEStallRecoveryEnabled: json.RawMessage(`true`),
				ui.FieldSSEStallThresholdSec:    json.RawMessage(`"sec_300"`),
				ui.FieldSSEStallMaxRetries:      json.RawMessage(`"retry_3"`),
			},
		}); err != nil {
			t.Fatalf("locale %s ValidateAction failed: %v", loc, err)
		}
	}
}
