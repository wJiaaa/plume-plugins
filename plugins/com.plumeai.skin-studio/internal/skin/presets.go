// presets.go 定义换肤工坊全部 12 套内置预设（含 T3 Code、Clawd 深浅与 3 套 OKLCH 色调皮肤）。
package skin

func copyTokens(maps ...map[string]string) map[string]string {
	total := 0
	for _, m := range maps {
		total += len(m)
	}
	if total == 0 {
		return nil
	}
	out := make(map[string]string, total)
	for _, m := range maps {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

func makePreset(id, name, base string, colors SkinColors, tokens map[string]string) StudioSkin {
	return StudioSkin{
		ID:      id,
		Builtin: true,
		Name:    name,
		Base:    base,
		Colors:  colors,
		Tokens:  tokens,
	}
}

// toneSkin 仅由 OKLCH 色相 h 与彩度 c 推导整套浅色皮肤与 160° 外圈底纹。
func toneSkin(id, name string, h, c float64) StudioSkin {
	paper := OKLCHToHex(1, 0, 0)
	return StudioSkin{
		ID:      id,
		Builtin: true,
		Name:    name,
		Base:    "light",
		Colors: SkinColors{
			BgRoot:        OKLCHToHex(0.87, c, h+12),
			BgMain:        OKLCHToHex(0.995, c*0.1, h),
			BgSidebar:     OKLCHToHex(0.92, c*0.7, h),
			BgElevated:    OKLCHToHex(0.975, c*0.35, h),
			BgHover:       OKLCHToHex(0.945, c*0.45, h),
			BgActive:      OKLCHToHex(0.915, c*0.6, h),
			TextPrimary:   OKLCHToHex(0.295, c*1.05, h),
			TextSecondary: OKLCHToHex(0.435, c*1.0, h),
			TextTertiary:  OKLCHToHex(0.545, c*0.95, h),
			Accent:        OKLCHToHex(0.52, c*2.6+0.04, h),
			AccentDim:     OKLCHToHex(0.93, c*1.1, h),
			Border:        OKLCHToHex(0.885, c*0.5, h),
		},
		Backdrop: &Backdrop{
			From: OKLCHToHex(0.875, c, h),
			To:   OKLCHToHex(0.865, c, h+24),
		},
		Tokens: copyTokens(map[string]string{
			"input": paper,
			"float": paper,
		}, lightInteractionTokens),
	}
}

var lightInteractionTokens = map[string]string{
	"card-hover": "color-mix(in srgb, var(--plume-fg) 6%, transparent)",
	"elevated":   "color-mix(in srgb, var(--plume-fg) 11%, transparent)",
	"line-soft":  "color-mix(in srgb, var(--plume-fg) 8%, transparent)",
}

var darkInteractionTokens = map[string]string{
	"card-hover": "color-mix(in srgb, var(--plume-fg) 7.5%, transparent)",
	"elevated":   "color-mix(in srgb, var(--plume-fg) 14%, transparent)",
	"line-soft":  "color-mix(in srgb, var(--plume-fg) 9%, transparent)",
}

var clawdLightTokens = map[string]string{
	"bg":               "oklch(0.981775 0.005392 95.099)",
	"fg":               "oklch(0.285 0.004 95)",
	"accent":           "oklch(0.565 0.135 39.0)",
	"contrast":         "0.6",
	"shell":            "oklch(0.981775 0.005392 95.099)",
	"root":             "oklch(0.965992 0.009326 99.984)",
	"accent-dim":       "oklch(0.939407 0.010879 95.168)",
	"sidebar":          "oklch(0.948457 0.010853 95.166)",
	"card":             "oklch(0.948457 0.010853 95.166)",
	"card-hover":       "rgb(127 127 127 / 0.14)",
	"elevated":         "rgb(127 127 127 / 0.10)",
	"input":            "oklch(1 0 0)",
	"float":            "oklch(1 0 0)",
	"knob":             "oklch(1 0 0)",
	"shade":            "#000000",
	"window-tint":      "color-mix(in srgb, oklch(0.965992 0.009326 99.984) 70%, transparent)",
	"line":             "oklch(0.914896 0.012258 96.433)",
	"line-soft":        "oklch(0.923736 0.013538 97.452)",
	"line-float":       "rgb(127 127 127 / 0.18)",
	"ink":              "oklch(0.285 0.004 95)",
	"ink-muted":        "#63625C",
	"ink-faint":        "oklch(0.58 0.008 98)",
	"danger":           "oklch(0.539595 0.150235 33.015)",
	"warning":          "oklch(0.578908 0.117736 66.435)",
	"on-accent":        "oklch(1 0 0)",
	"code-bg":          "oklch(0.958 0.008 97)",
	"code-fg":          "oklch(0.35 0.005 95)",
	"code-line-height": "1.55",
	"code-tracking":    "-0.002em",
	"inline-code-bg":   "color-mix(in srgb, var(--plume-ink) 4.5%, transparent)",
	"inline-code-fg":   "oklch(0.36 0.005 95)",
	"inline-code-ring": "transparent",
	"radius-panel":     "14px",
	"radius-field":     "7px",
	"radius-item":      "7px",
	"radius-menu":      "10px",
	"font-sans":        `ui-sans-serif, -apple-system, BlinkMacSystemFont, "Segoe UI", system-ui, sans-serif`,
	"ui-size":          "14px",
	"code-size":        "13px",
}

var clawdDarkTokens = map[string]string{
	"bg":               "oklch(0.213423 0 0)",
	"fg":               "oklch(0.915 0.004 95)",
	"accent":           "oklch(0.68 0.128 38.8)",
	"contrast":         "0.6",
	"shell":            "oklch(0.213423 0 0)",
	"root":             "oklch(0.239292 0 0)",
	"accent-dim":       "oklch(0.353423 0.071962 38.756)",
	"sidebar":          "oklch(0.268618 0 0)",
	"card":             "oklch(0.268618 0 0)",
	"card-hover":       "rgb(127 127 127 / 0.14)",
	"elevated":         "rgb(127 127 127 / 0.16)",
	"input":            "oklch(0.309186 0 0)",
	"float":            "oklch(0.285017 0 0)",
	"knob":             "oklch(1 0 0)",
	"shade":            "#000000",
	"window-tint":      "color-mix(in srgb, oklch(0.285017 0 0) 60%, transparent)",
	"line":             "oklch(0.301184 0 0)",
	"line-soft":        "oklch(0.268618 0 0)",
	"line-float":       "rgb(127 127 127 / 0.18)",
	"ink":              "oklch(0.915 0.004 95)",
	"ink-muted":        "#A09F9A",
	"ink-faint":        "oklch(0.61 0.004 95)",
	"danger":           "oklch(0.72 0.165 22)",
	"warning":          "oklch(0.760661 0.11705 70.938)",
	"on-accent":        "oklch(1 0 0)",
	"code-bg":          "oklch(0.239292 0 0)",
	"code-fg":          "oklch(0.88 0.004 95)",
	"code-line-height": "1.55",
	"code-tracking":    "-0.002em",
	"inline-code-bg":   "color-mix(in srgb, var(--plume-ink) 7%, transparent)",
	"inline-code-fg":   "oklch(0.84 0.004 95)",
	"inline-code-ring": "transparent",
	"radius-panel":     "14px",
	"radius-field":     "7px",
	"radius-item":      "7px",
	"radius-menu":      "10px",
	"font-sans":        `ui-sans-serif, -apple-system, BlinkMacSystemFont, "Segoe UI", system-ui, sans-serif`,
	"ui-size":          "14px",
	"code-size":        "13px",
}

var builtinPresets = []StudioSkin{
	makePreset("light-t3-code", "T3 Code Light", "light", SkinColors{
		BgRoot: "#F7F7F8", BgMain: "#FFFFFF", BgSidebar: "#F0F0F2",
		BgElevated: "#FAFAFA", BgHover: "#E8E8EC", BgActive: "#DFDFE4",
		TextPrimary: "#27272A", TextSecondary: "#5F5F68", TextTertiary: "#71717B",
		Accent: "#1B4ED8", AccentDim: "#E0E6F7", Border: "#E4E4E7",
	}, copyTokens(map[string]string{
		"card": "#F4F4F5", "input": "#FFFFFF", "float": "#FFFFFF",
	}, lightInteractionTokens)),

	makePreset("dark-t3-code", "T3 Code Dark", "dark", SkinColors{
		BgRoot: "#0E0E10", BgMain: "#0A0A0C", BgSidebar: "#141417",
		BgElevated: "#141417", BgHover: "#1C1C20", BgActive: "#242428",
		TextPrimary: "#E2E2E6", TextSecondary: "#9E9EA6", TextTertiary: "#7A7A82",
		Accent: "#4B7CF5", AccentDim: "#15203C", Border: "#222226",
	}, copyTokens(map[string]string{
		"card": "#141417", "input": "#17171B", "float": "#1D1D22", "code-bg": "#121215",
	}, darkInteractionTokens)),

	makePreset("light-clawd", "Clawd Light", "light", SkinColors{
		BgRoot: "#F5F4ED", BgMain: "#FAF9F5", BgSidebar: "#F0EEE6",
		BgElevated: "#F0EEE6", BgHover: "#E4E4DE", BgActive: "#E9E8E2",
		TextPrimary: "#2B2A28", TextSecondary: "#63625C", TextTertiary: "#7B7A75",
		Accent: "#B65534", AccentDim: "#EDEBE3", Border: "#E5E3DA",
	}, copyTokens(clawdLightTokens)),

	makePreset("dark-clawd", "Clawd Dark", "dark", SkinColors{
		BgRoot: "#1F1F1F", BgMain: "#191919", BgSidebar: "#262626",
		BgElevated: "#262626", BgHover: "#2C2C2C", BgActive: "#2E2E2E",
		TextPrimary: "#E4E3E0", TextSecondary: "#A09F9A", TextTertiary: "#848380",
		Accent: "#DA7A5B", AccentDim: "#5B2D1E", Border: "#2E2E2E",
	}, copyTokens(clawdDarkTokens)),

	makePreset("light-mint", "Mint Morning", "light", SkinColors{
		BgRoot: "#E8EEEA", BgMain: "#F6FBF8", BgSidebar: "#EEF7F1",
		BgElevated: "#FFFFFF", BgHover: "#DCE9E0", BgActive: "#D2E6D9",
		TextPrimary: "#1B362A", TextSecondary: "#496657", TextTertiary: "#627B6D",
		Accent: "#0C875D", AccentDim: "#D9F4E6", Border: "#DCECE2",
	}, copyTokens(map[string]string{
		"card": "#EDF6F0", "input": "#FFFFFF", "float": "#FFFFFF",
		"code-bg":        "#ECF5EF",
		"inline-code-bg": "color-mix(in srgb, var(--plume-ink) 4.5%, transparent)",
		"inline-code-fg": "#1F3E30",
	}, lightInteractionTokens)),

	makePreset("light-peach", "Peach Cream", "light", SkinColors{
		BgRoot: "#F2EAE8", BgMain: "#FFF8F6", BgSidebar: "#FDEEEC",
		BgElevated: "#FFFFFF", BgHover: "#F7DFDC", BgActive: "#F7D2CE",
		TextPrimary: "#3F2522", TextSecondary: "#75504B", TextTertiary: "#8C6A65",
		Accent: "#C9426A", AccentDim: "#FBDCE6", Border: "#F3DDD8",
	}, copyTokens(map[string]string{
		"card": "#FCEEEB", "input": "#FFFFFF", "float": "#FFFFFF",
		"code-bg":        "#FAF0ED",
		"inline-code-bg": "color-mix(in srgb, var(--plume-ink) 4.5%, transparent)",
		"inline-code-fg": "#472A27",
	}, lightInteractionTokens)),

	makePreset("dark-graphite", "Graphite", "dark", SkinColors{
		BgRoot: "#191A1F", BgMain: "#121216", BgSidebar: "#222328",
		BgElevated: "#1F2025", BgHover: "#28292E", BgActive: "#313239",
		TextPrimary: "#E1E2E8", TextSecondary: "#9FA1AD", TextTertiary: "#828492",
		Accent: "#6E71F5", AccentDim: "#26264A", Border: "#2B2C31",
	}, copyTokens(map[string]string{
		"card": "#1F2025", "input": "#24252B", "float": "#2A2B32", "code-bg": "#18191E",
	}, darkInteractionTokens)),

	makePreset("dark-berry", "Midnight Berry", "dark", SkinColors{
		BgRoot: "#130910", BgMain: "#1D1219", BgSidebar: "#140C12",
		BgElevated: "#25151F", BgHover: "#2C1A25", BgActive: "#38212E",
		TextPrimary: "#E6DCE1", TextSecondary: "#B693A4", TextTertiary: "#987687",
		Accent: "#DC4593", AccentDim: "#3D1530", Border: "#301C29",
	}, copyTokens(map[string]string{
		"card": "#25151F", "input": "#2A1823", "float": "#321D2A",
		"code-bg":        "#241620",
		"inline-code-bg": "color-mix(in srgb, var(--plume-ink) 7%, transparent)",
	}, darkInteractionTokens)),

	makePreset("dark-teal", "Deep Teal", "dark", SkinColors{
		BgRoot: "#0D2023", BgMain: "#091B1E", BgSidebar: "#142A2E",
		BgElevated: "#12272A", BgHover: "#1A3134", BgActive: "#20393C",
		TextPrimary: "#D9EAE8", TextSecondary: "#93B6B5", TextTertiary: "#739694",
		Accent: "#14A89B", AccentDim: "#0F3A35", Border: "#1C3335",
	}, copyTokens(map[string]string{
		"card": "#12272A", "input": "#172E32", "float": "#1D373B", "code-bg": "#0F2427",
		"inline-code-bg": "color-mix(in srgb, var(--plume-ink) 7%, transparent)",
	}, darkInteractionTokens)),

	toneSkin("light-tone-sky", "Clear Sky", 262, 0.055),
	toneSkin("light-tone-lavender", "Lavender Mist", 296, 0.058),
	toneSkin("light-tone-celadon", "Celadon", 172, 0.048),
}

// BuiltinPresets 返回全部 12 套内置预设的深拷贝列表。
func BuiltinPresets() []StudioSkin {
	out := make([]StudioSkin, len(builtinPresets))
	for i, s := range builtinPresets {
		out[i] = s.Clone()
	}
	return out
}

// IsBuiltinID 报告给定 ID 是否属于换肤工坊内置预设。
func IsBuiltinID(id string) bool {
	for _, s := range builtinPresets {
		if s.ID == id {
			return true
		}
	}
	return false
}
