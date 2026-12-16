// Package antigravity 实现 Antigravity (agy) 专属的 ACP 方言、隔离探针配置、版本门禁与 #3501 安全验证白名单。
package antigravity

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/acpruntime"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

const (
	BinaryName  = "agy"
	EngineID    = "antigravity"
	DisplayName = "Antigravity"
	MinVersion  = "1.5.22"
)

var (
	StripEnvPatterns = []string{
		"GEMINI_API_KEY", "GOOGLE_*", "GCLOUD_PROJECT", "CLOUDSDK_CORE_PROJECT",
		"AGY_ACP_*", "AGY_ADC_AUTH", "AGY_ACCOUNT", "AGY_LLM_GATEWAY_*",
		"CHROME_CRASHPAD_PIPE_NAME", "ELECTRON_RUN_AS_NODE",
	}
	FixedLaunchArgs       = []string{"acp", "--process-per-session", "--disable-telemetry"}
	WithheldCommands      = []string{"logout"}
	relayedSubagentToolRe = regexp.MustCompile(`(?i)^[0-9a-f]{8,}(?:-[0-9a-f]{4,})*:.+$`)
)

// Dialect 嵌入 acpkit.BaseDialect，提供 Antigravity 专属薄协议方言扩展。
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

// BinarySearchHints 返回跨平台 agy 可执行文件受控搜索提示。
func BinarySearchHints() []enginekit.BinarySearchHint {
	return []enginekit.BinarySearchHint{
		{Root: enginekit.SearchHintRootPath},
		{Root: enginekit.SearchHintRootHome, Subpath: ".antigravity/antigravity/bin"},
		{Root: enginekit.SearchHintRootHome, Subpath: ".local/bin"},
		{Root: enginekit.SearchHintRootApplications, Subpath: "Antigravity.app/Contents/Resources/app/bin", OS: "darwin"},
		{Root: enginekit.SearchHintRootHome, Subpath: "Applications/Antigravity.app/Contents/Resources/app/bin", OS: "darwin"},
		{Root: enginekit.SearchHintRootUsrLocal, Subpath: "bin", OS: "darwin"},
		{Root: enginekit.SearchHintRootOpt, Subpath: "homebrew/bin", OS: "darwin"},
		{Root: enginekit.SearchHintRootUsrLocal, Subpath: "bin", OS: "linux"},
		{Root: enginekit.SearchHintRootOpt, Subpath: "antigravity/bin", OS: "linux"},
		{Root: enginekit.SearchHintRootLocalAppData, Subpath: "Programs/Antigravity/resources/app/bin", OS: "windows"},
		{Root: enginekit.SearchHintRootProgramFiles, Subpath: "Antigravity/resources/app/bin", OS: "windows"},
	}
}

// ProbeTempDirSeedFiles 返回隔离探针/oneshot 临时 --gemini-dir 所需的 4 个只读配置/凭证种子文件。
func ProbeTempDirSeedFiles() []enginekit.TempDirSeedFile {
	return []enginekit.TempDirSeedFile{
		{Source: "~/.gemini/antigravity-cli/settings.json", Target: "antigravity-cli/settings.json"},
		{Source: "~/.gemini/antigravity-cli/antigravity-oauth-token", Target: "antigravity-cli/antigravity-oauth-token"},
		{Source: "~/.gemini/antigravity-cli/cache/antigravity-keyring-unavailable", Target: "antigravity-cli/cache/antigravity-keyring-unavailable"},
		{Source: "~/.gemini/config/config.json", Target: "config/config.json"},
	}
}

// BuildProcessSpec 构造直跑 agy acp 子进程启动规格（强制 AGY_CLI_DISABLE_AUTO_UPDATE="true"）。
func BuildProcessSpec(opts LaunchOptions) enginekit.ProcessSpec {
	args := append([]string(nil), FixedLaunchArgs...)
	fixedSet := map[string]bool{"acp": true, "--process-per-session": true, "--disable-telemetry": true}
	for _, a := range enginekit.StripDangerousCLIArgs(opts.ExtraArgs) {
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

// BuildIsolatedProbeProcessSpec 构造直跑隔离探测/起名/oneshot 进程启动规格。
func BuildIsolatedProbeProcessSpec(overridePath string) enginekit.ProcessSpec {
	return BuildProcessSpec(LaunchOptions{
		OverridePath:     overridePath,
		IsolatedTempDir:  true,
		TempDirSeedFiles: ProbeTempDirSeedFiles(),
		GeminiDir:        enginekit.TempDirArgPlaceholder,
	})
}

func (Dialect) PlanModeID() string               { return "plan" }
func (Dialect) DefaultModeID() string            { return "default" }
func (Dialect) AcceptsUnadvertisedHTTPMCP() bool { return true }
func (Dialect) CompactMethod() string            { return "" }
func (Dialect) CompactSlashCommand() string      { return "/compact" }

func (Dialect) IsInteractionPermission(req acpkit.PermissionRequest) bool {
	if req.ToolCall == nil {
		return false
	}
	id := strings.ToLower(strings.TrimSpace(req.ToolCall.ToolCallID))
	return strings.HasPrefix(id, "interaction_") || strings.HasPrefix(id, "interaction-")
}

func (Dialect) BuildSessionMeta(initResult *acpkit.InitializeResult, systemPromptAppend string) map[string]any {
	return BuildSessionMeta(initResult, systemPromptAppend)
}

func (Dialect) FilterSlashCommands(cmds []acpkit.SlashCommand) []acpkit.SlashCommand {
	return acpruntime.FilterSlashCommandsWithheld(cmds, WithheldCommands...)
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

// SupportsSystemPromptAppend 检测 agy 是否宣告 systemPrompt.append 支持。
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
