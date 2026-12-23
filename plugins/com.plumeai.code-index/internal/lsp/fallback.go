// fallback.go 提供符号位置智能定位与无服务器/冷启动时的同语言文本降级搜索。
package lsp

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

const (
	maxFallbackFileBytes = 1024 * 1024
	defaultFallbackLimit = 200
)

var fallbackSkipDirs = map[string]bool{
	".git": true, "node_modules": true, "vendor": true, "dist": true,
	"build": true, "target": true, "out": true, ".next": true,
	".venv": true, "venv": true, "__pycache__": true, ".cache": true,
	"coverage": true, ".mypy_cache": true, ".pytest_cache": true,
}

var declHintKeywords = []string{
	"export ", "function ", "async function ", "class ", "interface ", "type ",
	"const ", "let ", "var ", "enum ", "func ", "def ", "async def ",
	"fn ", "pub fn ", "struct ", "trait ", "impl ", "namespace ",
}

// TextMatch 表示降级文本搜索命中单条源码位置。
type TextMatch struct {
	FilePath string
	Line     int // 1-based
	Column   int // 1-based
	LineText string
}

// ResolveSymbolPosition 在源码文本中按声明优先、词边界次之的策略查找符号并换算为 0-based UTF-16 Position。
func ResolveSymbolPosition(content, symbol string) (Position, bool) {
	sym := strings.TrimSpace(symbol)
	if sym == "" {
		return Position{}, false
	}
	re, err := regexp.Compile(`\b` + regexp.QuoteMeta(sym) + `\b`)
	if err != nil {
		return Position{}, false
	}
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	firstOffset, offset := -1, 0
	for _, line := range lines {
		if loc := re.FindStringIndex(line); loc != nil {
			absOff := offset + loc[0]
			if firstOffset < 0 {
				firstOffset = absOff
			}
			if looksLikeDeclaration(line, loc[0]) {
				return OffsetToPosition(norm, absOff), true
			}
		}
		offset += len(line) + 1
	}
	if firstOffset >= 0 {
		return OffsetToPosition(norm, firstOffset), true
	}
	if idx := strings.Index(norm, sym); idx >= 0 {
		return OffsetToPosition(norm, idx), true
	}
	return Position{}, false
}

func looksLikeDeclaration(line string, symIdx int) bool {
	prefix := strings.TrimSpace(line[:symIdx])
	if prefix == "" {
		return false
	}
	low := strings.ToLower(prefix) + " "
	for _, kw := range declHintKeywords {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// ResolvePositionInLine 将 1-based 行列号（及可选符号名）换算为 0-based UTF-16 Position。
func ResolvePositionInLine(content string, line1Based, col1Based int, symbol string) Position {
	lineIdx := max(line1Based-1, 0)
	if col1Based > 0 {
		return Position{Line: lineIdx, Character: col1Based - 1}
	}
	if sym := strings.TrimSpace(symbol); sym != "" {
		lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
		if lineIdx < len(lines) {
			if idx := strings.Index(lines[lineIdx], sym); idx >= 0 {
				pos := OffsetToPosition(lines[lineIdx], idx)
				pos.Line = lineIdx
				return pos
			}
		}
	}
	return Position{Line: lineIdx, Character: 0}
}

// FallbackTextSearch 在缺少语言服务器或服务器冷启动期间，于工作区同语言源码文件中执行词边界文本搜索。
func FallbackTextSearch(
	ctx context.Context,
	workspaceRoot string,
	lang Language,
	query string,
	limit int,
) ([]TextMatch, bool, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, false, nil
	}
	if limit <= 0 {
		limit = defaultFallbackLimit
	}
	pattern := regexp.QuoteMeta(q)
	if isIdentifierToken(q) {
		pattern = `\b` + pattern + `\b`
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, false, err
	}
	extSet := make(map[string]bool)
	for _, ext := range LanguageExtensions(lang) {
		extSet[strings.ToLower(ext)] = true
	}
	files := listLanguageFiles(ctx, workspaceRoot, extSet)
	canRead := defaultQuietReadFilter(workspaceRoot)

	var matches []TextMatch
	for _, abs := range files {
		if ctx.Err() != nil {
			return matches, false, ctx.Err()
		}
		raw, ok := readFileBoundedSafe(abs, canRead, maxFallbackFileBytes)
		if !ok || bytes.IndexByte(raw, 0) >= 0 {
			continue
		}
		lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
		for idx, line := range lines {
			loc := re.FindStringIndex(line)
			if loc == nil {
				continue
			}
			matches = append(matches, TextMatch{
				FilePath: abs, Line: idx + 1, Column: loc[0] + 1, LineText: redactText(strings.TrimSpace(line)),
			})
			if len(matches) >= limit {
				return matches, true, nil
			}
		}
	}
	return matches, false, nil
}

func isIdentifierToken(s string) bool {
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '$' {
			return false
		}
	}
	return len(s) > 0
}

func listLanguageFiles(ctx context.Context, root string, extSet map[string]bool) []string {
	canonRoot := canonicalPath(root)
	var out []string
	// 降级遍历跳过不可访问子项与常见构建缓存目录。
	_ = filepath.WalkDir(canonRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			if p != canonRoot && fallbackSkipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if len(extSet) == 0 || extSet[strings.ToLower(filepath.Ext(d.Name()))] {
			out = append(out, p)
		}
		return nil
	})
	sort.Strings(out)
	return out
}

func defaultQuietReadFilter(workspaceRoot string) func(string) bool {
	canonRoot := canonicalPath(strings.TrimSpace(workspaceRoot))
	return func(p string) bool {
		if canonRoot == "" || strings.TrimSpace(p) == "" {
			return false
		}
		canon := canonicalPath(p)
		return withinOrIs(canonRoot, canon) && !isSecretPath(canon)
	}
}

func readFileBoundedSafe(absPath string, canRead func(string) bool, maxBytes int64) ([]byte, bool) {
	if strings.TrimSpace(absPath) == "" {
		return nil, false
	}
	if canRead != nil && !canRead(absPath) {
		return nil, false
	}
	linfo, err := os.Lstat(absPath)
	if err != nil || linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() || linfo.Size() > maxBytes {
		return nil, false
	}
	f, err := os.Open(absPath)
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }() // 只读文件关闭失败不影响已读内容。
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > maxBytes {
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil || int64(len(raw)) > maxBytes {
		return nil, false
	}
	return raw, true
}
