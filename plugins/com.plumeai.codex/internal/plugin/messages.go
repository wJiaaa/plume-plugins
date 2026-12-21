// messages.go 集中管理 Codex 插件面向用户展示的中英文双语界面词表（对齐 Electron 版 messages.ts 约定）。
package plugin

import "github.com/wJiaaa/plume/pkg/pluginapi"

type uiMessages struct {
	// 环形配额浮层与窗口/重置格式
	weeklyQuota         string
	weeksQuotaFmt       string
	daysQuotaFmt        string
	fiveHourQuota       string
	hoursQuotaFmt       string
	minsQuotaFmt        string
	extraCreditsKey     string
	btnRefreshQuota     string
	usedAndRemainingFmt string
	usedOnlyFmt         string
	resetSoon           string
	resetDaysHoursFmt   string
	resetDaysFmt        string
	resetHoursMinsFmt   string
	resetHoursFmt       string
	resetMinsFmt        string
	creditsUnlimited    string
	creditsAvailable    string
	planBusinessUsage   string
	planEnterpriseUsage string

	// 原生设置页总览与 KPI
	settingsSubtitle      string
	cliMissingErr         string
	envErrTitle           string
	authMissingFmt        string
	authAppendFmt         string
	authNeededTitle       string
	btnRestartServer      string
	btnRecheck            string
	btnRestartTip         string
	kpiCLILabel           string
	kpiCLINotFound        string
	kpiCLIFound           string
	kpiQuotaLabel         string
	kpiQuotaUnqueried     string
	kpiQuotaManualTip     string
	kpiQuotaNotLoggedIn   string
	updatedAtPrefix       string
	kpiQuotaRemainPrefFmt string
	kpiQuotaRemainFmt     string
	kpiQuotaNoWindow      string
	kpiModelsLabel        string
	kpiModelsUnloaded     string
	kpiModelsCache        string
	kpiModelsLive         string

	// 标签页与配额/模型区块
	tabPrefs               string
	tabQuotaModels         string
	tabDiagnostics         string
	quotaManualStatus      string
	creditsPrefix          string
	btnQueryQuota          string
	quotaEmptyText         string
	quotaPrimaryFallback   string
	quotaSecondaryFallback string
	quotaNoWindowsText     string
	quotaRemainingSuffix   string
	modelsBadgeUnloaded    string
	modelsSrcLive          string
	modelsSrcCache         string
	modelsBadgeFmt         string
	btnRefreshModels       string
	modelsEmptyText        string
	thinkingPrefix         string
	modelsMoreFmt          string

	// 偏好表单与诊断
	fieldEffort       string
	tipEffort         string
	fieldFastMode     string
	tipFastMode       string
	fieldAutoMarkRead string
	tipAutoMarkRead   string
	fieldOverridePath string
	phOverridePath    string
	tipOverridePath   string
	fieldExtraArgs    string
	phExtraArgs       string
	tipExtraArgs      string
	btnSaveSettings   string
	optEffortAuto     string
	optEffortLow      string
	optEffortMedium   string
	optEffortHigh     string
	optEffortXHigh    string
	optEffortNone     string
	optEffortMinimal  string
	optEffortMax      string
	optEffortUltra    string
	diagCLIPath       string
	diagCLIVersion    string
	diagUnknown       string
	diagAppServer     string
	diagActiveTurns   string
	diagUserAgent     string
	diagUninitialized string
	diagLoginTitle    string
	diagLoginTextFmt  string
	hostRunningPIDFmt string
	hostRunning       string
	hostStarting      string
	hostIdle          string
}

