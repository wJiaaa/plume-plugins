// dialect.go 实现 Antigravity (agy) ACP 方言基础契约：
// 启动规格消毒、SemVer 版本比较、v1/v2 协议探测与 systemPrompt.append 元数据生成。
package antigravity

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/acp"
)

const (
	BinaryName                = "agy"
	EngineID                  = "antigravity"
	DisplayName               = "Antigravity"
	MinVersion                = "1.5.5"
	UsageSubcommandMinVersion = "1.5.22"
	PromptBudgetBytes         = 176 * 1024
	DiffMaxBytes              = 256 * 1024
	DiffMaxJSONBytes          = 240 * 1024
	AgyAppDataAllowWriteDir   = "~/.gemini/antigravity-cli"
	HostTempDirPlaceholder    = "${PLUME_TEMP_DIR}"
)

var (
	StripEnvPatterns = []string{
		"GEMINI_API_KEY", "GOOGLE_*", "GCLOUD_PROJECT", "CLOUDSDK_CORE_PROJECT",
		"AGY_ACP_*", "AGY_ADC_AUTH", "AGY_ACCOUNT", "AGY_LLM_GATEWAY_*",
		"CHROME_CRASHPAD_PIPE_NAME", "ELECTRON_RUN_AS_NODE",
	}
	FixedLaunchArgs  = []string{"acp", "--process-per-session", "--disable-telemetry"}
	WithheldCommands = []string{"logout"}

	semverExtractRe          = regexp.MustCompile(`(?:^|[^0-9A-Za-z._-])v?(\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?)`)
	semverExactRe            = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$`)
	dangerousApprovalArgVals = map[string]bool{"yolo": true, "auto_edit": true}
)

// Dialect 实现 acp.DialectBridge，供协议层与连接池调用。
type Dialect struct{}

// DefaultDialect 是全局无状态的 Antigravity 方言实例。
var DefaultDialect = Dialect{}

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
	TempDirSeedFiles []acp.TempDirSeedFile
	GeminiDir        string
}

// SanitizeLaunchArgs 剥离绕过审批的高危参数及含 NUL 的非法项。
func SanitizeLaunchArgs(extraArgs []string) []string {
	if len(extraArgs) == 0 {
		return nil
	}
	out := make([]string, 0, len(extraArgs))
	for i := 0; i < len(extraArgs); i++ {
		arg := strings.TrimSpace(extraArgs[i])
		if arg == "" || strings.ContainsRune(arg, '\x00') {
			continue
		}
		lower := strings.ToLower(arg)
		if lower == "--dangerously-skip-permissions" || strings.HasPrefix(lower, "--dangerously-skip-permissions=") ||
			lower == "--yolo" || strings.HasPrefix(lower, "--yolo=") {
			continue
		}
		if strings.HasPrefix(lower, "--approval-mode=") {
			if dangerousApprovalArgVals[strings.TrimSpace(strings.TrimPrefix(lower, "--approval-mode="))] {
				continue
			}
		}
		if lower == "--approval-mode" && i+1 < len(extraArgs) {
			if dangerousApprovalArgVals[strings.ToLower(strings.TrimSpace(extraArgs[i+1]))] {
				i++
				continue
			}
		}
		out = append(out, arg)
	}
	return out
}

// BuildLaunchSpec 构造受控 agy acp 子进程启动规格（强制 AGY_CLI_DISABLE_AUTO_UPDATE="true"）。
func BuildLaunchSpec(opts LaunchOptions) acp.LaunchSpec {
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
	spec := acp.LaunchSpec{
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
			spec.TempDirSeedFiles = append([]acp.TempDirSeedFile(nil), opts.TempDirSeedFiles...)
		}
	}
	return spec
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

// SupportsUsageSubcommand 判断当前 agy 版本是否支持专用无头子命令 `agy usage --json`（>= 1.5.22）。
func SupportsUsageSubcommand(version string) bool {
	ver := strings.TrimSpace(version)
	if ver == "" {
		return false
	}
	cmp, err := CompareSemver(ver, UsageSubcommandMinVersion)
	return err == nil && cmp >= 0
}

// DetectProtocolVersion 按 initialize 响应结构形状判定协议版本（v1 / v2），不盲信数字。
func (Dialect) DetectProtocolVersion(initResult acp.InitializeResult) int {
	numVer := 1
	switch v := initResult.ProtocolVersion.(type) {
	case float64:
		numVer = int(v)
	case int:
		numVer = v
	case string:
		if parsed, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			numVer = parsed
		}
	}
	if numVer < 2 {
		return 1
	}
	if len(initResult.Info) > 0 {
		return 2
	}
	caps := initResult.AgentCapabilities
	sessionCaps, _ := caps["sessionCapabilities"].(map[string]any)
	_, hasV2Resume := sessionCaps["resume"].(map[string]any)
	hasV2ConfigOpts := len(initResult.ConfigOptions) > 0 || isMap(caps["configOptions"]) || caps["configOptions"] == true
	hasV2Extra := isMap(sessionCaps["fork"]) || isMap(sessionCaps["list"]) || isMap(sessionCaps["close"])
	metaAcp, _ := initResult.Meta["acp"].(map[string]any)
	hasExplicitV2 := toInt(metaAcp["schemaVersion"]) == 2
	if hasV2Resume && (hasV2ConfigOpts || hasV2Extra || hasExplicitV2) {
		return 2
	}
	return 1
}

// SupportsSystemPromptAppend 检测 agy 是否宣告 systemPrompt.append 支持（兼容 agentCapabilities._meta.antigravity.systemPrompt.append 真实路径）。
func SupportsSystemPromptAppend(initResult *acp.InitializeResult) bool {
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

// SupportsACPv2SystemPrompt 检测远端 ACP v2 是否宣告标准 sessionCapabilities.systemPrompt。
func SupportsACPv2SystemPrompt(initResult *acp.InitializeResult) bool {
	if initResult == nil {
		return false
	}
	sessionCaps, ok := initResult.AgentCapabilities["sessionCapabilities"].(map[string]any)
	if !ok {
		return false
	}
	sp, exists := sessionCaps["systemPrompt"]
	if !exists || sp == false {
		return false
	}
	return sp == true || isMap(sp)
}

// BuildSessionMeta 仅在探测确认支持 systemPrompt.append 且文本非空时生成 session/new _meta。
func BuildSessionMeta(initResult *acp.InitializeResult, systemPromptAppend string) map[string]any {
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

func isMap(v any) bool {
	_, ok := v.(map[string]any)
	return ok
}

func toInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	default:
		return 0
	}
}
