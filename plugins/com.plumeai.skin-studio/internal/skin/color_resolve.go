// color_resolve.go 将安全 CSS 颜色表达式（hex/rgb/hsl/oklab/oklch/var/color-mix）求值为 sRGB RGBA，
// 并负责把 StudioSkin 映射为宿主 appearance.write 所需的全通道 AppearanceResolvedSkin 与 SwatchPreview。
package skin

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/uischema"
)

// appearanceHostColorKeys 精确匹配宿主 appearance.ValidateResolvedSkin 放行的 27 个语义色通道。
var appearanceHostColorKeys = map[string]bool{
	"root":             true,
	"window-tint":      true,
	"shell":            true,
	"sidebar":          true,
	"sidebar-surface":  true,
	"card":             true,
	"card-hover":       true,
	"elevated":         true,
	"input":            true,
	"float":            true,
	"line":             true,
	"line-soft":        true,
	"line-float":       true,
	"ink":              true,
	"ink-muted":        true,
	"ink-faint":        true,
	"accent":           true,
	"accent-dim":       true,
	"on-accent":        true,
	"violet":           true,
	"ok":               true,
	"warning":          true,
	"danger":           true,
	"code-bg":          true,
	"code-fg":          true,
	"inline-code-bg":   true,
	"inline-code-fg":   true,
	"inline-code-ring": true,
}

var requiredOpaqueKeys = map[string]bool{
	"root":       true,
	"shell":      true,
	"sidebar":    true,
	"card":       true,
	"ink":        true,
	"ink-muted":  true,
	"ink-faint":  true,
	"accent":     true,
	"accent-dim": true,
	"line":       true,
}

// OKLCHToHex 将 OKLCH(l, c, h) 转换为 sRGB 大写 #RRGGBB。
func OKLCHToHex(l, c, h float64) string {
	col := oklchToRGBA(l, c, h, 1)
	return fmt.Sprintf("#%02X%02X%02X", col.R, col.G, col.B)
}

func oklchToRGBA(l, c, h, alpha float64) RGBA {
	angle := h * math.Pi / 180.0
	return oklabToRGBA(l, c*math.Cos(angle), c*math.Sin(angle), alpha)
}

func oklabToRGBA(l, a, b, alpha float64) RGBA {
	L := math.Pow(l+0.3963377774*a+0.2158037573*b, 3)
	M := math.Pow(l-0.1055613458*a-0.0638541728*b, 3)
	S := math.Pow(l-0.0894841775*a-1.291485548*b, 3)

	linR := 4.0767416621*L - 3.3077115913*M + 0.2309699292*S
	linG := -1.2684380046*L + 2.6097574011*M - 0.3413193965*S
	linB := -0.0041960863*L - 0.7034186147*M + 1.707614701*S

	return RGBA{
		R: linearToSRGBByte(linR),
		G: linearToSRGBByte(linG),
		B: linearToSRGBByte(linB),
		A: clampAlpha(alpha),
	}
}

func linearToSRGBByte(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	var enc float64
	if v <= 0.0031308 {
		enc = 12.92 * v
	} else {
		enc = 1.055*math.Pow(v, 1.0/2.4) - 0.055
	}
	if enc >= 1 {
		return 255
	}
	if enc <= 0 {
		return 0
	}
	return uint8(math.Round(enc * 255.0))
}

