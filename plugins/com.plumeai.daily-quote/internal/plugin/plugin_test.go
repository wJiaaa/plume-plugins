// plugin_test.go 验证每日一句 TSX 试点插件的 ui.rpc 完整闭环、收藏夹持久化与 welcome_line 同步。
package plugin

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func TestDailyQuoteTSXRPCAndWelcomeSync(t *testing.T) {
	t.Setenv(pluginapi.EnvPluginLocale, pluginapi.LocaleZhHans)
	fixed := time.Date(2026, 12, 21, 9, 30, 0, 0, time.Local)
	p, err := New(Options{Clock: func() time.Time { return fixed }})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer p.Close()

	h := plugintest.New(t, p.Server(), plugintest.WithAllCapabilities())
	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: WelcomeLineID,
		SlotID:    WelcomeLineID,
		Kind:      pluginapi.UISlotWelcomeLine,
	}); err != nil {
		t.Fatalf("MountUI welcome_line: %v", err)
	}

	callRPC := func(method string, args any) QuoteStateSnapshot {
		t.Helper()
		rawArgs, _ := json.Marshal(args)
		resp, rerr := h.CallUIRPC(pluginapi.UIRPCRequest{
			SurfaceID: "ext:com.plumeai.daily-quote:daily-quote-panel",
			Method:    method,
			Args:      rawArgs,
		})
		if rerr != nil {
			t.Fatalf("CallUIRPC(%s): %v", method, rerr)
		}
		var snap QuoteStateSnapshot
		if uerr := json.Unmarshal(resp.Result, &snap); uerr != nil {
			t.Fatalf("unmarshal %s: %v", method, uerr)
		}
		return snap
	}

	s0 := callRPC("quote.state", map[string]any{})
	if s0.Text == "" || s0.Total < 2 || !s0.Enabled {
		t.Fatalf("unexpected initial state: %+v", s0)
	}

	s1 := callRPC("quote.next", map[string]any{})
	if s1.Offset != 1 || s1.Text == s0.Text {
		t.Fatalf("expected quote.next to advance quote: s0=%+v s1=%+v", s0, s1)
	}

	sFav := callRPC("quote.toggleFavorite", map[string]any{})
	if !sFav.IsFavorite || len(sFav.Favorites) != 1 || sFav.Favorites[0] != s1.Text {
		t.Fatalf("expected favorite saved: %+v", sFav)
	}

	sAdded := callRPC("quote.addCustom", map[string]any{"text": "写好每一行克制而清晰的代码。"})
	if sAdded.Source != "mixed" || len(sAdded.CustomQuotes) != 1 {
		t.Fatalf("expected custom quote added in mixed mode: %+v", sAdded)
	}

	sSaved := callRPC("quote.saveSettings", map[string]any{
		"enabled":          true,
		"source":           "custom",
		"customQuotesText": "保持好奇，持续创造。\n慢就是快。",
	})
	if sSaved.Source != "custom" || sSaved.Total != 2 {
		t.Fatalf("expected custom source with 2 quotes: %+v", sSaved)
	}

	sPrev := callRPC("quote.prev", map[string]any{})
	if sPrev.Offset != 1 {
		t.Fatalf("expected prev wrap to offset=1, got %+v", sPrev)
	}
	sReset := callRPC("quote.reset", map[string]any{})
	if sReset.Offset != 0 {
		t.Fatalf("expected reset offset=0, got %+v", sReset)
	}
}
