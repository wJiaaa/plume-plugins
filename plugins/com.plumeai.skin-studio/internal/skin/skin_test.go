package skin

import (
	"testing"
)

func TestBuiltinPresetsAllValidAndResolvable(t *testing.T) {
	presets := BuiltinPresets()
	if len(presets) != 12 {
		t.Fatalf("expected 12 built-in presets, got %d", len(presets))
	}
	for _, p := range presets {
		if _, err := ValidateSkin(p.ToSkin()); err != nil {
			t.Fatalf("builtin preset %q failed ValidateSkin: %v", p.ID, err)
		}
		res := ToAppearanceResolvedSkin(p)
		if res.ID != p.ID || (res.Base != "light" && res.Base != "dark") {
			t.Fatalf("preset %q invalid resolved metadata: %+v", p.ID, res)
		}
		for k := range requiredOpaqueKeys {
			hex, ok := res.Colors[k]
			if !ok || len(hex) != 7 || hex[0] != '#' {
				t.Fatalf("preset %q missing opaque required color %q: got %q", p.ID, k, hex)
			}
		}
		for k := range res.Colors {
			if !appearanceHostColorKeys[k] {
				t.Fatalf("preset %q emitted disallowed host color key %q", p.ID, k)
			}
		}
		sw := ToSwatchPreview(p)
		if sw == nil || sw.Bg == "" || sw.Sidebar == "" || sw.Accent == "" {
			t.Fatalf("preset %q produced invalid SwatchPreview: %+v", p.ID, sw)
		}
	}
}

func TestColorParsingAndSecurityGuards(t *testing.T) {
	// Clawd Dark OKLCH & color-mix 求值
	res := ResolveSkinTokens(BuiltinPresets()[3].ToSkin())
	if _, ok := res.Colors["shell"]; !ok {
		t.Fatal("expected resolved shell token for Clawd Dark")
	}
	if _, ok := res.Colors["window-tint"]; !ok {
		t.Fatal("expected resolved window-tint color-mix token for Clawd Dark")
	}
	if !res.HasRadiusBtn || res.RadiusBtn != 7 || !res.HasRadiusPan || res.RadiusPanel != 14 {
		t.Fatalf("unexpected Clawd Dark radii: %+v", res)
	}

	// 拒绝 root-image 与 CSS 注入字符
	if IsValidTokenValue("root-image", "url(https://evil.test/x.png)") {
		t.Fatal("root-image must be rejected")
	}
	if IsValidTokenValue("card", "#ffffff; background: url(x)") {
		t.Fatal("CSS semicolon injection must be rejected")
	}

	// 低对比度应被 WCAG 2.1 拦截
	_, err := ValidateSkin(Skin{
		Name: "Low Contrast",
		Base: "light",
		Colors: SkinColors{
			BgRoot: "#FFFFFF", BgMain: "#FFFFFF", BgSidebar: "#FFFFFF",
			BgElevated: "#FFFFFF", BgHover: "#FFFFFF", BgActive: "#FFFFFF",
			TextPrimary: "#EEEEEE", TextSecondary: "#EEEEEE", TextTertiary: "#EEEEEE",
			Accent: "#2563EB", AccentDim: "#DBEAFE", Border: "#E4E4E7",
		},
	})
	if ErrorCodeOf(err) != ErrLowContrast {
		t.Fatalf("expected ErrLowContrast, got %v", err)
	}

	// Markdown 代码块围栏导入
	fenced := "```json\n" +
		`{"name":"Fenced Midnight","base":"dark","colors":{"bgRoot":"#0E0E10","bgMain":"#0A0A0C","bgSidebar":"#141417","bgElevated":"#141417","bgHover":"#1C1C20","bgActive":"#242428","textPrimary":"#E2E2E6","textSecondary":"#9E9EA6","textTertiary":"#7A7A82","accent":"#4B7CF5","accentDim":"#15203C","border":"#222226"}}` +
		"\n```"
	parsed, err := ParseSkinJSON(fenced)
	if err != nil || parsed.Name != "Fenced Midnight" {
		t.Fatalf("expected fenced JSON to parse cleanly, got skin=%+v err=%v", parsed, err)
	}
}

