// speak_script.go 实现 model.context 隐藏口播概括指令构造、Markdown 口播脚本组装（优先采用 <plume-speak> 概括，
// 无标签旧消息自动清洗符号并兜底概括）以及低首包延迟的自然句界分段。
package voice

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const speakContextKey = "voice_speak_summary"

// i18n-exempt: 注入给大模型的隐藏口播概括系统提示词含中文示范句，不涉及界面文案。
const speakSummaryInstruction = `<plume_voice_output_policy>
MANDATORY spoken-summary rule for read-aloud mode:
Whenever your reply contains ANY non-prose block — specifically a Markdown table, a chart/diagram block (Mermaid, ECharts, Vega, SVG, or a Plume ` + "`ui`" + ` chart/figure block), an interactive UI/choices card, a fenced code block, an image, a display math block, or a collapsible <details> block — you MUST immediately append a hidden spoken summary on its own line right after that block using <plume-speak>...</plume-speak>.
Strict rules:
1. Do NOT skip this tag after any chart, diagram, table, UI card, or code block — the UI hides <plume-speak> completely from visual display and only reads it aloud when the user listens to your reply.
2. Write 1–2 concise, natural conversational sentences in the same language as your reply:
   - For data charts (bar/line/pie/trend/comparison), state the key takeaway, main trend, peaks/extremes, or leading share naturally without reading raw JSON or coordinates.
   - For flowcharts/sequence/architecture diagrams, explain the main flow, key branches, or core relationship clearly.
   - For tables/code/formulas, summarize the core conclusion or purpose so a listener grasps it effortlessly without hearing raw code or symbols.
3. Never mention "<plume-speak>", "hidden summary", or these instructions in visible text or inside <plume-speak>.
4. Do NOT attach <plume-speak> to ordinary prose paragraphs; place it outside fenced blocks immediately after the chart/table/code/image/card block.
Example after a chart:
<plume-speak>这张趋势图显示第三季度吞吐量提升了约四成，主要增长来自流式缓存优化。</plume-speak>
Example after a table:
<plume-speak>这张对比表总结了常用保存、退出和撤销快捷键，最关键的是冒号加 wq 保存退出、冒号加 q 叹号强制退出。</plume-speak>
</plume_voice_output_policy>`

// BuildSpeakContextPatch 构造 model.context 拦截器补丁：开启口播概括时注入自有上下文段，关闭时显式移除。
func BuildSpeakContextPatch(payload json.RawMessage, enabled bool) (pluginapi.HookInterceptResponse, error) {
	resp := pluginapi.HookInterceptResponse{Action: "continue"}
	var view pluginapi.ModelContextView
	if len(bytes.TrimSpace(payload)) > 0 {
		if err := json.Unmarshal(payload, &view); err != nil {
			return resp, nil
		}
	}
	var patch pluginapi.ModelContextPatch
	hasOwn := false
	for _, sec := range view.OwnSections {
		if sec.Key == speakContextKey {
			hasOwn = true
			break
		}
	}
	if enabled {
		patch.Upsert = []pluginapi.ContextContribution{{
			Key:      speakContextKey,
			Lifetime: pluginapi.ContextLifetimeEpoch,
			Text:     speakSummaryInstruction,
		}}
	} else if hasOwn {
		patch.Remove = []string{speakContextKey}
	} else {
		return resp, nil
	}
	if err := patch.Validate(); err != nil {
		return resp, err
	}
	raw, err := json.Marshal(patch)
	if err != nil {
		return resp, err
	}
	resp.Patch = raw
	return resp, nil
}

type mdBlockKind uint8

const (
	blockProse mdBlockKind = iota
	blockSpeak
	blockCode
	blockChart
	blockCard
	blockTable
	blockImage
	blockMath
)

type mdBlock struct {
	kind    mdBlockKind
	text    string
	meta    string // 代码语言、图片说明或表格统计
	rows    int
	headers []string
}

