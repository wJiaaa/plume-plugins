// tools_normalize.go 实现跨 ACP CLI（Antigravity / Gemini / OpenCode / Kiro / Qwen）通用的
// 工具名称/入参键名归一化与按 toolCallId 聚合的 ToolCallTracker，供审批桥接、流式事件翻译与各预设方言共享。
package acpkit

import (
	"encoding/json"
	"maps"
	"strings"
	"sync"
	"unicode"
)

var (
	canonicalToolInputKeyMap = map[string]string{
		"Path": "path", "AbsolutePath": "path", "TargetFile": "path", "FilePath": "path",
		"file_path": "path", "filePath": "path", "filepath": "path", "target_file": "path", "absolute_path": "path",
		"DirectoryPath": "path", "SearchPath": "path", "SearchDirectory": "path", "TargetDir": "path",
		"CommandLine": "command", "Command": "command", "command_line": "command", "commandLine": "command", "cmd": "command",
		"Cwd": "cwd", "WorkingDirectory": "cwd", "working_dir": "cwd", "workingDir": "cwd", "workdir": "cwd",
		"Content": "content", "CodeContent": "content", "StartLine": "start_line", "EndLine": "end_line",
		"TargetContent": "old_string", "target_content": "old_string",
		"ReplacementContent": "new_string", "replacement_content": "new_string",
		"Query": "query", "Pattern": "pattern", "Description": "description", "toolSummary": "description",
		"Url": "url", "URL": "url",
	}
	canonicalToolNameMap = map[string]string{
		"read": "read", "read_file": "read", "view_file": "read", "read_text_file": "read",
		"get_file_contents": "read", "read_file_content": "read", "fs_read": "read",
		"write": "write", "write_file": "write", "write_to_file": "write", "create_file": "write",
		"write_text_file": "write", "fs_write": "write",
		"edit": "edit", "edit_file": "edit", "replace_file_content": "edit", "multi_replace_file_content": "edit",
		"apply_patch": "edit", "patch_file": "edit", "patch": "edit", "str_replace": "edit", "str_replace_editor": "edit",
		"ls": "ls", "list_dir": "ls", "list_directory": "ls", "list_files": "ls", "ls_dir": "ls",
		"glob": "glob", "find_by_name": "glob", "glob_files": "glob", "find_files": "glob", "search_files": "glob",
		"grep": "grep", "grep_search": "grep", "ripgrep": "grep", "search_content": "grep",
		"text_search": "grep", "search_in_files": "grep",
		"bash": "bash", "run_command": "bash", "execute_command": "bash", "exec_command": "bash",
		"exec": "bash", "shell": "bash", "run_shell_command": "bash", "execute_bash": "bash", "terminal": "bash",
		"web_search": "web_search", "websearch": "web_search", "search_web": "web_search", "google_search": "web_search",
		"web_fetch": "web_fetch", "webfetch": "web_fetch", "read_url_content": "web_fetch", "fetch_url": "web_fetch", "http_fetch": "web_fetch",
		"call_mcp_tool": "mcp_call", "todo_write": "todo_write", "update_steps": "todo_write", "write_todos": "todo_write",
	}
	acpKindToCanonicalTool = map[string]string{
		"execute": "bash", "command": "bash", "shell": "bash", "bash": "bash", "terminal": "bash",
		"read": "read", "edit": "edit", "write": "write", "search": "grep", "fetch": "web_fetch",
	}
)

// NormalizeToolInput 将不同 ACP CLI 的 PascalCase/camelCase/OpenCode 2.x 工具入参键归一化为 Plume 规范 snake_case
// （path/command/pattern/cwd/old_string/new_string/edits 等），保留原值字符不做 Trim，供各预设方言复用或二次扩展。
func NormalizeToolInput(raw map[string]any) map[string]any {
	if len(raw) == 0 {
		return map[string]any{}
	}
	_, hasReplacement := raw["Replacement"]
	out := make(map[string]any, len(raw))

	for k, v := range raw {
		if _, isMapped := canonicalToolInputKeyMap[k]; isMapped ||
			k == "Edits" || k == "Replacement" || k == "ReplacementChunks" || k == "replacement_chunks" {
			continue
		}
		if k == "Target" && hasReplacement {
			continue
		}
		if k == "edits" {
			if arr, ok := v.([]any); ok {
				out["edits"] = normalizeToolEditSlice(arr)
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
					out["edits"] = normalizeToolEditSlice(arr)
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
			if mapped, ok := canonicalToolInputKeyMap[k]; ok {
				if _, exists := out[mapped]; !exists {
					out[mapped] = v
				}
			}
		}
	}
	return out
}

func normalizeToolEditSlice(items []any) []any {
	mapped := make([]any, len(items))
	for i, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			mapped[i] = item
			continue
		}
		entry := make(map[string]any, len(m))
		for k, val := range m {
			switch k {
			case "Target":
				if _, exists := entry["old_string"]; !exists {
					entry["old_string"] = val
				}
			case "Replacement":
				if _, exists := entry["new_string"]; !exists {
					entry["new_string"] = val
				}
			default:
				if mk, ok := canonicalToolInputKeyMap[k]; ok {
					if _, exists := entry[mk]; !exists {
						entry[mk] = val
					}
				} else {
					entry[k] = val
				}
			}
		}
		mapped[i] = entry
	}
	return mapped
}

