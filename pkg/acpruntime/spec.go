// Package acpruntime 为 Plume v2.13 可信直跑 ACP 单引擎插件提供共享底层运行时：
// 进程池复用、会话建联与防回放污染、模型目录指纹缓存、流式工具与子代理事件桥接、
// 原生单引擎设置页以及按引擎声明式扩展钩子（零具体 CLI 硬编码）。
package acpruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

// APIVersionRange 是所有 v2.13 可信直跑 ACP 插件统一的宿主协议版本范围。
var APIVersionRange = pluginapi.V2_13Range

const (
	// DefaultToolConcurrency 是 ACP 单引擎插件默认允许的并发工具调用上限。
	DefaultToolConcurrency = 8
)

// ResolveFunc 抽象可执行文件零子进程解析，便于单测离线注入。
type ResolveFunc func(context.Context, enginekit.ResolveBinarySpec) (enginekit.ResolveResult, error)

// SpawnFunc 抽象直跑子进程启动，便于单测离线注入假进程。
type SpawnFunc func(context.Context, enginekit.ProcessSpec) (enginekit.Process, error)

// Config 描述单个独立 ACP 插件的完整身份、界面文案、引擎预设与可选扩展钩子。
type Config struct {
	Identity        pluginapi.Identity
	ToolConcurrency int

	SettingsSlotID     string
	SettingsTitleZh    string
	SettingsTitleEn    string
	SettingsSubtitleZh string
	SettingsSubtitleEn string
	SettingsIcon       string
	SettingsPriority   int

	Engine  EngineSpec
	Hooks   EngineHooks
	Quota   QuotaExtension
	Options Options
}

// EngineSpec 声明单个 ACP 引擎的启动参数、搜索路径、能力开关与协议方言。
type EngineSpec struct {
	ID                             string
	DisplayName                    string
	Binary                         string
	Args                           []string
	SearchHints                    []enginekit.BinarySearchHint
	Env                            map[string]string
	StripEnv                       []string
	MinVersion                     string
	AuthGuide                      string
	AuthGuideZh                    string
	AuthGuideEn                    string
	LoginCommand                   string
	Dialect                        acpkit.Dialect
	LinksFileMentions              bool
	SupportsSteer                  bool
	SupportsPlanMode               bool
	SupportsFork                   bool
	SupportsAutoTitle              bool
	SupportsSSEStallRecovery       bool
	KeepsEverySession              bool
	DeleteProbeSession             bool
	ForceExplicitDefaultOnAsk      bool
	InsertParagraphBreakAfterUsage bool
	RequireNotificationOwner       bool
	// PromptBudgetBytes 为可选的引擎单条 Prompt 字节上限（0 表示按默认无硬上限；配置后用于为 Briefing 预留字节预算）。
	PromptBudgetBytes int

	// BuildProcessSpec 允许引擎覆盖常规会话进程规格（例如注入特定 CLI 标志与环境约束）。
	BuildProcessSpec func(overridePath, cwd string) enginekit.ProcessSpec
	// BuildProbeProcessSpec 允许引擎覆盖隔离模型探测/单轮推理进程规格（例如只读种子目录）。
	BuildProbeProcessSpec func(overridePath string) enginekit.ProcessSpec
}

// SessionInfoMetaResult 描述引擎方言从 session_info_update._meta 中提取的附加事件。
type SessionInfoMetaResult struct {
	RetryMessage      string
	RetryAttempt      int
	HasCompaction     bool
	CompactionStatus  string
	CompactionSummary string
	HasContextEst     bool
	ContextUsed       int
	ContextWindow     int
}

