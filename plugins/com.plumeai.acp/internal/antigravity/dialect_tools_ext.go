// dialect_tools_ext.go 实现基于 acpkit.FileDiff 的 AGY 结构化 Diff 提取（含 5 态前像枚举）、合并截断及 Shell 外壳解包。
package antigravity

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

// NormalizedToolDiff 复用标准 acpkit.FileDiff，携带 5 态前像枚举（present/missing/empty/deleted/unknown）。
type NormalizedToolDiff = acpkit.FileDiff

var (
	posixShellWrapperRe = regexp.MustCompile(`(?is)^(?:/usr/bin/env\s+)?(?:/(?:usr/)?(?:local/)?bin/)?(?:zsh|bash|sh|fish|dash|ksh|ash)\s+-[a-z]*c[a-z]*\s+(.+)$`)
	cmdShellWrapperRe   = regexp.MustCompile(`(?is)^(?:[a-z]:\\[^\s]*\\)?cmd(?:\.exe)?(?:\s+/[a-z])*\s+/c\s+(.+)$`)
	psShellWrapperRe    = regexp.MustCompile(`(?is)^(?:[a-z]:\\[^\s]*\\)?(?:pwsh|powershell)(?:\.exe)?(?:\s+(?:-[a-z]+(?:\s+[^\s-]+)?))*\s+-(?:command|c)\s+(.+)$`)
)

func extractToolDiffs(rec map[string]any, locs []acpkit.ToolLocation, rawInput map[string]any) []NormalizedToolDiff {
	fbLoc := ""
	if len(locs) > 0 {
		fbLoc = strings.TrimSpace(locs[0].Path)
	}
	fbIn := strings.TrimSpace(stringVal(rawInput["path"]))

	var out []NormalizedToolDiff
	collect := func(raw any) {
		arr, ok := raw.([]any)
		if !ok || len(arr) == 0 {
			return
		}
		for _, item := range arr {
			entry, ok := item.(map[string]any)
			if !ok {
				continue
			}
			var block map[string]any
			if strings.EqualFold(strings.TrimSpace(stringVal(entry["type"])), "diff") {
				block = entry
			} else if sub, ok := entry["content"].(map[string]any); ok && strings.EqualFold(strings.TrimSpace(stringVal(sub["type"])), "diff") {
				block = sub
			}
			if block == nil {
				continue
			}
			p := strings.TrimSpace(firstString(block, "path", "filePath", "file_path"))
			if p == "" {
				p = fbLoc
			}
			if p == "" {
				p = fbIn
			}
			if p == "" {
				continue
			}

			oldRaw, oldKeyPresent := lookupDiffField(block, "oldText", "old_text", "before", "old")
			newRaw, newKeyPresent := lookupDiffField(block, "newText", "new_text", "after", "new")
			deleted, _ := block["deleted"].(bool)
			explicitState := pluginapi.EngineFilePreImageState(strings.TrimSpace(stringVal(block["preImageState"])))

			diff := acpkit.FileDiff{
				Path:    p,
				Deleted: deleted,
			}
			if oldKeyPresent && oldRaw != nil {
				if s, ok := oldRaw.(string); ok {
					diff.HasOld = true
					diff.OldText = acpkit.TruncateDiffText(s, DiffMaxBytes)
				}
			}
			if newKeyPresent && newRaw != nil {
				if s, ok := newRaw.(string); ok {
					diff.HasNew = true
					diff.NewText = acpkit.TruncateDiffText(s, DiffMaxBytes)
				}
			}
			if !diff.HasOld && !diff.HasNew && !diff.Deleted && !pluginapi.ValidEngineFilePreImageState(explicitState) {
				continue
			}
			switch {
			case pluginapi.ValidEngineFilePreImageState(explicitState):
				diff.PreImageState = explicitState
			case diff.Deleted:
				diff.PreImageState = pluginapi.EngineFilePreImageDeleted
			case !diff.HasOld && oldKeyPresent && oldRaw == nil && diff.HasNew:
				// ACP 显式传 oldText: null 且给出 newText 表示新建文件（前像 missing）。
				diff.PreImageState = pluginapi.EngineFilePreImageMissing
			default:
				diff.PreImageState = acpkit.InferPreImageState(diff)
			}
			out = append(out, diff)
		}
	}
	collect(rec["content"])
	if rawOut, ok := rec["rawOutput"].(map[string]any); ok {
		collect(rawOut["content"])
	}
	return out
}

func lookupDiffField(m map[string]any, keys ...string) (any, bool) {
	for _, k := range keys {
		if v, exists := m[k]; exists {
			return v, true
		}
	}
	return nil, false
}

