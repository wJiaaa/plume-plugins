// validate.go 实现换肤工坊细粒度 SkinToken 白名单、CSS 注入拦截、JSON 解析与 WCAG 2.1 文字对比度校验。
package skin

import (
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
)

var colorSkinTokens = []string{
	"bg", "fg", "accent", "shell", "root", "accent-dim", "sidebar",
	"card", "card-hover", "elevated", "input", "float", "knob", "shade", "window-tint",
	"line", "line-soft", "line-float",
	"ink", "ink-muted", "ink-faint",
	"ok", "danger", "warning", "violet",
	"chart-2", "chart-3", "chart-4", "chart-5", "chart-6",
	"on-accent",
	"code-bg", "code-fg", "inline-code-bg", "inline-code-fg", "inline-code-ring",
	"diff-add", "diff-remove",
	"syntax-keyword", "syntax-string", "syntax-number", "syntax-comment",
	"syntax-function", "syntax-type", "syntax-variable", "syntax-operator",
	"syntax-punctuation", "syntax-tag", "syntax-attribute",
}

var radiusSkinTokens = []string{"radius-panel", "radius-field", "radius-item", "radius-menu"}
var fontSizeSkinTokens = []string{"ui-size", "code-size"}
var fontFamilySkinTokens = []string{"font-sans", "font-mono"}
var otherSkinTokens = []string{"contrast", "code-line-height", "code-tracking"}

// StudioSkinTokens 是换肤工坊允许覆写的全部安全 SkinToken 名称列表（拒绝 root-image）。
var StudioSkinTokens = func() []string {
	all := make([]string, 0, len(colorSkinTokens)+len(otherSkinTokens)+len(radiusSkinTokens)+len(fontSizeSkinTokens)+len(fontFamilySkinTokens))
	all = append(all, colorSkinTokens...)
	all = append(all, otherSkinTokens...)
	all = append(all, radiusSkinTokens...)
	all = append(all, fontSizeSkinTokens...)
	all = append(all, fontFamilySkinTokens...)
	return all
}()

var (
	colorTokenSet      = makeStringSet(colorSkinTokens)
	radiusTokenSet     = makeStringSet(radiusSkinTokens)
	fontSizeTokenSet   = makeStringSet(fontSizeSkinTokens)
	fontFamilyTokenSet = makeStringSet(fontFamilySkinTokens)
	studioTokenSet     = makeStringSet(StudioSkinTokens)
)

const maxTokenValueLength = 240

var (
	reHexColor        = regexp.MustCompile(`^(?i:#[\da-f]{3}|#[\da-f]{4}|#[\da-f]{6}|#[\da-f]{8})$`)
	reVarColor        = regexp.MustCompile(`^var\(\s*--plume-([a-z0-9-]+)\s*\)$`)
	reColorMixMethod  = regexp.MustCompile(`^(?i:in\s+(?:srgb|srgb-linear|display-p3|a98-rgb|prophoto-rgb|rec2020|lab|oklab|xyz|xyz-d50|xyz-d65|(?:hsl|hwb|lch|oklch)(?:\s+(?:shorter|longer|increasing|decreasing)\s+hue)?))$`)
	reColorFn         = regexp.MustCompile(`^([a-zA-Z]+)\(([^()]+)\)$`)
	reColorSpace      = regexp.MustCompile(`^([a-zA-Z0-9-]+)\s+(.+)$`)
	reColorArgPart    = regexp.MustCompile(`^(?:none|[+-]?(?:\d+(?:\.\d+)?|\.\d+)(?:%|deg|rad|grad|turn)?)$`)
	rePercentage      = regexp.MustCompile(`^(?:\d+(?:\.\d+)?|\.\d+)%$`)
	reNumberOnly      = regexp.MustCompile(`^(?:\d+(?:\.\d+)?|\.\d+)$`)
	reTrackingValue   = regexp.MustCompile(`^(-?(?:\d+(?:\.\d+)?|\.\d+))(em|px)$`)
	reRadiusValue     = regexp.MustCompile(`^((?:\d+(?:\.\d+)?|\.\d+))(px|rem|em)$`)
	reFontSizeValue   = regexp.MustCompile(`^((?:\d+(?:\.\d+)?|\.\d+))px$`)
	reFontIdent       = regexp.MustCompile(`^[A-Za-z0-9_-]+(?:\s+[A-Za-z0-9_-]+)*$`)
	reFontDoubleQuote = regexp.MustCompile(`^"[^"\\;{}()\r\n]{1,80}"$`)
	reFontSingleQuote = regexp.MustCompile(`^'[^'\\;{}()\r\n]{1,80}'$`)
)

