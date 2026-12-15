// dialect.go 定义 ACP 方言扩展接口 Dialect、标准默认实现 BaseDialect、系统提示词通道决策，
// 以及纯协议驱动的子代理通知载荷解析与工具调用 ID 构造辅助。
// 所有 v1/v2 线层形状探测与字段归一已全部收口至 wire_v1_*.go，本文件仅消费纯 v2 领域模型。
package acpkit

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"unicode"
)

// Dialect 封装不同 ACP Agent 之间的协议方言差异；
// 具体插件（如 com.plumeai.acp）可嵌入 BaseDialect 并按需覆盖特定方言行为。
type Dialect interface {
	// Name 返回方言标识名称（如 "acp"、"antigravity"），用于子代理 provider 标注与诊断。
	Name() string
	// IsInteractionPermission 判定入站权限请求是否属于需转人工交互选择的问答卡。
	IsInteractionPermission(req PermissionRequest) bool
	// BuildSessionMeta 按方言规则为 session/new 或 session/resume 构造可选 _meta（不支持时返回 nil）。
	BuildSessionMeta(initResult *InitializeResult, systemPromptAppend string) map[string]any
	// SupportsNativeSystemPrompt 报告远端是否支持标准会话级 systemPrompt 字段。
	SupportsNativeSystemPrompt(initResult *InitializeResult) bool
	// SupportsLegacySetModel 报告已核验方言是否允许回退调用旧版 session/set_model。
	SupportsLegacySetModel(initResult *InitializeResult) bool
	// FilterSlashCommands 按方言规则过滤需扣留的斜杠命令（如 /logout）。
	FilterSlashCommands(cmds []SlashCommand) []SlashCommand
	// IsSubagentToolCall 判定工具调用 ID 是否属于中继子代理工具（返回 childID 与 true）。
	IsSubagentToolCall(toolCallID string) (childID string, isRelayed bool)
	// ParseChildUpdate 将方言专属子代理通知载荷解析为标准 ChildActivity。
	ParseChildUpdate(method string, params json.RawMessage) (ChildActivity, bool)
}

// ClientCapabilitiesDialect 为可选方言扩展接口，用于在 initialize 握手时向 clientCapabilities._meta 浅合并方言元信息
// （例如 OpenCode 的 opencode/child-session-updates 或 Kiro 的 kiro.hooks）。
type ClientCapabilitiesDialect interface {
	ClientCapabilitiesMeta() map[string]any
}

// InboundExtensionDialect 为可选方言扩展接口，用于在硬拦截 fs/* 与 terminal/* 及标准方法之后处理已核验的非危险反向请求
// （例如 Qwen 的 craft/drainMidTurnQueue 与 _qwencode/start_turn）。
type InboundExtensionDialect interface {
	HandleDialectRequest(ctx context.Context, method string, params json.RawMessage) (reply any, handled bool, err error)
}

// MergeDialectClientCapabilitiesMeta 将方言宣告的 ClientCapabilitiesMeta 浅合并进 caps.Meta，
// 保持调用方显式指定的 caps.Meta 键优先，且绝不修改原始 map。
func MergeDialectClientCapabilitiesMeta(dialect Dialect, caps ClientCapabilities) ClientCapabilities {
	cd, ok := dialect.(ClientCapabilitiesDialect)
	if !ok || cd == nil {
		return caps
	}
	dMeta := cd.ClientCapabilitiesMeta()
	if len(dMeta) == 0 {
		return caps
	}
	merged := make(map[string]any, len(dMeta)+len(caps.Meta))
	maps.Copy(merged, dMeta)
	maps.Copy(merged, caps.Meta)
	caps.Meta = merged
	return caps
}

// BaseDialect 提供符合标准 ACP v2 领域模型的默认方言实现，供具体插件零样板嵌入。
type BaseDialect struct {
	ProviderName string
}

