// query.go 实现工作区符号流式检索、6 档相关性打分排序、命中行按需签名回读与模型可读结果格式化。
package symbols

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Search 在给定的内存工作区索引快照中按查询词及语言/类型/路径过滤并按相关性排序。
func Search(idx *WorkspaceIndex, opts QueryOptions) (SearchResult, error) {
	query, langFilter, kindFilter, pathPrefix, limit, err := normalizeQueryOptions(opts)
	if err != nil {
		return SearchResult{}, err
	}
	if idx == nil {
		return SearchResult{Query: query}, nil
	}

	hits := make([]SearchHit, 0, min(limit, len(idx.Symbols)))
	for _, sym := range idx.Symbols {
		if langFilter != "" && sym.Language != langFilter {
			continue
		}
		if kindFilter != "" && sym.Kind != kindFilter {
			continue
		}
		if pathPrefix != "" && !strings.HasPrefix(sym.File, pathPrefix) {
			continue
		}
		rank := 0
		if query != "" {
			r, ok := scoreSymbolMatch(sym.Name, query, opts.Exact)
			if !ok {
				continue
			}
			rank = r
		}
		hits = append(hits, SearchHit{Symbol: sym, Rank: rank})
	}
	return finalizeSearchResult(query, hits, limit, idx.Stats), nil
}

// searchIndexReader 直接在 v2 二进制索引流上过滤与打分，仅为命中的符号分配字符串与结果结构。
func searchIndexReader(r io.Reader, stats IndexStats, opts QueryOptions) (SearchResult, error) {
	query, langFilter, kindFilter, pathPrefix, limit, err := normalizeQueryOptions(opts)
	if err != nil {
		return SearchResult{}, err
	}
	lowQuery := strings.ToLower(query)
	hits := make([]SearchHit, 0, min(limit, 64))

	curFile := ""
	curLang := ""
	err = streamIndex(r, func(fileBytes, langBytes []byte) bool {
		curFile = ""
		curLang = ""
		if langFilter != "" && !bytesEqualString(langBytes, langFilter) {
			return false
		}
		if pathPrefix != "" && !hasStringPrefix(fileBytes, pathPrefix) {
			return false
		}
		return true
	}, func(fileBytes, langBytes []byte, line int, kindBytes, nameBytes, contBytes []byte) error {
		if kindFilter != "" && !bytesEqualString(kindBytes, string(kindFilter)) {
			return nil
		}
		rank := 0
		if query != "" {
			r, ok := scoreSymbolMatchBytes(nameBytes, query, lowQuery, opts.Exact)
			if !ok {
				return nil
			}
			rank = r
		}
		if curFile == "" {
			curFile = string(fileBytes)
			curLang = canonicalLangBytes(langBytes)
		}
		hits = append(hits, SearchHit{
			Symbol: Symbol{
				Name:      string(nameBytes),
				Kind:      canonicalKindBytes(kindBytes),
				Language:  curLang,
				File:      curFile,
				Line:      line,
				Container: string(contBytes),
			},
			Rank: rank,
		})
		return nil
	})
	if err != nil {
		return SearchResult{}, err
	}
	return finalizeSearchResult(query, hits, limit, stats), nil
}

func normalizeQueryOptions(opts QueryOptions) (query, langFilter string, kindFilter SymbolKind, pathPrefix string, limit int, err error) {
	query = strings.TrimSpace(opts.Query)
	langFilter = NormalizeLanguage(opts.Language)
	kindFilter = NormalizeKind(opts.Kind)
	pathPrefix = strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(opts.PathPrefix)), "./")

	if opts.Interactive && utf8.RuneCountInString(query) < MinInteractiveQueryRunes {
		return "", "", "", "", 0, ErrQueryTooShort
	}
	if query == "" && langFilter == "" && kindFilter == "" && pathPrefix == "" {
		return "", "", "", "", 0, ErrEmptyQuery
	}

	limit = opts.Limit
	if limit <= 0 {
		limit = DefaultSearchLimit
	}
	if limit > MaxSearchLimit {
		limit = MaxSearchLimit
	}
	return query, langFilter, kindFilter, pathPrefix, limit, nil
}