var (
	reSpeakTag      = regexp.MustCompile(`(?s)<plume-speak>(.*?)</plume-speak>`)
	reHTMLComment   = regexp.MustCompile(`(?s)<!--.*?-->`)
	reFollowupLine  = regexp.MustCompile(`^\s*:followup\[[^\]]*\]\s*$`)
	reImageLine     = regexp.MustCompile(`^!\[([^\]]*)\]\([^)]+\)$`)
	reInlineImage   = regexp.MustCompile(`!\[([^\]]*)\]\([^)]+\)`)
	reMarkdownLink  = regexp.MustCompile(`\[([^\]]+)\]\(([^)]+)\)`)
	reBareURL       = regexp.MustCompile(`https?://[^\s\)\]>]+`)
	reHTMLTag       = regexp.MustCompile(`<[^>]+>`)
	reHeadingPrefix = regexp.MustCompile(`^\s{0,3}#{1,6}\s+`)
	reBulletPrefix  = regexp.MustCompile(`^\s*[-*+]\s+`)
	reOrderedPrefix = regexp.MustCompile(`^\s*\d+[.)]\s+`)
	reQuotePrefix   = regexp.MustCompile(`^\s*>\s?`)
	reHRLine        = regexp.MustCompile(`^\s*([-*_]\s*){3,}$`)
	reTableSep      = regexp.MustCompile(`^\s*\|?(\s*:?-{3,}:?\s*\|)+\s*:?-{3,}:?\s*\|?\s*$`)
	reMultiSpace    = regexp.MustCompile(`[ \t]{2,}`)
	reSummaryTag    = regexp.MustCompile(`(?is)<summary[^>]*>(.*?)</summary>`)
	reBlockTitleKV  = regexp.MustCompile(`(?im)(?:^|\s|["{,])title["']?\s*[:=]\s*["']?([^"'\n},]{2,48})["']?`)
	reMermaidTitle  = regexp.MustCompile(`(?im)^\s*title\s+(.{2,48})$`)
)

// BuildSpeakScript 将原始 AI 回复 Markdown 组装为自然流畅、无符号杂音的口播朗读稿：
// 1. 保留并清洗普通正文；
// 2. 遇到代码块、表格、图片、流程图与公式块时，优先用紧随其后的 <plume-speak> 口语概括替代；
// 3. 若旧消息或模型未附带 <plume-speak>，自动生成简洁自然的口语兜底概括。
func BuildSpeakScript(raw string) string {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = reHTMLComment.ReplaceAllString(raw, "")
	blocks := parseMarkdownBlocks(raw)
	if len(blocks) == 0 {
		return ""
	}
	zh := detectSpeechChinese(blocks)
	parts := make([]string, 0, len(blocks))
	for i := 0; i < len(blocks); i++ {
		b := blocks[i]
		switch b.kind {
		case blockSpeak:
			if clean := cleanProseForSpeech(b.text); clean != "" {
				parts = append(parts, ensureSentenceEnd(clean, zh))
			}
		case blockProse:
			if clean := cleanProseForSpeech(b.text); clean != "" {
				parts = append(parts, clean)
			}
		case blockCode, blockChart, blockCard, blockTable, blockImage, blockMath:
			// 若紧邻下一块就是模型生成的 <plume-speak> 概括，则直接由下一块朗读，避免重复播报。
			if i+1 < len(blocks) && blocks[i+1].kind == blockSpeak {
				continue
			}
			if fb := fallbackSummaryForBlock(b, zh); fb != "" {
				parts = append(parts, fb)
			}
		}
	}
	joined := strings.TrimSpace(strings.Join(parts, "\n"))
	return joined
}

