// notice.go 实现流式助手文本中的结构化告警识别、会话中毒/丢失检测、过期压缩用量识别与 Prompt 安全预处理。
package acpruntime

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
)

const (
	// MaxNoticeBufferBytes 限制跨 chunk 告警缓冲的最大字节数，避免大段正文占用内存。
	MaxNoticeBufferBytes = 16 * 1024
	// PromptBudgetBytes 是长 Prompt 安全裁剪默认字节上限（176 KiB）。
	PromptBudgetBytes = 176 * 1024

	promptTruncationSuffix = "\n\n[...truncated to fit 176 KiB budget]"
)

var (
	retryInvalidOutputRe   = regexp.MustCompile(`(?i)^⚠\x{FE0F}?\s*model\s+produced\s+invalid\s+output\.?`)
	retryAttemptRe         = regexp.MustCompile(`(?i)\(\s*(\d+)\s*/\s*(\d+)\s*\)|attempt\s+(\d+)\s*(?:of|/)\s*(\d+)`)
	verificationRequiredRe = regexp.MustCompile(`(?i)(?:⚠\x{FE0F}?\s*)?verification\s+required|#3501\b|\breason"?\s*:\s*"?VALIDATION_REQUIRED\b`)
	executorErrorRe        = regexp.MustCompile(`(?i)(?:⚠\x{FE0F}?\s*)?(?:agent\s+executor\s+error|failed\s+to\s+construct\s+executor|request\s+failed\s+(?:\(code\s+[45]\d{2}\)|with\s+(?:status|empty\s+body)\s+(?:\(code\s+)?[45]\d{2}))\b`)
	googleRPCStatusRe      = regexp.MustCompile(`^⚠\x{FE0F}?\s*(?:CANCELLED|UNKNOWN|INVALID_ARGUMENT|DEADLINE_EXCEEDED|NOT_FOUND|ALREADY_EXISTS|PERMISSION_DENIED|RESOURCE_EXHAUSTED|FAILED_PRECONDITION|ABORTED|OUT_OF_RANGE|UNIMPLEMENTED|INTERNAL|UNAVAILABLE|DATA_LOSS|UNAUTHENTICATED)\s*\(code\s+(?:[45]\d{2}|[1-9]|1[0-6])\)`)
	turnFailureNoticeRe    = regexp.MustCompile(`(?i)^(?:⚠\x{FE0F}?\s*)?(?:There was a network issue connecting to the server,\s*please try again\.|API key not valid\.\s*Please pass a valid API key\.|Agent execution error:\s*failed to create Gemini client:|Agent connection was lost and could not be re-established:\s*Failed to rebuild agent:)`)
	quotaLeadNoticeRe      = regexp.MustCompile(`(?i)^⚠\x{FE0F}?\s*(?:Individual quota reached|You have exhausted your (?:quota|capacity) on this model)\b`)
	quotaExhaustedRe       = regexp.MustCompile(`(?i)quota\s+exceeded|usage\s+limit|rate\s+limit\s+reached|model\s+quota\s+(?:exceeded|exhausted)|exhausted.*quota|resets?\s+in\s+\d+\s*(?:d|day|days|h|hr|hrs|hour|hours|m|min|mins|minute|minutes|s|sec|secs|second|seconds)\b`)
	sessionPoisonedRe      = regexp.MustCompile(`(?i)MODEL_PLACEHOLDER_|messages\.\d+\.content\.\d+(?:\.thinking\.signature:\s*Field\s+required|:\s*Invalid\s+` + "`" + `?signature` + "`" + `?\s+in\s+` + "`" + `?thinking` + "`" + `?\s+block)|failed\s+to\s+rebuild\s+agent:|failed\s+to\s+construct\s+executor:\s*plan\s+model\s+not\s+specified`)
	corruptedThoughtSigRe  = regexp.MustCompile(`(?i)corrupted\s+thought\s+signature`)
	invalidArg400Re        = regexp.MustCompile(`(?i)\bINVALID_ARGUMENT\b|\bcode\s+400\b|\bstatus\s+400\b|\b400\b`)
	sessionNotFoundRe      = regexp.MustCompile(`(?i)\bsession\s+not\s+found\b`)
	blankLineBreakRe       = regexp.MustCompile(`\r?\n[ \t]*\r?\n`)
	unknownModelErrorRe    = regexp.MustCompile(`(?i)unknown\s+model\s+id`)
	slashLineRe            = regexp.MustCompile(`^([ \t]*)/([a-zA-Z0-9._-]+)(.*)$`)
	leadingSlashRe         = regexp.MustCompile(`^([ \t]*)/`)
	durationPhraseRe       = regexp.MustCompile(`(?i)(?:resets?\s+in|try\s+again\s+in|retry\s+(?:in|after)|available\s+in|wait)\s+([0-9\s.,a-zA-Z]+)`)
	durationTokenRe        = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)\s*(days?|d|hours?|hrs?|hr|h|minutes?|mins?|min|m|seconds?|secs?|sec|s)\b`)
)

var nonWarningNoticePrefixes = []string{
	"api key not valid",
	"agent execution error:",
	"agent connection was lost",
	"there was a network issue connecting to the server",
}

// RetryNotice 描述可重试的无效模型输出告警。
type RetryNotice struct {
	Message      string
	Attempt      int
	RetryAfterMs int
}

// ErrorNotice 描述验证拦截、配额耗尽或执行器错误等结构化告警。
type ErrorNotice struct {
	Code                   string
	Message                string
	RetryAfterSeconds      int
	HasRetryAfter          bool
	PoisonSession          bool
	IsVerificationRequired bool
	VerificationURL        string
	FatalTurnError         bool
}

// DefuseSlashMentions 对非用户上下文行首的 /cmd 插入零宽空格 \u200B，放过 /path/to/file 路径。
func DefuseSlashMentions(text string, withheld []string, knownCommands []acpkit.SlashCommand) string {
	if text == "" {
		return ""
	}
	known := map[string]bool{}
	for _, w := range withheld {
		if clean := strings.ToLower(strings.TrimLeft(strings.TrimSpace(w), "/")); clean != "" {
			known[clean] = true
		}
	}
	for _, cmd := range knownCommands {
		if clean := strings.ToLower(strings.TrimLeft(strings.TrimSpace(cmd.Name), "/")); clean != "" {
			known[clean] = true
		}
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		m := slashLineRe.FindStringSubmatch(line)
		if len(m) != 4 {
			continue
		}
		indent, cmd, rest := m[1], m[2], m[3]
		if strings.HasPrefix(rest, "/") || strings.HasPrefix(rest, `\`) {
			continue
		}
		if known[strings.ToLower(cmd)] || rest == "" || isSlashRestDelim(rest[0]) {
			lines[i] = indent + "\u200B/" + cmd + rest
		}
	}
	return strings.Join(lines, "\n")
}

func isSlashRestDelim(c byte) bool {
	switch c {
	case ' ', '\t', '\r', ';', ',', '.', '!', '?', ')':
		return true
	default:
		return false
	}
}

// FilterSlashCommandsWithheld 过滤掉被方言隐藏的斜杠命令。
func FilterSlashCommandsWithheld(commands []acpkit.SlashCommand, withheld ...string) []acpkit.SlashCommand {
	if len(commands) == 0 {
		return []acpkit.SlashCommand{}
	}
	blocked := make(map[string]bool, len(withheld))
	for _, w := range withheld {
		if clean := strings.ToLower(strings.TrimLeft(strings.TrimSpace(w), "/")); clean != "" {
			blocked[clean] = true
		}
	}
	out := make([]acpkit.SlashCommand, 0, len(commands))
	for _, cmd := range commands {
		norm := strings.ToLower(strings.TrimLeft(strings.TrimSpace(cmd.Name), "/"))
		if norm != "" && !blocked[norm] {
			out = append(out, cmd)
		}
	}
	return out
}

// ParseRetryNotice 识别 "⚠ Model produced invalid output." 等带 ⚠ 前缀的重试提示。
func ParseRetryNotice(text string) *RetryNotice {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || !retryInvalidOutputRe.MatchString(trimmed) {
		return nil
	}
	notice := &RetryNotice{Message: sanitizeInlineMessage(trimmed, 400)}
	if m := retryAttemptRe.FindStringSubmatch(trimmed); len(m) >= 5 {
		raw := m[1]
		if raw == "" {
			raw = m[3]
		}
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			notice.Attempt = n
		}
	}
	if sec, ok := parseDurationSeconds(trimmed); ok {
		notice.RetryAfterMs = sec * 1000
	}
	return notice
}

// MayStartNoticeChunk 判断单个流式正文片是否可能属于告警或含验证令牌。
func MayStartNoticeChunk(chunk string) bool {
	trimmed := strings.TrimSpace(chunk)
	if trimmed == "" {
		return false
	}
	if strings.HasPrefix(trimmed, "⚠") {
		return true
	}
	lower := strings.ToLower(trimmed)
	if strings.Contains(lower, "validation_url") || strings.Contains(lower, "plt=") || strings.Contains(lower, "accounts.google.com") {
		return true
	}
	for _, pref := range nonWarningNoticePrefixes {
		if strings.HasPrefix(lower, pref) || (len(lower) >= 6 && len(lower) < len(pref) && strings.HasPrefix(pref, lower)) {
			return true
		}
	}
	return false
}

// ParseErrorOrQuotaNotice 对流式助手文本中的结构化告警进行分类。
func ParseErrorOrQuotaNotice(text string, extractURL func(any) string) *ErrorNotice {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil
	}
	if strings.HasPrefix(trimmed, "⚠") {
		return classifyNoticeText(trimmed, true, extractURL)
	}
	if len(trimmed) > MaxNoticeBufferBytes || blankLineBreakRe.MatchString(trimmed) {
		return nil
	}
	if turnFailureNoticeRe.MatchString(trimmed) {
		return &ErrorNotice{
			Code:           "executor_error",
			Message:        sanitizeInlineMessage(RedactVerificationTokens(trimmed), 400),
			PoisonSession:  IsSessionPoisoned(trimmed),
			FatalTurnError: true,
		}
	}
	return nil
}

// ParseRPCErrorNotice 对显式 JSON-RPC 错误文本进行验证拦截/配额/执行器错误分类。
func ParseRPCErrorNotice(text string, extractURL func(any) string) *ErrorNotice {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil
	}
	return classifyNoticeText(trimmed, false, extractURL)
}

func classifyNoticeText(trimmed string, requireWarningPrefix bool, extractURL func(any) string) *ErrorNotice {
	poisoned := IsSessionPoisoned(trimmed)
	isSingleParagraph := !blankLineBreakRe.MatchString(trimmed)
	if extractURL != nil && verificationRequiredRe.MatchString(trimmed) {
		verURL := extractURL(trimmed)
		return &ErrorNotice{
			Code:                   "verification_required",
			Message:                sanitizeInlineMessage(RedactVerificationTokens(trimmed), 400),
			IsVerificationRequired: true,
			VerificationURL:        verURL,
			PoisonSession:          poisoned,
			FatalTurnError:         true,
		}
	}
	if quotaLeadNoticeRe.MatchString(trimmed) || (isSingleParagraph && quotaExhaustedRe.MatchString(trimmed)) {
		sec, hasSec := parseDurationSeconds(trimmed)
		return &ErrorNotice{
			Code:              "quota_exhausted",
			Message:           sanitizeInlineMessage(RedactVerificationTokens(trimmed), 400),
			RetryAfterSeconds: sec,
			HasRetryAfter:     hasSec,
			PoisonSession:     poisoned,
			FatalTurnError:    true,
		}
	}
	if executorErrorRe.MatchString(trimmed) || (isSingleParagraph && (googleRPCStatusRe.MatchString(trimmed) || turnFailureNoticeRe.MatchString(trimmed))) {
		return &ErrorNotice{
			Code:           "executor_error",
			Message:        sanitizeInlineMessage(RedactVerificationTokens(trimmed), 400),
			PoisonSession:  poisoned,
			FatalTurnError: true,
		}
	}
	if poisoned && isSingleParagraph && (!requireWarningPrefix || strings.HasPrefix(trimmed, "⚠")) {
		return &ErrorNotice{
			Code:           "session_poisoned",
			Message:        sanitizeInlineMessage(RedactVerificationTokens(trimmed), 400),
			PoisonSession:  true,
			FatalTurnError: true,
		}
	}
	return nil
}

// IsSessionPoisoned 识别不可恢复的会话中毒错误。
func IsSessionPoisoned(text string) bool {
	if text == "" {
		return false
	}
	if sessionPoisonedRe.MatchString(text) {
		return true
	}
	return corruptedThoughtSigRe.MatchString(text) && invalidArg400Re.MatchString(text)
}

// IsSessionLostError 识别服务端会话已丢失（如 Session not found）需要重建原生会话的错误。
func IsSessionLostError(text string) bool {
	return text != "" && sessionNotFoundRe.MatchString(text)
}

// IsUnknownModelError 识别 Unknown model ID 错误。
func IsUnknownModelError(text string) bool {
	return text != "" && unknownModelErrorRe.MatchString(text)
}

// IsStaleCompactionUsage 检测是否为过期压缩上下文用量更新。
func IsStaleCompactionUsage(update map[string]any) bool {
	if len(update) == 0 {
		return false
	}
	if update["compactionUsageIsStale"] == true || update["stale"] == true {
		return true
	}
	if u, ok := update["usage"].(map[string]any); ok {
		if u["compactionUsageIsStale"] == true || u["stale"] == true {
			return true
		}
	}
	if m, ok := update["_meta"].(map[string]any); ok {
		if m["compactionUsageIsStale"] == true || m["stale"] == true {
			return true
		}
		for _, v := range m {
			if sub, ok2 := v.(map[string]any); ok2 {
				if sub["compactionUsageIsStale"] == true || sub["stale"] == true {
					return true
				}
			}
		}
	}
	return false
}

// PreprocessPrompt 预处理 Prompt：非用户消息前导 / 拆弹 + UTF-8 字节安全裁剪。
func PreprocessPrompt(text string, isUserMessage bool, maxBytes int) (string, bool) {
	if text == "" {
		return "", false
	}
	out := text
	if !isUserMessage && leadingSlashRe.MatchString(out) {
		out = leadingSlashRe.ReplaceAllString(out, "${1}\u200B/")
	}
	if maxBytes <= 0 {
		maxBytes = PromptBudgetBytes
	}
	if len(out) <= maxBytes {
		return out, false
	}
	if maxBytes <= len(promptTruncationSuffix) {
		return sliceUTF8Bytes(out, maxBytes), true
	}
	head := sliceUTF8Bytes(out, maxBytes-len(promptTruncationSuffix))
	return head + promptTruncationSuffix, true
}

func parseDurationSeconds(text string) (int, bool) {
	scope := text
	if m := durationPhraseRe.FindStringSubmatch(text); len(m) >= 2 {
		scope = m[1]
	}
	matches := durationTokenRe.FindAllStringSubmatch(scope, -1)
	if len(matches) == 0 {
		return 0, false
	}
	var total float64
	matched := false
	for _, m := range matches {
		val, err := strconv.ParseFloat(m[1], 64)
		if err != nil || math.IsNaN(val) || math.IsInf(val, 0) || val < 0 {
			continue
		}
		matched = true
		unit := strings.ToLower(m[2])
		switch {
		case strings.HasPrefix(unit, "d"):
			total += val * 86400
		case strings.HasPrefix(unit, "h"):
			total += val * 3600
		case strings.HasPrefix(unit, "m"):
			total += val * 60
		default:
			total += val
		}
	}
	if !matched {
		return 0, false
	}
	return int(math.Round(total)), true
}

func sanitizeInlineMessage(raw string, maxRunes int) string {
	var b strings.Builder
	for _, r := range raw {
		if (r >= 0 && r <= 0x08) || r == 0x0b || r == 0x0c || (r >= 0x0e && r <= 0x1f) || r == 0x7f {
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
	}
	cleaned := strings.TrimSpace(b.String())
	runes := []rune(cleaned)
	if len(runes) <= maxRunes {
		return cleaned
	}
	return strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
}

// sliceUTF8Bytes 在 UTF-8 字符边界内按最大字节数裁剪字符串。
func sliceUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || s == "" {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
