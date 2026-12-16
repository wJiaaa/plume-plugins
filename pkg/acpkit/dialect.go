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
)

// Dialect 封装不同 ACP Agent 之间的协议方言差异；
// 具体插件（如 com.plumeai.antigravity）可嵌入 BaseDialect 并按需覆盖特定方言行为。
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

// InitProtocolDialect 为可选方言扩展接口，允许特定 CLI 指定 initialize 首轮请求的协议版本（1 或 2）。
type InitProtocolDialect interface {
	InitProtocolVersion() int
}

// AuthPolicyDialect 为可选方言扩展接口，允许方言禁用自动协议认证（如 OpenCode 空壳实现）
// 或精准覆写认证错误判定（如过滤 Kiro 模型不可用 / Qwen workspace_change_in_progress 等非认证 -32000）。
type AuthPolicyDialect interface {
	DisableAutoAuthenticate() bool
	IsAuthRequiredError(err error) (isAuth bool, decided bool)
}

// MCPPolicyDialect 为可选方言扩展接口，允许已核验方言声明支持未在 initialize 中显式宣告的 HTTP MCP
// （如 Antigravity 开启后避免错误退化至 Stdio Bridge）。
type MCPPolicyDialect interface {
	AcceptsUnadvertisedHTTPMCP() bool
}

// CompactionDialect 为可选方言扩展接口，允许方言声明专属压缩 RPC 方法（如 Kiro 的 "_kiro/session/compact"）
// 或专属压缩斜杠命令（如 Qwen 的 "/compress"）。
type CompactionDialect interface {
	CompactMethod() string
	CompactSlashCommand() string
}

// ModePolicyDialect 为可选方言扩展接口，允许方言显式禁用 session/set_mode
// （例如 Kiro 的 mode 为 Agent 选单，切换会重置模型，需改走 autopilot 配置项）。
type ModePolicyDialect interface {
	ForbidsSetMode() bool
}

// ModelPolicyDialect 为可选方言扩展接口，允许方言显式禁止旧版 session/set_model
// （例如 Qwen 调 session/set_model 会改写本地 settings.json，固定走 set_config_option("model")）。
type ModelPolicyDialect interface {
	ForbidsSetModel() bool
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
	if errText := extractErrorFieldText(payload["error"]); errText != "" {
		act.IsError = true
		if act.Line == "" {
			act.Line = "Error: " + errText
		} else if !strings.Contains(act.Line, errText) {
			act.Line = act.Line + " (" + errText + ")"
		}
	} else if upd != nil {
		if errText := extractErrorFieldText(upd["error"]); errText != "" {
			act.IsError = true
			if act.Line == "" {
				act.Line = "Error: " + errText
			} else if !strings.Contains(act.Line, errText) {
				act.Line = act.Line + " (" + errText + ")"
			}
		}
	}
	if payload["isError"] == true || (upd != nil && upd["isError"] == true) {
		act.IsError = true
	}
	act.Tokens = finitePosInt(payload["tokens"])
	return act, true
}

func extractErrorFieldText(raw any) string {
	switch x := raw.(type) {
	case string:
		return strings.TrimSpace(x)
	case map[string]any:
		if msg := firstStringMap(x, "message", "detail", "details", "reason", "error"); msg != "" {
			return msg
		}
		if nested, ok := x["error"]; ok {
			return extractErrorFieldText(nested)
		}
	}
	return ""
}

func isTerminalSubagentStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "done", "succeeded", "success", "failed", "error", "cancelled", "canceled", "aborted", "interrupted", "stopped":
		return true
	default:
		return false
	}
}

func isErrorSubagentStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "failed", "error", "cancelled", "canceled", "aborted", "interrupted", "stopped":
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
