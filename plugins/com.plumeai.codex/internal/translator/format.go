// format.go 实现代理消息、思考摘要、文件变更与 MCP 工具结果的文本格式化。
package translator

import (
	"encoding/json"
	"fmt"
	"strings"
)

func extractAgentMessageText(item map[string]any) string {
	var baseText string
	if s, ok := item["text"].(string); ok {
		baseText = s
	} else if content, ok := item["content"].([]any); ok {
		var parts []string
		for _, entry := range content {
			if s, ok := entry.(string); ok {
				parts = append(parts, s)
				continue
			}
			if rec, ok := entry.(map[string]any); ok {
				if t, ok := rec["text"].(string); ok && t != "" {
					parts = append(parts, t)
				}
			}
		}
		baseText = strings.Join(parts, "")
	}

	qText := formatAgentMessageQuestions(item["questions"])
	if qText != "" {
		if baseText != "" {
			return baseText + "\n\n" + qText
		}
		return qText
	}
	return baseText
}

func formatAgentMessageQuestions(raw any) string {
	list, ok := raw.([]any)
	if !ok || len(list) == 0 {
		return ""
	}
	var blocks []string
	for i, entry := range list {
		if s, ok := entry.(string); ok {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				if len(list) > 1 {
					blocks = append(blocks, fmt.Sprintf("%d. %s", i+1, trimmed))
				} else {
					blocks = append(blocks, trimmed)
				}
			}
			continue
		}
		rec, ok := entry.(map[string]any)
		if !ok || rec == nil {
			continue
		}
		header := strings.TrimSpace(asString(rec["header"]))
		question := strings.TrimSpace(firstNonEmptyStr(
			asString(rec["question"]),
			asString(rec["title"]),
			asString(rec["text"]),
			asString(rec["prompt"]),
		))
		title := question
		if header != "" && question != "" && header != question {
			title = header + "：" + question
		} else if title == "" {
			title = header
		}
		if title == "" {
			continue
		}
		firstLine := title
		if len(list) > 1 {
			firstLine = fmt.Sprintf("%d. %s", i+1, title)
		}
		lines := []string{firstLine}
		if opts, ok := rec["options"].([]any); ok {
			for _, rawOpt := range opts {
				if s, ok := rawOpt.(string); ok {
					if lbl := strings.TrimSpace(s); lbl != "" {
						lines = append(lines, "   - "+lbl)
					}
					continue
				}
				if opt, ok := rawOpt.(map[string]any); ok {
					lbl := strings.TrimSpace(asString(opt["label"]))
					if lbl == "" {
						continue
					}
					desc := strings.TrimSpace(asString(opt["description"]))
					if desc != "" {
						lines = append(lines, fmt.Sprintf("   - %s：%s", lbl, desc))
					} else {
						lines = append(lines, "   - "+lbl)
					}
				}
			}
		}
		blocks = append(blocks, strings.Join(lines, "\n"))
	}
	return strings.Join(blocks, "\n\n")
}

func extractReasoningFallbackText(item map[string]any) string {
	if parts := extractTextList(item["summary"]); len(parts) > 0 {
		return strings.Join(parts, "\n\n")
	}
	if parts := extractTextList(item["content"]); len(parts) > 0 {
		return strings.Join(parts, "\n\n")
	}
	return asString(item["text"])
}

