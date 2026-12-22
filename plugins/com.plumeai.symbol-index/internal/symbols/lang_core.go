// lang_core.go 定义核心主流语言的正则符号提取规则：
// Go、TypeScript/TSX、JavaScript/JSX、Python、Rust、Java、Kotlin、C、C++、C#。
package symbols

import "regexp"

type patternRule struct {
	kind           SymbolKind
	re             *regexp.Regexp
	nameGroup      int
	containerGroup int
}

type languageSpec struct {
	id              string
	extensions      []string
	lineComments    []string
	hasBlockComment bool
	scriptEmbedded  bool
	pythonIndent    bool
	rules           []patternRule
}

func coreLanguageSpecs() []languageSpec {
	tsJSRules := []patternRule{
		{kind: KindFunc, re: regexp.MustCompile(`^\s*(?:export\s+)?(?:default\s+)?(?:declare\s+)?(?:async\s+)?function\s*\*?\s*([A-Za-z_$][\w$]*)`), nameGroup: 1},
		{kind: KindClass, re: regexp.MustCompile(`^\s*(?:export\s+)?(?:default\s+)?(?:declare\s+)?(?:abstract\s+)?class\s+([A-Za-z_$][\w$]*)`), nameGroup: 1},
		{kind: KindInterface, re: regexp.MustCompile(`^\s*(?:export\s+)?(?:declare\s+)?interface\s+([A-Za-z_$][\w$]*)`), nameGroup: 1},
		{kind: KindType, re: regexp.MustCompile(`^\s*(?:export\s+)?(?:declare\s+)?type\s+([A-Za-z_$][\w$]*)\s*(?:<[^>]*>)?\s*=`), nameGroup: 1},
		{kind: KindEnum, re: regexp.MustCompile(`^\s*(?:export\s+)?(?:declare\s+)?(?:const\s+)?enum\s+([A-Za-z_$][\w$]*)`), nameGroup: 1},
		{kind: KindFunc, re: regexp.MustCompile(`^\s*(?:export\s+)?const\s+([A-Za-z_$][\w$]*)\s*(?::[^=]+)?=\s*(?:async\s+)?(?:\([^)]*\)|[A-Za-z_$][\w$]*)\s*=>`), nameGroup: 1},
		{kind: KindConst, re: regexp.MustCompile(`^\s*export\s+(?:const|let|var)\s+([A-Za-z_$][\w$]*)\s*(?::|=)`), nameGroup: 1},
		{kind: KindConst, re: regexp.MustCompile(`^const\s+([A-Z][A-Z0-9_]{1,})\s*(?::|=)`), nameGroup: 1},
		{kind: KindMethod, re: regexp.MustCompile(`^\s+(?:public|private|protected|static|readonly|override|abstract|async|get|set)\s+(?:(?:public|private|protected|static|async)\s+)*([A-Za-z_$][\w$]*)\s*(?:<[^>]*>)?\s*\(`), nameGroup: 1},
	}

	cHeaderRules := []patternRule{
		{kind: KindStruct, re: regexp.MustCompile(`^\s*(?:typedef\s+)?struct\s+([A-Za-z_]\w*)\s*\{?`), nameGroup: 1},
		{kind: KindEnum, re: regexp.MustCompile(`^\s*(?:typedef\s+)?enum\s+([A-Za-z_]\w*)\s*\{?`), nameGroup: 1},
		{kind: KindStruct, re: regexp.MustCompile(`^\s*(?:typedef\s+)?union\s+([A-Za-z_]\w*)\s*\{?`), nameGroup: 1},
		{kind: KindType, re: regexp.MustCompile(`^\s*typedef\s+.+?\b([A-Za-z_]\w*)\s*;`), nameGroup: 1},
		{kind: KindConst, re: regexp.MustCompile(`^\s*#\s*define\s+([A-Za-z_]\w*)`), nameGroup: 1},
		{kind: KindFunc, re: regexp.MustCompile(`^(?:static\s+|inline\s+|extern\s+)*[A-Za-z_][\w\s\*]+?\s+\*?([A-Za-z_]\w*)\s*\([^;]*\)\s*\{?\s*$`), nameGroup: 1},
	}

	return []languageSpec{
		{
			id:              "go",
			extensions:      []string{".go"},
			lineComments:    []string{"//"},
			hasBlockComment: true,
			rules: []patternRule{
				{kind: KindMethod, re: regexp.MustCompile(`^func\s*\(\s*(?:\w+\s+)?\*?([A-Za-z_]\w*)(?:\[[^\]]+\])?\s*\)\s*([A-Za-z_]\w*)\s*(?:\[[^\]]+\])?\s*\(`), nameGroup: 2, containerGroup: 1},
				{kind: KindFunc, re: regexp.MustCompile(`^func\s+([A-Za-z_]\w*)\s*(?:\[[^\]]+\])?\s*\(`), nameGroup: 1},
				{kind: KindStruct, re: regexp.MustCompile(`^type\s+([A-Za-z_]\w*)(?:\[[^\]]+\])?\s+struct\b`), nameGroup: 1},
				{kind: KindInterface, re: regexp.MustCompile(`^type\s+([A-Za-z_]\w*)(?:\[[^\]]+\])?\s+interface\b`), nameGroup: 1},
				{kind: KindType, re: regexp.MustCompile(`^type\s+([A-Za-z_]\w*)(?:\[[^\]]+\])?\s+=?\s*\S`), nameGroup: 1},
				{kind: KindConst, re: regexp.MustCompile(`^const\s+([A-Za-z_]\w*)\b`), nameGroup: 1},
				{kind: KindVar, re: regexp.MustCompile(`^var\s+([A-Za-z_]\w*)\b`), nameGroup: 1},
			},
		},
		{
			id:              "typescript",
			extensions:      []string{".ts", ".tsx", ".mts", ".cts"},
			lineComments:    []string{"//"},
			hasBlockComment: true,
			rules:           tsJSRules,
		},
		{
			id:              "javascript",
			extensions:      []string{".js", ".jsx", ".mjs", ".cjs"},
			lineComments:    []string{"//"},
			hasBlockComment: true,
			rules:           tsJSRules,
		},
		{
			id:           "python",
			extensions:   []string{".py", ".pyi"},
			lineComments: []string{"#"},
			pythonIndent: true,
			rules: []patternRule{
				{kind: KindClass, re: regexp.MustCompile(`^\s*class\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindFunc, re: regexp.MustCompile(`^\s*(?:async\s+)?def\s+([A-Za-z_]\w*)\s*\(`), nameGroup: 1},
				{kind: KindConst, re: regexp.MustCompile(`^([A-Z][A-Z0-9_]{1,})\s*(?::[^=]+)?=`), nameGroup: 1},
			},
		},
		{
			id:              "rust",
			extensions:      []string{".rs"},
			lineComments:    []string{"//"},
			hasBlockComment: true,
			rules: []patternRule{
				{kind: KindFunc, re: regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:default\s+)?(?:const\s+)?(?:async\s+)?(?:unsafe\s+)?(?:extern\s+"[^"]*"\s+)?fn\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindStruct, re: regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?struct\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindEnum, re: regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?enum\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindTrait, re: regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:unsafe\s+)?trait\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindType, re: regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?type\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindConst, re: regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:const|static)\s+(?:mut\s+)?([A-Za-z_]\w*)\s*:`), nameGroup: 1},
				{kind: KindModule, re: regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?mod\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindConst, re: regexp.MustCompile(`^\s*macro_rules!\s+([A-Za-z_]\w*)`), nameGroup: 1},
			},
		},
		{
			id:              "java",
			extensions:      []string{".java"},
			lineComments:    []string{"//"},
			hasBlockComment: true,
			rules: []patternRule{
				{kind: KindClass, re: regexp.MustCompile(`^\s*(?:public|private|protected)?\s*(?:abstract|final|static|sealed|non-sealed)?\s*(?:class|record)\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindInterface, re: regexp.MustCompile(`^\s*(?:public|private|protected)?\s*(?:sealed|non-sealed)?\s*@?interface\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindEnum, re: regexp.MustCompile(`^\s*(?:public|private|protected)?\s*enum\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindConst, re: regexp.MustCompile(`^\s*(?:public|private|protected)?\s*static\s+final\s+[\w<>\[\], ?]+\s+([A-Z][A-Z0-9_]*)\s*=`), nameGroup: 1},
				{kind: KindMethod, re: regexp.MustCompile(`^\s*(?:public|private|protected)\s+(?:(?:static|final|synchronized|abstract|default|native)\s+)*(?:<[^>]+>\s+)?[\w<>\[\], ?]+\s+([A-Za-z_]\w*)\s*\(`), nameGroup: 1},
			},
		},
		{
			id:              "kotlin",
			extensions:      []string{".kt", ".kts"},
			lineComments:    []string{"//"},
			hasBlockComment: true,
			rules: []patternRule{
				{kind: KindEnum, re: regexp.MustCompile(`^\s*(?:(?:public|private|protected|internal)\s+)?enum\s+class\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindClass, re: regexp.MustCompile(`^\s*(?:(?:public|private|protected|internal|data|sealed|open|abstract|inner|value|annotation)\s+)*(?:class|object)\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindInterface, re: regexp.MustCompile(`^\s*(?:(?:public|private|protected|internal|fun|sealed)\s+)*interface\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindType, re: regexp.MustCompile(`^\s*(?:(?:public|private|protected|internal)\s+)?typealias\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindConst, re: regexp.MustCompile(`^\s*(?:(?:public|private|protected|internal)\s+)?const\s+val\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindFunc, re: regexp.MustCompile(`^\s*(?:(?:public|private|protected|internal|override|suspend|inline|operator|infix|tailrec|open|abstract|final)\s+)*fun\s+(?:<[^>]+>\s+)?(?:[\w.<>?]+\.)?([A-Za-z_]\w*)\s*\(`), nameGroup: 1},
			},
		},
		{
			id:              "c",
			extensions:      []string{".c", ".h"},
			lineComments:    []string{"//"},
			hasBlockComment: true,
			rules:           cHeaderRules,
		},
		{
			id:              "cpp",
			extensions:      []string{".cpp", ".cc", ".cxx", ".hpp", ".hh", ".hxx"},
			lineComments:    []string{"//"},
			hasBlockComment: true,
			rules: append([]patternRule{
				{kind: KindClass, re: regexp.MustCompile(`^\s*(?:template\s*<[^>]*>\s*)?class\s+(?:[A-Z0-9_]+\s+)?([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindModule, re: regexp.MustCompile(`^\s*namespace\s+([A-Za-z_][\w:]*)`), nameGroup: 1},
				{kind: KindType, re: regexp.MustCompile(`^\s*using\s+([A-Za-z_]\w*)\s*=`), nameGroup: 1},
				{kind: KindMethod, re: regexp.MustCompile(`^\s*(?:virtual\s+|static\s+|inline\s+|constexpr\s+)*[\w:<>\*& ]+?\b([A-Za-z_]\w*)::([A-Za-z_~]\w*)\s*\(`), nameGroup: 2, containerGroup: 1},
			}, cHeaderRules...),
		},
		{
			id:              "csharp",
			extensions:      []string{".cs"},
			lineComments:    []string{"//"},
			hasBlockComment: true,
			rules: []patternRule{
				{kind: KindModule, re: regexp.MustCompile(`^\s*namespace\s+([A-Za-z_][\w.]*)`), nameGroup: 1},
				{kind: KindClass, re: regexp.MustCompile(`^\s*(?:(?:public|private|protected|internal|static|abstract|sealed|partial)\s+)*(?:class|record)\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindStruct, re: regexp.MustCompile(`^\s*(?:(?:public|private|protected|internal|readonly|ref|partial)\s+)*struct\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindInterface, re: regexp.MustCompile(`^\s*(?:(?:public|private|protected|internal|partial)\s+)*interface\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindEnum, re: regexp.MustCompile(`^\s*(?:(?:public|private|protected|internal)\s+)*enum\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindConst, re: regexp.MustCompile(`^\s*(?:(?:public|private|protected|internal)\s+)?const\s+[\w<>\[\]?]+\s+([A-Za-z_]\w*)`), nameGroup: 1},
				{kind: KindMethod, re: regexp.MustCompile(`^\s*(?:public|private|protected|internal)\s+(?:(?:static|virtual|override|abstract|async|sealed|new|partial)\s+)*[\w<>\[\]?, ]+\s+([A-Za-z_]\w*)\s*(?:<[^>]+>)?\s*\(`), nameGroup: 1},
			},
		},
	}
}
