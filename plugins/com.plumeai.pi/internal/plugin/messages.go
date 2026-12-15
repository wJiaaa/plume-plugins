// messages.go 集中管理 com.plumeai.pi 原生设置页与交互反馈的中英文双语词表。
package plugin

import "github.com/wJiaaa/plume/pkg/pluginapi"

type uiMessages struct {
	settingsSubtitle string
	btnRestartPool   string
	btnRestartTip    string
	btnRecheck       string
	tabPrefs         string
	tabDiagnostics   string
	btnSaveSettings  string

	kpiCLILabel      string
	kpiCLIFound      string
	kpiCLINotFound   string
	kpiPoolLabel     string
	kpiPoolValueFmt  string
	kpiPoolActiveTip string
	kpiPoolIdleTip   string
	kpiModelsLabel   string
	kpiModelsCache   string
	kpiModelsLive    string
	kpiModelsEmpty   string

	envErrTitle   string
	cliMissingErr string

	fieldThinking     string
	tipThinking       string
	optThinkAuto      string
	optThinkOff       string
	optThinkMinimal   string
	optThinkLow       string
	optThinkMedium    string
	optThinkHigh      string
	optThinkXHigh     string
	optThinkMax       string
	fieldSandbox      string
	tipSandbox        string
	optSandboxWS      string
	optSandboxNone    string
	fieldProjectTrust string
	tipProjectTrust   string
	optTrustNoApprove string
	optTrustSaved     string
	optTrustApprove   string
	fieldEnableBridge string
	tipEnableBridge   string
	fieldLoadUserExt  string
	tipLoadUserExt    string
	fieldOverridePath string
	phOverridePath    string
	tipOverridePath   string
	fieldExtraArgs    string
	phExtraArgs       string
	tipExtraArgs      string

	diagCLIPath      string
	diagCLIVersion   string
	diagActiveProcs  string
	diagActiveTurns  string
	diagBridgeStatus string
	diagBridgeReady  string
	diagBridgeOff    string
	diagBridgeErrFmt string
	diagUnknown      string
	diagLoginTitle   string
	diagLoginText    string

	msgValidationFailed string
	msgSaved            string
	msgSavedRestarting  string
	msgSavedRestarted   string
	msgSaveFailedFmt    string

	tabPackages             string
	pkgBadgeUnloaded        string
	pkgBadgeLoading         string
	pkgBadgeCountFmt        string
	pkgBadgeEmpty           string
	btnRefreshPackages      string
	btnRefreshingPackages   string
	btnUpdatePackages       string
	btnUpdatingPackages     string
	btnInstallPackage       string
	btnRemovePackage        string
	btnConfirmInstallPkg    string
	btnConfirmRemovePkg     string
	btnCancelPkgOp          string
	pkgScopeUser            string
	pkgScopeProject         string
	pkgScopeProjectReadOnly string
	pkgEmptyText            string
	pkgUnloadedText         string
	pkgMoreFmt              string
	pkgErrTitle             string
	pkgFeedbackOKTitle      string
	pkgFeedbackErrTitle     string
	fieldPkgSource          string
	phPkgSource             string
	tipPkgSource            string
	pkgConfirmInstallTitle  string
	pkgConfirmInstallFmt    string
	pkgConfirmRemoveTitle   string
	pkgConfirmRemoveFmt     string
	pkgOpBusy               string
	pkgInstallDoneFmt       string
	pkgInstallFailFmt       string
	pkgRemoveDoneFmt        string
	pkgRemoveFailFmt        string
	pkgUpdateDone           string
	pkgUpdateFailFmt        string
}