func extractTextList(raw any) []string {
	if s, ok := raw.(string); ok {
		if s == "" {
			return nil
		}
		return []string{s}
	}
	list, ok := raw.([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, entry := range list {
		if s, ok := entry.(string); ok && s != "" {
			out = append(out, s)
			continue
		}
		if rec, ok := entry.(map[string]any); ok {
			if t := asString(rec["text"]); t != "" {
				out = append(out, t)
			}
		}
	}
	return out
}

func resolveFileChangeToolName(changes []any) string {
	sawValid := false
	for _, entry := range changes {
		rec, ok := entry.(map[string]any)
		if !ok || rec == nil {
			continue
		}
		sawValid = true
		kind := strings.ToLower(strings.TrimSpace(formatFileChangeKind(rec["kind"])))
		if kind != "add" && kind != "create" {
			return "edit"
		}
	}
	if sawValid {
		return "write"
	}
	return "edit"
}

func extractPrimaryFileChangePath(changes []any) string {
	for _, entry := range changes {
		if rec, ok := entry.(map[string]any); ok {
			if p := strings.TrimSpace(asString(rec["path"])); p != "" {
				return p
			}
		}
	}
	return ""
}

func extractPrimaryFileChangeDiff(changes []any) (path, oldText, newText string) {
	for _, entry := range changes {
		rec, ok := entry.(map[string]any)
		if !ok || rec == nil {
			continue
		}
		p := strings.TrimSpace(asString(rec["path"]))
		if p == "" {
			continue
		}
		oldVal := firstNonEmptyStr(
			asString(rec["oldContent"]),
			asString(rec["old_content"]),
			asString(rec["oldText"]),
			asString(rec["old_text"]),
			asString(rec["before"]),
			asString(rec["original"]),
		)
		newVal := firstNonEmptyStr(
			asString(rec["newContent"]),
			asString(rec["new_content"]),
			asString(rec["newText"]),
			asString(rec["new_text"]),
			asString(rec["after"]),
			asString(rec["modified"]),
			asString(rec["content"]),
		)
		return p, oldVal, newVal
	}
	return "", "", ""
}

const (
	maxSingleFileChangeDiffBytes = 16 * 1024
	maxTotalFileChangeDiffBytes  = 64 * 1024
)

func formatFileChangesSummary(changes []any, status string) string {
	var sections []string
	diffBudget := maxTotalFileChangeDiffBytes
	for _, entry := range changes {
		rec, ok := entry.(map[string]any)
		if !ok || rec == nil {
			continue
		}
		p := asString(rec["path"])
		if p == "" {
			p = "(unknown)"
		}
		header := formatFileChangeKind(rec["kind"]) + " " + p
		// 仅裁掉首尾换行，保留 unified diff 上下文行首的单个前导空格。
		rawDiff := strings.Trim(asString(rec["diff"]), "\r\n")
		if strings.TrimSpace(rawDiff) != "" && diffBudget > 0 {
			limit := maxSingleFileChangeDiffBytes
			if limit > diffBudget {
				limit = diffBudget
			}
			bounded := TruncateUTF8Bytes(SanitizeUTF8(rawDiff), limit, "\n[...diff truncated]")
			diffBudget -= len(bounded)
			sections = append(sections, header+"\n"+bounded)
			continue
		}
		sections = append(sections, header)
	}
	if len(sections) > 0 {
		return strings.Join(sections, "\n\n")
	}
	if status == "declined" {
		return "File change declined."
	}
	return "No file changes."
}

func formatFileChangeKind(kind any) string {
	if s, ok := kind.(string); ok && s != "" {
		return s
	}
	if rec, ok := kind.(map[string]any); ok {
		t := asString(rec["type"])
		mp := firstNonEmptyStr(asString(rec["move_path"]), asString(rec["movePath"]))
		if t != "" && mp != "" {
			return fmt.Sprintf("%s (-> %s)", t, mp)
		}
		if t != "" {
			return t
		}
	}
	return "update"
}

func formatMcpToolResult(result map[string]any) string {
	var sections []string
	if content, ok := result["content"].([]any); ok {
		var lines []string
		for _, block := range content {
			if s, ok := block.(string); ok {
				lines = append(lines, s)
				continue
			}
			rec, ok := block.(map[string]any)
			if !ok || rec == nil {
				continue
			}
			if t := asString(rec["text"]); t != "" {
				lines = append(lines, t)
				continue
			}
			if asString(rec["type"]) == "image" {
				mime := asString(rec["mimeType"])
				if mime == "" {
					mime = "image"
				}
				lines = append(lines, fmt.Sprintf("[image: %s]", mime))
				continue
			}
			if res, ok := rec["resource"].(map[string]any); ok {
				if rt := firstNonEmptyStr(asString(res["text"]), asString(res["uri"])); rt != "" {
					lines = append(lines, rt)
				}
				continue
			}
			lines = append(lines, safePrettyJSON(rec))
		}
		if len(lines) > 0 {
			sections = append(sections, strings.Join(lines, "\n"))
		}
	}
	if sc, exists := result["structuredContent"]; exists && sc != nil {
		sections = append(sections, safePrettyJSON(sc))
	}
	if len(sections) > 0 {
		return strings.Join(sections, "\n")
	}
	return safePrettyJSON(result)
}

func safePrettyJSON(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}
