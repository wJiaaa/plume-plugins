// redact.go 实现通用 401/未登录错误识别与验证令牌脱敏。
package acpruntime

import (
	"regexp"
	"strings"
)

const (
	// MaxAuthScanChars 限制错误对象递归扫描的最大字符预算，避免大载荷引起正则阻塞。
	MaxAuthScanChars = 32 * 1024

	maxScanObjectNodes = 256
	maxScanObjectDepth = 8
)

// SafeSSHEnvRe 用于校验可安全展示在登录引导文案中的 SSH 环境变量名。
var SafeSSHEnvRe = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}$`)

var (
	redactJSONValidationRe  = regexp.MustCompile(`(?i)"validation_url"[ \t\r\n]*:[ \t\r\n]*"[^"\r\n]*"?`)
	redactPlainValidationRe = regexp.MustCompile(`(?i)\bvalidation_url[ \t]*:[ \t]*[^\s"'\]}),]+`)
	redactPltQueryParamRe   = regexp.MustCompile(`(?i)(^|[?&\s(,;:"'\[{]|\\u0026)plt=[^&\s"'\]}),\\]*`)
	priorityErrorKeys       = []string{
		"validation_url", "message", "data", "error", "detail",
		"details", "metadata", "reason", "text", "cause", "body", "response",
	}
	unauthTextPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\bunauthenticated\b`),
		regexp.MustCompile(`(?i)\bnot\s+logged\s+in\b`),
		regexp.MustCompile(`(?i)\bsign[\s-]?in\s+required\b`),
		regexp.MustCompile(`(?i)\blog[\s-]?in\s+required\b`),
		regexp.MustCompile(`(?i)\bauthentication\s+(?:required|failed|expired)\b`),
		regexp.MustCompile(`(?i)\b(?:please\s+)?(?:log\s*in|sign\s*in)\s+(?:first|again|to\s+continue)\b`),
		regexp.MustCompile(`(?i)\b(?:oauth|auth|access|refresh)\s+token\s+(?:expired|invalid|missing|revoked)\b`),
		regexp.MustCompile(`(?i)\bno\s+(?:active\s+)?(?:credentials|login|authentication)\s+found\b`),
		regexp.MustCompile(`(?i)\binvalid\s+(?:auth(?:entication)?\s+)?credentials\b`),
		regexp.MustCompile(`^\s*401\s*$`),
		regexp.MustCompile(`(?i)(?:^|[^0-9A-Za-z_])(?:http(?:/\d(?:\.\d)?)?\s+|status(?:\s+code)?\s*[:=]?\s*|error(?:\s+code)?\s*[:=]?\s*|code\s*[:=]?\s*)401\b`),
		regexp.MustCompile(`(?i)\b401\s*[:,-]?\s*(?:unauthorized|unauthenticated|auth(?:entication)?\s+(?:failed|required|error))\b`),
	}
)

type scanBudget struct {
	remChars int
	remNodes int
}

func (b *scanBudget) consume(s string) string {
	if b.remChars <= 0 || s == "" {
		return ""
	}
	if len(s) > b.remChars {
		s = s[:b.remChars]
	}
	b.remChars -= len(s)
	return s
}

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
	if v == nil || budget.remChars <= 0 || depth > maxScanObjectDepth {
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

// IsUnauthorizedError 识别常见的 401 / UNAUTHENTICATED / 未登录错误信号。
func IsUnauthorizedError(raw any) bool {
	if s, ok := raw.(string); ok {
		if len(s) > MaxAuthScanChars {
			s = s[:MaxAuthScanChars]
		}
		return matchesUnauthorizedText(s)
	}
	budget := &scanBudget{remChars: MaxAuthScanChars, remNodes: maxScanObjectNodes}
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
