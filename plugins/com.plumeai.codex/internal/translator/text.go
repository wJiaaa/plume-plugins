// Package translator 实现 codex app-server 通知流到 Plume EngineTurnEvent 的状态机翻译器。
//
// text.go 提供有效 UTF-8 清洗、ANSI 控制序列剥离、UTF-8 字节安全裁剪分片与 shell 包装剥壳。
package translator

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	reAnsiEscape  = regexp.MustCompile(`\x1b(?:\][^\x07\x1b]*(?:\x07|\x1b\\)|\[[0-?]*[ -/]*[@-~]|\([0-9A-Za-z]|[@-Z\\-_])`)
	reShellBinary = regexp.MustCompile(`(?i)^(?:/(?:usr/)?(?:local/)?bin/)?(?:zsh|bash|sh|fish|dash|ksh|ash|pwsh|powershell(?:\.exe)?|cmd(?:\.exe)?)$`)
	reShellFlag   = regexp.MustCompile(`(?i)^-(?:[a-z]*c[a-z]*|command)$`)
	reCmdFlag     = regexp.MustCompile(`(?i)^/c$`)
	reCmdBinary   = regexp.MustCompile(`(?i)^cmd(?:\.exe)?$`)
	reShellPrefix = regexp.MustCompile(`(?is)^(?:(?:/usr/bin/env\s+)?(?:/(?:usr/)?(?:local/)?bin/)?(?:zsh|bash|sh|fish|dash|ksh|ash)\s+-[a-z]*c[a-z]*|(?:pwsh|powershell(?:\.exe)?)\s+-command|cmd(?:\.exe)?\s+/c)\s+(.+)$`)
)

// SanitizeUTF8 将非法 UTF-8 字节序列替换为 U+FFFD，保留所有合法多字节字符与 emoji。
func SanitizeUTF8(text string) string {
	if text == "" || utf8.ValidString(text) {
		return text
	}
	return strings.ToValidUTF8(text, "\uFFFD")
}

// StripAnsi 剥离终端输出中的常见 ANSI CSI / OSC 控制序列。
func StripAnsi(text string) string {
	if text == "" || !strings.ContainsRune(text, '\x1b') {
		return text
	}
	return reAnsiEscape.ReplaceAllString(text, "")
}

// TruncateUTF8Bytes 按 Unicode 码点与 UTF-8 字节边界安全裁剪字符串，绝不截断多字节字符。
func TruncateUTF8Bytes(text string, maxBytes int, suffix string) string {
	if text == "" || maxBytes <= 0 {
		return ""
	}
	if len(text) <= maxBytes {
		return text
	}
	if len(suffix) >= maxBytes {
		src := suffix
		if src == "" {
			src = text
		}
		cut := 0
		for i, r := range src {
			size := utf8.RuneLen(r)
			if size < 0 {
				size = 1
			}
			if i+size > maxBytes {
				break
			}
			cut = i + size
		}
		return src[:cut]
	}
	budget := maxBytes - len(suffix)
	cut := 0
	for i, r := range text {
		size := utf8.RuneLen(r)
		if size < 0 {
			size = 1
		}
		if i+size > budget {
			break
		}
		cut = i + size
	}
	return text[:cut] + suffix
}

// SplitUTF8Chunks 按最大 UTF-8 字节数与完整码点边界拆分长字符串。
func SplitUTF8Chunks(text string, maxBytes int) []string {
	if text == "" {
		return nil
	}
	if maxBytes <= 0 || len(text) <= maxBytes {
		return []string{text}
	}
	var chunks []string
	start := 0
	chunkBytes := 0
	for i, r := range text {
		size := utf8.RuneLen(r)
		if size < 0 {
			size = 1
		}
		if chunkBytes+size > maxBytes && i > start {
			chunks = append(chunks, text[start:i])
			start = i
			chunkBytes = 0
		}
		chunkBytes += size
	}
	if start < len(text) {
		chunks = append(chunks, text[start:])
	}
	return chunks
}

// UnwrapShellCommand 剥离 Codex 常见的 `/bin/zsh -lc "..."`、`bash -c '...'` 等 shell 包装外壳。
func UnwrapShellCommand(raw any) (string, bool) {
	switch v := raw.(type) {
	case []any:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				parts = append(parts, s)
			}
		}
		if len(parts) == 0 {
			return "", false
		}
		offset := 0
		if len(parts) >= 4 && (parts[0] == "/usr/bin/env" || parts[0] == "env") {
			offset = 1
		}
		if len(parts)-offset == 3 {
			bin := parts[offset]
			flag := parts[offset+1]
			body := parts[offset+2]
			if reShellBinary.MatchString(bin) && (reShellFlag.MatchString(flag) || (reCmdBinary.MatchString(bin) && reCmdFlag.MatchString(flag))) {
				return body, true
			}
		}
		return strings.Join(parts, " "), true
	case []string:
		if len(v) == 0 {
			return "", false
		}
		offset := 0
		if len(v) >= 4 && (v[0] == "/usr/bin/env" || v[0] == "env") {
			offset = 1
		}
		if len(v)-offset == 3 {
			bin, flag, body := v[offset], v[offset+1], v[offset+2]
			if reShellBinary.MatchString(bin) && (reShellFlag.MatchString(flag) || (reCmdBinary.MatchString(bin) && reCmdFlag.MatchString(flag))) {
				return body, true
			}
		}
		return strings.Join(v, " "), true
	case string:
		trimmed := strings.TrimSpace(v)
		m := reShellPrefix.FindStringSubmatch(trimmed)
		if len(m) < 2 {
			return v, true
		}
		if unquoted, ok := unquoteSingleShellWord(m[1]); ok {
			return unquoted, true
		}
		return v, true
	default:
		return "", false
	}
}

func unquoteSingleShellWord(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	var out strings.Builder
	i := 0
	sawQuote := false
	for i < len(s) {
		ch := s[i]
		if ch == '\'' {
			sawQuote = true
			i++
			start := i
			for i < len(s) && s[i] != '\'' {
				i++
			}
			if i >= len(s) {
				return "", false
			}
			out.WriteString(s[start:i])
			i++
			continue
		}
		if ch == '"' {
			sawQuote = true
			i++
			for i < len(s) && s[i] != '"' {
				if s[i] == '\\' && i+1 < len(s) {
					next := s[i+1]
					if next == '"' || next == '\\' || next == '$' || next == '`' || next == '\n' {
						out.WriteByte(next)
						i += 2
						continue
					}
				}
				out.WriteByte(s[i])
				i++
			}
			if i >= len(s) {
				return "", false
			}
			i++
			continue
		}
		if ch == '\\' && i+1 < len(s) {
			out.WriteByte(s[i+1])
			i += 2
			continue
		}
		if unicode.IsSpace(rune(ch)) {
			return "", false
		}
		out.WriteByte(ch)
		i++
	}
	if sawQuote {
		return out.String(), true
	}
	return s, true
}
