// Package acpkit 提供基于 pkg/enginekit 原生管道构建的通用 ACP（Agent Client Protocol）v2 领域核：
// 纯 v2 领域模型、逻辑单一 v1/v2 线层适配边界、统一回合终态状态机、隐私安全诊断环 WireLog、
// NDJSON JSON-RPC 2.0 传输、三档 MCP 桥接、薄宿主审批桥与 Dialect 扩展契约。
// 本包严禁爬取任何第三方 CLI 私有磁盘目录。
//
// model.go 定义纯 ACP v2 领域模型（对齐 @agentclientprotocol/sdk@1.4.0 v2 draft Schema），
// 屏蔽所有 v1/v2 线层字段差异，供协议状态机、会话层、MCP 桥与审批桥统一消费。
package acpkit

import (
	"encoding/json"
	"strings"
)

// ProtocolVersionV1 与 ProtocolVersionV2 标识 ACP 线上整型协议主版本。
const (
	ProtocolVersionV1 = 1
	ProtocolVersionV2 = 2
)

// Implementation 描述 ACP 客户端或 Agent 的实现标识。
type Implementation struct {
	Name    string         `json:"name"`
	Title   string         `json:"title,omitempty"`
	Version string         `json:"version"`
	Meta    map[string]any `json:"_meta,omitempty"`
}

// ClientInfo 为 Implementation 的语义别名，表示客户端身份信息。
type ClientInfo = Implementation

// ClientElicitationCapabilities 声明客户端支持的征询交互模式（form 与 url）。
type ClientElicitationCapabilities struct {
	Form bool           `json:"form,omitempty"`
	URL  bool           `json:"url,omitempty"`
	Meta map[string]any `json:"_meta,omitempty"`
}

// ClientCapabilities 描述客户端在 initialize 阶段宣告的安全能力集合。
// 本地文件读写（fs）与终端回调（terminal）在 Plume 中永久禁用，不由本结构开放。
type ClientCapabilities struct {
	Elicitation  ClientElicitationCapabilities `json:"elicitation"`
	TerminalAuth bool                          `json:"terminalAuth,omitempty"`
	Meta         map[string]any                `json:"_meta,omitempty"`
}

// DefaultClientCapabilities 返回 Plume 默认安全客户端能力（开放 form+url 征询，禁终端认证与本地 fs/terminal 回调）。
func DefaultClientCapabilities() ClientCapabilities {
	return ClientCapabilities{
		Elicitation: ClientElicitationCapabilities{
			Form: true,
			URL:  true,
		},
		TerminalAuth: false,
	}
}

// PromptCapabilities 描述远端会话支持的多模态提示词输入能力。
type PromptCapabilities struct {
	Image           bool           `json:"image,omitempty"`
	Audio           bool           `json:"audio,omitempty"`
	EmbeddedContext bool           `json:"embeddedContext,omitempty"`
	Meta            map[string]any `json:"_meta,omitempty"`
}

// MCPCapabilities 描述远端会话支持的 MCP 传输能力（Stdio / HTTP / SSE / MCP-over-ACP）。
type MCPCapabilities struct {
	Stdio bool           `json:"stdio,omitempty"`
	HTTP  bool           `json:"http,omitempty"`
	SSE   bool           `json:"sse,omitempty"`
	ACP   bool           `json:"acp,omitempty"`
	Meta  map[string]any `json:"_meta,omitempty"`
}

// SessionCapabilities 统一表达 v1 与 v2 归一化后的会话生命周期、多目录、多模态与 MCP 能力。
type SessionCapabilities struct {
	Baseline              bool               `json:"baseline,omitempty"`
	Resume                bool               `json:"resume,omitempty"`
	Load                  bool               `json:"load,omitempty"`
	List                  bool               `json:"list,omitempty"`
	Close                 bool               `json:"close,omitempty"`
	Delete                bool               `json:"delete,omitempty"`
	Fork                  bool               `json:"fork,omitempty"`
	AdditionalDirectories bool               `json:"additionalDirectories,omitempty"`
	SystemPrompt          bool               `json:"systemPrompt,omitempty"`
	Prompt                PromptCapabilities `json:"prompt"`
	MCP                   MCPCapabilities    `json:"mcp"`
	Meta                  map[string]any     `json:"_meta,omitempty"`
}

