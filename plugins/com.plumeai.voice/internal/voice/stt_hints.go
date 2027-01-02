// stt_hints.go 提供语音输入阶段的 PCM16 帧能量计算、逐字母拼写与未完句形态检测、
// 自适应静音停录策略，以及从当前会话提取近期术语热词与轻量上下文的辅助能力。
package voice

import (
	"context"
	"encoding/binary"
	"math"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	sttMaxHotwords      = 30
	sttMaxContextRunes  = 240
	sttHintsFetchBudget = 250 * time.Millisecond
)

// i18n-exempt: 热词与逐字母拼写检测正则仅用于解析中英混排标点与专名标记，不涉及界面文案。
var (
	reHotwordToken     = regexp.MustCompile(`[A-Za-z][A-Za-z0-9_.+#-]{1,31}`)
	reBacktickPhrase   = regexp.MustCompile("`([^`\\n]{2,40})`")
	reMarkedCJKTerm    = regexp.MustCompile(`(?:\*\*|「|《)([\p{Han}A-Za-z0-9·]{2,12})(?:\*\*|」|》)`)
	reSpellingTail     = regexp.MustCompile(`(?i)(?:^|[\s,，、。:：\-/])([a-z](?:[\s,，、\-/\.]+[a-z]){0,15})\s*$`)
	reMultiSingleAlpha = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])([a-z](?:[\s,，、\-/\.]+[a-z]){1,15})(?:$|[^a-z0-9])`)
	reSingleAlphaOnly  = regexp.MustCompile(`(?i)^[\s,，、。\-/\.]*[a-z](?:[\s,，、\-/\.]+[a-z]){0,15}[\s,，、。\-/\.]*$`)
)

var sttHotwordStopList = map[string]struct{}{
	"the": {}, "and": {}, "for": {}, "with": {}, "this": {}, "that": {}, "from": {},
	"have": {}, "has": {}, "had": {}, "will": {}, "would": {}, "could": {}, "should": {},
	"your": {}, "you": {}, "are": {}, "was": {}, "were": {}, "been": {}, "being": {},
	"not": {}, "but": {}, "can": {}, "all": {}, "any": {}, "our": {}, "out": {},
	"one": {}, "two": {}, "its": {}, "into": {}, "over": {}, "more": {}, "also": {},
	"http": {}, "https": {}, "www": {}, "com": {}, "org": {}, "net": {},
	"true": {}, "false": {}, "null": {}, "none": {}, "json": {}, "text": {}, "type": {},
	"code": {}, "file": {}, "line": {}, "name": {}, "data": {}, "item": {}, "list": {},
	"user": {}, "role": {}, "mode": {}, "info": {}, "note": {}, "hint": {},
}

// i18n-exempt: 静音端点检测用的中文口语未完句后缀词表，不涉及界面文案。
var sttIncompleteSuffixes = []string{
	"，", ",", "、", "：", ":", "—", "-",
	"不是", "不对", "我说的是", "我是说", "就是", "那个", "拼一下", "我拼一下",
	"拼成", "写成", "字母", "然后", "或者", "以及", "还有", "关于", "比如", "呃", "嗯",
}

// sttVoiceHints 封装单次语音识别可选附带的近期热词与简短对话上下文。
type sttVoiceHints struct {
	Hotwords []string
	Context  string
}

func (h sttVoiceHints) empty() bool {
	return len(h.Hotwords) == 0 && strings.TrimSpace(h.Context) == ""
}

// analyzePCM16Frame 直接计算 16-bit 小端单帧 PCM 音频的真实归一化 RMS 与峰值（[0..1]），
// 避免仅依赖宿主瞬时电平读数导致短促字母爆破音漏检。
func analyzePCM16Frame(pcm []byte) (rms, peak float64) {
	n := len(pcm) / 2
	if n == 0 {
		return 0, 0
	}
	var sumSq float64
	for i := 0; i < n; i++ {
		s := float64(int16(binary.LittleEndian.Uint16(pcm[i*2:i*2+2]))) / 32768.0
		a := math.Abs(s)
		if a > peak {
			peak = a
		}
		sumSq += s * s
	}
	rms = math.Sqrt(sumSq / float64(n))
	if rms > 1 {
		rms = 1
	}
	if peak > 1 {
		peak = 1
	}
	return rms, peak
}

// looksLikeLetterSpelling 报告文本是否呈现逐字母拼写特征（例如 "v"、"v u e"、"u-n-d-e-r" 或末尾刚念到字母序列）。
func looksLikeLetterSpelling(text string) bool {
	s := strings.TrimSpace(text)
	if s == "" {
		return false
	}
	if reSingleAlphaOnly.MatchString(s) {
		return true
	}
	if reMultiSingleAlpha.MatchString(s) {
		return true
	}
	if m := reSpellingTail.FindStringSubmatch(s); len(m) == 2 {
		// 末尾出现至少 1 个独立字母（如 "我说的是 v" 或 "拼一下 u n"），判定处于拼写进行态。
		tail := strings.TrimSpace(m[1])
		if tail != "" {
			return true
		}
	}
	return false
}

// looksLikeIncompleteUtterance 报告当前流式草稿是否像未说完的半句、拼写中途或准备自纠的停顿。
func looksLikeIncompleteUtterance(text string) bool {
	s := strings.TrimSpace(text)
	if s == "" {
		return true
	}
	if looksLikeLetterSpelling(s) {
		return true
	}
	for _, suf := range sttIncompleteSuffixes {
		if strings.HasSuffix(s, suf) {
			return true
		}
	}
	return false
}

// hasTerminalPunctuation 报告文本是否以完整句末标点收尾（不包含小数点或拼写连字符）。
func hasTerminalPunctuation(text string) bool {
	s := strings.TrimSpace(text)
	if s == "" {
		return false
	}
	r, _ := utf8.DecodeLastRuneInString(s)
	switch r {
	case '。', '！', '？', '!', '?':
		return true
	default:
		return false
	}
}

// computeAdaptiveSilenceLimit 根据累计开口时长与当前流式草稿动态计算静音自动定稿时长：
// 拼写单词、刚开口短音或未完句停顿给予更宽容的思考窗口，完整长句则自然利落收尾。
func computeAdaptiveSilenceLimit(spokenDur time.Duration, lastPartial string, baseLimit time.Duration) time.Duration {
	if baseLimit <= 0 {
		baseLimit = sttAutoFinalizeSilence
	}
	// 单测注入极短阈值（< 500ms）时原样遵守，不拉长单测耗时。
	if baseLimit < 500*time.Millisecond {
		return baseLimit
	}
	partial := strings.TrimSpace(lastPartial)
	runeCount := utf8.RuneCountInString(partial)
	if spokenDur < 1200*time.Millisecond || partial == "" || runeCount <= 6 || looksLikeIncompleteUtterance(partial) {
		ext := baseLimit * 3 / 2
		if ext < sttSpellingSilenceMax {
			ext = sttSpellingSilenceMax
		}
		return ext
	}
	if spokenDur >= 1800*time.Millisecond && runeCount >= 8 && hasTerminalPunctuation(partial) {
		if baseLimit > sttCompleteSentenceSil {
			return sttCompleteSentenceSil
		}
	}
	return baseLimit
}

// extractSessionVoiceHints 在极短超时预算内从当前会话末尾消息与近期语音定稿中提取术语热词与轻量上下文，
// 供服务端 STT 与精修模型提升技术名词、人名及英语单词的同音纠错准确度。
func extractSessionVoiceHints(ctx context.Context, host *pluginsdk.Host, sessionID string, recentTerms []string) sttVoiceHints {
	hints := sttVoiceHints{}
	seen := make(map[string]struct{}, sttMaxHotwords)
	addWord := func(w string) {
		w = strings.TrimSpace(w)
		if w == "" || len(hints.Hotwords) >= sttMaxHotwords {
			return
		}
		low := strings.ToLower(w)
		if _, dup := seen[low]; dup {
			return
		}
		if _, stop := sttHotwordStopList[low]; stop {
			return
		}
		seen[low] = struct{}{}
		hints.Hotwords = append(hints.Hotwords, w)
	}

	// 优先保留用户近期已定稿过的专有名词与纠错词，形成同会话连续纠错记忆。
	for i := len(recentTerms) - 1; i >= 0; i-- {
		addWord(recentTerms[i])
	}

	if host == nil {
		return hints
	}
	fetchCtx, cancel := context.WithTimeout(ctx, sttHintsFetchBudget)
	defer cancel()

	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		if active, err := host.Sessions().Active(fetchCtx); err == nil {
			sid = strings.TrimSpace(active.SessionID)
		}
	}
	if sid == "" {
		return hints
	}

	page, err := host.Sessions().Messages(fetchCtx, pluginsdk.SessionMessagesRequest{
		SessionID: sid,
		Start:     pluginapi.SessionMessagesStartTail,
		Limit:     6,
		View:      pluginapi.SessionMessagesViewFull,
	})
	if err != nil {
		return hints
	}
	msgs := decodeSessionMessages(page.Messages)
	if len(msgs) == 0 {
		return hints
	}

	var ctxParts []string
	for i := len(msgs) - 1; i >= 0; i-- {
		raw := strings.TrimSpace(msgs[i].joinedText())
		if raw == "" {
			continue
		}
		// 去除隐藏口播标签、围栏代码块与 URL，避免噪声污染热词与上下文。
		clean := stripNoiseForVoiceHints(raw)
		for _, w := range extractHotwordsFromText(clean, sttMaxHotwords-len(hints.Hotwords)) {
			addWord(w)
		}
		if len(ctxParts) < 3 {
			snippet := compactSnippet(clean, 96)
			if snippet != "" {
				ctxParts = append(ctxParts, snippet)
			}
		}
	}
	// 反转回时间正序拼接，便于精修模型顺畅理解对话脉络。
	for i, j := 0, len(ctxParts)-1; i < j; i, j = i+1, j-1 {
		ctxParts[i], ctxParts[j] = ctxParts[j], ctxParts[i]
	}
	hints.Context = compactSnippet(strings.Join(ctxParts, " | "), sttMaxContextRunes)
	return hints
}

func stripNoiseForVoiceHints(raw string) string {
	s := reSpeakTag.ReplaceAllString(raw, " ")
	s = reHTMLComment.ReplaceAllString(s, " ")
	s = reBareURL.ReplaceAllString(s, " ")
	s = reFollowupLine.ReplaceAllString(s, " ")
	// 仅剔除围栏代码块正文，保留行内反引号术语（如 `Vue`、`undermine`）。
	var lines []string
	inFence := false
	for _, ln := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		tr := strings.TrimSpace(ln)
		if strings.HasPrefix(tr, "```") || strings.HasPrefix(tr, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		lines = append(lines, ln)
	}
	return strings.Join(lines, "\n")
}