var zhHansMessages = uiMessages{
	weeklyQuota:            "周配额",
	weeksQuotaFmt:          "%d 周配额",
	daysQuotaFmt:           "%d 天配额",
	fiveHourQuota:          "5 小时配额",
	hoursQuotaFmt:          "%d 小时配额",
	minsQuotaFmt:           "%d 分钟配额",
	extraCreditsKey:        "额外余额",
	btnRefreshQuota:        "刷新配额",
	usedAndRemainingFmt:    "已用 %d%% · 剩余 %d%%",
	usedOnlyFmt:            "已用 %d%%",
	resetSoon:              "即将重置",
	resetDaysHoursFmt:      "%d 天 %d 小时后重置",
	resetDaysFmt:           "%d 天后重置",
	resetHoursMinsFmt:      "%d 小时 %d 分后重置",
	resetHoursFmt:          "%d 小时后重置",
	resetMinsFmt:           "%d 分钟后重置",
	creditsUnlimited:       "无限制",
	creditsAvailable:       "有可用余额",
	planBusinessUsage:      "Business（按量）",
	planEnterpriseUsage:    "Enterprise（按量）",
	settingsSubtitle:       "基于本地 codex app-server 共享子进程的外部智能体引擎",
	cliMissingErr:          "未在本机找到 codex CLI，请先安装并确认已加入 PATH，或在「偏好与安全」中配置可执行文件路径。",
	envErrTitle:            "运行环境异常",
	authMissingFmt:         "当前未登录 Codex 账号，请在终端执行 `%s` 完成登录后重试。",
	authAppendFmt:          "%s 请在终端执行 `%s` 完成登录。",
	authNeededTitle:        "需要登录",
	btnRestartServer:       "重启服务",
	btnRecheck:             "重新检测",
	btnRestartTip:          "重新检测 CLI 并重启共享 app-server",
	kpiCLILabel:            "本地 CLI",
	kpiCLINotFound:         "未检测到",
	kpiCLIFound:            "已找到",
	kpiQuotaLabel:          "当前配额余量",
	kpiQuotaUnqueried:      "未查询",
	kpiQuotaManualTip:      "手动按需查询",
	kpiQuotaNotLoggedIn:    "未登录",
	updatedAtPrefix:        "更新于 ",
	kpiQuotaRemainPrefFmt:  "%s 剩 %d%%",
	kpiQuotaRemainFmt:      "剩 %d%%",
	kpiQuotaNoWindow:       "无窗口",
	kpiModelsLabel:         "可用模型",
	kpiModelsUnloaded:      "尚未加载",
	kpiModelsCache:         "缓存目录",
	kpiModelsLive:          "实时目录",
	tabPrefs:               "偏好与安全",
	tabQuotaModels:         "配额与模型",
	tabDiagnostics:         "运行诊断",
	quotaManualStatus:      "手动按需查询 · 零后台轮询",
	creditsPrefix:          "余额 ",
	btnQueryQuota:          "查询配额",
	quotaEmptyText:         "尚未查询账号配额，点击「查询配额」按需读取当前登录账号的限额状态。",
	quotaPrimaryFallback:   "主配额窗口",
	quotaSecondaryFallback: "次配额窗口",
	quotaNoWindowsText:     "当前账号未返回配额窗口明细。",
	quotaRemainingSuffix:   "（剩余）",
	modelsBadgeUnloaded:    "尚未加载",
	modelsSrcLive:          "实时",
	modelsSrcCache:         "缓存",
	modelsBadgeFmt:         "%d 个模型 · %s",
	btnRefreshModels:       "刷新模型",
	modelsEmptyText:        "暂无可用模型记录，点击「刷新模型」从本地 codex app-server 拉取目录。",
	thinkingPrefix:         "思考: ",
	modelsMoreFmt:          "其余 %d 个模型可在对话模型选择器中查看。",
	fieldEffort:            "默认思考强度",
	tipEffort:              "新建 Codex 对话时的默认推理档位",
	fieldFastMode:          "快速模式",
	tipFastMode:            "优先使用 serviceTier=fast，不支持的模型会自动回退",
	fieldAutoMarkRead:      "自动标记为已读",
	tipAutoMarkRead:        "在 Plume 中完成回合后自动同步已读状态，避免 Codex App 显示未读",
	fieldOverridePath:      "codex 可执行文件路径覆盖",
	phOverridePath:         "留空自动从 PATH 查找（文件名须为 codex）",
	tipOverridePath:        "留空自动从 PATH 解析，修改后将重启共享服务",
	fieldExtraArgs:         "附加启动参数",
	phExtraArgs:            "例如 --profile work（支持引号分词）",
	tipExtraArgs:           "禁止覆盖 -s / -a / --yolo 等安全策略参数",
	btnSaveSettings:        "保存设置",
	optEffortAuto:          "跟随默认",
	optEffortLow:           "低",
	optEffortMedium:        "中",
	optEffortHigh:          "高",
	optEffortXHigh:         "极高",
	optEffortNone:          "关闭",
	optEffortMinimal:       "极低",
	optEffortMax:           "最高",
	optEffortUltra:         "极限",
	diagCLIPath:            "codex 路径",
	diagCLIVersion:         "CLI 版本",
	diagUnknown:            "未知",
	diagAppServer:          "共享 app-server",
	diagActiveTurns:        "活跃回合数",
	diagUserAgent:          "服务端标识",
	diagUninitialized:      "尚未初始化",
	diagLoginTitle:         "登录与排障说明",
	diagLoginTextFmt:       "首次使用或登录态失效时，请在终端执行 `%s` 完成账号认证；修改路径或附加参数后保存设置将自动重启共享服务。",
	hostRunningPIDFmt:      "运行中 (PID %d)",
	hostRunning:            "运行中",
	hostStarting:           "启动中",
	hostIdle:               "空闲待命",
}

