// Package hooks 实现 com.plumeai.hooks 市场插件的 9 大生命周期事件引擎、单快照指纹信任、跨平台子进程树回收与内存运行记录。
// types.go 定义钩子配置模型、执行模式、权限决策、快照信任结构与运行记录类型。
package hooks

import "time"

const (
	// PluginID 是本插件在 Plume 插件市场中的唯一标识符。
	PluginID = "com.plumeai.hooks"
	// DefaultVersion 必须与 manifest.json 中的 version 保持一致。
	DefaultVersion = "0.1.2"
)

// Scope 标识钩子定义来源（用户级全局生效，项目级按当前工作树内容指纹逐条审核信任）。
type Scope string

const (
	ScopeUser    Scope = "user"
	ScopeProject Scope = "project"
)

// ExecMode 标识钩子子进程启动方式：Shell 命令模式或直接进程模式。
type ExecMode string

const (
	ModeShell   ExecMode = "shell"
	ModeProcess ExecMode = "process"
)

// PermissionDecision 表示 PreToolUse / PermissionRequest 钩子返回的权限裁决。
type PermissionDecision string

const (
	DecisionNone  PermissionDecision = ""
	DecisionAllow PermissionDecision = "allow"
	DecisionAsk   PermissionDecision = "ask"
	DecisionDeny  PermissionDecision = "deny"
)

// TrustStatus 表示单条项目钩子在特定工作目录/工作树下的信任状态。
type TrustStatus string

const (
	TrustPending  TrustStatus = "pending"
	TrustApproved TrustStatus = "approved"
	TrustRejected TrustStatus = "rejected"
)

// RunStatus 标识单条钩子单次执行的终态结果。
type RunStatus string

const (
	RunStatusOK        RunStatus = "ok"
	RunStatusBlocked   RunStatus = "blocked"
	RunStatusUntrusted RunStatus = "untrusted"
	RunStatusFailed    RunStatus = "failed"
	RunStatusTimeout   RunStatus = "timeout"
	RunStatusAsync     RunStatus = "async"
)

// Event 标识 Claude Code 兼容的 9 大生命周期钩子事件。
type Event string

const (
	EventSessionStart       Event = "SessionStart"
	EventUserPromptSubmit   Event = "UserPromptSubmit"
	EventPreToolUse         Event = "PreToolUse"
	EventPermissionRequest  Event = "PermissionRequest"
	EventPostToolUse        Event = "PostToolUse"
	EventPostToolUseFailure Event = "PostToolUseFailure"
	EventStop               Event = "Stop"
	EventStopFailure        Event = "StopFailure"
	EventSessionEnd         Event = "SessionEnd"
)

// AllEvents 按生命周期顺序列出全部 9 个受支持事件。
var AllEvents = []Event{
	EventSessionStart,
	EventUserPromptSubmit,
	EventPreToolUse,
	EventPermissionRequest,
	EventPostToolUse,
	EventPostToolUseFailure,
	EventStop,
	EventStopFailure,
	EventSessionEnd,
}

// 生命周期原因匹配词常量。
const (
	SessionStartStartup = "startup"
	SessionStartResume  = "resume"

	StopFailureError       = "error"
	StopFailureAborted     = "aborted"
	StopFailureMaxTurns    = "max_turns"
	StopFailureStalled     = "stalled"
	StopFailureInterrupted = "interrupted"

	SessionEndDeleted  = "deleted"
	SessionEndArchived = "archived"
	SessionEndMoved    = "moved"
	SessionEndQuit     = "quit"
)

// 执行预算与容量上限常量。
const (
	DefaultTimeoutSeconds   = 60
	MaxSyncTimeoutSeconds   = 60
	MaxConfigTimeoutSeconds = 3600
	DefaultTimeout          = DefaultTimeoutSeconds * time.Second
	WireTimeoutSafetyMargin = 3 * time.Second
	SessionEndQuitTimeout   = 2 * time.Second
	MaxStopContinuations    = 3
	MaxRunRecordsPerSession = 500
	MaxGlobalRunRecords     = 2000
	MaxHookOutputBytes      = 1024 * 1024
	MaxPerSessionConcurrent = 4
	PluginConcurrency       = 8
)

