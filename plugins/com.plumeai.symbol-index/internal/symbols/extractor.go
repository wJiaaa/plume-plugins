// extractor.go 实现二进制检测、注释过滤、Vue/Svelte `<script>` 块提取及单文件多语言符号抽取。
package symbols

import (
	"bytes"
	"regexp"
	"strings"
)

const (
	binaryProbeBytes = 8192
	maxSignatureLen  = 160
)

var (
	scriptOpenRe  = regexp.MustCompile(`(?i)<script\b[^>]*>`)
	scriptCloseRe = regexp.MustCompile(`(?i)</script\s*>`)
)

var reservedNames = map[string]bool{
	"if": true, "else": true, "for": true, "while": true, "switch": true,
	"case": true, "return": true, "catch": true, "throw": true, "new": true,
	"delete": true, "sizeof": true, "typeof": true, "await": true, "yield": true,
	"do": true, "try": true, "finally": true, "with": true, "match": true,
	"select": true, "defer": true, "go": true, "import": true, "from": true,
}

// IsBinaryContent 检查前 8KB 是否包含 NUL 字节或高比例非法控制字节，判定是否为二进制文件。
func IsBinaryContent(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	sample := data
	if len(sample) > binaryProbeBytes {
		sample = sample[:binaryProbeBytes]
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		return true
	}
	ctrl := 0
	for _, b := range sample {
		if b < 0x09 || (b > 0x0D && b < 0x20) {
			ctrl++
		}
	}
	return ctrl*100 > len(sample)*30
}

// ExtractFileSymbols 从单个源码文件字节流中提取全部符号，最多返回 remaining 条。
func ExtractFileSymbols(relFile string, data []byte, remaining int) ([]Symbol, bool) {
	if remaining <= 0 {
		return nil, true
	}
	spec := specForFile(relFile)
	if spec == nil {
		return nil, false
	}
	if IsBinaryContent(data) {
		return nil, false
	}

	text := strings.ReplaceAll(strings.TrimPrefix(string(data), "\uFEFF"), "\r\n", "\n")
	lines := strings.Split(text, "\n")

	var out []Symbol
	inBlockComment := false
	inScript := !spec.scriptEmbedded
	pyClassName := ""
	pyClassIndent := -1

	for idx, rawLine := range lines {
		lineNo := idx + 1
		if spec.scriptEmbedded {
			if !inScript {
				if scriptOpenRe.MatchString(rawLine) {
					inScript = true
				}
				continue
			}
			if scriptCloseRe.MatchString(rawLine) {
				inScript = false
				inBlockComment = false
				continue
			}
		}

		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" {
			continue
		}

		if spec.hasBlockComment {
			if inBlockComment {
				if endIdx := strings.Index(trimmed, "*/"); endIdx >= 0 {
					inBlockComment = false
					trimmed = strings.TrimSpace(trimmed[endIdx+2:])
					if trimmed == "" {
						continue
					}
				} else {
					continue
				}
			}
			if strings.HasPrefix(trimmed, "/*") {
				endIdx := strings.Index(trimmed[2:], "*/")
				if endIdx < 0 {
					inBlockComment = true
					continue
				}
				trimmed = strings.TrimSpace(trimmed[2+endIdx+2:])
				if trimmed == "" {
					continue
				}
			}
		}

		if isLineComment(trimmed, spec.lineComments) {
			continue
		}

		if spec.pythonIndent {
			indent := countIndentWidth(rawLine)
			if pyClassIndent >= 0 && indent <= pyClassIndent {
				pyClassName = ""
				pyClassIndent = -1
			}
		}

		sym, ok := matchLineSymbol(spec, relFile, rawLine, lineNo, &pyClassName, &pyClassIndent)
		if !ok {
			continue
		}
		out = append(out, sym)
		if len(out) >= remaining {
			return out, true
		}
	}
	return out, false
}

func matchLineSymbol(
	spec *languageSpec,
	relFile, rawLine string,
	lineNo int,
	pyClassName *string,
	pyClassIndent *int,
) (Symbol, bool) {
	for _, rule := range spec.rules {
		m := rule.re.FindStringSubmatch(rawLine)
		if m == nil || rule.nameGroup >= len(m) {
			continue
		}
		name := strings.TrimSpace(m[rule.nameGroup])
		if name == "" || reservedNames[strings.ToLower(name)] {
			continue
		}
		kind := rule.kind
		container := ""
		if rule.containerGroup > 0 && rule.containerGroup < len(m) {
			container = strings.TrimSpace(m[rule.containerGroup])
		}
		if spec.pythonIndent {
			indent := countIndentWidth(rawLine)
			if kind == KindClass {
				*pyClassName = name
				*pyClassIndent = indent
			} else if kind == KindFunc && *pyClassName != "" && indent > *pyClassIndent {
				kind = KindMethod
				container = *pyClassName
			}
		}
		return Symbol{
			Name:      name,
			Kind:      kind,
			Language:  spec.id,
			File:      relFile,
			Line:      lineNo,
			Container: container,
			Signature: compactSignature(rawLine),
		}, true
	}
	return Symbol{}, false
}

func isLineComment(trimmed string, prefixes []string) bool {
	for _, pref := range prefixes {
		if strings.HasPrefix(trimmed, pref) {
			return true
		}
	}
	return false
}

func countIndentWidth(line string) int {
	n := 0
	for _, ch := range line {
		if ch == ' ' {
			n++
		} else if ch == '\t' {
			n += 4
		} else {
			break
		}
	}
	return n
}

func compactSignature(line string) string {
	fields := strings.Fields(strings.TrimSpace(line))
	if len(fields) == 0 {
		return ""
	}
	s := strings.Join(fields, " ")
	runes := []rune(s)
	if len(runes) > maxSignatureLen {
		return string(runes[:maxSignatureLen-1]) + "…"
	}
	return s
}

func estimateSymbolBytes(s Symbol) int64 {
	return int64(len(s.Name)+len(s.Kind)+len(s.Language)+len(s.File)+len(s.Container)+len(s.Signature)) + 48
}
