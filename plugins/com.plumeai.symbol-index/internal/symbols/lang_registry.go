// lang_registry.go 定义其余 10 种语言的正则符号规则（Swift、Ruby、PHP、Scala、Dart、Lua、
// Shell/Bash、SQL、Vue、Svelte）及全局扩展名映射与语言名规范化查询函数。
package symbols

import (
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var (
	allSpecs     []languageSpec
	specByExt    map[string]*languageSpec
	specByID     map[string]*languageSpec
	langAliases  map[string]string
	langIDsOrder []string
)

func init() {
	core := coreLanguageSpecs()
	extra := extraLanguageSpecs(core)
	allSpecs = append(core, extra...)
	specByExt = make(map[string]*languageSpec, 64)
	specByID = make(map[string]*languageSpec, len(allSpecs))
	for i := range allSpecs {
		sp := &allSpecs[i]
		specByID[sp.id] = sp
		langIDsOrder = append(langIDsOrder, sp.id)
		for _, ext := range sp.extensions {
			specByExt[strings.ToLower(ext)] = sp
		}
	}
	sort.Strings(langIDsOrder)
	langAliases = map[string]string{
		"golang": "go",
		"ts":     "typescript",
		"tsx":    "typescript",
		"js":     "javascript",
		"jsx":    "javascript",
		"py":     "python",
		"rs":     "rust",
		"kt":     "kotlin",
		"c++":    "cpp",
		"cxx":    "cpp",
		"cs":     "csharp",
		"c#":     "csharp",
		"rb":     "ruby",
		"bash":   "shell",
		"sh":     "shell",
		"zsh":    "shell",
	}
}

func extraLanguageSpecs(core []languageSpec) []languageSpec {
	var tsRules []patternRule
	for _, c := range core {
		if c.id == "typescript" {
			tsRules = c.rules
			break
		}
	}
	return []languageSpec{
		{
			id:              "swift",
			extensions:      []string{".swift"},
			lineComments:    []string{"//"},
			hasBlockComment: true,
			rules: []patternRule{
				{kind: KindClass, re: regexp.MustCompile(`^\s*(?:(?:public|private|fileprivate|internal|open|final)\s+)*(?:class|actor)\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindStruct, re: regexp.MustCompile(`^\s*(?:(?:public|private|fileprivate|internal)\s+)?struct\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindEnum, re: regexp.MustCompile(`^\s*(?:(?:public|private|fileprivate|internal|indirect)\s+)*enum\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindInterface, re: regexp.MustCompile(`^\s*(?:(?:public|private|fileprivate|internal)\s+)?protocol\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindType, re: regexp.MustCompile(`^\s*(?:(?:public|private|fileprivate|internal)\s+)?typealias\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindFunc, re: regexp.MustCompile(`^\s*(?:(?:public|private|fileprivate|internal|open|static|class|override|mutating|nonmutating|final)\s+)*func\s+([A-Za-z_]\w*)`), nameGroup: 1},
			},
		},
		{
			id:           "ruby",
			extensions:   []string{".rb"},
			lineComments: []string{"#"},
			rules: []patternRule{
				{kind: KindClass, re: regexp.MustCompile(`^\s*class\s+([A-Za-z_][\w:]*)`), nameGroup: 1},
				{kind: KindModule, re: regexp.MustCompile(`^\s*module\s+([A-Za-z_][\w:]*)`), nameGroup: 1},
				{kind: KindFunc, re: regexp.MustCompile(`^\s*def\s+(?:self\.)?([A-Za-z_]\w*[!?=]?)`), nameGroup: 1},
				{kind: KindConst, re: regexp.MustCompile(`^\s*([A-Z][A-Z0-9_]{1,})\s*=`), nameGroup: 1},
			},
		},
		{
			id:              "php",
			extensions:      []string{".php"},
			lineComments:    []string{"//", "#"},
			hasBlockComment: true,
			rules: []patternRule{
				{kind: KindClass, re: regexp.MustCompile(`^\s*(?:(?:abstract|final|readonly)\s+)*class\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindInterface, re: regexp.MustCompile(`^\s*interface\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindTrait, re: regexp.MustCompile(`^\s*trait\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindEnum, re: regexp.MustCompile(`^\s*enum\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindFunc, re: regexp.MustCompile(`^\s*(?:(?:public|private|protected|static|final|abstract)\s+)*function\s+&?\s*([A-Za-z_]\w*)\s*\(`), nameGroup: 1},
				{kind: KindConst, re: regexp.MustCompile(`^\s*(?:(?:public|private|protected)\s+)?const\s+([A-Za-z_]\w*)\s*=`), nameGroup: 1},
			},
		},
		{
			id:              "scala",
			extensions:      []string{".scala", ".sc"},
			lineComments:    []string{"//"},
			hasBlockComment: true,
			rules: []patternRule{
				{kind: KindClass, re: regexp.MustCompile(`^\s*(?:(?:sealed|abstract|final|case|open|implicit)\s+)*(?:class|object)\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindTrait, re: regexp.MustCompile(`^\s*(?:sealed\s+)?trait\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindEnum, re: regexp.MustCompile(`^\s*enum\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindFunc, re: regexp.MustCompile(`^\s*(?:(?:override|private|protected|final|inline|implicit)\s+)*def\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindType, re: regexp.MustCompile(`^\s*(?:opaque\s+)?type\s+([A-Za-z_]\w*)`), nameGroup: 1},
			},
		},
		{
			id:              "dart",
			extensions:      []string{".dart"},
			lineComments:    []string{"//"},
			hasBlockComment: true,
			rules: []patternRule{
				{kind: KindClass, re: regexp.MustCompile(`^\s*(?:(?:abstract|base|final|interface|sealed)\s+)*class\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindTrait, re: regexp.MustCompile(`^\s*(?:base\s+)?(?:mixin|extension)\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindEnum, re: regexp.MustCompile(`^\s*enum\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindType, re: regexp.MustCompile(`^\s*typedef\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindConst, re: regexp.MustCompile(`^\s*(?:static\s+)?const\s+(?:[\w<>?]+\s+)?([A-Za-z_]\w*)\s*=`), nameGroup: 1},
				{kind: KindFunc, re: regexp.MustCompile(`^(?:Future<[^>]+>|Stream<[^>]+>|void|int|double|bool|String|[A-Z]\w*(?:<[^>]+>)?)\??\s+([a-zA-Z_]\w*)\s*(?:<[^>]+>)?\s*\(`), nameGroup: 1},
			},
		},
		{
			id:           "lua",
			extensions:   []string{".lua"},
			lineComments: []string{"--"},
			rules: []patternRule{
				{kind: KindMethod, re: regexp.MustCompile(`^\s*(?:local\s+)?function\s+([A-Za-z_]\w*)[.:]([A-Za-z_]\w*)\s*\(`), nameGroup: 2, containerGroup: 1},
				{kind: KindFunc, re: regexp.MustCompile(`^\s*(?:local\s+)?function\s+([A-Za-z_]\w*)\s*\(`), nameGroup: 1},
				{kind: KindMethod, re: regexp.MustCompile(`^\s*([A-Za-z_]\w*)\.([A-Za-z_]\w*)\s*=\s*function\s*\(`), nameGroup: 2, containerGroup: 1},
			},
		},
		{
			id:           "shell",
			extensions:   []string{".sh", ".bash", ".zsh"},
			lineComments: []string{"#"},
			rules: []patternRule{
				{kind: KindFunc, re: regexp.MustCompile(`^\s*function\s+([A-Za-z_][\w-]*)\s*(?:\(\s*\))?\s*\{?`), nameGroup: 1},
				{kind: KindFunc, re: regexp.MustCompile(`^\s*([A-Za-z_][\w-]*)\s*\(\s*\)\s*\{`), nameGroup: 1},
				{kind: KindConst, re: regexp.MustCompile(`^\s*(?:export\s+)?readonly\s+([A-Za-z_]\w*)=`), nameGroup: 1},
			},
		},
		{
			id:              "sql",
			extensions:      []string{".sql"},
			lineComments:    []string{"--"},
			hasBlockComment: true,
			rules: []patternRule{
				{kind: KindTable, re: regexp.MustCompile(`(?i)^\s*create\s+(?:or\s+replace\s+)?(?:temp(?:orary)?\s+)?(?:materialized\s+)?(?:table|view)\s+(?:if\s+not\s+exists\s+)?(?:[\w"` + "`" + `]+\.)?["` + "`" + `]?([A-Za-z_]\w*)["` + "`" + `]?`), nameGroup: 1},
				{kind: KindFunc, re: regexp.MustCompile(`(?i)^\s*create\s+(?:or\s+replace\s+)?(?:function|procedure)\s+(?:[\w"` + "`" + `]+\.)?["` + "`" + `]?([A-Za-z_]\w*)["` + "`" + `]?`), nameGroup: 1},
				{kind: KindType, re: regexp.MustCompile(`(?i)^\s*create\s+(?:or\s+replace\s+)?type\s+(?:[\w"` + "`" + `]+\.)?["` + "`" + `]?([A-Za-z_]\w*)["` + "`" + `]?`), nameGroup: 1},
			},
		},
		{
			id:              "vue",
			extensions:      []string{".vue"},
			lineComments:    []string{"//"},
			hasBlockComment: true,
			scriptEmbedded:  true,
			rules:           tsRules,
		},
		{
			id:              "svelte",
			extensions:      []string{".svelte"},
			lineComments:    []string{"//"},
			hasBlockComment: true,
			scriptEmbedded:  true,
			rules:           tsRules,
		},
	}
}

// SupportedLanguages 按字母序返回全部受支持的语言 ID（共 20 种）。
func SupportedLanguages() []string {
	out := make([]string, len(langIDsOrder))
	copy(out, langIDsOrder)
	return out
}

// NormalizeLanguage 规范化用户/模型传入的语言名或别名。
func NormalizeLanguage(raw string) string {
	low := strings.ToLower(strings.TrimSpace(raw))
	if low == "" {
		return ""
	}
	if mapped, ok := langAliases[low]; ok {
		return mapped
	}
	return low
}

// LanguageForFile 根据文件路径扩展名返回对应语言 ID，不支持时返回空串。
func LanguageForFile(path string) string {
	ext := strings.ToLower(filepath.Ext(path))
	if sp, ok := specByExt[ext]; ok {
		return sp.id
	}
	return ""
}

func specForFile(path string) *languageSpec {
	ext := strings.ToLower(filepath.Ext(path))
	return specByExt[ext]
}