// CanonicalizeToolName 将各家 ACP CLI 的原始工具名与 kind 归一化为 Plume 基线规范工具名
// （read/edit/write/bash/grep/glob/ls/web_fetch/web_search/todo_write/mcp__*），供 UI 分组与审批卡统一消费。
func CanonicalizeToolName(rawName, kind string, hasExplicit bool) string {
	trimmed := strings.TrimSpace(rawName)
	if trimmed == "" {
		if kindMapped, ok := acpKindToCanonicalTool[strings.ToLower(strings.TrimSpace(kind))]; ok {
			return kindMapped
		}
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
	if kindMapped, ok := acpKindToCanonicalTool[kindLower]; ok && !hasExplicit && (hasUnicodeSpace(trimmed) || lower == kindLower) {
		return kindMapped
	}
	return trimmed
}

// InferToolCallName 从 ToolCall 的显式名称、_meta.toolName 或标题/类型推断原始工具名并标明是否显式声明。
func InferToolCallName(tc *ToolCall) (string, bool) {
	if tc == nil {
		return "", false
	}
	if s := strings.TrimSpace(tc.Name); s != "" {
		return s, true
	}
	if len(tc.Meta) > 0 {
		for _, k := range []string{"toolName", "name"} {
			if s, ok := tc.Meta[k].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s), true
			}
		}
		if agy, ok := tc.Meta["antigravity"].(map[string]any); ok {
			if s, ok := agy["toolName"].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s), true
			}
		}
	}
	if s := strings.TrimSpace(tc.Title); s != "" {
		return s, false
	}
	if s := strings.TrimSpace(tc.Kind); s != "" {
		return s, false
	}
	return "", false
}

// UnwrappedMetaMCP 描述从 call_mcp_tool 元工具中解包出的真实 MCP 服务端、工具名与展示入参。
type UnwrappedMetaMCP struct {
	ServerName    string
	ToolName      string
	CanonicalName string
	DisplayTitle  string
	Arguments     map[string]any
	HasArguments  bool
}

// IsMetaMCPToolName 判断原始或规范工具名是否属于 call_mcp_tool / mcp_call 元工具。
func IsMetaMCPToolName(rawName string) bool {
	trimmed := strings.TrimSpace(rawName)
	if trimmed == "" {
		return false
	}
	if stripped, ok := stripRunToolPrefix(trimmed); ok {
		trimmed = stripped
	}
	low := strings.ToLower(trimmed)
	return low == "call_mcp_tool" || low == "mcp_call"
}

// UnwrapMetaMCPToolCall 尝试将 call_mcp_tool 的包装入参解包为 Plume 规范 MCP 工具名（mcp__<server>__<tool>）与业务参数。
// 仅当服务端名与工具名均非空且合法时解包；不篡改原始 rawInput，也不对非对象参数做静默类型强转。
func UnwrapMetaMCPToolCall(rawName string, rawInput map[string]any) (UnwrappedMetaMCP, bool) {
	if !IsMetaMCPToolName(rawName) || len(rawInput) == 0 {
		return UnwrappedMetaMCP{}, false
	}
	server := sanitizeMCPNameToken(firstStringMap(rawInput, "ServerName", "server_name", "serverName"))
	tool := sanitizeMCPNameToken(firstStringMap(rawInput, "ToolName", "tool_name", "toolName"))
	if server == "" || tool == "" {
		return UnwrappedMetaMCP{}, false
	}
	out := UnwrappedMetaMCP{
		ServerName:    server,
		ToolName:      tool,
		CanonicalName: "mcp__" + server + "__" + tool,
		DisplayTitle:  server + "/" + tool,
	}
	if rawArgs, ok := lookupAny(rawInput, "Arguments", "arguments"); ok && rawArgs != nil {
		if argsMap, decoded := decodeMetaMCPArgumentsObject(rawArgs); decoded {
			out.Arguments = argsMap
			out.HasArguments = true
		}
	}
	return out, true
}

