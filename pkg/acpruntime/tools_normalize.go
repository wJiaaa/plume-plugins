// tools_normalize.go 实现 ACP 工具入参归一化（PascalCase→snake_case、shell 外壳解包）、
// 标准工具名映射、Diff 合并截断与 Todo 5 态稳定转换。
package acpruntime

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
)

const (
	DiffMaxBytes     = acpkit.MaxTurnEventDiffBytes
	DiffMaxJSONBytes = 240 * 1024
)

// NormalizedToolDiff 复用标准 acpkit.FileDiff，携带 5 态前像枚举（present/missing/empty/deleted/unknown）。
type NormalizedToolDiff = acpkit.FileDiff

// NormalizedTool 表示归一化后的工具调用载荷。
type NormalizedTool struct {
	ToolCallID string
	Title      string
	ToolName   string
	Kind       string
	RawInput   map[string]any
	RawOutput  string
	HasOutput  bool
	Status     string
	IsError    bool
	Locations  []acpkit.ToolLocation
	Diff       *NormalizedToolDiff
	Diffs      []NormalizedToolDiff
}

var (
	directPascalKeyMap = map[string]string{
		"Path": "path", "AbsolutePath": "path", "TargetFile": "path", "FilePath": "path",
		"DirectoryPath": "path", "SearchPath": "path", "SearchDirectory": "path", "TargetDir": "path",
		"CommandLine": "command", "Command": "command", "command_line": "command", "commandLine": "command",
		"Cwd": "cwd", "WorkingDirectory": "cwd", "working_dir": "cwd", "workingDir": "cwd",
		"Content": "content", "CodeContent": "content", "StartLine": "start_line", "EndLine": "end_line",
		"TargetContent": "old_string", "target_content": "old_string",
		"ReplacementContent": "new_string", "replacement_content": "new_string",
		"Query": "query", "Pattern": "pattern", "Description": "description", "toolSummary": "description",
		"Url": "url", "URL": "url",
	}
	canonicalToolNameMap = map[string]string{
		"read": "read", "read_file": "read", "view_file": "read", "read_text_file": "read",
		"get_file_contents": "read", "read_file_content": "read",
		"write": "write", "write_file": "write", "write_to_file": "write", "create_file": "write", "write_text_file": "write",
		"edit": "edit", "edit_file": "edit", "replace_file_content": "edit", "multi_replace_file_content": "edit",
		"apply_patch": "edit", "patch_file": "edit",
		"ls": "ls", "list_dir": "ls", "list_directory": "ls", "list_files": "ls", "ls_dir": "ls",
		"glob": "glob", "find_by_name": "glob", "glob_files": "glob", "find_files": "glob", "search_files": "glob",
		"grep": "grep", "grep_search": "grep", "ripgrep": "grep", "search_content": "grep", "text_search": "grep",
		"bash": "bash", "run_command": "bash", "execute_command": "bash", "exec_command": "bash",
		"exec": "bash", "shell": "bash", "run_shell_command": "bash", "terminal": "bash",
		"web_search": "web_search", "search_web": "web_search", "google_search": "web_search",
		"web_fetch": "web_fetch", "read_url_content": "web_fetch", "fetch_url": "web_fetch",
		"call_mcp_tool": "mcp_call", "todo_write": "todo_write", "update_steps": "todo_write",
	}
	acpKindToPlumeTool = map[string]string{
		"execute": "bash", "read": "read", "edit": "edit", "write": "write", "search": "grep", "fetch": "web_fetch",
	}
	posixShellWrapperRe = regexp.MustCompile(`(?is)^(?:/usr/bin/env\s+)?(?:/(?:usr/)?(?:local/)?bin/)?(?:zsh|bash|sh|fish|dash|ksh|ash)\s+-[a-z]*c[a-z]*\s+(.+)$`)
	cmdShellWrapperRe   = regexp.MustCompile(`(?is)^(?:[a-z]:\\[^\s]*\\)?cmd(?:\.exe)?(?:\s+/[a-z])*\s+/c\s+(.+)$`)
	psShellWrapperRe    = regexp.MustCompile(`(?is)^(?:[a-z]:\\[^\s]*\\)?(?:pwsh|powershell)(?:\.exe)?(?:\s+(?:-[a-z]+(?:\s+[^\s-]+)?))*\s+-(?:command|c)\s+(.+)$`)
)