var (
	colorKeywords = makeStringSet([]string{"transparent", "currentcolor"})
	colorFuncs    = makeStringSet([]string{"rgb", "rgba", "hsl", "hsla", "hwb", "lab", "lch", "oklab", "oklch"})
	colorSpaces   = makeStringSet([]string{"srgb", "srgb-linear", "display-p3", "a98-rgb", "prophoto-rgb", "rec2020", "xyz", "xyz-d50", "xyz-d65"})
)

func makeStringSet(items []string) map[string]struct{} {
	out := make(map[string]struct{}, len(items))
	for _, item := range items {
		out[item] = struct{}{}
	}
	return out
}

func hasForbiddenCSS(value string) bool {
	if strings.Contains(value, "/*") || strings.Contains(value, "*/") {
		return true
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f || r == ';' || r == '{' || r == '}' || r == '\\' {
			return true
		}
	}
	return false
}

func splitTopLevel(input string, sep byte) ([]string, bool) {
	var parts []string
	depth := 0
	start := 0
	for i := 0; i < len(input); i++ {
		ch := input[i]
		switch {
		case ch == '(':
			depth++
		case ch == ')':
			depth--
			if depth < 0 {
				return nil, false
			}
		case depth == 0 && sep == ',' && ch == ',':
			parts = append(parts, strings.TrimSpace(input[start:i]))
			start = i + 1
		case depth == 0 && sep == ' ' && (ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r'):
			if seg := strings.TrimSpace(input[start:i]); seg != "" {
				parts = append(parts, seg)
			}
			start = i + 1
		}
	}
	if depth != 0 {
		return nil, false
	}
	tail := strings.TrimSpace(input[start:])
	if sep == ',' {
		parts = append(parts, tail)
	} else if tail != "" {
		parts = append(parts, tail)
	}
	return parts, true
}

func isSafeColorArgs(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	slashParts := strings.Split(trimmed, "/")
	if len(slashParts) > 2 {
		return false
	}
	before := strings.TrimSpace(slashParts[0])
	if before == "" {
		return false
	}
	if len(slashParts) == 2 {
		alpha := strings.TrimSpace(slashParts[1])
		if alpha == "" || !reColorArgPart.MatchString(alpha) {
			return false
		}
	}
	var tokens []string
	if strings.Contains(before, ",") {
		for _, p := range strings.Split(before, ",") {
			tokens = append(tokens, strings.TrimSpace(p))
		}
	} else {
		tokens = strings.Fields(before)
	}
	if len(tokens) < 3 || len(tokens) > 4 {
		return false
	}
	for _, tok := range tokens {
		if !reColorArgPart.MatchString(tok) {
			return false
		}
	}
	return true
}

func isSafeColorMixStop(stop string, depth int) bool {
	if stop == "" {
		return false
	}
	if isSafeColorValue(stop, depth) {
		return true
	}
	parts, ok := splitTopLevel(stop, ' ')
	if !ok || len(parts) != 2 {
		return false
	}
	if rePercentage.MatchString(parts[1]) {
		pct, err := strconv.ParseFloat(strings.TrimSuffix(parts[1], "%"), 64)
		return err == nil && pct >= 0 && pct <= 100 && isSafeColorValue(parts[0], depth)
	}
	if rePercentage.MatchString(parts[0]) {
		pct, err := strconv.ParseFloat(strings.TrimSuffix(parts[0], "%"), 64)
		return err == nil && pct >= 0 && pct <= 100 && isSafeColorValue(parts[1], depth)
	}
	return false
}

func isSafeColorValue(raw string, depth int) bool {
	if depth > 3 {
		return false
	}
	value := strings.TrimSpace(raw)
	if value == "" {
		return false
	}
	if reHexColor.MatchString(value) {
		return true
	}
	if _, ok := colorKeywords[strings.ToLower(value)]; ok {
		return true
	}
	if m := reVarColor.FindStringSubmatch(value); m != nil {
		_, ok := colorTokenSet[m[1]]
		return ok
	}
	lower := strings.ToLower(value)
	if strings.HasPrefix(lower, "color-mix(") && strings.HasSuffix(value, ")") {
		inner := strings.TrimSpace(value[len("color-mix(") : len(value)-1])
		args, ok := splitTopLevel(inner, ',')
		if !ok || len(args) != 3 {
			return false
		}
		return reColorMixMethod.MatchString(args[0]) &&
			isSafeColorMixStop(args[1], depth+1) &&
			isSafeColorMixStop(args[2], depth+1)
	}
	m := reColorFn.FindStringSubmatch(value)
	if m == nil {
		return false
	}
	name := strings.ToLower(m[1])
	body := strings.TrimSpace(m[2])
	if name == "color" {
		sm := reColorSpace.FindStringSubmatch(body)
		if sm == nil {
			return false
		}
		if _, ok := colorSpaces[strings.ToLower(sm[1])]; !ok {
			return false
		}
		return isSafeColorArgs(sm[2])
	}
	if _, ok := colorFuncs[name]; !ok {
		return false
	}
	return isSafeColorArgs(body)
}

func isSafeFontFamily(value string) bool {
	items := strings.Split(value, ",")
	if len(items) == 0 || len(items) > 20 {
		return false
	}
	for _, item := range items {
		t := strings.TrimSpace(item)
		if !reFontDoubleQuote.MatchString(t) && !reFontSingleQuote.MatchString(t) && !reFontIdent.MatchString(t) {
			return false
		}
	}
	return true
}

// IsValidTokenValue 检验单个 SkinToken 及其取值是否落在白名单和安全语法范围内。
func IsValidTokenValue(token, value string) bool {
	if value == "" || len(value) > maxTokenValueLength || hasForbiddenCSS(value) {
		return false
	}
	if _, ok := colorTokenSet[token]; ok {
		return isSafeColorValue(value, 0)
	}
	switch token {
	case "contrast":
		if !reNumberOnly.MatchString(value) {
			return false
		}
		v, err := strconv.ParseFloat(value, 64)
		return err == nil && v >= 0 && v <= 1
	case "code-line-height":
		if !reNumberOnly.MatchString(value) {
			return false
		}
		v, err := strconv.ParseFloat(value, 64)
		return err == nil && v >= 1 && v <= 3
	case "code-tracking":
		if value == "0" {
			return true
		}
		m := reTrackingValue.FindStringSubmatch(value)
		if m == nil {
			return false
		}
		v, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			return false
		}
		if m[2] == "em" {
			return v >= -0.2 && v <= 0.5
		}
		return v >= -4 && v <= 8
	}
	if _, ok := radiusTokenSet[token]; ok {
		if value == "0" {
			return true
		}
		m := reRadiusValue.FindStringSubmatch(value)
		if m == nil {
			return false
		}
		v, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			return false
		}
		if m[2] == "px" {
			return v >= 0 && v <= 64
		}
		return v >= 0 && v <= 4
	}
	if _, ok := fontSizeTokenSet[token]; ok {
		m := reFontSizeValue.FindStringSubmatch(value)
		if m == nil {
			return false
		}
		v, err := strconv.ParseFloat(m[1], 64)
		return err == nil && v >= 10 && v <= 24
	}
	if _, ok := fontFamilyTokenSet[token]; ok {
		return isSafeFontFamily(value)
	}
	return false
}

