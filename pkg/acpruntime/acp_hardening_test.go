// acp_hardening_test.go 端到端验证终态用量缓存口径归一、共享池安全取消子孙清理、
// 可选 90% 主动代压守卫（含防正文污染隔离与失败降级）以及有界 Briefing 双预算裁剪。
package acpruntime

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

type testCompactingDialect struct {
	acpkit.BaseDialect
	slashCmd  string
	rpcMethod string
}

func (d testCompactingDialect) CompactMethod() string       { return d.rpcMethod }
func (d testCompactingDialect) CompactSlashCommand() string { return d.slashCmd }

func TestAutoCompactSettingsValidationAndConditionalUI(t *testing.T) {
	if _, err := ValidateAutoCompactThresholdPct(50); err == nil {
		t.Fatal("expected threshold < 70 rejected")
	}
	if _, err := ValidateAutoCompactThresholdPct(99); err == nil {
		t.Fatal("expected threshold > 95 rejected")
	}
	if got, err := ValidateAutoCompactThresholdPct(0); err != nil || got != DefaultAutoCompactThresholdPct {
		t.Fatalf("0 should normalize to default 90, got (%d, %v)", got, err)
	}
	if defaultSettings().AutoCompactEnabled {
		t.Fatal("AutoCompactEnabled must default to false")
	}

	// 不支持 CompactionDialect 的引擎不得渲染主动代压开关。
	noCompDoc := BuildNativeSettingsDocument(NativeSettingsState{
		SlotID: "demo-settings",
		Engine: EngineSpec{ID: "demo", DisplayName: "Demo (ACP)", Binary: "demo"},
		Locale: "zh-Hans",
	})
	rawNo, _ := json.Marshal(noCompDoc)
	if strings.Contains(string(rawNo), FieldAutoCompactEnabled) {
		t.Fatalf("unexpected auto_compact fields on non-compacting engine: %s", string(rawNo))
	}

	// 支持 CompactionDialect 的引擎必须渲染开关与阈值选项。
	compDoc := BuildNativeSettingsDocument(NativeSettingsState{
		SlotID: "demo-settings",
		Engine: EngineSpec{
			ID:          "demo",
			DisplayName: "Demo (ACP)",
			Binary:      "demo",
			Dialect:     testCompactingDialect{BaseDialect: acpkit.BaseDialect{ProviderName: "demo"}, slashCmd: "/compact"},
		},
		Locale: "en",
	})
	rawYes, _ := json.Marshal(compDoc)
	if !strings.Contains(string(rawYes), FieldAutoCompactEnabled) || !strings.Contains(string(rawYes), FieldAutoCompactThresholdPct) {
		t.Fatalf("expected auto_compact fields on compacting engine: %s", string(rawYes))
	}
}