// UnwrapToolCallMetaMCP 综合 ToolCall 的内存缓存与 RawInput 提取解包后的 MCP 工具身份。
func UnwrapToolCallMetaMCP(tc *ToolCall) (UnwrappedMetaMCP, bool) {
	if tc == nil {
		return UnwrappedMetaMCP{}, false
	}
	rawName, _ := InferToolCallName(tc)
	if u, ok := UnwrapMetaMCPToolCall(rawName, tc.RawInput); ok {
		return u, true
	}
	if tc.unwrappedMCP != nil {
		cp := *tc.unwrappedMCP
		cp.Arguments = maps.Clone(cp.Arguments)
		return cp, true
	}
	return UnwrappedMetaMCP{}, false
}

func refreshToolCallUnwrappedMCP(tc *ToolCall) {
	if tc == nil {
		return
	}
	rawName, hasExplicit := InferToolCallName(tc)
	if u, ok := UnwrapMetaMCPToolCall(rawName, tc.RawInput); ok {
		tc.unwrappedMCP = &u
		return
	}
	// 若工具显式改名为其他非 call_mcp_tool 工具，则清理旧的元工具缓存；否则保留以抵抗稀疏/null 更新。
	if hasExplicit && rawName != "" && !IsMetaMCPToolName(rawName) {
		tc.unwrappedMCP = nil
	}
}

func decodeMetaMCPArgumentsObject(raw any) (map[string]any, bool) {
	switch v := raw.(type) {
	case map[string]any:
		return maps.Clone(v), true
	case string:
		trimmed := strings.TrimSpace(v)
		if !strings.HasPrefix(trimmed, "{") {
			return nil, false
		}
		var parsed map[string]any
		if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil || parsed == nil {
			return nil, false
		}
		return parsed, true
	default:
		return nil, false
	}
}

func sanitizeMCPNameToken(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			return ""
		}
		switch {
		case r == ':':
			b.WriteString("__")
		case unicode.IsSpace(r):
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	return strings.Trim(b.String(), "_")
}

// CanonicalToolCallName 综合 ToolCall 与可选 PermissionSubject 返回 Plume 规范工具名。
func CanonicalToolCallName(tc *ToolCall, subject *PermissionSubject) string {
	if u, ok := UnwrapToolCallMetaMCP(tc); ok {
		return u.CanonicalName
	}
	rawName, hasExplicit := InferToolCallName(tc)
	kind := ""
	if tc != nil {
		kind = tc.Kind
	}
	if kind == "" && subject != nil && subject.Type == PermissionSubjectCommand {
		kind = "execute"
	}
	if rawName == "" && subject != nil && subject.Type == PermissionSubjectCommand {
		return "bash"
	}
	return CanonicalizeToolName(rawName, kind, hasExplicit)
}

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
	if rest == "" || hasUnicodeSpace(rest) {
		return trimmed, false
	}
	return rest, true
}