// ParseTokenOverrides 解析并校验可选的 tokens 覆写表。
func ParseTokenOverrides(value any) (map[string]string, error) {
	if value == nil {
		return nil, newCodeError(ErrInvalidTokens, nil)
	}
	raw, ok := value.(map[string]any)
	if !ok {
		return nil, newCodeError(ErrInvalidTokens, nil)
	}
	if len(raw) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(raw))
	for key, rawVal := range raw {
		if _, allowed := studioTokenSet[key]; !allowed {
			return nil, newCodeError(ErrInvalidTokens, nil)
		}
		str, ok := rawVal.(string)
		if !ok {
			return nil, newCodeError(ErrInvalidTokens, nil)
		}
		trimmed := strings.TrimSpace(str)
		if !IsValidTokenValue(key, trimmed) {
			return nil, newCodeError(ErrInvalidTokens, nil)
		}
		out[key] = trimmed
	}
	return out, nil
}

// Contrast 计算两个 #RRGGBB 颜色之间的 WCAG 2.1 对比度（1.0–21.0）。
func Contrast(first, second string) float64 {
	a := relativeLuminance(first)
	b := relativeLuminance(second)
	hi, lo := a, b
	if b > a {
		hi, lo = b, a
	}
	return (hi + 0.05) / (lo + 0.05)
}