// AgentCapabilities 统一表达远端 Agent 经 initialize 归一化后的能力集合。
type AgentCapabilities struct {
	Session SessionCapabilities `json:"session"`
	Auth    bool                `json:"auth,omitempty"`
	Meta    map[string]any      `json:"_meta,omitempty"`
}

// AuthMethodType 区分认证方式类型（agent 协议内认证 vs terminal 外部终端认证）。
type AuthMethodType string

const (
	// AuthMethodTypeAgent 表示可通过协议 auth/login 或 authenticate 发起的 Agent 内认证。
	AuthMethodTypeAgent AuthMethodType = "agent"
	// AuthMethodTypeTerminal 表示必须由外部终端执行的登录方式，绝不可发送给 auth/login。
	AuthMethodTypeTerminal AuthMethodType = "terminal"
)

// EnvVariable 描述一条键值对环境变量（用于 v2 认证参数与 Stdio MCP 启动配置）。
type EnvVariable struct {
	Name  string         `json:"name"`
	Value string         `json:"value"`
	Meta  map[string]any `json:"_meta,omitempty"`
}

// AuthMethod 描述远端 Agent 宣告的单条认证方式（归一化 v1 id 与 v2 methodId）。
type AuthMethod struct {
	Type        AuthMethodType `json:"type"`
	MethodID    string         `json:"methodId"`
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Args        []string       `json:"args,omitempty"`
	Env         []EnvVariable  `json:"env,omitempty"`
	Meta        map[string]any `json:"_meta,omitempty"`
}

// IsTerminal 判断该认证方式是否属于禁止协议内登录的 terminal 类型。
func (m AuthMethod) IsTerminal() bool {
	return strings.EqualFold(strings.TrimSpace(string(m.Type)), string(AuthMethodTypeTerminal))
}

// InitializeResult 描述经 wire_v1_init 归一化后的标准 initialize 握手结果。
type InitializeResult struct {
	ProtocolVersion int               `json:"protocolVersion"`
	NegotiatedV2    bool              `json:"negotiatedV2"`
	AgentInfo       Implementation    `json:"agentInfo"`
	Capabilities    AgentCapabilities `json:"capabilities"`
	AuthMethods     []AuthMethod      `json:"authMethods,omitempty"`
	ConfigOptions   []ConfigOption    `json:"configOptions,omitempty"`
	Meta            map[string]any    `json:"_meta,omitempty"`
}

// ConfigOptionType 区分会话配置项的值类型（枚举选择 select 或布尔开关 boolean）。
type ConfigOptionType string

const (
	// ConfigOptionTypeSelect 表示字符串枚举选择配置项。
	ConfigOptionTypeSelect ConfigOptionType = "select"
	// ConfigOptionTypeBoolean 表示布尔开关配置项。
	ConfigOptionTypeBoolean ConfigOptionType = "boolean"
)

// ConfigOptionValue 描述 select 类型会话配置项的单个候选值（保留可选分组元信息）。
type ConfigOptionValue struct {
	Value       string         `json:"value"`
	Name        string         `json:"name,omitempty"`
	Description string         `json:"description,omitempty"`
	GroupID     string         `json:"groupId,omitempty"`
	GroupName   string         `json:"groupName,omitempty"`
	Meta        map[string]any `json:"_meta,omitempty"`
}

// ConfigOption 描述归一化后的会话级配置项（同时支持 select/id 与 boolean 值，屏蔽 v1 id/group 与 v2 configId/groupId）。
type ConfigOption struct {
	ConfigID     string              `json:"configId"`
	Name         string              `json:"name,omitempty"`
	Description  string              `json:"description,omitempty"`
	Category     string              `json:"category,omitempty"`
	Type         ConfigOptionType    `json:"type,omitempty"`
	CurrentValue string              `json:"currentValue,omitempty"`
	CurrentBool  *bool               `json:"currentBool,omitempty"`
	Options      []ConfigOptionValue `json:"options,omitempty"`
	Meta         map[string]any      `json:"_meta,omitempty"`
}