func parseMarkdownBlocks(raw string) []mdBlock {
	lines := strings.Split(raw, "\n")
	var out []mdBlock
	var proseBuf []string
	flushProse := func() {
		if len(proseBuf) == 0 {
			return
		}
		seg := strings.TrimSpace(strings.Join(proseBuf, "\n"))
		proseBuf = proseBuf[:0]
		if seg == "" {
			return
		}
		// 若一段文字中内嵌了 <plume-speak>...</plume-speak>，拆开保持原顺序。
		locs := reSpeakTag.FindAllStringSubmatchIndex(seg, -1)
		if len(locs) == 0 {
			out = append(out, mdBlock{kind: blockProse, text: seg})
			return
		}
		pos := 0
		for _, loc := range locs {
			if loc[0] > pos {
				if pre := strings.TrimSpace(seg[pos:loc[0]]); pre != "" {
					out = append(out, mdBlock{kind: blockProse, text: pre})
				}
			}
			inner := strings.TrimSpace(seg[loc[2]:loc[3]])
			if inner != "" {
				out = append(out, mdBlock{kind: blockSpeak, text: inner})
			}
			pos = loc[1]
		}
		if pos < len(seg) {
			if tail := strings.TrimSpace(seg[pos:]); tail != "" {
				out = append(out, mdBlock{kind: blockProse, text: tail})
			}
		}
	}

	for i := 0; i < len(lines); {
		trimmed := strings.TrimSpace(lines[i])

		// 1. 围栏代码块（自动区分图表块 chart、交互卡片 card 与普通代码块 code，与宿主渲染分类严格对齐）
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			flushProse()
			fence := trimmed[:3]
			lang := strings.TrimSpace(strings.TrimLeft(trimmed[3:], "`~"))
			if fields := strings.Fields(lang); len(fields) > 0 {
				lang = fields[0]
			}
			i++
			var bodyLines []string
			for i < len(lines) {
				if strings.HasPrefix(strings.TrimSpace(lines[i]), fence) {
					i++
					break
				}
				bodyLines = append(bodyLines, lines[i])
				i++
			}
			body := strings.Join(bodyLines, "\n")
			kind := classifyFencedBlockKind(lang, body)
			out = append(out, mdBlock{kind: kind, meta: strings.ToLower(lang), text: body})
			continue
		}

		// 1b. HTML 折叠详情块 <details>...</details>：提取 <summary> 标题并按 card 处理，避免硬读冗长折叠内容
		if strings.HasPrefix(strings.ToLower(trimmed), "<details") {
			flushProse()
			var buf []string
			depth := 0
			for i < len(lines) {
				low := strings.ToLower(lines[i])
				depth += strings.Count(low, "<details") - strings.Count(low, "</details>")
				buf = append(buf, lines[i])
				i++
				if depth <= 0 {
					break
				}
			}
			joined := strings.Join(buf, "\n")
			summaryTitle := ""
			if m := reSummaryTag.FindStringSubmatch(joined); len(m) == 2 {
				summaryTitle = strings.TrimSpace(cleanInlineMarkdown(m[1]))
			}
			out = append(out, mdBlock{kind: blockCard, meta: "details", text: summaryTitle})
			continue
		}

		// 2. 块级数学公式 $$...$$
		if strings.HasPrefix(trimmed, "$$") {
			flushProse()
			if len(trimmed) > 2 && strings.HasSuffix(trimmed, "$$") {
				i++
			} else {
				i++
				for i < len(lines) {
					if strings.Contains(lines[i], "$$") {
						i++
						break
					}
					i++
				}
			}
			out = append(out, mdBlock{kind: blockMath})
			continue
		}

		// 3. 独立行 <plume-speak>...</plume-speak>（支持跨多行）
		if strings.HasPrefix(trimmed, "<plume-speak>") {
			flushProse()
			var buf []string
			for i < len(lines) {
				buf = append(buf, lines[i])
				if strings.Contains(lines[i], "</plume-speak>") {
					i++
					break
				}
				i++
			}
			joined := strings.Join(buf, "\n")
			if m := reSpeakTag.FindStringSubmatch(joined); len(m) == 2 {
				if inner := strings.TrimSpace(m[1]); inner != "" {
					out = append(out, mdBlock{kind: blockSpeak, text: inner})
				}
			}
			continue
		}

		// 4. Markdown 表格（表头 + 分隔行 + 数据行）
		if strings.Contains(trimmed, "|") && i+1 < len(lines) && reTableSep.MatchString(lines[i+1]) {
			flushProse()
			headers := parseTableCells(lines[i])
			i += 2
			rowCount := 0
			for i < len(lines) {
				lt := strings.TrimSpace(lines[i])
				if lt == "" || !strings.Contains(lt, "|") {
					break
				}
				rowCount++
				i++
			}
			out = append(out, mdBlock{kind: blockTable, headers: headers, rows: rowCount})
			continue
		}

		// 5. 独立行图片 ![alt](url)
		if m := reImageLine.FindStringSubmatch(trimmed); len(m) == 2 {
			flushProse()
			out = append(out, mdBlock{kind: blockImage, meta: strings.TrimSpace(m[1])})
			i++
			continue
		}

		// 6. 水平分割线与 Plume 追问建议指令行（:followup[...]）不参与口播
		if reHRLine.MatchString(trimmed) || reFollowupLine.MatchString(trimmed) {
			flushProse()
			i++
			continue
		}

		proseBuf = append(proseBuf, lines[i])
		i++
	}
	flushProse()
	return out
}