func relativeLuminance(hex string) float64 {
	r, g, b, ok := parseHex6(hex)
	if !ok {
		return 0
	}
	lin := func(v uint8) float64 {
		c := float64(v) / 255.0
		if c <= 0.04045 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	return lin(r)*0.2126 + lin(g)*0.7152 + lin(b)*0.0722
}

func parseHex6(hex string) (r, g, b uint8, ok bool) {
	if len(hex) != 7 || hex[0] != '#' {
		return 0, 0, 0, false
	}
	rv, err1 := strconv.ParseUint(hex[1:3], 16, 8)
	gv, err2 := strconv.ParseUint(hex[3:5], 16, 8)
	bv, err3 := strconv.ParseUint(hex[5:7], 16, 8)
	if err1 != nil || err2 != nil || err3 != nil {
		return 0, 0, 0, false
	}
	return uint8(rv), uint8(gv), uint8(bv), true
}

func isHex6(s string) bool {
	_, _, _, ok := parseHex6(s)
	return ok
}

// ParseSkinJSON 解析原始或带 Markdown 代码块围栏的皮肤 JSON 并执行完整校验。
func ParseSkinJSON(raw string) (Skin, error) {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "```") {
		if idx := strings.Index(trimmed, "\n"); idx >= 0 {
			trimmed = strings.TrimSpace(trimmed[idx+1:])
		}
		trimmed = strings.TrimSpace(strings.TrimSuffix(trimmed, "```"))
	}
	if trimmed == "" {
		return Skin{}, newCodeError(ErrInvalidSkin, nil)
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
		return Skin{}, newCodeError(ErrInvalidSkin, err)
	}
	return ParseSkinMap(obj)
}

// ParseSkinMap 对 JSON 解码后的任意对象执行严格皮肤校验，并验证全部表面与底纹的 WCAG 对比度。
func ParseSkinMap(raw map[string]any) (Skin, error) {
	if raw == nil {
		return Skin{}, newCodeError(ErrInvalidSkin, nil)
	}
	nameRaw, ok := raw["name"].(string)
	if !ok {
		return Skin{}, newCodeError(ErrInvalidName, nil)
	}
	name := strings.TrimSpace(nameRaw)
	if name == "" || len([]rune(name)) > 80 {
		return Skin{}, newCodeError(ErrInvalidName, nil)
	}
	base, ok := raw["base"].(string)
	if !ok || (base != "light" && base != "dark") {
		return Skin{}, newCodeError(ErrInvalidBase, nil)
	}
	colorsRaw, ok := raw["colors"].(map[string]any)
	if !ok {
		return Skin{}, newCodeError(ErrInvalidColors, nil)
	}
	colors, ok := parseSkinColorsMap(colorsRaw)
	if !ok {
		return Skin{}, newCodeError(ErrInvalidColors, nil)
	}

	var backdrop *Backdrop
	if bdVal, exists := raw["backdrop"]; exists && bdVal != nil {
		bdMap, ok := bdVal.(map[string]any)
		if !ok {
			return Skin{}, newCodeError(ErrInvalidBackdrop, nil)
		}
		from, ok1 := bdMap["from"].(string)
		to, ok2 := bdMap["to"].(string)
		if !ok1 || !ok2 || !isHex6(from) || !isHex6(to) {
			return Skin{}, newCodeError(ErrInvalidBackdrop, nil)
		}
		backdrop = &Backdrop{From: strings.ToUpper(from), To: strings.ToUpper(to)}
	}

	var tokens map[string]string
	if tokVal, exists := raw["tokens"]; exists && tokVal != nil {
		parsed, err := ParseTokenOverrides(tokVal)
		if err != nil {
			return Skin{}, err
		}
		tokens = parsed
	}

	var markdownSug *MarkdownSuggestion
	if mdVal, exists := raw["markdown"]; exists && mdVal != nil {
		parsedMD, ok := parseMarkdownSuggestionMap(mdVal)
		if !ok {
			return Skin{}, newCodeError(ErrInvalidMarkdown, nil)
		}
		markdownSug = parsedMD
	}

	return ValidateSkin(Skin{
		Name:     name,
		Base:     base,
		Colors:   colors,
		Backdrop: backdrop,
		Tokens:   tokens,
		Markdown: markdownSug,
	})
}

