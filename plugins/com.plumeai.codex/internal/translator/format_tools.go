// format_tools.go 实现网页搜索、计划步骤、协作子代理、图像生成与动态工具输出的格式化。
package translator

import (
	"fmt"
	"sort"
	"strings"
)

func extractWebSearchInput(item, action map[string]any) map[string]any {
	if action != nil {
		switch asString(action["type"]) {
		case "search":
			out := map[string]any{"action": "search"}
			if q := firstNonEmptyStr(asString(action["query"]), asString(item["query"])); q != "" {
				out["query"] = q
			}
			if qs, ok := action["queries"].([]any); ok && len(qs) > 0 {
				out["queries"] = qs
			}
			return out
		case "openPage", "open_page":
			out := map[string]any{"action": "openPage"}
			if u := asString(action["url"]); u != "" {
				out["url"] = u
			}
			return out
		case "findInPage", "find_in_page":
			out := map[string]any{"action": "findInPage"}
			if u := asString(action["url"]); u != "" {
				out["url"] = u
			}
			if pat := asString(action["pattern"]); pat != "" {
				out["pattern"] = pat
			}
			return out
		default:
			cp := make(map[string]any, len(action))
			for k, v := range action {
				cp[k] = v
			}
			return cp
		}
	}
	if q := asString(item["query"]); q != "" {
		return map[string]any{"query": q}
	}
	return map[string]any{}
}

func formatWebSearchOutput(item, action map[string]any) string {
	switch asString(action["type"]) {
	case "openPage", "open_page":
		if u := asString(action["url"]); u != "" {
			return "Opened page: " + u
		}
		return "Opened page."
	case "findInPage", "find_in_page":
		pat := asString(action["pattern"])
		u := asString(action["url"])
		if pat != "" && u != "" {
			return fmt.Sprintf("Searched %q in %s", pat, u)
		}
		if pat != "" {
			return fmt.Sprintf("Searched %q in page", pat)
		}
		return "Searched in page."
	}
	if q := firstNonEmptyStr(asString(action["query"]), asString(item["query"])); q != "" {
		return "Searched: " + q
	}
	if qs, ok := action["queries"].([]any); ok && len(qs) > 0 {
		strs := make([]string, 0, len(qs))
		for _, q := range qs {
			strs = append(strs, fmt.Sprint(q))
		}
		return "Searched: " + strings.Join(strs, ", ")
	}
	return "Web search completed."
}

func formatPlanSteps(plan []any, explanation string) string {
	var lines []string
	if explanation != "" {
		lines = append(lines, SanitizeUTF8(explanation))
	}
	for _, entry := range plan {
		rec, ok := entry.(map[string]any)
		if !ok || rec == nil {
			continue
		}
		step := asString(rec["step"])
		status := asString(rec["status"])
		marker := "[ ]"
		if status == "completed" {
			marker = "[x]"
		} else if status == "inProgress" {
			marker = "[~]"
		}
		lines = append(lines, fmt.Sprintf("- %s %s", marker, SanitizeUTF8(step)))
	}
	if len(lines) == 0 {
		return "Plan updated."
	}
	return strings.Join(lines, "\n")
}

func formatCollabAgentOutput(item map[string]any) string {
	if states, ok := item["agentsStates"].(map[string]any); ok && len(states) > 0 {
		ids := make([]string, 0, len(states))
		for id := range states {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		lines := make([]string, 0, len(ids))
		for _, tid := range ids {
			rec, _ := states[tid].(map[string]any)
			st := asString(rec["status"])
			if st == "" {
				st = "unknown"
			}
			if msg := asString(rec["message"]); msg != "" {
				lines = append(lines, fmt.Sprintf("%s: [%s] %s", tid, st, msg))
			} else {
				lines = append(lines, fmt.Sprintf("%s: [%s]", tid, st))
			}
		}
		if len(lines) > 0 {
			return strings.Join(lines, "\n")
		}
	}
	if st := asString(item["status"]); st != "" {
		return fmt.Sprintf("Collab agent %s.", st)
	}
	return "Collab agent completed."
}

func formatImageGenerationOutput(item map[string]any, revisedPrompt string) string {
	status := asString(item["status"])
	failure, _ := item["failure"].(map[string]any)
	if status == "failed" || failure != nil {
		if failure != nil {
			ft := asString(failure["type"])
			if ft == "usageLimitExceeded" {
				if lid := asString(failure["limitId"]); lid != "" {
					return fmt.Sprintf("Image generation usage limit exceeded (%s).", lid)
				}
				return "Image generation usage limit exceeded."
			}
			if msg := firstNonEmptyStr(asString(failure["message"]), ft); msg != "" {
				return msg
			}
		}
		if errStr := asString(item["error"]); errStr != "" {
			return errStr
		}
		return "Image generation failed."
	}
	savedPath := asString(item["savedPath"])
	rawRes := asString(item["result"])
	safeRes := savedPath
	if safeRes == "" && rawRes != "" && len(rawRes) <= 256 && !strings.HasPrefix(rawRes, "data:image/") {
		safeRes = rawRes
	}
	if revisedPrompt != "" && safeRes != "" {
		return revisedPrompt + "\n" + safeRes
	}
	if revisedPrompt != "" {
		return "Generated image: " + revisedPrompt
	}
	if safeRes != "" {
		return safeRes
	}
	return "Image generated."
}

func formatDynamicToolOutput(item map[string]any) string {
	if items, ok := item["contentItems"].([]any); ok {
		var parts []string
		for _, entry := range items {
			rec, ok := entry.(map[string]any)
			if !ok || rec == nil {
				continue
			}
			if t := asString(rec["text"]); t != "" {
				parts = append(parts, t)
				continue
			}
			if u := asString(rec["imageUrl"]); u != "" {
				parts = append(parts, fmt.Sprintf("[image: %s]", u))
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, "\n")
		}
	}
	if st := asString(item["status"]); st != "" {
		return fmt.Sprintf("Dynamic tool %s.", st)
	}
	return "Dynamic tool completed."
}
