// verification_auth.go 实现 401/未登录错误识别、验证令牌脱敏与 SSH 场景登录指引。
package antigravity

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	safeSSHEnvRe            = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}$`)
	redactJSONValidationRe  = regexp.MustCompile(`(?i)"validation_url"[ \t\r\n]*:[ \t\r\n]*"[^"\r\n]*"?`)
	redactPlainValidationRe = regexp.MustCompile(`(?i)\bvalidation_url[ \t]*:[ \t]*[^\s"'\]}),]+`)
	redactPltQueryParamRe   = regexp.MustCompile(`(?i)(^|[?&\s(,;:"'\[{]|\\u0026)plt=[^&\s"'\]}),\\]*`)
	unauthTextPatterns      = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\bunauthenticated\b`),
		regexp.MustCompile(`(?i)\bnot\s+logged\s+in\b`),
		regexp.MustCompile(`(?i)\bsign[\s-]?in\s+required\b`),
		regexp.MustCompile(`(?i)\blog[\s-]?in\s+required\b`),
		regexp.MustCompile(`(?i)\bauthentication\s+(?:required|failed|expired)\b`),
		regexp.MustCompile(`(?i)\b(?:please\s+)?(?:log\s*in|sign\s*in)\s+(?:first|again|to\s+continue)\b`),
		regexp.MustCompile(`(?i)\bagy\s+(?:acp\s+--login|auth\s+login|login)\b`),
		regexp.MustCompile(`(?i)\b(?:oauth|auth|access|refresh)\s+token\s+(?:expired|invalid|missing|revoked)\b`),
		regexp.MustCompile(`(?i)\bno\s+(?:active\s+)?(?:credentials|login|authentication)\s+found\b`),
		regexp.MustCompile(`(?i)\binvalid\s+(?:auth(?:entication)?\s+)?credentials\b`),
		regexp.MustCompile(`^\s*401\s*$`),
		regexp.MustCompile(`(?i)(?:^|[^0-9A-Za-z_])(?:http(?:/\d(?:\.\d)?)?\s+|status(?:\s+code)?\s*[:=]?\s*|error(?:\s+code)?\s*[:=]?\s*|code\s*[:=]?\s*)401\b`),
		regexp.MustCompile(`(?i)\b401\s*[:,-]?\s*(?:unauthorized|unauthenticated|auth(?:entication)?\s+(?:failed|required|error))\b`),
	}
)

func matchesUnauthorizedText(s string) bool {
	if s == "" {
		return false
	}
	for _, re := range unauthTextPatterns {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}

func walkForUnauthorized(v any, budget *scanBudget, depth int) bool {
	if v == nil || budget.remChars <= 0 || depth > maxObjectDepth {
		return false
	}
	switch x := v.(type) {
	case string:
		return matchesUnauthorizedText(budget.consume(x))
	case error:
		return matchesUnauthorizedText(budget.consume(x.Error()))
	case []any:
		if budget.remNodes <= 0 {
			return false
		}
		budget.remNodes--
		for _, item := range x {
			if walkForUnauthorized(item, budget, depth+1) {
				return true
			}
		}
	case map[string]any:
		if budget.remNodes <= 0 {
			return false
		}
		budget.remNodes--
		for _, key := range []string{"status", "statusCode", "httpStatus", "code"} {
			if val, ok := x[key]; ok {
				switch sv := val.(type) {
				case float64:
					if sv == 401 {
						return true
					}
				case int:
					if sv == 401 {
						return true
					}
				case string:
					up := strings.ToUpper(strings.TrimSpace(sv))
					if up == "401" || up == "UNAUTHENTICATED" || up == "UNAUTHORIZED" {
						return true
					}
				}
			}
		}
		seen := map[string]bool{}
		for _, k := range priorityErrorKeys {
			seen[k] = true
			if val, exists := x[k]; exists && walkForUnauthorized(val, budget, depth+1) {
				return true
			}
		}
		for k, val := range x {
			if seen[k] || budget.remChars <= 0 {
				continue
			}
			if walkForUnauthorized(val, budget, depth+1) {
				return true
			}
		}
	}
	return false
}

// IsUnauthorizedError 识别 Antigravity 401 / UNAUTHENTICATED / 未登录信号。
func IsUnauthorizedError(raw any) bool {
	if s, ok := raw.(string); ok {
		if len(s) > MaxVerificationScanChars {
			s = s[:MaxVerificationScanChars]
		}
		return matchesUnauthorizedText(s)
	}
	budget := &scanBudget{remChars: MaxVerificationScanChars, remNodes: maxObjectNodes}
	return walkForUnauthorized(raw, budget, 0)
}

// RedactVerificationTokens 脱敏日志与错误文本中可能残留的 validation_url 与 plt 令牌。
func RedactVerificationTokens(text string) string {
	if text == "" {
		return ""
	}
	out := redactJSONValidationRe.ReplaceAllString(text, `"validation_url": "[REDACTED]"`)
	out = redactPlainValidationRe.ReplaceAllString(out, "validation_url: [REDACTED]")
	out = redactPltQueryParamRe.ReplaceAllString(out, "${1}[REDACTED]")
	return out
}

// BuildAuthGuidance 生成脱敏中文登录修复指引；若处于 SSH 环境则强调在对应远程终端登录。
func BuildAuthGuidance(sshEnvVar string) string {
	trimmed := strings.TrimSpace(sshEnvVar)
	if trimmed != "" {
		envLabel := ""
		if safeSSHEnvRe.MatchString(trimmed) {
			envLabel = fmt.Sprintf("（%s）", trimmed)
		}
		return fmt.Sprintf("Antigravity 登录态已失效或尚未登录。检测到当前会话处于 SSH 远程环境%s，远程与本机桌面登录凭证相互隔离；请在该 SSH 主机的终端执行 `%s` 完成登录，完成后返回 Plume 重试。", envLabel, AgyLoginCommand)
	}
	return fmt.Sprintf("Antigravity 登录态已失效或尚未登录。请在当前终端执行 `%s` 完成登录，完成后返回 Plume 重试。", AgyLoginCommand)
}
