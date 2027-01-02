// speak_plan.go 将同一智能体回合的原始 Markdown 拆分为带精确消息定位、自然语块焦点权重与非正文块索引的结构化朗读计划，
// 并提供轻量化 PCM16 人声起止边界检测以消除句首/句尾静音导致的音画漂移。
package voice

import (
	"encoding/binary"
	"fmt"
	"math"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/wJiaaa/plume/pkg/uischema"
)

// i18n-exempt: 行内 URL 边界正则包含中文标点终止符，不涉及界面文案。
var (
	reInlineURLToken = regexp.MustCompile(`https?://[^\s\)\]>，。；、！？'"` + "`" + `]+`)
	reMultiplyDims   = regexp.MustCompile(`\b(\d{2,5})\s*[×xX*]\s*(\d{2,5})\b`)
)

type turnMessageSource struct {
	Seq int
	Raw string
}

type speakFocusUnit struct {
	Text      string
	Occ       int
	StartFrac float64
	EndFrac   float64
}

type speakPlanItem struct {
	ID          string
	MessageSeq  int
	SpeakText   string
	Sentence    string
	SentenceOcc int
	Units       []speakFocusUnit
	BlockKind   string // "", "table", "code", "image", "math"
	BlockIndex  int
	Summary     bool
}

func (it speakPlanItem) badgeText(m uiMessages, paused bool) string {
	switch it.BlockKind {
	case "table":
		if paused {
			return m.pausedTableBadge
		}
		return m.summaryTableBadge
	case "code":
		if paused {
			return m.pausedCodeBadge
		}
		return m.summaryCodeBadge
	case "chart":
		if paused {
			return m.pausedChartBadge
		}
		return m.summaryChartBadge
	case "card":
		if paused {
			return m.pausedCardBadge
		}
		return m.summaryCardBadge
	case "image":
		if paused {
			return m.pausedImageBadge
		}
		return m.summaryImageBadge
	case "math":
		if paused {
			return m.pausedMathBadge
		}
		return m.summaryMathBadge
	default:
		return ""
	}
}

func (it speakPlanItem) toAnchor(m uiMessages) uischema.ReplyHighlightAnchor {
	return uischema.ReplyHighlightAnchor{
		ID:         it.ID,
		MessageSeq: it.MessageSeq,
		Sentence:   it.Sentence,
		Occurrence: it.SentenceOcc,
		BlockKind:  it.BlockKind,
		BlockIndex: it.BlockIndex,
		Summary:    it.Summary,
		Badge:      it.badgeText(m, false),
	}
}

func blockKindToken(k mdBlockKind) string {
	switch k {
	case blockTable:
		return "table"
	case blockCode:
		return "code"
	case blockChart:
		return "chart"
	case blockCard:
		return "card"
	case blockImage:
		return "image"
	case blockMath:
		return "math"
	default:
		return ""
	}
}

// BuildSpeakPlan 按同回合多条消息顺序构建结构化朗读计划：
// 每条普通正文按自然句保留渲染可见文本、句内出现序号与自然语块切分；
// 每个非正文块（表格/代码块/图片/公式）及其隐藏 <plume-speak> 概括绑定对应块类型与 0-based 序号。
func BuildSpeakPlan(sources []turnMessageSource) []speakPlanItem {
	var all []speakPlanItem
	for _, src := range sources {
		raw := strings.ReplaceAll(src.Raw, "\r\n", "\n")
		raw = reHTMLComment.ReplaceAllString(raw, "")
		blocks := parseMarkdownBlocks(raw)
		if len(blocks) == 0 {
			continue
		}
		zh := detectSpeechChinese(blocks)
		blockCounts := map[string]int{}
		sentCounts := map[string]int{}
		for i := 0; i < len(blocks); i++ {
			b := blocks[i]
			switch b.kind {
			case blockSpeak:
				if clean := cleanProseForSpeech(b.text); clean != "" {
					all = append(all, speakPlanItem{
						MessageSeq: src.Seq,
						SpeakText:  ensureSentenceEnd(clean, zh),
						Summary:    true,
					})
				}
			case blockProse:
				all = appendProsePlanItems(all, src.Seq, b.text, zh, sentCounts)
			case blockCode, blockChart, blockCard, blockTable, blockImage, blockMath:
				kindTok := blockKindToken(b.kind)
				blkIdx := blockCounts[kindTok]
				blockCounts[kindTok] = blkIdx + 1
				var speakText string
				if i+1 < len(blocks) && blocks[i+1].kind == blockSpeak {
					if clean := cleanProseForSpeech(blocks[i+1].text); clean != "" {
						speakText = ensureSentenceEnd(clean, zh)
					}
					i++
				} else {
					speakText = fallbackSummaryForBlock(b, zh)
				}
				if strings.TrimSpace(speakText) != "" {
					all = append(all, speakPlanItem{
						MessageSeq: src.Seq,
						SpeakText:  speakText,
						BlockKind:  kindTok,
						BlockIndex: blkIdx,
						Summary:    true,
					})
				}
			}
		}
	}
	for i := range all {
		all[i].ID = fmt.Sprintf("seg:%d", i)
	}
	return all
}