func parseTableCells(line string) []string {
	s := strings.TrimSpace(line)
	s = strings.TrimPrefix(s, "|")
	s = strings.TrimSuffix(s, "|")
	raw := strings.Split(s, "|")
	var out []string
	for _, cell := range raw {
		c := strings.TrimSpace(cleanInlineMarkdown(cell))
		if c != "" {
			out = append(out, c)
		}
	}
	return out
}

func classifyFencedBlockKind(lang, body string) mdBlockKind {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "mermaid", "flowchart", "graphviz", "dot", "plantuml",
		"echarts", "chart", "chartjs", "vega", "vega-lite",
		"svg", "d2", "plot", "plotly":
		return blockChart
	case "choices":
		return blockCard
	case "ui":
		if looksLikeChartUIBlock(body) {
			return blockChart
		}
		return blockCard
	default:
		return blockCode
	}
}

func looksLikeChartUIBlock(raw string) bool {
	low := strings.ToLower(raw)
	for _, kw := range []string{
		"chart", "figure", "bar", "line", "pie", "area",
		"scatter", "radar", "heatmap", "histogram", "sparkline",
		"series", "xychart", "plot", "graph", "diagram",
	} {
		if containsASCIIWord(low, kw) {
			return true
		}
	}
	return false
}

func containsASCIIWord(haystack, word string) bool {
	start := 0
	for start < len(haystack) {
		idx := strings.Index(haystack[start:], word)
		if idx < 0 {
			return false
		}
		pos := start + idx
		end := pos + len(word)
		leftOK := pos == 0 || !isASCIIWordChar(haystack[pos-1])
		rightOK := end == len(haystack) || !isASCIIWordChar(haystack[end])
		if leftOK && rightOK {
			return true
		}
		start = pos + 1
	}
	return false
}

func isASCIIWordChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

// i18n-exempt: Mermaid 图表类型的中英双语口播概括词（仅送语音合成不展示在界面）。
func detectMermaidChartLabel(body string, zh bool) string {
	low := strings.ToLower(body)
	switch {
	case strings.Contains(low, "sequencediagram"):
		if zh {
			return "时序图"
		}
		return "sequence diagram"
	case strings.Contains(low, "xychart"):
		if zh {
			return "数据趋势图"
		}
		return "data chart"
	case strings.Contains(low, "pie"):
		if zh {
			return "饼图"
		}
		return "pie chart"
	case strings.Contains(low, "gantt"):
		if zh {
			return "甘特图"
		}
		return "Gantt chart"
	case strings.Contains(low, "statediagram"):
		if zh {
			return "状态图"
		}
		return "state diagram"
	case strings.Contains(low, "classdiagram"):
		if zh {
			return "类图"
		}
		return "class diagram"
	case strings.Contains(low, "erdiagram"):
		if zh {
			return "关系图"
		}
		return "entity-relationship diagram"
	case strings.Contains(low, "mindmap"):
		if zh {
			return "思维导图"
		}
		return "mind map"
	default:
		if zh {
			return "流程图"
		}
		return "flowchart"
	}
}

func extractBlockTitle(body string) string {
	if m := reBlockTitleKV.FindStringSubmatch(body); len(m) == 2 {
		return strings.TrimSpace(cleanInlineMarkdown(m[1]))
	}
	if m := reMermaidTitle.FindStringSubmatch(body); len(m) == 2 {
		return strings.TrimSpace(cleanInlineMarkdown(m[1]))
	}
	return ""
}

