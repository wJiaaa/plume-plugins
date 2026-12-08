// Package acpkit 提供基于 pkg/enginekit 构建的 L2 通用 ACP（Agent Client Protocol）v1/v2 协议底座：
// NDJSON JSON-RPC 2.0 传输（32 MiB 单帧封顶 / 180 KiB 分片 / 有序关联取消）、会话与权限/提问状态机、
// HTTP MCP 透传、带 5 态前像枚举的 file_will_write/file_changed 构造器、子代理事件翻译与 Dialect 扩展契约。
// 本包严禁爬取任何第三方 CLI 私有磁盘目录。
//
// types.go 定义标准 ACP v1/v2 线协议数据结构与共享启动规格。
package acpkit

import (
	"context"
	"encoding/json"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

// ClientCapabilities 硬编码声明安全客户端能力：禁用本地文件系统与终端回调，仅开放表单征询。
type ClientCapabilities struct {
	FS          ClientFSCapabilities          `json:"fs"`
	Terminal    bool                          `json:"terminal"`
	Elicitation ClientElicitationCapabilities `json:"elicitation"`
}

// ClientFSCapabilities 显式禁用远端 Agent 反向回调读写本地文件。
type ClientFSCapabilities struct {
	ReadTextFile  bool `json:"readTextFile"`
	WriteTextFile bool `json:"writeTextFile"`
}

// ClientElicitationCapabilities 声明仅支持结构化表单征询。
type ClientElicitationCapabilities struct {
	Form map[string]any `json:"form"`
}

// ClientInfo 描述 ACP 客户端标识信息。
type ClientInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// InitializeParams 描述 ACP initialize 握手请求载荷。
type InitializeParams struct {
	ProtocolVersion    int                `json:"protocolVersion"`
	ClientInfo         ClientInfo         `json:"clientInfo"`
	ClientCapabilities ClientCapabilities `json:"clientCapabilities"`
}

// InitializeResult 描述 ACP initialize 握手响应载荷。
type InitializeResult struct {
	ProtocolVersion   any            `json:"protocolVersion,omitempty"`
	Info              map[string]any `json:"info,omitempty"`
	Capabilities      map[string]any `json:"capabilities,omitempty"`
	AgentInfo         map[string]any `json:"agentInfo,omitempty"`
	AgentCapabilities map[string]any `json:"agentCapabilities,omitempty"`
	AuthMethods       []any          `json:"authMethods,omitempty"`
	ConfigOptions     []ConfigOption `json:"configOptions,omitempty"`
	Meta              map[string]any `json:"_meta,omitempty"`
}

// ConfigOptionValue 描述单个会话配置项的可选值。
type ConfigOptionValue struct {
	Value       string `json:"value"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

// ConfigOption 描述会话级配置项（mode / model / thought_level 等），反序列化同时兼容扁平与分组选项。
type ConfigOption struct {
	ID           string              `json:"id"`
	Name         string              `json:"name,omitempty"`
	Category     string              `json:"category,omitempty"`
	CurrentValue string              `json:"currentValue,omitempty"`
	Options      []ConfigOptionValue `json:"options,omitempty"`
	Type         string              `json:"type,omitempty"`
}

// UnmarshalJSON 兼容 ACP v2 扁平项 {value,name} 与分组项 {group,name,options:[...]}。
func (o *ConfigOption) UnmarshalJSON(data []byte) error {
	var raw struct {
		ID           string            `json:"id"`
		Name         string            `json:"name,omitempty"`
		Category     string            `json:"category,omitempty"`
		CurrentValue string            `json:"currentValue,omitempty"`
		Options      []json.RawMessage `json:"options,omitempty"`
		Type         string            `json:"type,omitempty"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	o.ID = raw.ID
	o.Name = raw.Name
	o.Category = raw.Category
	o.CurrentValue = raw.CurrentValue
	o.Type = raw.Type
	if len(raw.Options) == 0 {
		o.Options = nil
		return nil
	}
	flat := make([]ConfigOptionValue, 0, len(raw.Options))
	for _, entry := range raw.Options {
		var item struct {
			Value       string              `json:"value"`
			Name        string              `json:"name,omitempty"`
			Description string              `json:"description,omitempty"`
			Options     []ConfigOptionValue `json:"options,omitempty"`
		}
		if json.Unmarshal(entry, &item) != nil {
			continue
		}
		if item.Value != "" {
			flat = append(flat, ConfigOptionValue{
				Value:       item.Value,
				Name:        item.Name,
				Description: item.Description,
			})
			continue
		}
		for _, sub := range item.Options {
			if sub.Value != "" {
				flat = append(flat, sub)
			}
		}
	}
	o.Options = flat
	return nil
}

// SlashCommand 描述 ACP 上报的单条斜杠命令元数据。
type SlashCommand struct {
	Name        string             `json:"name"`
	Description string             `json:"description,omitempty"`
	Input       *SlashCommandInput `json:"input,omitempty"`
}

// SlashCommandInput 描述斜杠命令参数提示。
type SlashCommandInput struct {
	Hint string `json:"hint,omitempty"`
}

// HTTPMCPHeader 描述 HTTP MCP 服务器的单条请求头。
type HTTPMCPHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// HTTPMCPServer 描述透传给 ACP 会话的单条 HTTP MCP 服务器配置。
type HTTPMCPServer struct {
	Type    string          `json:"type"`
	Name    string          `json:"name"`
	URL     string          `json:"url"`
	Headers []HTTPMCPHeader `json:"headers"`
}

// EmbeddedResource 描述 ACP session/prompt 的内嵌文本资源载荷。
type EmbeddedResource struct {
	URI      string `json:"uri"`
	MimeType string `json:"mimeType,omitempty"`
	Text     string `json:"text"`
}

// ContentBlock 描述 ACP session/prompt 的文本、图像、音频或内嵌资源内容块。
type ContentBlock struct {
	Type     string            `json:"type"`
	Text     string            `json:"text,omitempty"`
	MimeType string            `json:"mimeType,omitempty"`
	Data     string            `json:"data,omitempty"`
	Resource *EmbeddedResource `json:"resource,omitempty"`
}

// SystemPromptParam 描述 ACP v2 标准会话系统提示词追加参数。
type SystemPromptParam struct {
	Mode    string         `json:"mode"`
	Content []ContentBlock `json:"content"`
}

// SessionMode 描述可用会话模式。
type SessionMode struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// SessionModes 描述会话当前模式与可用模式集合。
type SessionModes struct {
	CurrentModeID  string        `json:"currentModeId,omitempty"`
	AvailableModes []SessionMode `json:"availableModes,omitempty"`
}

// SessionModel 描述 session/new 返回的候选模型摘要。
type SessionModel struct {
	ModelID     string `json:"modelId"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

// SessionModels 描述会话当前模型与候选模型集合。
type SessionModels struct {
	CurrentModelID  string         `json:"currentModelId,omitempty"`
	AvailableModels []SessionModel `json:"availableModels,omitempty"`
}

// SessionNewParams 描述 session/new 请求参数。
type SessionNewParams struct {
	CWD          string             `json:"cwd"`
	MCPServers   []HTTPMCPServer    `json:"mcpServers"`
	SystemPrompt *SystemPromptParam `json:"systemPrompt,omitempty"`
	Meta         map[string]any     `json:"_meta,omitempty"`
}

// SessionResumeParams 描述 session/resume 或 session/load 请求参数。
type SessionResumeParams struct {
	SessionID    string             `json:"sessionId"`
	CWD          string             `json:"cwd"`
	MCPServers   []HTTPMCPServer    `json:"mcpServers"`
	SystemPrompt *SystemPromptParam `json:"systemPrompt,omitempty"`
	Meta         map[string]any     `json:"_meta,omitempty"`
}

// SessionForkRequest 描述标准 ACP session/fork 请求参数。
type SessionForkRequest struct {
	SessionID  string          `json:"sessionId"`
	CWD        string          `json:"cwd"`
	MCPServers []HTTPMCPServer `json:"mcpServers"`
	Meta       map[string]any  `json:"_meta,omitempty"`
}

// SessionNewResult 描述 session/new、session/resume、session/load、session/fork 统一返回载荷。
type SessionNewResult struct {
	SessionID     string         `json:"sessionId"`
	Modes         *SessionModes  `json:"modes,omitempty"`
	Models        *SessionModels `json:"models,omitempty"`
	ConfigOptions []ConfigOption `json:"configOptions,omitempty"`
	Meta          map[string]any `json:"_meta,omitempty"`
}

// ToolLocation 描述工具调用关联的文件路径与行号。
type ToolLocation struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
}

// PermissionOption 描述 session/request_permission 的单个选项。
type PermissionOption struct {
	OptionID string         `json:"optionId"`
	Name     string         `json:"name"`
	Kind     string         `json:"kind"`
	Meta     map[string]any `json:"_meta,omitempty"`
}

// PermissionToolCall 描述权限请求关联的工具调用摘要。
type PermissionToolCall struct {
	ToolCallID string         `json:"toolCallId,omitempty"`
	Title      string         `json:"title,omitempty"`
	Kind       string         `json:"kind,omitempty"`
	RawInput   map[string]any `json:"rawInput,omitempty"`
	Locations  []ToolLocation `json:"locations,omitempty"`
	Content    []any          `json:"content,omitempty"`
	Meta       map[string]any `json:"_meta,omitempty"`
}

// PermissionRequest 描述入站 session/request_permission 载荷。
type PermissionRequest struct {
	SessionID string              `json:"sessionId"`
	ToolCall  *PermissionToolCall `json:"toolCall,omitempty"`
	Options   []PermissionOption  `json:"options"`
	Meta      map[string]any      `json:"_meta,omitempty"`
}

// PermissionOutcome 描述回传给 ACP Agent 的权限决策。
type PermissionOutcome struct {
	Outcome  string `json:"outcome"`
	OptionID string `json:"optionId,omitempty"`
}

// PromptUsage 描述 session/prompt 终态用量汇总。
type PromptUsage struct {
	InputTokens      int `json:"inputTokens,omitempty"`
	OutputTokens     int `json:"outputTokens,omitempty"`
	CachedReadTokens int `json:"cachedReadTokens,omitempty"`
	CachedWriteToken int `json:"cachedWriteTokens,omitempty"`
}

// PromptResult 描述 session/prompt 返回载荷。
type PromptResult struct {
	StopReason string       `json:"stopReason,omitempty"`
	Usage      *PromptUsage `json:"usage,omitempty"`
}

// PersistedSessionState 描述持久化在 session_store 中的 ACP 会话绑定状态（严禁含明文令牌）。
type PersistedSessionState struct {
	NativeSessionID           string   `json:"nativeSessionId"`
	CanonicalCWD              string   `json:"canonicalCwd"`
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

// LaunchSpec 描述受控 ACP 子进程启动规格（直接对齐 v2.2 ProcessSpawnRequest，含 TempDirSeedFiles）。
type LaunchSpec struct {
	Binary           string
	OverridePath     string
	Args             []string
	Env              map[string]string
	StripEnv         []string
	CWDMode          string
	SandboxMode      string
	AllowWriteDirs   []string
	TempDir          bool
	TempDirEnvKey    string
	TempDirSeedFiles []pluginsdk.ProcessTempDirSeedFile
}

// ToSpawnRequest 将 LaunchSpec 转换为标准 pluginsdk.ProcessSpawnRequest（缺省强制 isolated-empty）。
func (s LaunchSpec) ToSpawnRequest() pluginsdk.ProcessSpawnRequest {
	cwdMode := s.CWDMode
	if cwdMode == "" {
		cwdMode = "isolated-empty"
	}
	return pluginsdk.ProcessSpawnRequest{
		Binary:           s.Binary,
		OverridePath:     s.OverridePath,
		Args:             append([]string(nil), s.Args...),
		CWDMode:          cwdMode,
		Env:              s.Env,
		StripEnv:         append([]string(nil), s.StripEnv...),
		SandboxMode:      s.SandboxMode,
		AllowWriteDirs:   append([]string(nil), s.AllowWriteDirs...),
		TempDir:          s.TempDir,
		TempDirEnvKey:    s.TempDirEnvKey,
		TempDirSeedFiles: append([]pluginsdk.ProcessTempDirSeedFile(nil), s.TempDirSeedFiles...),
	}
}

// RawSessionUpdate 表示入站 session/update 通知的通用 JSON 对象。
type RawSessionUpdate = map[string]any

// SessionHandlers 描述绑定到共享 ACP 服务器上单个 sessionId 的入站处理器集合。
type SessionHandlers struct {
	OnSessionUpdate func(update RawSessionUpdate)
	OnPermission    func(ctx context.Context, req PermissionRequest) PermissionOutcome
	OnElicitation   func(ctx context.Context, req ElicitationRequest) ElicitationResult
	OnNotification  func(method string, params json.RawMessage)
	OnClose         func(CloseInfo)
}

// PoolOptions 配置 SharedServerPool。
type PoolOptions struct {
	Bridge              enginekit.StdioBridge
	Dialect             Dialect
	ClientInfo          ClientInfo
	MaxConcurrentStarts int
	IdleTimeout         time.Duration
	DisableIdleTimeout  bool
	GracefulStopWait    time.Duration
	InitTimeout         time.Duration
	MaxNDJSONLineBytes  int
	OnStderr            func(profileKey, chunk string)
	OnProtocolError     func(profileKey string, err error, rawLine string)
	OnRetire            func(profileKey, reason string)
}

// SharedServerEntry 暴露已初始化共享 ACP 连接与底层进程句柄的只读视图。
type SharedServerEntry struct {
	ProfileKey string
	ProcID     string
	TempDir    string
	Conn       *Connection
	InitResult InitializeResult
}