func appendProsePlanItems(dst []speakPlanItem, msgSeq int, prose string, docZH bool, sentCounts map[string]int) []speakPlanItem {
	lines := strings.Split(prose, "\n")
	for _, rawLine := range lines {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" {
			continue
		}
		isHeading := reHeadingPrefix.MatchString(trimmed)
		ln := reHeadingPrefix.ReplaceAllString(trimmed, "")
		ln = reQuotePrefix.ReplaceAllString(ln, "")
		ln = reBulletPrefix.ReplaceAllString(ln, "")
		ln = reOrderedPrefix.ReplaceAllString(ln, "")
		visible := strings.TrimSpace(cleanDisplayInlineMarkdown(ln))
		if visible == "" {
			continue
		}
		if isHeading {
			occKey := strings.ToLower(visible)
			occ := sentCounts[occKey]
			sentCounts[occKey] = occ + 1
			zh := docZH || looksMostlyChinese(visible)
			speak, units := buildPairedFocusUnits(visible, zh)
			if speak == "" {
				speak = visible
			}
			dst = append(dst, speakPlanItem{
				MessageSeq:  msgSeq,
				SpeakText:   ensureSentenceEnd(speak, zh),
				Sentence:    visible,
				SentenceOcc: occ,
				Units:       units,
			})
			continue
		}
		for _, sent := range splitNaturalSentences(visible) {
			sent = strings.TrimSpace(sent)
			if sent == "" {
				continue
			}
			occKey := strings.ToLower(sent)
			occ := sentCounts[occKey]
			sentCounts[occKey] = occ + 1
			zh := docZH || looksMostlyChinese(sent)
			speak, units := buildPairedFocusUnits(sent, zh)
			if speak == "" {
				speak = sent
			}
			dst = append(dst, speakPlanItem{
				MessageSeq:  msgSeq,
				SpeakText:   ensureSentenceEnd(speak, zh),
				Sentence:    sent,
				SentenceOcc: occ,
				Units:       units,
			})
		}
	}
	return dst
}

// cleanDisplayInlineMarkdown 保留屏幕可见文字（含 URL 与文件短名）以与渲染高亮 1:1 对齐，
// 不像旧逻辑那样删掉 URL 或保留冗长嵌套路径导致匹配失败与口播乱读。
func cleanDisplayInlineMarkdown(s string) string {
	s = reInlineImage.ReplaceAllStringFunc(s, func(m string) string {
		sub := reInlineImage.FindStringSubmatch(m)
		if len(sub) == 2 && strings.TrimSpace(sub[1]) != "" {
			return strings.TrimSpace(sub[1])
		}
		return ""
	})
	s = reMarkdownLink.ReplaceAllString(s, "$1")
	s = reHTMLTag.ReplaceAllString(s, "")
	replacer := strings.NewReplacer(
		"***", "",
		"___", "",
		"**", "",
		"__", "",
		"~~", "",
		"`", "",
	)
	s = replacer.Replace(s)
	s = stripSingleEmphasis(s)
	s = collapseCodeFilePathsInText(s)
	s = reMultiSpace.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

func collapseCodeFilePathsInText(s string) string {
	if !strings.Contains(s, "/") {
		return s
	}
	var out strings.Builder
	out.Grow(len(s))
	for i := 0; i < len(s); {
		if strings.HasPrefix(s[i:], "http://") || strings.HasPrefix(s[i:], "https://") {
			loc := reInlineURLToken.FindStringIndex(s[i:])
			if loc != nil && loc[0] == 0 {
				out.WriteString(s[i : i+loc[1]])
				i += loc[1]
				continue
			}
		}
		if !isPathIdentByte(s[i]) {
			out.WriteByte(s[i])
			i++
			continue
		}
		j := i + 1
		for j < len(s) && isPathIdentByte(s[j]) {
			j++
		}
		tok := s[i:j]
		if base, ok := shortFileBaseFromPath(tok); ok {
			out.WriteString(base)
		} else {
			out.WriteString(tok)
		}
		i = j
	}
	return out.String()
}

func isPathIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') ||
		b == '/' || b == '.' || b == '_' || b == '-' || b == ':'
}

