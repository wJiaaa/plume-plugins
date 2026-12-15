// dialect.go 实现 Antigravity (agy) ACP 薄方言扩展（嵌入 acpkit.BaseDialect）：
// 直跑进程规格构造、Plan/Default 模式提示、systemPrompt.append 元数据、中继子代理与 AGY 安全警告提取。
package antigravity

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

const (
	BinaryName             = "agy"
	EngineID               = "antigravity"
	DisplayName            = "Antigravity"
	MinVersion             = "1.5.22"
	PromptBudgetBytes      = 176 * 1024
	DiffMaxBytes           = acpkit.MaxTurnEventDiffBytes
	DiffMaxJSONBytes       = 240 * 1024
	HostTempDirPlaceholder = enginekit.TempDirArgPlaceholder
)

var (
	StripEnvPatterns = []string{
		"GEMINI_API_KEY", "GOOGLE_*", "GCLOUD_PROJECT", "CLOUDSDK_CORE_PROJECT",
		"AGY_ACP_*", "AGY_ADC_AUTH", "AGY_ACCOUNT", "AGY_LLM_GATEWAY_*",
		"CHROME_CRASHPAD_PIPE_NAME", "ELECTRON_RUN_AS_NODE",
	}
	FixedLaunchArgs  = []string{"acp", "--process-per-session", "--disable-telemetry"}
	WithheldCommands = []string{"logout"}
)

// Dialect 嵌入 acpkit.BaseDialect，提供 Antigravity 专属的薄协议方言扩展。
type Dialect struct {
	acpkit.BaseDialect
}

var (
	_ acpkit.Dialect           = Dialect{}
	_ acpkit.ModeHintDialect   = Dialect{}
	_ acpkit.MCPPolicyDialect  = Dialect{}
	_ acpkit.CompactionDialect = Dialect{}
)

// DefaultDialect 是全局无状态的 Antigravity 方言实例。
var DefaultDialect = Dialect{
	BaseDialect: acpkit.BaseDialect{ProviderName: EngineID},
}

// LaunchOptions 配置直跑 agy 子进程启动选项。
type LaunchOptions struct {
	OverridePath     string
	CWD              string
	ExtraArgs        []string
	Env              map[string]string
	IsolatedTempDir  bool
	TempDirEnvKey    string
	TempDirSeedFiles []enginekit.TempDirSeedFile
	GeminiDir        string
}

// SanitizeLaunchArgs 委托 enginekit.StripDangerousCLIArgs 剥离绕过审批/沙箱的高危参数及含 NUL 非法项。
func SanitizeLaunchArgs(extraArgs []string) []string {
	if len(extraArgs) == 0 {
		return nil
	}
	return enginekit.StripDangerousCLIArgs(extraArgs)
}

// BuildProcessSpec 构造直跑 agy acp 子进程启动规格（强制 AGY_CLI_DISABLE_AUTO_UPDATE="true"）。
func BuildProcessSpec(opts LaunchOptions) enginekit.ProcessSpec {
	args := append([]string(nil), FixedLaunchArgs...)
	fixedSet := map[string]bool{"acp": true, "--process-per-session": true, "--disable-telemetry": true}
	for _, a := range SanitizeLaunchArgs(opts.ExtraArgs) {
		if !fixedSet[a] {
			args = append(args, a)
		}
	}
	if dir := strings.TrimSpace(opts.GeminiDir); dir != "" {
		hasGeminiDir := false
		for _, a := range args {
			if a == "--gemini-dir" || strings.HasPrefix(a, "--gemini-dir=") {
				hasGeminiDir = true
				break
			}
		}
		if !hasGeminiDir {
			args = append(args, "--gemini-dir", dir)
		}
	}
	env := make(map[string]string, len(opts.Env)+1)
	for k, v := range opts.Env {
		env[k] = v
	}
	// 必须是字符串 "true" 而非 "1"，否则 agy 仍会尝试自动更新。
	env["AGY_CLI_DISABLE_AUTO_UPDATE"] = "true"

	spec := enginekit.ProcessSpec{
		Binary:       BinaryName,
		OverridePath: strings.TrimSpace(opts.OverridePath),
		SearchHints:  BinarySearchHints(),
		Args:         args,
		CWD:          strings.TrimSpace(opts.CWD),
		Env:          env,
		StripEnv:     append([]string(nil), StripEnvPatterns...),
	}
	if opts.IsolatedTempDir {
		spec.IsolatedTempDir = true
		spec.TempDirEnvKey = strings.TrimSpace(opts.TempDirEnvKey)
		if len(opts.TempDirSeedFiles) > 0 {
			spec.TempDirSeedFiles = append([]enginekit.TempDirSeedFile(nil), opts.TempDirSeedFiles...)
		}
	}
	return spec
}