// EngineHooks 提供可选的引擎专属扩展点，保持 pkg/acpruntime 零引擎 ID 分支。
type EngineHooks struct {
	// CheckVersion 执行引擎专属版本门禁；未设置时仅调用 ResolveBinary 检查二进制存在性。
	CheckVersion func(ctx context.Context, overridePath string, resolve ResolveFunc, spawn SpawnFunc) (VersionCheckResult, error)
	// DiscoverModels 执行引擎专属模型发现（如 CLI 子命令或合成默认目录）；handled=false 时回落 ACP 实时探测。
	DiscoverModels func(ctx context.Context, overridePath string, cli VersionCheckResult, spawn SpawnFunc) (cat DiscoveredCatalog, handled bool, err error)
	// FormatCLINotFound 返回未找到 CLI 时的定制提示文本；为空时使用默认英文提示。
	FormatCLINotFound func() string
	// FormatError 将引擎特有错误转译为面向用户的分类提示；handled=true 时直接使用返回文案。
	FormatError func(err error, sshEnvVar, cwd string) (msg string, isAuth bool, handled bool)
	// IsFatalAuthError 判断建联错误是否属于不可恢复的认证失败。
	IsFatalAuthError func(err error) bool
	// IsUnknownModelRetryable 判断模型被拒时是否允许自动回退默认模型重试一次。
	IsUnknownModelRetryable func(err error) bool
	// BuildPreModeConfigOptions 在方言 ModePolicyDialect.ForbidsSetMode()=true 时构造权限对应的前置配置项（如 Kiro autopilot）。
	BuildPreModeConfigOptions func(permissionMode string) []acpkit.ConfigOptionSetValue
	// DefuseSlash 对非用户上下文行首的斜杠命令执行防误触拆弹。
	DefuseSlash func(text string, knownCommands []acpkit.SlashCommand) string
	// PreprocessPrompt 在发送给对端前执行方言专属提示词预处理（如字节预算裁剪）。
	PreprocessPrompt func(text string, isUserMessage bool) string
	// ShouldDropToolUpdate 判断是否应丢弃空占位工具更新（如 Qwen preparing 占位）。
	ShouldDropToolUpdate func(upd acpkit.RawSessionUpdate) bool
	// ExtractSubagentParentID 识别应分流至子代理时间线的工具调用并返回其所属子代理 ID。
	ExtractSubagentParentID func(toolCallID string, upd acpkit.RawSessionUpdate) (childID string, relayed bool)
	// TransformChildSessionUpdate 在转发子会话更新前做方言清洗（如 OpenCode 剥离标题前缀）。
	TransformChildSessionUpdate func(childSessionID, label string, upd acpkit.RawSessionUpdate) acpkit.RawSessionUpdate
	// ExtractChildSessionRegistration 从方言通知中提取待注册的子会话 ID 与标题（如 OpenCode child_update）。
	ExtractChildSessionRegistration func(method string, params json.RawMessage) (childID, title string, isReplay, ok bool)
	// HandleSessionInfoMeta 解析 session_info_update._meta 中的方言扩展（compaction/retry/usagePercentage）。
	HandleSessionInfoMeta func(meta map[string]any, knownContextWindow int) SessionInfoMetaResult
	// CustomInteractionHandler 拦截方言伪权限交互（如 Qwen user_question 转 AskHuman）。
	CustomInteractionHandler func(ctx context.Context, actor acpkit.TurnActor, req acpkit.PermissionRequest, warningText string) (acpkit.PermissionOutcome, bool)
	// ExtractVerificationURL 提取待用户浏览器完成的账号验证挑战链接（如 Antigravity #3501）。
	ExtractVerificationURL func(raw any) string
	// RecoverVerification 弹出浏览器验证交互卡并在用户确认后续跑当前会话。
	RecoverVerification func(
		interactCtx context.Context,
		promptCtx context.Context,
		run pluginsdk.EngineTurnRun,
		conn *acpkit.Connection,
		nativeSessionID string,
		verifiedURL string,
		origRes acpkit.PromptResult,
		origErr error,
	) (acpkit.PromptResult, error)
}