func clampAlpha(a float64) float32 {
	if a <= 0 {
		return 0
	}
	if a >= 1 {
		return 1
	}
	return float32(a)
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// FormatRGBAHex 将 RGBA 格式化为大写 #RRGGBB（全不透明）或 #RRGGBBAA。
func FormatRGBAHex(c RGBA) string {
	a := uint8(math.Round(clamp01(float64(c.A)) * 255.0))
	if a == 255 {
		return fmt.Sprintf("#%02X%02X%02X", c.R, c.G, c.B)
	}
	return fmt.Sprintf("#%02X%02X%02X%02X", c.R, c.G, c.B, a)
}

// FormatOpaqueHex 将 RGBA 格式化为不透明 #RRGGBB（忽略透明度通道）。
func FormatOpaqueHex(c RGBA) string {
	return fmt.Sprintf("#%02X%02X%02X", c.R, c.G, c.B)
}

// ParseCSSColor 求值单个安全 CSS 颜色表达式；resolver 用于解析 var(--plume-*) 引用。
func ParseCSSColor(raw string, resolver func(token string) (RGBA, bool)) (RGBA, bool) {
	return parseCSSColorDepth(raw, resolver, 0)
}

func parseCSSColorDepth(raw string, resolver func(token string) (RGBA, bool), depth int) (RGBA, bool) {
	if depth > 6 {
		return RGBA{}, false
	}
	value := strings.TrimSpace(raw)
	if value == "" {
		return RGBA{}, false
	}
	lower := strings.ToLower(value)
	if lower == "transparent" {
		return RGBA{0, 0, 0, 0}, true
	}
	if lower == "currentcolor" {
		if resolver != nil {
			if c, ok := resolver("fg"); ok {
				return c, true
			}
		}
		return RGBA{}, false
	}
	if value[0] == '#' {
		return parseHexAny(value)
	}
	if m := reVarColor.FindStringSubmatch(value); m != nil {
		if resolver == nil {
			return RGBA{}, false
		}
		return resolver(m[1])
	}
	if strings.HasPrefix(lower, "color-mix(") && strings.HasSuffix(value, ")") {
		return evalColorMix(value[len("color-mix("):len(value)-1], resolver, depth+1)
	}
	m := reColorFn.FindStringSubmatch(value)
	if m == nil {
		return RGBA{}, false
	}
	fn := strings.ToLower(m[1])
	body := strings.TrimSpace(m[2])
	switch fn {
	case "rgb", "rgba":
		return evalRGBFunc(body)
	case "hsl", "hsla":
		return evalHSLFunc(body)
	case "oklch":
		return evalOKLCHFunc(body)
	case "oklab":
		return evalOKLabFunc(body)
	default:
		return RGBA{}, false
	}
}

func parseHexAny(hex string) (RGBA, bool) {
	h := hex[1:]
	switch len(h) {
	case 3:
		r, e1 := strconv.ParseUint(h[0:1]+h[0:1], 16, 8)
		g, e2 := strconv.ParseUint(h[1:2]+h[1:2], 16, 8)
		b, e3 := strconv.ParseUint(h[2:3]+h[2:3], 16, 8)
		if e1 != nil || e2 != nil || e3 != nil {
			return RGBA{}, false
		}
		return RGBA{uint8(r), uint8(g), uint8(b), 1}, true
	case 4:
		r, e1 := strconv.ParseUint(h[0:1]+h[0:1], 16, 8)
		g, e2 := strconv.ParseUint(h[1:2]+h[1:2], 16, 8)
		b, e3 := strconv.ParseUint(h[2:3]+h[2:3], 16, 8)
		a, e4 := strconv.ParseUint(h[3:4]+h[3:4], 16, 8)
		if e1 != nil || e2 != nil || e3 != nil || e4 != nil {
			return RGBA{}, false
		}
		return RGBA{uint8(r), uint8(g), uint8(b), float32(a) / 255.0}, true
	case 6:
		r, g, b, ok := parseHex6(hex)
		if !ok {
			return RGBA{}, false
		}
		return RGBA{r, g, b, 1}, true
	case 8:
		r, e1 := strconv.ParseUint(h[0:2], 16, 8)
		g, e2 := strconv.ParseUint(h[2:4], 16, 8)
		b, e3 := strconv.ParseUint(h[4:6], 16, 8)
		a, e4 := strconv.ParseUint(h[6:8], 16, 8)
		if e1 != nil || e2 != nil || e3 != nil || e4 != nil {
			return RGBA{}, false
		}
		return RGBA{uint8(r), uint8(g), uint8(b), float32(a) / 255.0}, true
	default:
		return RGBA{}, false
	}
}

func splitColorArgs(body string) (ch []string, alphaStr string, ok bool) {
	slash := strings.Split(body, "/")
	if len(slash) > 2 {
		return nil, "", false
	}
	main := strings.TrimSpace(slash[0])
	if strings.Contains(main, ",") {
		for _, p := range strings.Split(main, ",") {
			ch = append(ch, strings.TrimSpace(p))
		}
	} else {
		ch = strings.Fields(main)
	}
	if len(slash) == 2 {
		alphaStr = strings.TrimSpace(slash[1])
	} else if len(ch) == 4 {
		alphaStr = ch[3]
		ch = ch[:3]
	}
	if len(ch) != 3 {
		return nil, "", false
	}
	return ch, alphaStr, true
}

func parseAlphaArg(s string) (float64, bool) {
	if s == "" || s == "none" {
		return 1, true
	}
	if strings.HasSuffix(s, "%") {
		v, err := strconv.ParseFloat(strings.TrimSuffix(s, "%"), 64)
		return clamp01(v / 100.0), err == nil
	}
	v, err := strconv.ParseFloat(s, 64)
	return clamp01(v), err == nil
}

func parseUnitOrPercent(s string, pctBase float64) (float64, bool) {
	if s == "none" {
		return 0, true
	}
	if strings.HasSuffix(s, "%") {
		v, err := strconv.ParseFloat(strings.TrimSuffix(s, "%"), 64)
		return (v / 100.0) * pctBase, err == nil
	}
	v, err := strconv.ParseFloat(s, 64)
	return v, err == nil
}

func parseAngleDeg(s string) (float64, bool) {
	if s == "none" {
		return 0, true
	}
	switch {
	case strings.HasSuffix(s, "deg"):
		v, err := strconv.ParseFloat(strings.TrimSuffix(s, "deg"), 64)
		return v, err == nil
	case strings.HasSuffix(s, "rad"):
		v, err := strconv.ParseFloat(strings.TrimSuffix(s, "rad"), 64)
		return v * 180.0 / math.Pi, err == nil
	case strings.HasSuffix(s, "turn"):
		v, err := strconv.ParseFloat(strings.TrimSuffix(s, "turn"), 64)
		return v * 360.0, err == nil
	case strings.HasSuffix(s, "grad"):
		v, err := strconv.ParseFloat(strings.TrimSuffix(s, "grad"), 64)
		return v * 0.9, err == nil
	default:
		v, err := strconv.ParseFloat(s, 64)
		return v, err == nil
	}
}

func evalRGBFunc(body string) (RGBA, bool) {
	ch, alphaStr, ok := splitColorArgs(body)
	if !ok {
		return RGBA{}, false
	}
	r, ok1 := parseUnitOrPercent(ch[0], 255)
	g, ok2 := parseUnitOrPercent(ch[1], 255)
	b, ok3 := parseUnitOrPercent(ch[2], 255)
	a, ok4 := parseAlphaArg(alphaStr)
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return RGBA{}, false
	}
	toByte := func(v float64) uint8 {
		if v <= 0 {
			return 0
		}
		if v >= 255 {
			return 255
		}
		return uint8(math.Round(v))
	}
	return RGBA{toByte(r), toByte(g), toByte(b), clampAlpha(a)}, true
}