func shortFileBaseFromPath(tok string) (string, bool) {
	if strings.Contains(tok, "://") || !strings.Contains(tok, "/") {
		return "", false
	}
	slash := strings.LastIndexByte(tok, '/')
	if slash < 0 || slash+1 >= len(tok) {
		return "", false
	}
	base := tok[slash+1:]
	// 去除可选行号后缀如 foo.go:123
	cleanBase := base
	if colon := strings.IndexByte(cleanBase, ':'); colon > 0 {
		cleanBase = cleanBase[:colon]
	}
	dot := strings.LastIndexByte(cleanBase, '.')
	if dot <= 0 || dot+1 >= len(cleanBase) {
		return "", false
	}
	ext := strings.ToLower(cleanBase[dot+1:])
	if len(ext) < 1 || len(ext) > 6 {
		return "", false
	}
	for i := 0; i < len(ext); i++ {
		if ext[i] < 'a' || ext[i] > 'z' {
			return "", false
		}
	}
	return cleanBase, true
}

// buildPairedFocusUnits 将屏幕可见句拆分为成对的 (屏幕锚定语块, 自然口语片段)：
// 彻底解耦屏幕显示与 TTS 口播，按实际口播音节权重分配时间轴，根治路径/URL/下划线乱读与音画偏移。
func buildPairedFocusUnits(sentence string, zh bool) (string, []speakFocusUnit) {
	type pairedUnit struct {
		display string
		speak   string
		weight  float64
	}
	var (
		raw        []pairedUnit
		speakParts []string
	)
	prevSpeak := func() string {
		if len(speakParts) == 0 {
			return ""
		}
		return speakParts[len(speakParts)-1]
	}
	appendSpeak := func(sp string) {
		sp = strings.TrimSpace(sp)
		if sp == "" {
			return
		}
		speakParts = append(speakParts, sp)
	}
	pushPair := func(disp, sp string, extraPause float64) {
		disp = strings.TrimSpace(disp)
		sp = strings.TrimSpace(sp)
		if sp != "" {
			appendSpeak(sp)
		}
		if disp == "" {
			if len(raw) > 0 && extraPause > 0 {
				raw[len(raw)-1].weight += extraPause
			}
			return
		}
		wSrc := sp
		if wSrc == "" {
			wSrc = disp
		}
		w := estimateUnitWeight(wSrc) + extraPause
		raw = append(raw, pairedUnit{display: disp, speak: sp, weight: max(0.6, w)})
	}

	runes := []rune(sentence)
	for i := 0; i < len(runes); {
		r := runes[i]
		if unicode.IsSpace(r) {
			i++
			continue
		}
		// 1. 完整 URL（保留屏幕原串做高亮，口播自然转为「页面链接」/「本地地址」）
		rest := string(runes[i:])
		if strings.HasPrefix(rest, "http://") || strings.HasPrefix(rest, "https://") {
			if loc := reInlineURLToken.FindStringIndex(rest); loc != nil && loc[0] == 0 {
				urlStr := rest[:loc[1]]
				sp := speakTextForURL(urlStr, prevSpeak(), zh)
				pushPair(urlStr, sp, 0.9)
				i += utf8.RuneCountInString(urlStr)
				continue
			}
		}
		// 2. 分辨率/尺寸乘号（如 1568×832）
		if loc := reMultiplyDims.FindStringIndex(rest); loc != nil && loc[0] == 0 {
			dimStr := rest[:loc[1]]
			sub := reMultiplyDims.FindStringSubmatch(dimStr)
			sp := dimStr
			if len(sub) == 3 {
				if zh {
					// i18n-exempt: 中文朗读口语化发声词，不涉及界面显示。
					sp = sub[1] + " 乘 " + sub[2]
				} else {
					sp = sub[1] + " by " + sub[2]
				}
			}
			pushPair(dimStr, sp, 0)
			i += utf8.RuneCountInString(dimStr)
			continue
		}
		// 3. 圆圈序号 ①..⑩
		if idx, ok := circledNumberIndex(r); ok {
			sp := spokenCircledNumber(idx, zh)
			appendSpeak(sp)
			if len(raw) > 0 {
				raw[len(raw)-1].weight += 1.2
			}
			i++
			continue
		}
		// 4. 流程箭头 → / ->
		if r == '→' || (r == '-' && i+1 < len(runes) && runes[i+1] == '>') {
			if zh {
				// i18n-exempt: 中文朗读口语连接词，不涉及界面显示。
				appendSpeak("，然后")
			} else {
				appendSpeak(", then ")
			}
			if len(raw) > 0 {
				raw[len(raw)-1].weight += 1.1
			}
			if r == '-' {
				i += 2
			} else {
				i++
			}
			continue
		}
		// 5. 停顿标点
		if isPausePunct(r) {
			appendSpeak(string(r))
			if len(raw) > 0 {
				raw[len(raw)-1].weight += punctPauseWeight(r)
			}
			i++
			continue
		}
		// 6. ASCII 词/文件名/蛇形表名/代码参数（保留屏幕原文，口播自然化）
		if isASCIIWordRune(r) {
			j := i + 1
			for j < len(runes) && isASCIIWordRune(runes[j]) {
				j++
			}
			tok := string(runes[i:j])
			sp := naturalSpeakForASCIIToken(tok, zh)
			pushPair(tok, sp, 0)
			i = j
			continue
		}
		// 7. 中文语块（2-4 字舒适节拍）
		if isCJKRune(r) {
			j := i + 1
			for j < len(runes) && isCJKRune(runes[j]) {
				j++
			}
			seg := runes[i:j]
			for _, part := range chunkCJKRunes(seg) {
				s := string(part)
				pushPair(s, s, 0)
			}
			i = j
			continue
		}
		// 括号/破折号在口播中补短停顿避免前后词语生硬粘连
		if r == '（' || r == '(' || r == '）' || r == ')' || r == '—' {
			// i18n-exempt: TTS 口播短停顿标点，不涉及界面显示。
			appendSpeak("，")
			if len(raw) > 0 {
				raw[len(raw)-1].weight += 0.6
			}
		}
		i++
	}

	speakText := joinNaturalSpeakParts(speakParts)
	if len(raw) == 0 {
		return speakText, []speakFocusUnit{{Text: sentence, Occ: 0, StartFrac: 0, EndFrac: 1}}
	}
	totalW := 0.0
	for _, u := range raw {
		totalW += u.weight
	}
	if totalW <= 0 {
		totalW = float64(len(raw))
	}
	seen := make(map[string]int, len(raw))
	out := make([]speakFocusUnit, 0, len(raw))
	acc := 0.0
	for _, u := range raw {
		key := strings.ToLower(u.display)
		occ := seen[key]
		seen[key] = occ + 1
		start := acc / totalW
		acc += u.weight
		end := acc / totalW
		out = append(out, speakFocusUnit{
			Text:      u.display,
			Occ:       occ,
			StartFrac: start,
			EndFrac:   end,
		})
	}
	out[len(out)-1].EndFrac = 1.0
	return speakText, out
}

