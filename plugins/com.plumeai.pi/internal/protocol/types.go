// Package protocol 定义 Pi Coding Agent (--mode rpc) 完整 JSONL 线协议类型、命令与事件结构体、配置项及双向通信客户端。
//
// types.go 定义 Pi RPC 命令、响应、会话事件、Extension UI 子协议、插件配置与受控宿主接口契约。
package protocol

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

// Pi RPC 命令类型常量（对齐 @earendil-works/pi-coding-agent v1.8.0 rpc-types.ts）。
const (
	CmdPrompt                     = "prompt"
	CmdSteer                      = "steer"
	CmdFollowUp                   = "follow_up"
	CmdAbort                      = "abort"
	CmdClearQueue                 = "clear_queue"
	CmdNewSession                 = "new_session"
	CmdGetState                   = "get_state"
	CmdGetMessages                = "get_messages"
	CmdSetModel                   = "set_model"
	CmdCycleModel                 = "cycle_model"
	CmdGetAvailableModels         = "get_available_models"
	CmdSetThinkingLevel           = "set_thinking_level"
	CmdCycleThinkingLevel         = "cycle_thinking_level"
	CmdGetAvailableThinkingLevels = "get_available_thinking_levels"
	CmdSetSteeringMode            = "set_steering_mode"
	CmdSetFollowUpMode            = "set_follow_up_mode"
	CmdCompact                    = "compact"
	CmdSetAutoCompaction          = "set_auto_compaction"
	CmdSetAutoRetry               = "set_auto_retry"
	CmdAbortRetry                 = "abort_retry"
	CmdBash                       = "bash"
	CmdAbortBash                  = "abort_bash"
	CmdGetSessionStats            = "get_session_stats"
	CmdExportHTML                 = "export_html"
	CmdSwitchSession              = "switch_session"
	CmdFork                       = "fork"
	CmdClone                      = "clone"
	CmdGetForkMessages            = "get_fork_messages"
	CmdGetEntries                 = "get_entries"
	CmdGetTree                    = "get_tree"
	CmdGetLastAssistantText       = "get_last_assistant_text"
	CmdSetSessionName             = "set_session_name"
	CmdGetCommands                = "get_commands"
)

// Pi RPC 事件与流式记录类型常量。
const (
	RecordTypeResponse           = "response"
	RecordTypeExtensionUIRequest = "extension_ui_request"

	EventAgentStart          = "agent_start"
	EventAgentEnd            = "agent_end"
	EventAgentSettled        = "agent_settled"
	EventTurnStart           = "turn_start"
	EventTurnEnd             = "turn_end"
	EventMessageStart        = "message_start"
	EventMessageUpdate       = "message_update"
	EventMessageEnd          = "message_end"
	EventToolExecutionStart  = "tool_execution_start"
	EventToolExecutionUpdate = "tool_execution_update"
	EventToolExecutionEnd    = "tool_execution_end"
	EventQueueUpdate         = "queue_update"
	EventEntryAppended       = "entry_appended"
	EventSessionInfoChanged  = "session_info_changed"
	EventThinkingChanged     = "thinking_level_changed"
	EventCompactionStart     = "compaction_start"
	EventCompactionEnd       = "compaction_end"
	EventAutoRetryStart      = "auto_retry_start"
	EventAutoRetryEnd        = "auto_retry_end"
	EventBashUpdate          = "bash_execution_update"
	EventExtensionError      = "extension_error"
)

// Extension UI 子协议方法常量。
const (
	UIMethodSelect        = "select"
	UIMethodConfirm       = "confirm"
	UIMethodInput         = "input"
	UIMethodEditor        = "editor"
	UIMethodNotify        = "notify"
	UIMethodSetStatus     = "setStatus"
	UIMethodSetWidget     = "setWidget"
	UIMethodSetTitle      = "setTitle"
	UIMethodSetEditorText = "set_editor_text"
)

// ProcessStdio 复用 enginekit.StdioBridge 抽象受控子进程管道能力。
type ProcessStdio = enginekit.StdioBridge

// AnyEventProcessStdio 表示支持订阅全量 process.stdio_event 的扩展接口。
type AnyEventProcessStdio interface {
	OnAnyEvent(fn func(pluginapi.ProcessStdioEvent)) func()
}

// Logger 定义插件结构化日志最小接口。
type Logger interface {
	Debug(msg string, kv ...any)
	Info(msg string, kv ...any)
	Warn(msg string, kv ...any)
	Error(msg string, kv ...any)
}

type stderrLogger struct {
	prefix string
}

// NewStderrLogger 返回向 stderr 输出日志的轻量实现（stdout 严格保留给插件线协议）。
func NewStderrLogger(prefix string) Logger {
	return stderrLogger{prefix: strings.TrimSpace(prefix)}
}

