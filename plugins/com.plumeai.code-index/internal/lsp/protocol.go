// protocol.go 定义插件身份常量、默认超时、哨兵错误、LSP 3.17 协议类型、file:// URI 与 UTF-16 偏移转换。
package lsp

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	// PluginID 是本插件在官方市场与宿主清单中的唯一反向域名标识。
	PluginID = "com.plumeai.lsp"
	// DefaultVersion 与 manifest.json 保持一致，供 hello 握手与市场校验门禁核验。
	DefaultVersion = "0.1.0"
	// SettingsSlotID 是设置页 TSX 槽位标识。
	SettingsSlotID = "settings"
	// ReadToolName 是暴露给模型的只读语义查询工具名。
	ReadToolName = "lsp"
	// RenameToolName 是暴露给模型的写操作跨文件语义重命名工具名。
	RenameToolName = "lsp_rename"
)

// DefaultIdleTimeout 等常量定义语言服务器空闲回收、启动与单次请求的默认超时配置。
const (
	DefaultIdleTimeout       = 10 * time.Minute
	DefaultIdleCheckInterval = 30 * time.Second
	DefaultStartupTimeout    = 8 * time.Second
	DefaultRequestTimeout    = 15 * time.Second
	DefaultShutdownTimeout   = 1500 * time.Millisecond
	DefaultPostWriteTimeout  = 2 * time.Second
	MaxPostWriteErrors       = 10
)

// ErrUnsupportedLanguage 等哨兵错误标识语言服务器探测、启动或重命名阶段的典型失败。
var (
	ErrUnsupportedLanguage  = errors.New("unsupported language for LSP")
	ErrServerNotFound       = errors.New("language server not found")
	ErrServerStarting       = errors.New("language server is still starting")
	ErrRenameRequiresServer = errors.New("rename requires an active language server")
	ErrClosed               = errors.New("lsp manager closed")
	ErrUnauthorized         = errors.New("permission denied")
)

// DiagnosticSeverity 对应 LSP 协议 DiagnosticSeverity（1=Error, 2=Warning, 3=Info, 4=Hint）。
type DiagnosticSeverity int

// SeverityError 至 SeverityHint 对应 LSP 协议 1–4 级标准诊断严重度枚举。
const (
	SeverityError   DiagnosticSeverity = 1
	SeverityWarning DiagnosticSeverity = 2
	SeverityInfo    DiagnosticSeverity = 3
	SeverityHint    DiagnosticSeverity = 4
)

// String 返回诊断级别的可读英文标签。
func (s DiagnosticSeverity) String() string {
	switch s {
	case SeverityError:
		return "error"
	case SeverityWarning:
		return "warning"
	case SeverityInfo:
		return "info"
	case SeverityHint:
		return "hint"
	default:
		return "unknown"
	}
}

// Position 为 LSP 0-based 行号与 UTF-16 代码单元列号。
type Position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

// Range 表示文档中的半开文本区间 [Start, End)。
type Range struct {
	Start Position `json:"start"`
	End   Position `json:"end"`
}

// Location 表示特定文档 URI 中的一个位置区间。
type Location struct {
	URI   string `json:"uri"`
	Range Range  `json:"range"`
}

// LocationLink 兼容 LSP 3.14+ 返回的跳转目标链接格式。
type LocationLink struct {
	OriginSelectionRange *Range `json:"originSelectionRange,omitempty"`
	TargetURI            string `json:"targetUri"`
	TargetRange          Range  `json:"targetRange"`
	TargetSelectionRange Range  `json:"targetSelectionRange"`
}

// Diagnostic 表示语言服务器通过 publishDiagnostics 推送的单条诊断信息。
type Diagnostic struct {
	Range    Range              `json:"range"`
	Severity DiagnosticSeverity `json:"severity,omitempty"`
	Code     any                `json:"code,omitempty"`
	Source   string             `json:"source,omitempty"`
	Message  string             `json:"message"`
}

// PublishDiagnosticsParams 为服务端主动推送的 textDocument/publishDiagnostics 载荷。
type PublishDiagnosticsParams struct {
	URI         string       `json:"uri"`
	Version     *int         `json:"version,omitempty"`
	Diagnostics []Diagnostic `json:"diagnostics"`
}

// TextDocumentIdentifier 标识一个文档 URI。
type TextDocumentIdentifier struct {
	URI string `json:"uri"`
}

// VersionedTextDocumentIdentifier 标识带版本号的文档。
type VersionedTextDocumentIdentifier struct {
	URI     string `json:"uri"`
	Version int    `json:"version"`
}