var zhMessages = uiMessages{
	settingsSubtitle: "通过本机 Pi Coding Agent 原生 RPC 与桥接扩展驱动多供应商编码对话",
	btnRestartPool:   "重启会话进程",
	btnRestartTip:    "重新探测本机 pi CLI 并优雅重启活跃的 Pi 会话进程",
	btnRecheck:       "重新检测 CLI",
	tabPrefs:         "运行偏好",
	tabDiagnostics:   "运行诊断",
	btnSaveSettings:  "保存设置",

	kpiCLILabel:      "Pi CLI",
	kpiCLIFound:      "已就绪",
	kpiCLINotFound:   "未检测到",
	kpiPoolLabel:     "会话进程",
	kpiPoolValueFmt:  "%d 运行中",
	kpiPoolActiveTip: "按会话复用的 Pi RPC 子进程，空闲 8 分钟自动回收",
	kpiPoolIdleTip:   "按需冷启动，当前无驻留子进程",
	kpiModelsLabel:   "可用模型",
	kpiModelsCache:   "命中本地目录缓存",
	kpiModelsLive:    "来自实时探测",
	kpiModelsEmpty:   "尚未加载或未配置供应商凭据",

	envErrTitle:   "环境状态异常",
	cliMissingErr: "未检测到本机 pi CLI，请先执行 npm install -g @earendil-works/pi-coding-agent 或在下方填写自定义路径。",

	fieldThinking:     "默认思考强度",
	tipThinking:       "未在对话页指定思考强度时的默认推理级别（auto 沿用模型默认）",
	optThinkAuto:      "跟随模型默认 (auto)",
	optThinkOff:       "关闭 (off)",
	optThinkMinimal:   "极简 (minimal)",
	optThinkLow:       "低 (low)",
	optThinkMedium:    "中 (medium)",
	optThinkHigh:      "高 (high)",
	optThinkXHigh:     "超高 (xhigh)",
	optThinkMax:       "最大 (max)",
	fieldSandbox:      "子进程沙箱模式",
	tipSandbox:        "workspace-write 仅允许写入当前工作区与 ~/.pi/agent；none 关闭外层 OS 沙箱",
	optSandboxWS:      "工作区写保护 (workspace-write)",
	optSandboxNone:    "无外层沙箱 (none)",
	fieldProjectTrust: "项目本地资源策略",
	tipProjectTrust:   "控制是否加载工作区 .pi/ 下的项目扩展、技能与 MCP 配置（默认保守跳过未授权项目脚本）",
	optTrustNoApprove: "默认忽略未信任项目资源 (--no-approve)",
	optTrustSaved:     "沿用 Pi 已保存的信任配置",
	optTrustApprove:   "自动信任当前工作区资源 (--approve)",
	fieldEnableBridge: "启用 Plume 桥接扩展",
	tipEnableBridge:   "注入内置桥接扩展以启用逐工具原生审批卡、动态 MCP 工具桥、文件 Diff 与原地回退",
	fieldLoadUserExt:  "加载用户 Pi 扩展",
	tipLoadUserExt:    "保留 ~/.pi/agent 下的用户全局扩展与已安装包；关闭时仅加载内置桥接与 MCP，便于排查扩展冲突",
	fieldOverridePath: "自定义 pi 路径",
	phOverridePath:    "留空自动从 PATH 与常见 Node/Homebrew 目录探测",
	tipOverridePath:   "填写本机 pi 可执行文件的绝对路径以覆盖自动探测",
	fieldExtraArgs:    "附加启动参数",
	phExtraArgs:       "例如 --offline 或 --models anthropic/*",
	tipExtraArgs:      "透传给 pi --mode rpc 的额外安全参数（危险或冲突参数将被自动过滤）",

	diagCLIPath:      "CLI 路径",
	diagCLIVersion:   "CLI 版本",
	diagActiveProcs:  "活跃 Pi 进程数",
	diagActiveTurns:  "运行中回合数",
	diagBridgeStatus: "桥接扩展状态",
	diagBridgeReady:  "已就绪",
	diagBridgeOff:    "已停用（纯 RPC 模式）",
	diagBridgeErrFmt: "降级为纯 RPC：%s",
	diagUnknown:      "未知",
	diagLoginTitle:   "配置多供应商模型凭据",
	diagLoginText:    "请在终端运行 `pi auth login <provider>`（例如 `pi auth login anthropic`）或配置对应环境变量，完成后点击上方刷新模型。",

	msgValidationFailed: "配置校验未通过，请修正标红项后再保存。",
	msgSaved:            "设置已保存。",
	msgSavedRestarting:  "设置已保存，正在后台重启活跃 Pi 会话进程…",
	msgSavedRestarted:   "设置已保存并已重置 Pi 会话进程。",
	msgSaveFailedFmt:    "保存设置失败：%s",

	tabPackages:             "Pi 第三方包管理",
	pkgBadgeUnloaded:        "未探测",
	pkgBadgeLoading:         "正在读取包列表…",
	pkgBadgeCountFmt:        "已安装 %d 个包",
	pkgBadgeEmpty:           "暂无第三方包",
	btnRefreshPackages:      "刷新包列表",
	btnRefreshingPackages:   "读取中…",
	btnUpdatePackages:       "全部更新",
	btnUpdatingPackages:     "更新中…",
	btnInstallPackage:       "安装包",
	btnRemovePackage:        "移除",
	btnConfirmInstallPkg:    "确认安装",
	btnConfirmRemovePkg:     "确认移除",
	btnCancelPkgOp:          "取消",
	pkgScopeUser:            "用户级",
	pkgScopeProject:         "项目级",
	pkgScopeProjectReadOnly: "项目级（只读）",
	pkgEmptyText:            "当前未检测到已安装的用户级 Pi 包。可在下方输入 npm:、git:、https:// 或本地路径安装。",
	pkgUnloadedText:         "点击「刷新包列表」以读取本机已安装的 Pi 第三方扩展与主题包。",
	pkgMoreFmt:              "另有 %d 个已安装包未展开，可在终端运行 `pi list` 查看完整列表。",
	pkgErrTitle:             "读取 Pi 包列表失败",
	pkgFeedbackOKTitle:      "Pi 包变更已完成",
	pkgFeedbackErrTitle:     "Pi 包操作失败",
	fieldPkgSource:          "安装新包来源",
	phPkgSource:             "npm:@scope/pi-ext、git:github.com/user/repo 或 /path/to/ext",
	tipPkgSource:            "支持 npm:<pkg>、git:<repo>、https://、ssh:// 或本地路径；安装包将自动回收并重建活跃 Pi 会话以生效",
	pkgConfirmInstallTitle:  "确认安装第三方 Pi 包",
	pkgConfirmInstallFmt:    "即将执行 `pi install %s --no-approve`。第三方 Pi 包的扩展脚本会在本机 Pi 进程中执行并写入 ~/.pi/agent，请确认来源可信。",
	pkgConfirmRemoveTitle:   "确认移除 Pi 包",
	pkgConfirmRemoveFmt:     "即将执行 `pi remove %s --no-approve`，并回收活跃 Pi 会话进程以卸载对应扩展。",
	pkgOpBusy:               "已有包管理操作正在后台执行，请稍候完成。",
	pkgInstallDoneFmt:       "已安装包 %s，并已重置 Pi 会话进程与模型缓存。",
	pkgInstallFailFmt:       "安装包 %s 失败：%s",
	pkgRemoveDoneFmt:        "已移除包 %s，并已重置 Pi 会话进程与模型缓存。",
	pkgRemoveFailFmt:        "移除包 %s 失败：%s",
	pkgUpdateDone:           "已完成全部 Pi 扩展包更新，并已重置会话进程与模型缓存。",
	pkgUpdateFailFmt:        "更新 Pi 扩展包失败：%s",
}