func evalHSLFunc(body string) (RGBA, bool) {
	ch, alphaStr, ok := splitColorArgs(body)
	if !ok {
		return RGBA{}, false
	}
	h, ok1 := parseAngleDeg(ch[0])
	s, ok2 := parseUnitOrPercent(ch[1], 1)
	l, ok3 := parseUnitOrPercent(ch[2], 1)
	a, ok4 := parseAlphaArg(alphaStr)
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return RGBA{}, false
	}
	h = math.Mod(math.Mod(h, 360)+360, 360)
	s = clamp01(s)
	l = clamp01(l)
	c := (1 - math.Abs(2*l-1)) * s
	x := c * (1 - math.Abs(math.Mod(h/60.0, 2)-1))
	m := l - c/2
	var r1, g1, b1 float64
	switch {
	case h < 60:
		r1, g1, b1 = c, x, 0
	case h < 120:
		r1, g1, b1 = x, c, 0
	case h < 180:
		r1, g1, b1 = 0, c, x
	case h < 240:
		r1, g1, b1 = 0, x, c
	case h < 300:
		r1, g1, b1 = x, 0, c
	default:
		r1, g1, b1 = c, 0, x
	}
	return RGBA{
		R: uint8(math.Round(clamp01(r1+m) * 255)),
		G: uint8(math.Round(clamp01(g1+m) * 255)),
		B: uint8(math.Round(clamp01(b1+m) * 255)),
		A: clampAlpha(a),
	}, true
}