// IsBoolean 判断当前配置项是否为布尔开关类型。
func (o ConfigOption) IsBoolean() bool {
	return o.Type == ConfigOptionTypeBoolean || o.CurrentBool != nil
}

// BoolValue 返回布尔配置项的当前值（非布尔或未设置时返回 false）。
func (o ConfigOption) BoolValue() bool {
	if o.CurrentBool != nil {
		return *o.CurrentBool
	}
	return strings.EqualFold(strings.TrimSpace(o.CurrentValue), "true")
}

// ConfigOptionSetValue 描述待下发的单条会话配置项变更（支持 id 字符串值或 boolean 布尔值）。
type ConfigOptionSetValue struct {
	ConfigID  string         `json:"configId"`
	Type      string         `json:"type,omitempty"`
	Value     string         `json:"value,omitempty"`
	BoolValue *bool          `json:"boolValue,omitempty"`
	Meta      map[string]any `json:"_meta,omitempty"`
}

// NewSelectConfigValue 构造 select/id 类型的配置项变更载荷。
func NewSelectConfigValue(configID, value string) ConfigOptionSetValue {
	return ConfigOptionSetValue{
		ConfigID: strings.TrimSpace(configID),
		Type:     "id",
		Value:    value,
	}
}

// NewBoolConfigValue 构造 boolean 类型的配置项变更载荷。
func NewBoolConfigValue(configID string, value bool) ConfigOptionSetValue {
	v := value
	return ConfigOptionSetValue{
		ConfigID:  strings.TrimSpace(configID),
		Type:      "boolean",
		BoolValue: &v,
	}
}

// SlashCommandInput 描述斜杠命令参数提示。
type SlashCommandInput struct {
	Hint string `json:"hint,omitempty"`
}

// SlashCommand 描述 ACP 上报的单条斜杠命令元数据。
type SlashCommand struct {
	Name        string             `json:"name"`
	Description string             `json:"description,omitempty"`
	Input       *SlashCommandInput `json:"input,omitempty"`
	Meta        map[string]any     `json:"_meta,omitempty"`
}

// MCPServerType 标识透传给 ACP 会话的 MCP 服务器传输档位。
type MCPServerType string

const (
	// MCPServerTypeHTTP 表示 Direct HTTP MCP 服务器（Tier 1）。
	MCPServerTypeHTTP MCPServerType = "http"
	// MCPServerTypeACP 表示 MCP-over-ACP 通道（Tier 2）。
	MCPServerTypeACP MCPServerType = "acp"
	// MCPServerTypeStdio 表示纯 Go Stdio Bridge 进程（Tier 3）。
	MCPServerTypeStdio MCPServerType = "stdio"
)

// HTTPMCPHeader 描述 HTTP MCP 服务器的单条请求头。
type HTTPMCPHeader struct {
	Name  string         `json:"name"`
	Value string         `json:"value"`
	Meta  map[string]any `json:"_meta,omitempty"`
}

// MCPServer 统一描述 HTTP / ACP / Stdio 三档 MCP 服务器配置。
type MCPServer struct {
	Type     MCPServerType   `json:"type"`
	Name     string          `json:"name"`
	URL      string          `json:"url,omitempty"`
	Headers  []HTTPMCPHeader `json:"headers,omitempty"`
	ServerID string          `json:"serverId,omitempty"`
	Command  string          `json:"command,omitempty"`
	Args     []string        `json:"args,omitempty"`
	Env      []EnvVariable   `json:"env,omitempty"`
	Meta     map[string]any  `json:"_meta,omitempty"`
}

// NewHTTPMCPServer 构造 Tier 1 Direct HTTP MCP 服务器配置。
func NewHTTPMCPServer(name, url string, headers []HTTPMCPHeader) MCPServer {
	return MCPServer{
		Type:    MCPServerTypeHTTP,
		Name:    name,
		URL:     url,
		Headers: append([]HTTPMCPHeader(nil), headers...),
	}
}

