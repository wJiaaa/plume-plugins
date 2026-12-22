// Package redact 提供全仓统一的密钥脱敏与诊断内容净化能力（纯 Go 标准库，零外部依赖）。
// 覆盖 diagnostics.db、日志、命令文本、工具出参、导出文本与未来 MCP/记忆链路，防止凭据外泄。
package sshcore

import (
	"regexp"
	"strings"
)

const (
	redactPlaceholder = "[secret]"
	// kvSecretKeyPattern 覆盖常见敏感键名与 token/secret 独立词、分隔符前缀及驼峰边界。
	kvSecretKeyPattern = `(?:(?:[A-Z0-9_.-]+[_.-])?(?:token|secret)|(?-i:[a-z0-9]+(?:Token|Secret))|[A-Z0-9_.-]*(?:api[_-]?key|access[_-]?token|refresh[_-]?token|auth[_-]?token|secret[_-]?key|client[_-]?secret|private[_-]?key|password|passwd|session[_-]?token|bearer[_-]?token|cookie|credential))`
)

var (
	// 1. PEM 私钥整块脱敏（多行）。
	pemBlockRe = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	// 2. HTTP Authorization / Bearer / Basic 凭据头。
	authHeaderRe = regexp.MustCompile(`(?i)\b(authorization\s*[:=]\s*(?:bearer|basic|token|digest)\s+|bearer\s+|basic\s+)([A-Za-z0-9._~+/=-]{8,})`)
	// 3. 常见认证请求头（x-api-key / api-key / x-auth-token / x-access-token / x-subscription-token / private-token）。
	apiKeyHeaderRe = regexp.MustCompile(`(?i)\b(x-api-key|api-key|x-auth-token|x-access-token|x-subscription-token|private-token)\s*[:=]\s*["']?([A-Za-z0-9._~+/=-]{8,})["']?`)
	// 4. URL 内嵌用户密码（https://user:pass@host）。
	urlCredRe = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^/\s:@"'` + "`" + `]+:)([^/\s@"'` + "`" + `]+)(@)`)
	// 5. 知名云与模型供应商密钥前缀（OpenAI/Anthropic/GitHub/GitLab/Slack/AWS/Google/Stripe/HuggingFace/npm）。
	knownPrefixRe = regexp.MustCompile(`\b(?:sk-ant-[A-Za-z0-9_-]{16,}|sk-(?:proj-|svcacct-|admin-)?[A-Za-z0-9_-]{18,}|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_-]{16,}|xox[baprs]-[A-Za-z0-9-]{14,}|AKIA[0-9A-Z]{16}|ASIA[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{30,}|hf_[A-Za-z0-9]{20,}|npm_[A-Za-z0-9]{20,}|(?:rk|pk|sk)_(?:live|test)_[0-9A-Za-z]{16,})\b`)
	// 6. JWT 三段式令牌（header.payload.signature，header 以 eyJ 开头）。
	jwtRe = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`)
	// 7. 命令行/环境变量/JSON 键值与 URL 参数中的敏感字段（KEY/TOKEN/SECRET/PASSWORD/PASSWD/CREDENTIAL）。
	kvSecretRe = regexp.MustCompile(`(?i)((?:"` + kvSecretKeyPattern + `"\s*[:=]|(?:^|[\s,;&?({\[])` + kvSecretKeyPattern + `\s*[:=])\s*["']?)([^\s"',;}{&)\]` + "`" + `]{6,})(["']?)`)
	// 8. curl -u user:pass / --user user:pass 简写密码。
	curlUserRe = regexp.MustCompile(`(?i)((?:^|\s)(?:-u|--user)\s+["']?[^:\s"']+:?)([^\s"']{3,})(["']?)`)
)

