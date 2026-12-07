// usage_error.go 对齐 Orca 的 Antigravity 配额失败分类：
// 解析 AGY_ERROR 结构化错误与交互式登录/限流特征（零原始 stderr 透传），输出 SignInHold 与退避提示。
package quota

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

const (
	FailureKindMissingCredentials = "missing-credentials"
	FailureKindNoSubscription     = "no-subscription"
	FailureKindRateLimited        = "rate-limited"
	FailureKindServer             = "server"
	FailureKindTimeout            = "timeout"
	FailureKindParse              = "parse"

	agyErrorPrefixLower = "agy_error:"
)

var (
	signedOutPhrases = []string{
		"authentication required. please visit the url",
		"not logged into antigravity",
		"not logged in",
		"not signed in",
		"not authenticated",
		"not-authenticated",
		"unauthenticated",
		"run agy login",
		"please sign in",
		"please log in",
		"sign in to antigravity",
		"no credentials",
		"authentication required",
	}
	retryAfterSecRe = regexp.MustCompile(`(?i)retry[-_\s]+after[:=\s]+(\d{1,4})\s*s?`)
)

type classifiedUsageFailure struct {
	kind          string
	signInHold    bool
	retryAfterSec int
	message       string
}

type structuredAgyError struct {
	Status    string `json:"status"`
	ErrorCode int    `json:"error_code"`
}

func stderrShowsInteractiveSignIn(stderrLower string) bool {
	return strings.Contains(stderrLower, "authentication required. please visit the url")
}

func classifyUsageFailure(rawStdout, stderrLower string) *classifiedUsageFailure {
	combined := rawStdout + "\n" + stderrLower
	for _, line := range strings.Split(combined, "\n") {
		idx := strings.Index(strings.ToLower(line), agyErrorPrefixLower)
		if idx < 0 {
			continue
		}
		payload := strings.TrimSpace(line[idx+len(agyErrorPrefixLower):])
		if !strings.HasPrefix(payload, "{") {
			continue
		}
		var se structuredAgyError
		if json.Unmarshal([]byte(payload), &se) != nil {
			continue
		}
		status := strings.ToUpper(strings.TrimSpace(se.Status))
		switch {
		case status == "UNAUTHENTICATED" || se.ErrorCode == 401:
			return &classifiedUsageFailure{
				kind:       FailureKindMissingCredentials,
				signInHold: true,
				message:    "配额查询未认证，请先在终端执行 agy acp --login 登录后重试。",
			}
		case status == "PERMISSION_DENIED" || se.ErrorCode == 403:
			return &classifiedUsageFailure{
				kind:       FailureKindNoSubscription,
				signInHold: true,
				message:    "当前账号已登录，但未开通 Antigravity 配额权限。",
			}
		case status == "RESOURCE_EXHAUSTED" || se.ErrorCode == 429:
			return &classifiedUsageFailure{
				kind:          FailureKindRateLimited,
				retryAfterSec: extractRetryAfterSec(combined),
				message:       "Antigravity 配额接口当前限流，已自动退避，请稍后重试。",
			}
		case se.ErrorCode >= 500 && se.ErrorCode < 600:
			return &classifiedUsageFailure{
				kind:    FailureKindServer,
				message: "Antigravity 配额服务暂时返回服务端异常，稍后自动重试。",
			}
		}
	}

	lowered := strings.ToLower(combined)
	for _, phrase := range signedOutPhrases {
		if strings.Contains(lowered, phrase) {
			return &classifiedUsageFailure{
				kind:       FailureKindMissingCredentials,
				signInHold: true,
				message:    "配额查询未认证，请先在终端执行 agy acp --login 登录后重试。",
			}
		}
	}
	if strings.Contains(lowered, "rate limit") || strings.Contains(lowered, "too many requests") || strings.Contains(lowered, "resource_exhausted") {
		return &classifiedUsageFailure{
			kind:          FailureKindRateLimited,
			retryAfterSec: extractRetryAfterSec(combined),
			message:       "Antigravity 配额接口当前限流，已自动退避，请稍后重试。",
		}
	}
	return nil
}

func extractRetryAfterSec(text string) int {
	m := retryAfterSecRe.FindStringSubmatch(text)
	if len(m) < 2 {
		return 0
	}
	sec, err := strconv.Atoi(m[1])
	if err != nil || sec <= 0 {
		return 0
	}
	if sec > 3600 {
		return 3600
	}
	return sec
}