// PlanModeID 返回 Antigravity 的只读 Plan 模式标识。
func (Dialect) PlanModeID() string { return "plan" }

// AcceptsUnadvertisedHTTPMCP 仅 Antigravity 允许在未显式宣告 http 能力时直连 HTTP MCP，避免退化 Stdio Bridge。
func (Dialect) AcceptsUnadvertisedHTTPMCP() bool { return true }

// CompactMethod 返回空串（Antigravity 使用斜杠命令 /compact）。
func (Dialect) CompactMethod() string { return "" }

// CompactSlashCommand 返回 Antigravity 原生上下文压缩命令。
func (Dialect) CompactSlashCommand() string { return "/compact" }

// DefaultModeID 返回 Antigravity 的默认非 Plan 模式标识。
func (Dialect) DefaultModeID() string { return "default" }

// IsInteractionPermission 判定 AGY 入站权限请求是否属于 interaction_* 问答卡。
func (Dialect) IsInteractionPermission(req acpkit.PermissionRequest) bool {
	if req.ToolCall == nil {
		return false
	}
	id := strings.ToLower(strings.TrimSpace(req.ToolCall.ToolCallID))
	return strings.HasPrefix(id, "interaction_") || strings.HasPrefix(id, "interaction-")
}

// BuildSessionMeta 仅在探测确认支持 agy systemPrompt.append 且文本非空时生成 session _meta。
func (Dialect) BuildSessionMeta(initResult *acpkit.InitializeResult, systemPromptAppend string) map[string]any {
	return BuildSessionMeta(initResult, systemPromptAppend)
}

// FilterSlashCommands 过滤 AGY 方言扣留的斜杠命令（如 /logout）。
func (Dialect) FilterSlashCommands(cmds []acpkit.SlashCommand) []acpkit.SlashCommand {
	return FilterSlashCommands(cmds)
}

// IsSubagentToolCall 仅识别符合 AGY `<child-hex-uuid>:<callId>` 形态的中继子代理工具调用。
func (Dialect) IsSubagentToolCall(toolCallID string) (string, bool) {
	trimmed := strings.TrimSpace(toolCallID)
	if trimmed == "" || !relayedSubagentToolRe.MatchString(trimmed) {
		return "", false
	}
	colon := strings.IndexByte(trimmed, ':')
	if colon <= 0 {
		return "", false
	}
	return strings.TrimSpace(trimmed[:colon]), true
}

// ParseChildUpdate 将 AGY `antigravity/session/child_update` 或标准 `session/child_update` 解析为 ChildActivity。
func (Dialect) ParseChildUpdate(method string, params json.RawMessage) (acpkit.ChildActivity, bool) {
	if (method != "antigravity/session/child_update" && method != "session/child_update") || len(params) == 0 {
		return acpkit.ChildActivity{}, false
	}
	var payload map[string]any
	if json.Unmarshal(params, &payload) != nil {
		return acpkit.ChildActivity{}, false
	}
	return acpkit.ParseChildActivityPayload(payload)
}

