// sensitive.go 实现面向 POSIX 与 Windows 路径/命令的敏感凭证目标检测，用于审批卡片高风险警示。
package policy

import (
	"path"
	"strings"
	"unicode"
)

// SensitivityResult 描述敏感目标检测结论与命中的可读原因列表。
type SensitivityResult struct {
	Sensitive bool
	Reasons   []string
}

type sensitiveRule struct {
	reason string
	match  func(lower string) bool
}

var sensitiveRules = []sensitiveRule{
	{reason: "SSH 凭证目录 (.ssh)", match: exactBoundaryMatcher(".ssh")},
	{reason: "AWS 凭证目录 (.aws)", match: exactBoundaryMatcher(".aws")},
	{reason: "GPG 密钥目录 (.gnupg)", match: exactBoundaryMatcher(".gnupg")},
	{reason: "Kubernetes 配置目录 (.kube)", match: exactBoundaryMatcher(".kube")},
	{reason: "Git 明文凭证文件 (.git-credentials)", match: exactBoundaryMatcher(".git-credentials")},
	{reason: "私钥/证书文件 (*.pem)", match: suffixBoundaryMatcher(".pem")},
	{reason: "私钥文件 (*.key)", match: suffixBoundaryMatcher(".key")},
	{reason: "环境变量敏感文件 (.env)", match: envBoundaryMatcher},
	{reason: "Plume 运行数据目录 (.plume-mygo)", match: exactBoundaryMatcher(".plume-mygo")},
	{reason: "Plume 本地数据目录 (plume_data)", match: exactBoundaryMatcher("plume_data")},
	{reason: "ChatGPT 鉴权凭证 (chatgpt_auth.json)", match: exactBoundaryMatcher("chatgpt_auth.json")},
	{reason: "Codex 登录凭证 (~/.codex/auth.json)", match: exactBoundaryMatcher(".codex/auth.json")},
}

var (
	matchCodexDir = exactBoundaryMatcher(".codex")
	matchAuthJSON = exactBoundaryMatcher("auth.json")
)

// IsSensitiveTarget 检测命令文本、目标路径集合或工作目录是否涉及常见凭证、私钥或本地隐私目录。
func IsSensitiveTarget(command string, paths []string, cwd string) SensitivityResult {
	var candidates []string
	normCwd := normalizeSlashes(cwd)
	if normCwd != "" {
		candidates = append(candidates, normCwd)
	}
	normCmd := normalizeSlashes(command)
	if normCmd != "" {
		candidates = append(candidates, normCmd)
	}
	for _, raw := range paths {
		norm := normalizeSlashes(raw)
		if norm == "" {
			continue
		}
		candidates = append(candidates, norm)
		if cleaned := path.Clean(norm); cleaned != norm && cleaned != "." {
			candidates = append(candidates, cleaned)
		}
		if normCwd != "" && !isAbsoluteLike(norm) {
			joined := strings.TrimRight(normCwd, "/") + "/" + norm
			candidates = append(candidates, joined)
			if cleaned := path.Clean(joined); cleaned != joined && cleaned != "." {
				candidates = append(candidates, cleaned)
			}
		}
	}

	seen := make(map[string]bool)
	var reasons []string
	addReason := func(r string) {
		if !seen[r] {
			seen[r] = true
			reasons = append(reasons, r)
		}
	}

	for _, text := range candidates {
		lower := strings.ToLower(text)
		for _, rule := range sensitiveRules {
			if rule.match(lower) {
				addReason(rule.reason)
			}
		}
	}

	// 工作目录处于 .codex 下且命令或路径引用 auth.json 时同样视为凭证敏感目标。
	if normCwd != "" && matchCodexDir(strings.ToLower(normCwd)) {
		mentionsAuth := normCmd != "" && matchAuthJSON(strings.ToLower(normCmd))
		if !mentionsAuth {
			for _, raw := range paths {
				if norm := normalizeSlashes(raw); norm != "" && matchAuthJSON(strings.ToLower(norm)) {
					mentionsAuth = true
					break
				}
			}
		}
		if mentionsAuth {
			addReason("Codex 登录凭证 (~/.codex/auth.json)")
		}
	}

	return SensitivityResult{
		Sensitive: len(reasons) > 0,
		Reasons:   reasons,
	}
}

func isBoundaryBefore(b byte) bool {
	if unicode.IsSpace(rune(b)) {
		return true
	}
	switch b {
	case '/', '"', '\'', '`', '=', ':', ';', ',', '(', '[', '{':
		return true
	}
	return false
}

func isBoundaryAfter(b byte) bool {
	if unicode.IsSpace(rune(b)) {
		return true
	}
	switch b {
	case '/', '"', '\'', '`', ':', ';', ',', ')', ']', '}':
		return true
	}
	return false
}

func exactBoundaryMatcher(needle string) func(string) bool {
	return func(lower string) bool {
		offset := 0
		for offset <= len(lower)-len(needle) {
			idx := strings.Index(lower[offset:], needle)
			if idx < 0 {
				return false
			}
			pos := offset + idx
			end := pos + len(needle)
			okBefore := pos == 0 || isBoundaryBefore(lower[pos-1])
			okAfter := end == len(lower) || isBoundaryAfter(lower[end])
			if okBefore && okAfter {
				return true
			}
			offset = pos + 1
		}
		return false
	}
}

func suffixBoundaryMatcher(ext string) func(string) bool {
	return func(lower string) bool {
		offset := 0
		for offset <= len(lower)-len(ext) {
			idx := strings.Index(lower[offset:], ext)
			if idx < 0 {
				return false
			}
			pos := offset + idx
			end := pos + len(ext)
			if end == len(lower) || isBoundaryAfter(lower[end]) {
				// 向前扫描至左边界，要求扩展名前至少包含一个非边界字符（如 id_rsa.pem）。
				if pos > 0 && !isBoundaryBefore(lower[pos-1]) {
					return true
				}
			}
			offset = pos + 1
		}
		return false
	}
}

func envBoundaryMatcher(lower string) bool {
	const needle = ".env"
	offset := 0
	for offset <= len(lower)-len(needle) {
		idx := strings.Index(lower[offset:], needle)
		if idx < 0 {
			return false
		}
		pos := offset + idx
		if pos == 0 || isBoundaryBefore(lower[pos-1]) {
			end := pos + len(needle)
			if end == len(lower) || isBoundaryAfter(lower[end]) {
				return true
			}
			if lower[end] == '.' {
				j := end + 1
				for j < len(lower) && isEnvSuffixChar(lower[j]) {
					j++
				}
				if j > end+1 && (j == len(lower) || isBoundaryAfter(lower[j])) {
					return true
				}
			}
		}
		offset = pos + 1
	}
	return false
}

func isEnvSuffixChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-'
}

func normalizeSlashes(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	return strings.ReplaceAll(trimmed, `\`, "/")
}

func isAbsoluteLike(norm string) bool {
	if strings.HasPrefix(norm, "/") || strings.HasPrefix(norm, "~") {
		return true
	}
	return len(norm) >= 3 && ((norm[0] >= 'a' && norm[0] <= 'z') || (norm[0] >= 'A' && norm[0] <= 'Z')) && norm[1] == ':' && norm[2] == '/'
}