// QuotaRuntime 暴露给 QuotaExtension 的受控运行时回调，用于查询活跃回合、检测 CLI 与触发界面重发。
type QuotaRuntime interface {
	Host() *pluginsdk.Host
	Now() time.Time
	SpawnFunc() SpawnFunc
	ActiveTurnCount() int
	HasMountedSettingsUI() bool
	CurrentOverridePath(ctx context.Context, host *pluginsdk.Host) string
	CheckCLI(ctx context.Context, host *pluginsdk.Host, overridePath string, force bool) (VersionCheckResult, error)
	PublishAllMountedUI(ctx context.Context, host *pluginsdk.Host)
	PublishRailMeter(host *pluginsdk.Host) error
}

// QuotaExtension 为支持配额查询与侧栏配额环的引擎（如 Antigravity）提供可选扩展接口。
type QuotaExtension interface {
	Bind(rt QuotaRuntime)
	RailMeterSlotID() string
	Hydrate(ctx context.Context, host *pluginsdk.Host)
	OnSettingsMount(ctx context.Context, host *pluginsdk.Host, cli VersionCheckResult)
	OnRailMeterMount(ctx context.Context, host *pluginsdk.Host, req pluginapi.UIMountRequest) error
	OnRailMeterUnmount(surfaceID string)
	OnSettingsUnmount()
	OnRecheck(ctx context.Context, host *pluginsdk.Host)
	HandleAction(ctx context.Context, actionID string, host *pluginsdk.Host) (handled bool, err error)
	BuildSettingsQuota(locale string, cli VersionCheckResult, now time.Time) (kpi *enginekit.KPISpec, section *enginekit.QuotaSectionSpec, alerts []enginekit.CalloutSpec)
	PublishRailMeter(host *pluginsdk.Host, cli VersionCheckResult) error
	OnAfterTurn(ctx context.Context, host *pluginsdk.Host, result pluginapi.EngineTurnResult)
	Dispose()
}

// Options 允许测试注入外部依赖与时间源。
type Options struct {
	Resolve             ResolveFunc
	Spawn               SpawnFunc
	NowFunc             func() time.Time
	WatchdogClock       WatchdogClock
	SelfExecutable      string
	IdleTimeout         time.Duration
	CommandsWait        time.Duration
	UsageWait           time.Duration
	TitleTimeout        time.Duration
	StallTickInterval   time.Duration
	StallDiagThreshold  time.Duration
	StallBackoffs       []time.Duration
	StallLogFunc        func(line string)
	DisconnectBackoffs  []time.Duration
	SnapshotDescendants func(ctx context.Context, rootPID int) map[int]struct{}
	KillNewDescendants  func(rootPID int, baseline map[int]struct{}, grace time.Duration) int
}

// ResolveBinarySpec 构造该引擎对应的零子进程二进制解析规格。
func (e EngineSpec) ResolveBinarySpec(overridePath string) enginekit.ResolveBinarySpec {
	return enginekit.ResolveBinarySpec{
		Binary:       e.Binary,
		OverridePath: strings.TrimSpace(overridePath),
		SearchHints:  append([]enginekit.BinarySearchHint(nil), e.SearchHints...),
	}
}

// ProcessSpec 构造该引擎用于常规对话回合的直跑进程启动规格。
func (e EngineSpec) ProcessSpec(overridePath, cwd string) enginekit.ProcessSpec {
	if e.BuildProcessSpec != nil {
		return e.BuildProcessSpec(overridePath, cwd)
	}
	env := make(map[string]string, len(e.Env))
	for k, v := range e.Env {
		env[k] = v
	}
	return enginekit.ProcessSpec{
		Binary:       e.Binary,
		OverridePath: strings.TrimSpace(overridePath),
		SearchHints:  append([]enginekit.BinarySearchHint(nil), e.SearchHints...),
		Args:         append([]string(nil), e.Args...),
		CWD:          strings.TrimSpace(cwd),
		Env:          env,
		StripEnv:     append([]string(nil), e.StripEnv...),
	}
}

// ProbeProcessSpec 构造用于模型探测与隔离单轮推理的直跑进程启动规格。
func (e EngineSpec) ProbeProcessSpec(overridePath string) enginekit.ProcessSpec {
	if e.BuildProbeProcessSpec != nil {
		return e.BuildProbeProcessSpec(overridePath)
	}
	spec := e.ProcessSpec(overridePath, "")
	spec.IsolatedTempDir = true
	return spec
}