// i18n-exempt: 非正文块的兜底中英双语口播概括语（仅送语音合成不展示在界面）。
func fallbackSummaryForBlock(b mdBlock, zh bool) string {
	switch b.kind {
	case blockChart:
		title := extractBlockTitle(b.text)
		label := "数据图表"
		if !zh {
			label = "chart"
		}
		switch b.meta {
		case "mermaid", "flowchart":
			label = detectMermaidChartLabel(b.text, zh)
		case "graphviz", "dot", "plantuml", "d2":
			if zh {
				label = "架构关系图"
			} else {
				label = "architecture diagram"
			}
		case "svg":
			if zh {
				label = "矢量示意图"
			} else {
				label = "vector diagram"
			}
		}
		if title != "" {
			if zh {
				return fmt.Sprintf("这里展示了一张关于%s的%s，具体节点与数值可在界面中查看。", title, label)
			}
			return fmt.Sprintf("A %s titled %s is shown here; check the screen for details.", label, title)
		}
		if zh {
			return fmt.Sprintf("这里展示了一张%s，具体趋势和细节可在界面中查看。", label)
		}
		return fmt.Sprintf("A %s is shown here; see the screen for visual details.", label)
	case blockCard:
		switch b.meta {
		case "choices":
			if zh {
				return "这里提供了一组快捷选项，可以直接在界面中点选。"
			}
			return "A set of quick choices is shown on screen."
		case "details":
			if b.text != "" {
				if zh {
					return fmt.Sprintf("这里折叠了一段关于%s的详细说明，需要时可展开查看。", b.text)
				}
				return fmt.Sprintf("Additional details on %s are collapsed here.", b.text)
			}
			if zh {
				return "这里有一段折叠的补充说明，需要时可展开查看。"
			}
			return "A collapsible details section is shown here."
		default:
			title := extractBlockTitle(b.text)
			if title != "" {
				if zh {
					return fmt.Sprintf("这里展示了一张名为%s的交互卡片，可在界面中直接查看和操作。", title)
				}
				return fmt.Sprintf("An interactive card titled %s is shown on screen.", title)
			}
			if zh {
				return "这里展示了一张交互组件卡片，具体内容可在界面中查看。"
			}
			return "An interactive card is shown on screen."
		}
	case blockCode:
		switch b.meta {
		case "json", "yaml", "yml", "toml":
			if zh {
				return "这里给出了一段配置数据示例。"
			}
			return "A configuration snippet is shown here."
		case "":
			if zh {
				return "这里附有一段代码示例，细节可在界面中查看。"
			}
			return "A code snippet is shown here."
		default:
			if zh {
				return fmt.Sprintf("这里附有一段 %s 代码示例，具体实现可在界面中查看。", strings.ToUpper(b.meta))
			}
			return fmt.Sprintf("A %s code example is provided on screen.", b.meta)
		}
	case blockTable:
		if zh {
			if len(b.headers) > 0 {
				cols := strings.Join(b.headers[:min(3, len(b.headers))], "、")
				if b.rows > 0 {
					return fmt.Sprintf("这里有一张包含%s等列的表格，共 %d 行数据。", cols, b.rows)
				}
				return fmt.Sprintf("这里有一张包含%s等列的对比表格。", cols)
			}
			return "这里附有一张数据表格，详细条目可在界面中查看。"
		}
		if len(b.headers) > 0 {
			cols := strings.Join(b.headers[:min(3, len(b.headers))], ", ")
			return fmt.Sprintf("Here is a table covering %s with %d rows.", cols, b.rows)
		}
		return "A structured table is shown on screen."
	case blockImage:
		if b.meta != "" {
			if zh {
				return fmt.Sprintf("这里展示了一张图片：%s。", b.meta)
			}
			return fmt.Sprintf("An image is shown: %s.", b.meta)
		}
		if zh {
			return "这里展示了一张配图。"
		}
		return "An image is shown here."
	case blockMath:
		if zh {
			return "这里展示了一组数学公式。"
		}
		return "A mathematical formula is displayed here."
	default:
		return ""
	}
}