func evalOKLCHFunc(body string) (RGBA, bool) {
	ch, alphaStr, ok := splitColorArgs(body)
	if !ok {
		return RGBA{}, false
	}
	l, ok1 := parseUnitOrPercent(ch[0], 1)
	c, ok2 := parseUnitOrPercent(ch[1], 0.4)
	h, ok3 := parseAngleDeg(ch[2])
	a, ok4 := parseAlphaArg(alphaStr)
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return RGBA{}, false
	}
	return oklchToRGBA(l, c, h, a), true
}

func evalOKLabFunc(body string) (RGBA, bool) {
	ch, alphaStr, ok := splitColorArgs(body)
	if !ok {
		return RGBA{}, false
	}
	l, ok1 := parseUnitOrPercent(ch[0], 1)
	av, ok2 := parseUnitOrPercent(ch[1], 0.4)
	bv, ok3 := parseUnitOrPercent(ch[2], 0.4)
	a, ok4 := parseAlphaArg(alphaStr)
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return RGBA{}, false
	}
	return oklabToRGBA(l, av, bv, a), true
}

func evalColorMix(inner string, resolver func(string) (RGBA, bool), depth int) (RGBA, bool) {
	args, ok := splitTopLevel(strings.TrimSpace(inner), ',')
	if !ok || len(args) != 3 {
		return RGBA{}, false
	}
	parseStop := func(stop string) (RGBA, float64, bool, bool) {
		if c, ok := parseCSSColorDepth(stop, resolver, depth); ok {
			return c, 0, false, true
		}
		parts, ok := splitTopLevel(stop, ' ')
		if !ok || len(parts) != 2 {
			return RGBA{}, 0, false, false
		}
		if rePercentage.MatchString(parts[1]) {
			pct, err := strconv.ParseFloat(strings.TrimSuffix(parts[1], "%"), 64)
			c, cok := parseCSSColorDepth(parts[0], resolver, depth)
			return c, pct / 100.0, true, err == nil && cok
		}
		if rePercentage.MatchString(parts[0]) {
			pct, err := strconv.ParseFloat(strings.TrimSuffix(parts[0], "%"), 64)
			c, cok := parseCSSColorDepth(parts[1], resolver, depth)
			return c, pct / 100.0, true, err == nil && cok
		}
		return RGBA{}, 0, false, false
	}

	c1, p1, has1, ok1 := parseStop(args[1])
	c2, p2, has2, ok2 := parseStop(args[2])
	if !ok1 || !ok2 {
		return RGBA{}, false
	}
	switch {
	case !has1 && !has2:
		p1, p2 = 0.5, 0.5
	case has1 && !has2:
		p2 = 1 - p1
	case !has1 && has2:
		p1 = 1 - p2
	}
	sum := p1 + p2
	if sum <= 0 {
		return RGBA{0, 0, 0, 0}, true
	}
	alphaMult := 1.0
	if sum < 1 {
		alphaMult = sum
	}
	w1 := p1 / sum
	w2 := p2 / sum

	a1, a2 := float64(c1.A), float64(c2.A)
	outA := a1*w1 + a2*w2
	if outA <= 1e-6 {
		return RGBA{0, 0, 0, 0}, true
	}
	mixChan := func(v1, v2 uint8) uint8 {
		pre := (float64(v1)*a1*w1 + float64(v2)*a2*w2) / outA
		return uint8(math.Round(clamp01(pre/255.0) * 255.0))
	}
	return RGBA{
		R: mixChan(c1.R, c2.R),
		G: mixChan(c1.G, c2.G),
		B: mixChan(c1.B, c2.B),
		A: clampAlpha(outA * alphaMult),
	}, true
}