func finalizeSearchResult(query string, hits []SearchHit, limit int, stats IndexStats) SearchResult {
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Rank != hits[j].Rank {
			return hits[i].Rank < hits[j].Rank
		}
		li, lj := len(hits[i].Symbol.Name), len(hits[j].Symbol.Name)
		if li != lj {
			return li < lj
		}
		if hits[i].Symbol.File != hits[j].Symbol.File {
			return hits[i].Symbol.File < hits[j].Symbol.File
		}
		return hits[i].Symbol.Line < hits[j].Symbol.Line
	})

	total := len(hits)
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return SearchResult{
		Query:        query,
		Hits:         hits,
		TotalMatches: total,
		Truncated:    stats.Truncated,
		Stats:        stats.Clone(),
	}
}

// QueryWorkspace 通过索引器自动命中磁盘索引或构建，再执行零整表驻留的流式符号查询。
func QueryWorkspace(ctx context.Context, ix *Indexer, workspaceRoot string, opts QueryOptions) (SearchResult, error) {
	return ix.Search(ctx, workspaceRoot, opts)
}

// hydrateHitSignatures 仅在 Agent symbol 工具输出前按 file:line 现场回读命中的最多 200 条定义行签名，
// 避免把数万条签名全量写入索引与常驻内存。
func hydrateHitSignatures(workspaceRoot string, hits []SearchHit) {
	if len(hits) == 0 || strings.TrimSpace(workspaceRoot) == "" {
		return
	}
	root, err := normalizeWorkspaceRoot(workspaceRoot)
	if err != nil {
		return
	}

	type fileBatch struct {
		indices []int
		maxLine int
	}
	byFile := make(map[string]*fileBatch)
	fileOrder := make([]string, 0, len(hits))
	for i := range hits {
		s := hits[i].Symbol
		if s.Signature != "" || s.File == "" || s.Line <= 0 {
			continue
		}
		b, ok := byFile[s.File]
		if !ok {
			b = &fileBatch{}
			byFile[s.File] = b
			fileOrder = append(fileOrder, s.File)
		}
		b.indices = append(b.indices, i)
		if s.Line > b.maxLine {
			b.maxLine = s.Line
		}
	}
	if len(fileOrder) == 0 {
		return
	}

	readBuf := make([]byte, 0, 16*1024)
	for _, relFile := range fileOrder {
		absPath, pErr := resolveSafeWorkspaceFileNormalized(root, relFile)
		if pErr != nil {
			continue
		}
		var raw []byte
		var tooLarge, ok bool
		raw, readBuf, tooLarge, ok = readRegularFileInto(absPath, MaxFileBytes, readBuf)
		if !ok || tooLarge || IsBinaryContent(raw) {
			continue
		}
		batch := byFile[relFile]
		needByLine := make(map[int][]int, len(batch.indices))
		for _, idx := range batch.indices {
			ln := hits[idx].Symbol.Line
			needByLine[ln] = append(needByLine[ln], idx)
		}

		rest := bytes.TrimPrefix(raw, utf8BOM)
		lineNo := 0
		for len(rest) > 0 && lineNo < batch.maxLine {
			var lineBytes []byte
			if nl := bytes.IndexByte(rest, '\n'); nl >= 0 {
				lineBytes = rest[:nl]
				rest = rest[nl+1:]
			} else {
				lineBytes = rest
				rest = nil
			}
			if n := len(lineBytes); n > 0 && lineBytes[n-1] == '\r' {
				lineBytes = lineBytes[:n-1]
			}
			lineNo++
			if targets, hit := needByLine[lineNo]; hit {
				sig := compactSignatureBytes(lineBytes)
				for _, idx := range targets {
					hits[idx].Symbol.Signature = sig
				}
			}
		}
	}
}