// extractHotwordsFromText 从对话文本中提取英文技术名词、单词与反引号术语。
func extractHotwordsFromText(text string, limit int) []string {
	if limit <= 0 || strings.TrimSpace(text) == "" {
		return nil
	}
	seen := make(map[string]struct{}, limit)
	var out []string
	push := func(tok string) {
		tok = strings.Trim(strings.TrimSpace(tok), ".,;:!?()[]{}\"'`")
		if len(tok) < 2 || len(tok) > 32 || len(out) >= limit {
			return
		}
		// 跳过纯数字与带路径斜杠的串。
		if strings.ContainsAny(tok, `/\`) {
			return
		}
		hasAlpha := false
		for _, r := range tok {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
				hasAlpha = true
				break
			}
		}
		if !hasAlpha {
			return
		}
		low := strings.ToLower(tok)
		if _, stop := sttHotwordStopList[low]; stop {
			return
		}
		if _, dup := seen[low]; dup {
			return
		}
		seen[low] = struct{}{}
		out = append(out, tok)
	}

	// 1. 优先提取反引号包裹的术语（高频对应技术名、库名、代码符号或英文单词）。
	for _, m := range reBacktickPhrase.FindAllStringSubmatch(text, -1) {
		if len(m) == 2 {
			for _, tok := range reHotwordToken.FindAllString(m[1], -1) {
				push(tok)
			}
		}
	}
	// 2. 提取正文中的英文词与混合技术标识。
	for _, tok := range reHotwordToken.FindAllString(text, -1) {
		push(tok)
	}
	// 3. 提取 Markdown 加粗或书名号/引号标出的中文专名（如「尤雨溪」、**并发模型**），协助同音人名与术语纠错。
	for _, m := range reMarkedCJKTerm.FindAllStringSubmatch(text, -1) {
		if len(m) != 2 || len(out) >= limit {
			continue
		}
		term := strings.TrimSpace(m[1])
		rc := utf8.RuneCountInString(term)
		if rc < 2 || rc > 8 || !containsCJKRune(term) {
			continue
		}
		low := strings.ToLower(term)
		if _, dup := seen[low]; dup {
			continue
		}
		seen[low] = struct{}{}
		out = append(out, term)
	}
	return out
}

func containsCJKRune(s string) bool {
	for _, r := range s {
		if isCJKRune(r) {
			return true
		}
	}
	return false
}

func compactSnippet(text string, maxRunes int) string {
	text = cleanInlineMarkdown(text)
	var b strings.Builder
	prevSpace := false
	for _, r := range strings.TrimSpace(text) {
		if unicode.IsSpace(r) {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		prevSpace = false
		b.WriteRune(r)
	}
	s := strings.TrimSpace(b.String())
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return strings.TrimSpace(string(runes[:maxRunes]))
}