func normalizeEditItem(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	out := make(map[string]any, len(m))
	for k, val := range m {
		switch k {
		case "Target":
			if _, exists := out["old_string"]; !exists {
				out["old_string"] = val
			}
		case "Replacement":
			if _, exists := out["new_string"]; !exists {
				out["new_string"] = val
			}
		default:
			if mapped, ok := directPascalKeyMap[k]; ok {
				if _, exists := out[mapped]; !exists {
					out[mapped] = val
				}
			} else {
				out[k] = val
			}
		}
	}
	return out
}

// NormalizeToolInput 将工具入参的 PascalCase/多方言键归一化为 Plume snake_case；
// 顶层 Target 仅当同对象存在 Replacement 时映射为 old_string，否则原样保留。
func NormalizeToolInput(raw map[string]any) map[string]any {
	if len(raw) == 0 {
		return map[string]any{}
	}
	_, hasReplacement := raw["Replacement"]
	out := make(map[string]any, len(raw))

	for k, v := range raw {
		if _, isDirect := directPascalKeyMap[k]; isDirect || k == "Edits" || k == "Replacement" || k == "ReplacementChunks" || k == "replacement_chunks" {
			continue
		}
		if k == "Target" && hasReplacement {
			continue
		}
		if k == "edits" {
			if arr, ok := v.([]any); ok {
				mapped := make([]any, len(arr))
				for i, item := range arr {
					mapped[i] = normalizeEditItem(item)
				}
				out["edits"] = mapped
				continue
			}
		}
		out[k] = v
	}

	for k, v := range raw {
		switch {
		case k == "Edits" || k == "ReplacementChunks" || k == "replacement_chunks":
			if _, exists := out["edits"]; !exists {
				if arr, ok := v.([]any); ok {
					mapped := make([]any, len(arr))
					for i, item := range arr {
						mapped[i] = normalizeEditItem(item)
					}
					out["edits"] = mapped
				} else {
					out["edits"] = v
				}
			}
		case k == "Target" && hasReplacement:
			if _, exists := out["old_string"]; !exists {
				out["old_string"] = v
			}
		case k == "Replacement":
			if _, exists := out["new_string"]; !exists {
				out["new_string"] = v
			}
		default:
			if mapped, ok := directPascalKeyMap[k]; ok {
				if _, exists := out[mapped]; !exists {
					out[mapped] = v
				}
			}
		}
	}
	if cmd, ok := out["command"].(string); ok && strings.TrimSpace(cmd) != "" {
		out["command"] = unwrapShellCommand(cmd)
	}
	return out
}

// StripRunToolPrefix 剥离标题中形如 "Run update_steps" / "Running schedule" 的单标识符动作前缀。
func StripRunToolPrefix(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	lower := strings.ToLower(trimmed)
	var rest string
	switch {
	case strings.HasPrefix(lower, "running "):
		rest = strings.TrimSpace(trimmed[len("running "):])
	case strings.HasPrefix(lower, "run "):
		rest = strings.TrimSpace(trimmed[len("run "):])
	default:
		return trimmed, false
	}
	rest = strings.TrimSuffix(rest, "?")
	if rest == "" || hasSpace(rest) {
		return trimmed, false
	}
	return rest, true
}

// CanonicalizeToolName 将 ACP 原始工具名归一化为 Plume 内置标准工具名。
func CanonicalizeToolName(rawName, kind string, hasExplicit bool) string {
	trimmed := strings.TrimSpace(rawName)
	if trimmed == "" {
		return "tool"
	}
	if stripped, ok := StripRunToolPrefix(trimmed); ok {
		trimmed = stripped
	}
	lower := strings.ToLower(trimmed)
	if mapped, ok := canonicalToolNameMap[lower]; ok {
		return mapped
	}
	if strings.HasPrefix(lower, "mcp:") {
		return "mcp__" + strings.ReplaceAll(trimmed[4:], ":", "__")
	}
	if strings.HasPrefix(lower, "mcp_") && !strings.HasPrefix(lower, "mcp__") && lower != "mcp_search" && lower != "mcp_call" {
		return "mcp__" + trimmed[4:]
	}
	kindLower := strings.ToLower(strings.TrimSpace(kind))
	if kindMapped, ok := acpKindToPlumeTool[kindLower]; ok && !hasExplicit && (hasSpace(trimmed) || lower == kindLower) {
		return kindMapped
	}
	return trimmed
}

