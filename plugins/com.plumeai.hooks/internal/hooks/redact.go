// redact.go 提供纯标准库凭据与敏感令牌脱敏，确保钩子运行记录、命令展示、摘要与报错零密钥泄漏。
package hooks

import (
	"regexp"
	"strings"
)

const redactedMask = "[REDACTED]"

var (
	rePEMBlock      = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	reBearerAuth    = regexp.MustCompile(`(?i)\b(Bearer|Basic|Token)\s+[A-Za-z0-9._~+/=-]{8,}`)
	reKnownPrefixes = regexp.MustCompile(`\b(?:sk-(?:proj-|ant-|live-|test-)?[A-Za-z0-9_-]{12,}|gh[pousr]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_-]{16,}|xox[baprs]-[A-Za-z0-9-]{12,}|AIza[0-9A-Za-z_-]{20,}|AKIA[0-9A-Z]{16}|ASIA[0-9A-Z]{16})\b`)
	reKVSecret      = regexp.MustCompile(`(?i)(\b(?:api[_-]?key|access[_-]?token|refresh[_-]?token|auth[_-]?token|client[_-]?secret|secret[_-]?key|password|passwd|pwd|private[_-]?key|x-api-key|authorization|cookie)\b\s*[:=]\s*)(?:"[^"\r\n]*"|'[^'\r\n]*'|[^\s;,&"']+)`)
	reURLBasicAuth  = regexp.MustCompile(`(https?://[^/\s:@]+:)([^/\s@]+)(@)`)
)

// RedactText 对文本中的私钥、Bearer 令牌、常见云/平台密钥、URL 基本认证与敏感键值对进行脱敏替换。
func RedactText(in string) string {
	if strings.TrimSpace(in) == "" {
		return in
	}
	out := rePEMBlock.ReplaceAllString(in, redactedMask)
	out = reURLBasicAuth.ReplaceAllString(out, "${1}"+redactedMask+"${3}")
	out = reBearerAuth.ReplaceAllString(out, "$1 "+redactedMask)
	out = reKnownPrefixes.ReplaceAllString(out, redactedMask)
	out = reKVSecret.ReplaceAllString(out, "${1}"+redactedMask)
	return out
}

// RedactedCommandDisplay 返回脱敏后的钩子命令展示文本（用于运行记录与 UI 预览）。
func RedactedCommandDisplay(h HookDefinition) string {
	cmd := strings.TrimSpace(h.Command)
	if h.EffectiveMode() == ModeProcess && len(h.Args) > 0 {
		cmd = cmd + " " + strings.Join(h.Args, " ")
	}
	return RedactText(cmd)
}