func (l stderrLogger) log(level, msg string, kv ...any) {
	var b strings.Builder
	if l.prefix != "" {
		b.WriteByte('[')
		b.WriteString(l.prefix)
		b.WriteString("] ")
	}
	b.WriteString(level)
	b.WriteByte(' ')
	b.WriteString(msg)
	for i := 0; i+1 < len(kv); i += 2 {
		fmt.Fprintf(&b, " %v=%v", kv[i], kv[i+1])
	}
	b.WriteByte('\n')
	_, _ = fmt.Fprint(os.Stderr, b.String())
}

func (l stderrLogger) Debug(msg string, kv ...any) { l.log("DEBUG", msg, kv...) }
func (l stderrLogger) Info(msg string, kv ...any)  { l.log("INFO", msg, kv...) }
func (l stderrLogger) Warn(msg string, kv ...any)  { l.log("WARN", msg, kv...) }
func (l stderrLogger) Error(msg string, kv ...any) { l.log("ERROR", msg, kv...) }

// PluginSettings 表示持久化在宿主 settings 中的 Pi 插件配置项。
type PluginSettings struct {
	OverridePath       string   `json:"overridePath,omitempty"`
	DefaultThinking    string   `json:"defaultThinking,omitempty"`
	SandboxMode        string   `json:"sandboxMode,omitempty"`
	ProjectTrust       string   `json:"projectTrust,omitempty"`
	EnableBridge       bool     `json:"enableBridge"`
	LoadUserExtensions bool     `json:"loadUserExtensions"`
	ExtraArgs          []string `json:"extraArgs,omitempty"`
}

// DefaultPluginSettings 返回推荐的默认插件设置（工作区写沙箱 + 禁用未授权项目脚本 + 启用 Plume 桥接扩展 + 加载用户全局扩展）。
func DefaultPluginSettings() PluginSettings {
	return PluginSettings{
		DefaultThinking:    "auto",
		SandboxMode:        "workspace-write",
		ProjectTrust:       "no-approve",
		EnableBridge:       true,
		LoadUserExtensions: true,
	}
}

// PiImageContent 描述通过 prompt / steer 传入 Pi 的 Base64 图片块。
type PiImageContent struct {
	Type     string `json:"type"`
	Data     string `json:"data"`
	MimeType string `json:"mimeType"`
}

// PiModel 描述 get_available_models / set_model / get_state 返回的 Pi 模型定义。
type PiModel struct {
	ID               string             `json:"id"`
	Name             string             `json:"name"`
	API              string             `json:"api,omitempty"`
	Provider         string             `json:"provider"`
	BaseURL          string             `json:"baseUrl,omitempty"`
	Reasoning        bool               `json:"reasoning"`
	ThinkingLevelMap map[string]*string `json:"thinkingLevelMap,omitempty"`
	Input            []string           `json:"input,omitempty"`
	ContextWindow    int                `json:"contextWindow,omitempty"`
	MaxTokens        int                `json:"maxTokens,omitempty"`
}

// PiUsage 描述 Pi 消息或会话统计中的 Token 消耗。
type PiUsage struct {
	Input       int `json:"input"`
	Output      int `json:"output"`
	CacheRead   int `json:"cacheRead"`
	CacheWrite  int `json:"cacheWrite"`
	TotalTokens int `json:"totalTokens"`
}

// PiSessionState 描述 get_state 返回的 Pi 会话运行状态。
type PiSessionState struct {
	Model                 *PiModel `json:"model,omitempty"`
	ThinkingLevel         string   `json:"thinkingLevel"`
	IsStreaming           bool     `json:"isStreaming"`
	IsCompacting          bool     `json:"isCompacting"`
	SteeringMode          string   `json:"steeringMode,omitempty"`
	FollowUpMode          string   `json:"followUpMode,omitempty"`
	SessionFile           string   `json:"sessionFile,omitempty"`
	SessionID             string   `json:"sessionId"`
	SessionName           string   `json:"sessionName,omitempty"`
	AutoCompactionEnabled bool     `json:"autoCompactionEnabled"`
	MessageCount          int      `json:"messageCount"`
	PendingMessageCount   int      `json:"pendingMessageCount"`
}

// PiContextUsage 描述 get_session_stats 返回的当前上下文窗口估算。
type PiContextUsage struct {
	Tokens        *int     `json:"tokens"`
	ContextWindow int      `json:"contextWindow"`
	Percent       *float64 `json:"percent"`
}

// PiSessionStats 描述 get_session_stats 返回的会话用量与上下文统计。
type PiSessionStats struct {
	SessionFile       string          `json:"sessionFile,omitempty"`
	SessionID         string          `json:"sessionId,omitempty"`
	UserMessages      int             `json:"userMessages"`
	AssistantMessages int             `json:"assistantMessages"`
	ToolCalls         int             `json:"toolCalls"`
	ToolResults       int             `json:"toolResults"`
	TotalMessages     int             `json:"totalMessages"`
	Tokens            PiUsage         `json:"tokens"`
	Cost              float64         `json:"cost"`
	ContextUsage      *PiContextUsage `json:"contextUsage,omitempty"`
}

