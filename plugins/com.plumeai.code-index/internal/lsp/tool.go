// tool.go 实现 lsp（8 项只读语义查询）与 lsp_rename（语义重命名）双工具的参数解析、分派及降级守卫。
package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Operation 枚举 LSP 支持的全部语义操作。
type Operation string

const (
	OpDefinition      Operation = "definition"
	OpReferences      Operation = "references"
	OpHover           Operation = "hover"
	OpDocumentSymbol  Operation = "documentSymbol"
	OpWorkspaceSymbol Operation = "workspaceSymbol"
	OpImplementation  Operation = "implementation"
	OpCallHierarchy   Operation = "callHierarchy"
	OpDiagnostics     Operation = "diagnostics"
	OpRename          Operation = "rename"
)

// ToolRequest 表示一次 lsp 或 lsp_rename 工具执行的结构化入参。
type ToolRequest struct {
	Operation          Operation `json:"operation"`
	Path               string    `json:"path,omitempty"`
	Symbol             string    `json:"symbol,omitempty"`
	Line               int       `json:"line,omitempty"`
	Character          int       `json:"character,omitempty"`
	Query              string    `json:"query,omitempty"`
	Language           string    `json:"language,omitempty"`
	NewName            string    `json:"new_name,omitempty"`
	Direction          string    `json:"direction,omitempty"`
	IncludeDeclaration *bool     `json:"include_declaration,omitempty"`
	Apply              bool      `json:"apply,omitempty"`
}

// ResultDetails 记录工具结果的结构化元数据。
type ResultDetails struct {
	Operation     Operation `json:"operation"`
	Language      Language  `json:"language,omitempty"`
	Server        string    `json:"server,omitempty"`
	Confidence    string    `json:"confidence"` // "exact" | "text" | "degraded"
	Degraded      bool      `json:"degraded,omitempty"`
	DegradeReason string    `json:"degrade_reason,omitempty"`
	Count         int       `json:"count,omitempty"`
	Symbol        string    `json:"symbol,omitempty"`
	ModifiedFiles []string  `json:"modified_files,omitempty"`
}

// ToolResult 为一次 LSP 工具执行的标准输出。
type ToolResult struct {
	Output  string
	IsError bool
	Summary string
	Details ResultDetails
}

// ExecuteOptions 传递执行上下文所需的工作区根目录、宿主语言与 CAS 写能力。
type ExecuteOptions struct {
	WorkspaceRoot string
	Locale        string
	Committer     WorkspaceCommitter
}

// ParseToolRequest 解析并归一化 JSON 入参（兼容 camelCase 与 snake_case 常见别名）。
func ParseToolRequest(raw json.RawMessage) (ToolRequest, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return ToolRequest{}, nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return ToolRequest{}, fmt.Errorf("invalid lsp arguments JSON: %w", err)
	}
	aliases := map[string]string{
		"op": "operation", "action": "operation", "file": "path", "filePath": "path", "file_path": "path",
		"col": "character", "column": "character", "newName": "new_name",
		"includeDeclaration": "include_declaration",
	}
	for alias, canon := range aliases {
		if _, exists := m[canon]; !exists {
			if v, ok := m[alias]; ok {
				m[canon] = v
			}
		}
	}
	norm, err := json.Marshal(m)
	if err != nil {
		return ToolRequest{}, err
	}
	var req ToolRequest
	if err := json.Unmarshal(norm, &req); err != nil {
		return ToolRequest{}, fmt.Errorf("decode lsp arguments: %w", err)
	}
	req.Operation = normalizeOperation(string(req.Operation))
	return req, nil
}

func normalizeOperation(raw string) Operation {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "definition", "def":
		return OpDefinition
	case "references", "refs":
		return OpReferences
	case "hover":
		return OpHover
	case "documentsymbol", "document_symbol":
		return OpDocumentSymbol
	case "workspacesymbol", "workspace_symbol":
		return OpWorkspaceSymbol
	case "implementation", "impl":
		return OpImplementation
	case "callhierarchy", "call_hierarchy":
		return OpCallHierarchy
	case "diagnostics", "diagnostic", "diags":
		return OpDiagnostics
	case "rename":
		return OpRename
	default:
		return Operation(strings.TrimSpace(raw))
	}
}

