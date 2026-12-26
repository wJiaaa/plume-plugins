// ui_messages.go 集中管理 pkg/acpruntime 单引擎原生设置页的双语界面词表（简体中文/英文）。
package acpruntime

import (
	"fmt"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

type uiMessages struct {
	en bool

	settingsSubtitleFmt string
	cliMissingErrFmt    string
	cliStatusErrTitle   string
	sshWarnTitle        string
	sshWarnLoginFmt     string
	sshWarnFullFmt      string
	sshWarnGenericFmt   string
	authWarnTitle       string
	btnRecheck          string
	btnRecheckTipFmt    string
	kpiCLILabelFmt      string
	kpiCLINotFound      string
	kpiCLIReady         string
	kpiCLIOld           string
	kpiCLITipFmt        string
	kpiModelsLabel      string
	kpiModelsUnprobed   string
	kpiModelsCache      string
	kpiModelsLive       string

	fieldAutoTitle            string
	optAutoTitleNative        string
	optAutoTitleDedicated     string
	tipAutoTitleNative        string
	tipAutoTitleDedicated     string
	fieldDisconnectEnabled    string
	tipDisconnectEnabled      string
	fieldDisconnectMaxRetries string
	tipDisconnectMaxRetries   string
	fieldSSEStallEnabled      string
	tipSSEStallEnabled        string
	fieldSSEStallThreshold    string
	tipSSEStallThreshold      string
	optSSEStallSec120         string
	optSSEStallSec180         string
	optSSEStallSec300         string
	optSSEStallSec600         string
	fieldSSEStallRetries      string
	tipSSEStallRetries        string
	optSSEStallRetry1         string
	optSSEStallRetry2         string
	optSSEStallRetry3         string
	optRetry4                 string
	optRetry5                 string
	fieldAutoCompactEnabled   string
	tipAutoCompactEnabled     string
	fieldAutoCompactThreshold string
	tipAutoCompactThreshold   string
	optAutoCompactPct75       string
	optAutoCompactPct80       string
	optAutoCompactPct85       string
	optAutoCompactPct90       string
	optAutoCompactPct95       string
	fieldOverrideFmt          string
	phOverrideFmt             string
	tipOverridePath           string

	diagTitle            string
	diagCLIPathFmt       string
	diagCLIVersionFmt    string
	diagVersionMinFmt    string
	diagUnknown          string
	diagPlatform         string
	diagPool             string
	diagPoolFmt          string
	diagCommands         string
	diagCommandsNone     string
	diagLoginTitle       string
	diagLoginFallbackFmt string
}

var zhHansUIMessages = uiMessages{
	en:                        false,
	settingsSubtitleFmt:       "可信直跑接入 %s（ACP 协议）",
	cliMissingErrFmt:          "尚未在本机检测到可用的 %s（%s），请安装并确认已加入 PATH，或在下方配置覆盖路径。",
	cliStatusErrTitle:         "CLI 状态异常",
	sshWarnTitle:              "SSH 远程会话提示",
	sshWarnLoginFmt:           "%s 请在对应终端执行 `%s`。",
	sshWarnFullFmt:            "检测到 SSH 远程环境变量（%s）：远程主机与本机桌面登录凭证相互隔离，请在对应终端执行 `%s`。",
	sshWarnGenericFmt:         "检测到 SSH 远程环境变量（%s）：远程主机与本机桌面登录凭证相互隔离，请在对应终端完成 CLI 登录。",
	authWarnTitle:             "登录态诊断",
	btnRecheck:                "重新检测",
	btnRecheckTipFmt:          "重新检测 %s CLI 状态与版本",
	kpiCLILabelFmt:            "%s CLI",
	kpiCLINotFound:            "未检测到",
	kpiCLIReady:               "已就绪",
	kpiCLIOld:                 "版本过低",
	kpiCLITipFmt:              "活跃连接 %d · 进行中回合 %d",
	kpiModelsLabel:            "可用模型",
	kpiModelsUnprobed:         "尚未探测",
	kpiModelsCache:            "指纹缓存",
	kpiModelsLive:             "实时探测",
	fieldAutoTitle:            "首轮自动标题",
	optAutoTitleNative:        "仅原生标题（推荐）",
	optAutoTitleDedicated:     "独立隔离进程",
	tipAutoTitleNative:        "不另起并发进程，优先使用 Plume 全局标题模型或原生推送标题",
	tipAutoTitleDedicated:     "未配置全局标题模型时，另起临时隔离进程生成首轮标题",
	fieldDisconnectEnabled:    "回合中断连自动续连",
	tipDisconnectEnabled:      "默认开启；回合进行中若底层进程意外退出或连接断开，自动重拉进程并按原会话 ID 恢复续跑（不会静默新开空会话；遇到待审批/提问或共享进程有其他活跃会话时自动交回用户）",
	fieldDisconnectMaxRetries: "单回合断连最大自动续连次数",
	tipDisconnectMaxRetries:   "单回合耗尽自动续连次数后将保留已输出内容并交回用户手动点击「继续」",
	fieldSSEStallEnabled:      "上游静默自动恢复",
	tipSSEStallEnabled:        "默认关闭；开启后仅在无前台工具、无后台/周期任务且无待审批时，检测到上游 SSE 静默后自动恢复续跑",
	fieldSSEStallThreshold:    "静默判定阈值",
	tipSSEStallThreshold:      "连续无真实流式输出的静默时长达到阈值后触发自动恢复（系统休眠唤醒自动重算基准）",
	optSSEStallSec120:         "120 秒",
	optSSEStallSec180:         "180 秒（推荐）",
	optSSEStallSec300:         "300 秒",
	optSSEStallSec600:         "600 秒",
	fieldSSEStallRetries:      "单回合最大自动恢复次数",
	tipSSEStallRetries:        "单回合耗尽恢复次数后将保留已输出内容并以 stalled 状态安全结束",
	optSSEStallRetry1:         "1 次",
	optSSEStallRetry2:         "2 次（推荐）",
	optSSEStallRetry3:         "3 次",
	optRetry4:                 "4 次",
	optRetry5:                 "5 次",
	fieldAutoCompactEnabled:   "高水位主动代压上下文",
	tipAutoCompactEnabled:     "默认关闭；开启后当已复用会话的上下文占用达到阈值时，在下一轮消息发送前自动执行一次原生压缩",
	fieldAutoCompactThreshold: "主动代压触发阈值",
	tipAutoCompactThreshold:   "上下文峰值占用达到窗口的该百分比后触发回合前自动压缩",
	optAutoCompactPct75:       "75%",
	optAutoCompactPct80:       "80%",
	optAutoCompactPct85:       "85%",
	optAutoCompactPct90:       "90%（推荐）",
	optAutoCompactPct95:       "95%",
	fieldOverrideFmt:          "CLI 路径覆盖（%s）",
	phOverrideFmt:             "留空则自动从系统 PATH 解析 %s",
	tipOverridePath:           "留空自动从 PATH 与常见目录解析，修改后将自动重启本引擎常驻进程池",
	diagTitle:                 "环境与运行诊断",
	diagCLIPathFmt:            "%s 路径",
	diagCLIVersionFmt:         "%s 版本",
	diagVersionMinFmt:         "%s（最低要求 %s）",
	diagUnknown:               "未知",
	diagPlatform:              "运行平台与指纹",
	diagPool:                  "共享常驻进程池",
	diagPoolFmt:               "活跃配置档 %d · 进行中回合 %d",
	diagCommands:              "斜杠命令",
	diagCommandsNone:          "无",
	diagLoginTitle:            "登录与鉴权说明",
	diagLoginFallbackFmt:      "请在终端完成 %s 登录认证后返回重试。",
}

var enUIMessages = uiMessages{
	en:                        true,
	settingsSubtitleFmt:       "Trusted direct-execution %s integration via ACP",
	cliMissingErrFmt:          "%s (%s) was not detected on this machine. Install it on PATH or configure an override path below.",
	cliStatusErrTitle:         "CLI issue",
	sshWarnTitle:              "SSH session notice",
	sshWarnLoginFmt:           "%s Run `%s` in that terminal.",
	sshWarnFullFmt:            "SSH environment detected (%s): remote and desktop credentials are isolated. Run `%s` in the target terminal.",
	sshWarnGenericFmt:         "SSH environment detected (%s): remote and desktop credentials are isolated. Sign in with the CLI in the target terminal.",
	authWarnTitle:             "Authentication notice",
	btnRecheck:                "Recheck",
	btnRecheckTipFmt:          "Recheck %s CLI status and version",
	kpiCLILabelFmt:            "%s CLI",
	kpiCLINotFound:            "Not found",
	kpiCLIReady:               "Ready",
	kpiCLIOld:                 "Outdated",
	kpiCLITipFmt:              "Profiles %d · Turns %d",
	kpiModelsLabel:            "Models",
	kpiModelsUnprobed:         "Not probed",
	kpiModelsCache:            "Cached",
	kpiModelsLive:             "Live",
	fieldAutoTitle:            "First-turn auto-title",
	optAutoTitleNative:        "Native only (recommended)",
	optAutoTitleDedicated:     "Dedicated isolated run",
	tipAutoTitleNative:        "Skip spawning a concurrent process; use Plume title model or native titles",
	tipAutoTitleDedicated:     "Spawn a temporary isolated process to generate the title when no global title model is set",
	fieldDisconnectEnabled:    "Mid-turn disconnect auto-reconnect",
	tipDisconnectEnabled:      "Enabled by default; automatically respawns and resumes the original ACP session on unexpected mid-turn disconnects (never falls back to a blank session; yields to the user on pending approvals or shared-process conflicts)",
	fieldDisconnectMaxRetries: "Max disconnect auto-reconnects per turn",
	tipDisconnectMaxRetries:   "After exhausting retries, preserves streamed output so you can resume manually via Continue",
	fieldSSEStallEnabled:      "SSE stall auto-recovery",
	tipSSEStallEnabled:        "Off by default; recovers silent upstream SSE stalls only when no foreground tool, background/cron task, or pending approval is active",
	fieldSSEStallThreshold:    "Stall quiet threshold",
	tipSSEStallThreshold:      "Duration without live stream activity before auto-recovery triggers (rebases automatically after sleep/wake)",
	optSSEStallSec120:         "120s",
	optSSEStallSec180:         "180s (recommended)",
	optSSEStallSec300:         "300s",
	optSSEStallSec600:         "600s",
	fieldSSEStallRetries:      "Max auto-recoveries per turn",
	tipSSEStallRetries:        "After exhausting retries, preserves streamed text and ends safely with stalled status",
	optSSEStallRetry1:         "1 attempt",
	optSSEStallRetry2:         "2 attempts (recommended)",
	optSSEStallRetry3:         "3 attempts",
	optRetry4:                 "4 attempts",
	optRetry5:                 "5 attempts",
	fieldAutoCompactEnabled:   "Proactive context auto-compaction",
	tipAutoCompactEnabled:     "Off by default; when enabled, automatically compacts a reused session before the next turn once context usage reaches the threshold",
	fieldAutoCompactThreshold: "Auto-compaction threshold",
	tipAutoCompactThreshold:   "Trigger pre-turn compaction once peak context usage reaches this share of the model window",
	optAutoCompactPct75:       "75%",
	optAutoCompactPct80:       "80%",
	optAutoCompactPct85:       "85%",
	optAutoCompactPct90:       "90% (recommended)",
	optAutoCompactPct95:       "95%",
	fieldOverrideFmt:          "CLI override path (%s)",
	phOverrideFmt:             "Leave blank to resolve %s from PATH",
	tipOverridePath:           "Leave blank to resolve from PATH; changing restarts this engine's process pool",
	diagTitle:                 "Environment & diagnostics",
	diagCLIPathFmt:            "%s path",
	diagCLIVersionFmt:         "%s version",
	diagVersionMinFmt:         "%s (min %s)",
	diagUnknown:               "Unknown",
	diagPlatform:              "Platform & fingerprint",
	diagPool:                  "Shared process pool",
	diagPoolFmt:               "Active profiles %d · Active turns %d",
	diagCommands:              "Slash commands",
	diagCommandsNone:          "None",
	diagLoginTitle:            "Authentication guide",
	diagLoginFallbackFmt:      "Authenticate %s in your terminal and retry.",
}

func uiMessagesFor(locale string) uiMessages {
	if pluginapi.NormalizeLocale(locale) == pluginapi.LocaleEn {
		return enUIMessages
	}
	return zhHansUIMessages
}

// FormatSSHWarning 返回按界面语言本地化的 SSH 远程环境登录隔离提示。
func FormatSSHWarning(locale, sshEnvVar, loginCmd string) string {
	t := strings.TrimSpace(sshEnvVar)
	if t == "" {
		return ""
	}
	m := uiMessagesFor(locale)
	cmd := strings.TrimSpace(loginCmd)
	if cmd != "" {
		return fmt.Sprintf(m.sshWarnFullFmt, t, cmd)
	}
	return fmt.Sprintf(m.sshWarnGenericFmt, t)
}