// NewACPMCPServer 构造 Tier 2 MCP-over-ACP 服务器配置。
func NewACPMCPServer(name, serverID string) MCPServer {
	return MCPServer{
		Type:     MCPServerTypeACP,
		Name:     name,
		ServerID: serverID,
	}
}

// NewStdioMCPServer 构造 Tier 3 Stdio Bridge MCP 服务器配置。
func NewStdioMCPServer(name, command string, args []string, env []EnvVariable) MCPServer {
	return MCPServer{
		Type:    MCPServerTypeStdio,
		Name:    name,
		Command: command,
		Args:    append([]string(nil), args...),
		Env:     append([]EnvVariable(nil), env...),
	}
}

// ContentBlock 类型常量（支持 text / image / audio / resource / resource_link）。
const (
	ContentTypeText         = "text"
	ContentTypeImage        = "image"
	ContentTypeAudio        = "audio"
	ContentTypeResource     = "resource"
	ContentTypeResourceLink = "resource_link"
)

// EmbeddedResource 描述内嵌文本或二进制资源载荷。
type EmbeddedResource struct {
	URI      string         `json:"uri"`
	MimeType string         `json:"mimeType,omitempty"`
	Text     string         `json:"text,omitempty"`
	Blob     string         `json:"blob,omitempty"`
	Meta     map[string]any `json:"_meta,omitempty"`
}

// ContentBlock 描述 ACP session/prompt 的文本、图像、音频、内嵌资源或资源链接内容块。
type ContentBlock struct {
	Type        string            `json:"type"`
	Text        string            `json:"text,omitempty"`
	MimeType    string            `json:"mimeType,omitempty"`
	Data        string            `json:"data,omitempty"`
	URI         string            `json:"uri,omitempty"`
	Name        string            `json:"name,omitempty"`
	Title       string            `json:"title,omitempty"`
	Description string            `json:"description,omitempty"`
	Size        *int64            `json:"size,omitempty"`
	Resource    *EmbeddedResource `json:"resource,omitempty"`
	Meta        map[string]any    `json:"_meta,omitempty"`
}

// SystemPromptParam 描述标准 ACP 会话系统提示词追加参数。
type SystemPromptParam struct {
	Mode    string         `json:"mode"`
	Content []ContentBlock `json:"content"`
}

// SessionMode 描述可用会话模式。
type SessionMode struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

// SessionModes 描述会话当前模式与可用模式集合（v1 兼容视图）。
type SessionModes struct {
	CurrentModeID  string        `json:"currentModeId,omitempty"`
	AvailableModes []SessionMode `json:"availableModes,omitempty"`
}

