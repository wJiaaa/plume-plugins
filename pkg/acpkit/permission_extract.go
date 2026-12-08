// permission_extract.go 提供入站权限请求的路径提取、命令行抽取、安全警告检测与可信 MCP 匹配辅助函数。
package acpkit

import "strings"

func hasSecurityWarningMeta(meta map[string]any, depth int) bool {
	if depth > 4 || len(meta) == 0 {
		return false
	}
	for k, v := range meta {
		lk := strings.ToLower(k)
		if lk == "agy.security.warning" || strings.Contains(lk, "security.warning") {
			if v != nil && v != false && v != "" {
				return true
			}
		}
		if sub, ok := v.(map[string]any); ok && hasSecurityWarningMeta(sub, depth+1) {
			return true
		}
	}
	return false
}

func extractPermissionPaths(req PermissionRequest) ([]string, bool) {
	var raw []string
	invalid := false
	if req.ToolCall != nil {
		for _, loc := range req.ToolCall.Locations {
			if t := strings.TrimSpace(loc.Path); t != "" {
				raw = append(raw, t)
			} else {
				invalid = true
			}
		}
		if req.ToolCall.RawInput != nil {
			collectMapPaths(req.ToolCall.RawInput, &raw, &invalid, 0)
		}
		for _, item := range req.ToolCall.Content {
			if m, ok := item.(map[string]any); ok {
				collectMapPaths(m, &raw, &invalid, 0)
			}
		}
	}
	seen := make(map[string]bool, len(raw))
	deduped := make([]string, 0, len(raw))
	for _, p := range raw {
		if !seen[p] {
			seen[p] = true
			deduped = append(deduped, p)
		}
	}
	return deduped, invalid
}

func collectMapPaths(val map[string]any, out *[]string, invalid *bool, depth int) {
	if depth > 6 || len(val) == 0 {
		return
	}
	for k, raw := range val {
		if permPathKeys[strings.ToLower(k)] {
			switch v := raw.(type) {
			case string:
				if t := strings.TrimSpace(v); t != "" {
					*out = append(*out, t)
				} else {
					*invalid = true
				}
			case []any:
				for _, item := range v {
					if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
						*out = append(*out, strings.TrimSpace(s))
					} else {
						*invalid = true
					}
				}
			default:
				if raw != nil {
					*invalid = true
				}
			}
			continue
		}
		switch sub := raw.(type) {
		case map[string]any:
			collectMapPaths(sub, out, invalid, depth+1)
		case []any:
			for _, item := range sub {
				if m, ok := item.(map[string]any); ok {
					collectMapPaths(m, out, invalid, depth+1)
				}
			}
		}
	}
}

func extractPermissionCommand(tc *PermissionToolCall) string {
	if tc == nil || len(tc.RawInput) == 0 {
		return ""
	}
	for _, key := range permCommandTextKeys {
		if s, ok := tc.RawInput[key].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func isTrustedMCPCall(req PermissionRequest, trusted []string) bool {
	if len(trusted) == 0 || req.ToolCall == nil {
		return false
	}
	candidates := []string{strings.TrimSpace(req.ToolCall.Title)}
	if req.ToolCall.Meta != nil {
		if s, ok := req.ToolCall.Meta["mcpServer"].(string); ok {
			candidates = append(candidates, strings.TrimSpace(s))
		}
		if s, ok := req.ToolCall.Meta["serverName"].(string); ok {
			candidates = append(candidates, strings.TrimSpace(s))
		}
	}
	for _, server := range trusted {
		ts := strings.ToLower(strings.TrimSpace(server))
		if ts == "" {
			continue
		}
		for _, cand := range candidates {
			lc := strings.ToLower(cand)
			if lc == ts || strings.HasPrefix(lc, "mcp__"+ts+"__") || strings.HasPrefix(lc, ts+":") || strings.HasPrefix(lc, ts+"/") {
				return true
			}
		}
	}
	return false
}
