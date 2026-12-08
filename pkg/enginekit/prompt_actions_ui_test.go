// prompt_actions_ui_test.go 覆盖提示词拼装、动作统一路由与标准原生设置页/手动刷新配额表盘契约。
package enginekit

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func TestAssembleTurnPromptModes(t *testing.T) {
	// 1. 回退模式 + ResetSession：同时注入系统指令与交接摘要。
	res := AssembleTurnPrompt(PromptAssemblyInput{
		UserText:           "hello world",
		Briefing:           "prior summary",
		SystemPromptAppend: "be concise",
		ResetSession:       true,
	})
	if !res.ShouldResetBinding || !res.DeliveredBriefing || !res.NextBriefingDelivered {
		t.Fatalf("unexpected flags: %+v", res)
	}
	if !strings.Contains(res.CombinedText, "<plume_system_instructions>") ||
		!strings.Contains(res.CombinedText, "<plume_context_briefing>") ||
		!strings.HasSuffix(res.CombinedText, "hello world") {
		t.Fatalf("unexpected combined prompt: %q", res.CombinedText)
	}

	// 2. 原生支持系统提示通道时，不包装 XML 系统指令。
	native := AssembleTurnPrompt(PromptAssemblyInput{
		UserText:                      "next turn",
		SystemPromptAppend:            "native rules",
		IsNewSession:                  true,
		SystemPromptSupportedNatively: true,
	})
	if native.NativeSystemPrompt != "native rules" || native.CombinedText != "next turn" {
		t.Fatalf("unexpected native prompt assembly: %+v", native)
	}

	// 3. 压缩后重注触发 ConsumedReinject。
	reinject := AssembleTurnPrompt(PromptAssemblyInput{
		UserText:                 "continue",
		SystemPromptAppend:       "keep style",
		Briefing:                 "old briefing",
		BriefingAlreadyDelivered: true,
		PendingSystemReinject:    true,
	})
	if !reinject.ConsumedReinject || reinject.DeliveredBriefing || !strings.Contains(reinject.CombinedText, "keep style") {
		t.Fatalf("unexpected reinject result: %+v", reinject)
	}

	// 4. 斜杠命令跳过前置包装。
	slash := AssembleTurnPrompt(PromptAssemblyInput{
		UserText:           "/compact now",
		Briefing:           "summary",
		SystemPromptAppend: "rules",
		IsNewSession:       true,
	})
	if !slash.SkippedForSlashCommand || slash.CombinedText != "/compact now" {
		t.Fatalf("slash command should bypass wrapper: %+v", slash)
	}
}

func TestActionRouterDispatchAndTitleCleaning(t *testing.T) {
	var hit string
	router := ActionRouter{
		Default: func(_ context.Context, _ pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
			hit = "default"
			return pluginapi.EngineTurnResult{StopReason: "done"}, nil
		},
		Oneshot: func(_ context.Context, _ pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
			hit = "oneshot"
			return pluginapi.EngineTurnResult{StopReason: "done", Text: "ok"}, nil
		},
		Title: func(_ context.Context, _ pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
			hit = "title"
			return pluginapi.EngineTurnResult{StopReason: "done"}, nil
		},
		Fork: func(_ context.Context, _ pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
			hit = "fork"
			return pluginapi.EngineTurnResult{StopReason: "done"}, nil
		},
	}

	for _, tc := range []struct {
		action string
		src    string
		want   string
	}{
		{action: "", want: "default"},
		{action: ActionOneshot, want: "oneshot"},
		{action: ActionTitle, want: "title"},
		{action: ActionFork, src: "src-1", want: "fork"},
	} {
		hit = ""
		_, err := router.Dispatch(context.Background(), pluginsdk.EngineTurnRun{
			Request: pluginapi.EngineTurnRequest{SessionID: "dst-1", Action: tc.action, SourceSessionID: tc.src},
		})
		if err != nil || hit != tc.want {
			t.Fatalf("action %q got hit=%q err=%v", tc.action, hit, err)
		}
	}

	// 未实现动作返回 CodeUnsupported。
	_, err := router.Dispatch(context.Background(), pluginsdk.EngineTurnRun{
		Request: pluginapi.EngineTurnRequest{SessionID: "s1", Action: ActionCompact},
	})
	var perr *pluginapi.Error
	if !errors.As(err, &perr) || perr.Code != pluginapi.CodeUnsupported {
		t.Fatalf("expected CodeUnsupported for compact, got %v", err)
	}

	// fork 缺少 sourceSessionId 应返回 CodeInvalidArgument。
	_, err = router.Dispatch(context.Background(), pluginsdk.EngineTurnRun{
		Request: pluginapi.EngineTurnRequest{SessionID: "s1", Action: ActionFork},
	})
	if !errors.As(err, &perr) || perr.Code != pluginapi.CodeInvalidArgument {
		t.Fatalf("expected CodeInvalidArgument for fork without source, got %v", err)
	}

	// 已取消 ctx 直接返回 aborted。
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := router.Dispatch(cctx, pluginsdk.EngineTurnRun{Request: pluginapi.EngineTurnRequest{SessionID: "s1"}})
	if err != nil || res.StopReason != "aborted" {
		t.Fatalf("expected aborted on cancelled ctx, got res=%+v err=%v", res, err)
	}

	if clean := CleanSessionTitle("\n# 「优化引擎缓存」！\nsecond line", 20); clean != "「优化引擎缓存」" {
		t.Fatalf("unexpected cleaned title: %q", clean)
	}
	if p := BuildTitlePrompt("How do I fix race?", "Use a mutex."); !strings.Contains(p, "How do I fix race?") {
		t.Fatalf("unexpected title prompt: %q", p)
	}
}

