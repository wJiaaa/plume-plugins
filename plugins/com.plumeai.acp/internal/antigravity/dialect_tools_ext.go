// dialect_tools_ext.go 实现 Diff 提取与双字节安全截断及 Shell 命令包装解包。
package antigravity

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/acp"
)

const diffTruncationSuffix = "\n[...Diff 内容超出 256 KiB 已安全截断]"

// NormalizedToolDiff 表示单个工具产生的文件修改 Diff 快照。
type NormalizedToolDiff struct {
	Path    string
	OldText string
	HasOld  bool
	NewText string
	HasNew  bool
}

var (
	posixShellWrapperRe = regexp.MustCompile(`(?is)^(?:/usr/bin/env\s+)?(?:/(?:usr/)?(?:local/)?bin/)?(?:zsh|bash|sh|fish|dash|ksh|ash)\s+-[a-z]*c[a-z]*\s+(.+)$`)
	cmdShellWrapperRe   = regexp.MustCompile(`(?is)^(?:[a-z]:\\[^\s]*\\)?cmd(?:\.exe)?(?:\s+/[a-z])*\s+/c\s+(.+)$`)
	psShellWrapperRe    = regexp.MustCompile(`(?is)^(?:[a-z]:\\[^\s]*\\)?(?:pwsh|powershell)(?:\.exe)?(?:\s+(?:-[a-z]+(?:\s+[^\s-]+)?))*\s+-(?:command|c)\s+(.+)$`)
)

func extractToolDiffs(content any, locs []acp.ToolLocation, rawInput map[string]any) []NormalizedToolDiff {
	arr, ok := content.([]any)
	if !ok || len(arr) == 0 {
		return nil
	}
	fbLoc := ""
	if len(locs) > 0 {
		fbLoc = strings.TrimSpace(locs[0].Path)
	}
	fbIn := strings.TrimSpace(stringVal(rawInput["path"]))

	var out []NormalizedToolDiff
	for _, item := range arr {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		var block map[string]any
		if entry["type"] == "diff" {
			block = entry
		} else if sub, ok := entry["content"].(map[string]any); ok && sub["type"] == "diff" {
			block = sub
		}
		if block == nil {
			continue
		}
		p := strings.TrimSpace(stringVal(block["path"]))
		if p == "" {
			p = fbLoc
		}
		if p == "" {
			p = fbIn
		}
		if p == "" {
			continue
		}
		oldText, hasOld := pickFirstString(block, "oldText", "old_text", "old")
		newText, hasNew := pickFirstString(block, "newText", "new_text", "new")
		if !hasOld && !hasNew {
			continue
		}
		diff := NormalizedToolDiff{Path: p, HasOld: hasOld, HasNew: hasNew}
		if hasOld {
			diff.OldText = TruncateDiffText(oldText, DiffMaxBytes, DiffMaxJSONBytes)
		}
		if hasNew {
			diff.NewText = TruncateDiffText(newText, DiffMaxBytes, DiffMaxJSONBytes)
		}
		out = append(out, diff)
	}
	return out
}

// MergeToolDiffs 将同一工具产生的多块 Diff 合并为符合 v2.1 单 DiffPath 契约的主 Diff 与跨文件补充摘要。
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
		}
		primary.OldText = TruncateDiffText(strings.Join(oldParts, "\n"), DiffMaxBytes, DiffMaxJSONBytes)
		primary.NewText = TruncateDiffText(strings.Join(newParts, "\n"), DiffMaxBytes, DiffMaxJSONBytes)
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
			b.WriteString(TruncateDiffText(d.OldText, 4096, 4096))
			b.WriteByte('\n')
		}
		if d.NewText != "" {
			b.WriteString("+ ")
			b.WriteString(TruncateDiffText(d.NewText, 4096, 4096))
			b.WriteByte('\n')
		}
	}
	return &primary, strings.TrimSpace(b.String())
}

// TruncateDiffText 按 UTF-8 与 JSON 编码双字节预算安全截断 Diff 文本。
func TruncateDiffText(text string, maxBytes, maxJSONBytes int) string {
	encoded, _ := json.Marshal(text)
	if len(text) <= maxBytes && len(encoded) <= maxJSONBytes {
		return text
	}
	sufJSON, _ := json.Marshal(diffTruncationSuffix)
	sufJSONContent := len(sufJSON) - 2
	maxJSONContent := maxJSONBytes - 2
	if maxJSONContent < 0 {
		maxJSONContent = 0
	}
	if maxBytes <= len(diffTruncationSuffix) || maxJSONContent <= sufJSONContent {
		return sliceByUTF8AndJSON(text, maxBytes, maxJSONContent)
	}
	head := sliceByUTF8AndJSON(text, maxBytes-len(diffTruncationSuffix), maxJSONContent-sufJSONContent)
	return head + diffTruncationSuffix
}

func sliceByUTF8AndJSON(text string, maxUTF8, maxJSON int) string {
	usedUTF8, usedJSON, end := 0, 0, 0
	for i, r := range text {
		rLen := utf8.RuneLen(r)
		jLen := jsonRuneBytes(r)
		if usedUTF8+rLen > maxUTF8 || usedJSON+jLen > maxJSON {
			break
		}
		usedUTF8 += rLen
		usedJSON += jLen
		end = i + rLen
	}
	return text[:end]
}

func jsonRuneBytes(r rune) int {
	switch r {
	case '"', '\\', '\b', '\f', '\n', '\r', '\t':
		return 2
	case '<', '>', '&':
		return 6
	}
	if r < 0x20 {
		return 6
	}
	return utf8.RuneLen(r)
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