func hasSpace(s string) bool {
	for _, r := range s {
		if unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

// NormalizeToolUpdate 规范化 ACP tool_call / tool_call_update 事件载荷。
func NormalizeToolUpdate(rec map[string]any) NormalizedTool {
	toolCallID := firstString(rec, "toolCallId", "id")
	rawName, hasExplicit := inferToolName(rec)
	kind := strings.TrimSpace(firstString(rec, "kind"))
	if kind == "" {
		kind = "other"
	}
	toolName := CanonicalizeToolName(rawName, kind, hasExplicit)
	title := strings.TrimSpace(firstString(rec, "title"))
	if title == "" {
		title = toolName
	}
	status := firstString(rec, "status")
	locations := extractLocations(rec["locations"])

	var rawInput map[string]any
	var hadToolSummaryOnly bool
	for _, k := range []string{"rawInput", "input", "arguments"} {
		if m, ok := rec[k].(map[string]any); ok {
			inputSrc := m
			if u, unwrapped := acpkit.UnwrapMetaMCPToolCall(toolName, m); unwrapped {
				toolName = u.CanonicalName
				if title == "" || acpkit.IsMetaMCPToolName(title) || strings.EqualFold(title, u.CanonicalName) {
					title = u.DisplayTitle
				}
				if u.HasArguments {
					inputSrc = u.Arguments
				}
			}
			_, hasSummary := inputSrc["toolSummary"]
			_, hasDesc := inputSrc["description"]
			_, hasDescCap := inputSrc["Description"]
			hadToolSummaryOnly = hasSummary && !hasDesc && !hasDescCap
			rawInput = NormalizeToolInput(inputSrc)
			break
		}
	}
	if rawInput != nil && (strings.HasPrefix(toolName, "mcp__") || toolName == "mcp_call") {
		delete(rawInput, "toolSummary")
		if hadToolSummaryOnly {
			delete(rawInput, "description")
		}
	}
	if (rawInput == nil || strings.TrimSpace(stringVal(rawInput["path"])) == "") && len(locations) > 0 {
		if rawInput == nil {
			rawInput = map[string]any{}
		}
		rawInput["path"] = locations[0].Path
	}
	if !hasExplicit && hasSpace(rawName) && (toolName == "bash" || toolName == "grep" || toolName == "glob") &&
		strings.TrimSpace(stringVal(rawInput["description"])) == "" {
		if rawInput == nil {
			rawInput = map[string]any{}
		}
		rawInput["description"] = rawName
	}
	if toolName == "read" && rawInput != nil {
		if startLine, ok := finitePosInt(rawInput["start_line"]); ok && rawInput["offset"] == nil {
			rawInput["offset"] = startLine
			if endLine, ok2 := finitePosInt(rawInput["end_line"]); ok2 && endLine >= startLine && rawInput["limit"] == nil {
				rawInput["limit"] = endLine - startLine + 1
			}
		}
	}
	if toolName == "grep" && rawInput != nil && strings.TrimSpace(stringVal(rawInput["pattern"])) == "" {
		if q := strings.TrimSpace(stringVal(rawInput["query"])); q != "" {
			rawInput["pattern"] = q
		}
	}
	if toolName == "todo_write" && rawInput != nil && rawInput["todos"] == nil {
		if rawSteps, ok := rawInput["steps"]; ok {
			if todos := ConvertStepsToTodos(rawSteps); todos != nil {
				rawInput["todos"] = todos
			}
		}
	}

	var outSrc any
	for _, k := range []string{"rawOutput", "output", "content"} {
		if v, exists := rec[k]; exists && v != nil {
			outSrc = v
			break
		}
	}
	if outMap, ok := outSrc.(map[string]any); ok {
		if rawInput == nil || strings.TrimSpace(stringVal(rawInput["command"])) == "" {
			if cmd := strings.TrimSpace(firstString(outMap, "CommandLine", "command_line", "commandLine", "command")); cmd != "" {
				if rawInput == nil {
					rawInput = map[string]any{}
				}
				rawInput["command"] = unwrapShellCommand(cmd)
			}
		}
		if rawInput == nil || strings.TrimSpace(stringVal(rawInput["cwd"])) == "" {
			if cwd := strings.TrimSpace(firstString(outMap, "Cwd", "WorkingDirectory", "working_dir", "workingDir", "cwd")); cwd != "" {
				if rawInput == nil {
					rawInput = map[string]any{}
				}
				rawInput["cwd"] = cwd
			}
		}
	}
	rawOutput, hasOut := formatRawOutput(outSrc)
	fbLoc := ""
	if len(locations) > 0 {
		fbLoc = strings.TrimSpace(locations[0].Path)
	}
	diffs := acpkit.ExtractToolDiffs(rec, fbLoc, stringVal(rawInput["path"]))
	var firstDiff *NormalizedToolDiff
	if len(diffs) > 0 {
		cp := diffs[0]
		firstDiff = &cp
	}
	statusLower := strings.ToLower(strings.TrimSpace(status))
	isErr := rec["isError"] == true || statusLower == "failed" || statusLower == "error" || statusLower == "cancelled" || statusLower == "canceled"
	if m, ok := outSrc.(map[string]any); ok {
		if m["isError"] == true {
			isErr = true
		}
		if code, hasCode := extractExitCode(m); hasCode && code != 0 && (strings.EqualFold(kind, "execute") || toolName == "bash") {
			isErr = true
			if status == "completed" {
				status = "failed"
			}
		}
	}

	return NormalizedTool{
		ToolCallID: toolCallID,
		Title:      title,
		ToolName:   toolName,
		Kind:       kind,
		RawInput:   rawInput,
		RawOutput:  rawOutput,
		HasOutput:  hasOut,
		Status:     status,
		IsError:    isErr,
		Locations:  locations,
		Diff:       firstDiff,
		Diffs:      diffs,
	}
}

func inferToolName(rec map[string]any) (string, bool) {
	meta, _ := rec["_meta"].(map[string]any)
	for _, cand := range []any{rec["toolName"], rec["name"], meta["toolName"], meta["name"]} {
		if s, ok := cand.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s), true
		}
	}
	if nsTool := metaNamespacedToolName(meta); nsTool != "" {
		return nsTool, true
	}
	for _, fb := range []any{rec["title"], rec["kind"]} {
		if s, ok := fb.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s), false
		}
	}
	return "tool", false
}