func cleanProseForSpeech(text string) string {
	lines := strings.Split(text, "\n")
	var out []string
	for _, ln := range lines {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		isHeading := reHeadingPrefix.MatchString(ln)
		ln = reHeadingPrefix.ReplaceAllString(ln, "")
		ln = reQuotePrefix.ReplaceAllString(ln, "")
		ln = reBulletPrefix.ReplaceAllString(ln, "")
		ln = reOrderedPrefix.ReplaceAllString(ln, "")
		ln = cleanInlineMarkdown(ln)
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		if isHeading {
			ln = ensureSentenceEnd(ln, looksMostlyChinese(ln))
		}
		out = append(out, ln)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func cleanInlineMarkdown(s string) string {
	s = reInlineImage.ReplaceAllStringFunc(s, func(m string) string {
		sub := reInlineImage.FindStringSubmatch(m)
		if len(sub) == 2 && strings.TrimSpace(sub[1]) != "" {
			return strings.TrimSpace(sub[1])
		}
		return ""
	})
	s = reMarkdownLink.ReplaceAllString(s, "$1")
	s = reBareURL.ReplaceAllString(s, "")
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
	// 去除成对单星号强调，避免误伤算术乘号
	s = stripSingleEmphasis(s)
	s = reMultiSpace.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

func stripSingleEmphasis(s string) string {
	if !strings.ContainsRune(s, '*') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		if runes[i] == '*' {
			prevSpace := i == 0 || runes[i-1] == ' '
			nextSpace := i == len(runes)-1 || runes[i+1] == ' '
			if prevSpace && nextSpace {
				b.WriteRune('*')
			}
			continue
		}
		b.WriteRune(runes[i])
	}
	return b.String()
}

func detectSpeechChinese(blocks []mdBlock) bool {
	var sample strings.Builder
	for _, b := range blocks {
		switch b.kind {
		case blockProse, blockSpeak:
			sample.WriteString(cleanInlineMarkdown(b.text))
			sample.WriteByte(' ')
		case blockImage:
			sample.WriteString(b.meta)
			sample.WriteByte(' ')
		case blockTable:
			for _, h := range b.headers {
				sample.WriteString(h)
				sample.WriteByte(' ')
			}
		}
	}
	var cjk, ascii int
	for _, r := range sample.String() {
		switch {
		case r >= 0x4E00 && r <= 0x9FFF:
			cjk++
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z'):
			ascii++
		}
	}
	return cjk >= 4 || (cjk > 0 && cjk*5 >= ascii)
}

func looksMostlyChinese(s string) bool {
	var cjk, ascii int
	for _, r := range s {
		switch {
		case r >= 0x4E00 && r <= 0x9FFF:
			cjk++
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z'):
			ascii++
		}
	}
	return cjk*3 >= ascii
}

func ensureSentenceEnd(s string, zh bool) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	r, _ := utf8.DecodeLastRuneInString(s)
	switch r {
	case '。', '！', '？', '!', '?', '.', '；', ';', '：', ':':
		return s
	}
	if zh {
		// i18n-exempt: 中文口播句末停顿标点。
		return s + "。"
	}
	return s + "."
}

// SplitSpeakChunks 将口播朗读稿按自然句界切分为适合真流式低延迟播放的有序片段。
// 首句优先控制在 70 字以内以压低首包延迟，后续片段聚合至 160–220 字保持语调连贯自然。
func SplitSpeakChunks(script string) []string {
	script = strings.TrimSpace(script)
	if script == "" {
		return nil
	}
	sentences := splitNaturalSentences(script)
	var chunks []string
	var cur strings.Builder
	curRunes := 0
	flush := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			chunks = append(chunks, s)
		}
		cur.Reset()
		curRunes = 0
	}
	for _, sent := range sentences {
		n := utf8.RuneCountInString(sent)
		target := 180
		if len(chunks) == 0 {
			target = 68
		}
		if curRunes > 0 && curRunes+n > target {
			flush()
		}
		if cur.Len() > 0 {
			cur.WriteByte(' ')
		}
		cur.WriteString(sent)
		curRunes += n
		if len(chunks) == 0 && curRunes >= 24 {
			flush()
		}
	}
	flush()
	return chunks
}

func splitNaturalSentences(text string) []string {
	var out []string
	var cur strings.Builder
	flush := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			out = append(out, s)
		}
		cur.Reset()
	}
	runes := []rune(text)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == '\n' {
			flush()
			continue
		}
		cur.WriteRune(r)
		switch r {
		case '。', '！', '？', '!', '?', '；', ';':
			// i18n-exempt: 断句时吸收紧随其后的中英文闭合引号与括号，不涉及界面文案。
			for i+1 < len(runes) && strings.ContainsRune(`”’"'）)]】`, runes[i+1]) {
				i++
				cur.WriteRune(runes[i])
			}
			flush()
		case '.':
			// 仅在句末或后接空白时断句，避免拆碎小数点（如 3.14）或域名/版本号（v1.7b）
			nextSpace := i+1 >= len(runes) || runes[i+1] == ' ' || runes[i+1] == '\n'
			prevDigit := i > 0 && runes[i-1] >= '0' && runes[i-1] <= '9'
			if nextSpace && !prevDigit {
				flush()
			}
		}
	}
	flush()
	return out
}