// Text 对任意原始文本执行全套密钥与凭据脱敏，替换为统一占位符 [secret]。
// 先做单遍零分配 ASCII 特征与词界快筛，纯中文与无敏感特征的代码/JSON 文本直返 0 正则、0 堆分配。
func RedactText(s string) string {
	if s == "" {
		return s
	}
	var hasAlpha, hasSep, hasAt, hasDot, hasDash, hasUnder bool
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b >= 0x80 {
			continue
		}
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') {
			hasAlpha = true
		} else if b == ':' || b == '=' {
			hasSep = true
		} else if b == '@' {
			hasAt = true
		} else if b == '.' {
			hasDot = true
		} else if b == '-' {
			hasDash = true
		} else if b == '_' {
			hasUnder = true
		}
	}
	if !hasAlpha {
		return s
	}
	out := s
	if hasDash && strings.Contains(out, "PRIVATE KEY") {
		out = pemBlockRe.ReplaceAllString(out, redactPlaceholder)
	}
	if hasAuthHeaderHint(out, hasSep) {
		out = authHeaderRe.ReplaceAllString(out, "${1}"+redactPlaceholder)
	}
	if hasSep && hasDash && (containsFoldASCII(out, "api-key") || containsFoldASCII(out, "-token")) {
		out = apiKeyHeaderRe.ReplaceAllString(out, "${1}: "+redactPlaceholder)
	}
	if hasAt && hasSep && strings.Contains(out, "://") {
		out = urlCredRe.ReplaceAllString(out, "${1}"+redactPlaceholder+"${3}")
	}
	if hasKnownSecretPrefixHint(out, hasDash, hasUnder) {
		out = knownPrefixRe.ReplaceAllString(out, redactPlaceholder)
	}
	if hasDot && strings.Contains(out, "eyJ") {
		out = jwtRe.ReplaceAllString(out, redactPlaceholder)
	}
	if hasDash && hasCurlUserHint(out) {
		out = curlUserRe.ReplaceAllString(out, "${1}"+redactPlaceholder+"${3}")
	}
	if hasSep && hasKVSecretKeyHint(out) {
		out = replaceKVSecrets(out)
	}
	return out
}

// replaceKVSecrets 单遍定位并替换 kvSecretRe 命中段，避免 ReplaceAllStringFunc 内部重复执行正则；
// 若全部命中均为占位符/布尔值/环境变量引用，则零分配返回原串。
func replaceKVSecrets(out string) string {
	matches := kvSecretRe.FindAllStringSubmatchIndex(out, -1)
	if len(matches) == 0 {
		return out
	}
	var b strings.Builder
	last := 0
	changed := false
	for _, idx := range matches {
		if len(idx) < 8 || idx[4] < 0 || idx[5] < 0 {
			continue
		}
		val := strings.TrimSpace(out[idx[4]:idx[5]])
		if isNonSecretKVValue(val) {
			continue
		}
		if !changed {
			b.Grow(len(out))
			changed = true
		}
		b.WriteString(out[last:idx[2]])
		b.WriteString(out[idx[2]:idx[3]])
		b.WriteString(redactPlaceholder)
		if idx[6] >= 0 && idx[7] >= 0 {
			b.WriteString(out[idx[6]:idx[7]])
		}
		last = idx[1]
	}
	if !changed {
		return out
	}
	b.WriteString(out[last:])
	return b.String()
}

func isNonSecretKVValue(val string) bool {
	if val == "" || val[0] == '$' {
		return true
	}
	switch len(val) {
	case 4:
		return strings.EqualFold(val, "true") || strings.EqualFold(val, "null") || strings.EqualFold(val, "none")
	case 5:
		return strings.EqualFold(val, "false")
	case len(redactPlaceholder):
		return strings.EqualFold(val, redactPlaceholder)
	default:
		return false
	}
}

func isASCIISpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f' || b == '\v'
}

