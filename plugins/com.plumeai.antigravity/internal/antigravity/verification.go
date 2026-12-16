// verification.go 实现 Antigravity #3501 Google 安全验证链接严格白名单校验与提取。
package antigravity

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/acpruntime"
)

const (
	GoogleVerificationHelpURL = "https://support.google.com/accounts/answer/15437069"
	VerificationResumePrompt  = "Account verification succeeded. Continue the interrupted task from the existing conversation. Inspect prior tool results before acting. Do not repeat already completed actions."
	AgyLoginCommand           = "agy acp --login"
	MaxVerificationScanChars  = 32 * 1024

	maxChallengeURLLen = 2048
	maxObjectNodes     = 256
	maxObjectDepth     = 8
	allowedOriginHost  = "accounts.google.com"
	expectedContinue   = "https://developers.google.com/gemini-code-assist/auth/auth_success_gemini"
	validationURLKey   = "validation_url"
)

var (
	allowedChallengePaths = map[string]bool{
		"/signin/continue":    true,
		"/v3/signin/continue": true,
	}
	allowedChallengeQueryKeys = map[string]bool{
		"plt": true, "continue": true, "sarp": true, "scc": true, "flowName": true, "authuser": true,
	}
	authuserRe        = regexp.MustCompile(`^\d{1,3}$`)
	agyLoginPromptRe  = regexp.MustCompile(`(?i)\bagy\s+(?:acp\s+--login|auth\s+login|login)\b`)
	priorityErrorKeys = []string{
		"validation_url", "message", "data", "error", "detail",
		"details", "metadata", "reason", "text", "cause", "body", "response",
	}
)

// ValidateVerifiedGoogleChallengeURL 严格校验单个候选 URL 是否满足 Google #3501 白名单，任何不符即返回 ""。
func ValidateVerifiedGoogleChallengeURL(candidate string) string {
	if candidate == "" || len(candidate) > maxChallengeURLLen || !strings.HasPrefix(candidate, "https://") {
		return ""
	}
	for i := 0; i < len(candidate); i++ {
		c := candidate[i]
		if c <= 0x20 || c == 0x7f || c == '\\' || c == '#' {
			return ""
		}
	}
	afterScheme := candidate[len("https://"):]
	pathStart := strings.IndexByte(afterScheme, '/')
	if pathStart <= 0 {
		return ""
	}
	rawAuth := afterScheme[:pathStart]
	if strings.ContainsRune(rawAuth, '@') || (rawAuth != allowedOriginHost && rawAuth != allowedOriginHost+":443") {
		return ""
	}
	queryStart := strings.IndexByte(afterScheme[pathStart:], '?')
	if queryStart <= 0 {
		return ""
	}
	queryStart += pathStart
	if !allowedChallengePaths[afterScheme[pathStart:queryStart]] {
		return ""
	}
	rawQuery := afterScheme[queryStart+1:]
	if rawQuery == "" {
		return ""
	}
	for _, pair := range strings.Split(rawQuery, "&") {
		if pair == "" || !strings.ContainsRune(pair, '=') {
			return ""
		}
	}
	parsed, err := url.Parse(candidate)
	if err != nil {
		return ""
	}
	if parsed.Scheme != "https" || parsed.Hostname() != allowedOriginHost || parsed.User != nil || parsed.Fragment != "" {
		return ""
	}
	if port := parsed.Port(); port != "" && port != "443" {
		return ""
	}
	if !allowedChallengePaths[parsed.Path] {
		return ""
	}
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return ""
	}
	for k, vals := range q {
		if !allowedChallengeQueryKeys[k] || len(vals) != 1 {
			return ""
		}
	}
	if contVals := q["continue"]; len(contVals) != 1 || contVals[0] != expectedContinue {
		return ""
	}
	if strings.TrimSpace(q.Get("plt")) == "" {
		return ""
	}
	if vals, hasAuthUser := q["authuser"]; hasAuthUser {
		if len(vals) != 1 || !authuserRe.MatchString(vals[0]) {
			return ""
		}
	}
	parsed.Host = allowedOriginHost
	normalized := parsed.String()
	if len(normalized) > maxChallengeURLLen {
		return ""
	}
	return normalized
}

func isASCIIWhitespace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

func isIdentByte(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_'
}

func isPlainURLStopByte(c byte) bool {
	return c <= 0x20 || c == 0x7f || c == '"' || c == '\'' || c == '<' || c == '>' ||
		c == ')' || c == ']' || c == '}' || c == ',' || c == ';'
}

func decodeJSONValidationURLLiteral(src string, start int) (string, bool, int) {
	maxEnd := start + maxChallengeURLLen*2 + 64
	if maxEnd > len(src) {
		maxEnd = len(src)
	}
	var b strings.Builder
	invalid := false
	for i := start; i < len(src); {
		c := src[i]
		if c == '"' {
			if invalid {
				return "", false, i + 1
			}
			return b.String(), true, i + 1
		}
		if c < 0x20 || c == 0x7f {
			return "", false, i + 1
		}
		if i >= maxEnd {
			invalid = true
		}
		if c == '\\' {
			if !invalid && strings.HasPrefix(src[i:], `\u0026`) {
				b.WriteByte('&')
				if b.Len() > maxChallengeURLLen {
					invalid = true
				}
				i += 6
				continue
			}
			invalid = true
			if i+1 < len(src) {
				i += 2
			} else {
				i++
			}
			continue
		}
		if !invalid {
			b.WriteByte(c)
			if b.Len() > maxChallengeURLLen {
				invalid = true
			}
		}
		i++
	}
	return "", false, len(src)
}