func TestStandardTurnUsageNormalizationAndBoundedBriefing(t *testing.T) {
	var (
		mu          sync.Mutex
		seenPrompts []string
	)
	spawn := func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
		return newFakeACPProcess(301, func(p *fakeACPProcess, method string, id, params json.RawMessage) {
			switch method {
			case "initialize":
				p.replyOK(id, initCapsWithResume())
			case "session/new":
				p.replyOK(id, map[string]any{"sessionId": "sess-norm-1"})
			case "session/prompt":
				mu.Lock()
				seenPrompts = append(seenPrompts, extractPromptText(params))
				mu.Unlock()
				p.notify("session/update", map[string]any{
					"sessionId": "sess-norm-1",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "done"},
					},
				})
				// 模拟 OpenAI/Gemini 风格：inputTokens=10000 已包含 cachedReadTokens=8000，totalTokens=10500。
				p.replyOK(id, map[string]any{
					"stopReason": "end_turn",
					"usage": map[string]any{
						"inputTokens":      10000,
						"outputTokens":     500,
						"cachedReadTokens": 8000,
						"totalTokens":      10500,
					},
				})
			}
		}), nil
	}

	cfg := newRecoveryTestConfig(spawn)
	cfg.Engine.PromptBudgetBytes = 20 * 1024
	srv, plug, err := NewServer(cfg)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()
	h := plugintest.New(t, srv, plugintest.WithAllCapabilities())

	// 构造超过 16 KiB 的旧对话 Briefing，验证最旧轮次被从头部裁剪而最新轮次完整保留。
	var lines []string
	lines = append(lines, "<conversation_handoff_briefing>", "Prior conversation context carried into this session (oldest to newest excerpt):")
	for i := 0; i < 40; i++ {
		lines = append(lines, "[User] old-turn-marker-"+strings.Repeat("a", 500))
	}
	lines = append(lines, "[Assistant] latest-critical-decision-marker")
	lines = append(lines, "</conversation_handoff_briefing>")

	res, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		TurnID:    "turn-norm-1",
		SessionID: "plume-sess-norm",
		EngineID:  "demo",
		Text:      "proceed",
		Briefing:  strings.Join(lines, "\n"),
		CWD:       t.TempDir(),
	})
	if err != nil {
		t.Fatalf("RunEngineTurn: %v", err)
	}
	if res.InputTokens != 2000 || res.CacheReadTokens != 8000 || res.OutputTokens != 500 {
		t.Fatalf("expected uncached InputTokens=2000 CacheRead=8000 Output=500, got %+v", res)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seenPrompts) != 1 {
		t.Fatalf("expected 1 prompt, got %d", len(seenPrompts))
	}
	if !strings.Contains(seenPrompts[0], "latest-critical-decision-marker") {
		t.Fatalf("expected newest briefing turn preserved, prompt len=%d", len(seenPrompts[0]))
	}
	if !strings.Contains(seenPrompts[0], "</conversation_handoff_briefing>") {
		t.Fatalf("expected closing briefing tag intact")
	}
	if strings.Contains(seenPrompts[0], "old-turn-marker-"+strings.Repeat("a", 500)) && len(seenPrompts[0]) > 20*1024 {
		t.Fatalf("expected briefing bounded within budget, got len=%d", len(seenPrompts[0]))
	}
}

