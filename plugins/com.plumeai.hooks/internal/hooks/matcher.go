// matcher.go 实现全事件 Matcher 匹配逻辑：支持空/"*" 通配、'|' 列表、正则表达式、工具名大小写/别名规范化与生命周期原因词。
package hooks

import (
	"fmt"
	"regexp"
	"strings"
)

var toolCanonicalAliases = map[string]string{
	"bash":        "bash",
	"read":        "read",
	"write":       "write",
	"edit":        "edit",
	"glob":        "glob",
	"grep":        "grep",
	"ls":          "ls",
	"webfetch":    "web_fetch",
	"web_fetch":   "web_fetch",
	"websearch":   "web_search",
	"web_search":  "web_search",
	"todowrite":   "todo_write",
	"todo_write":  "todo_write",
	"askuser":     "ask_user",
	"ask_user":    "ask_user",
	"submitplan":  "submit_plan",
	"submit_plan": "submit_plan",
	"bashoutput":  "bash_output",
	"bash_output": "bash_output",
}

// MatchTarget 提取某次事件触发时用于 Matcher 匹配的目标字符串。
func MatchTarget(in DispatchInput) string {
	switch in.Event {
	case EventPreToolUse, EventPermissionRequest, EventPostToolUse, EventPostToolUseFailure:
		return strings.TrimSpace(in.ToolName)
	case EventSessionStart:
		if strings.TrimSpace(in.Source) != "" {
			return strings.TrimSpace(in.Source)
		}
		return SessionStartStartup
	case EventStopFailure, EventSessionEnd:
		return strings.TrimSpace(in.Reason)
	default:
		return ""
	}
}

// ValidateMatcher 校验用户输入的 Matcher 语法（正则模式须可正常编译）。
func ValidateMatcher(matcher string) error {
	pattern := strings.TrimSpace(matcher)
	if pattern == "" || pattern == "*" || isSimplePipeList(pattern) {
		return nil
	}
	if _, err := regexp.Compile(pattern); err != nil {
		return fmt.Errorf("invalid matcher regex %q: %w", pattern, err)
	}
	return nil
}

// Matches 判断给定 matcher 是否命中指定事件与目标字符串。
func Matches(ev Event, matcher string, target string) (bool, error) {
	pattern := strings.TrimSpace(matcher)
	if pattern == "" || pattern == "*" {
		return true, nil
	}
	target = strings.TrimSpace(target)
	if target == "" {
		return false, nil
	}

	if isSimplePipeList(pattern) {
		for _, tok := range strings.Split(pattern, "|") {
			tok = strings.TrimSpace(tok)
			if tok == "" {
				continue
			}
			if tok == target {
				return true, nil
			}
			if IsToolEvent(ev) && sameToolName(tok, target) {
				return true, nil
			}
			if !IsToolEvent(ev) && strings.EqualFold(tok, target) {
				return true, nil
			}
		}
		return false, nil
	}

	re, err := regexp.Compile(pattern)
	if err != nil {
		return false, fmt.Errorf("invalid hook matcher regex %q: %w", pattern, err)
	}
	if re.MatchString(target) {
		return true, nil
	}
	if IsToolEvent(ev) {
		ciRe, ciErr := regexp.Compile("(?i)" + pattern)
		if ciErr == nil {
			if ciRe.MatchString(target) {
				return true, nil
			}
			if alias := canonicalToolName(target); alias != "" && ciRe.MatchString(alias) {
				return true, nil
			}
			if compact := strings.ReplaceAll(strings.ToLower(target), "_", ""); compact != "" && ciRe.MatchString(compact) {
				return true, nil
			}
		}
	}
	return false, nil
}

func isSimplePipeList(pattern string) bool {
	for _, r := range pattern {
		switch r {
		case '.', '*', '+', '?', '^', '$', '(', ')', '[', ']', '{', '}', '\\':
			return false
		}
	}
	return true
}

func sameToolName(a, b string) bool {
	if strings.EqualFold(a, b) {
		return true
	}
	ca := canonicalToolName(a)
	cb := canonicalToolName(b)
	return ca != "" && ca == cb
}

func canonicalToolName(name string) string {
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" {
		return ""
	}
	if mapped, ok := toolCanonicalAliases[low]; ok {
		return mapped
	}
	compact := strings.ReplaceAll(low, "_", "")
	if mapped, ok := toolCanonicalAliases[compact]; ok {
		return mapped
	}
	return low
}