func TestValidateSkinCodeContrastAndMarkdownSuggestion(t *testing.T) {
	base := BuiltinPresets()[0].ToSkin()
	base.Tokens = map[string]string{
		"inline-code-bg": "color-mix(in srgb, var(--plume-ink) 5%, transparent)",
		"inline-code-fg": "#EAEAEA",
	}
	if _, err := ValidateSkin(base); ErrorCodeOf(err) != ErrLowContrast {
		t.Fatalf("expected ErrLowContrast for low inline-code-fg contrast, got %v", err)
	}

	base2 := BuiltinPresets()[0].ToSkin()
	base2.Tokens = map[string]string{
		"code-bg": "#F4F4F5",
		"code-fg": "#D8D8DC",
	}
	if _, err := ValidateSkin(base2); ErrorCodeOf(err) != ErrLowContrast {
		t.Fatalf("expected ErrLowContrast for low code-fg contrast, got %v", err)
	}

	tint := 5
	badMD := BuiltinPresets()[0].ToSkin()
	badMD.Markdown = &MarkdownSuggestion{Preset: "minimal", InlineStyle: "none", InlineTintPct: &tint}
	if _, err := ValidateSkin(badMD); ErrorCodeOf(err) != ErrInvalidMarkdown {
		t.Fatalf("expected ErrInvalidMarkdown for invalid markdown suggestion, got %v", err)
	}

	clawd := BuiltinPresets()[2]
	goodTint := 6
	clawd.Markdown = &MarkdownSuggestion{Preset: "codex", InlineStyle: "pill", InlineTintPct: &goodTint}
	resolved := ToAppearanceResolvedSkin(clawd)
	if resolved.CodeSize == nil || *resolved.CodeSize != 13 || resolved.CodeLineHeight == nil || *resolved.CodeLineHeight != 1.55 {
		t.Fatalf("expected Clawd Light code typography tokens in resolved skin, got %+v", resolved)
	}
	if resolved.CodeTrackingEm == nil || *resolved.CodeTrackingEm != -0.002 {
		t.Fatalf("expected Clawd Light code-tracking in resolved skin, got %+v", resolved)
	}
	if resolved.Markdown == nil || resolved.Markdown.Preset != "codex" || resolved.Markdown.InlineTintPct == nil || *resolved.Markdown.InlineTintPct != 6 {
		t.Fatalf("expected markdown suggestion in resolved skin, got %+v", resolved.Markdown)
	}
}

func TestWindowTintOmittedByDefaultAndPreservesExplicitAlpha(t *testing.T) {
	// 1. 未显式配置 window-tint 的内置预设与自定义皮肤不应回填不透明 bgRoot，交由宿主按材质策略派生默认半透叠色。
	plain := BuiltinPresets()[0]
	resolvedPlain := ToAppearanceResolvedSkin(plain)
	if tint, exists := resolvedPlain.Colors["window-tint"]; exists {
		t.Fatalf("preset %q without explicit window-tint should omit window-tint, got %q", plain.ID, tint)
	}

	// 2. Clawd 预设显式声明的 color-mix 半透明 window-tint 必须保留且带透明通道（#RRGGBBAA）。
	clawdDark := BuiltinPresets()[3]
	resolvedClawd := ToAppearanceResolvedSkin(clawdDark)
	if tint := resolvedClawd.Colors["window-tint"]; len(tint) != 9 || tint[0] != '#' {
		t.Fatalf("expected translucent #RRGGBBAA window-tint for Clawd Dark, got %q", tint)
	}

	// 3. 自定义皮肤显式配置 #RRGGBBAA window-tint 时必须原样保留 Alpha。
	custom := plain
	custom.ID = "custom-translucent"
	custom.Tokens = map[string]string{"window-tint": "#11223380"}
	resolvedCustom := ToAppearanceResolvedSkin(custom)
	if got := resolvedCustom.Colors["window-tint"]; got != "#11223380" {
		t.Fatalf("expected explicit window-tint #11223380 to be preserved, got %q", got)
	}
}