func isASCIIWord(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

// containsFoldASCII 零分配检查 s 是否包含指定全小写 ASCII 子串（忽略 ASCII 大小写）。
func containsFoldASCII(s, lowerNeedle string) bool {
	n := len(lowerNeedle)
	if n == 0 || len(s) < n {
		return false
	}
	firstLo := lowerNeedle[0]
	firstHi := firstLo
	if firstLo >= 'a' && firstLo <= 'z' {
		firstHi = firstLo - ('a' - 'A')
	}
	limit := len(s) - n
	for i := 0; i <= limit; i++ {
		c := s[i]
		if c != firstLo && c != firstHi {
			continue
		}
		matched := true
		for j := 1; j < n; j++ {
			b := s[i+j]
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			if b != lowerNeedle[j] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

// containsWordFollowedBySpace 零分配检查独立词 lowerWord 后紧跟空白字符（过滤 basically/basic_auth 等误触）。
func containsWordFollowedBySpace(s, lowerWord string) bool {
	n := len(lowerWord)
	if n == 0 || len(s) <= n {
		return false
	}
	firstLo := lowerWord[0]
	firstHi := firstLo - ('a' - 'A')
	limit := len(s) - n - 1
	for i := 0; i <= limit; i++ {
		c := s[i]
		if c != firstLo && c != firstHi {
			continue
		}
		if i > 0 && isASCIIWord(s[i-1]) {
			continue
		}
		if !isASCIISpace(s[i+n]) {
			continue
		}
		matched := true
		for j := 1; j < n; j++ {
			b := s[i+j]
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			if b != lowerWord[j] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func hasAuthHeaderHint(s string, hasSep bool) bool {
	if hasSep && containsFoldASCII(s, "authorization") {
		return true
	}
	return containsWordFollowedBySpace(s, "bearer") || containsWordFollowedBySpace(s, "basic")
}

// hasCurlUserHint 精确快筛 (?:^|\s)(?:-u|--user)\s+，彻底跳过 utf-8 / x-user 等常见连字符词。
func hasCurlUserHint(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != '-' {
			continue
		}
		if i > 0 && !isASCIISpace(s[i-1]) {
			continue
		}
		if i+2 < len(s) && (s[i+1] == 'u' || s[i+1] == 'U') && isASCIISpace(s[i+2]) {
			return true
		}
		if i+6 < len(s) && s[i+1] == '-' && isASCIISpace(s[i+6]) && strings.EqualFold(s[i+2:i+6], "user") {
			return true
		}
	}
	return false
}

// hasGitHubShortPrefix 精确检查 gh[pousr]_，避免 thought_process / height_px 等常见英文词误触发正则。
func hasGitHubShortPrefix(s string) bool {
	for i := 0; i+3 < len(s); i++ {
		if s[i] == 'g' && s[i+1] == 'h' && s[i+3] == '_' {
			switch s[i+2] {
			case 'p', 'o', 'u', 's', 'r':
				return true
			}
		}
	}
	return false
}

func hasKnownSecretPrefixHint(s string, hasDash, hasUnder bool) bool {
	if hasDash && (strings.Contains(s, "sk-") || strings.Contains(s, "glpat-") || strings.Contains(s, "xox")) {
		return true
	}
	if hasUnder && (hasGitHubShortPrefix(s) ||
		strings.Contains(s, "github_pat_") ||
		strings.Contains(s, "hf_") ||
		strings.Contains(s, "npm_") ||
		strings.Contains(s, "_live_") ||
		strings.Contains(s, "_test_")) {
		return true
	}
	return strings.Contains(s, "AKIA") || strings.Contains(s, "ASIA") || strings.Contains(s, "AIza")
}

func hasKVSecretKeyHint(s string) bool {
	return containsFoldASCII(s, "token") ||
		containsFoldASCII(s, "secret") ||
		containsFoldASCII(s, "apikey") ||
		containsFoldASCII(s, "api_key") ||
		containsFoldASCII(s, "api-key") ||
		containsFoldASCII(s, "private_key") ||
		containsFoldASCII(s, "private-key") ||
		containsFoldASCII(s, "privatekey") ||
		containsFoldASCII(s, "password") ||
		containsFoldASCII(s, "passwd") ||
		containsFoldASCII(s, "cookie") ||
		containsFoldASCII(s, "credential")
}
