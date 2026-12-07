// errors.go 实现基于 codexErrorInfoTag 优先的结构化错误归类与可读中文文案格式化。
package translator

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
)

// TurnError 表示 Codex 回合或错误通知中的结构化错误载荷。
type TurnError struct {
	Message           string
	CodexErrorInfo    any
	AdditionalDetails string
}

// FormattedError 是归类后的错误消息与鉴权/限流标记。
type FormattedError struct {
	Message          string
	IsAuthError      bool
	IsRateLimitError bool
	Tag              string
}

var (
	reStrictAuthMessage = regexp.MustCompile(`(?i)\b(?:http\s*(?:status\s*)?(?:code\s*)?[:=]?\s*401|status(?:[_\s]+code)?\s*[:=]?\s*401|401\s+unauthorized|unauthorized\s*\(?\s*401\s*\)?|missing\s+bearer|invalid\s+bearer|bearer\s+token|invalid_api_key|incorrect\s+api\s+key|authentication_error|token_expired|token\s+expired|token_revoked|token_invalidated|refresh_token_reused|invalid_grant|not\s+logged\s+in|login\s+required|re-?authenticate)\b`)
	reRateLimitMessage  = regexp.MustCompile(`(?i)\b(?:http\s*(?:status\s*)?:?\s*429|status(?:\s+code)?\s*[:=]?\s*429|rate[_\s-]?limit(?:ed|\s+exceeded)?|too\s+many\s+requests|usage\s+limit\s+exceeded|quota\s+exceeded)\b`)
)

// IsPoisonedThreadError 检测会话加密历史不可恢复错误（如 invalid_encrypted_content），需下一轮重建新线程。
func IsPoisonedThreadError(text string) bool {
	return text != "" && strings.Contains(strings.ToLower(text), "invalid_encrypted_content")
}

// FormatCodexError 优先依据 codexErrorInfoTag 归类错误，并辅以托管错误码与收紧的 401/429 判定（不误判裸 Unauthorized）。
func FormatCodexError(err *TurnError) FormattedError {
	var rawMsg, details string
	var info any
	if err != nil {
		rawMsg = SanitizeUTF8(strings.TrimSpace(err.Message))
		details = SanitizeUTF8(strings.TrimSpace(err.AdditionalDetails))
		info = err.CodexErrorInfo
	}
	combined := rawMsg
	if details != "" {
		if rawMsg != "" && !strings.Contains(rawMsg, details) {
			combined = fmt.Sprintf("%s (%s)", rawMsg, details)
		} else if rawMsg == "" {
			combined = details
		}
	}

	tag := protocol.CodexErrorInfoTag(info)
	httpStatus, hasStatus := extractHTTPStatusCode(info)

	if managedMsg, managedCode, managedLimit, ok := classifyManagedCodexError(rawMsg, details, info); ok {
		if tag == "" {
			tag = managedCode
		}
		return FormattedError{
			Message:          managedMsg,
			IsRateLimitError: managedLimit,
			Tag:              tag,
		}
	}

	isAuth := false
	isRateLimit := false
	switch {
	case tag == "unauthorized" || (hasStatus && httpStatus == 401):
		isAuth = true
	case tag == "usageLimitExceeded" || tag == "rateLimitExceeded" || (hasStatus && httpStatus == 429):
		isRateLimit = true
	case tag != "sandboxError":
		if combined != "" && reStrictAuthMessage.MatchString(combined) {
			isAuth = true
		}
		if combined != "" && reRateLimitMessage.MatchString(combined) {
			isRateLimit = true
		}
	}

	return FormattedError{
		Message:          formatTaggedMessage(tag, combined, httpStatus, hasStatus, info),
		IsAuthError:      isAuth,
		IsRateLimitError: isRateLimit,
		Tag:              tag,
	}
}

// FormatErrorMessage 将普通 Go error（含 *protocol.RPCError 结构化 Data）格式化为可读中文文案。
func FormatErrorMessage(err error) string {
	if err == nil {
		return FormatCodexError(nil).Message
	}
	var rpcErr *protocol.RPCError
	if errors.As(err, &rpcErr) && rpcErr != nil {
		return FormatCodexError(turnErrorFromRPCError(rpcErr)).Message
	}
	return FormatCodexError(&TurnError{Message: err.Error()}).Message
}