// MergeToolDiffs 将同一工具产生的多块 Diff 合并为符合单 DiffPath 契约的主 Diff 与跨文件补充摘要。
func MergeToolDiffs(diffs []NormalizedToolDiff) (*NormalizedToolDiff, string) {
	if len(diffs) == 0 {
		return nil, ""
	}
	if len(diffs) == 1 {
		cp := diffs[0]
		return &cp, ""
	}
	primaryPath := diffs[0].Path
	var (
		samePath  []NormalizedToolDiff
		otherPath []NormalizedToolDiff
	)
	for _, d := range diffs {
		if d.Path == primaryPath {
			samePath = append(samePath, d)
		} else {
			otherPath = append(otherPath, d)
		}
	}
	primary := samePath[0]
	if len(samePath) > 1 {
		var oldParts, newParts []string
		for i, d := range samePath {
			hdr := fmt.Sprintf("--- hunk %d ---\n", i+1)
			oldParts = append(oldParts, hdr+d.OldText)
			newParts = append(newParts, hdr+d.NewText)
			primary.HasOld = primary.HasOld || d.HasOld
			primary.HasNew = primary.HasNew || d.HasNew
			primary.Deleted = primary.Deleted || d.Deleted
		}
		primary.OldText = acpkit.TruncateDiffText(strings.Join(oldParts, "\n"), DiffMaxBytes)
		primary.NewText = acpkit.TruncateDiffText(strings.Join(newParts, "\n"), DiffMaxBytes)
		primary.PreImageState = acpkit.InferPreImageState(primary)
	}
	if len(otherPath) == 0 {
		return &primary, ""
	}
	var b strings.Builder
	b.WriteString("\n[其他修改文件 Diff]\n")
	for _, d := range otherPath {
		b.WriteString("File: ")
		b.WriteString(d.Path)
		b.WriteByte('\n')
		if d.OldText != "" {
			b.WriteString("- ")
			b.WriteString(acpkit.TruncateDiffText(d.OldText, 4096))
			b.WriteByte('\n')
		}
		if d.NewText != "" {
			b.WriteString("+ ")
			b.WriteString(acpkit.TruncateDiffText(d.NewText, 4096))
			b.WriteByte('\n')
		}
	}
	return &primary, strings.TrimSpace(b.String())
}

// TruncateDiffText 委托 acpkit.TruncateDiffText 执行 UTF-8 与 JSON 双字节安全截断。
func TruncateDiffText(text string, maxBytes, maxJSONBytes int) string {
	limit := maxBytes
	if maxJSONBytes > 0 && (limit <= 0 || maxJSONBytes < limit) {
		limit = maxJSONBytes
	}
	return acpkit.TruncateDiffText(text, limit)
}

// ConvertStepsToTodos 将 update_steps / ACP plan 条目转换为 Plume Todo 卡片所需的 todos 结构。
func ConvertStepsToTodos(raw any) []map[string]any {
	arr, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(arr))
	for i, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		content := strings.TrimSpace(firstString(m, "content", "title", "text", "description"))
		if content == "" {
			continue
		}
		id := strings.TrimSpace(firstString(m, "id"))
		if id == "" {
			id = fmt.Sprintf("step-%d", i+1)
		}
		out = append(out, map[string]any{
			"id":      id,
			"content": content,
			"status":  mapStepStatusToTodo(firstString(m, "status", "state")),
		})
	}
	return out
}

func mapStepStatusToTodo(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "done", "completed", "finished":
		return "completed"
	case "in_progress", "in-progress", "running", "active":
		return "in_progress"
	default:
		return "pending"
	}
}

func unquoteSingleShellWord(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	var out strings.Builder
	sawQuote := false
	for i := 0; i < len(s); {
		ch := s[i]
		if ch == '\'' {
			sawQuote = true
			i++
			start := i
			for i < len(s) && s[i] != '\'' {
				i++
			}
			if i >= len(s) {
				return "", false
			}
			out.WriteString(s[start:i])
			i++
			continue
		}
		if ch == '"' {
			sawQuote = true
			i++
			for i < len(s) && s[i] != '"' {
				if s[i] == '\\' && i+1 < len(s) {
					next := s[i+1]
					if next == '"' || next == '\\' || next == '$' || next == '`' || next == '\n' {
						out.WriteByte(next)
						i += 2
						continue
					}
				}
				out.WriteByte(s[i])
				i++
			}
			if i >= len(s) {
				return "", false
			}
			i++
			continue
		}
		if ch == '\\' && i+1 < len(s) {
			out.WriteByte(s[i+1])
			i += 2
			continue
		}
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
			return "", false
		}
		out.WriteByte(ch)
		i++
	}
	if sawQuote {
		return out.String(), true
	}
	return s, true
}

func stripOuterMatchingQuotes(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) < 2 {
		return s
	}
	q := s[0]
	if (q != '"' && q != '\'') || s[len(s)-1] != q {
		return s
	}
	// 仅当整段由首尾一对引号包裹（中间无提前闭合引号）时剥离外层引号，且保留 Windows 反斜杠不转义。
	if strings.IndexByte(s[1:len(s)-1], q) >= 0 {
		return s
	}
	return s[1 : len(s)-1]
}

func unwrapShellCommand(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if m := posixShellWrapperRe.FindStringSubmatch(trimmed); len(m) >= 2 {
		if unquoted, ok := unquoteSingleShellWord(m[1]); ok {
			return unquoted
		}
		return raw
	}
	if m := cmdShellWrapperRe.FindStringSubmatch(trimmed); len(m) >= 2 {
		return stripOuterMatchingQuotes(m[1])
	}
	if m := psShellWrapperRe.FindStringSubmatch(trimmed); len(m) >= 2 {
		return stripOuterMatchingQuotes(m[1])
	}
	return raw
}