// FormatToolResult 将符号查询结果格式化为模型可直接跳转阅读的行号列表。
func FormatToolResult(res SearchResult) string {
	var b strings.Builder
	if len(res.Hits) == 0 {
		fmt.Fprintf(&b, "No symbol matching %q found in index (%d files, %d symbols).", res.Query, res.Stats.FileCount, res.Stats.SymbolCount)
		if res.Truncated {
			fmt.Fprintf(&b, "\nNote: symbol index reached the %d-symbol cap; some definitions may be omitted. Fall back to `grep` if needed.", MaxSymbols)
		} else {
			b.WriteString("\nSymbols are extracted with regex rules; fall back to `grep` for dynamic or macro-generated definitions.")
		}
		return b.String()
	}

	for _, hit := range res.Hits {
		s := hit.Symbol
		fmt.Fprintf(&b, "%s:%d [%s/%s] ", s.File, s.Line, s.Language, s.Kind)
		if s.Container != "" {
			b.WriteString(s.Container)
			b.WriteByte('.')
		}
		b.WriteString(s.Name)
		if s.Signature != "" {
			b.WriteString(" — ")
			b.WriteString(s.Signature)
		}
		b.WriteByte('\n')
	}
	if res.TotalMatches > len(res.Hits) {
		fmt.Fprintf(&b, "\nShowing %d of %d matches.", len(res.Hits), res.TotalMatches)
	}
	if res.Truncated {
		fmt.Fprintf(&b, "\nNote: symbol index reached the %d-symbol cap; some files were not fully indexed. Use `grep` if the target is missing.", MaxSymbols)
	}
	return strings.TrimSpace(b.String())
}

func scoreSymbolMatch(symbolName, query string, exactOnly bool) (int, bool) {
	if symbolName == query {
		return 0, true
	}
	lowName := strings.ToLower(symbolName)
	lowQuery := strings.ToLower(query)
	if lowName == lowQuery {
		return 1, true
	}
	if exactOnly {
		return -1, false
	}
	if strings.HasPrefix(lowName, lowQuery) {
		return 2, true
	}
	if matchesWordInitials(symbolName, lowQuery) {
		return 3, true
	}
	if strings.Contains(lowName, lowQuery) {
		return 4, true
	}
	if isFuzzySubsequence(lowQuery, lowName) {
		return 5, true
	}
	return -1, false
}

// scoreSymbolMatchBytes 对纯 ASCII 符号名执行零分配 6 档打分，遇到非 ASCII 字符回退到通用 Unicode 路径。
func scoreSymbolMatchBytes(symbolName []byte, query, lowQuery string, exactOnly bool) (int, bool) {
	if !isASCIIBytes(symbolName) || !isASCIIString(query) {
		return scoreSymbolMatch(string(symbolName), query, exactOnly)
	}
	if bytesEqualString(symbolName, query) {
		return 0, true
	}
	if asciiEqualFold(symbolName, lowQuery) {
		return 1, true
	}
	if exactOnly {
		return -1, false
	}
	if asciiHasPrefixFold(symbolName, lowQuery) {
		return 2, true
	}
	if asciiMatchesWordInitials(symbolName, lowQuery) {
		return 3, true
	}
	if asciiContainsFold(symbolName, lowQuery) {
		return 4, true
	}
	if asciiSubsequenceFold(lowQuery, symbolName) {
		return 5, true
	}
	return -1, false
}

