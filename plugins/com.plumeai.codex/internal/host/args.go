// Package host 实现单进程共享 codex app-server 宿主池、单飞启停、sqlite 瞬态重试、空闲超时与线程事件路由。
//
// args.go 提供安全参数过滤、strict-config 与版本门控、限流快照合并及通知参数提取辅助函数。
package host

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
)

var optOutNotificationMethods = []string{
	"remoteControl/status/changed",
	"item/commandExecution/terminalInteraction",
	"turn/diff/updated",
}

var (
	blockedShortValueFlags = map[string]bool{
		"-s": true,
		"-a": true,
	}
	blockedLongValueFlags = map[string]bool{
		"--sandbox":          true,
		"--ask-for-approval": true,
	}
	blockedLongStandaloneFlags = map[string]bool{
		"--yolo": true,
		"--dangerously-bypass-approvals-and-sandbox": true,
	}
	reSemver = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)
)

// FilterSafeExtraArgs 过滤用户额外传入的 CLI 参数，先由 enginekit.StripDangerousCLIArgs 剥离通用高危参数，
// 再拦截 Codex 特有的 -s / -a / -c 策略覆写形式。
func FilterSafeExtraArgs(args []string) []string {
	stripped := enginekit.StripDangerousCLIArgs(args)
	if len(stripped) == 0 {
		return nil
	}
	safe := make([]string, 0, len(stripped))
	for i := 0; i < len(stripped); i++ {
		raw := stripped[i]
		if raw == "" {
			continue
		}
		rawLower := strings.ToLower(raw)
		if blockedLongStandaloneFlags[rawLower] {
			continue
		}
		// 拦截 -c / --config 覆盖 approval_policy、sandbox_mode 或 sandbox_workspace_write。
		if raw == "-c" || rawLower == "--config" {
			if i+1 < len(stripped) && isBlockedConfigOverride(stripped[i+1]) {
				i++
				continue
			}
		}
		if eqIdx := strings.IndexByte(raw, '='); eqIdx > 0 {
			flag := raw[:eqIdx]
			flagLower := strings.ToLower(flag)
			if blockedShortValueFlags[flag] || blockedLongValueFlags[flagLower] || blockedLongStandaloneFlags[flagLower] {
				continue
			}
			if (flag == "-c" || flagLower == "--config") && isBlockedConfigOverride(raw[eqIdx+1:]) {
				continue
			}
		}
		if strings.HasPrefix(raw, "-c") && !strings.HasPrefix(raw, "--") && len(raw) > 2 {
			if isBlockedConfigOverride(raw[2:]) {
				continue
			}
		}
		if blockedShortValueFlags[raw] || blockedLongValueFlags[rawLower] {
			if i+1 < len(stripped) && !strings.HasPrefix(stripped[i+1], "-") {
				i++
			}
			continue
		}
		// 拦截短参数贴合形式（如 -sworkspace-write、-anever）。
		if (strings.HasPrefix(raw, "-s") || strings.HasPrefix(raw, "-a")) && !strings.HasPrefix(raw, "--") && len(raw) > 2 {
			continue
		}
		safe = append(safe, raw)
	}
	return safe
}

func isBlockedConfigOverride(expr string) bool {
	s := strings.TrimSpace(expr)
	if s == "" {
		return false
	}
	key := s
	if eq := strings.IndexByte(s, '='); eq >= 0 {
		key = s[:eq]
	}
	key = strings.ToLower(strings.Trim(strings.TrimSpace(key), `"'`))
	for _, prefix := range []string{"approval_policy", "approvals_reviewer", "sandbox_mode", "sandbox_workspace_write"} {
		if key == prefix || strings.HasPrefix(key, prefix+".") {
			return true
		}
	}
	return false
}

func hasStrictConfigFlag(args []string) bool {
	for _, arg := range args {
		if arg == "--strict-config" {
			return true
		}
		if strings.HasPrefix(arg, "--strict-config=") {
			val := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(arg, "--strict-config=")))
			if val != "false" && val != "0" {
				return true
			}
		}
	}
	return false
}

// ParseSemverTuple 从任意版本文本提取 [major, minor, patch] 三元组。
func ParseSemverTuple(version string) ([3]int, bool) {
	m := reSemver.FindStringSubmatch(version)
	if len(m) < 4 {
		return [3]int{}, false
	}
	maj, err1 := strconv.Atoi(m[1])
	min, err2 := strconv.Atoi(m[2])
	pat, err3 := strconv.Atoi(m[3])
	if err1 != nil || err2 != nil || err3 != nil {
		return [3]int{}, false
	}
	return [3]int{maj, min, pat}, true
}

