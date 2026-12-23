// servers.go 定义 5 大语言扩展名识别、LSP 服务器探测优先级、本机环境 PATH 解析与缺失安装指引。
package lsp

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Language 标识进程池维度上的语言服务大类（TS/JS 共用 typescript 服务，C/C++ 共用 cpp 服务）。
type Language string

// LangTypeScript 等常量标识支持的 5 大编程语言服务器类型。
const (
	LangTypeScript Language = "typescript"
	LangPython     Language = "python"
	LangGo         Language = "go"
	LangRust       Language = "rust"
	LangCPP        Language = "cpp"
)

// AllLanguages 按设置页展示顺序列出全部 5 大语言。
var AllLanguages = []Language{
	LangTypeScript,
	LangPython,
	LangGo,
	LangRust,
	LangCPP,
}

// ServerCandidate 描述某个语言的候选 LSP 二进制名与启动参数。
type ServerCandidate struct {
	Name string
	Args []string
}

// ServerSpec 描述已解析出可执行路径的语言服务器启动规格。
type ServerSpec struct {
	Language Language
	Name     string
	Command  string
	Args     []string
	Env      []string
}

// ProbeStatus 描述单个语言大类的本地 LSP 服务器探测状态，供设置页 UI 渲染。
type ProbeStatus struct {
	Language    Language `json:"language"`
	DisplayName string   `json:"displayName"`
	Found       bool     `json:"found"`
	ServerName  string   `json:"serverName,omitempty"`
	BinaryPath  string   `json:"binaryPath,omitempty"`
	RunningPID  int      `json:"runningPid,omitempty"`
	InstallHint string   `json:"installHint,omitempty"`
}

// LookPathFunc 允许测试或调用方替换二进制探测实现。
type LookPathFunc func(workspaceRoot string, lang Language, candidate ServerCandidate, env []string) (string, bool)

// ServerCandidates 返回各语言按权威优先级排列的候选服务器列表。
func ServerCandidates(lang Language) []ServerCandidate {
	switch lang {
	case LangTypeScript:
		return []ServerCandidate{
			{Name: "typescript-language-server", Args: []string{"--stdio"}},
			{Name: "vtsls", Args: []string{"--stdio"}},
		}
	case LangPython:
		return []ServerCandidate{
			{Name: "basedpyright-langserver", Args: []string{"--stdio"}},
			{Name: "pyright-langserver", Args: []string{"--stdio"}},
			{Name: "pylsp"},
		}
	case LangGo:
		return []ServerCandidate{
			{Name: "gopls", Args: []string{"serve"}},
		}
	case LangRust:
		return []ServerCandidate{
			{Name: "rust-analyzer"},
		}
	case LangCPP:
		return []ServerCandidate{
			{Name: "clangd"},
		}
	default:
		return nil
	}
}

// DetectLanguage 根据文件路径扩展名返回所属 LSP 语言大类与标准 textDocument/didOpen languageId。
func DetectLanguage(filePath string) (Language, string, bool) {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(filePath)))
	switch ext {
	case ".ts", ".mts", ".cts":
		return LangTypeScript, "typescript", true
	case ".tsx":
		return LangTypeScript, "typescriptreact", true
	case ".js", ".mjs", ".cjs":
		return LangTypeScript, "javascript", true
	case ".jsx":
		return LangTypeScript, "javascriptreact", true
	case ".py", ".pyi":
		return LangPython, "python", true
	case ".go":
		return LangGo, "go", true
	case ".rs":
		return LangRust, "rust", true
	case ".c":
		return LangCPP, "c", true
	case ".h", ".cc", ".cpp", ".cxx", ".hh", ".hpp", ".hxx":
		return LangCPP, "cpp", true
	case ".m":
		return LangCPP, "objective-c", true
	case ".mm":
		return LangCPP, "objective-cpp", true
	default:
		return "", "", false
	}
}