// PiCompactionResult 描述 compact 命令或 compaction_end 事件返回的压缩摘要结果。
type PiCompactionResult struct {
	Summary              string   `json:"summary"`
	FirstKeptEntryID     string   `json:"firstKeptEntryId,omitempty"`
	TokensBefore         int      `json:"tokensBefore,omitempty"`
	EstimatedTokensAfter int      `json:"estimatedTokensAfter,omitempty"`
	Usage                *PiUsage `json:"usage,omitempty"`
}

// PiForkMessage 描述 get_fork_messages 返回的可分叉用户消息节点。
type PiForkMessage struct {
	EntryID string `json:"entryId"`
	Text    string `json:"text"`
}

// PiSessionEntry 描述 get_entries 返回的单条会话树记录摘要。
type PiSessionEntry struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	ParentID  string          `json:"parentId,omitempty"`
	Timestamp string          `json:"timestamp,omitempty"`
	Message   json.RawMessage `json:"message,omitempty"`
}

// PiSlashCommand 描述 get_commands 返回的单条可发现命令。
type PiSlashCommand struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Source      string `json:"source,omitempty"`
}

// PromptResponseData 描述 prompt 命令成功响应中的 data 载荷。
type PromptResponseData struct {
	Disposition string `json:"disposition"`
}

// RPCResponse 表示 Pi stdout 上的一条命令响应记录。
type RPCResponse struct {
	ID      string          `json:"id,omitempty"`
	Type    string          `json:"type"`
	Command string          `json:"command"`
	Success bool            `json:"success"`
	Data    json.RawMessage `json:"data,omitempty"`
	Error   string          `json:"error,omitempty"`
}

// ExtensionUIRequest 表示 Pi stdout 上发出的扩展交互请求或单向状态通知。
type ExtensionUIRequest struct {
	Type            string   `json:"type"`
	ID              string   `json:"id"`
	Method          string   `json:"method"`
	Title           string   `json:"title,omitempty"`
	Message         string   `json:"message,omitempty"`
	Options         []string `json:"options,omitempty"`
	Placeholder     string   `json:"placeholder,omitempty"`
	Prefill         string   `json:"prefill,omitempty"`
	Timeout         int      `json:"timeout,omitempty"`
	NotifyType      string   `json:"notifyType,omitempty"`
	StatusKey       string   `json:"statusKey,omitempty"`
	StatusText      string   `json:"statusText,omitempty"`
	WidgetKey       string   `json:"widgetKey,omitempty"`
	WidgetLines     []string `json:"widgetLines,omitempty"`
	WidgetPlacement string   `json:"widgetPlacement,omitempty"`
	Text            string   `json:"text,omitempty"`
}

// IsDialog 报告该 Extension UI 请求是否需要客户端回传 extension_ui_response。
func (r ExtensionUIRequest) IsDialog() bool {
	switch r.Method {
	case UIMethodSelect, UIMethodConfirm, UIMethodInput, UIMethodEditor:
		return true
	default:
		return false
	}
}

// ExtensionUIResponse 表示客户端回写给 Pi stdin 的对话框响应。
type ExtensionUIResponse struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	Value     string `json:"value,omitempty"`
	Confirmed *bool  `json:"confirmed,omitempty"`
	Cancelled bool   `json:"cancelled,omitempty"`
}

// NewConfirmUIResponse 构造 confirm 对话框的是/否应答。
func NewConfirmUIResponse(id string, confirmed bool) ExtensionUIResponse {
	v := confirmed
	return ExtensionUIResponse{
		Type:      "extension_ui_response",
		ID:        id,
		Confirmed: &v,
	}
}

// NewValueUIResponse 构造 select / input / editor 对话框的文本值应答。
func NewValueUIResponse(id, value string) ExtensionUIResponse {
	return ExtensionUIResponse{
		Type:  "extension_ui_response",
		ID:    id,
		Value: value,
	}
}

// NewCancelUIResponse 构造取消任意对话框的应答。
func NewCancelUIResponse(id string) ExtensionUIResponse {
	return ExtensionUIResponse{
		Type:      "extension_ui_response",
		ID:        id,
		Cancelled: true,
	}
}

// RPCError 表示 Pi 返回的命令级失败错误。
type RPCError struct {
	Command string
	Message string
}

func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	if e.Command != "" {
		return fmt.Sprintf("pi rpc %s failed: %s", e.Command, e.Message)
	}
	return e.Message
}

// RawEvent 表示 Pi stdout 上的一条会话事件记录（携带已提取的 Type 与原始 JSON 载荷）。
type RawEvent struct {
	Type string
	Raw  json.RawMessage
}
