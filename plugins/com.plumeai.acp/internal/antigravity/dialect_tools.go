// dialect_tools.go 实现 agy 工具入参归一化（PascalCase→snake_case、shell 外壳解包）、
// 标准工具名映射与 ACP tool_call/tool_call_update 事件归一化。
package antigravity

import (
	"strings"
	"unicode"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
)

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

// NormalizeToolInput 将 agy PascalCase 工具入参键归一化为 Plume snake_case；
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

// stripRunToolPrefix 剥离 agy 标题中形如 "Run update_steps" / "Running schedule" 的单标识符动作前缀。
func stripRunToolPrefix(raw string) (string, bool) {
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

// CanonicalizeToolName 将 agy 原始工具名归一化为 Plume 内置标准工具名。
func CanonicalizeToolName(rawName, kind string, hasExplicit bool) string {
	trimmed := strings.TrimSpace(rawName)
	if trimmed == "" {
		return "tool"
	}
	if stripped, ok := stripRunToolPrefix(trimmed); ok {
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
			// agy 即使 Shell 命令返回非零退出码仍会报 status="completed"，需翻转为失败状态。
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
	metaAgy, _ := meta["antigravity"].(map[string]any)
	for _, cand := range []any{rec["toolName"], rec["name"], meta["toolName"], meta["name"], metaAgy["toolName"]} {
		if s, ok := cand.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s), true
		}
	}
	for _, fb := range []any{rec["title"], rec["kind"]} {
		if s, ok := fb.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s), false
		}
	}
	return "tool", false
}