// BuildClientCapabilities 构造 initialize ClientCapabilities（从方言 ClientCapabilitiesDialect 合并扩展 _meta）。
func (e EngineSpec) BuildClientCapabilities() *acpkit.ClientCapabilities {
	caps := acpkit.DefaultClientCapabilities()
	if ccd, ok := e.Dialect.(acpkit.ClientCapabilitiesDialect); ok && ccd != nil {
		if extra := ccd.ClientCapabilitiesMeta(); len(extra) > 0 {
			if caps.Meta == nil {
				caps.Meta = make(map[string]any, len(extra))
			}
			for k, v := range extra {
				caps.Meta[k] = v
			}
		}
	}
	return &caps
}

// LaunchConfigFingerprint 生成包含引擎 ID、二进制指纹、路径覆盖与启动参数的零凭据配置指纹。
func (e EngineSpec) LaunchConfigFingerprint(binaryFingerprint, overridePath string) string {
	h := sha256.New()
	h.Write([]byte(e.ID))
	h.Write([]byte{0})
	h.Write([]byte(e.Binary))
	h.Write([]byte{0})
	h.Write([]byte(strings.Join(e.Args, "\x1f")))
	h.Write([]byte{0})
	h.Write([]byte(strings.TrimSpace(overridePath)))
	h.Write([]byte{0})
	h.Write([]byte(strings.TrimSpace(binaryFingerprint)))
	return e.ID + ":" + hex.EncodeToString(h.Sum(nil)[:8])
}

// FormatAuthError 返回始终携带 unauthorized 关键词与引擎专属登录引导的脱敏错误文本。
func (e EngineSpec) FormatAuthError(detail string) string {
	guide := strings.TrimSpace(e.AuthGuide)
	clean := strings.TrimSpace(RedactVerificationTokens(detail))
	if guide == "" {
		guide = fmt.Sprintf("Authenticate %s CLI in your terminal and retry.", e.DisplayName)
	}
	if clean != "" {
		if strings.Contains(strings.ToLower(clean), "unauthorized") {
			return fmt.Sprintf("%s (%s)", clean, guide)
		}
		return fmt.Sprintf("unauthorized (%s): %s. %s", e.DisplayName, clean, guide)
	}
	return fmt.Sprintf("unauthorized (%s): %s", e.DisplayName, guide)
}

// CommonUserCLIHints 返回常见用户态 CLI 的跨平台受控搜索目录。
func CommonUserCLIHints() []enginekit.BinarySearchHint {
	return []enginekit.BinarySearchHint{
		{Root: enginekit.SearchHintRootPath},
		{Root: enginekit.SearchHintRootHome, Subpath: ".local/bin"},
		{Root: enginekit.SearchHintRootHome, Subpath: ".bun/bin"},
		{Root: enginekit.SearchHintRootHome, Subpath: ".volta/bin"},
		{Root: enginekit.SearchHintRootOpt, Subpath: "homebrew/bin", OS: "darwin"},
		{Root: enginekit.SearchHintRootUsrLocal, Subpath: "bin", OS: "darwin"},
		{Root: enginekit.SearchHintRootUsrLocal, Subpath: "bin", OS: "linux"},
		{Root: enginekit.SearchHintRootAppData, Subpath: "npm", OS: "windows"},
		{Root: enginekit.SearchHintRootLocalAppData, Subpath: "pnpm", OS: "windows"},
	}
}