// ExecuteReadTool 执行只读语义查询工具（拒绝 rename，确保宿主侧 readOnly 约束严格成立）。
func (m *Manager) ExecuteReadTool(ctx context.Context, req ToolRequest, opts ExecuteOptions) ToolResult {
	c := copyForLocale(opts.Locale)
	op := normalizeOperation(string(req.Operation))
	label := firstNonEmpty(req.Symbol, req.Query, filepath.Base(strings.TrimSpace(req.Path)))
	summary := formatToolSummary(c, op, label)
	fail := func(msg string, det ResultDetails) ToolResult {
		det.Operation = op
		return ToolResult{Output: msg, IsError: true, Summary: summary, Details: det}
	}
	if m == nil {
		return fail(c.errManagerNotInit, ResultDetails{Confidence: "degraded"})
	}
	if op == "" {
		return fail(c.errMissingOperation, ResultDetails{Confidence: "degraded"})
	}
	if op == OpRename {
		return fail(c.errUseRenameTool, ResultDetails{Confidence: "degraded"})
	}
	if strings.TrimSpace(opts.WorkspaceRoot) == "" {
		return fail(c.errMissingWorkspaceQuery, ResultDetails{Confidence: "degraded"})
	}
	if op == OpWorkspaceSymbol {
		return m.execWorkspaceSymbol(ctx, req, opts, c, summary)
	}
	if strings.TrimSpace(req.Path) == "" {
		return fail(fmt.Sprintf(c.errMissingPathForOpFmt, op), ResultDetails{Confidence: "degraded"})
	}
	lang, _, ok := DetectLanguage(req.Path)
	if !ok {
		return fail(fmt.Sprintf(c.errUnsupportedFileLangFmt, filepath.Base(req.Path)), ResultDetails{Confidence: "degraded"})
	}

	absPath, rawBytes, err := readWorkspaceSourceFile(opts.WorkspaceRoot, req.Path, c)
	if err != nil {
		return fail(err.Error(), ResultDetails{Language: lang, Confidence: "degraded", Symbol: req.Symbol})
	}
	content := string(rawBytes)
	pos, posErr := resolveRequestPosition(op, content, req, c)
	if posErr != nil {
		return fail(posErr.Error(), ResultDetails{Language: lang, Confidence: "degraded", Symbol: req.Symbol})
	}

	cli, acqErr := m.acquireWithPolicy(ctx, opts.WorkspaceRoot, lang, m.opts.AllowProjectBinaries)
	if acqErr != nil {
		return m.handleAcquireDegrade(ctx, op, req, opts, c, lang, acqErr, summary)
	}

	reqCtx, cancel := context.WithTimeout(ctx, m.opts.RequestTimeout)
	defer cancel()
	return m.dispatchReadOp(reqCtx, cli, op, req, opts, c, lang, absPath, content, pos, summary)
}