// Name 返回方言标识名，缺省为 "acp"。
func (d BaseDialect) Name() string {
	if name := strings.TrimSpace(d.ProviderName); name != "" {
		return name
	}
	return "acp"
}

// IsInteractionPermission 默认返回 false（具体方言可按工具名/元数据扩展）。
func (BaseDialect) IsInteractionPermission(_ PermissionRequest) bool { return false }

// BuildSessionMeta 默认不附加厂商专属 _meta。
func (BaseDialect) BuildSessionMeta(_ *InitializeResult, _ string) map[string]any { return nil }

// SupportsNativeSystemPrompt 依据归一化后的 AgentCapabilities.Session.SystemPrompt 判定支持状态。
func (BaseDialect) SupportsNativeSystemPrompt(initResult *InitializeResult) bool {
	if initResult == nil {
		return false
	}
	return initResult.Capabilities.Session.SystemPrompt
}

// SupportsLegacySetModel 默认返回 false，仅允许经实测核验的特定方言显式覆写启用。
func (BaseDialect) SupportsLegacySetModel(_ *InitializeResult) bool { return false }

// FilterSlashCommands 默认原样复制返回斜杠命令切片。
func (BaseDialect) FilterSlashCommands(cmds []SlashCommand) []SlashCommand {
	if len(cmds) == 0 {
		return nil
	}
	return append([]SlashCommand(nil), cmds...)
}

// IsSubagentToolCall 默认识别标准 `<childId>:<callId>` 形式的中继工具调用。
func (BaseDialect) IsSubagentToolCall(toolCallID string) (string, bool) {
	trimmed := strings.TrimSpace(toolCallID)
	colon := strings.IndexByte(trimmed, ':')
	if colon <= 0 {
		return "", false
	}
	childID := strings.TrimSpace(trimmed[:colon])
	if childID == "" || len(childID) > 128 {
		return "", false
	}
	return childID, true
}

// ParseChildUpdate 默认支持标准 `session/child_update` 通知载荷解析。
func (BaseDialect) ParseChildUpdate(method string, params json.RawMessage) (ChildActivity, bool) {
	if method != "session/child_update" || len(params) == 0 {
		return ChildActivity{}, false
	}
	var payload map[string]any
	if json.Unmarshal(params, &payload) != nil {
		return ChildActivity{}, false
	}
	return ParseChildActivityPayload(payload)
}

// SystemPromptDelivery 描述系统提示词追加内容采用哪条协议通道递送。
type SystemPromptDelivery struct {
	SessionMeta   map[string]any
	V2Param       *SystemPromptParam
	FallbackText  string
	NeedsReinject bool
}

// ResolveSystemPromptDelivery 按优先级决策系统提示词递送通道：
// 1. 方言自定义 SessionMeta；2. 标准会话 SystemPromptParam；3. 文本前缀回退（需在压缩后重注）。
func ResolveSystemPromptDelivery(dialect Dialect, initResult *InitializeResult, appendText string) SystemPromptDelivery {
	trimmed := strings.TrimSpace(appendText)
	if trimmed == "" {
		return SystemPromptDelivery{}
	}
	if dialect == nil {
		dialect = BaseDialect{}
	}
	if meta := dialect.BuildSessionMeta(initResult, trimmed); len(meta) > 0 {
		return SystemPromptDelivery{SessionMeta: meta}
	}
	if dialect.SupportsNativeSystemPrompt(initResult) {
		return SystemPromptDelivery{
			V2Param: &SystemPromptParam{
				Mode:    "append",
				Content: []ContentBlock{{Type: ContentTypeText, Text: trimmed}},
			},
		}
	}
	return SystemPromptDelivery{FallbackText: trimmed, NeedsReinject: true}
}

// ChildActivity 表示经协议层或 Dialect 解析后的单条子代理活动记录（纯内存协议态，零磁盘访问）。
type ChildActivity struct {
	ChildID     string
	Label       string
	Agent       string
	Description string
	Prompt      string
	Model       string
	Line        string
	Status      string
	ToolCallKey string
	IsToolCall  bool
	Tokens      int
	IsError     bool
}