// ParseLanguage 将用户或调用方传入的语言简称规范化为 Language。
func ParseLanguage(raw string) (Language, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "ts", "tsx", "js", "jsx", "typescript", "javascript":
		return LangTypeScript, true
	case "py", "python":
		return LangPython, true
	case "go", "golang":
		return LangGo, true
	case "rs", "rust":
		return LangRust, true
	case "c", "cc", "cpp", "cxx", "c++", "objc", "objcpp":
		return LangCPP, true
	default:
		return "", false
	}
}

// LanguageExtensions 返回指定语言大类对应的源码文件扩展名集合（用于降级文本搜索过滤同语言文件）。
func LanguageExtensions(lang Language) []string {
	switch lang {
	case LangTypeScript:
		return []string{".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs"}
	case LangPython:
		return []string{".py", ".pyi"}
	case LangGo:
		return []string{".go"}
	case LangRust:
		return []string{".rs"}
	case LangCPP:
		return []string{".c", ".h", ".cc", ".cpp", ".cxx", ".hh", ".hpp", ".hxx", ".m", ".mm"}
	default:
		return nil
	}
}

// LanguageDisplayName 返回面向用户与模型的语言可读名称。
func LanguageDisplayName(lang Language) string {
	switch lang {
	case LangTypeScript:
		return "TypeScript / JavaScript"
	case LangPython:
		return "Python"
	case LangGo:
		return "Go"
	case LangRust:
		return "Rust"
	case LangCPP:
		return "C / C++"
	default:
		return string(lang)
	}
}

// InstallHint 返回对应语言服务器缺失时的默认安装指引文案。
func InstallHint(lang Language) string {
	return copyForLocale("").installHint(lang)
}

// ResolveServerSpec 按覆盖表与继承自宿主登录 Shell 的本机 PATH 探测指定语言服务器（默认不扫描工作区本地二进制）。
func ResolveServerSpec(
	workspaceRoot string,
	lang Language,
	overrides map[Language]ServerSpec,
	envFn func() []string,
	lookFn LookPathFunc,
) (ServerSpec, error) {
	return ResolveServerSpecWithOptions(workspaceRoot, lang, overrides, envFn, lookFn, false)
}

// ResolveServerSpecWithOptions 按覆盖表、可选工作区本地工具目录与本机 PATH 探测指定语言服务器。
func ResolveServerSpecWithOptions(
	workspaceRoot string,
	lang Language,
	overrides map[Language]ServerSpec,
	envFn func() []string,
	lookFn LookPathFunc,
	allowProjectBinaries bool,
) (ServerSpec, error) {
	if envFn == nil {
		envFn = os.Environ
	}
	env := envFn()
	if ov, ok := overrides[lang]; ok {
		if strings.TrimSpace(ov.Command) == "" {
			return ServerSpec{}, fmt.Errorf("%w: %s", ErrServerNotFound, InstallHint(lang))
		}
		spec := ov
		spec.Language = lang
		if spec.Name == "" {
			spec.Name = filepath.Base(spec.Command)
		}
		if len(spec.Env) == 0 {
			spec.Env = env
		}
		return spec, nil
	}
	candidates := ServerCandidates(lang)
	if len(candidates) == 0 {
		return ServerSpec{}, fmt.Errorf("%w: %s", ErrUnsupportedLanguage, lang)
	}
	if lookFn == nil {
		lookFn = func(ws string, l Language, cand ServerCandidate, e []string) (string, bool) {
			return defaultLookPath(ws, l, cand, e, allowProjectBinaries)
		}
	}
	for _, cand := range candidates {
		if binPath, ok := lookFn(workspaceRoot, lang, cand, env); ok && binPath != "" {
			return ServerSpec{
				Language: lang,
				Name:     cand.Name,
				Command:  binPath,
				Args:     append([]string(nil), cand.Args...),
				Env:      env,
			}, nil
		}
	}
	return ServerSpec{}, fmt.Errorf("%w: %s", ErrServerNotFound, InstallHint(lang))
}

