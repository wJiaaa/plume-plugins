// briefing_budget.go 实现面向外部引擎交接摘要（Briefing）的字节 + Token 双预算裁剪：
// 严格从头部丢弃最旧轮次并完整保留最新轮次及包裹标签，防止超限时截断近期对话。
package enginekit

import (
	"strings"
	"unicode/utf8"
)

const (
	briefingOpenTag       = "<conversation_handoff_briefing>"
	briefingCloseTag      = "</conversation_handoff_briefing>"
	briefingOmitMarker    = "[...older turns omitted to fit budget...]"
	plainBriefingOmitNote = "[...older context omitted...]\n"
)

// EstimateTextTokens 对混排文本给出保守 Token 估算：
// 每个非 ASCII 字符（如中文）按 1 token 计，连续 ASCII 按每 4 字节 1 token 计，避免 CJK 严重低估。
func EstimateTextTokens(s string) int {
	if s == "" {
		return 0
	}
	asciiBytes := 0
	nonASCIIRunes := 0
	for _, r := range s {
		if r < utf8.RuneSelf {
			asciiBytes++
		} else {
			nonASCIIRunes++
		}
	}
	tokens := nonASCIIRunes + (asciiBytes+3)/4
	if tokens <= 0 {
		return 1
	}
	return tokens
}

// BoundBriefing 按 maxBytes 与 maxTokens 双预算裁剪交接摘要，始终优先保留尾部最新对话：
//   - 若为宿主生成的 `<conversation_handoff_briefing>` 结构，按轮次行从头部丢弃最旧条目并保留合法闭合标签；
//   - 若为普通纯文本，按 UTF-8 字符边界保留尾部最新内容。
func BoundBriefing(briefing string, maxBytes, maxTokens int) (string, bool) {
	clean := strings.TrimSpace(SanitizeUTF8(briefing))
	if clean == "" {
		return "", false
	}
	withinBytes := maxBytes <= 0 || len(clean) <= maxBytes
	withinTokens := maxTokens <= 0 || EstimateTextTokens(clean) <= maxTokens
	if withinBytes && withinTokens {
		return clean, false
	}
	if structured, ok := boundStructuredBriefing(clean, maxBytes, maxTokens); ok {
		return structured, true
	}
	return boundTailText(clean, maxBytes, maxTokens), true
}

func boundStructuredBriefing(clean string, maxBytes, maxTokens int) (string, bool) {
	if !strings.HasPrefix(clean, briefingOpenTag) || !strings.HasSuffix(clean, briefingCloseTag) {
		return "", false
	}
	inner := strings.TrimPrefix(clean, briefingOpenTag)
	inner = strings.TrimSuffix(inner, briefingCloseTag)
	inner = strings.Trim(inner, "\r\n")
	if inner == "" {
		return "", false
	}

	rawLines := strings.Split(strings.ReplaceAll(inner, "\r\n", "\n"), "\n")
	headerLines := []string{briefingOpenTag}
	entryStart := 0
	if len(rawLines) > 0 && !isBriefingTurnLine(rawLines[0]) {
		headerLines = append(headerLines, rawLines[0])
		entryStart = 1
	}
	entries := groupBriefingEntries(rawLines[entryStart:])
	if len(entries) == 0 {
		return "", false
	}

	header := strings.Join(headerLines, "\n") + "\n" + briefingOmitMarker + "\n"
	footer := "\n" + briefingCloseTag
	overheadBytes := len(header) + len(footer)
	overheadTokens := EstimateTextTokens(header) + EstimateTextTokens(footer)

	bodyMaxBytes := 0
	if maxBytes > 0 {
		bodyMaxBytes = maxBytes - overheadBytes
		if bodyMaxBytes <= 0 {
			return boundTailText(entries[len(entries)-1], maxBytes, maxTokens), true
		}
	}
	bodyMaxTokens := 0
	if maxTokens > 0 {
		bodyMaxTokens = maxTokens - overheadTokens
		if bodyMaxTokens <= 0 {
			return boundTailText(entries[len(entries)-1], maxBytes, maxTokens), true
		}
	}

	selected := make([]string, 0, len(entries))
	usedBytes := 0
	usedTokens := 0
	for i := len(entries) - 1; i >= 0; i-- {
		entry := entries[i]
		sepBytes := 0
		if len(selected) > 0 {
			sepBytes = 1
		}
		entryTokens := EstimateTextTokens(entry)
		fitsBytes := bodyMaxBytes <= 0 || usedBytes+sepBytes+len(entry) <= bodyMaxBytes
		fitsTokens := bodyMaxTokens <= 0 || usedTokens+entryTokens <= bodyMaxTokens
		if fitsBytes && fitsTokens {
			selected = append(selected, entry)
			usedBytes += sepBytes + len(entry)
			usedTokens += entryTokens
			continue
		}
		if len(selected) == 0 {
			clipped := clipTailUTF8(entry, bodyMaxBytes, bodyMaxTokens)
			if clipped != "" {
				selected = append(selected, clipped)
			}
		}
		break
	}
	if len(selected) == 0 {
		return "", true
	}
	for i, j := 0, len(selected)-1; i < j; i, j = i+1, j-1 {
		selected[i], selected[j] = selected[j], selected[i]
	}
	return header + strings.Join(selected, "\n") + footer, true
}

func isBriefingTurnLine(line string) bool {
	return strings.HasPrefix(line, "[User] ") || strings.HasPrefix(line, "[Assistant] ")
}

func groupBriefingEntries(lines []string) []string {
	var out []string
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if isBriefingTurnLine(line) || len(out) == 0 {
			out = append(out, line)
		} else {
			out[len(out)-1] += "\n" + line
		}
	}
	return out
}

func boundTailText(text string, maxBytes, maxTokens int) string {
	bodyMaxBytes := 0
	if maxBytes > 0 {
		bodyMaxBytes = maxBytes - len(plainBriefingOmitNote)
		if bodyMaxBytes <= 0 {
			return clipTailUTF8(text, maxBytes, maxTokens)
		}
	}
	bodyMaxTokens := 0
	if maxTokens > 0 {
		bodyMaxTokens = maxTokens - EstimateTextTokens(plainBriefingOmitNote)
		if bodyMaxTokens <= 0 {
			return clipTailUTF8(text, maxBytes, maxTokens)
		}
	}
	tail := clipTailUTF8(text, bodyMaxBytes, bodyMaxTokens)
	if tail == "" {
		return ""
	}
	return plainBriefingOmitNote + tail
}

func clipTailUTF8(text string, maxBytes, maxTokens int) string {
	s := SanitizeUTF8(text)
	if maxBytes > 0 && len(s) > maxBytes {
		start := len(s) - maxBytes
		for start < len(s) && !utf8.RuneStart(s[start]) {
			start++
		}
		s = s[start:]
	}
	if maxTokens > 0 && EstimateTextTokens(s) > maxTokens {
		runes := []rune(s)
		// 按字符逆向累加估算 Token，确保截断结果严格不超过 maxTokens。
		asciiBytes := 0
		nonASCII := 0
		cut := len(runes)
		for i := len(runes) - 1; i >= 0; i-- {
			if runes[i] < utf8.RuneSelf {
				asciiBytes++
			} else {
				nonASCII++
			}
			if nonASCII+(asciiBytes+3)/4 > maxTokens {
				break
			}
			cut = i
		}
		s = string(runes[cut:])
	}
	return strings.TrimLeft(s, "\n")
}
