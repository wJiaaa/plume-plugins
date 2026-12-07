// messages.go 集中管理 Antigravity 插件面向用户展示的中英文双语界面词表（对齐 Electron 版 messages.ts 约定）。
package ui

import (
	"fmt"
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

type uiMessages struct {
	en bool

	// 通用与配额浮层
	updatedAtPrefix      string
	weeklyQuota          string
	fiveHourQuota        string
	dailyQuota           string
	hoursQuotaFmt        string
	currentQuota         string
	quotaWindowFallback  string
	modelGroupFallback   string
	remainingFmt         string
	kpiRemainingGroupFmt string
	kpiRemainingFmt      string
	circuitDefaultReason string
	circuitTitle         string
	circuitFallback      string
	queryFailedTitle     string
	retryLater           string
	manualQueryTitle     string
	manualQueryText      string
	btnQueryQuota        string
	btnQuerying          string
	btnRefreshQuota      string
	resetSoon            string
	resetMinsFmt         string
	resetHoursMinsFmt    string
	resetHoursFmt        string
	resetDaysHoursFmt    string
	resetDaysFmt         string
	groupModelsSuffix    string

	// 原生设置页总览与 KPI
	settingsSubtitle       string
	cliMissingErr          string
	cliStatusErrTitle      string
	cliOutdatedTitle       string
	cliOutdatedTextFmt     string
	cliCheckHint           string
	sshWarnTitle           string
	sshWarnFallback        string
	sshWarnLoginFmt        string
	authWarnTitle          string
	authWarnFallback       string
	authWarnLoginFmt       string
	circuitSettingsDefault string
	btnRecheck             string
	btnRecheckTip          string
	kpiCLILabel            string
	kpiCLINotFound         string
	kpiCLIReady            string
	kpiCLIOld              string
	kpiCLITipFmt           string
	kpiQuotaLabel          string
	kpiQuotaUnqueried      string
	kpiQuotaNoPoll         string
	kpiQuotaBroken         string
	kpiModelsLabel         string
	kpiModelsUnprobed      string
	kpiModelsCache         string
	kpiModelsLive          string

	// 标签页与偏好表单
	tabPrefs              string
	tabQuotaModels        string
	tabDiagnostics        string
	fieldSandbox          string
	optSandboxWrite       string
	optSandboxReadOnly    string
	optSandboxNone        string
	tipSandboxWrite       string
	tipSandboxReadOnly    string
	tipSandboxNone        string
	fieldPolicy           string
	optPolicyFollow       string
	optPolicyAsk          string
	optPolicyAuto         string
	tipPolicyFollow       string
	tipPolicyAsk          string
	tipPolicyAuto         string
	fieldAutoTitle        string
	optAutoTitleNative    string
	optAutoTitleDedicated string
	tipAutoTitleNative    string
	tipAutoTitleDedicated string
	fieldOverridePath     string
	phOverridePath        string
	tipOverridePath       string
	fieldBlockedRoots     string
	tipBlockedRoots       string
	formErrTitle          string
	formErrFallback       string
	formOKTitle           string
	formOKFallback        string
	btnSaveSettings       string

	// 配额与模型区块
	quotaNoPollManual     string
	quotaNoPollUpdatedFmt string
	quotaBrokenShort      string
	quotaLastErrTitle     string
	quotaUnqueriedText    string
	modelsBadgeUnprobed   string
	modelsBadgeCacheFmt   string
	modelsBadgeLiveFmt    string
	btnRefreshModels      string
	btnProbing            string
	modelsErrTitle        string
	modelsErrFallback     string
	modelsEmptyText       string
	thinkingPrefix        string
	modelsMoreFmt         string

	// 诊断区块
	diagCLIPath        string
	diagCLIVersion     string
	diagVersionFmt     string
	diagUnknown        string
	diagPlatform       string
	diagPool           string
	diagPoolFmt        string
	diagCommands       string
	diagCommandsNone   string
	diagCommandsSuffix string
	diagLoginTitle     string
	diagLoginTextFmt   string
	sshWarnFullFmt     string
}

var zhHansMessages = uiMessages{
	en:                     false,
	updatedAtPrefix:        "更新于 ",
	weeklyQuota:            "每周配额",
	fiveHourQuota:          "5 小时配额",
	dailyQuota:             "每日配额",
	hoursQuotaFmt:          "%d 小时配额",
	currentQuota:           "当前配额",
	quotaWindowFallback:    "配额窗口",
	modelGroupFallback:     "模型组",
	remainingFmt:           "剩余 %.0f%%",
	kpiRemainingGroupFmt:   "%s 剩 %.0f%%",
	kpiRemainingFmt:        "剩 %.0f%%",
	circuitDefaultReason:   "检测到上游 /usage 异常触发模型回合，已自动熔断保护。",
	circuitTitle:           "配额查询已熔断",
	circuitFallback:        "已熔断",
	queryFailedTitle:       "查询失败",
	retryLater:             "请稍后重试",
	manualQueryTitle:       "手动配额查询",
	manualQueryText:        "Antigravity 仅支持手动触发 /usage，点击下方按钮立即获取最新配额。",
	btnQueryQuota:          "查询配额",
	btnQuerying:            "查询中...",
	btnRefreshQuota:        "刷新配额",
	resetSoon:              "即将重置",
	resetMinsFmt:           "约 %d 分钟后重置",
	resetHoursMinsFmt:      "约 %d 小时 %d 分钟后重置",
	resetHoursFmt:          "约 %d 小时后重置",
	resetDaysHoursFmt:      "约 %d 天 %d 小时后重置",
	resetDaysFmt:           "约 %d 天后重置",
	groupModelsSuffix:      " 模型",
	settingsSubtitle:       "通过受控 agy CLI 接入 Google Antigravity 编程引擎",
	cliMissingErr:          "未在本机找到 agy CLI，请先安装并确认已加入 PATH，或在「偏好与安全」中配置可执行文件路径。",
	cliStatusErrTitle:      "CLI 状态异常",
	cliOutdatedTitle:       "agy 版本偏旧",
	cliOutdatedTextFmt:     "当前 agy 版本为 %s，建议升级到 >= %s 以避免子代理与后台命令提前结轮。",
	cliCheckHint:           "请检查 agy 安装状态。",
	sshWarnTitle:           "SSH 远程会话提示",
	sshWarnFallback:        "SSH 远程环境登录态与本机隔离。",
	sshWarnLoginFmt:        "%s 请在对应终端执行 `%s`。",
	authWarnTitle:          "登录态诊断",
	authWarnFallback:       "请先完成 agy 登录。",
	authWarnLoginFmt:       "%s 请在终端执行 `%s` 完成登录。",
	circuitSettingsDefault: "检测到 /usage 返回异常回合信息，已自动熔断禁用查询。",
	btnRecheck:             "重新检测",
	btnRecheckTip:          "重新检测本机 agy CLI 版本与状态",
	kpiCLILabel:            "本地 CLI",
	kpiCLINotFound:         "未检测到",
	kpiCLIReady:            "已就绪",
	kpiCLIOld:              "版本过低",
	kpiCLITipFmt:           "配置档 %d · 回合 %d",
	kpiQuotaLabel:          "当前配额余量",
	kpiQuotaUnqueried:      "未查询",
	kpiQuotaNoPoll:         "零自动轮询",
	kpiQuotaBroken:         "已熔断",
	kpiModelsLabel:         "可用模型",
	kpiModelsUnprobed:      "尚未探测",
	kpiModelsCache:         "指纹缓存",
	kpiModelsLive:          "实时探测",
	tabPrefs:               "偏好与安全",
	tabQuotaModels:         "配额与模型",
	tabDiagnostics:         "运行诊断",
	fieldSandbox:           "沙箱隔离模式",
	optSandboxWrite:        "工作区可写",
	optSandboxReadOnly:     "只读隔离",
	optSandboxNone:         "关闭沙箱",
	tipSandboxWrite:        "允许在项目工作区内读写，隔离外部目录（推荐）",
	tipSandboxReadOnly:     "仅允许读取文件，所有写入与修改均被拦截",
	tipSandboxNone:         "关闭沙箱隔离，完全交由审批策略控制",
	fieldPolicy:            "权限审批策略",
	optPolicyFollow:        "跟随全局",
	optPolicyAsk:           "全部询问",
	optPolicyAuto:          "安全自动",
	tipPolicyFollow:        "跟随 Plume 全局权限模式设置",
	tipPolicyAsk:           "所有工具与文件写入操作均需人工确认",
	tipPolicyAuto:          "工作区内安全读写自动放行，高危操作仍需审批",
	fieldAutoTitle:         "首轮自动标题",
	optAutoTitleNative:     "仅原生标题（推荐）",
	optAutoTitleDedicated:  "独立隔离进程",
	tipAutoTitleNative:     "不另起 agy 并发进程，优先使用 Plume 全局标题模型或 agy 原生推送标题",
	tipAutoTitleDedicated:  "未配置全局标题模型时，另起临时隔离 agy 进程生成标题（额外消耗主模型配额）",
	fieldOverridePath:      "agy 可执行文件路径覆盖",
	phOverridePath:         "留空则自动从系统 PATH 解析 agy",
	tipOverridePath:        "留空自动从 PATH 解析，修改后将重建进程池",
	fieldBlockedRoots:      "额外敏感目录黑名单",
	tipBlockedRoots:        "每行一条绝对路径，禁止代理读取",
	formErrTitle:           "配置校验失败",
	formErrFallback:        "请检查表单内容。",
	formOKTitle:            "设置已保存",
	formOKFallback:         "新配置已生效。",
	btnSaveSettings:        "保存设置",
	quotaNoPollManual:      "零自动轮询 · 手动按需查询",
	quotaNoPollUpdatedFmt:  "零自动轮询 · 更新于 %s",
	quotaBrokenShort:       "已熔断保护",
	quotaLastErrTitle:      "最近一次查询失败",
	quotaUnqueriedText:     "尚未查询账号配额，点击「查询配额」执行一次只读 /usage。",
	modelsBadgeUnprobed:    "尚未探测",
	modelsBadgeCacheFmt:    "%d 个模型 · 缓存",
	modelsBadgeLiveFmt:     "%d 个模型 · 实时",
	btnRefreshModels:       "刷新模型",
	btnProbing:             "探测中...",
	modelsErrTitle:         "模型探测失败",
	modelsErrFallback:      "请检查 CLI 状态与登录态。",
	modelsEmptyText:        "暂无可用模型目录，点击「刷新模型」以隔离模式探测本机 agy 支持的模型与思考档位。",
	thinkingPrefix:         "思考: ",
	modelsMoreFmt:          "其余 %d 个模型已在对话模型选择器中可用。",
	diagCLIPath:            "CLI 路径",
	diagCLIVersion:         "CLI 版本",
	diagVersionFmt:         "%s（最低要求 %s）",
	diagUnknown:            "未知",
	diagPlatform:           "运行平台与指纹",
	diagPool:               "共享常驻进程池",
	diagPoolFmt:            "活跃配置档 %d · 进行中回合 %d",
	diagCommands:           "斜杠命令",
	diagCommandsNone:       "无（已屏蔽 /logout）",
	diagCommandsSuffix:     "（已屏蔽 /logout）",
	diagLoginTitle:         "登录与 Google #3501 验证说明",
	diagLoginTextFmt:       "首次使用请在终端执行 `%s` 完成账号登录；若回合中触发 Google #3501 验证，Plume 会弹出官方验证链接卡片并在确认后自动续跑。",
	sshWarnFullFmt:         "检测到 SSH 远程环境变量（%s）：远程主机与本机桌面登录凭证相互隔离，请在对应终端执行 `%s`。",
}

var enMessages = uiMessages{
	en:                     true,
	updatedAtPrefix:        "Updated ",
	weeklyQuota:            "Weekly limit",
	fiveHourQuota:          "5-hour limit",
	dailyQuota:             "Daily limit",
	hoursQuotaFmt:          "%dh limit",
	currentQuota:           "Current limit",
	quotaWindowFallback:    "Quota window",
	modelGroupFallback:     "Model group",
	remainingFmt:           "%.0f%% left",
	kpiRemainingGroupFmt:   "%s %.0f%% left",
	kpiRemainingFmt:        "%.0f%% left",
	circuitDefaultReason:   "Upstream /usage unexpectedly triggered a model turn; circuit breaker tripped.",
	circuitTitle:           "Quota check paused",
	circuitFallback:        "Circuit open",
	queryFailedTitle:       "Query failed",
	retryLater:             "Please try again later",
	manualQueryTitle:       "Manual quota check",
	manualQueryText:        "Antigravity only supports on-demand /usage queries. Click below to fetch your latest quota.",
	btnQueryQuota:          "Check quota",
	btnQuerying:            "Checking...",
	btnRefreshQuota:        "Refresh quota",
	resetSoon:              "Resets soon",
	resetMinsFmt:           "Resets in %dm",
	resetHoursMinsFmt:      "Resets in %dh %dm",
	resetHoursFmt:          "Resets in %dh",
	resetDaysHoursFmt:      "Resets in %dd %dh",
	resetDaysFmt:           "Resets in %dd",
	groupModelsSuffix:      " models",
	settingsSubtitle:       "Google Antigravity coding engine via managed agy CLI",
	cliMissingErr:          "agy CLI was not found on this machine. Install it on PATH or configure an override path under Preferences & Security.",
	cliStatusErrTitle:      "CLI issue",
	cliOutdatedTitle:       "agy update recommended",
	cliOutdatedTextFmt:     "Installed agy version is %s. Upgrade to >= %s for reliable subagent and background task handling.",
	cliCheckHint:           "Please check your agy installation.",
	sshWarnTitle:           "SSH session notice",
	sshWarnFallback:        "Remote SSH login credentials are isolated from the local desktop.",
	sshWarnLoginFmt:        "%s Run `%s` in that terminal.",
	authWarnTitle:          "Authentication notice",
	authWarnFallback:       "Please sign in with agy first.",
	authWarnLoginFmt:       "%s Run `%s` in a terminal to sign in.",
	circuitSettingsDefault: "Detected unexpected turn metadata from /usage; automatic circuit breaker tripped.",
	btnRecheck:             "Recheck",
	btnRecheckTip:          "Recheck local agy CLI version and status",
	kpiCLILabel:            "Local CLI",
	kpiCLINotFound:         "Not found",
	kpiCLIReady:            "Ready",
	kpiCLIOld:              "Outdated",
	kpiCLITipFmt:           "Profiles %d · Turns %d",
	kpiQuotaLabel:          "Quota remaining",
	kpiQuotaUnqueried:      "Not checked",
	kpiQuotaNoPoll:         "No background polling",
	kpiQuotaBroken:         "Paused",
	kpiModelsLabel:         "Models",
	kpiModelsUnprobed:      "Not probed",
	kpiModelsCache:         "Cached",
	kpiModelsLive:          "Live",
	tabPrefs:               "Preferences & Security",
	tabQuotaModels:         "Quota & Models",
	tabDiagnostics:         "Diagnostics",
	fieldSandbox:           "Sandbox mode",
	optSandboxWrite:        "Workspace write",
	optSandboxReadOnly:     "Read-only",
	optSandboxNone:         "Disabled",
	tipSandboxWrite:        "Allow reads and writes inside the workspace while isolating external directories (recommended)",
	tipSandboxReadOnly:     "Allow reads only; block all file modifications",
	tipSandboxNone:         "Disable sandbox isolation and rely solely on approval policy",
	fieldPolicy:            "Approval policy",
	optPolicyFollow:        "Follow global",
	optPolicyAsk:           "Always ask",
	optPolicyAuto:          "Auto safe",
	tipPolicyFollow:        "Follow Plume global permission mode",
	tipPolicyAsk:           "Require approval for all tool calls and file writes",
	tipPolicyAuto:          "Auto-approve safe workspace actions; prompt for high-risk actions",
	fieldAutoTitle:         "First-turn auto-title",
	optAutoTitleNative:     "Native only (recommended)",
	optAutoTitleDedicated:  "Dedicated isolated run",
	tipAutoTitleNative:     "Skip spawning a concurrent agy process; use Plume title model or native agy titles",
	tipAutoTitleDedicated:  "Spawn a temporary isolated agy process when no global title model is set (uses quota)",
	fieldOverridePath:      "agy executable override",
	phOverridePath:         "Leave blank to resolve agy from PATH",
	tipOverridePath:        "Leave blank to resolve from PATH; changing restarts the shared pool",
	fieldBlockedRoots:      "Extra blocked directories",
	tipBlockedRoots:        "One absolute path per line; agent reads are blocked",
	formErrTitle:           "Validation failed",
	formErrFallback:        "Please review the form fields.",
	formOKTitle:            "Settings saved",
	formOKFallback:         "Updated settings applied.",
	btnSaveSettings:        "Save settings",
	quotaNoPollManual:      "No polling · Manual on-demand",
	quotaNoPollUpdatedFmt:  "No polling · Updated %s",
	quotaBrokenShort:       "Circuit breaker active",
	quotaLastErrTitle:      "Last query failed",
	quotaUnqueriedText:     "Quota has not been checked yet. Click Check quota to run a read-only /usage check.",
	modelsBadgeUnprobed:    "Not probed",
	modelsBadgeCacheFmt:    "%d models · Cached",
	modelsBadgeLiveFmt:     "%d models · Live",
	btnRefreshModels:       "Refresh models",
	btnProbing:             "Probing...",
	modelsErrTitle:         "Model discovery failed",
	modelsErrFallback:      "Check CLI availability and login state.",
	modelsEmptyText:        "No models loaded yet. Click Refresh models to discover models and thinking tiers from agy.",
	thinkingPrefix:         "Thinking: ",
	modelsMoreFmt:          "%d more models are available in the chat model picker.",
	diagCLIPath:            "CLI path",
	diagCLIVersion:         "CLI version",
	diagVersionFmt:         "%s (min %s)",
	diagUnknown:            "Unknown",
	diagPlatform:           "Platform & fingerprint",
	diagPool:               "Shared process pool",
	diagPoolFmt:            "Active profiles %d · Active turns %d",
	diagCommands:           "Slash commands",
	diagCommandsNone:       "None (/logout blocked)",
	diagCommandsSuffix:     " (/logout blocked)",
	diagLoginTitle:         "Login & Google #3501 verification",
	diagLoginTextFmt:       "Run `%s` in a terminal to sign in. If Google #3501 verification is triggered during a turn, Plume opens the official verification card and resumes after confirmation.",
	sshWarnFullFmt:         "SSH environment detected (%s): remote and desktop credentials are isolated. Run `%s` in the target terminal.",
}

func messagesFor(locale string) uiMessages {
	if pluginapi.NormalizeLocale(locale) == pluginapi.LocaleEn {
		return enMessages
	}
	return zhHansMessages
}

// FormatSSHWarning 返回按界面语言本地化的 SSH 远程环境登录隔离提示。
func FormatSSHWarning(locale, sshEnvVar string) string {
	t := strings.TrimSpace(sshEnvVar)
	if t == "" {
		return ""
	}
	m := messagesFor(locale)
	return fmt.Sprintf(m.sshWarnFullFmt, t, antigravity.AgyLoginCommand)
}