// ParsePxValue 解析形如 "14px" 或 "0" 的像素数值。
func ParsePxValue(raw string) (float32, bool) {
	v := strings.TrimSpace(raw)
	if v == "0" {
		return 0, true
	}
	if !strings.HasSuffix(v, "px") {
		return 0, false
	}
	f, err := strconv.ParseFloat(strings.TrimSuffix(v, "px"), 64)
	if err != nil {
		return 0, false
	}
	return float32(f), true
}

// ResolveSkinTokens 将皮肤的 12 基础色和可选 tokens 覆写完整映射并求值为语义色表。
func ResolveSkinTokens(s Skin) ResolvedTokens {
	c := s.Colors
	onAccent := "#000000"
	if Contrast(c.Accent, "#FFFFFF") >= Contrast(c.Accent, "#000000") {
		onAccent = "#FFFFFF"
	}
	// 不为未显式配置的皮肤预填不透明 window-tint，留空交由宿主按当前平台材质策略派生默认半透叠色；
	// 显式在 Tokens 中指定 window-tint（如 Clawd 预设或自定义 #RRGGBBAA/color-mix）时下方会原样透传其 Alpha。
	raw := map[string]string{
		"root":       c.BgRoot,
		"bg":         c.BgMain,
		"shell":      c.BgMain,
		"sidebar":    c.BgSidebar,
		"card":       c.BgElevated,
		"input":      c.BgElevated,
		"float":      c.BgElevated,
		"card-hover": c.BgHover,
		"elevated":   c.BgActive,
		"fg":         c.TextPrimary,
		"ink":        c.TextPrimary,
		"code-fg":    c.TextPrimary,
		"ink-muted":  c.TextSecondary,
		"ink-faint":  c.TextTertiary,
		"accent":     c.Accent,
		"accent-dim": c.AccentDim,
		"on-accent":  onAccent,
		"line":       c.Border,
		"line-soft":  c.Border,
	}
	for k, v := range s.Tokens {
		raw[k] = v
	}

	resolved := make(map[string]RGBA, len(raw))
	visiting := make(map[string]bool)
	var resolveKey func(key string) (RGBA, bool)
	resolveKey = func(key string) (RGBA, bool) {
		if col, ok := resolved[key]; ok {
			return col, true
		}
		if visiting[key] {
			return RGBA{}, false
		}
		expr, ok := raw[key]
		if !ok {
			return RGBA{}, false
		}
		visiting[key] = true
		col, ok := ParseCSSColor(expr, resolveKey)
		delete(visiting, key)
		if ok {
			resolved[key] = col
		}
		return col, ok
	}
	for k := range raw {
		if _, isColor := colorTokenSet[k]; isColor {
			resolveKey(k)
		}
	}

	out := ResolvedTokens{Colors: resolved}
	if r, ok := raw["radius-field"]; ok {
		if px, ok := ParsePxValue(r); ok && px >= 2 && px <= 20 {
			out.HasRadiusBtn = true
			out.RadiusBtn = px
		}
	}
	if r, ok := raw["radius-panel"]; ok {
		if px, ok := ParsePxValue(r); ok && px >= 4 && px <= 24 {
			out.HasRadiusPan = true
			out.RadiusPanel = px
		}
	}
	if cs, ok := raw["code-size"]; ok {
		if px, ok := ParsePxValue(cs); ok && px >= 10 && px <= 20 {
			out.HasCodeSize = true
			out.CodeSize = px
		}
	}
	if lh, ok := raw["code-line-height"]; ok {
		if v, err := strconv.ParseFloat(strings.TrimSpace(lh), 64); err == nil && v >= 1.0 && v <= 3.0 {
			out.HasCodeLineHeight = true
			out.CodeLineHeight = float32(v)
		}
	}
	if tr, ok := raw["code-tracking"]; ok {
		tv := strings.TrimSpace(tr)
		if tv == "0" {
			out.HasCodeTracking = true
			out.CodeTrackingEm = 0
		} else if strings.HasSuffix(tv, "em") {
			if v, err := strconv.ParseFloat(strings.TrimSuffix(tv, "em"), 64); err == nil && v >= -0.05 && v <= 0.20 {
				out.HasCodeTracking = true
				out.CodeTrackingEm = float32(v)
			}
		} else if px, ok := ParsePxValue(tv); ok {
			base := float32(13)
			if out.HasCodeSize && out.CodeSize > 0 {
				base = out.CodeSize
			}
			em := px / base
			if em >= -0.05 && em <= 0.20 {
				out.HasCodeTracking = true
				out.CodeTrackingEm = em
			}
		}
	}
	return out
}