// ExecuteRenameTool 执行跨文件语义重命名（缺服或冷启动坚决拒绝降级；apply=true 经宿主 CAS 写能力落盘）。
func (m *Manager) ExecuteRenameTool(ctx context.Context, req ToolRequest, opts ExecuteOptions) ToolResult {
	c := copyForLocale(opts.Locale)
	req.Operation = OpRename
	label := firstNonEmpty(req.Symbol, req.NewName, filepath.Base(strings.TrimSpace(req.Path)))
	summary := formatToolSummary(c, OpRename, label)
	fail := func(msg string, det ResultDetails) ToolResult {
		det.Operation = OpRename
		return ToolResult{Output: msg, IsError: true, Summary: summary, Details: det}
	}
	if m == nil {
		return fail(c.errManagerNotInit, ResultDetails{Confidence: "degraded"})
	}
	if strings.TrimSpace(opts.WorkspaceRoot) == "" {
		return fail(c.errMissingWorkspaceRename, ResultDetails{Confidence: "degraded"})
	}
	if strings.TrimSpace(req.Path) == "" {
		return fail(c.errRenameMissingPath, ResultDetails{Confidence: "degraded"})
	}
	lang, _, ok := DetectLanguage(req.Path)
	if !ok {
		return fail(fmt.Sprintf(c.errUnsupportedFileLangFmt, filepath.Base(req.Path)), ResultDetails{Confidence: "degraded"})
	}
	if strings.TrimSpace(req.NewName) == "" {
		return fail(c.errRenameMissingNewName, ResultDetails{Language: lang, Confidence: "degraded"})
	}

	// 缺服或冷启动时先拒绝，绝不降级文本替换。
	cli, acqErr := m.acquireWithPolicy(ctx, opts.WorkspaceRoot, lang, m.opts.AllowProjectBinaries)
	if acqErr != nil {
		return m.handleAcquireDegrade(ctx, OpRename, req, opts, c, lang, acqErr, summary)
	}

	absPath, rawBytes, err := readWorkspaceSourceFile(opts.WorkspaceRoot, req.Path, c)
	if err != nil {
		return fail(err.Error(), ResultDetails{Language: lang, Confidence: "degraded", Symbol: req.Symbol})
	}
	content := string(rawBytes)
	pos, posErr := resolveRequestPosition(OpRename, content, req, c)
	if posErr != nil {
		return fail(posErr.Error(), ResultDetails{Language: lang, Confidence: "degraded", Symbol: req.Symbol})
	}

	reqCtx, cancel := context.WithTimeout(ctx, m.opts.RequestTimeout)
	defer cancel()
	det := ResultDetails{Operation: OpRename, Language: lang, Server: cli.Spec().Name, Confidence: "exact", Symbol: req.Symbol}
	edit, err := cli.Rename(reqCtx, absPath, content, pos, strings.TrimSpace(req.NewName))
	if err != nil {
		return ToolResult{Output: fmt.Sprintf(c.errRenameFailedFmt, err), IsError: true, Summary: summary, Details: det}
	}
	if req.Apply {
		msg, modified, err := ApplyWorkspaceEditViaHost(reqCtx, opts.WorkspaceRoot, edit, opts.Committer, opts.Locale)
		if err != nil {
			return ToolResult{Output: fmt.Sprintf(c.errRenameApplyFailedFmt, err), IsError: true, Summary: summary, Details: det}
		}
		det.Count, det.ModifiedFiles = len(modified), modified
		return ToolResult{Output: msg, Summary: summary, Details: det}
	}
	preview, _, totalEdits, err := FormatWorkspaceEditPreview(opts.WorkspaceRoot, edit, opts.Locale)
	if err != nil {
		return ToolResult{Output: fmt.Sprintf(c.errRenamePreviewFailedFmt, err), IsError: true, Summary: summary, Details: det}
	}
	det.Count = totalEdits
	return ToolResult{Output: preview, Summary: summary, Details: det}
}

func readWorkspaceSourceFile(workspaceRoot, rawPath string, c lspCopy) (string, []byte, error) {
	canonRoot := canonicalPath(strings.TrimSpace(workspaceRoot))
	if canonRoot == "" {
		return "", nil, fmt.Errorf("%w: workspace root is required", ErrUnauthorized)
	}
	if realEsc, escaped := checkSymlinkEscape(canonRoot, rawPath); escaped {
		return "", nil, fmt.Errorf("%w: path escapes workspace root (%s)", ErrUnauthorized, realEsc)
	}
	abs := expandAndAbs(canonRoot, rawPath)
	canon := canonicalPath(abs)
	if !withinOrIs(canonRoot, canon) {
		return "", nil, fmt.Errorf("%w: path is outside workspace root: %s", ErrUnauthorized, rawPath)
	}
	if isSecretPath(canon) {
		return "", nil, fmt.Errorf("%w: reading secret file is forbidden: %s", ErrUnauthorized, displayPath(canonRoot, canon))
	}
	raw, ok := readFileBoundedSafe(canon, nil, maxWorkspaceEditFileBytes)
	if !ok {
		if _, err := os.Lstat(canon); err != nil {
			return "", nil, fmt.Errorf(c.errReadFileFailedFmt, err)
		}
		return "", nil, fmt.Errorf(c.errFileNotReadableFmt, displayPath(canonRoot, canon))
	}
	return canon, raw, nil
}