// RunShortCommandOutput 以有界超时和输出预算运行短生命周期 CLI 子命令（如 --version / whoami / --list-models）。
func RunShortCommandOutput(
	ctx context.Context,
	spawnFn SpawnFunc,
	spec enginekit.ProcessSpec,
	timeout time.Duration,
	maxBytes int64,
) (string, string, error) {
	if spawnFn == nil {
		spawnFn = enginekit.SpawnDirectProcess
	}
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	if maxBytes <= 0 {
		maxBytes = 64 * 1024
	}
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	proc, err := spawnFn(tctx, spec)
	if err != nil {
		return "", "", err
	}
	defer func() {
		_ = proc.Terminate(2 * time.Second)
	}()

	var (
		outBuf []byte
		errBuf []byte
		wg     sync.WaitGroup
	)
	if stdout := proc.Stdout(); stdout != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			outBuf, _ = io.ReadAll(io.LimitReader(stdout, maxBytes))
		}()
	}
	if stderr := proc.Stderr(); stderr != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errBuf, _ = io.ReadAll(io.LimitReader(stderr, maxBytes))
		}()
	}
	done := make(chan error, 1)
	go func() {
		wg.Wait()
		done <- proc.Wait()
	}()

	select {
	case werr := <-done:
		return string(outBuf), string(errBuf), werr
	case <-tctx.Done():
		_ = proc.Terminate(2 * time.Second)
		if errors.Is(tctx.Err(), context.DeadlineExceeded) {
			return string(outBuf), string(errBuf), context.DeadlineExceeded
		}
		return string(outBuf), string(errBuf), tctx.Err()
	}
}

// ParseModelListJSON 解析 CLI --list-models 输出的 JSON 数组或 {models:[...]} 对象。
func ParseModelListJSON(raw string) []DiscoveredModel {
	var arr []any
	if err := json.Unmarshal([]byte(raw), &arr); err != nil {
		var obj map[string]any
		if json.Unmarshal([]byte(raw), &obj) != nil {
			return nil
		}
		if nested, ok := obj["models"].([]any); ok {
			arr = nested
		}
	}
	seen := map[string]bool{}
	out := make([]DiscoveredModel, 0, len(arr))
	for _, item := range arr {
		switch v := item.(type) {
		case string:
			id := strings.TrimSpace(v)
			if id != "" && !seen[id] {
				seen[id] = true
				out = append(out, DiscoveredModel{ID: id, Name: id, SupportsVision: true})
			}
		case map[string]any:
			id := FirstStr(v, "id", "modelId", "model_id", "name")
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			name := FirstNonEmpty(FirstStr(v, "displayName", "name"), id)
			desc := FirstStr(v, "description")
			out = append(out, DiscoveredModel{
				ID: id, Name: name, Description: desc, SupportsVision: true,
			})
		}
	}
	return out
}

// ParseModelListLines 解析逐行文本形式的 CLI --list-models 输出，可选丢弃带省略号截断的模型 ID。
func ParseModelListLines(raw string, dropEllipsis bool) []DiscoveredModel {
	seen := map[string]bool{}
	var out []DiscoveredModel
	for _, line := range strings.Split(raw, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "-") || strings.HasPrefix(t, "─") || strings.HasPrefix(t, "=") {
			continue
		}
		fields := strings.Fields(t)
		if len(fields) == 0 {
			continue
		}
		id := strings.Trim(fields[0], "*•,")
		if id == "" || strings.EqualFold(id, "id") || strings.EqualFold(id, "model") || strings.EqualFold(id, "available") {
			continue
		}
		if dropEllipsis && (strings.Contains(id, "…") || strings.Contains(id, "...")) {
			continue
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, DiscoveredModel{ID: id, Name: id, SupportsVision: true})
	}
	return out
}

// FilterTruncatedModelIDs 过滤包含省略号截断的非法模型 ID。
func FilterTruncatedModelIDs(models []DiscoveredModel) []DiscoveredModel {
	if len(models) == 0 {
		return nil
	}
	out := make([]DiscoveredModel, 0, len(models))
	for _, m := range models {
		if strings.Contains(m.ID, "…") || strings.Contains(m.ID, "...") {
			continue
		}
		out = append(out, m)
	}
	return out
}

// FirstStr 返回 map 中首个非空字符串字段值（去首尾空白）。
func FirstStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// FirstNonEmpty 返回参数中首个非空字符串（去首尾空白）。
func FirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