var enMessages = uiMessages{
	weeklyQuota:            "Weekly limit",
	weeksQuotaFmt:          "%dw limit",
	daysQuotaFmt:           "%dd limit",
	fiveHourQuota:          "5-hour limit",
	hoursQuotaFmt:          "%dh limit",
	minsQuotaFmt:           "%dm limit",
	extraCreditsKey:        "Extra credits",
	btnRefreshQuota:        "Refresh quota",
	usedAndRemainingFmt:    "%d%% used · %d%% left",
	usedOnlyFmt:            "%d%% used",
	resetSoon:              "Resets soon",
	resetDaysHoursFmt:      "Resets in %dd %dh",
	resetDaysFmt:           "Resets in %dd",
	resetHoursMinsFmt:      "Resets in %dh %dm",
	resetHoursFmt:          "Resets in %dh",
	resetMinsFmt:           "Resets in %dm",
	creditsUnlimited:       "Unlimited",
	creditsAvailable:       "Available",
	planBusinessUsage:      "Business (usage)",
	planEnterpriseUsage:    "Enterprise (usage)",
	settingsSubtitle:       "External agent engine backed by local shared codex app-server",
	cliMissingErr:          "codex CLI was not found on this machine. Install it on PATH or set an executable override under Preferences & Security.",
	envErrTitle:            "Environment issue",
	authMissingFmt:         "Not signed in to Codex. Run `%s` in a terminal and try again.",
	authAppendFmt:          "%s Run `%s` in a terminal to sign in.",
	authNeededTitle:        "Sign-in required",
	btnRestartServer:       "Restart server",
	btnRecheck:             "Recheck",
	btnRestartTip:          "Recheck CLI and restart shared app-server",
	kpiCLILabel:            "Local CLI",
	kpiCLINotFound:         "Not found",
	kpiCLIFound:            "Found",
	kpiQuotaLabel:          "Quota remaining",
	kpiQuotaUnqueried:      "Not checked",
	kpiQuotaManualTip:      "Manual on-demand",
	kpiQuotaNotLoggedIn:    "Signed out",
	updatedAtPrefix:        "Updated ",
	kpiQuotaRemainPrefFmt:  "%s %d%% left",
	kpiQuotaRemainFmt:      "%d%% left",
	kpiQuotaNoWindow:       "No window",
	kpiModelsLabel:         "Models",
	kpiModelsUnloaded:      "Not loaded",
	kpiModelsCache:         "Cached",
	kpiModelsLive:          "Live",
	tabPrefs:               "Preferences & Security",
	tabQuotaModels:         "Quota & Models",
	tabDiagnostics:         "Diagnostics",
	quotaManualStatus:      "Manual on-demand · No background polling",
	creditsPrefix:          "Credits ",
	btnQueryQuota:          "Check quota",
	quotaEmptyText:         "Quota has not been checked yet. Click Check quota to read rate limits for the current account.",
	quotaPrimaryFallback:   "Primary window",
	quotaSecondaryFallback: "Secondary window",
	quotaNoWindowsText:     "No rate limit windows returned for this account.",
	quotaRemainingSuffix:   " (left)",
	modelsBadgeUnloaded:    "Not loaded",
	modelsSrcLive:          "Live",
	modelsSrcCache:         "Cached",
	modelsBadgeFmt:         "%d models · %s",
	btnRefreshModels:       "Refresh models",
	modelsEmptyText:        "No models loaded yet. Click Refresh models to fetch the catalog from local codex app-server.",
	thinkingPrefix:         "Thinking: ",
	modelsMoreFmt:          "%d more models are available in the chat model picker.",
	fieldEffort:            "Default reasoning effort",
	tipEffort:              "Default reasoning tier for new Codex conversations",
	fieldFastMode:          "Fast mode",
	tipFastMode:            "Prefer serviceTier=fast; unsupported models fall back automatically",
	fieldAutoMarkRead:      "Auto-mark threads as read",
	tipAutoMarkRead:        "Acknowledge read state after turns finish so threads do not stay unread in Codex App",
	fieldOverridePath:      "codex executable override",
	phOverridePath:         "Leave blank to resolve from PATH (binary must be named codex)",
	tipOverridePath:        "Leave blank to resolve from PATH; changing restarts the shared server",
	fieldExtraArgs:         "Extra startup arguments",
	phExtraArgs:            "e.g. --profile work (supports quoted args)",
	tipExtraArgs:           "Safety flags such as -s / -a / --yolo cannot be overridden",
	btnSaveSettings:        "Save settings",
	optEffortAuto:          "Default",
	optEffortLow:           "Low",
	optEffortMedium:        "Medium",
	optEffortHigh:          "High",
	optEffortXHigh:         "Extra high",
	optEffortNone:          "Off",
	optEffortMinimal:       "Minimal",
	optEffortMax:           "Max",
	optEffortUltra:         "Ultra",
	diagCLIPath:            "codex path",
	diagCLIVersion:         "CLI version",
	diagUnknown:            "Unknown",
	diagAppServer:          "Shared app-server",
	diagActiveTurns:        "Active turns",
	diagUserAgent:          "Server identity",
	diagUninitialized:      "Not initialized",
	diagLoginTitle:         "Sign-in & troubleshooting",
	diagLoginTextFmt:       "For first-time setup or expired auth, run `%s` in a terminal. Saving path or extra argument changes restarts the shared server.",
	hostRunningPIDFmt:      "Running (PID %d)",
	hostRunning:            "Running",
	hostStarting:           "Starting",
	hostIdle:               "Idle",
}

func messagesFor(locale string) uiMessages {
	if pluginapi.NormalizeLocale(locale) == pluginapi.LocaleEn {
		return enMessages
	}
	return zhHansMessages
}