func parseMarkdownSuggestionMap(raw any) (*MarkdownSuggestion, bool) {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, false
	}
	for k := range m {
		switch k {
		case "preset", "inlineStyle", "inlineTintPct", "codeStyle", "lineHeightPct":
		default:
			return nil, false
		}
	}
	preset, ok := m["preset"].(string)
	if !ok {
		return nil, false
	}
	out := &MarkdownSuggestion{Preset: preset}
	if v, exists := m["inlineStyle"]; exists {
		s, ok := v.(string)
		if !ok {
			return nil, false
		}
		out.InlineStyle = s
	}
	if v, exists := m["codeStyle"]; exists {
		s, ok := v.(string)
		if !ok {
			return nil, false
		}
		out.CodeStyle = s
	}
	readOptInt := func(key string) (*int, bool) {
		v, exists := m[key]
		if !exists {
			return nil, true
		}
		switch n := v.(type) {
		case float64:
			if math.Trunc(n) != n || math.IsNaN(n) || math.IsInf(n, 0) {
				return nil, false
			}
			iv := int(n)
			return &iv, true
		case int:
			iv := n
			return &iv, true
		default:
			return nil, false
		}
	}
	tint, ok := readOptInt("inlineTintPct")
	if !ok {
		return nil, false
	}
	lh, ok := readOptInt("lineHeightPct")
	if !ok {
		return nil, false
	}
	out.InlineTintPct = tint
	out.LineHeightPct = lh
	if !out.Valid() {
		return nil, false
	}
	return out, true
}

func parseSkinColorsMap(raw map[string]any) (SkinColors, bool) {
	readHex := func(key string) (string, bool) {
		v, ok := raw[key].(string)
		if !ok || !isHex6(v) {
			return "", false
		}
		return strings.ToUpper(v), true
	}
	var c SkinColors
	dsts := []struct {
		key string
		dst *string
	}{
		{"bgRoot", &c.BgRoot},
		{"bgMain", &c.BgMain},
		{"bgSidebar", &c.BgSidebar},
		{"bgElevated", &c.BgElevated},
		{"bgHover", &c.BgHover},
		{"bgActive", &c.BgActive},
		{"textPrimary", &c.TextPrimary},
		{"textSecondary", &c.TextSecondary},
		{"textTertiary", &c.TextTertiary},
		{"accent", &c.Accent},
		{"accentDim", &c.AccentDim},
		{"border", &c.Border},
	}
	for _, item := range dsts {
		v, ok := readHex(item.key)
		if !ok {
			return SkinColors{}, false
		}
		*item.dst = v
	}
	return c, true
}

// ValidateSkin 对强类型 Skin 执行完整格式、白名单与 WCAG 对比度校验，返回规范化后的副本。
func ValidateSkin(in Skin) (Skin, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" || len([]rune(name)) > 80 {
		return Skin{}, newCodeError(ErrInvalidName, nil)
	}
	if in.Base != "light" && in.Base != "dark" {
		return Skin{}, newCodeError(ErrInvalidBase, nil)
	}
	norm := func(s string) (string, bool) {
		if !isHex6(s) {
			return "", false
		}
		return strings.ToUpper(s), true
	}
	c := in.Colors
	fields := []*string{
		&c.BgRoot, &c.BgMain, &c.BgSidebar, &c.BgElevated, &c.BgHover, &c.BgActive,
		&c.TextPrimary, &c.TextSecondary, &c.TextTertiary, &c.Accent, &c.AccentDim, &c.Border,
	}
	for _, f := range fields {
		v, ok := norm(*f)
		if !ok {
			return Skin{}, newCodeError(ErrInvalidColors, nil)
		}
		*f = v
	}

	var bd *Backdrop
	if in.Backdrop != nil {
		from, ok1 := norm(in.Backdrop.From)
		to, ok2 := norm(in.Backdrop.To)
		if !ok1 || !ok2 {
			return Skin{}, newCodeError(ErrInvalidBackdrop, nil)
		}
		bd = &Backdrop{From: from, To: to}
	}

	var tokens map[string]string
	if len(in.Tokens) > 0 {
		rawTok := make(map[string]any, len(in.Tokens))
		for k, v := range in.Tokens {
			rawTok[k] = v
		}
		parsed, err := ParseTokenOverrides(rawTok)
		if err != nil {
			return Skin{}, err
		}
		tokens = parsed
	}

	var markdownSug *MarkdownSuggestion
	if in.Markdown != nil {
		if !in.Markdown.Valid() {
			return Skin{}, newCodeError(ErrInvalidMarkdown, nil)
		}
		markdownSug = in.Markdown.Clone()
	}

	backgrounds := []string{c.BgRoot, c.BgMain, c.BgSidebar, c.BgElevated, c.BgHover, c.BgActive}
	if bd != nil {
		backgrounds = append(backgrounds, bd.From, bd.To)
	}
	for _, bg := range backgrounds {
		if Contrast(c.TextPrimary, bg) < 4.5 || Contrast(c.TextSecondary, bg) < 4.5 || Contrast(c.TextTertiary, bg) < 3.0 {
			return Skin{}, newCodeError(ErrLowContrast, nil)
		}
	}

	out := Skin{
		Name:     name,
		Base:     in.Base,
		Colors:   c,
		Backdrop: bd,
		Tokens:   tokens,
		Markdown: markdownSug,
	}
	if !checkCodeTokenContrast(out) {
		return Skin{}, newCodeError(ErrLowContrast, nil)
	}
	return out, nil
}

