// brief_store.go 负责审阅简报的结构化入参解析（柔性字符串/数组兼容）、用户原话裁剪、
// 审阅简报业务详情定义以及 review/intent.md Markdown 渲染（纯标准库，零外部依赖与磁盘 I/O）。
package review

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

const (
	// IntentRelPath 是审阅简报在会话临时区内的固定相对路径。
	IntentRelPath = "review/intent.md"

	maxUtterancesKept = 12
	maxUtteranceRunes = 800
	maxTotalUttRunes  = 6000
	maxPlanBodyRunes  = 4000
)

// BriefInput 描述 review_brief 工具的结构化入参。
type BriefInput struct {
	Background     string   `json:"background"`
	Decisions      string   `json:"decisions,omitempty"`
	Implementation string   `json:"implementation"`
	Files          []string `json:"files,omitempty"`
	OutOfScope     string   `json:"out_of_scope,omitempty"`
	Unverified     string   `json:"unverified,omitempty"`
	Focus          string   `json:"focus,omitempty"`
}

// ApprovedPlanSummary 描述当前会话最近一次已批准计划的轻量只读摘要，供写入审阅简报 intent.md。
type ApprovedPlanSummary struct {
	Title string `json:"title,omitempty"`
	File  string `json:"file,omitempty"`
	Plan  string `json:"plan,omitempty"`
	Notes string `json:"notes,omitempty"`
}

// BriefDetails 是 review_brief 序列化到 ToolResult.Details 的结构化业务摘要，
// 供外部 TSX 工具卡片 review-brief-card 直接消费渲染。
type BriefDetails struct {
	CallID            string   `json:"callId,omitempty"`
	Path              string   `json:"path"`
	RelPath           string   `json:"relPath"`
	SessionID         string   `json:"sessionId,omitempty"`
	Background        string   `json:"background,omitempty"`
	Decisions         string   `json:"decisions,omitempty"`
	Implementation    string   `json:"implementation,omitempty"`
	Files             []string `json:"files,omitempty"`
	FileCount         int      `json:"fileCount"`
	OutOfScope        string   `json:"outOfScope,omitempty"`
	Unverified        string   `json:"unverified,omitempty"`
	Focus             string   `json:"focus,omitempty"`
	UserUtterances    int      `json:"userUtterances"`
	HasApprovedPlan   bool     `json:"hasApprovedPlan"`
	ApprovedPlanTitle string   `json:"approvedPlanTitle,omitempty"`
	ApprovedPlanFile  string   `json:"approvedPlanFile,omitempty"`
	BytesWritten      int      `json:"bytesWritten"`
}

// ParseBriefInput 解析并规范化 review_brief 的 JSON 入参（兼容字符串或字符串数组形式的文本字段）。
func ParseBriefInput(raw json.RawMessage) (BriefInput, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return BriefInput{}, errors.New("empty arguments")
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(raw, &wire); err != nil {
		return BriefInput{}, err
	}
	in := BriefInput{
		Background:     decodeFlexText(wire["background"]),
		Decisions:      decodeFlexText(wire["decisions"]),
		Implementation: decodeFlexText(wire["implementation"]),
		Files:          decodeFlexList(wire["files"]),
		OutOfScope:     decodeFlexText(wire["out_of_scope"]),
		Unverified:     decodeFlexText(wire["unverified"]),
		Focus:          decodeFlexText(wire["focus"]),
	}
	if in.OutOfScope == "" {
		in.OutOfScope = decodeFlexText(wire["outOfScope"])
	}
	if in.Background == "" && in.Implementation == "" {
		return BriefInput{}, errors.New("background or implementation is required")
	}
	return in, nil
}