// BuildRelayedToolActivity 将被父时间线剥离的 AGY `<childId>:<callId>` 中继工具更新构造为 ChildActivity。
func BuildRelayedToolActivity(rawUpdate map[string]any) (acpkit.ChildActivity, bool) {
	if len(rawUpdate) == 0 {
		return acpkit.ChildActivity{}, false
	}
	rawID := strings.TrimSpace(firstString(rawUpdate, "toolCallId", "id"))
	childID, ok := DefaultDialect.IsSubagentToolCall(rawID)
	if !ok {
		return acpkit.ChildActivity{}, false
	}
	norm := NormalizeToolUpdate(rawUpdate)
	line := norm.Title
	if line == "" {
		line = norm.ToolName
	}
	if p := strings.TrimSpace(stringVal(norm.RawInput["path"])); p != "" && !strings.Contains(line, p) {
		line = strings.TrimSpace(line + " " + p)
	}
	if norm.Status != "" {
		line = fmt.Sprintf("[%s] %s", norm.Status, line)
	}
	return acpkit.ChildActivity{
		ChildID:     childID,
		Line:        line,
		ToolCallKey: rawID,
		IsToolCall:  true,
	}, true
}

// SupportsSystemPromptAppend 检测 agy 是否宣告 systemPrompt.append 支持（兼容 agentCapabilities._meta.antigravity.systemPrompt.append）。
func SupportsSystemPromptAppend(initResult *acpkit.InitializeResult) bool {
	if initResult == nil {
		return false
	}
	checkAgyMeta := func(agy map[string]any) bool {
		if agy == nil {
			return false
		}
		if agy["systemPromptAppend"] == true {
			return true
		}
		if sp, ok := agy["systemPrompt"].(map[string]any); ok && sp["append"] == true {
			return true
		}
		if caps, ok := agy["capabilities"].(map[string]any); ok {
			if sp, ok := caps["systemPrompt"].(map[string]any); ok && sp["append"] == true {
				return true
			}
		}
		return false
	}
	if agy, ok := initResult.Meta["antigravity"].(map[string]any); ok && checkAgyMeta(agy) {
		return true
	}
	if agy, ok := initResult.Capabilities.Meta["antigravity"].(map[string]any); ok && checkAgyMeta(agy) {
		return true
	}
	if agy, ok := initResult.Capabilities.Session.Meta["antigravity"].(map[string]any); ok && checkAgyMeta(agy) {
		return true
	}
	return false
}

// BuildSessionMeta 仅在探测确认支持 systemPrompt.append 且文本非空时生成 session _meta。
func BuildSessionMeta(initResult *acpkit.InitializeResult, systemPromptAppend string) map[string]any {
	if !SupportsSystemPromptAppend(initResult) || strings.TrimSpace(systemPromptAppend) == "" {
		return nil
	}
	return map[string]any{
		"antigravity": map[string]any{
			"systemPrompt": map[string]any{
				"append": systemPromptAppend,
			},
		},
	}
}

// HasSecurityWarning 检测 req._meta、toolCall._meta 或任一 option._meta 是否携带 agy.security.warning。
func HasSecurityWarning(req acpkit.PermissionRequest) bool {
	if hasWarningKey(req.Meta, 0) {
		return true
	}
	if req.ToolCall != nil && hasWarningKey(req.ToolCall.Meta, 0) {
		return true
	}
	for _, opt := range req.Options {
		if hasWarningKey(opt.Meta, 0) {
			return true
		}
	}
	return false
}

// ExtractSecurityWarningText 委托 acpkit.ExtractSecurityWarningText 提取 req/toolCall/options 中的安全警告文本。
func ExtractSecurityWarningText(req acpkit.PermissionRequest) string {
	return acpkit.ExtractSecurityWarningText(req)
}

func hasWarningKey(meta map[string]any, depth int) bool {
	if depth > 4 || len(meta) == 0 {
		return false
	}
	for k, v := range meta {
		lk := strings.ToLower(k)
		if lk == "agy.security.warning" || strings.Contains(lk, "security.warning") {
			if v != nil && v != false && v != "" {
				return true
			}
		}
		if sub, ok := v.(map[string]any); ok && hasWarningKey(sub, depth+1) {
			return true
		}
	}
	return false
}