func (m *Manager) handleAcquireDegrade(
	ctx context.Context, op Operation, req ToolRequest, opts ExecuteOptions, c lspCopy, lang Language, acqErr error, summary string,
) ToolResult {
	starting := errors.Is(acqErr, ErrServerStarting)
	missing := errors.Is(acqErr, ErrServerNotFound)
	det := ResultDetails{Operation: op, Language: lang, Confidence: "degraded", Degraded: true, Symbol: req.Symbol}
	if op == OpRename {
		det.DegradeReason = "rename_requires_server"
		msg := fmt.Sprintf(c.errRenameMissingServerFmt, LanguageDisplayName(lang), c.installHint(lang))
		if starting {
			msg = fmt.Sprintf(c.errRenameStartingServerFmt, LanguageDisplayName(lang))
		}
		return ToolResult{Output: msg, IsError: true, Summary: summary, Details: det}
	}

	query := firstNonEmpty(req.Symbol, req.Query)
	if (op == OpReferences || op == OpDefinition || op == OpWorkspaceSymbol) && (missing || starting) && query != "" {
		matches, trunc, searchErr := FallbackTextSearch(ctx, opts.WorkspaceRoot, lang, query, defaultFallbackLimit)
		if searchErr != nil {
			return ToolResult{Output: fmt.Sprintf(c.errFallbackSearchFailedFmt, searchErr), IsError: true, Summary: summary, Details: det}
		}
		det.Confidence, det.Count = "text", len(matches)
		if starting {
			det.DegradeReason = "server_starting"
		} else {
			det.DegradeReason = "server_missing"
		}
		return ToolResult{
			Output:  formatTextFallbackOutput(c, opts.WorkspaceRoot, lang, query, matches, trunc, starting),
			Summary: summary, Details: det,
		}
	}

	if starting {
		det.DegradeReason = "server_starting"
		msg := fmt.Sprintf(c.msgServerColdStartingFmt, LanguageDisplayName(lang))
		return ToolResult{Output: msg, Summary: summary, Details: det}
	}
	det.DegradeReason = "server_unavailable"
	if missing {
		return ToolResult{Output: c.installHint(lang), IsError: true, Summary: summary, Details: det}
	}
	return ToolResult{Output: acqErr.Error(), IsError: true, Summary: summary, Details: det}
}

