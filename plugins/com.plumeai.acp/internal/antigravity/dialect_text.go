// dialect_text.go 实现 Antigravity 文本与通知语义解析：
// 斜杠命令拆弹与屏蔽、子代理中继过滤、重试/配额/验证/中毒分类、过期压缩用量识别及 Prompt 裁剪。
package antigravity

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
)

const promptTruncationSuffix = "\n\n[...truncated to fit 176 KiB budget]"

var (
	relayedSubagentToolRe  = regexp.MustCompile(`(?i)^[0-9a-f]{8,}(?:-[0-9a-f]{4,})*:.+$`)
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
func DefuseSlashMentions(text string, knownCommands []acpkit.SlashCommand) string {
	if text == "" {
		return ""
	}
	known := map[string]bool{}
	for _, w := range WithheldCommands {
		known[strings.ToLower(strings.TrimLeft(strings.TrimSpace(w), "/"))] = true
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

// IsRelayedSubagentToolCall 判断是否为子代理中继工具调用 ID（<child-uuid>:<call-id>）。
func IsRelayedSubagentToolCall(toolCallID string) bool {
	trimmed := strings.TrimSpace(toolCallID)
	return trimmed != "" && relayedSubagentToolRe.MatchString(trimmed)
}

// ShouldIncludeToolCall 过滤中继子代理工具调用，避免污染父会话时间线。
func ShouldIncludeToolCall(toolCallID string) bool {
	return !IsRelayedSubagentToolCall(toolCallID)
}

// IsWithheldCommand 检查命令是否在隐藏拦截列表（如 logout）。
func IsWithheldCommand(name string) bool {
	norm := strings.ToLower(strings.TrimLeft(strings.TrimSpace(name), "/"))
	for _, w := range WithheldCommands {
		if norm == w {
			return true
		}
	}
	return false
}

// FilterSlashCommands 过滤掉被方言隐藏的斜杠命令（默认屏蔽 /logout）。
func FilterSlashCommands(commands []acpkit.SlashCommand) []acpkit.SlashCommand {
	if len(commands) == 0 {
		return []acpkit.SlashCommand{}
	}
	out := make([]acpkit.SlashCommand, 0, len(commands))
	for _, cmd := range commands {
		norm := strings.ToLower(strings.TrimLeft(strings.TrimSpace(cmd.Name), "/"))
		if norm != "" && !IsWithheldCommand(norm) {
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

// MaxNoticeBufferBytes 限制跨 chunk 告警缓冲的最大字节数，避免大段正文占用内存。
const MaxNoticeBufferBytes = 16 * 1024

var nonWarningNoticePrefixes = []string{
	"api key not valid",
	"agent execution error:",
	"agent connection was lost",
	"there was a network issue connecting to the server",
}

// MayStartNoticeChunk 判断单个流式正文片是否可能属于告警或含验证令牌，
// 普通正文返回 false 可零缓冲即时转发，告警分片则进入行/段缓冲避免跨 chunk 漏检与漏脱敏。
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

// ParseErrorOrQuotaNotice 对流式助手文本中的结构化告警进行分类：
// 带前导 ⚠ 走全量告警识别；无前导 ⚠ 仅放行精确锚定的非警告失败通知（单段且 <= 16 KiB），避免误伤正常正文。
func ParseErrorOrQuotaNotice(text string) *ErrorNotice {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil
	}
	if strings.HasPrefix(trimmed, "⚠") {
		return classifyNoticeText(trimmed, true)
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

// ParseRPCErrorNotice 对显式 JSON-RPC 错误文本进行验证拦截/配额/执行器错误分类（不要求前导 ⚠）。
func ParseRPCErrorNotice(text string) *ErrorNotice {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil
	}
	return classifyNoticeText(trimmed, false)
}

func classifyNoticeText(trimmed string, requireWarningPrefix bool) *ErrorNotice {
	poisoned := IsSessionPoisoned(trimmed)
	isSingleParagraph := !blankLineBreakRe.MatchString(trimmed)
	if verificationRequiredRe.MatchString(trimmed) {
		return &ErrorNotice{
			Code:                   "verification_required",
			Message:                sanitizeInlineMessage(RedactVerificationTokens(trimmed), 400),
			IsVerificationRequired: true,
			VerificationURL:        ExtractVerifiedGoogleChallengeURL(trimmed),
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

// IsSessionPoisoned 识别不可恢复的会话中毒错误（corrupted thought signature 须伴随 INVALID_ARGUMENT / 400）。
func IsSessionPoisoned(text string) bool {
	if text == "" {
		return false
	}
	if sessionPoisonedRe.MatchString(text) {
		return true
	}
	return corruptedThoughtSigRe.MatchString(text) && invalidArg400Re.MatchString(text)
}

// IsSessionLostError 识别服务端会话已丢失（如 Session not found）需要下次重建原生会话的错误。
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
		if agy, ok := m["antigravity"].(map[string]any); ok {
			if agy["compactionUsageIsStale"] == true || agy["stale"] == true {
				return true
			}
		}
	}
	return false
}

// PreprocessPrompt 预处理发送给 agy 的 Prompt：非用户消息前导 / 拆弹 + 176 KiB UTF-8 字节安全裁剪。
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
		return sliceUTF8ByBytes(out, maxBytes), true
	}
	head := sliceUTF8ByBytes(out, maxBytes-len(promptTruncationSuffix))
	return head + promptTruncationSuffix, true
}

func sliceUTF8ByBytes(s string, maxBytes int) string {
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
