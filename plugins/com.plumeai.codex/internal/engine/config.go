// Package engine 实现 Codex CLI 环境探测、模型目录缓存、配额查询、配置校验与多回合会话编排。
//
// config.go 提供设置键常量、路径与参数安全校验、Shell 引号风格参数解析与格式化。
package engine

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// 插件持久化设置项键名常量（与历史设置存储完全兼容）。
const (
	SettingsKeyOverridePath  = "codex.overridePath"
	SettingsKeyDefaultEffort = "codex.defaultEffort"
	SettingsKeyFastMode      = "codex.fastMode"
	SettingsKeyAutoMarkRead  = "codex.autoMarkRead"
	SettingsKeyExtraArgs     = "codex.extraArgs"
)

var validDefaultEfforts = map[string]bool{
	"auto":    true,
	"none":    true,
	"minimal": true,
	"low":     true,
	"medium":  true,
	"high":    true,
	"xhigh":   true,
	"max":     true,
	"ultra":   true,
}

var blockedExtraArgExact = map[string]bool{
	"-s":                 true,
	"-a":                 true,
	"--sandbox":          true,
	"--ask-for-approval": true,
	"--yolo":             true,
	"--dangerously-bypass-approvals-and-sandbox": true,
}

var blockedExtraArgLongLower = map[string]bool{
	"--sandbox":          true,
	"--ask-for-approval": true,
	"--yolo":             true,
	"--dangerously-bypass-approvals-and-sandbox": true,
}

var allowedOverrideBasenames = map[string]bool{
	"codex":     true,
	"codex.exe": true,
	"codex.cmd": true,
	"codex.bat": true,
}

// NormalizeDefaultEffort 规范化读取到的默认思考强度设置，非法值回退为 "auto"。
func NormalizeDefaultEffort(raw string) string {
	norm := strings.ToLower(strings.TrimSpace(raw))
	if validDefaultEfforts[norm] {
		return norm
	}
	return "auto"
}

// ValidateDefaultEffort 严格校验用户提交的默认思考强度配置。
func ValidateDefaultEffort(raw string) (string, error) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	if !validDefaultEfforts[norm] {
		return "", errors.New("defaultEffort 必须为 auto/none/minimal/low/medium/high/xhigh/max/ultra 之一")
	}
	return norm, nil
}