func formatTaggedMessage(tag, detail string, httpStatus int, hasStatus bool, info any) string {
	statusSuffix := ""
	if hasStatus {
		statusSuffix = fmt.Sprintf("（HTTP %d）", httpStatus)
	}
	switch tag {
	case "unauthorized":
		if detail != "" {
			return "Codex 鉴权失败（请先在终端运行 `codex login` 重新登录）：" + detail
		}
		return "Codex 鉴权失败，请先在终端运行 `codex login` 重新登录。"
	case "usageLimitExceeded":
		if detail != "" {
			return "Codex 额度已达上限：" + detail
		}
		return "Codex 使用额度已达上限，请稍后再试。"
	case "rateLimitExceeded":
		if detail != "" {
			return "Codex 请求频率受限：" + detail
		}
		return "Codex 请求频率受限，请稍后重试。"
	case "sessionBudgetExceeded":
		if detail != "" {
			return "Codex 会话预算已达上限：" + detail
		}
		return "当前会话已达到预算上限，请调整预算或开启新会话。"
	case "apiKeySpendLimitExceeded", "projectSpendLimitExceeded", "organizationSpendLimitExceeded":
		if detail != "" {
			return "Codex 费用限额已达上限：" + detail
		}
		return "Codex 费用限额已达上限，请检查账户配额。"
	case "contextWindowExceeded":
		if detail != "" {
			return "上下文窗口超限：" + detail
		}
		return "对话上下文已超出模型窗口上限。"
	case "serverOverloaded":
		if detail != "" {
			return "Codex 服务过载：" + detail
		}
		return "Codex 服务当前过载，请稍后重试。"
	case "sandboxError":
		if detail != "" {
			return "沙箱执行受限：" + detail
		}
		return "沙箱执行受限。"
	case "cyberPolicy":
		if detail != "" {
			return "触发安全策略限制（cyberPolicy）：" + detail
		}
		return "请求触发安全策略限制（cyberPolicy），已被 Codex 拦截。"
	case "bioPolicy":
		if detail != "" {
			return "触发安全策略限制（bioPolicy）：" + detail
		}
		return "请求触发安全策略限制（bioPolicy），已被 Codex 拦截。"
	case "misalignmentPolicyViolation":
		if detail != "" {
			return "触发安全合规策略拦截：" + detail
		}
		return "请求触发安全合规策略拦截，已被 Codex 终止。"
	case "responseTooManyFailedAttempts":
		if detail != "" {
			return fmt.Sprintf("Codex 上游响应多次重试失败%s：%s", statusSuffix, detail)
		}
		return fmt.Sprintf("Codex 上游响应连续多次重试失败%s，请稍后再试。", statusSuffix)
	case "responseStreamDisconnected":
		if detail != "" {
			return fmt.Sprintf("Codex 响应流意外断开%s：%s", statusSuffix, detail)
		}
		return fmt.Sprintf("与 Codex 上游的响应流意外断开%s，请稍后重试。", statusSuffix)
	case "responseStreamConnectionFailed":
		if detail != "" {
			return fmt.Sprintf("Codex 响应流连接失败%s：%s", statusSuffix, detail)
		}
		return fmt.Sprintf("Codex 响应流连接失败%s，请检查网络或代理设置。", statusSuffix)
	case "httpConnectionFailed":
		if hasStatus && httpStatus == 401 {
			if detail != "" {
				return "Codex HTTP 鉴权失败（HTTP 401，请先在终端运行 `codex login` 重新登录）：" + detail
			}
			return "Codex HTTP 鉴权失败（HTTP 401），请先在终端运行 `codex login` 重新登录。"
		}
		if detail != "" {
			return fmt.Sprintf("Codex HTTP 连接失败%s：%s", statusSuffix, detail)
		}
		return fmt.Sprintf("Codex HTTP 连接失败%s，请检查网络或代理设置。", statusSuffix)
	case "activeTurnNotSteerable":
		kindSuffix := ""
		if tk := extractActiveTurnKind(info); tk != "" {
			kindSuffix = fmt.Sprintf("（%s）", tk)
		}
		if detail != "" {
			return fmt.Sprintf("当前回合暂不支持中途追问%s：%s", kindSuffix, detail)
		}
		return fmt.Sprintf("当前回合状态暂不支持中途追问%s。", kindSuffix)
	case "modelNotFound":
		if detail != "" {
			return "指定的 Codex 模型不可用：" + detail
		}
		return "指定的 Codex 模型不存在或当前账户无权使用。"
	case "badRequest":
		if detail != "" {
			return "Codex 请求参数无效：" + detail
		}
		return "Codex 请求参数无效。"
	case "internalServerError":
		if detail != "" {
			return "Codex 服务端内部错误：" + detail
		}
		return "Codex 服务端内部错误，请稍后重试。"
	default:
		if detail != "" {
			return detail
		}
		if tag != "" {
			return fmt.Sprintf("Codex 错误（%s）", tag)
		}
		return "Codex 执行失败。"
	}
}

func extractHTTPStatusCode(info any) (int, bool) {
	rec, ok := info.(map[string]any)
	if !ok || rec == nil {
		return 0, false
	}
	if f, ok := asFiniteFloat(rec["httpStatusCode"]); ok {
		return int(f), true
	}
	for _, val := range rec {
		if nested, ok := val.(map[string]any); ok {
			if f, ok := asFiniteFloat(nested["httpStatusCode"]); ok {
				return int(f), true
			}
		}
	}
	return 0, false
}

