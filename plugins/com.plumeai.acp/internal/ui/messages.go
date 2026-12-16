// messages.go 集中管理 com.plumeai.acp 5 槽位原生设置页与 Antigravity 配额表盘的双语界面词表。
package ui

import (
	"fmt"
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

type uiMessages struct {
	en bool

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
	groupModelsSuffix    string
	resetSoonText        string
	resetApproxPrefix    string

	settingsTitle          string
	settingsSubtitle       string
	cliMissingErr          string
	cliStatusErrTitle      string
	sshWarnTitle           string
	sshWarnLoginFmt        string
	authWarnTitle          string
	authWarnLoginFmt       string
	circuitTitle           string
	circuitSettingsDefault string
	btnRecheck             string
	btnRecheckTip          string
	kpiSlotsLabel          string
	kpiSlotsFmt            string
	kpiCLILabel            string
	kpiCLINotFound         string
	kpiCLIReady            string
	kpiCLIOld              string
	kpiCLITipFmt           string
	kpiQuotaLabel          string
	kpiQuotaUnqueried      string
	kpiQuotaManualOnly     string
	kpiQuotaBroken         string
	kpiModelsLabel         string
	kpiModelsUnprobed      string
	kpiModelsCache         string
	kpiModelsLive          string

	fieldAutoTitle         string
	optAutoTitleNative     string
	optAutoTitleDedicated  string
	tipAutoTitleNative     string
	tipAutoTitleDedicated  string
	fieldSSEStallEnabled   string
	tipSSEStallEnabled     string
	fieldSSEStallThreshold string
	tipSSEStallThreshold   string
	optSSEStallSec120      string
	optSSEStallSec180      string
	optSSEStallSec300      string
	optSSEStallSec600      string
	fieldSSEStallRetries   string
	tipSSEStallRetries     string
	optSSEStallRetry1      string
	optSSEStallRetry2      string
	optSSEStallRetry3      string
	fieldOverrideFmt       string
	phOverrideFmt          string
	tipOverridePath        string

	diagTitle          string
	diagSlotStatusFmt  string
	diagSlotMissing    string
	diagSlotReadyFmt   string
	diagSlotModelsFmt  string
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
	diagLoginText      string
	sshWarnFullFmt     string
}

var zhHansMessages = uiMessages{
	en:                     false,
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
	groupModelsSuffix:      " 模型",
	resetSoonText:          "即将重置",
	resetApproxPrefix:      "约 ",
	settingsTitle:          "ACP CLI 引擎",
	settingsSubtitle:       "可信直跑接入 Antigravity、Gemini CLI、OpenCode、Kiro CLI 与 Qwen Code",
	cliMissingErr:          "尚未在本机检测到可用的 ACP CLI，请安装任一受支持 CLI（agy / gemini / opencode / kiro-cli / qwen）并确认已加入 PATH，或在下方配置覆盖路径。",
	cliStatusErrTitle:      "CLI 状态异常",
	sshWarnTitle:           "SSH 远程会话提示",
	sshWarnLoginFmt:        "%s 请在对应终端执行 `%s`。",
	authWarnTitle:          "登录态诊断",
	authWarnLoginFmt:       "%s 请在终端完成对应 CLI 登录。",
	circuitTitle:           "配额查询已熔断",
	circuitSettingsDefault: "检测到 /usage 返回异常回合信息，已自动熔断禁用查询。",
	btnRecheck:             "重新检测",
	btnRecheckTip:          "重新检测全部 5 个 ACP CLI 槽位状态与版本",
	kpiSlotsLabel:          "已就绪槽位",
	kpiSlotsFmt:            "%d / %d",
	kpiCLILabel:            "Antigravity CLI",
	kpiCLINotFound:         "未检测到",
	kpiCLIReady:            "已就绪",
	kpiCLIOld:              "版本过低",
	kpiCLITipFmt:           "活跃连接 %d · 进行中回合 %d",
	kpiQuotaLabel:          "Antigravity 配额",
	kpiQuotaUnqueried:      "未查询",
	kpiQuotaManualOnly:     "启动与回合末按 5 分钟冷却自动刷新，也可手动立即查询",
	kpiQuotaBroken:         "已熔断",
	kpiModelsLabel:         "可用模型",
	kpiModelsUnprobed:      "尚未探测",
	kpiModelsCache:         "指纹缓存",
	kpiModelsLive:          "实时探测",
	fieldAutoTitle:         "首轮自动标题",
	optAutoTitleNative:     "仅原生标题（推荐）",
	optAutoTitleDedicated:  "独立隔离进程",
	tipAutoTitleNative:     "不另起并发进程，优先使用 Plume 全局标题模型或原生推送标题",
	tipAutoTitleDedicated:  "未配置全局标题模型时，对支持隔离单轮的引擎另起临时进程生成标题（Gemini/Qwen 跳过）",
	fieldSSEStallEnabled:   "Antigravity 上游静默自动恢复",
	tipSSEStallEnabled:     "默认关闭；开启后仅在无前台工具、无后台/周期任务且无待审批时，检测到上游 SSE 静默后自动恢复续跑",
	fieldSSEStallThreshold: "静默判定阈值",
	tipSSEStallThreshold:   "连续无真实流式输出的静默时长达到阈值后触发自动恢复（系统休眠唤醒自动重算基准）",
	optSSEStallSec120:      "120 秒",
	optSSEStallSec180:      "180 秒（推荐）",
	optSSEStallSec300:      "300 秒",
	optSSEStallSec600:      "600 秒",
	fieldSSEStallRetries:   "单回合最大自动恢复次数",
	tipSSEStallRetries:     "单回合耗尽恢复次数后将保留已输出内容并以 stalled 状态安全结束",
	optSSEStallRetry1:      "1 次",
	optSSEStallRetry2:      "2 次（推荐）",
	optSSEStallRetry3:      "3 次",
	fieldOverrideFmt:       "%s 路径覆盖（%s）",
	phOverrideFmt:          "留空则自动从系统 PATH 解析 %s",
	tipOverridePath:        "留空自动从 PATH 与常见目录解析，修改仅重启受影响的单一引擎进程池",
	diagTitle:              "5 槽位状态与诊断",
	diagSlotStatusFmt:      "%s（%s）",
	diagSlotMissing:        "未安装",
	diagSlotReadyFmt:       "已就绪 · %s",
	diagSlotModelsFmt:      "%d 模型",
	diagCLIPath:            "Antigravity 路径",
	diagCLIVersion:         "Antigravity 版本",
	diagVersionFmt:         "%s（最低要求 %s）",
	diagUnknown:            "未知",
	diagPlatform:           "运行平台与指纹",
	diagPool:               "共享常驻进程池",
	diagPoolFmt:            "活跃配置档 %d · 进行中回合 %d",
	diagCommands:           "斜杠命令",
	diagCommandsNone:       "无",
	diagCommandsSuffix:     "",
	diagLoginTitle:         "登录与鉴权说明",
	diagLoginText:          "Antigravity：`agy acp --login`；Gemini CLI：终端运行 `gemini` 后执行 `/auth`；OpenCode：`opencode auth login`；Kiro CLI：`kiro-cli login`；Qwen Code：终端运行 `qwen` 后执行 `/auth`。",
	sshWarnFullFmt:         "检测到 SSH 远程环境变量（%s）：远程主机与本机桌面登录凭证相互隔离，请在对应终端执行 `%s`。",
}

var enMessages = uiMessages{
	en:                     true,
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
	groupModelsSuffix:      " models",
	resetSoonText:          "Resets soon",
	resetApproxPrefix:      "",
	settingsTitle:          "ACP CLI Engines",
	settingsSubtitle:       "Trusted direct-execution ACP hub for Antigravity, Gemini CLI, OpenCode, Kiro CLI, and Qwen Code",
	cliMissingErr:          "No supported ACP CLI was detected on this machine. Install any of agy, gemini, opencode, kiro-cli, or qwen on PATH, or configure an override path below.",
	cliStatusErrTitle:      "CLI issue",
	sshWarnTitle:           "SSH session notice",
	sshWarnLoginFmt:        "%s Run `%s` in that terminal.",
	authWarnTitle:          "Authentication notice",
	authWarnLoginFmt:       "%s Sign in with the corresponding CLI in a terminal.",
	circuitTitle:           "Quota check paused",
	circuitSettingsDefault: "Detected unexpected turn metadata from /usage; automatic circuit breaker tripped.",
	btnRecheck:             "Recheck",
	btnRecheckTip:          "Recheck all five ACP CLI slots",
	kpiSlotsLabel:          "Ready slots",
	kpiSlotsFmt:            "%d / %d",
	kpiCLILabel:            "Antigravity CLI",
	kpiCLINotFound:         "Not found",
	kpiCLIReady:            "Ready",
	kpiCLIOld:              "Outdated",
	kpiCLITipFmt:           "Profiles %d · Turns %d",
	kpiQuotaLabel:          "Antigravity quota",
	kpiQuotaUnqueried:      "Not checked",
	kpiQuotaManualOnly:     "Auto-refreshes on mount and after turns (5m cooldown); manual refresh runs immediately",
	kpiQuotaBroken:         "Paused",
	kpiModelsLabel:         "Models",
	kpiModelsUnprobed:      "Not probed",
	kpiModelsCache:         "Cached",
	kpiModelsLive:          "Live",
	fieldAutoTitle:         "First-turn auto-title",
	optAutoTitleNative:     "Native only (recommended)",
	optAutoTitleDedicated:  "Dedicated isolated run",
	tipAutoTitleNative:     "Skip spawning a concurrent process; use Plume title model or native titles",
	tipAutoTitleDedicated:  "Spawn a temporary isolated process for supported engines when no global title model is set (skipped for Gemini/Qwen)",
	fieldSSEStallEnabled:   "Antigravity SSE stall auto-recovery",
	tipSSEStallEnabled:     "Off by default; recovers silent upstream SSE stalls only when no foreground tool, background/cron task, or pending approval is active",
	fieldSSEStallThreshold: "Stall quiet threshold",
	tipSSEStallThreshold:   "Duration without live stream activity before auto-recovery triggers (rebases automatically after sleep/wake)",
	optSSEStallSec120:      "120s",
	optSSEStallSec180:      "180s (recommended)",
	optSSEStallSec300:      "300s",
	optSSEStallSec600:      "600s",
	fieldSSEStallRetries:   "Max auto-recoveries per turn",
	tipSSEStallRetries:     "After exhausting retries, preserves streamed text and ends safely with stalled status",
	optSSEStallRetry1:      "1 attempt",
	optSSEStallRetry2:      "2 attempts (recommended)",
	optSSEStallRetry3:      "3 attempts",
	fieldOverrideFmt:       "%s override path (%s)",
	phOverrideFmt:          "Leave blank to resolve %s from PATH",
	tipOverridePath:        "Leave blank to resolve from PATH; changing restarts only that engine's process pool",
	diagTitle:              "Five-slot status & diagnostics",
	diagSlotStatusFmt:      "%s (%s)",
	diagSlotMissing:        "Not installed",
	diagSlotReadyFmt:       "Ready · %s",
	diagSlotModelsFmt:      "%d models",
	diagCLIPath:            "Antigravity path",
	diagCLIVersion:         "Antigravity version",
	diagVersionFmt:         "%s (min %s)",
	diagUnknown:            "Unknown",
	diagPlatform:           "Platform & fingerprint",
	diagPool:               "Shared process pools",
	diagPoolFmt:            "Active profiles %d · Active turns %d",
	diagCommands:           "Slash commands",
	diagCommandsNone:       "None",
	diagCommandsSuffix:     "",
	diagLoginTitle:         "Authentication guide",
	diagLoginText:          "Antigravity: `agy acp --login`; Gemini CLI: run `gemini` then `/auth`; OpenCode: `opencode auth login`; Kiro CLI: `kiro-cli login`; Qwen Code: run `qwen` then `/auth`.",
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
