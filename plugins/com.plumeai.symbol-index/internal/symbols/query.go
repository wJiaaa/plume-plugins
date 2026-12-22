// query.go 实现工作区符号检索、6 档相关性打分排序与模型可读结果格式化。
package symbols

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Search 在给定工作区索引中按查询词及语言/类型/路径过滤并按相关性排序。
func Search(idx *WorkspaceIndex, opts QueryOptions) (SearchResult, error) {
	query := strings.TrimSpace(opts.Query)
	langFilter := NormalizeLanguage(opts.Language)
	kindFilter := NormalizeKind(opts.Kind)
	pathPrefix := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(opts.PathPrefix)), "./")

	if opts.Interactive && utf8.RuneCountInString(query) < MinInteractiveQueryRunes {
		return SearchResult{}, ErrQueryTooShort
	}
	if query == "" && langFilter == "" && kindFilter == "" && pathPrefix == "" {
		return SearchResult{}, ErrEmptyQuery
	}

	limit := opts.Limit
	if limit <= 0 {
		limit = DefaultSearchLimit
	}
	if limit > MaxSearchLimit {
		limit = MaxSearchLimit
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
		Truncated:    idx.Stats.Truncated,
		Stats:        idx.Stats.Clone(),
	}, nil
}

// QueryWorkspace 通过索引器自动命中缓存或建索引，再执行符号查询。
func QueryWorkspace(ctx context.Context, ix *Indexer, workspaceRoot string, opts QueryOptions) (SearchResult, error) {
	if opts.Interactive && utf8.RuneCountInString(strings.TrimSpace(opts.Query)) < MinInteractiveQueryRunes {
		return SearchResult{}, ErrQueryTooShort
	}
	idx, err := ix.GetOrBuild(ctx, workspaceRoot)
	if err != nil {
		return SearchResult{}, err
	}
	return Search(idx, opts)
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
