// Package acp 实现通用 ACP（Agent Client Protocol）v1/v2 双向 JSON-RPC 传输、
// 协议状态机、权限安全策略闸门与共享常驻子进程多路复用连接池。
//
// types.go 定义 ACP 协议数据结构、受控进程桥接接口与方言契约。
package acp

import (
	"context"
	"encoding/json"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

// ResolveResult 描述 process.stdio/resolve 的完整返回（包含宿主下发的只读受保护目录列表）。
type ResolveResult struct {
	Found         bool     `json:"found"`
	Path          string   `json:"path,omitempty"`
	Fingerprint   string   `json:"fingerprint,omitempty"`
	SSHEnvVar     string   `json:"sshEnvVar,omitempty"`
	Platform      string   `json:"platform,omitempty"`
	ProtectedDirs []string `json:"protectedDirs,omitempty"`
}

// TempDirSeedFile 描述启用宿主 TempDir 时由宿主从用户目录只读复制到私有临时目录的配置小文件。
type TempDirSeedFile struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

// SeededStdioBridge 是 StdioBridge 的可选扩展接口，用于在拉起进程时透传宿主侧 TempDirSeedFiles。
type SeededStdioBridge interface {
	SpawnWithSeeds(ctx context.Context, req pluginsdk.ProcessSpawnRequest, seeds []TempDirSeedFile) (pluginsdk.ProcessSpawnResult, error)
}

// SpawnWithLaunchSpec 根据 LaunchSpec 拉起受控子进程；若包含 TempDirSeedFiles 且桥接支持则一并透传。
func SpawnWithLaunchSpec(ctx context.Context, bridge StdioBridge, spec LaunchSpec) (pluginsdk.ProcessSpawnResult, error) {
	req := pluginsdk.ProcessSpawnRequest{
		Binary:         spec.Binary,
		OverridePath:   spec.OverridePath,
		Args:           spec.Args,
		CWDMode:        spec.CWDMode,
		Env:            spec.Env,
		StripEnv:       spec.StripEnv,
		SandboxMode:    spec.SandboxMode,
		AllowWriteDirs: spec.AllowWriteDirs,
		TempDir:        spec.TempDir,
		TempDirEnvKey:  spec.TempDirEnvKey,
	}
	if len(spec.TempDirSeedFiles) > 0 {
		if sb, ok := bridge.(SeededStdioBridge); ok {
			return sb.SpawnWithSeeds(ctx, req, spec.TempDirSeedFiles)
		}
	}
	return bridge.Spawn(ctx, req)
}

// StdioBridge 抽象受控子进程 stdio 能力，便于生产接入 pluginsdk.Host 与测试注入假实现。
type StdioBridge interface {
	Resolve(ctx context.Context, req pluginsdk.ProcessResolveRequest) (ResolveResult, error)
	Spawn(ctx context.Context, req pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error)
	Write(ctx context.Context, procID string, data []byte) (pluginsdk.ProcessWriteResult, error)
	CloseStdin(ctx context.Context, procID string) error
	Kill(ctx context.Context, procID string, force bool) (pluginsdk.ProcessKillResult, error)
	OnEvent(procID string, fn func(pluginapi.ProcessStdioEvent)) func()
}

// ClientCapabilities 硬编码声明客户端能力：禁用本地文件系统与终端回调，仅开放表单征询。
type ClientCapabilities struct {
	FS          ClientFSCapabilities          `json:"fs"`
	Terminal    bool                          `json:"terminal"`
	Elicitation ClientElicitationCapabilities `json:"elicitation"`
}

// ClientFSCapabilities 显式禁用远端 Agent 回调读写本地文件。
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

// InitializeParams 描述 ACP initialize 请求载荷。
type InitializeParams struct {
	ProtocolVersion    int                `json:"protocolVersion"`
	ClientInfo         ClientInfo         `json:"clientInfo"`
	ClientCapabilities ClientCapabilities `json:"clientCapabilities"`
}

// InitializeResult 描述 ACP initialize 响应载荷。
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

// ConfigOptionValue 描述单个配置项的可选值。
type ConfigOptionValue struct {
	Value       string `json:"value"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

// ConfigOption 描述会话级配置项（mode / model / thought_level 等），反序列化兼容扁平与分组选项。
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

// SessionNewResult 描述 session/new、session/resume、session/load 返回载荷。
type SessionNewResult struct {
	SessionID     string         `json:"sessionId"`
	Modes         *SessionModes  `json:"modes,omitempty"`
	Models        *SessionModels `json:"models,omitempty"`
	ConfigOptions []ConfigOption `json:"configOptions,omitempty"`
	Meta          map[string]any `json:"_meta,omitempty"`
}

// ToolLocation 描述工具调用关联的路径与行号。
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

// ElicitationRequest 描述入站 elicitation/create 表单征询载荷。
type ElicitationRequest struct {
	SessionID       string         `json:"sessionId,omitempty"`
	Message         string         `json:"message,omitempty"`
	RequestedSchema map[string]any `json:"requestedSchema,omitempty"`
	Meta            map[string]any `json:"_meta,omitempty"`
}

// ElicitationResult 描述回传给 ACP Agent 的表单征询结果。
type ElicitationResult struct {
	Action  string         `json:"action"`
	Content map[string]any `json:"content,omitempty"`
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

// PersistedSessionState 描述持久化在 session_store 中的会话绑定状态（严禁含明文令牌）。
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

// SessionForkRequest 描述标准 ACP session/fork 请求载荷。
type SessionForkRequest struct {
	SessionID  string          `json:"sessionId"`
	CWD        string          `json:"cwd"`
	MCPServers []HTTPMCPServer `json:"mcpServers"`
	Meta       map[string]any  `json:"_meta,omitempty"`
}

// LaunchSpec 描述受控 ACP 子进程启动规格。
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
	TempDirSeedFiles []TempDirSeedFile
}

// DialectBridge 暴露 ACP 协议层所需的最小方言回调。
type DialectBridge interface {
	DetectProtocolVersion(initResult InitializeResult) int
	IsInteractionPermission(req PermissionRequest) bool
}

// RawSessionUpdate 表示入站 session/update 通知的通用 JSON 对象。
type RawSessionUpdate = map[string]any

// RawParams 是入站通知或请求的通用原始 JSON。
type RawParams = json.RawMessage