// checkCodeTokenContrast 校验显式声明的 code-* 与 inline-code-* token 在 bgMain 合成后的对比度（>= 4.5:1）。
func checkCodeTokenContrast(skin Skin) bool {
	if len(skin.Tokens) == 0 {
		return true
	}
	_, hasInlineBg := skin.Tokens["inline-code-bg"]
	_, hasInlineFg := skin.Tokens["inline-code-fg"]
	_, hasCodeBg := skin.Tokens["code-bg"]
	_, hasCodeFg := skin.Tokens["code-fg"]
	if !hasInlineBg && !hasInlineFg && !hasCodeBg && !hasCodeFg {
		return true
	}
	mr, mg, mb, ok := parseHex6(skin.Colors.BgMain)
	if !ok {
		return true
	}
	mainBg := RGBA{R: mr, G: mg, B: mb, A: 1}
	res := ResolveSkinTokens(skin)
	if shell, ok := res.Colors["shell"]; ok {
		mainBg = compositeRGBAOver(mainBg, shell)
	}
	ink := RGBA{A: 1}
	if ir, ig, ib, ok := parseHex6(skin.Colors.TextPrimary); ok {
		ink = RGBA{R: ir, G: ig, B: ib, A: 1}
	}
	if resolvedInk, ok := res.Colors["ink"]; ok {
		ink = resolvedInk
	}
	if hasInlineBg || hasInlineFg {
		bg := mainBg
		if hasInlineBg {
			if rawBg, ok := res.Colors["inline-code-bg"]; ok {
				bg = compositeRGBAOver(mainBg, rawBg)
			}
		}
		fg := ink
		if hasInlineFg {
			if rawFg, ok := res.Colors["inline-code-fg"]; ok {
				fg = rawFg
			}
		}
		if contrastRGBA(compositeRGBAOver(bg, fg), bg) < 4.5 {
			return false
		}
	}
	if hasCodeBg || hasCodeFg {
		bg := mainBg
		if hasCodeBg {
			if rawBg, ok := res.Colors["code-bg"]; ok {
				bg = compositeRGBAOver(mainBg, rawBg)
			}
		}
		fg := ink
		if hasCodeFg {
			if rawFg, ok := res.Colors["code-fg"]; ok {
				fg = rawFg
			}
		}
		if contrastRGBA(compositeRGBAOver(bg, fg), bg) < 4.5 {
			return false
		}
	}
	return true
}

func compositeRGBAOver(bg, fg RGBA) RGBA {
	a := clamp01(float64(fg.A))
	if a <= 0 {
		return RGBA{R: bg.R, G: bg.G, B: bg.B, A: 1}
	}
	if a >= 1 {
		return RGBA{R: fg.R, G: fg.G, B: fg.B, A: 1}
	}
	inv := 1.0 - a
	ch := func(fv, bv uint8) uint8 {
		return uint8(math.Round(clamp01((float64(fv)*a+float64(bv)*inv)/255.0) * 255.0))
	}
	return RGBA{R: ch(fg.R, bg.R), G: ch(fg.G, bg.G), B: ch(fg.B, bg.B), A: 1}
}

func contrastRGBA(a, b RGBA) float64 {
	lum := func(c RGBA) float64 {
		lin := func(v uint8) float64 {
			x := float64(v) / 255.0
			if x <= 0.04045 {
				return x / 12.92
			}
			return math.Pow((x+0.055)/1.055, 2.4)
		}
		return 0.2126*lin(c.R) + 0.7152*lin(c.G) + 0.0722*lin(c.B)
	}
	la, lb := lum(a), lum(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}