func scanTextForChallengeURL(text string) string {
	for pos := 0; pos < len(text); {
		rel := strings.Index(text[pos:], validationURLKey)
		if rel < 0 {
			return ""
		}
		idx := pos + rel
		afterKey := idx + len(validationURLKey)
		pos = afterKey

		if idx > 0 && text[idx-1] == '"' && !(idx >= 2 && text[idx-2] == '\\') && afterKey < len(text) && text[afterKey] == '"' {
			cur := afterKey + 1
			for cur < len(text) && isASCIIWhitespace(text[cur]) {
				cur++
			}
			if cur >= len(text) || text[cur] != ':' {
				continue
			}
			cur++
			for cur < len(text) && isASCIIWhitespace(text[cur]) {
				cur++
			}
			if cur >= len(text) || text[cur] != '"' {
				continue
			}
			val, ok, endIdx := decodeJSONValidationURLLiteral(text, cur+1)
			if endIdx > pos {
				pos = endIdx
			}
			if ok {
				if verified := ValidateVerifiedGoogleChallengeURL(val); verified != "" {
					return verified
				}
			}
			continue
		}

		if idx > 0 && (isIdentByte(text[idx-1]) || text[idx-1] == '"') {
			continue
		}
		cur := afterKey
		for cur < len(text) && (text[cur] == ' ' || text[cur] == '\t') {
			cur++
		}
		if cur >= len(text) || text[cur] != ':' {
			continue
		}
		cur++
		for cur < len(text) && (text[cur] == ' ' || text[cur] == '\t') {
			cur++
		}
		if !strings.HasPrefix(text[cur:], "https://") {
			continue
		}
		end := cur
		limit := cur + maxChallengeURLLen + 1
		if limit > len(text) {
			limit = len(text)
		}
		for end < limit && !isPlainURLStopByte(text[end]) {
			end++
		}
		if end > pos {
			pos = end
		}
		cand := text[cur:end]
		if len(cand) <= maxChallengeURLLen && !strings.ContainsRune(cand, '\\') {
			if verified := ValidateVerifiedGoogleChallengeURL(cand); verified != "" {
				return verified
			}
		}
	}
	return ""
}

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

func walkForChallengeURL(v any, budget *scanBudget, depth int) string {
	if v == nil || budget.remChars <= 0 || depth > maxObjectDepth {
		return ""
	}
	switch x := v.(type) {
	case string:
		return scanTextForChallengeURL(budget.consume(x))
	case error:
		return scanTextForChallengeURL(budget.consume(x.Error()))
	case []any:
		if budget.remNodes <= 0 {
			return ""
		}
		budget.remNodes--
		for _, item := range x {
			if hit := walkForChallengeURL(item, budget, depth+1); hit != "" {
				return hit
			}
		}
	case map[string]any:
		if budget.remNodes <= 0 {
			return ""
		}
		budget.remNodes--
		if direct, ok := x[validationURLKey].(string); ok && direct != "" {
			if hit := ValidateVerifiedGoogleChallengeURL(budget.consume(direct)); hit != "" {
				return hit
			}
		}
		seen := map[string]bool{validationURLKey: true}
		for _, k := range priorityErrorKeys {
			if seen[k] {
				continue
			}
			seen[k] = true
			if val, exists := x[k]; exists {
				if hit := walkForChallengeURL(val, budget, depth+1); hit != "" {
					return hit
				}
			}
		}
		for k, val := range x {
			if seen[k] || budget.remChars <= 0 {
				continue
			}
			if hit := walkForChallengeURL(val, budget, depth+1); hit != "" {
				return hit
			}
		}
	}
	return ""
}

// ExtractVerifiedGoogleChallengeURL 从字符串、错误或结构化对象中提取并校验 #3501 验证链接（32 KiB 封顶）。
func ExtractVerifiedGoogleChallengeURL(raw any) string {
	if s, ok := raw.(string); ok {
		if len(s) > MaxVerificationScanChars {
			s = s[:MaxVerificationScanChars]
		}
		return scanTextForChallengeURL(s)
	}
	budget := &scanBudget{remChars: MaxVerificationScanChars, remNodes: maxObjectNodes}
	return walkForChallengeURL(raw, budget, 0)
}

// BuildAuthGuidance 生成带 unauthorized 关键词的脱敏登录修复指引。
func BuildAuthGuidance(sshEnvVar string) string {
	return MsgAuthGuidance(sshEnvVar)
}

// IsUnauthorizedError 在通用 401/未登录检测基础上补充 Antigravity CLI 专属登录引导短语匹配。
func IsUnauthorizedError(raw any) bool {
	if acpruntime.IsUnauthorizedError(raw) {
		return true
	}
	switch v := raw.(type) {
	case string:
		return agyLoginPromptRe.MatchString(v)
	case error:
		return v != nil && agyLoginPromptRe.MatchString(v.Error())
	default:
		return false
	}
}