// ParseChildActivityPayload 将标准 JSON-RPC 子代理通知对象解析为 ChildActivity；
// 严格区分嵌套 ACP SessionUpdate（绝不把内部工具 completed 当作子代理终态）与子代理状态载荷。
func ParseChildActivityPayload(payload map[string]any) (ChildActivity, bool) {
	if len(payload) == 0 {
		return ChildActivity{}, false
	}
	upd, _ := payload["update"].(map[string]any)
	childID := strings.TrimSpace(firstStringMap(payload, "childSessionId", "childId", "subagentId"))
	if childID == "" && upd != nil {
		childID = strings.TrimSpace(firstStringMap(upd, "childSessionId", "childId", "subagentId"))
	}
	if childID == "" {
		childID = strings.TrimSpace(firstStringMap(payload, "sessionId"))
	}
	if childID == "" {
		return ChildActivity{}, false
	}

	kind := strings.ToLower(strings.TrimSpace(firstStringMap(payload, "type")))
	isSessionUpdate := kind == "update" || (kind == "" && upd != nil && strings.TrimSpace(firstStringMap(upd, "sessionUpdate")) != "")
	label := strings.TrimSpace(firstStringMap(payload, "label", "title", "name", "role"))
	if !isSessionUpdate && label == "" && upd != nil {
		label = strings.TrimSpace(firstStringMap(upd, "label", "title", "name", "role"))
	}

	act := ChildActivity{
		ChildID:     childID,
		Label:       label,
		Agent:       strings.TrimSpace(firstStringMap(payload, "agent", "role")),
		Description: strings.TrimSpace(firstStringMap(payload, "description")),
		Prompt:      strings.TrimSpace(firstStringMap(payload, "prompt")),
		Model:       strings.TrimSpace(firstStringMap(payload, "model")),
	}
	if isSessionUpdate {
		if upd != nil {
			sessUpd := strings.ToLower(strings.TrimSpace(firstStringMap(upd, "sessionUpdate", "type")))
			if sessUpd == "tool_call" || sessUpd == "tool_call_update" {
				act.Line = formatRelayedToolLine(upd)
				act.IsToolCall = true
				act.ToolCallKey = strings.TrimSpace(firstStringMap(upd, "toolCallId", "id"))
			} else {
				act.Line = extractNestedChildText(upd)
			}
		}
		return act, true
	}

	act.Status = strings.ToLower(strings.TrimSpace(firstStringMap(payload, "state", "status")))
	if act.Status == "" && kind == "" && upd != nil {
		act.Status = strings.ToLower(strings.TrimSpace(firstStringMap(upd, "state", "status")))
	}
	act.Line = strings.TrimSpace(firstStringMap(payload, "summary", "output", "message", "text", "delta", "detail"))
	if act.Line == "" && upd != nil {
		act.Line = strings.TrimSpace(firstStringMap(upd, "summary", "output", "message", "text", "delta", "title"))
	}
	if errText := strings.TrimSpace(firstStringMap(payload, "error")); errText != "" {
		act.IsError = true
		if act.Line == "" {
			act.Line = "Error: " + errText
		} else if !strings.Contains(act.Line, errText) {
			act.Line = act.Line + " (" + errText + ")"
		}
	}
	if payload["isError"] == true || (upd != nil && upd["isError"] == true) {
		act.IsError = true
	}
	act.Tokens = finitePosInt(payload["tokens"])
	return act, true
}

func isTerminalSubagentStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "done", "succeeded", "success", "failed", "error", "cancelled", "canceled", "aborted":
		return true
	default:
		return false
	}
}

func isErrorSubagentStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "failed", "error", "cancelled", "canceled", "aborted":
		return true
	default:
		return false
	}
}