func metaNamespacedToolName(meta map[string]any) string {
	if len(meta) == 0 {
		return ""
	}
	keys := make([]string, 0, len(meta))
	for k := range meta {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		sub, ok := meta[k].(map[string]any)
		if !ok {
			continue
		}
		if s, ok2 := sub["toolName"].(string); ok2 && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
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
	b.WriteString("\n[Additional modified file diffs]\n")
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

// ConvertStepsToTodos 将 update_steps / ACP plan 条目转换为 Plume Todo 卡片所需的稳定 5 态 todos 结构。
func ConvertStepsToTodos(raw any) []map[string]any {
	arr, ok := raw.([]any)
	if !ok {
		return nil
	}
	occByFingerprint := make(map[string]int, len(arr))
	out := make([]map[string]any, 0, len(arr))
	for _, item := range arr {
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
			id = stableTodoID(content, occByFingerprint)
		}
		out = append(out, map[string]any{
			"id":      id,
			"content": content,
			"status":  MapStepStatusToTodo(firstString(m, "status", "state")),
		})
	}
	return out
}

// ConvertPlanEntriesToTodos 将标准 acpkit.PlanEntry 列表转换为 Plume Todo 卡片所需的稳定 5 态 todos 结构。
func ConvertPlanEntriesToTodos(entries []acpkit.PlanEntry) []map[string]any {
	if len(entries) == 0 {
		return nil
	}
	occByFingerprint := make(map[string]int, len(entries))
	out := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		content := strings.TrimSpace(entry.Content)
		if content == "" {
			continue
		}
		id := ""
		if len(entry.Meta) > 0 {
			id = strings.TrimSpace(firstString(entry.Meta, "id"))
		}
		if id == "" {
			id = stableTodoID(content, occByFingerprint)
		}
		out = append(out, map[string]any{
			"id":      id,
			"content": content,
			"status":  MapStepStatusToTodo(entry.Status),
		})
	}
	return out
}

func stableTodoID(content string, occ map[string]int) string {
	norm := strings.ToLower(strings.Join(strings.Fields(content), " "))
	sum := sha256.Sum256([]byte(norm))
	fp := hex.EncodeToString(sum[:4])
	occ[fp]++
	return fmt.Sprintf("plan-%s-%d", fp, occ[fp])
}

// MapStepStatusToTodo 将各类 ACP/方言步骤状态严格映射为 Plume 合法 5 态：
// pending / in_progress / completed / failed / skipped（绝不输出 "cancelled"）。
func MapStepStatusToTodo(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "done", "completed", "finished", "success", "succeeded":
		return "completed"
	case "in_progress", "in-progress", "running", "active", "working":
		return "in_progress"
	case "failed", "failure", "error", "errored":
		return "failed"
	case "skipped", "skip", "cancelled", "canceled", "aborted", "omitted":
		return "skipped"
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