var enMessages = uiMessages{
	settingsSubtitle: "Run multi-provider coding sessions via local Pi Coding Agent RPC and bridge extension",
	btnRestartPool:   "Restart Sessions",
	btnRestartTip:    "Re-probe local pi CLI and gracefully recycle active Pi session processes",
	btnRecheck:       "Recheck CLI",
	tabPrefs:         "Preferences",
	tabDiagnostics:   "Diagnostics",
	btnSaveSettings:  "Save Settings",

	kpiCLILabel:      "Pi CLI",
	kpiCLIFound:      "Ready",
	kpiCLINotFound:   "Not Found",
	kpiPoolLabel:     "Sessions",
	kpiPoolValueFmt:  "%d active",
	kpiPoolActiveTip: "Per-session Pi RPC processes; idle processes retire after 8 minutes",
	kpiPoolIdleTip:   "On-demand cold start; no active background processes",
	kpiModelsLabel:   "Models",
	kpiModelsCache:   "Loaded from local catalog cache",
	kpiModelsLive:    "Loaded from live probe",
	kpiModelsEmpty:   "Not loaded yet or no provider credentials configured",

	envErrTitle:   "Environment Issue",
	cliMissingErr: "Local pi CLI not found. Install @earendil-works/pi-coding-agent or specify a custom binary path below.",

	fieldThinking:     "Default Thinking Level",
	tipThinking:       "Fallback reasoning effort when not explicitly selected per turn (auto uses model default)",
	optThinkAuto:      "Model default (auto)",
	optThinkOff:       "Off",
	optThinkMinimal:   "Minimal",
	optThinkLow:       "Low",
	optThinkMedium:    "Medium",
	optThinkHigh:      "High",
	optThinkXHigh:     "XHigh",
	optThinkMax:       "Max",
	fieldSandbox:      "Subprocess Sandbox Mode",
	tipSandbox:        "workspace-write restricts writes to current workspace and ~/.pi/agent; none disables outer OS sandbox",
	optSandboxWS:      "Workspace Write Guard (workspace-write)",
	optSandboxNone:    "No Outer Sandbox (none)",
	fieldProjectTrust: "Project Local Resources Policy",
	tipProjectTrust:   "Controls whether workspace .pi/ extensions, skills, and MCP configs load automatically",
	optTrustNoApprove: "Skip untrusted project resources (--no-approve)",
	optTrustSaved:     "Follow saved Pi trust decisions",
	optTrustApprove:   "Auto-trust workspace resources (--approve)",
	fieldEnableBridge: "Enable Plume Bridge Extension",
	tipEnableBridge:   "Loads embedded bridge for per-tool approvals, dynamic MCP bridge, file diffs, and tree revert",
	fieldLoadUserExt:  "Load User Pi Extensions",
	tipLoadUserExt:    "Keep global extensions and packages under ~/.pi/agent; turn off to load only Plume bridge and built-in MCP for troubleshooting",
	fieldOverridePath: "Custom pi Binary Path",
	phOverridePath:    "Leave blank to auto-detect from PATH and common Node/Homebrew locations",
	tipOverridePath:   "Absolute path to local pi binary overriding auto-detection",
	fieldExtraArgs:    "Extra CLI Arguments",
	phExtraArgs:       "e.g. --offline or --models anthropic/*",
	tipExtraArgs:      "Additional safe arguments forwarded to pi --mode rpc (conflicting or unsafe flags are stripped)",

	diagCLIPath:      "CLI Path",
	diagCLIVersion:   "CLI Version",
	diagActiveProcs:  "Active Pi Processes",
	diagActiveTurns:  "Active Turns",
	diagBridgeStatus: "Bridge Extension",
	diagBridgeReady:  "Ready",
	diagBridgeOff:    "Disabled (plain RPC)",
	diagBridgeErrFmt: "Fallback to plain RPC: %s",
	diagUnknown:      "Unknown",
	diagLoginTitle:   "Configure Model Provider Credentials",
	diagLoginText:    "Run `pi auth login <provider>` (e.g. `pi auth login anthropic`) in a terminal or configure provider API key env vars, then click Refresh Models above.",

	msgValidationFailed: "Validation failed. Please fix the highlighted fields and try again.",
	msgSaved:            "Settings saved.",
	msgSavedRestarting:  "Settings saved; recycling active Pi session processes in background...",
	msgSavedRestarted:   "Settings saved and Pi session pool reset.",
	msgSaveFailedFmt:    "Failed to save settings: %s",

	tabPackages:             "Pi Packages",
	pkgBadgeUnloaded:        "Not Probed",
	pkgBadgeLoading:         "Loading packages...",
	pkgBadgeCountFmt:        "%d installed",
	pkgBadgeEmpty:           "No packages",
	btnRefreshPackages:      "Refresh Packages",
	btnRefreshingPackages:   "Refreshing...",
	btnUpdatePackages:       "Update All",
	btnUpdatingPackages:     "Updating...",
	btnInstallPackage:       "Install Package",
	btnRemovePackage:        "Remove",
	btnConfirmInstallPkg:    "Confirm Install",
	btnConfirmRemovePkg:     "Confirm Remove",
	btnCancelPkgOp:          "Cancel",
	pkgScopeUser:            "user",
	pkgScopeProject:         "project",
	pkgScopeProjectReadOnly: "project (read-only)",
	pkgEmptyText:            "No user-scoped Pi packages detected. Enter an npm:, git:, https://, or local path below to install.",
	pkgUnloadedText:         "Click Refresh Packages to inspect locally installed Pi extensions and packages.",
	pkgMoreFmt:              "%d more installed package(s) not shown; run `pi list` in a terminal to see all.",
	pkgErrTitle:             "Failed to List Pi Packages",
	pkgFeedbackOKTitle:      "Pi Packages Updated",
	pkgFeedbackErrTitle:     "Pi Package Operation Failed",
	fieldPkgSource:          "Install Package Source",
	phPkgSource:             "npm:@scope/pi-ext, git:github.com/user/repo, or /path/to/ext",
	tipPkgSource:            "Supports npm:<pkg>, git:<repo>, https://, ssh://, or local paths; active Pi sessions recycle after changes",
	pkgConfirmInstallTitle:  "Confirm Third-Party Pi Package Install",
	pkgConfirmInstallFmt:    "About to run `pi install %s --no-approve`. Third-party Pi extensions execute locally inside Pi and write to ~/.pi/agent. Proceed only if you trust the source.",
	pkgConfirmRemoveTitle:   "Confirm Pi Package Removal",
	pkgConfirmRemoveFmt:     "About to run `pi remove %s --no-approve` and recycle active Pi sessions to unload its extensions.",
	pkgOpBusy:               "Another package operation is already running; please wait for it to finish.",
	pkgInstallDoneFmt:       "Installed package %s and recycled Pi sessions and model cache.",
	pkgInstallFailFmt:       "Failed to install package %s: %s",
	pkgRemoveDoneFmt:        "Removed package %s and recycled Pi sessions and model cache.",
	pkgRemoveFailFmt:        "Failed to remove package %s: %s",
	pkgUpdateDone:           "Updated Pi extension packages and recycled Pi sessions and model cache.",
	pkgUpdateFailFmt:        "Failed to update Pi extension packages: %s",
}

func messagesFor(locale string) uiMessages {
	if pluginapi.NormalizeLocale(locale) == pluginapi.LocaleEn {
		return enMessages
	}
	return zhMessages
}