// TextDocumentItem 用于 textDocument/didOpen 推送初始全文。
type TextDocumentItem struct {
	URI        string `json:"uri"`
	LanguageID string `json:"languageId"`
	Version    int    `json:"version"`
	Text       string `json:"text"`
}

// TextDocumentPositionParams 为定位类请求的通用入参。
type TextDocumentPositionParams struct {
	TextDocument TextDocumentIdentifier `json:"textDocument"`
	Position     Position               `json:"position"`
}

// ReferenceContext 控制 textDocument/references 是否包含符号声明本身。
type ReferenceContext struct {
	IncludeDeclaration bool `json:"includeDeclaration"`
}

// ReferenceParams 为 textDocument/references 请求入参。
type ReferenceParams struct {
	TextDocument TextDocumentIdentifier `json:"textDocument"`
	Position     Position               `json:"position"`
	Context      ReferenceContext       `json:"context"`
}

// RenameParams 为 textDocument/rename 请求入参。
type RenameParams struct {
	TextDocument TextDocumentIdentifier `json:"textDocument"`
	Position     Position               `json:"position"`
	NewName      string                 `json:"newName"`
}

// Hover 为 textDocument/hover 响应结构。
type Hover struct {
	Contents json.RawMessage `json:"contents"`
	Range    *Range          `json:"range,omitempty"`
}

// DocumentSymbol 为层级化的文档符号结构。
type DocumentSymbol struct {
	Name           string           `json:"name"`
	Detail         string           `json:"detail,omitempty"`
	Kind           int              `json:"kind"`
	Range          Range            `json:"range"`
	SelectionRange Range            `json:"selectionRange"`
	Children       []DocumentSymbol `json:"children,omitempty"`
}

// SymbolInformation 为平铺式的文档/工作区符号结构。
type SymbolInformation struct {
	Name          string   `json:"name"`
	Kind          int      `json:"kind"`
	Location      Location `json:"location"`
	ContainerName string   `json:"containerName,omitempty"`
}

// CallHierarchyItem 描述调用层级中的单个函数或方法节点。
type CallHierarchyItem struct {
	Name           string          `json:"name"`
	Kind           int             `json:"kind"`
	Detail         string          `json:"detail,omitempty"`
	URI            string          `json:"uri"`
	Range          Range           `json:"range"`
	SelectionRange Range           `json:"selectionRange"`
	Data           json.RawMessage `json:"data,omitempty"`
}

// CallHierarchyIncomingCall 表示上游调用者条目。
type CallHierarchyIncomingCall struct {
	From       CallHierarchyItem `json:"from"`
	FromRanges []Range           `json:"fromRanges"`
}

// CallHierarchyOutgoingCall 表示下游被调目标条目。
type CallHierarchyOutgoingCall struct {
	To         CallHierarchyItem `json:"to"`
	FromRanges []Range           `json:"fromRanges"`
}

// TextEdit 描述对文档指定区间的文本替换。
type TextEdit struct {
	Range   Range  `json:"range"`
	NewText string `json:"newText"`
}

// TextDocumentEdit 描述面向单个文档的一组编辑操作。
type TextDocumentEdit struct {
	TextDocument struct {
		URI     string `json:"uri"`
		Version *int   `json:"version,omitempty"`
	} `json:"textDocument"`
	Edits []TextEdit `json:"edits"`
}

// WorkspaceEdit 描述跨文件重命名等操作产生的多文件文本改动集合。
type WorkspaceEdit struct {
	Changes         map[string][]TextEdit `json:"changes,omitempty"`
	DocumentChanges []json.RawMessage     `json:"documentChanges,omitempty"`
}

// ProjectChoice 描述宿主登记的可切换项目工作区。
type ProjectChoice struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	RootPath string `json:"rootPath"`
}

// FileURI 将本地绝对路径转换为标准 RFC 8089 file:// URI（兼容 Unix 与 Windows 盘符路径）。
func FileURI(absPath string) string { return fileURIForOS(absPath, runtime.GOOS) }