func extractActiveTurnKind(info any) string {
	rec, ok := info.(map[string]any)
	if !ok || rec == nil {
		return ""
	}
	if s, ok := rec["turnKind"].(string); ok && s != "" {
		return s
	}
	if nested, ok := rec["activeTurnNotSteerable"].(map[string]any); ok {
		if s, ok := nested["turnKind"].(string); ok {
			return s
		}
	}
	return ""
}

func classifyManagedCodexError(rawMsg, details string, info any) (msg, code string, isRateLimit, ok bool) {
	corpus := strings.TrimSpace(rawMsg + " " + details)
	code = extractManagedErrorCode(info, rawMsg, details)
	if code == "" && strings.Contains(corpus, "has reached their Subscription Sharing usage limit") {
		code = "subscription_sharing_usage_limit_exceeded"
	}
	if code == "" && IsPoisonedThreadError(corpus) {
		code = "invalid_encrypted_content"
	}
	switch code {
	case "invalid_encrypted_content":
		return "Codex 无法校验当前会话的加密对话历史（invalid_encrypted_content），下一条消息将自动新建会话继续。", code, false, true
	case "subscription_sharing_usage_limit_exceeded":
		return "ChatGPT 共享订阅额度已用尽，请检查 ChatGPT 用量设置或稍后再试。", code, true, true
	case "subscription_sharing_workplace_individual_usage_limit_exceeded":
		return "当前工作区在外部应用使用 ChatGPT 的额度已达上限，请联系管理员提升限额。", code, true, true
	case "subscription_sharing_usage_unavailable", "subscription_sharing_v2_user_unavailable", "subscription_sharing_user_unavailable":
		return "ChatGPT 共享连接暂不可用，请稍后重试。", code, false, true
	case "subscription_sharing_v2_user_not_eligible", "subscription_sharing_user_not_eligible":
		return "当前账号或工作区不支持 ChatGPT 订阅共享，请检查共享策略或更换提供方。", code, false, true
	case "subscription_sharing_unsupported_capability":
		if strings.Contains(corpus, "tool 'namespace'") {
			return "Codex 使用了 ChatGPT 共享不支持的工具命名空间（tool namespace），请更换提供方重试。", code, false, true
		}
		if strings.Contains(corpus, "additional_tools") {
			return "Codex 发送了 ChatGPT 共享不支持的输入项（additional_tools），请更换提供方重试。", code, false, true
		}
		return "Codex 使用了 ChatGPT 共享暂不支持的功能，请更换提供方重试。", code, false, true
	case "subscription_sharing_v2_client_not_enabled":
		return "当前应用未启用该 ChatGPT 共享连接，请检查授权设置。", code, false, true
	case "subscription_sharing_v2_route_not_supported", "subscription_sharing_route_not_supported":
		return "ChatGPT 共享连接不支持当前请求路由。", code, false, true
	case "subscription_sharing_v2_invalid_user", "subscription_sharing_invalid_user":
		return "ChatGPT 无法验证当前共享连接，请检查登录账号与共享权限。", code, false, true
	case "chatpass_v2_scope_not_authorized", "chatpass_v2_invalid_authorization_context":
		return "当前 ChatGPT 授权范围不足或上下文无效，请检查共享连接权限。", code, false, true
	default:
		return "", "", false, false
	}
}

func extractManagedErrorCode(info any, texts ...string) string {
	readObjCode := func(v any) string {
		rec, ok := v.(map[string]any)
		if !ok || rec == nil {
			return ""
		}
		if sub, ok := rec["error"].(map[string]any); ok {
			rec = sub
		}
		if c, ok := rec["code"].(string); ok && strings.TrimSpace(c) != "" {
			return strings.TrimSpace(c)
		}
		return ""
	}
	if c := readObjCode(info); c != "" {
		return c
	}
	for _, t := range texts {
		trimmed := strings.TrimSpace(t)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "{") {
			var parsed any
			if json.Unmarshal([]byte(trimmed), &parsed) == nil {
				if c := readObjCode(parsed); c != "" {
					return c
				}
			}
		}
		for _, known := range []string{
			"invalid_encrypted_content",
			"subscription_sharing_usage_limit_exceeded",
			"subscription_sharing_workplace_individual_usage_limit_exceeded",
			"subscription_sharing_usage_unavailable",
			"subscription_sharing_unsupported_capability",
			"subscription_sharing_v2_user_not_eligible",
			"subscription_sharing_user_not_eligible",
			"subscription_sharing_v2_client_not_enabled",
			"subscription_sharing_v2_route_not_supported",
			"subscription_sharing_route_not_supported",
			"subscription_sharing_v2_invalid_user",
			"subscription_sharing_invalid_user",
			"subscription_sharing_v2_user_unavailable",
			"subscription_sharing_user_unavailable",
			"chatpass_v2_scope_not_authorized",
			"chatpass_v2_invalid_authorization_context",
		} {
			if strings.Contains(trimmed, known) {
				return known
			}
		}
	}
	return ""
}

func asFiniteFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	default:
		return 0, false
	}
}