// IsCodexVersionAtLeast 判断 version 是否大于等于指定主次修订版本。
func IsCodexVersionAtLeast(version string, major, minor, patch int) bool {
	parsed, ok := ParseSemverTuple(version)
	if !ok {
		return false
	}
	if parsed[0] != major {
		return parsed[0] > major
	}
	if parsed[1] != minor {
		return parsed[1] > minor
	}
	return parsed[2] >= patch
}

func mergeRateLimitSnapshots(prev, next *protocol.AccountRateLimitSnapshot) *protocol.AccountRateLimitSnapshot {
	if prev == nil {
		return next.Clone()
	}
	if next == nil {
		return prev.Clone()
	}
	merged := prev.Clone()
	if next.LimitID != nil {
		merged.LimitID = next.LimitID
	}
	if next.LimitName != nil {
		merged.LimitName = next.LimitName
	}
	if next.NormalModelSlug != nil {
		merged.NormalModelSlug = next.NormalModelSlug
	}
	if next.Primary != nil {
		w := *next.Primary
		merged.Primary = &w
	}
	if next.Secondary != nil {
		w := *next.Secondary
		merged.Secondary = &w
	}
	if next.Credits != nil {
		c := *next.Credits
		merged.Credits = &c
	}
	if next.SpendControlReached != nil {
		merged.SpendControlReached = next.SpendControlReached
	}
	if next.PlanType != nil {
		merged.PlanType = next.PlanType
	}
	if next.RateLimitReachedType != nil {
		merged.RateLimitReachedType = next.RateLimitReachedType
	}
	return merged
}

func nonEmptyString(v any) string {
	s, ok := v.(string)
	if !ok {
		return ""
	}
	return s
}

func extractThreadIDFromParams(params map[string]any) string {
	if params == nil {
		return ""
	}
	if s := nonEmptyString(params["threadId"]); s != "" {
		return s
	}
	if thread, ok := params["thread"].(map[string]any); ok {
		if s := nonEmptyString(thread["id"]); s != "" {
			return s
		}
	}
	return nonEmptyString(params["conversationId"])
}

func extractParentThreadIDFromThreadStarted(params map[string]any) (threadID, parentThreadID string) {
	if params == nil {
		return "", ""
	}
	thread, _ := params["thread"].(map[string]any)
	if thread != nil {
		threadID = nonEmptyString(thread["id"])
		parentThreadID = nonEmptyString(thread["parentThreadId"])
		if parentThreadID == "" {
			parentThreadID = nonEmptyString(thread["parent_thread_id"])
		}
		if parentThreadID == "" {
			parentThreadID = extractParentFromThreadSource(thread["source"])
		}
	}
	if threadID == "" {
		threadID = nonEmptyString(params["threadId"])
	}
	if parentThreadID == "" {
		parentThreadID = nonEmptyString(params["parentThreadId"])
	}
	if parentThreadID == "" {
		parentThreadID = extractParentFromThreadSource(params["source"])
	}
	return threadID, parentThreadID
}

func extractParentFromThreadSource(raw any) string {
	src, ok := raw.(map[string]any)
	if !ok || src == nil {
		return ""
	}
	sub, _ := src["subAgent"].(map[string]any)
	if sub == nil {
		sub, _ = src["sub_agent"].(map[string]any)
	}
	if sub == nil {
		return ""
	}
	spawn, _ := sub["thread_spawn"].(map[string]any)
	if spawn == nil {
		spawn, _ = sub["threadSpawn"].(map[string]any)
	}
	if spawn == nil {
		return ""
	}
	if id := nonEmptyString(spawn["parent_thread_id"]); id != "" {
		return id
	}
	return nonEmptyString(spawn["parentThreadId"])
}

func extractSubagentChildrenFromItemNotification(params map[string]any) (string, []string) {
	if params == nil {
		return "", nil
	}
	parentID := extractThreadIDFromParams(params)
	item, ok := params["item"].(map[string]any)
	if parentID == "" || !ok || item == nil {
		return parentID, nil
	}
	var children []string
	switch nonEmptyString(item["type"]) {
	case "collabAgentToolCall":
		raw, ok := item["receiverThreadIds"].([]any)
		if !ok {
			raw, _ = item["receiver_thread_ids"].([]any)
		}
		for _, entry := range raw {
			if id := nonEmptyString(entry); id != "" {
				children = append(children, id)
			}
		}
	case "subAgentActivity":
		id := nonEmptyString(item["agentThreadId"])
		if id == "" {
			id = nonEmptyString(item["agent_thread_id"])
		}
		if id != "" {
			children = append(children, id)
		}
	}
	return parentID, children
}