func fileURIForOS(absPath, goos string) string {
	clean := filepath.Clean(absPath)
	slash := filepath.ToSlash(clean)
	if goos == "windows" || isWindowsDrivePath(slash) {
		slash = strings.ReplaceAll(clean, `\`, "/")
		if !strings.HasPrefix(slash, "/") {
			slash = "/" + slash
		}
	} else if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	return (&url.URL{Scheme: "file", Path: slash}).String()
}

// URIToPath 将 file:// URI 还原为本地文件系统路径（兼容 Windows 盘符与百分号转义）。
func URIToPath(rawURI string) (string, error) { return uriToPathForOS(rawURI, runtime.GOOS) }

func uriToPathForOS(rawURI, goos string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(rawURI))
	if err != nil {
		return "", fmt.Errorf("invalid URI %q: %w", rawURI, err)
	}
	if u.Scheme != "file" {
		return "", fmt.Errorf("unsupported URI scheme %q", u.Scheme)
	}
	p := u.Path
	if u.Host != "" && u.Host != "localhost" {
		p = "//" + u.Host + p
	}
	if len(p) >= 3 && p[0] == '/' && isASCIIAlpha(p[1]) && p[2] == ':' && (goos == "windows" || isWindowsDrivePath(p[1:])) {
		p = strings.ToUpper(p[1:2]) + p[2:]
	}
	if goos == "windows" {
		return filepath.Clean(strings.ReplaceAll(p, "/", `\`)), nil
	}
	return filepath.Clean(filepath.FromSlash(p)), nil
}

func isWindowsDrivePath(s string) bool { return len(s) >= 2 && isASCIIAlpha(s[0]) && s[1] == ':' }
func isASCIIAlpha(b byte) bool         { return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') }

// PositionToOffset 将 LSP 0-based (line, UTF-16 character) 位置转换为 UTF-8 字节偏移量。
func PositionToOffset(text string, pos Position) int {
	if pos.Line < 0 {
		return 0
	}
	line, lineStart := 0, 0
	for i := 0; i < len(text) && line < pos.Line; i++ {
		if text[i] == '\n' {
			line++
			lineStart = i + 1
		}
	}
	if line < pos.Line {
		return len(text)
	}
	lineEnd := len(text)
	if nl := strings.IndexByte(text[lineStart:], '\n'); nl >= 0 {
		lineEnd = lineStart + nl
	}
	if lineEnd > lineStart && text[lineEnd-1] == '\r' {
		lineEnd--
	}
	if pos.Character <= 0 {
		return lineStart
	}
	units, idx := 0, lineStart
	for idx < lineEnd && units < pos.Character {
		r, size := utf8.DecodeRuneInString(text[idx:lineEnd])
		if size <= 0 {
			break
		}
		if r >= 0x10000 {
			units += 2
		} else {
			units++
		}
		idx += size
	}
	return idx
}

// OffsetToPosition 将 UTF-8 字节偏移量转换为 LSP 0-based (line, UTF-16 character) 位置。
func OffsetToPosition(text string, offset int) Position {
	offset = min(max(offset, 0), len(text))
	line, lineStart := 0, 0
	for i := 0; i < offset; i++ {
		if text[i] == '\n' {
			line++
			lineStart = i + 1
		}
	}
	units := 0
	for i := lineStart; i < offset; {
		r, size := utf8.DecodeRuneInString(text[i:offset])
		if size <= 0 || (r == '\r' && i+1 == offset) {
			break
		}
		if r1, r2 := utf16.EncodeRune(r); r1 != utf8.RuneError && r2 != utf8.RuneError {
			units += 2
		} else {
			units++
		}
		i += size
	}
	return Position{Line: line, Character: units}
}

// SymbolKindName 将 LSP SymbolKind 数值映射为简短易读类型名。
func SymbolKindName(kind int) string {
	names := [...]string{
		"", "file", "module", "namespace", "package", "class", "method",
		"property", "field", "constructor", "enum", "interface", "function",
		"variable", "constant", "string", "number", "boolean", "array",
		"object", "key", "null", "enumMember", "struct", "event",
		"operator", "typeParameter",
	}
	if kind >= 1 && kind < len(names) {
		return names[kind]
	}
	return "symbol"
}

func extractMarkupText(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var plain string
	if json.Unmarshal(raw, &plain) == nil {
		return strings.TrimSpace(plain)
	}
	var obj struct {
		Kind     string `json:"kind"`
		Language string `json:"language"`
		Value    string `json:"value"`
	}
	if json.Unmarshal(raw, &obj) == nil && obj.Value != "" {
		if obj.Language != "" {
			return fmt.Sprintf("```%s\n%s\n```", obj.Language, strings.TrimSpace(obj.Value))
		}
		return strings.TrimSpace(obj.Value)
	}
	var arr []json.RawMessage
	if json.Unmarshal(raw, &arr) == nil {
		var parts []string
		for _, item := range arr {
			if s := extractMarkupText(item); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, "\n\n")
	}
	return ""
}
