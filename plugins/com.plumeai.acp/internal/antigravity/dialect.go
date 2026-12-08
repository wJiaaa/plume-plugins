// dialect.go 实现 Antigravity (agy) ACP 薄方言扩展（嵌入 acpkit.BaseDialect）：
// 启动规格构造、SemVer 版本比较、systemPrompt.append 元数据、中继子代理与 AGY 安全警告/MCP 策略补充。
package antigravity

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	BinaryName              = "agy"
	EngineID                = "antigravity"
	DisplayName             = "Antigravity"
	MinVersion              = "1.5.22"
	PromptBudgetBytes       = 176 * 1024
	DiffMaxBytes            = acpkit.MaxTurnEventDiffBytes
	DiffMaxJSONBytes        = 240 * 1024
	AgyAppDataAllowWriteDir = "~/.gemini/antigravity-cli"
	HostTempDirPlaceholder  = "${PLUME_TEMP_DIR}"
)

var (
	StripEnvPatterns = []string{
		"GEMINI_API_KEY", "GOOGLE_*", "GCLOUD_PROJECT", "CLOUDSDK_CORE_PROJECT",
		"AGY_ACP_*", "AGY_ADC_AUTH", "AGY_ACCOUNT", "AGY_LLM_GATEWAY_*",
		"CHROME_CRASHPAD_PIPE_NAME", "ELECTRON_RUN_AS_NODE",
	}
	FixedLaunchArgs  = []string{"acp", "--process-per-session", "--disable-telemetry"}
	WithheldCommands = []string{"logout"}

	semverExtractRe = regexp.MustCompile(`(?:^|[^0-9A-Za-z._-])v?(\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?)`)
	semverExactRe   = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$`)
)

// Dialect 嵌入 acpkit.BaseDialect，提供 Antigravity 专属的薄协议方言扩展。
type Dialect struct {
	acpkit.BaseDialect
}

// DefaultDialect 是全局无状态的 Antigravity 方言实例。
var DefaultDialect = Dialect{
	BaseDialect: acpkit.BaseDialect{ProviderName: EngineID},
}

// LaunchOptions 配置 agy 受控子进程启动选项。
type LaunchOptions struct {
	OverridePath     string
	CWDMode          string
	SandboxMode      string
	AllowWriteDirs   []string
	ExtraArgs        []string
	Env              map[string]string
	TempDir          bool
	TempDirEnvKey    string
	TempDirSeedFiles []pluginsdk.ProcessTempDirSeedFile
	GeminiDir        string
}

// SanitizeLaunchArgs 委托 enginekit.StripDangerousCLIArgs 剥离绕过审批/沙箱的高危参数及含 NUL 非法项。
func SanitizeLaunchArgs(extraArgs []string) []string {
	if len(extraArgs) == 0 {
		return nil
	}
	return enginekit.StripDangerousCLIArgs(extraArgs)
}

// BuildLaunchSpec 构造受控 agy acp 子进程启动规格（强制 AGY_CLI_DISABLE_AUTO_UPDATE="true"）。
func BuildLaunchSpec(opts LaunchOptions) acpkit.LaunchSpec {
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

	cwdMode := opts.CWDMode
	if cwdMode == "" {
		cwdMode = "isolated-empty"
	}
	sandboxMode := opts.SandboxMode
	if sandboxMode == "" {
		sandboxMode = "workspace-write"
	}
	spec := acpkit.LaunchSpec{
		Binary:       BinaryName,
		OverridePath: strings.TrimSpace(opts.OverridePath),
		Args:         args,
		Env:          env,
		StripEnv:     append([]string(nil), StripEnvPatterns...),
		CWDMode:      cwdMode,
		SandboxMode:  sandboxMode,
	}
	if len(opts.AllowWriteDirs) > 0 {
		spec.AllowWriteDirs = append([]string(nil), opts.AllowWriteDirs...)
	}
	if opts.TempDir {
		spec.TempDir = true
		spec.TempDirEnvKey = strings.TrimSpace(opts.TempDirEnvKey)
		if len(opts.TempDirSeedFiles) > 0 {
			spec.TempDirSeedFiles = append([]pluginsdk.ProcessTempDirSeedFile(nil), opts.TempDirSeedFiles...)
		}
	}
	return spec
}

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
	if capsMeta, ok := initResult.AgentCapabilities["_meta"].(map[string]any); ok {
		if agy, ok := capsMeta["antigravity"].(map[string]any); ok && checkAgyMeta(agy) {
			return true
		}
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

// EvaluatePermission 在 acpkit.EvaluatePermission 基础上补齐 AGY 的 option._meta 安全警告与 Run mcp_<server>_* 识别。
func EvaluatePermission(req acpkit.PermissionRequest, evalCtx acpkit.PermissionEvalContext) acpkit.PermissionDecision {
	if evalCtx.Dialect == nil {
		evalCtx.Dialect = DefaultDialect
	}
	if HasSecurityWarning(req) {
		if evalCtx.ReadOnly {
			if base := acpkit.EvaluatePermission(req, evalCtx); base.Decision == "deny" {
				return base
			}
		}
		return acpkit.PermissionDecision{
			Decision: "ask",
			Reason:   "security_warning",
			Risk:     "high",
		}
	}
	dec := acpkit.EvaluatePermission(req, evalCtx)
	if dec.Decision != "ask" || dec.Reason != "Manual approval required" {
		return dec
	}
	if strings.EqualFold(strings.TrimSpace(evalCtx.PermissionMode), "auto") &&
		!hasAnyCommandInput(req.ToolCall) &&
		isTrustedAGYMCPCall(req.ToolCall, evalCtx.TrustedMCPServers) {
		for _, opt := range req.Options {
			if opt.OptionID != "" && strings.EqualFold(strings.TrimSpace(opt.Kind), "allow_once") {
				return acpkit.PermissionDecision{
					Decision: "auto_approve",
					OptionID: opt.OptionID,
					Reason:   "auto_approve_host_mcp",
				}
			}
		}
	}
	return dec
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

// ExtractSecurityWarningText 提取 req/toolCall/options 中携带的 AGY 安全警告说明供审批卡或提问卡展示。
func ExtractSecurityWarningText(req acpkit.PermissionRequest) string {
	var parts []string
	seen := map[string]bool{}
	collect := func(meta map[string]any) {
		for _, s := range extractWarningStrings(meta, 0) {
			if !seen[s] {
				seen[s] = true
				parts = append(parts, s)
			}
		}
	}
	collect(req.Meta)
	if req.ToolCall != nil {
		collect(req.ToolCall.Meta)
	}
	for _, opt := range req.Options {
		collect(opt.Meta)
	}
	return strings.Join(parts, "\n")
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

func extractWarningStrings(meta map[string]any, depth int) []string {
	if depth > 4 || len(meta) == 0 {
		return nil
	}
	var out []string
	for k, v := range meta {
		lk := strings.ToLower(k)
		if lk == "agy.security.warning" || strings.Contains(lk, "security.warning") {
			switch x := v.(type) {
			case string:
				if t := strings.TrimSpace(x); t != "" {
					out = append(out, t)
				}
			case map[string]any:
				title := strings.TrimSpace(firstString(x, "title"))
				msg := strings.TrimSpace(firstString(x, "message", "detail", "reason"))
				switch {
				case title != "" && msg != "":
					out = append(out, title+": "+msg)
				case msg != "":
					out = append(out, msg)
				case title != "":
					out = append(out, title)
				}
			}
			continue
		}
		if sub, ok := v.(map[string]any); ok {
			out = append(out, extractWarningStrings(sub, depth+1)...)
		}
	}
	return out
}

func hasAnyCommandInput(tc *acpkit.PermissionToolCall) bool {
	if tc == nil || len(tc.RawInput) == 0 {
		return false
	}
	for k, v := range tc.RawInput {
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "command", "cmd", "commandline", "command_line", "script", "shellcommand":
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return true
			}
		}
	}
	return false
}

func isTrustedAGYMCPCall(tc *acpkit.PermissionToolCall, trusted []string) bool {
	if tc == nil || len(trusted) == 0 {
		return false
	}
	title := strings.TrimSpace(tc.Title)
	if stripped, ok := stripRunToolPrefix(title); ok {
		title = stripped
	}
	lowerTitle := strings.ToLower(title)
	serverName := strings.ToLower(strings.TrimSpace(firstString(tc.RawInput, "ServerName", "serverName", "server_name")))
	for _, srv := range trusted {
		ts := strings.ToLower(strings.TrimSpace(srv))
		if ts == "" {
			continue
		}
		if strings.HasPrefix(lowerTitle, "mcp_"+ts+"_") || strings.HasPrefix(lowerTitle, "mcp__"+ts+"__") {
			return true
		}
		if serverName == ts && (strings.Contains(lowerTitle, "mcp") || strings.EqualFold(tc.Kind, "other")) {
			return true
		}
	}
	return false
}

// ParseVersionOutput 从 agy --version 输出中提取 SemVer 字符串。
func ParseVersionOutput(output string) string {
	if strings.TrimSpace(output) == "" {
		return ""
	}
	m := semverExtractRe.FindStringSubmatchIndex(output)
	if len(m) < 4 {
		return ""
	}
	end := m[3]
	if end < len(output) {
		next := output[end]
		if (next >= '0' && next <= '9') || (next >= 'A' && next <= 'Z') || (next >= 'a' && next <= 'z') || next == '.' {
			return ""
		}
	}
	return output[m[2]:m[3]]
}

type parsedSemver struct {
	major, minor, patch int
	pre                 []string
}

func parseSemverParts(v string) (parsedSemver, bool) {
	m := semverExactRe.FindStringSubmatch(strings.TrimSpace(v))
	if len(m) < 4 {
		return parsedSemver{}, false
	}
	maj, _ := strconv.Atoi(m[1])
	min, _ := strconv.Atoi(m[2])
	pat, _ := strconv.Atoi(m[3])
	var pre []string
	if len(m) > 4 && m[4] != "" {
		pre = strings.Split(m[4], ".")
	}
	return parsedSemver{major: maj, minor: min, patch: pat, pre: pre}, true
}

// CompareSemver 按 SemVer 2.0.0 语义比较版本号，返回 -1、0 或 1。
func CompareSemver(a, b string) (int, error) {
	pa, okA := parseSemverParts(a)
	pb, okB := parseSemverParts(b)
	if !okA || !okB {
		return 0, fmt.Errorf("invalid semver comparison: %q vs %q", a, b)
	}
	if pa.major != pb.major {
		return cmpInt(pa.major, pb.major), nil
	}
	if pa.minor != pb.minor {
		return cmpInt(pa.minor, pb.minor), nil
	}
	if pa.patch != pb.patch {
		return cmpInt(pa.patch, pb.patch), nil
	}
	if len(pa.pre) == 0 && len(pb.pre) == 0 {
		return 0, nil
	}
	if len(pa.pre) == 0 {
		return 1, nil
	}
	if len(pb.pre) == 0 {
		return -1, nil
	}
	for i := 0; i < len(pa.pre) || i < len(pb.pre); i++ {
		if i >= len(pa.pre) {
			return -1, nil
		}
		if i >= len(pb.pre) {
			return 1, nil
		}
		sa, sb := pa.pre[i], pb.pre[i]
		if sa == sb {
			continue
		}
		na, errA := strconv.Atoi(sa)
		nb, errB := strconv.Atoi(sb)
		if errA == nil && errB == nil {
			if na != nb {
				return cmpInt(na, nb), nil
			}
			continue
		}
		if (errA == nil) != (errB == nil) {
			if errA == nil {
				return -1, nil
			}
			return 1, nil
		}
		if sa < sb {
			return -1, nil
		}
		return 1, nil
	}
	return 0, nil
}

func cmpInt(a, b int) int {
	if a < b {
		return -1
	}
	return 1
}