func defaultLookPath(workspaceRoot string, lang Language, cand ServerCandidate, env []string, allowProjectBinaries bool) (string, bool) {
	var searchDirs []string
	if allowProjectBinaries {
		searchDirs = append(searchDirs, projectLocalToolDirs(workspaceRoot, lang, runtime.GOOS)...)
	}
	pathVal := lookupEnvCaseAware(env, "PATH", runtime.GOOS == "windows")
	for _, entry := range filepath.SplitList(pathVal) {
		if trimmed := strings.TrimSpace(entry); trimmed != "" {
			searchDirs = append(searchDirs, trimmed)
		}
	}
	searchDirs = append(searchDirs, fallbackToolDirs(lang, env, runtime.GOOS)...)
	pathExt := lookupEnvCaseAware(env, "PATHEXT", true)
	return lookupExecutableInDirs(cand.Name, searchDirs, runtime.GOOS, pathExt)
}

func projectLocalToolDirs(workspaceRoot string, lang Language, goos string) []string {
	if workspaceRoot == "" {
		return nil
	}
	switch lang {
	case LangTypeScript:
		return []string{filepath.Join(workspaceRoot, "node_modules", ".bin")}
	case LangPython:
		binSub := "bin"
		if goos == "windows" {
			binSub = "Scripts"
		}
		return []string{
			filepath.Join(workspaceRoot, ".venv", binSub),
			filepath.Join(workspaceRoot, "venv", binSub),
		}
	default:
		return nil
	}
}

func fallbackToolDirs(lang Language, env []string, goos string) []string {
	if lang != LangGo {
		return nil
	}
	var dirs []string
	if gopath := strings.TrimSpace(lookupEnvCaseAware(env, "GOPATH", goos == "windows")); gopath != "" {
		for _, gp := range filepath.SplitList(gopath) {
			if gp != "" {
				dirs = append(dirs, filepath.Join(gp, "bin"))
			}
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dirs = append(dirs, filepath.Join(home, "go", "bin"))
	}
	return dirs
}

func lookupExecutableInDirs(name string, dirs []string, goos, pathExt string) (string, bool) {
	if strings.TrimSpace(name) == "" {
		return "", false
	}
	exts := []string{""}
	if goos == "windows" {
		exts = windowsPathExts(name, pathExt)
	}
	seen := make(map[string]struct{}, len(dirs))
	for _, dir := range dirs {
		cleanDir := filepath.Clean(strings.TrimSpace(dir))
		if cleanDir == "" || cleanDir == "." {
			continue
		}
		key := cleanDir
		if goos == "windows" || goos == "darwin" {
			key = strings.ToLower(cleanDir)
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		for _, ext := range exts {
			cand := filepath.Join(cleanDir, name+ext)
			if isExecutableFile(cand, goos) {
				return cand, true
			}
		}
	}
	return "", false
}

func windowsPathExts(name, pathExt string) []string {
	if filepath.Ext(name) != "" {
		return []string{""}
	}
	if strings.TrimSpace(pathExt) == "" {
		pathExt = ".EXE;.CMD;.BAT;.COM"
	}
	var out []string
	for _, item := range strings.Split(pathExt, ";") {
		ext := strings.TrimSpace(item)
		if ext == "" {
			continue
		}
		if !strings.HasPrefix(ext, ".") {
			ext = "." + ext
		}
		out = append(out, strings.ToLower(ext))
	}
	if len(out) == 0 {
		return []string{".exe", ".cmd", ".bat"}
	}
	return out
}

func isExecutableFile(path, goos string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	if goos == "windows" {
		return true
	}
	return info.Mode()&0o111 != 0
}

func lookupEnvCaseAware(env []string, key string, caseInsensitive bool) string {
	for _, item := range env {
		idx := strings.IndexByte(item, '=')
		if idx <= 0 {
			continue
		}
		k := item[:idx]
		if caseInsensitive {
			if strings.EqualFold(k, key) {
				return item[idx+1:]
			}
		} else if k == key {
			return item[idx+1:]
		}
	}
	return ""
}