func hasUnicodeSpace(s string) bool {
	for _, r := range s {
		if unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

// ToolCallTracker 维护单回合内按 toolCallId 聚合的 ToolCall 增量状态表，
// 供流式事件翻译与 approval.go 权限桥接共同读取完整合并后的工具调用事实。
type ToolCallTracker struct {
	mu    sync.RWMutex
	codec WireCodec
	calls map[string]*ToolCall
}

// NewToolCallTracker 创建并发安全的工具调用增量状态表（默认按 v1 安全语义，null 不清空字段）。
func NewToolCallTracker() *ToolCallTracker {
	return NewToolCallTrackerForCodec(NewWireCodecForVersion(ProtocolVersionV1))
}

// NewToolCallTrackerForCodec 创建绑定指定协议版本编解码语义的工具调用增量状态表。
func NewToolCallTrackerForCodec(codec WireCodec) *ToolCallTracker {
	return &ToolCallTracker{
		codec: codec,
		calls: make(map[string]*ToolCall),
	}
}

// SetCodec 更新状态表采用的 v1/v2 增量解码语义（影响 ApplyRawUpdate 对显式 null 字段的处理）。
func (t *ToolCallTracker) SetCodec(codec WireCodec) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.codec = codec
	t.mu.Unlock()
}

// ApplyUpdate 将单条 ToolCallUpdate 增量合并至对应 toolCallId 并返回合并后的独立快照。
func (t *ToolCallTracker) ApplyUpdate(upd ToolCallUpdate) ToolCall {
	if t == nil {
		var tc ToolCall
		tc.ApplyUpdate(upd)
		refreshToolCallUnwrappedMCP(&tc)
		return tc
	}
	id := strings.TrimSpace(upd.ToolCallID)
	if id == "" {
		var tc ToolCall
		tc.ApplyUpdate(upd)
		refreshToolCallUnwrappedMCP(&tc)
		return tc
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.calls == nil {
		t.calls = make(map[string]*ToolCall)
	}
	cur, ok := t.calls[id]
	if !ok {
		cur = &ToolCall{ToolCallID: id}
		t.calls[id] = cur
	}
	cur.ApplyUpdate(upd)
	refreshToolCallUnwrappedMCP(cur)
	return cloneToolCall(*cur)
}

// ApplyRawUpdate 按当前绑定 codec 解码通用入站 tool_call / tool_call_update 映射并合并到状态表。
func (t *ToolCallTracker) ApplyRawUpdate(raw RawSessionUpdate) (ToolCall, bool) {
	codec := NewWireCodecForVersion(ProtocolVersionV1)
	if t != nil {
		t.mu.RLock()
		codec = t.codec
		t.mu.RUnlock()
	}
	return t.ApplyRawUpdateWithCodec(codec, raw)
}

// ApplyRawUpdateWithCodec 按显式指定 codec 解码通用入站 tool_call / tool_call_update 映射并合并到状态表。
func (t *ToolCallTracker) ApplyRawUpdateWithCodec(codec WireCodec, raw RawSessionUpdate) (ToolCall, bool) {
	if len(raw) == 0 {
		return ToolCall{}, false
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return ToolCall{}, false
	}
	upd, err := DecodeToolCallUpdate(codec, b)
	if err != nil || strings.TrimSpace(upd.ToolCallID) == "" {
		return ToolCall{}, false
	}
	return t.ApplyUpdate(upd), true
}

// MergeWithRequest 将权限请求中携带的部分 ToolCall 与已累计历史增量合并，返回完整副本而不破坏历史记录。
func (t *ToolCallTracker) MergeWithRequest(incoming *ToolCall) *ToolCall {
	if incoming == nil {
		return nil
	}
	id := strings.TrimSpace(incoming.ToolCallID)
	if t == nil || id == "" {
		cp := cloneToolCall(*incoming)
		return &cp
	}
	t.mu.RLock()
	hist, ok := t.calls[id]
	var base ToolCall
	if ok && hist != nil {
		base = cloneToolCall(*hist)
	}
	t.mu.RUnlock()

	if !ok {
		cp := cloneToolCall(*incoming)
		refreshToolCallUnwrappedMCP(&cp)
		return &cp
	}
	base.ApplyUpdate(toolCallToUpdate(*incoming))
	refreshToolCallUnwrappedMCP(&base)
	return &base
}

// Get 按 toolCallId 返回聚合后的 ToolCall 快照副本。
func (t *ToolCallTracker) Get(toolCallID string) (ToolCall, bool) {
	if t == nil {
		return ToolCall{}, false
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	cur, ok := t.calls[strings.TrimSpace(toolCallID)]
	if !ok || cur == nil {
		return ToolCall{}, false
	}
	return cloneToolCall(*cur), true
}

// Delete 移除已完成或不再需要的工具调用条目。
func (t *ToolCallTracker) Delete(toolCallID string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	delete(t.calls, strings.TrimSpace(toolCallID))
	t.mu.Unlock()
}

// Reset 清空状态表中全部工具调用记录。
func (t *ToolCallTracker) Reset() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.calls = make(map[string]*ToolCall)
	t.mu.Unlock()
}

// Snapshot 返回状态表中所有 ToolCall 的浅隔离副本映射。
func (t *ToolCallTracker) Snapshot() map[string]ToolCall {
	if t == nil {
		return nil
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make(map[string]ToolCall, len(t.calls))
	for k, v := range t.calls {
		if v != nil {
			out[k] = cloneToolCall(*v)
		}
	}
	return out
}

func cloneToolCall(src ToolCall) ToolCall {
	cp := src
	cp.RawInput = maps.Clone(src.RawInput)
	cp.Locations = append([]ToolLocation(nil), src.Locations...)
	cp.Content = append([]any(nil), src.Content...)
	cp.Meta = maps.Clone(src.Meta)
	if src.unwrappedMCP != nil {
		u := *src.unwrappedMCP
		u.Arguments = maps.Clone(u.Arguments)
		cp.unwrappedMCP = &u
	}
	return cp
}

func toolCallToUpdate(tc ToolCall) ToolCallUpdate {
	upd := ToolCallUpdate{
		ToolCallID:   tc.ToolCallID,
		RawInput:     tc.RawInput,
		RawOutput:    tc.RawOutput,
		HasLocations: len(tc.Locations) > 0,
		Locations:    tc.Locations,
		HasContent:   len(tc.Content) > 0,
		Content:      tc.Content,
		Meta:         tc.Meta,
	}
	if s := strings.TrimSpace(tc.Name); s != "" {
		upd.Name = &s
	}
	if s := strings.TrimSpace(tc.Title); s != "" {
		upd.Title = &s
	}
	if s := strings.TrimSpace(tc.Kind); s != "" {
		upd.Kind = &s
	}
	if s := strings.TrimSpace(tc.Status); s != "" {
		upd.Status = &s
	}
	return upd
}