func joinNaturalSpeakParts(parts []string) string {
	var b strings.Builder
	for _, p := range parts {
		if p == "" {
			continue
		}
		if b.Len() > 0 {
			prev := b.String()
			lastR, _ := utf8.DecodeLastRuneInString(prev)
			firstR, _ := utf8.DecodeRuneInString(p)
			if isPausePunct(firstR) && isPausePunct(lastR) {
				continue
			}
			if (isASCIILetterOrDigit(lastR) && isASCIILetterOrDigit(firstR)) ||
				(isCJKRune(lastR) && isASCIILetterOrDigit(firstR)) ||
				(isASCIILetterOrDigit(lastR) && isCJKRune(firstR)) {
				b.WriteByte(' ')
			}
		}
		b.WriteString(p)
	}
	res := strings.TrimSpace(b.String())
	// i18n-exempt: 口播尾部停顿标点裁剪，不涉及界面显示。
	res = strings.TrimRight(res, "，,、 ")
	return res
}

func isASCIILetterOrDigit(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}

// i18n-exempt: 中文 TTS 口播自然化映射词（仅送语音合成不展示在界面）。
func speakTextForURL(rawURL, prev string, zh bool) string {
	low := strings.ToLower(rawURL)
	isLocal := strings.Contains(low, "127.0.0.1") || strings.Contains(low, "localhost")
	if zh {
		if isLocal {
			if strings.HasSuffix(prev, "本机") || strings.HasSuffix(prev, "本地") {
				return "页面链接"
			}
			return "本地页面链接"
		}
		return "对应链接"
	}
	if isLocal {
		return "local page link"
	}
	return "link"
}