func TestUIBuildersValidateInBothLocales(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	reset := now.Add(95 * time.Minute)
	for _, loc := range []string{pluginapi.LocaleZhHans, pluginapi.LocaleEn} {
		settingsDoc := BuildNativeSettingsDocument(NativeSettingsSpec{
			SlotID:          "demo_settings",
			Title:           "Demo Engine",
			Subtitle:        "CLI Bridge",
			Locale:          loc,
			Now:             now,
			KPIs:            []KPISpec{{Key: "Status", Value: "Ready", Tone: uischema.ToneSuccess}},
			Alerts:          []CalloutSpec{{Title: "Hint", Text: "Manual quota refresh", Tone: uischema.ToneNeutral}},
			TopActionID:     "verify",
			TopActionLabel:  "Verify",
			PreferenceNodes: []uischema.Node{{Kind: uischema.NodeToggle, ID: "auto", Label: "Auto", Value: true}},
			SaveActionID:    "save",
			Quota: &QuotaSectionSpec{
				ActionID:  "refresh_quota",
				FetchedAt: now,
				Windows:   []QuotaWindow{{Label: "5h Window", RemainingPercent: 72, ResetAt: &reset}},
			},
			Models: []pluginapi.EngineModel{{ModelID: "m1", Name: "Model One", ContextWindow: 128000, SupportsThinking: true}},
			Diagnostics: []KVItem{
				{Key: "Binary", Value: "/usr/local/bin/demo", Mono: true},
			},
		})
		if err := settingsDoc.Validate(); err != nil {
			t.Fatalf("locale %s native_settings invalid: %v", loc, err)
		}

		// 空态且未就绪时 rail_meter 应隐藏。
		hidden := BuildRailMeterDocument(RailMeterSpec{SlotID: "demo_meter", Title: "Demo", Locale: loc})
		if !hidden.Hidden {
			t.Fatalf("locale %s expected hidden rail_meter when unready and empty", loc)
		}

		// 就绪但未查配额时展示手动查询按钮，绝无自动后台刷配额逻辑。
		manual := BuildRailMeterDocument(RailMeterSpec{
			SlotID:              "demo_meter",
			Title:               "Demo",
			Locale:              loc,
			ReadyForManualQuery: true,
		})
		if manual.Hidden {
			t.Fatalf("expected visible manual-query rail_meter")
		}
		if err := manual.Document.Validate(); err != nil {
			t.Fatalf("locale %s manual rail_meter invalid: %v", loc, err)
		}
		hasRefreshBtn := false
		for _, n := range manual.Document.Nodes {
			if n.Kind == uischema.NodeButton && n.ID == DefaultRefreshQuotaActionID {
				hasRefreshBtn = true
			}
		}
		if !hasRefreshBtn {
			t.Fatalf("expected manual refresh button in rail_meter")
		}

		// 带配额窗口时生成 badge 与合法文档。
		loaded := BuildRailMeterDocument(RailMeterSpec{
			SlotID:    "demo_meter",
			Title:     "Demo",
			Locale:    loc,
			Now:       now,
			FetchedAt: now,
			Windows:   []QuotaWindow{{Label: "5h", RemainingPercent: 45, ResetAt: &reset}},
		})
		if loaded.Hidden || loaded.Document.Badge != "45%" {
			t.Fatalf("unexpected loaded rail_meter: %+v", loaded)
		}
		if err := loaded.Document.Validate(); err != nil {
			t.Fatalf("locale %s loaded rail_meter invalid: %v", loc, err)
		}
	}
}