func isASCIIBytes(b []byte) bool {
	for _, c := range b {
		if c >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func isASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func toLowerASCII(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func bytesEqualString(b []byte, s string) bool {
	if len(b) != len(s) {
		return false
	}
	for i := 0; i < len(b); i++ {
		if b[i] != s[i] {
			return false
		}
	}
	return true
}

func asciiEqualFold(name []byte, lowQuery string) bool {
	if len(name) != len(lowQuery) {
		return false
	}
	for i := 0; i < len(name); i++ {
		if toLowerASCII(name[i]) != lowQuery[i] {
			return false
		}
	}
	return true
}

func asciiHasPrefixFold(name []byte, lowQuery string) bool {
	if len(name) < len(lowQuery) {
		return false
	}
	for i := 0; i < len(lowQuery); i++ {
		if toLowerASCII(name[i]) != lowQuery[i] {
			return false
		}
	}
	return true
}

func asciiContainsFold(name []byte, lowQuery string) bool {
	ql := len(lowQuery)
	if ql == 0 {
		return true
	}
	if len(name) < ql {
		return false
	}
	first := lowQuery[0]
	limit := len(name) - ql
	for i := 0; i <= limit; i++ {
		if toLowerASCII(name[i]) != first {
			continue
		}
		match := true
		for j := 1; j < ql; j++ {
			if toLowerASCII(name[i+j]) != lowQuery[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func asciiSubsequenceFold(lowNeedle string, haystack []byte) bool {
	if len(lowNeedle) == 0 {
		return true
	}
	ni := 0
	for _, ch := range haystack {
		if toLowerASCII(ch) == lowNeedle[ni] {
			ni++
			if ni == len(lowNeedle) {
				return true
			}
		}
	}
	return false
}

func asciiMatchesWordInitials(name []byte, lowQuery string) bool {
	var stackBuf [64]byte
	initials := stackBuf[:0]
	for i, ch := range name {
		if i == 0 {
			initials = append(initials, toLowerASCII(ch))
			continue
		}
		prev := name[i-1]
		if prev == '_' || prev == '-' || (prev >= 'a' && prev <= 'z' && ch >= 'A' && ch <= 'Z') {
			if ch != '_' && ch != '-' {
				initials = append(initials, toLowerASCII(ch))
			}
		}
	}
	if len(initials) < len(lowQuery) {
		return false
	}
	return asciiHasPrefixFold(initials, lowQuery) || asciiSubsequenceFold(lowQuery, initials)
}

func canonicalKindBytes(b []byte) SymbolKind {
	switch string(b) {
	case string(KindFunc):
		return KindFunc
	case string(KindMethod):
		return KindMethod
	case string(KindClass):
		return KindClass
	case string(KindStruct):
		return KindStruct
	case string(KindInterface):
		return KindInterface
	case string(KindType):
		return KindType
	case string(KindEnum):
		return KindEnum
	case string(KindConst):
		return KindConst
	case string(KindVar):
		return KindVar
	case string(KindTrait):
		return KindTrait
	case string(KindModule):
		return KindModule
	case string(KindTable):
		return KindTable
	default:
		return SymbolKind(string(b))
	}
}

func canonicalLangBytes(b []byte) string {
	if sp, ok := specByID[string(b)]; ok {
		return sp.id
	}
	return string(b)
}

func matchesWordInitials(symbolName, lowQuery string) bool {
	initials := extractWordInitials(symbolName)
	if len(initials) < len(lowQuery) {
		return false
	}
	return strings.HasPrefix(initials, lowQuery) || isFuzzySubsequence(lowQuery, initials)
}

func extractWordInitials(name string) string {
	runes := []rune(name)
	var out []rune
	for i, r := range runes {
		if i == 0 {
			out = append(out, unicode.ToLower(r))
			continue
		}
		prev := runes[i-1]
		if prev == '_' || prev == '-' || (unicode.IsLower(prev) && unicode.IsUpper(r)) {
			if r != '_' && r != '-' {
				out = append(out, unicode.ToLower(r))
			}
		}
	}
	return string(out)
}

func isFuzzySubsequence(needle, haystack string) bool {
	nr := []rune(needle)
	hr := []rune(haystack)
	if len(nr) == 0 {
		return true
	}
	ni := 0
	for _, ch := range hr {
		if ch == nr[ni] {
			ni++
			if ni == len(nr) {
				return true
			}
		}
	}
	return false
}