func circledNumberIndex(r rune) (int, bool) {
	if r >= '①' && r <= '⑩' {
		return int(r-'①') + 1, true
	}
	return 0, false
}

// i18n-exempt: 中文 TTS 序号口播映射，不涉及界面显示。
func spokenCircledNumber(n int, zh bool) string {
	if !zh {
		return fmt.Sprintf("item %d, ", n)
	}
	nums := []string{"", "一", "二", "三", "四", "五", "六", "七", "八", "九", "十"}
	if n >= 1 && n < len(nums) {
		return "第" + nums[n] + "，"
	}
	return fmt.Sprintf("第%d，", n)
}

// i18n-exempt: 中文 TTS 代码符号口播化映射（等于/点/加），不涉及界面显示。
func naturalSpeakForASCIIToken(tok string, zh bool) string {
	if base, ok := shortFileBaseFromPath(tok); ok {
		tok = base
	}
	// 代码等式（如 teleported=false）
	if strings.Contains(tok, "=") && !strings.Contains(tok, "://") {
		eq := " equals "
		if zh {
			eq = " 等于 "
		}
		parts := strings.Split(tok, "=")
		for i := range parts {
			parts[i] = naturalSpeakForASCIIToken(parts[i], zh)
		}
		return strings.Join(parts, eq)
	}
	// 常见带后缀文件名（MatchList.vue / dialog.scss）
	if dot := strings.LastIndexByte(tok, '.'); dot > 0 && dot+1 < len(tok) && !strings.Contains(tok, "/") {
		stem := tok[:dot]
		ext := strings.ToLower(tok[dot+1:])
		switch ext {
		case "vue", "scss", "css", "less", "ts", "tsx", "js", "jsx", "go", "py", "rs", "java", "kt", "swift", "json", "yaml", "yml", "toml", "md", "sql", "html", "sh", "xml", "csv", "xlsx", "pdf", "png", "jpg", "svg":
			if zh {
				return splitCamelAndUnderscoreForSpeech(stem) + " 点 " + ext
			}
			return splitCamelAndUnderscoreForSpeech(stem) + " dot " + ext
		}
	}
	// 含下划线的数据库表名/代码标识符（如 ydsy_change_field_category）
	if strings.Contains(tok, "_") {
		segs := strings.Split(tok, "_")
		var readable []string
		for idx, seg := range segs {
			seg = strings.TrimSpace(seg)
			if seg == "" {
				continue
			}
			// 跳过无元音全小写前缀拼音缩写（如 ydsy / sbydsy），避免 TTS 胡乱拼读。
			if idx == 0 && len(segs) >= 3 && looksLikeUnpronounceableAbbrev(seg) {
				continue
			}
			readable = append(readable, seg)
		}
		if len(readable) > 0 {
			return strings.Join(readable, " ")
		}
	}
	// 连字符参数（如 bottom-end）
	if strings.Contains(tok, "-") && len(tok) > 2 {
		return strings.ReplaceAll(tok, "-", " ")
	}
	if tok == "+" {
		if zh {
			return "加"
		}
		return "plus"
	}
	return tok
}

func splitCamelAndUnderscoreForSpeech(s string) string {
	s = strings.ReplaceAll(s, "_", " ")
	s = strings.ReplaceAll(s, "-", " ")
	return strings.TrimSpace(s)
}

func looksLikeUnpronounceableAbbrev(seg string) bool {
	if len(seg) < 2 || len(seg) > 7 {
		return false
	}
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		if c < 'a' || c > 'z' {
			return false
		}
		switch c {
		case 'a', 'e', 'i', 'o', 'u':
			return false
		}
	}
	return true
}

// estimateSpeakDurationMs 估算一段自然口播文本在目标语速下的近似毫秒时长，供流式下载未完时防焦点狂飙倒车。
func estimateSpeakDurationMs(speakText string, speed float64) float64 {
	if speed <= 0.3 {
		speed = 1.0
	}
	var cjk, ascii, punct int
	for _, r := range speakText {
		switch {
		case isCJKRune(r):
			cjk++
		case isPausePunct(r):
			punct++
		case isASCIILetterOrDigit(r):
			ascii++
		}
	}
	ms := float64(cjk)*230.0 + float64(ascii)*68.0 + float64(punct)*210.0 + 320.0
	ms /= speed
	if ms < 480 {
		ms = 480
	}
	return ms
}