func TestPreTurnAutoCompactRunsBeforeTurnAndIsolatesOutput(t *testing.T) {
	var (
		mu      sync.Mutex
		prompts []string
	)
	spawn := func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
		return newFakeACPProcess(302, func(p *fakeACPProcess, method string, id, params json.RawMessage) {
			switch method {
			case "initialize":
				p.replyOK(id, initCapsWithResume())
			case "session/new":
				p.replyOK(id, map[string]any{"sessionId": "sess-cmp-1"})
			case "session/resume":
				p.replyOK(id, map[string]any{"sessionId": "sess-cmp-1"})
			case "session/set_config_option":
				p.replyOK(id, map[string]any{"configOptions": []any{}})
			case "session/set_mode":
				p.replyOK(id, map[string]any{})
			case "session/prompt":
				txt := extractPromptText(params)
				mu.Lock()
				prompts = append(prompts, txt)
				mu.Unlock()
				if strings.TrimSpace(txt) == "/compact" {
					// 压缩期间回传的助手文本与思考流不得泄漏进本轮用户回复正文。
					p.notify("session/update", map[string]any{
						"sessionId": "sess-cmp-1",
						"update": map[string]any{
							"sessionUpdate": "agent_thought_chunk",
							"content":       map[string]any{"type": "text", "text": "internal compact thought"},
						},
					})
					p.notify("session/update", map[string]any{
						"sessionId": "sess-cmp-1",
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "Compacted summary ok"},
						},
					})
					p.replyOK(id, map[string]any{"stopReason": "end_turn"})
					return
				}
				// 首轮推高水位 95000 / 100000，第二轮为正常回复。
				p.notify("session/update", map[string]any{
					"sessionId": "sess-cmp-1",
					"update": map[string]any{
						"sessionUpdate": "usage_update",
						"used":          95000,
						"size":          100000,
					},
				})
				p.notify("session/update", map[string]any{
					"sessionId": "sess-cmp-1",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "real reply"},
					},
				})
				p.replyOK(id, map[string]any{"stopReason": "end_turn"})
			}
		}), nil
	}

	cfg := newRecoveryTestConfig(spawn)
	cfg.Engine.Dialect = testCompactingDialect{
		BaseDialect: acpkit.BaseDialect{ProviderName: "demo"},
		slashCmd:    "/compact",
	}
	srv, plug, err := NewServer(cfg)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()
	plug.setCachedModelsForTest([]DiscoveredModel{{ID: "m1", Name: "M1", ContextWindow: 100000}})

	h := plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithSettings(map[string]any{
			SettingKeyAutoCompactEnabled:      true,
			SettingKeyAutoCompactThresholdPct: 90,
		}),
	)

	cwd := t.TempDir()
	// 第 1 轮：建立会话并将峰值推到 95000/100000（95%）。
	res1, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		TurnID:             "t1",
		SessionID:          "sess-auto-cmp",
		EngineID:           "demo",
		ModelID:            "m1",
		Text:               "first question",
		SystemPromptAppend: "RULE_REINJECT_ME",
		CWD:                cwd,
	})
	if err != nil || res1.StopReason != "done" {
		t.Fatalf("turn 1 failed: res=%+v err=%v", res1, err)
	}

	// 第 2 轮：命中 95% >= 90%，应先发 /compact，再发用户消息且重注 RULE_REINJECT_ME。
	res2, events2, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		TurnID:             "t2",
		SessionID:          "sess-auto-cmp",
		EngineID:           "demo",
		ModelID:            "m1",
		Text:               "second question",
		SystemPromptAppend: "RULE_REINJECT_ME",
		CWD:                cwd,
	})
	if err != nil || res2.StopReason != "done" {
		t.Fatalf("turn 2 failed: res=%+v err=%v", res2, err)
	}
	if res2.Text != "real reply" {
		t.Fatalf("compaction output leaked into turn 2 text: got %q", res2.Text)
	}
	if res2.Thinking != "" {
		t.Fatalf("compaction thinking leaked into turn 2: got %q", res2.Thinking)
	}

	sawCompactionEvent := false
	for _, ev := range events2 {
		if ev.Kind == "compaction" && !ev.IsError && strings.Contains(ev.Text, "Compacted summary ok") {
			sawCompactionEvent = true
		}
	}
	if !sawCompactionEvent {
		t.Fatalf("expected compaction event on turn 2, got events=%+v", events2)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(prompts) != 3 {
		t.Fatalf("expected 3 prompts (turn1, /compact, turn2), got %d: %+v", len(prompts), prompts)
	}
	if strings.TrimSpace(prompts[1]) != "/compact" {
		t.Fatalf("expected second prompt to be /compact, got %q", prompts[1])
	}
	if !strings.Contains(prompts[2], "RULE_REINJECT_ME") || !strings.Contains(prompts[2], "second question") {
		t.Fatalf("expected system prompt reinjected after pre-turn compact, got %q", prompts[2])
	}
}

func TestPreTurnAutoCompactFailureEmitsWarningAndContinuesTurn(t *testing.T) {
	spawn := func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
		return newFakeACPProcess(303, func(p *fakeACPProcess, method string, id, params json.RawMessage) {
			switch method {
			case "initialize":
				p.replyOK(id, initCapsWithResume())
			case "session/new":
				p.replyOK(id, map[string]any{"sessionId": "sess-cmp-err"})
			case "session/resume":
				p.replyOK(id, map[string]any{"sessionId": "sess-cmp-err"})
			case "session/set_config_option":
				p.replyOK(id, map[string]any{"configOptions": []any{}})
			case "session/prompt":
				txt := strings.TrimSpace(extractPromptText(params))
				if txt == "/compact" {
					p.replyErr(id, -32603, "compact busy")
					return
				}
				p.notify("session/update", map[string]any{
					"sessionId": "sess-cmp-err",
					"update": map[string]any{
						"sessionUpdate": "usage_update",
						"used":          92000,
						"size":          100000,
					},
				})
				p.notify("session/update", map[string]any{
					"sessionId": "sess-cmp-err",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "still answered"},
					},
				})
				p.replyOK(id, map[string]any{"stopReason": "end_turn"})
			}
		}), nil
	}

	cfg := newRecoveryTestConfig(spawn)
	cfg.Engine.Dialect = testCompactingDialect{
		BaseDialect: acpkit.BaseDialect{ProviderName: "demo"},
		slashCmd:    "/compact",
	}
	srv, plug, err := NewServer(cfg)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()
	plug.setCachedModelsForTest([]DiscoveredModel{{ID: "m1", Name: "M1", ContextWindow: 100000}})
	h := plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithSettings(map[string]any{
			SettingKeyAutoCompactEnabled:      true,
			SettingKeyAutoCompactThresholdPct: 90,
		}),
	)

	cwd := t.TempDir()
	if _, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		TurnID: "t1", SessionID: "sess-cmp-fail", EngineID: "demo", ModelID: "m1", Text: "first", CWD: cwd,
	}); err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	res2, events2, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		TurnID: "t2", SessionID: "sess-cmp-fail", EngineID: "demo", ModelID: "m1", Text: "second", CWD: cwd,
	})
	if err != nil || res2.StopReason != "done" || res2.Text != "still answered" {
		t.Fatalf("expected turn 2 to continue gracefully after compact failure, got res=%+v err=%v", res2, err)
	}
	sawWarn := false
	for _, ev := range events2 {
		if ev.Kind == "warning" && strings.Contains(ev.Text, "compact busy") {
			sawWarn = true
		}
	}
	if !sawWarn {
		t.Fatalf("expected warning event on pre-turn compact failure, got events=%+v", events2)
	}
}

