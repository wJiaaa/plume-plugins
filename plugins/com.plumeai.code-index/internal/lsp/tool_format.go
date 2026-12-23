// tool_format.go 实现工作区语言推断、LSP 查询结果可读格式化与双工具 JSON Schema 定义。
package lsp

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func resolveRequestPosition(op Operation, content string, req ToolRequest, c lspCopy) (Position, error) {
	if op == OpDocumentSymbol || op == OpDiagnostics {
		return Position{}, nil
	}
	if req.Line > 0 {
		return ResolvePositionInLine(content, req.Line, req.Character, req.Symbol), nil
	}
	if strings.TrimSpace(req.Symbol) != "" {
		pos, ok := ResolveSymbolPosition(content, req.Symbol)
		if !ok {
			return Position{}, fmt.Errorf("%s", c.formatSymbolNotFound(req.Path, req.Symbol))
		}
		return pos, nil
	}
	return Position{}, fmt.Errorf(c.errNeedLineOrSymbolFmt, op)
}

func inferWorkspaceLanguage(req ToolRequest, workspaceRoot string) (Language, bool) {
	if req.Language != "" {
		if l, ok := ParseLanguage(req.Language); ok {
			return l, true
		}
	}
	if req.Path != "" {
		if l, _, ok := DetectLanguage(req.Path); ok {
			return l, true
		}
	}
	markers := []struct {
		file string
		lang Language
	}{
		{"tsconfig.json", LangTypeScript},
		{"package.json", LangTypeScript},
		{"go.mod", LangGo},
		{"Cargo.toml", LangRust},
		{"pyproject.toml", LangPython},
		{"requirements.txt", LangPython},
		{"compile_commands.json", LangCPP},
		{"CMakeLists.txt", LangCPP},
	}
	for _, mk := range markers {
		if _, err := os.Stat(filepath.Join(workspaceRoot, mk.file)); err == nil {
			return mk.lang, true
		}
	}
	return "", false
}

func formatToolSummary(c lspCopy, op Operation, label string) string {
	if label == "" {
		return fmt.Sprintf("LSP %s", op)
	}
	switch op {
	case OpRename:
		return c.summaryRenamePrefix + label
	case OpDiagnostics:
		return c.summaryDiagPrefix + label
	default:
		return c.summaryQueryPrefix + label
	}
}

func formatTextFallbackOutput(c lspCopy, workspaceRoot string, lang Language, query string, matches []TextMatch, truncated, starting bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, c.fallbackHeaderFmt, len(matches), query)
	if truncated {
		b.WriteString(c.fallbackTruncated)
	}
	b.WriteString(c.colonSuffix)
	for _, m := range matches {
		shown := displayPath(workspaceRoot, m.FilePath)
		fmt.Fprintf(&b, "\n  - %s:%d:%d  %s", shown, m.Line, m.Column, redactText(m.LineText))
	}
	if starting {
		fmt.Fprintf(&b, c.fallbackStartingNoteFmt, LanguageDisplayName(lang))
	} else {
		fmt.Fprintf(&b, c.fallbackMissingNoteFmt, c.installHint(lang))
	}
	return b.String()
}

func formatLocations(c lspCopy, workspaceRoot, kind string, locs []Location, canRead func(string) bool) string {
	if len(locs) == 0 {
		return fmt.Sprintf(c.noLocationsFmt, kind)
	}
	if canRead == nil {
		canRead = defaultQuietReadFilter(workspaceRoot)
	}
	var b strings.Builder
	fmt.Fprintf(&b, c.foundLocationsFmt, len(locs), kind)
	for _, loc := range locs {
		p, err := URIToPath(loc.URI)
		shown := loc.URI
		snippet := ""
		if err == nil {
			shown = displayPath(workspaceRoot, p)
			snippet = readSourceLine(p, loc.Range.Start.Line, canRead)
		}
		if snippet != "" {
			fmt.Fprintf(&b, "\n  - %s:%d:%d  %s", shown, loc.Range.Start.Line+1, loc.Range.Start.Character+1, snippet)
		} else {
			fmt.Fprintf(&b, "\n  - %s:%d:%d", shown, loc.Range.Start.Line+1, loc.Range.Start.Character+1)
		}
	}
	return b.String()
}

func readSourceLine(absPath string, lineZeroBased int, canRead func(string) bool) string {
	if lineZeroBased < 0 {
		return ""
	}
	raw, ok := readFileBoundedSafe(absPath, canRead, maxPreviewReadBytes)
	if !ok {
		return ""
	}
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	if lineZeroBased >= len(lines) {
		return ""
	}
	return redactText(strings.TrimSpace(lines[lineZeroBased]))
}