// splitFocusUnits 保留单测兼容入口，底层复用 buildPairedFocusUnits。
func splitFocusUnits(sentence string) []speakFocusUnit {
	_, units := buildPairedFocusUnits(sentence, looksMostlyChinese(sentence))
	return units
}

func chunkCJKRunes(seg []rune) [][]rune {
	n := len(seg)
	if n <= 4 {
		return [][]rune{seg}
	}
	var out [][]rune
	for pos := 0; pos < n; {
		rem := n - pos
		step := 3
		switch {
		case rem <= 4:
			step = rem
		case rem == 5:
			step = 2
		case rem == 7:
			step = 3
		}
		out = append(out, seg[pos:pos+step])
		pos += step
	}
	return out
}

func isASCIIWordRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
		r == '_' || r == '-' || r == '+' || r == '=' || r == ':' || r == '.' || r == '/' || r == '!'
}

func isCJKRune(r rune) bool {
	return (r >= 0x4E00 && r <= 0x9FFF) || (r >= 0x3400 && r <= 0x4DBF) ||
		(r >= 0x3040 && r <= 0x30FF) || (r >= 0xAC00 && r <= 0xD7AF)
}

func isPausePunct(r rune) bool {
	switch r {
	case '，', ',', '、', '；', ';', '：', '。', '.', '！', '!', '？', '?':
		return true
	default:
		return false
	}
}

func punctPauseWeight(r rune) float64 {
	switch r {
	case '。', '！', '？', '!', '?':
		return 1.8
	case '；', ';', '：':
		return 1.4
	default:
		return 1.1
	}
}

func estimateUnitWeight(s string) float64 {
	var cjk, ascii int
	for _, r := range s {
		if isCJKRune(r) {
			cjk++
		} else if r < 128 && !unicode.IsSpace(r) {
			ascii++
		} else if !unicode.IsSpace(r) {
			cjk++
		}
	}
	w := float64(cjk)
	if ascii > 0 {
		w += max(1.0, float64(ascii)/2.6)
	}
	if w <= 0 {
		w = float64(utf8.RuneCountInString(s))
	}
	return w
}

// analyzePCM16SpeechBounds 以 20ms 窗口轻量扫描一段 PCM16 语音的真实开口与收声毫秒边界，
// 剔除 TTS 句首吸气与句尾静音拖尾，让词级高亮更贴合人耳听到的开口时刻。
func analyzePCM16SpeechBounds(pcm []byte, sampleRate, channels int) (startMs, endMs, totalMs float64) {
	if sampleRate <= 0 || channels <= 0 {
		return 0, 0, 0
	}
	bytesPerSec := float64(sampleRate * channels * 2)
	totalMs = float64(len(pcm)) / bytesPerSec * 1000.0
	if totalMs <= 80 {
		return 0, totalMs, totalMs
	}
	winBytes := sampleRate * channels * 2 * 20 / 1000
	if winBytes < 4 {
		return 0, totalMs, totalMs
	}
	winCount := len(pcm) / winBytes
	if winCount <= 2 {
		return 0, totalMs, totalMs
	}
	const speechRMSThreshold = 0.015
	firstVoice, lastVoice := -1, -1
	for w := 0; w < winCount; w++ {
		off := w * winBytes
		var sumSq float64
		nSamp := winBytes / 2
		for i := 0; i < nSamp; i += 2 { // 步长 2 降采样，极快且足够精确
			v := float64(int16(binary.LittleEndian.Uint16(pcm[off+i*2:off+i*2+2]))) / 32768.0
			sumSq += v * v
		}
		rms := math.Sqrt(sumSq / float64(max(1, nSamp/2)))
		if rms >= speechRMSThreshold {
			if firstVoice < 0 {
				firstVoice = w
			}
			lastVoice = w
		}
	}
	if firstVoice < 0 || lastVoice <= firstVoice {
		return 0, totalMs, totalMs
	}
	startMs = float64(firstVoice) * 20.0
	endMs = min(totalMs, float64(lastVoice+1)*20.0)
	if endMs-startMs < 60 {
		return 0, totalMs, totalMs
	}
	return startMs, endMs, totalMs
}