func TestCancelDescendantCleanupGuardsSharedPoolAndDaemon(t *testing.T) {
	var (
		mu          sync.Mutex
		killCalls   int
		killedRoot  int
		killedBaseN int
	)
	cfg := newRecoveryTestConfig(nil)
	cfg.Options.SnapshotDescendants = func(_ context.Context, _ int) map[int]struct{} {
		return map[int]struct{}{9001: {}}
	}
	cfg.Options.KillNewDescendants = func(rootPID int, baseline map[int]struct{}, _ time.Duration) int {
		mu.Lock()
		killCalls++
		killedRoot = rootPID
		killedBaseN = len(baseline)
		mu.Unlock()
		return 1
	}

	plug := NewPlugin(cfg)
	defer plug.DisposeAll()
	bg := NewBackgroundTaskGuard()
	baseCh := plug.startDescendantBaseline(777)

	// 场景 1：共享池存在并发兄弟回合时，严禁执行差集清理。
	plug.registerActiveTurn(&activeTurnRecord{turnID: "t-a", profileKey: "prof-1"})
	plug.registerActiveTurn(&activeTurnRecord{turnID: "t-b", profileKey: "prof-1"})
	plug.cleanupTurnDescendants("prof-1", "t-a", "nat-1", 777, baseCh, bg)
	mu.Lock()
	if killCalls != 0 {
		mu.Unlock()
		t.Fatalf("expected skip cleanup when sibling active turn shares profile, got %d calls", killCalls)
	}
	mu.Unlock()
	plug.unregisterActiveTurn("t-b")

	// 场景 2：存在常驻 BackgroundGuardTransport 时，严禁误杀后台服务。
	bg.ObserveToolEvent("nat-1", BackgroundGuardEvent{
		ToolCallID:  "tc-daemon",
		RawToolName: "run_command",
		RawInput:    map[string]any{"is_daemon": true},
	})
	plug.cleanupTurnDescendants("prof-1", "t-a", "nat-1", 777, baseCh, bg)
	mu.Lock()
	if killCalls != 0 {
		mu.Unlock()
		t.Fatalf("expected skip cleanup under BackgroundGuardTransport, got %d calls", killCalls)
	}
	mu.Unlock()
	bg.ClearSession("nat-1")

	// 场景 3：单活跃回合且无常驻保护时，执行差集清理。
	plug.cleanupTurnDescendants("prof-1", "t-a", "nat-1", 777, baseCh, bg)
	mu.Lock()
	gotCalls, gotRoot, gotBase := killCalls, killedRoot, killedBaseN
	mu.Unlock()
	if gotCalls != 1 || gotRoot != 777 || gotBase != 1 {
		t.Fatalf("expected 1 cleanup call (root=777, base=1), got calls=%d root=%d base=%d", gotCalls, gotRoot, gotBase)
	}
}

func (p *Plugin) setCachedModelsForTest(models []DiscoveredModel) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lastDiscovery = &DiscoverModelsResult{
		Catalog: DiscoveredCatalog{
			SchemaVersion: CatalogCacheSchemaVersion,
			EngineID:      p.cfg.Engine.ID,
			Models:        models,
		},
	}
}