func formatDocSymbols(c lspCopy, displayFile string, tree []DocumentSymbol, flat []SymbolInformation) (string, int) {
	if len(tree) == 0 && len(flat) == 0 {
		return fmt.Sprintf(c.noDocSymbolsFmt, displayFile), 0
	}
	var b strings.Builder
	count := 0
	fmt.Fprintf(&b, c.docSymbolsHeaderFmt, displayFile)
	var walk func(items []DocumentSymbol, depth int)
	walk = func(items []DocumentSymbol, depth int) {
		indent := strings.Repeat("  ", depth+1)
		for _, it := range items {
			count++
			fmt.Fprintf(&b, "\n%s- [%s] %s (%s:%d)", indent, SymbolKindName(it.Kind), it.Name, displayFile, it.SelectionRange.Start.Line+1)
			if len(it.Children) > 0 {
				walk(it.Children, depth+1)
			}
		}
	}
	if len(tree) > 0 {
		walk(tree, 0)
		return b.String(), count
	}
	for _, it := range flat {
		count++
		fmt.Fprintf(&b, "\n  - [%s] %s (%s:%d)", SymbolKindName(it.Kind), it.Name, displayFile, it.Location.Range.Start.Line+1)
	}
	return b.String(), count
}

func formatWorkspaceSymbols(c lspCopy, workspaceRoot, query string, syms []SymbolInformation) string {
	if len(syms) == 0 {
		return fmt.Sprintf(c.noWorkspaceSymbolsFmt, query)
	}
	var b strings.Builder
	fmt.Fprintf(&b, c.workspaceSymbolsHeaderFmt, query, len(syms))
	for _, s := range syms {
		shown := s.Location.URI
		if p, err := URIToPath(s.Location.URI); err == nil {
			shown = displayPath(workspaceRoot, p)
		}
		container := ""
		if s.ContainerName != "" {
			container = " (" + s.ContainerName + ")"
		}
		fmt.Fprintf(&b, "\n  - [%s] %s%s  %s:%d", SymbolKindName(s.Kind), s.Name, container, shown, s.Location.Range.Start.Line+1)
	}
	return b.String()
}

func formatCallHierarchy(
	c lspCopy,
	workspaceRoot string,
	items []CallHierarchyItem,
	incoming []CallHierarchyIncomingCall,
	outgoing []CallHierarchyOutgoingCall,
) string {
	if len(items) == 0 {
		return c.noCallHierarchy
	}
	var b strings.Builder
	fmt.Fprintf(&b, c.callHierarchyHeaderFmt, SymbolKindName(items[0].Kind), items[0].Name)
	if len(incoming) > 0 {
		fmt.Fprintf(&b, c.callHierarchyIncomingFmt, len(incoming))
		for _, in := range incoming {
			shown := displayURI(workspaceRoot, in.From.URI)
			fmt.Fprintf(&b, "\n  - %s (%s:%d)", in.From.Name, shown, in.From.SelectionRange.Start.Line+1)
		}
	}
	if len(outgoing) > 0 {
		fmt.Fprintf(&b, c.callHierarchyOutgoingFmt, len(outgoing))
		for _, out := range outgoing {
			shown := displayURI(workspaceRoot, out.To.URI)
			fmt.Fprintf(&b, "\n  - %s (%s:%d)", out.To.Name, shown, out.To.SelectionRange.Start.Line+1)
		}
	}
	if len(incoming) == 0 && len(outgoing) == 0 {
		b.WriteString(c.callHierarchyEmpty)
	}
	return b.String()
}

func displayURI(workspaceRoot, rawURI string) string {
	if p, err := URIToPath(rawURI); err == nil {
		return displayPath(workspaceRoot, p)
	}
	return rawURI
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" && s != "." {
			return s
		}
	}
	return ""
}

// ReadToolInputSchema 返回只读 lsp 语义查询工具的 JSON Schema。
func ReadToolInputSchema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "operation": {
      "type": "string",
      "enum": ["definition", "references", "hover", "documentSymbol", "workspaceSymbol", "implementation", "callHierarchy", "diagnostics"],
      "description": "Read-only LSP semantic query operation."
    },
    "path": {
      "type": "string",
      "description": "Target workspace source file path (optional for workspaceSymbol)."
    },
    "symbol": {
      "type": "string",
      "description": "Symbol name to locate automatically when line is omitted."
    },
    "line": {
      "type": "integer",
      "description": "1-based line number (optional)."
    },
    "character": {
      "type": "integer",
      "description": "1-based column number (optional)."
    },
    "query": {
      "type": "string",
      "description": "Search query for workspaceSymbol."
    },
    "language": {
      "type": "string",
      "description": "Optional language hint for workspaceSymbol (ts/py/go/rust/cpp)."
    },
    "direction": {
      "type": "string",
      "enum": ["incoming", "outgoing", "both"],
      "description": "Call hierarchy direction (default both)."
    },
    "include_declaration": {
      "type": "boolean",
      "description": "Whether references include the declaration itself (default true)."
    }
  },
  "required": ["operation"]
}`)
}

// RenameToolInputSchema 返回语义重命名 lsp_rename 工具的 JSON Schema。
func RenameToolInputSchema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "path": {
      "type": "string",
      "description": "Target workspace source file path."
    },
    "symbol": {
      "type": "string",
      "description": "Symbol name to locate automatically when line is omitted."
    },
    "line": {
      "type": "integer",
      "description": "1-based line number (optional)."
    },
    "character": {
      "type": "integer",
      "description": "1-based column number (optional)."
    },
    "new_name": {
      "type": "string",
      "description": "New symbol name (alias: newName)."
    },
    "apply": {
      "type": "boolean",
      "description": "Apply workspace rename edits via host workspace commit (default false outputs preview only)."
    }
  },
  "required": ["path", "new_name"]
}`)
}