func formatRelayedToolLine(upd map[string]any) string {
	title := strings.TrimSpace(firstStringMap(upd, "title", "name", "kind"))
	status := strings.TrimSpace(firstStringMap(upd, "status"))
	if title == "" {
		title = "tool"
	}
	if status != "" {
		return fmt.Sprintf("[%s] %s", status, title)
	}
	return title
}

func extractNestedChildText(upd map[string]any) string {
	if content, ok := upd["content"].(map[string]any); ok {
		if txt := strings.TrimSpace(strFromAny(content["text"])); txt != "" {
			return txt
		}
	}
	return strings.TrimSpace(firstStringMap(upd, "text", "delta", "message", "title"))
}

func shortSubagentID(id string) string {
	if len(id) <= 8 {
		return id
	}
	return id[:8]
}

func buildSubagentToolCallID(childID string) string {
	var b strings.Builder
	b.WriteString("subagent-")
	for _, r := range childID {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
		if b.Len() >= 120 {
			break
		}
	}
	return b.String()
}

func isJSONMap(v any) bool {
	_, ok := v.(map[string]any)
	return ok
}

func intFromAny(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return int(n)
		}
		return 0
	default:
		return 0
	}
}

func strFromAny(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case bool:
		return strconv.FormatBool(x)
	default:
		return ""
	}
}

func firstStringMap(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func finitePosInt(v any) int {
	switch x := v.(type) {
	case int:
		if x > 0 {
			return x
		}
	case int64:
		if x > 0 {
			return int(x)
		}
	case float64:
		if x > 0 && x == x && x < 1e15 {
			return int(x)
		}
	}
	return 0
}

var (
	canonicalToolInputKeyMap = map[string]string{
		"Path": "path", "AbsolutePath": "path", "TargetFile": "path", "FilePath": "path",
		"file_path": "path", "filePath": "path", "target_file": "path", "absolute_path": "path",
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
		"get_file_contents": "read", "read_file_content": "read", "fs_read": "read",
		"write": "write", "write_file": "write", "write_to_file": "write", "create_file": "write",
		"write_text_file": "write", "fs_write": "write",
		"edit": "edit", "edit_file": "edit", "replace_file_content": "edit", "multi_replace_file_content": "edit",
		"apply_patch": "edit", "patch_file": "edit", "str_replace": "edit", "str_replace_editor": "edit",
		"ls": "ls", "list_dir": "ls", "list_directory": "ls", "list_files": "ls", "ls_dir": "ls",
		"glob": "glob", "find_by_name": "glob", "glob_files": "glob", "find_files": "glob", "search_files": "glob",
		"grep": "grep", "grep_search": "grep", "ripgrep": "grep", "search_content": "grep",
		"text_search": "grep", "search_in_files": "grep",
		"bash": "bash", "run_command": "bash", "execute_command": "bash", "exec_command": "bash",
		"exec": "bash", "shell": "bash", "run_shell_command": "bash", "execute_bash": "bash", "terminal": "bash",
		"web_search": "web_search", "search_web": "web_search", "google_search": "web_search",
		"web_fetch": "web_fetch", "read_url_content": "web_fetch", "fetch_url": "web_fetch", "http_fetch": "web_fetch",
		"call_mcp_tool": "mcp_call", "todo_write": "todo_write", "update_steps": "todo_write", "write_todos": "todo_write",
	}
	acpKindToCanonicalTool = map[string]string{
		"execute": "bash", "command": "bash", "shell": "bash", "bash": "bash", "terminal": "bash",
		"read": "read", "edit": "edit", "write": "write", "search": "grep", "fetch": "web_fetch",
	}
)

// NormalizeToolInput 将不同 ACP CLI 的 PascalCase/camelCase 工具入参键归一化为 Plume 规范 snake_case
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

// CanonicalToolCallName 综合 ToolCall 与可选 PermissionSubject 返回 Plume 规范工具名。
func CanonicalToolCallName(tc *ToolCall, subject *PermissionSubject) string {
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