// ToAppearanceResolvedSkin 将 StudioSkin 求值为符合宿主 28 通道白名单与代码/阅读排版契约的 AppearanceResolvedSkin。
func ToAppearanceResolvedSkin(s StudioSkin) pluginapi.AppearanceResolvedSkin {
	res := ResolveSkinTokens(s.ToSkin())
	colors := make(map[string]string, len(res.Colors))
	for k, rgba := range res.Colors {
		if !appearanceHostColorKeys[k] {
			continue
		}
		if requiredOpaqueKeys[k] {
			colors[k] = FormatOpaqueHex(rgba)
		} else {
			colors[k] = FormatRGBAHex(rgba)
		}
	}
	out := pluginapi.AppearanceResolvedSkin{
		ID:     s.ID,
		Name:   s.Name,
		Base:   s.Base,
		Colors: colors,
	}
	if s.Backdrop != nil {
		out.BackdropFrom = s.Backdrop.From
		out.BackdropTo = s.Backdrop.To
	}
	if res.HasRadiusBtn {
		v := res.RadiusBtn
		out.RadiusBtn = &v
	}
	if res.HasRadiusPan {
		v := res.RadiusPanel
		out.RadiusCard = &v
	}
	if res.HasCodeSize {
		v := res.CodeSize
		out.CodeSize = &v
	}
	if res.HasCodeLineHeight {
		v := res.CodeLineHeight
		out.CodeLineHeight = &v
	}
	if res.HasCodeTracking {
		v := res.CodeTrackingEm
		out.CodeTrackingEm = &v
	}
	if s.Markdown != nil && s.Markdown.Valid() {
		cp := s.Markdown.Clone()
		out.Markdown = &pluginapi.AppearanceMarkdownSpec{
			Preset:        cp.Preset,
			InlineStyle:   cp.InlineStyle,
			InlineTintPct: cp.InlineTintPct,
			CodeStyle:     cp.CodeStyle,
			LineHeightPct: cp.LineHeightPct,
		}
	}
	return out
}

// ToSwatchPreview 从 StudioSkin 提取供宿主 NodeCardGrid 渲染双栏色块与预览卡的纯色摘要。
func ToSwatchPreview(s StudioSkin) *uischema.SwatchPreview {
	p := &uischema.SwatchPreview{
		Bg:       s.Colors.BgMain,
		Sidebar:  s.Colors.BgSidebar,
		Accent:   s.Colors.Accent,
		InkMuted: s.Colors.TextSecondary,
		InkFaint: s.Colors.TextTertiary,
	}
	if s.Backdrop != nil {
		p.BackdropFrom = s.Backdrop.From
		p.BackdropTo = s.Backdrop.To
	}
	return p
}

// StaticSkinSwatchPreview 从宿主只读静态皮肤摘要提取双栏色块预览数据。
func StaticSkinSwatchPreview(s pluginapi.AppearanceStaticSkinSummary) *uischema.SwatchPreview {
	bg := firstHex(s.Colors["shell"], s.Colors["root"], "#191919")
	sidebar := firstHex(s.Colors["sidebar"], s.Colors["card"], bg)
	accent := firstHex(s.Colors["accent"], "#4B7CF5")
	p := &uischema.SwatchPreview{
		Bg:           bg,
		Sidebar:      sidebar,
		Accent:       accent,
		InkMuted:     firstHex(s.Colors["ink-muted"], s.Colors["ink"]),
		InkFaint:     firstHex(s.Colors["ink-faint"], s.Colors["ink-muted"]),
		BackdropFrom: s.BackdropFrom,
		BackdropTo:   s.BackdropTo,
	}
	return p
}

func firstHex(vals ...string) string {
	for _, v := range vals {
		if isHex6(v) {
			return strings.ToUpper(v)
		}
	}
	return ""
}
