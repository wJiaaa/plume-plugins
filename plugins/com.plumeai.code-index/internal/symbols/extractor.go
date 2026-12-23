// extractor.go 实现二进制检测、注释过滤、Vue/Svelte `<script>` 块提取、零整文件驻留的逐行符号抽取与命中行签名按需裁剪。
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
	utf8BOM           = []byte{0xEF, 0xBB, 0xBF}
	blockCommentStart = []byte("/*")
	blockCommentEnd   = []byte("*/")
	scriptOpenRe      = regexp.MustCompile(`(?i)<script\b[^>]*>`)
	scriptCloseRe     = regexp.MustCompile(`(?i)</script\s*>`)
)

var reservedNames = map[string]bool{
	"if": true, "else": true, "for": true, "while": true, "switch": true,
	"case": true, "return": true, "catch": true, "throw": true, "new": true,
	"delete": true, "sizeof": true, "typeof": true, "await": true, "yield": true,
	"do": true, "try": true, "finally": true, "with": true, "match": true,
	"select": true, "defer": true, "go": true, "import": true, "from": true,
}

type extractedSymbol struct {
	Name      string
	Container string
	Kind      SymbolKind
	Language  string
	Line      int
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
// 返回的符号字符串独立于输入切片，不会阻止调用方复用或回收原文件缓冲。
func ExtractFileSymbols(relFile string, data []byte, remaining int) ([]Symbol, bool) {
	if remaining <= 0 {
		return nil, true
	}
	var out []Symbol
	hitCap := scanFileSymbols(relFile, data, remaining, func(s extractedSymbol) {
		out = append(out, Symbol{
			Name:      s.Name,
			Kind:      s.Kind,
			Language:  s.Language,
			File:      relFile,
			Line:      s.Line,
			Container: s.Container,
		})
	})
	return out, hitCap
}

// scanFileSymbols 按字节逐行扫描源码文件并通过回调输出独立短字符串符号，避免整文件 string 拷贝与子串钉死内存。
func scanFileSymbols(relFile string, data []byte, remaining int, emit func(extractedSymbol)) bool {
	if remaining <= 0 {
		return true
	}
	spec := specForFile(relFile)
	if spec == nil || IsBinaryContent(data) {
		return false
	}

	rest := bytes.TrimPrefix(data, utf8BOM)
	emitted := 0
	lineNo := 0
	inBlockComment := false
	inScript := !spec.scriptEmbedded
	pyClassName := ""
	pyClassIndent := -1

	for len(rest) > 0 {
		var rawLine []byte
		if nl := bytes.IndexByte(rest, '\n'); nl >= 0 {
			rawLine = rest[:nl]
			rest = rest[nl+1:]
		} else {
			rawLine = rest
			rest = nil
		}
		if n := len(rawLine); n > 0 && rawLine[n-1] == '\r' {
			rawLine = rawLine[:n-1]
		}
		lineNo++

		if spec.scriptEmbedded {
			if !inScript {
				if scriptOpenRe.Match(rawLine) {
					inScript = true
				}
				continue
			}
			if scriptCloseRe.Match(rawLine) {
				inScript = false
				inBlockComment = false
				continue
			}
		}

		trimmed := bytes.TrimSpace(rawLine)
		if len(trimmed) == 0 {
			continue
		}

		if spec.hasBlockComment {
			if inBlockComment {
				if endIdx := bytes.Index(trimmed, blockCommentEnd); endIdx >= 0 {
					inBlockComment = false
					trimmed = bytes.TrimSpace(trimmed[endIdx+2:])
					if len(trimmed) == 0 {
						continue
					}
				} else {
					continue
				}
			}
			if bytes.HasPrefix(trimmed, blockCommentStart) {
				endIdx := bytes.Index(trimmed[2:], blockCommentEnd)
				if endIdx < 0 {
					inBlockComment = true
					continue
				}
				trimmed = bytes.TrimSpace(trimmed[2+endIdx+2:])
				if len(trimmed) == 0 {
					continue
				}
			}
		}

		if isLineCommentBytes(trimmed, spec.lineComments) {
			continue
		}

		if spec.pythonIndent {
			indent := countIndentWidthBytes(rawLine)
			if pyClassIndent >= 0 && indent <= pyClassIndent {
				pyClassName = ""
				pyClassIndent = -1
			}
		}

		sym, ok := matchLineSymbolBytes(spec, rawLine, lineNo, &pyClassName, &pyClassIndent)
		if !ok {
			continue
		}
		emit(sym)
		emitted++
		if emitted >= remaining {
			return true
		}
	}
	return false
}

func matchLineSymbolBytes(
	spec *languageSpec,
	rawLine []byte,
	lineNo int,
	pyClassName *string,
	pyClassIndent *int,
) (extractedSymbol, bool) {
	for _, rule := range spec.rules {
		m := rule.re.FindSubmatch(rawLine)
		if m == nil || rule.nameGroup >= len(m) {
			continue
		}
		nameBytes := bytes.TrimSpace(m[rule.nameGroup])
		if len(nameBytes) == 0 {
			continue
		}
		// 因为从 []byte 转为 string 会复制出紧致独立内存，所以不会钉死调用方的整文件读缓冲。
		name := string(nameBytes)
		if reservedNames[strings.ToLower(name)] {
			continue
		}
		kind := rule.kind
		container := ""
		if rule.containerGroup > 0 && rule.containerGroup < len(m) {
			if cBytes := bytes.TrimSpace(m[rule.containerGroup]); len(cBytes) > 0 {
				container = string(cBytes)
			}
		}
		if spec.pythonIndent {
			indent := countIndentWidthBytes(rawLine)
			if kind == KindClass {
				*pyClassName = name
				*pyClassIndent = indent
			} else if kind == KindFunc && *pyClassName != "" && indent > *pyClassIndent {
				kind = KindMethod
				container = *pyClassName
			}
		}
		return extractedSymbol{
			Name:      name,
			Container: container,
			Kind:      kind,
			Language:  spec.id,
			Line:      lineNo,
		}, true
	}
	return extractedSymbol{}, false
}

func isLineCommentBytes(trimmed []byte, prefixes []string) bool {
	for _, pref := range prefixes {
		if hasStringPrefix(trimmed, pref) {
			return true
		}
	}
	return false
}

func hasStringPrefix(b []byte, prefix string) bool {
	if len(b) < len(prefix) {
		return false
	}
	for i := 0; i < len(prefix); i++ {
		if b[i] != prefix[i] {
			return false
		}
	}
	return true
}

func countIndentWidthBytes(line []byte) int {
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

func compactSignatureBytes(line []byte) string {
	fields := bytes.Fields(bytes.TrimSpace(line))
	if len(fields) == 0 {
		return ""
	}
	joined := bytes.Join(fields, []byte{' '})
	s := string(joined)
	runes := []rune(s)
	if len(runes) > maxSignatureLen {
		return string(runes[:maxSignatureLen-1]) + "…"
	}
	return s
}

func estimateCompactSymbolBytes(name, container string) int64 {
	return int64(len(name)+len(container)) + 48
}
