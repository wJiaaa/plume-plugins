package quotes

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestPickBilingualDeterministicAndOffsetWrap(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	def := DefaultSettings()

	zh := Pick("zh-Hans", def, now, 0)
	zhCN := Pick("zh-CN", def, now, 0)
	en := Pick("en", def, now, 0)
	if zh.Text == "" || en.Text == "" || zh.Text == en.Text {
		t.Fatalf("expected distinct non-empty bilingual quotes, got zh=%q en=%q", zh.Text, en.Text)
	}
	if zh.Text != zhCN.Text {
		t.Fatalf("expected deterministic zh quote across locale variants: %q vs %q", zh.Text, zhCN.Text)
	}
	if zh.UsingFallback || en.UsingFallback {
		t.Fatal("builtin source must not mark UsingFallback")
	}

	next := Pick("zh-Hans", def, now, 1)
	if next.Text == zh.Text || next.Total != zh.Total {
		t.Fatalf("expected offset=1 to pick a different quote: base=%+v next=%+v", zh, next)
	}
	wrapped := Pick("zh-Hans", def, now, zh.Total)
	if wrapped.Text != zh.Text {
		t.Fatalf("expected full-cycle offset to wrap back: base=%q wrapped=%q", zh.Text, wrapped.Text)
	}
	neg := Pick("zh-Hans", def, now, -1)
	if neg.Text == "" || neg.Text == zh.Text {
		t.Fatalf("expected negative offset handled cleanly, got %+v", neg)
	}
}

func TestPickCustomFallbackAndMixedSources(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

	// 1. custom 来源但列表为空时自动回退内置精选。
	emptyCustom := Settings{Enabled: true, Source: SourceCustom}
	sel := Pick("en", emptyCustom, now, 0)
	if sel.Text == "" || !sel.UsingFallback {
		t.Fatalf("expected fallback to builtin when custom list is empty, got %+v", sel)
	}

	// 2. custom 来源有语录时仅从自定义池挑选。
	custom := Settings{
		Enabled:      true,
		Source:       SourceCustom,
		CustomQuotes: []string{"Alpha line", "Beta line"},
	}
	c0 := Pick("en", custom, now, 0)
	c1 := Pick("en", custom, now, 1)
	if c0.UsingFallback || c0.Total != 2 || c0.Text == c1.Text {
		t.Fatalf("unexpected custom picks: c0=%+v c1=%+v", c0, c1)
	}
	if (c0.Text != "Alpha line" && c0.Text != "Beta line") || (c1.Text != "Alpha line" && c1.Text != "Beta line") {
		t.Fatalf("custom picks outside custom pool: c0=%q c1=%q", c0.Text, c1.Text)
	}

	// 3. mixed 来源将自定义语录与内置精选合并。
	mixed := Settings{
		Enabled:      true,
		Source:       SourceMixed,
		CustomQuotes: []string{"Custom first"},
	}
	mSel := Pick("zh-Hans", mixed, now, 0)
	if mSel.UsingFallback || mSel.Total != len(zhBuiltinQuotes)+1 {
		t.Fatalf("unexpected mixed selection: %+v", mSel)
	}
}

func TestParseAndSanitizeCustomQuotes(t *testing.T) {
	parsed, err := ParseCustomQuotes("  first\tline \r\n\n  second\x07line  \r\n  ")
	if err != nil {
		t.Fatalf("ParseCustomQuotes failed: %v", err)
	}
	if len(parsed) != 2 || parsed[0] != "first line" || parsed[1] != "secondline" {
		t.Fatalf("unexpected parsed quotes: %#v", parsed)
	}
	if got := FormatCustomQuotes(parsed); got != "first line\nsecondline" {
		t.Fatalf("unexpected formatted quotes: %q", got)
	}

	longLine := strings.Repeat("a", MaxQuoteRunes+20)
	clean := SanitizeQuote(longLine)
	if len([]rune(clean)) != MaxQuoteRunes+1 || !strings.HasSuffix(clean, "…") {
		t.Fatalf("expected truncated quote with ellipsis, got len=%d %q", len([]rune(clean)), clean)
	}

	if _, err := ParseCustomQuotes(strings.Repeat("x", MaxCustomInputRunes+1)); !errors.Is(err, ErrCustomInputTooLong) {
		t.Fatalf("expected ErrCustomInputTooLong, got %v", err)
	}

	tooMany := strings.Repeat("quote\n", MaxCustomQuotes+1)
	if _, err := ParseCustomQuotes(tooMany); !errors.Is(err, ErrCustomQuotesTooMany) {
		t.Fatalf("expected ErrCustomQuotesTooMany, got %v", err)
	}
}

func TestDurationUntilNextMidnight(t *testing.T) {
	now := time.Date(2026, 12, 7, 23, 59, 50, 0, time.Local)
	d := DurationUntilNextMidnight(now)
	if d != 11*time.Second {
		t.Fatalf("expected 11s until 00:00:01 next day, got %v", d)
	}
}