// ValidateOverridePath 严格校验自定义 codex 可执行文件路径，禁止控制字符、空字节、.. 穿越段与非 codex 可执行名。
func ValidateOverridePath(raw string) (string, error) {
	if containsControlChar(raw) {
		return "", errors.New("overridePath 包含非法控制字符或空字节")
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if strings.HasSuffix(trimmed, "/") || strings.HasSuffix(trimmed, `\`) {
		return "", errors.New("overridePath 必须指向 codex 可执行文件而非目录")
	}
	segments := splitPathSegments(trimmed)
	for _, seg := range segments {
		if seg == ".." {
			return "", errors.New("overridePath 禁止包含 '..' 路径穿越段")
		}
	}
	base := ""
	if len(segments) > 0 {
		base = segments[len(segments)-1]
	}
	if !allowedOverrideBasenames[strings.ToLower(base)] {
		return "", errors.New("overridePath 文件名必须为 codex（Windows 允许 codex.exe / codex.cmd / codex.bat）")
	}
	return trimmed, nil
}

// IsBlockedExtraArg 报告单个参数词元是否试图覆盖审批或沙箱安全策略。
func IsBlockedExtraArg(arg string) bool {
	if blockedExtraArgExact[arg] {
		return true
	}
	flagPart := arg
	valPart := ""
	hasEq := false
	if eq := strings.IndexByte(arg, '='); eq > 0 {
		flagPart = arg[:eq]
		valPart = arg[eq+1:]
		hasEq = true
	}
	flagLower := strings.ToLower(flagPart)
	if blockedExtraArgExact[flagPart] || blockedExtraArgLongLower[flagLower] {
		return true
	}
	if hasEq && (flagPart == "-c" || flagLower == "--config") && isBlockedConfigOverrideExpr(valPart) {
		return true
	}
	if strings.HasPrefix(arg, "-c") && !strings.HasPrefix(arg, "--") && len(arg) > 2 && isBlockedConfigOverrideExpr(arg[2:]) {
		return true
	}
	if (strings.HasPrefix(arg, "-s") || strings.HasPrefix(arg, "-a")) && !strings.HasPrefix(arg, "--") && len(arg) > 2 {
		return true
	}
	return false
}

func isBlockedConfigOverrideExpr(expr string) bool {
	s := strings.TrimSpace(expr)
	if s == "" {
		return false
	}
	key := s
	if eq := strings.IndexByte(s, '='); eq >= 0 {
		key = s[:eq]
	}
	key = strings.ToLower(strings.Trim(strings.TrimSpace(key), `"'`))
	for _, prefix := range []string{"approval_policy", "approvals_reviewer", "sandbox_mode", "sandbox_workspace_write"} {
		if key == prefix || strings.HasPrefix(key, prefix+".") {
			return true
		}
	}
	return false
}

// ParseExtraArgsInput 解析空格分隔（支持单/双引号与反斜杠转义）的额外启动参数字符串。
func ParseExtraArgsInput(raw string) ([]string, error) {
	if containsControlChar(raw) {
		return nil, errors.New("extraArgs 包含非法控制字符或空字节")
	}
	input := strings.TrimSpace(raw)
	if input == "" {
		return []string{}, nil
	}
	var args []string
	var cur strings.Builder
	var quote byte
	hasToken := false

	for i := 0; i < len(input); i++ {
		ch := input[i]
		if quote != 0 {
			if ch == '\\' && quote == '"' && i+1 < len(input) {
				cur.WriteByte(input[i+1])
				i++
				continue
			}
			if ch == quote {
				quote = 0
				continue
			}
			cur.WriteByte(ch)
			continue
		}
		if ch == '\'' || ch == '"' {
			quote = ch
			hasToken = true
			continue
		}
		if ch == '\\' && i+1 < len(input) {
			cur.WriteByte(input[i+1])
			hasToken = true
			i++
			continue
		}
		if unicode.IsSpace(rune(ch)) {
			if hasToken {
				args = append(args, cur.String())
				cur.Reset()
				hasToken = false
			}
			continue
		}
		cur.WriteByte(ch)
		hasToken = true
	}
	if quote != 0 {
		return nil, errors.New("额外启动参数存在未闭合的引号，请补全后再保存。")
	}
	if hasToken {
		args = append(args, cur.String())
	}
	return args, nil
}

// ValidateExtraArgs 校验额外启动参数数组，禁止控制字符及任何审批/沙箱绕过参数。
func ValidateExtraArgs(tokens []string) ([]string, error) {
	out := make([]string, 0, len(tokens))
	expectConfigVal := false
	for _, item := range tokens {
		if containsControlChar(item) {
			return nil, errors.New("extraArgs 包含非法控制字符或空字节")
		}
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			continue
		}
		if expectConfigVal {
			expectConfigVal = false
			if isBlockedConfigOverrideExpr(trimmed) {
				return nil, fmt.Errorf("extraArgs 禁止通过 -c/--config 覆盖审批或沙箱安全策略：%s", trimmed)
			}
		}
		if IsBlockedExtraArg(trimmed) {
			return nil, fmt.Errorf("extraArgs 禁止覆盖审批或沙箱安全策略参数：%s", trimmed)
		}
		if trimmed == "-c" || strings.EqualFold(trimmed, "--config") {
			expectConfigVal = true
		}
		out = append(out, trimmed)
	}
	return out, nil
}

// FormatExtraArgsInput 将额外启动参数数组格式化回表单可读字符串（含空格/引号值自动加双引号）。
func FormatExtraArgsInput(args []string) string {
	if len(args) == 0 {
		return ""
	}
	parts := make([]string, 0, len(args))
	for _, arg := range args {
		if arg == "" {
			parts = append(parts, `""`)
			continue
		}
		if strings.ContainsAny(arg, " \t\"'\\") {
			escaped := strings.ReplaceAll(arg, `\`, `\\`)
			escaped = strings.ReplaceAll(escaped, `"`, `\"`)
			parts = append(parts, `"`+escaped+`"`)
			continue
		}
		parts = append(parts, arg)
	}
	return strings.Join(parts, " ")
}

func containsControlChar(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func splitPathSegments(p string) []string {
	var segs []string
	start := 0
	for i := 0; i < len(p); i++ {
		if p[i] == '/' || p[i] == '\\' {
			if i > start {
				segs = append(segs, p[start:i])
			}
			start = i + 1
		}
	}
	if start < len(p) {
		segs = append(segs, p[start:])
	}
	return segs
}