// NormalizeUtterances 过滤空白并按最近条数与总字符预算裁剪会话用户原话，保证 intent.md 体积有界。
func NormalizeUtterances(raw []string) []string {
	var all []string
	for _, item := range raw {
		text := strings.TrimSpace(item)
		if text == "" {
			continue
		}
		all = append(all, truncateRunes(text, maxUtteranceRunes))
	}
	if len(all) > maxUtterancesKept {
		all = all[len(all)-maxUtterancesKept:]
	}
	total := 0
	var bounded []string
	for i := len(all) - 1; i >= 0; i-- {
		rLen := len([]rune(all[i]))
		if total+rLen > maxTotalUttRunes && len(bounded) > 0 {
			break
		}
		total += rLen
		bounded = append(bounded, all[i])
	}
	for i, j := 0, len(bounded)-1; i < j; i, j = i+1, j-1 {
		bounded[i], bounded[j] = bounded[j], bounded[i]
	}
	return bounded
}

// RenderIntentMarkdown 生成写入会话临时区 review/intent.md 的结构化审阅意图文档。
func RenderIntentMarkdown(in BriefInput, utterances []string, plan *ApprovedPlanSummary) string {
	var b strings.Builder
	b.WriteString("# Review Brief\n")

	writeSection := func(heading, body string) {
		body = strings.TrimSpace(body)
		if body == "" {
			return
		}
		b.WriteString("\n## ")
		b.WriteString(heading)
		b.WriteString("\n\n")
		b.WriteString(body)
		b.WriteString("\n")
	}

	writeSection("Background", in.Background)
	writeSection("Decisions", in.Decisions)
	writeSection("Implementation", in.Implementation)

	if len(in.Files) > 0 {
		b.WriteString("\n## Files\n\n")
		for _, f := range in.Files {
			b.WriteString("- `")
			b.WriteString(f)
			b.WriteString("`\n")
		}
	}

	writeSection("Review Focus", in.Focus)
	writeSection("Out of Scope", in.OutOfScope)
	writeSection("Unverified", in.Unverified)

	if len(utterances) > 0 {
		b.WriteString("\n## Session User Utterances\n\n")
		for i, u := range utterances {
			b.WriteString(fmt.Sprintf("%d. %s\n", i+1, strings.ReplaceAll(u, "\n", "\n   ")))
		}
	}

	if plan != nil && (strings.TrimSpace(plan.Title) != "" || strings.TrimSpace(plan.File) != "" || strings.TrimSpace(plan.Plan) != "") {
		b.WriteString("\n## Approved Plan Summary\n\n")
		if title := strings.TrimSpace(plan.Title); title != "" {
			b.WriteString("- Title: " + title + "\n")
		}
		if file := strings.TrimSpace(plan.File); file != "" {
			b.WriteString("- File: `" + filepath.ToSlash(file) + "`\n")
		}
		if body := strings.TrimSpace(plan.Plan); body != "" {
			b.WriteString("\n")
			b.WriteString(truncateRunes(body, maxPlanBodyRunes))
			b.WriteString("\n")
		}
		if notes := strings.TrimSpace(plan.Notes); notes != "" {
			b.WriteString("\n### Approval Notes\n\n")
			b.WriteString(notes)
			b.WriteString("\n")
		}
	}
	return b.String()
}

func decodeFlexText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var list []string
	if json.Unmarshal(raw, &list) == nil {
		var lines []string
		for _, item := range list {
			if t := strings.TrimSpace(item); t != "" {
				lines = append(lines, "- "+t)
			}
		}
		return strings.Join(lines, "\n")
	}
	return ""
}

func decodeFlexList(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var list []string
	if json.Unmarshal(raw, &list) == nil {
		return normalizeFileList(list)
	}
	var single string
	if json.Unmarshal(raw, &single) == nil {
		parts := strings.FieldsFunc(single, func(r rune) bool {
			return r == '\n' || r == ','
		})
		return normalizeFileList(parts)
	}
	return nil
}

func normalizeFileList(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		clean := strings.TrimSpace(raw)
		if clean == "" {
			continue
		}
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	return out
}

func truncateRunes(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return strings.TrimSpace(string(r[:maxRunes])) + "…"
}