// HookDefinition 描述单条可执行钩子定义（兼容 Claude Code 与 Plume 扩展字段）。
type HookDefinition struct {
	ID             string            `json:"id,omitempty"`
	Name           string            `json:"name,omitempty"`
	Description    string            `json:"description,omitempty"`
	Type           string            `json:"type,omitempty"`
	Mode           ExecMode          `json:"mode,omitempty"`
	Command        string            `json:"command"`
	Args           []string          `json:"args,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	TimeoutSeconds int               `json:"timeoutSeconds,omitempty"`
	Timeout        int               `json:"timeout,omitempty"`
	Async          bool              `json:"async,omitempty"`
	Background     bool              `json:"background,omitempty"`
	StatusMessage  string            `json:"statusMessage,omitempty"`
	Enabled        *bool             `json:"enabled,omitempty"`
}

// IsEnabled 报告该条钩子是否处于启用状态（缺省 true）。
func (h HookDefinition) IsEnabled() bool {
	if h.Enabled == nil {
		return true
	}
	return *h.Enabled
}

// EffectiveMode 返回规范化后的执行模式（带 Args 且未显式指定 shell 归入 process，否则默认 shell）。
func (h HookDefinition) EffectiveMode() ExecMode {
	if h.Mode == ModeProcess {
		return ModeProcess
	}
	if h.Mode == ModeShell {
		return ModeShell
	}
	if len(h.Args) > 0 {
		return ModeProcess
	}
	return ModeShell
}

// EffectiveTimeoutSeconds 返回规范化后的配置超时秒数（允许异步钩子配置超过 60s，同步执行期由上下文预算受控）。
func (h HookDefinition) EffectiveTimeoutSeconds() int {
	secs := h.TimeoutSeconds
	if secs <= 0 {
		secs = h.Timeout
	}
	if secs <= 0 {
		return DefaultTimeoutSeconds
	}
	if secs > MaxConfigTimeoutSeconds {
		return MaxConfigTimeoutSeconds
	}
	return secs
}

// EffectiveTimeout 返回钳制后的超时时长。
func (h HookDefinition) EffectiveTimeout() time.Duration {
	return time.Duration(h.EffectiveTimeoutSeconds()) * time.Second
}

// IsAsync 报告该条钩子是否以异步后台模式运行。
func (h HookDefinition) IsAsync() bool {
	return h.Async || h.Background
}

// MatcherGroup 对应某个事件下共享同一 Matcher 的一组钩子定义。
type MatcherGroup struct {
	Matcher string           `json:"matcher,omitempty"`
	Hooks   []HookDefinition `json:"hooks"`
}

// HookSet 按事件名称组织全部钩子分组。
type HookSet struct {
	Events map[Event][]MatcherGroup `json:"events"`
}

// ResolvedHook 是附带来源作用域、事件、匹配器、索引位置、内容指纹与信任状态的扁平钩子视图。
type ResolvedHook struct {
	Scope       Scope          `json:"scope"`
	Event       Event          `json:"event"`
	GroupIndex  int            `json:"groupIndex"`
	HookIndex   int            `json:"hookIndex"`
	Matcher     string         `json:"matcher,omitempty"`
	Fingerprint string         `json:"fingerprint"`
	Trust       TrustStatus    `json:"trust"`
	Definition  HookDefinition `json:"definition"`
}

// WorkspaceInspection 汇总单个工作目录/工作树同一快照下的项目钩子审核分布。
type WorkspaceInspection struct {
	WorkspaceDir string         `json:"workspaceDir"`
	ConfigPath   string         `json:"configPath"`
	ModTimeUnix  int64          `json:"modTimeUnix,omitempty"`
	Size         int64          `json:"size,omitempty"`
	Trusted      []ResolvedHook `json:"trusted"`
	Pending      []ResolvedHook `json:"pending"`
	Rejected     []ResolvedHook `json:"rejected"`
	LoadError    string         `json:"loadError,omitempty"`
}

// DispatchInput 描述一次生命周期事件触发时传入钩子引擎的完整上下文。
type DispatchInput struct {
	Event          Event
	SessionID      string
	TurnID         string
	CallID         string
	WorkspaceDir   string
	PermissionMode string

	ToolName       string
	ToolInput      map[string]any
	ToolResponse   string
	ToolError      string
	InputTruncated bool

	Prompt string
	Source string
	Reason string

	ApprovalSubject string
	ApprovalReason  string
	Protected       bool
}

// DispatchResult 汇总单次事件全部匹配钩子的最终聚合裁决与上下文注入结果。
type DispatchResult struct {
	Event              Event
	MatchedCount       int
	Blocked            bool
	BlockReason        string
	SystemMessage      string
	AdditionalContexts []string
	PermissionDecision PermissionDecision
	PermissionReason   string
	UpdatedInput       map[string]any
	ShouldContinue     bool
	ContinuationCount  int
	StopLimitReached   bool
	Records            []RunRecord
}

// RunRecord 记录单条钩子的一次脱敏执行详情，保留在纯内存环形缓冲中。
type RunRecord struct {
	ID          string    `json:"id"`
	Timestamp   int64     `json:"timestamp"`
	SessionID   string    `json:"sessionId"`
	TurnID      string    `json:"turnId,omitempty"`
	CallID      string    `json:"callId,omitempty"`
	Event       Event     `json:"event"`
	Scope       Scope     `json:"scope"`
	HookName    string    `json:"hookName,omitempty"`
	Matcher     string    `json:"matcher,omitempty"`
	Fingerprint string    `json:"fingerprint,omitempty"`
	Command     string    `json:"command"`
	Status      RunStatus `json:"status"`
	ExitCode    int       `json:"exitCode"`
	DurationMs  int64     `json:"durationMs"`
	Summary     string    `json:"summary,omitempty"`
	Error       string    `json:"error,omitempty"`
	Async       bool      `json:"async,omitempty"`
}

// ProjectChoice 表示宿主登记的项目工作区选项。
type ProjectChoice struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	RootPath string `json:"rootPath"`
}

// IsValidEvent 判断 ev 是否为 9 大合法钩子事件之一。
func IsValidEvent(ev Event) bool {
	for _, candidate := range AllEvents {
		if candidate == ev {
			return true
		}
	}
	return false
}

// IsNotificationOnlyEvent 判断事件是否仅做通知、不消费 stdout 阻断或上下文输出。
func IsNotificationOnlyEvent(ev Event) bool {
	return ev == EventStopFailure || ev == EventSessionEnd
}

// IsToolEvent 判断事件是否按工具名执行 Matcher 匹配。
func IsToolEvent(ev Event) bool {
	switch ev {
	case EventPreToolUse, EventPermissionRequest, EventPostToolUse, EventPostToolUseFailure:
		return true
	default:
		return false
	}
}