// SessionModel 描述会话返回的候选模型摘要（v1 兼容视图）。
type SessionModel struct {
	ModelID     string `json:"modelId"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

// SessionModels 描述会话当前模型与候选模型集合（v1 兼容视图）。
type SessionModels struct {
	CurrentModelID  string         `json:"currentModelId,omitempty"`
	AvailableModels []SessionModel `json:"availableModels,omitempty"`
}

// ReplayFrom 描述 ACP v2 session/resume 的历史回放起点（如 type: "start"）。
type ReplayFrom struct {
	Type string         `json:"type"`
	Meta map[string]any `json:"_meta,omitempty"`
}

// SessionNewParams 描述 session/new 领域请求参数。
type SessionNewParams struct {
	CWD                   string             `json:"cwd"`
	AdditionalDirectories []string           `json:"additionalDirectories,omitempty"`
	MCPServers            []MCPServer        `json:"mcpServers"`
	SystemPrompt          *SystemPromptParam `json:"systemPrompt,omitempty"`
	Meta                  map[string]any     `json:"_meta,omitempty"`
}

// SessionResumeParams 描述 session/resume 或 session/load 领域请求参数。
type SessionResumeParams struct {
	SessionID             string             `json:"sessionId"`
	CWD                   string             `json:"cwd"`
	AdditionalDirectories []string           `json:"additionalDirectories,omitempty"`
	MCPServers            []MCPServer        `json:"mcpServers"`
	ReplayFrom            *ReplayFrom        `json:"replayFrom,omitempty"`
	SystemPrompt          *SystemPromptParam `json:"systemPrompt,omitempty"`
	Meta                  map[string]any     `json:"_meta,omitempty"`
}

// SessionForkRequest 描述 session/fork 领域请求参数。
type SessionForkRequest struct {
	SessionID             string         `json:"sessionId"`
	CWD                   string         `json:"cwd"`
	AdditionalDirectories []string       `json:"additionalDirectories,omitempty"`
	MCPServers            []MCPServer    `json:"mcpServers"`
	Meta                  map[string]any `json:"_meta,omitempty"`
}

// SessionListParams 描述 session/list 领域请求参数。
type SessionListParams struct {
	CWD    string         `json:"cwd,omitempty"`
	Cursor string         `json:"cursor,omitempty"`
	Meta   map[string]any `json:"_meta,omitempty"`
}

// SessionInfo 描述 session/list 返回的单条远端会话元数据。
type SessionInfo struct {
	SessionID             string         `json:"sessionId"`
	CWD                   string         `json:"cwd"`
	AdditionalDirectories []string       `json:"additionalDirectories,omitempty"`
	Title                 string         `json:"title,omitempty"`
	UpdatedAt             string         `json:"updatedAt,omitempty"`
	Meta                  map[string]any `json:"_meta,omitempty"`
}

// SessionListResult 描述 session/list 返回的会话列表与分页游标。
type SessionListResult struct {
	Sessions   []SessionInfo  `json:"sessions"`
	NextCursor string         `json:"nextCursor,omitempty"`
	Meta       map[string]any `json:"_meta,omitempty"`
}

// SessionNewResult 描述 session/new、session/resume、session/load、session/fork 统一领域返回结果。
type SessionNewResult struct {
	SessionID     string         `json:"sessionId"`
	Modes         *SessionModes  `json:"modes,omitempty"`
	Models        *SessionModels `json:"models,omitempty"`
	ConfigOptions []ConfigOption `json:"configOptions,omitempty"`
	Meta          map[string]any `json:"_meta,omitempty"`
}

// ToolLocation 描述工具调用关联的文件路径与行号。
type ToolLocation struct {
	Path string         `json:"path"`
	Line int            `json:"line,omitempty"`
	Meta map[string]any `json:"_meta,omitempty"`
}

// ToolCall 表示按 toolCallId 聚合后的完整工具调用状态。
type ToolCall struct {
	ToolCallID string         `json:"toolCallId"`
	Name       string         `json:"name,omitempty"`
	Title      string         `json:"title,omitempty"`
	Kind       string         `json:"kind,omitempty"`
	Status     string         `json:"status,omitempty"`
	RawInput   map[string]any `json:"rawInput,omitempty"`
	RawOutput  any            `json:"rawOutput,omitempty"`
	Locations  []ToolLocation `json:"locations,omitempty"`
	Content    []any          `json:"content,omitempty"`
	Meta       map[string]any `json:"_meta,omitempty"`
}

// ToolCallUpdate 表示单次 tool_call 或 tool_call_update 增量载荷，精确区分字段省略与显式 null 清空。
type ToolCallUpdate struct {
	ToolCallID     string         `json:"toolCallId"`
	Name           *string        `json:"name,omitempty"`
	Title          *string        `json:"title,omitempty"`
	Kind           *string        `json:"kind,omitempty"`
	Status         *string        `json:"status,omitempty"`
	RawInput       map[string]any `json:"rawInput,omitempty"`
	RawOutput      any            `json:"rawOutput,omitempty"`
	HasLocations   bool           `json:"-"`
	Locations      []ToolLocation `json:"locations,omitempty"`
	HasContent     bool           `json:"-"`
	Content        []any          `json:"content,omitempty"`
	ClearName      bool           `json:"-"`
	ClearTitle     bool           `json:"-"`
	ClearKind      bool           `json:"-"`
	ClearStatus    bool           `json:"-"`
	ClearRawInput  bool           `json:"-"`
	ClearRawOutput bool           `json:"-"`
	ClearLocations bool           `json:"-"`
	ClearContent   bool           `json:"-"`
	Meta           map[string]any `json:"_meta,omitempty"`
}

// PermissionOption 描述 session/request_permission 的单个决策选项。
type PermissionOption struct {
	OptionID string         `json:"optionId"`
	Name     string         `json:"name"`
	Kind     string         `json:"kind"`
	Meta     map[string]any `json:"_meta,omitempty"`
}

// PermissionSubjectType 标识 v2 session/request_permission 的 subject 类型。
type PermissionSubjectType string

const (
	// PermissionSubjectToolCall 表示针对某次工具调用的权限请求。
	PermissionSubjectToolCall PermissionSubjectType = "tool_call"
	// PermissionSubjectCommand 表示针对某条终端命令执行的权限请求。
	PermissionSubjectCommand PermissionSubjectType = "command"
)

// CommandPermissionSubject 描述 v2 command 类型权限请求的命令与工作目录事实。
type CommandPermissionSubject struct {
	Command    string         `json:"command"`
	CWD        string         `json:"cwd"`
	ToolCallID string         `json:"toolCallId,omitempty"`
	TerminalID string         `json:"terminalId,omitempty"`
	Meta       map[string]any `json:"_meta,omitempty"`
}

// PermissionSubject 描述 v2 session/request_permission 的结构化操作主体。
type PermissionSubject struct {
	Type     PermissionSubjectType     `json:"type"`
	ToolCall *ToolCall                 `json:"toolCall,omitempty"`
	Command  *CommandPermissionSubject `json:"command,omitempty"`
	Raw      json.RawMessage           `json:"raw,omitempty"`
}

// PermissionRequest 描述归一化后的入站 session/request_permission 领域载荷（兼容 v1 toolCall 与 v2 title/subject）。
type PermissionRequest struct {
	SessionID   string             `json:"sessionId"`
	Title       string             `json:"title,omitempty"`
	Description string             `json:"description,omitempty"`
	Subject     *PermissionSubject `json:"subject,omitempty"`
	ToolCall    *ToolCall          `json:"toolCall,omitempty"`
	Options     []PermissionOption `json:"options"`
	Meta        map[string]any     `json:"_meta,omitempty"`
}

// PermissionOutcome 描述回传给 ACP Agent 的权限决策（"selected" + optionId 或 "cancelled"）。
// ExtraFields 可附带顶层扩展应答字段（如伪权限提问 answers），编码时严禁覆盖保留键 "outcome"。
type PermissionOutcome struct {
	Outcome     string         `json:"outcome"`
	OptionID    string         `json:"optionId,omitempty"`
	Meta        map[string]any `json:"_meta,omitempty"`
	ExtraFields map[string]any `json:"-"`
}

// ElicitationMode 区分征询交互模式（结构化表单 form 或外链 url）。
type ElicitationMode string

const (
	// ElicitationModeForm 表示结构化 JSON-Schema 表单征询。
	ElicitationModeForm ElicitationMode = "form"
	// ElicitationModeURL 表示带外链 URL 的征询（如 OAuth 登录或外部审批页）。
	ElicitationModeURL ElicitationMode = "url"
)

// ElicitationRequest 描述归一化后的入站 elicitation/create 征询载荷（支持 form+url 及 session/request 作用域）。
type ElicitationRequest struct {
	Mode            ElicitationMode `json:"mode"`
	SessionID       string          `json:"sessionId,omitempty"`
	ToolCallID      string          `json:"toolCallId,omitempty"`
	RequestID       string          `json:"requestId,omitempty"`
	ElicitationID   string          `json:"elicitationId,omitempty"`
	URL             string          `json:"url,omitempty"`
	Message         string          `json:"message"`
	RequestedSchema map[string]any  `json:"requestedSchema,omitempty"`
	Meta            map[string]any  `json:"_meta,omitempty"`
}

// ElicitationResult 描述回传给 ACP Agent 的征询响应（"accept" / "decline" / "cancel"）。
type ElicitationResult struct {
	Action  string         `json:"action"`
	Content map[string]any `json:"content,omitempty"`
	Meta    map[string]any `json:"_meta,omitempty"`
}

// ElicitationCompleteNotification 描述入站 elicitation/complete 完成通知载荷。
type ElicitationCompleteNotification struct {
	ElicitationID string         `json:"elicitationId"`
	Meta          map[string]any `json:"_meta,omitempty"`
}

// Cost 描述会话用量折算费用（ISO 4217 货币代码与金额）。
type Cost struct {
	Amount   float64        `json:"amount"`
	Currency string         `json:"currency"`
	Meta     map[string]any `json:"_meta,omitempty"`
}

// PromptUsage 描述单回合终态 Token 用量汇总。
type PromptUsage struct {
	TotalTokens       int            `json:"totalTokens,omitempty"`
	InputTokens       int            `json:"inputTokens,omitempty"`
	OutputTokens      int            `json:"outputTokens,omitempty"`
	ThoughtTokens     int            `json:"thoughtTokens,omitempty"`
	CachedReadTokens  int            `json:"cachedReadTokens,omitempty"`
	CachedWriteTokens int            `json:"cachedWriteTokens,omitempty"`
	Meta              map[string]any `json:"_meta,omitempty"`
}

// UsageUpdate 描述会话上下文窗口占用与累计费用更新（usage_update）。
type UsageUpdate struct {
	Used int            `json:"used"`
	Size int            `json:"size"`
	Cost *Cost          `json:"cost,omitempty"`
	Meta map[string]any `json:"_meta,omitempty"`
}

// PromptResult 描述单回合最终结束原因与用量汇总。
type PromptResult struct {
	StopReason string         `json:"stopReason,omitempty"`
	Usage      *PromptUsage   `json:"usage,omitempty"`
	Meta       map[string]any `json:"_meta,omitempty"`
}

// SessionRunState 标识 ACP v2 state_update 通知驱动的会话运行状态。
type SessionRunState string

const (
	// SessionStateRunning 表示远端会话正在执行推理或工具。
	SessionStateRunning SessionRunState = "running"
	// SessionStateRequiresAction 表示远端会话暂停等待客户端人工确认或征询。
	SessionStateRequiresAction SessionRunState = "requires_action"
	// SessionStateIdle 表示远端会话已回到空闲态（携带本回合 stopReason 与 usage）。
	SessionStateIdle SessionRunState = "idle"
)

// StateUpdate 描述 ACP v2 session/update 中的 state_update 状态迁移载荷。
type StateUpdate struct {
	State      SessionRunState `json:"state"`
	StopReason string          `json:"stopReason,omitempty"`
	Usage      *PromptUsage    `json:"usage,omitempty"`
	Meta       map[string]any  `json:"_meta,omitempty"`
}

// PersistedSessionState 描述持久化在 session_store 中的 ACP 会话绑定状态（严禁含明文令牌）。
type PersistedSessionState struct {
	EngineID                  string   `json:"engineId,omitempty"`
	LaunchConfigFingerprint   string   `json:"launchConfigFingerprint,omitempty"`
	NativeSessionID           string   `json:"nativeSessionId"`
	CanonicalCWD              string   `json:"canonicalCwd"`
	AdditionalDirectories     []string `json:"additionalDirectories,omitempty"`
	Poisoned                  bool     `json:"poisoned,omitempty"`
	ModelID                   string   `json:"modelId,omitempty"`
	SupportsPlanMode          bool     `json:"supportsPlanMode,omitempty"`
	BriefingDelivered         bool     `json:"briefingDelivered,omitempty"`
	PeakContextTokens         int      `json:"peakContextTokens,omitempty"`
	PendingCompactionReinject bool     `json:"pendingCompactionReinject,omitempty"`
	MCPFingerprint            string   `json:"mcpFingerprint,omitempty"`
	MCPServerKeys             []string `json:"mcpServerKeys,omitempty"`
	CompletedTurns            int      `json:"completedTurns,omitempty"`
	UpdatedAt                 int64    `json:"updatedAt,omitempty"`
}

// RawSessionUpdate 表示入站 session/update 通知的通用 JSON 对象。
type RawSessionUpdate = map[string]any
