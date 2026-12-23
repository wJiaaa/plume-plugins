// types.go 定义符号类别、符号条目、工作区索引统计、查询参数、命中结果与项目选项结构。
package symbols

import (
	"strings"
	"time"
)

// Clock 抽象时间源，测试中可注入可控时钟以确定性验证缓存过期。
type Clock func() time.Time

// SymbolKind 标识代码符号的语义类别。
type SymbolKind string

const (
	KindFunc      SymbolKind = "func"
	KindMethod    SymbolKind = "method"
	KindClass     SymbolKind = "class"
	KindStruct    SymbolKind = "struct"
	KindInterface SymbolKind = "interface"
	KindType      SymbolKind = "type"
	KindEnum      SymbolKind = "enum"
	KindConst     SymbolKind = "const"
	KindVar       SymbolKind = "var"
	KindTrait     SymbolKind = "trait"
	KindModule    SymbolKind = "module"
	KindTable     SymbolKind = "table"
)

// NormalizeKind 规范化用户或模型传入的符号类别别名。
func NormalizeKind(raw string) SymbolKind {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "all":
		return ""
	case "func", "function", "fn", "def", "fun", "procedure":
		return KindFunc
	case "method", "member":
		return KindMethod
	case "class", "record", "object", "actor":
		return KindClass
	case "struct", "union":
		return KindStruct
	case "interface", "protocol":
		return KindInterface
	case "type", "typealias", "typedef", "alias":
		return KindType
	case "enum":
		return KindEnum
	case "const", "constant", "macro", "define":
		return KindConst
	case "var", "variable", "let", "val":
		return KindVar
	case "trait", "mixin", "impl", "extension":
		return KindTrait
	case "module", "mod", "namespace", "package":
		return KindModule
	case "table", "view", "index", "trigger":
		return KindTable
	default:
		return SymbolKind(strings.ToLower(strings.TrimSpace(raw)))
	}
}

// Symbol 表示从源码文件中提取出的一条定义符号。
type Symbol struct {
	Name      string     `json:"name"`
	Kind      SymbolKind `json:"kind"`
	Language  string     `json:"language"`
	File      string     `json:"file"`
	Line      int        `json:"line"`
	Container string     `json:"container,omitempty"`
	Signature string     `json:"signature,omitempty"`
}

// IndexStats 汇总单个工作区索引构建的统计指标与语言分布。
type IndexStats struct {
	WorkspaceRoot string         `json:"workspaceRoot"`
	FileCount     int            `json:"fileCount"`
	SkippedLarge  int            `json:"skippedLarge"`
	SkippedBinary int            `json:"skippedBinary"`
	SymbolCount   int            `json:"symbolCount"`
	IndexBytes    int64          `json:"indexBytes"`
	Truncated     bool           `json:"truncated"`
	BuiltAt       time.Time      `json:"builtAt"`
	BuildDuration time.Duration  `json:"buildDuration"`
	ByLanguage    map[string]int `json:"byLanguage"`
	CacheHit      bool           `json:"cacheHit"`
}

// Clone 深拷贝统计信息，避免调用方修改 ByLanguage 引发并发竞态。
func (s IndexStats) Clone() IndexStats {
	out := s
	if s.ByLanguage != nil {
		out.ByLanguage = make(map[string]int, len(s.ByLanguage))
		for k, v := range s.ByLanguage {
			out.ByLanguage[k] = v
		}
	}
	return out
}

// WorkspaceIndex 保存单个工作区的完整符号快照与统计信息。
type WorkspaceIndex struct {
	Root    string     `json:"root"`
	Symbols []Symbol   `json:"symbols"`
	Stats   IndexStats `json:"stats"`
}

// QueryOptions 控制符号检索与过滤行为。
type QueryOptions struct {
	Query       string
	Exact       bool
	Language    string
	Kind        string
	PathPrefix  string
	Limit       int
	Interactive bool
}

// SearchHit 表示单条带相关性分值的命中符号。
type SearchHit struct {
	Symbol Symbol `json:"symbol"`
	Rank   int    `json:"rank"`
}

// SearchResult 汇总一次符号检索的命中列表与索引上下文。
type SearchResult struct {
	Query        string      `json:"query"`
	Hits         []SearchHit `json:"hits"`
	TotalMatches int         `json:"totalMatches"`
	Truncated    bool        `json:"truncated"`
	Stats        IndexStats  `json:"stats"`
}

// ProjectChoice 描述宿主登记的可切换项目工作区。
type ProjectChoice struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	RootPath string `json:"rootPath"`
}