func (m *Manager) dispatchReadOp(
	ctx context.Context, cli *Client, op Operation, req ToolRequest, opts ExecuteOptions, c lspCopy,
	lang Language, absPath, content string, pos Position, summary string,
) ToolResult {
	canRead := defaultQuietReadFilter(opts.WorkspaceRoot)
	det := ResultDetails{Operation: op, Language: lang, Server: cli.Spec().Name, Confidence: "exact", Symbol: req.Symbol}
	fail := func(err error) ToolResult {
		return ToolResult{Output: fmt.Sprintf(c.errOpFailedFmt, op, err), IsError: true, Summary: summary, Details: det}
	}

	switch op {
	case OpDefinition, OpImplementation:
		var (
			locs []Location
			err  error
		)
		if op == OpDefinition {
			locs, err = cli.Definition(ctx, absPath, content, pos)
		} else {
			locs, err = cli.Implementation(ctx, absPath, content, pos)
		}
		if err != nil {
			return fail(err)
		}
		det.Count = len(locs)
		return ToolResult{Output: formatLocations(c, opts.WorkspaceRoot, string(op), locs, canRead), Summary: summary, Details: det}

	case OpReferences:
		incDecl := req.IncludeDeclaration == nil || *req.IncludeDeclaration
		locs, err := cli.References(ctx, absPath, content, pos, incDecl)
		if err != nil {
			return fail(err)
		}
		det.Count = len(locs)
		return ToolResult{Output: formatLocations(c, opts.WorkspaceRoot, "references", locs, canRead), Summary: summary, Details: det}

	case OpHover:
		h, err := cli.Hover(ctx, absPath, content, pos)
		if err != nil {
			return fail(err)
		}
		text := ""
		if h != nil {
			text = extractMarkupText(h.Contents)
		}
		if text == "" {
			text = c.msgNoHoverInfo
		}
		return ToolResult{Output: text, Summary: summary, Details: det}

	case OpDocumentSymbol:
		tree, flat, err := cli.DocumentSymbol(ctx, absPath, content)
		if err != nil {
			return fail(err)
		}
		out, count := formatDocSymbols(c, displayPath(opts.WorkspaceRoot, absPath), tree, flat)
		det.Count = count
		return ToolResult{Output: out, Summary: summary, Details: det}

	case OpCallHierarchy:
		items, in, out, err := cli.CallHierarchy(ctx, absPath, content, pos, req.Direction)
		if err != nil {
			return fail(err)
		}
		det.Count = len(in) + len(out)
		return ToolResult{Output: formatCallHierarchy(c, opts.WorkspaceRoot, items, in, out), Summary: summary, Details: det}

	case OpDiagnostics:
		_, prevSeq := cli.CachedDiagnostics(absPath)
		if _, err := cli.SyncDocument(ctx, absPath, content, true); err != nil {
			return fail(err)
		}
		diags, _ := cli.WaitDiagnostics(ctx, absPath, prevSeq, m.opts.PostWriteTimeout)
		shown := displayPath(opts.WorkspaceRoot, absPath)
		formatted, _, total := FormatDiagnosticsForFile(shown, diags, false, 50, opts.Locale)
		det.Count = total
		if formatted == "" {
			formatted = fmt.Sprintf(c.msgNoDiagnosticsFmt, shown)
		}
		return ToolResult{Output: formatted, Summary: summary, Details: det}

	default:
		return ToolResult{Output: fmt.Sprintf(c.errUnsupportedOpFmt, op), IsError: true, Summary: summary, Details: det}
	}
}

func (m *Manager) execWorkspaceSymbol(ctx context.Context, req ToolRequest, opts ExecuteOptions, c lspCopy, summary string) ToolResult {
	query := firstNonEmpty(req.Query, req.Symbol)
	if query == "" {
		return ToolResult{
			Output:  c.errWorkspaceSymbolNoQuery,
			IsError: true,
			Summary: summary,
			Details: ResultDetails{Operation: OpWorkspaceSymbol, Confidence: "degraded"},
		}
	}
	lang, ok := inferWorkspaceLanguage(req, opts.WorkspaceRoot)
	if !ok {
		return ToolResult{
			Output:  c.errCannotInferLang,
			IsError: true,
			Summary: summary,
			Details: ResultDetails{Operation: OpWorkspaceSymbol, Confidence: "degraded"},
		}
	}
	cli, err := m.acquireWithPolicy(ctx, opts.WorkspaceRoot, lang, m.opts.AllowProjectBinaries)
	if err != nil {
		return m.handleAcquireDegrade(ctx, OpWorkspaceSymbol, req, opts, c, lang, err, summary)
	}
	reqCtx, cancel := context.WithTimeout(ctx, m.opts.RequestTimeout)
	defer cancel()
	syms, err := cli.WorkspaceSymbol(reqCtx, query)
	det := ResultDetails{Operation: OpWorkspaceSymbol, Language: lang, Server: cli.Spec().Name, Confidence: "exact", Symbol: query, Count: len(syms)}
	if err != nil {
		return ToolResult{Output: fmt.Sprintf(c.errWorkspaceSymbolFailFmt, err), IsError: true, Summary: summary, Details: det}
	}
	return ToolResult{Output: formatWorkspaceSymbols(c, opts.WorkspaceRoot, query, syms), Summary: summary, Details: det}
}
