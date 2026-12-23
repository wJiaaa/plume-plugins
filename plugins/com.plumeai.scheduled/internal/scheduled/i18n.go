// i18n.go 集中管理 com.plumeai.scheduled 插件面向用户的中英双语文案词表与格式化辅助。
package scheduled

import (
	"fmt"
	"strings"
)

type scheduledTexts struct {
	pluginName         string
	alertTitle         string
	cmdOpenTitle       string
	cmdOpenDescEmpty   string
	cmdCheckTitle      string
	cmdCheckDesc       string
	settingsTotal      string
	settingsEnabled    string
	settingsUnseen     string
	policyTitle        string
	policyDesc         string
	openPageBtn        string
	checkNowBtn        string
	lookBtn            string
	dismissBtn         string
	notifyFailedTitle  string
	notifyChecked      string
	notifyOpenPageHint string
	unknownError       string
	english            bool
}

func textsForLocale(locale string) scheduledTexts {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(locale)), "en") {
		return scheduledTexts{
			pluginName:         "Scheduled Tasks",
			alertTitle:         "Scheduled Status",
			cmdOpenTitle:       "Scheduled Tasks",
			cmdOpenDescEmpty:   "Open the scheduled tasks management page",
			cmdCheckTitle:      "Check Scheduled Tasks Now",
			cmdCheckDesc:       "Reconcile scheduled task states and alarms",
			settingsTotal:      "Total tasks",
			settingsEnabled:    "Enabled",
			settingsUnseen:     "Unseen failures",
			policyTitle:        "Scheduling & Catch-up Policy",
			policyDesc:         "Driven by host alarms (onDemand, zero idle process). Catches up missed enabled tasks once after launch, skips overlapping runs while the previous session is active.",
			openPageBtn:        "Open Scheduled Tasks",
			checkNowBtn:        "Sync Status Now",
			lookBtn:            "View",
			dismissBtn:         "Got it",
			notifyFailedTitle:  "Scheduled task failed",
			notifyChecked:      "Scheduled tasks synced.",
			notifyOpenPageHint: "Opened Scheduled Tasks page.",
			unknownError:       "unknown error",
			english:            true,
		}
	}
	return scheduledTexts{
		pluginName:         "定时任务",
		alertTitle:         "定时任务状态",
		cmdOpenTitle:       "定时任务",
		cmdOpenDescEmpty:   "打开定时任务独立管理页",
		cmdCheckTitle:      "立即同步定时任务",
		cmdCheckDesc:       "对账并刷新全部定时任务状态与闹钟",
		settingsTotal:      "任务总数",
		settingsEnabled:    "已启用",
		settingsUnseen:     "未看失败",
		policyTitle:        "调度与补跑策略",
		policyDesc:         "基于宿主通用闹钟按需唤醒（平时零常驻进程）；关闭期间错过周期的启用任务启动后仅补跑一次，上次会话仍在执行时自动跳过不叠跑。",
		openPageBtn:        "打开定时任务",
		checkNowBtn:        "立即同步状态",
		lookBtn:            "查看",
		dismissBtn:         "知道了",
		notifyFailedTitle:  "定时任务失败",
		notifyChecked:      "已完成定时任务状态对账。",
		notifyOpenPageHint: "已打开定时任务页面。",
		unknownError:       "未知错误",
		english:            false,
	}
}

func (t scheduledTexts) formatFailureLine(task Task) string {
	name := sanitizeSingleLine(task.Name, 64)
	if name == "" {
		name = sanitizeSingleLine(task.ID, 64)
	}
	reason := sanitizeSingleLine(task.LastError, 160)
	if reason == "" {
		reason = t.unknownError
	}
	var line string
	if strings.TrimSpace(task.LastSessionID) == "" {
		if t.english {
			line = fmt.Sprintf("Scheduled task %q could not start: %s", name, reason)
		} else {
			line = fmt.Sprintf("定时任务「%s」无法启动：%s", name, reason)
		}
	} else {
		if t.english {
			line = fmt.Sprintf("Scheduled task %q failed: %s", name, reason)
		} else {
			line = fmt.Sprintf("定时任务「%s」失败：%s", name, reason)
		}
	}
	return truncateRunes(line, maxAlertSummaryRunes)
}

func (t scheduledTexts) formatExtraFailures(summary string, extra int) string {
	if t.english {
		return truncateRunes(fmt.Sprintf("%s (+%d more)", summary, extra), maxAlertSummaryRunes)
	}
	return truncateRunes(fmt.Sprintf("%s（另有 %d 条失败）", summary, extra), maxAlertSummaryRunes)
}

func (t scheduledTexts) cmdOpenDesc(total, enabled, unseen int) string {
	if total == 0 {
		return t.cmdOpenDescEmpty
	}
	if t.english {
		if unseen > 0 {
			return fmt.Sprintf("%d tasks (%d enabled, %d failed)", total, enabled, unseen)
		}
		return fmt.Sprintf("%d tasks (%d enabled)", total, enabled)
	}
	if unseen > 0 {
		return fmt.Sprintf("共 %d 条（%d 启用，%d 未看失败）", total, enabled, unseen)
	}
	return fmt.Sprintf("共 %d 条（%d 启用）", total, enabled)
}

type pageTexts struct {
	newTaskName         string
	samplePrompt        string
	paused              string
	never               string
	errNameRequired     string
	errPromptRequired   string
	errDailyTime        string
	errInterval         string
	errSessionMissing   string
	toastAlreadyRunning string
	toastRunFailed      string
	notifyFailedStatus  string
	english             bool
}

func pageTextsForLocale(locale string) pageTexts {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(locale)), "en") {
		return pageTexts{
			newTaskName:         "New task",
			samplePrompt:        "Look over the uncommitted changes and tell me what is wrong with them.",
			paused:              "Paused",
			never:               "Never",
			errNameRequired:     "Task name is required.",
			errPromptRequired:   "Task prompt is required.",
			errDailyTime:        "Time of day must be 24-hour HH:MM (00:00–23:59).",
			errInterval:         "Interval minutes must be an integer between 1 and 1440.",
			errSessionMissing:   "The run session no longer exists and cannot be opened.",
			toastAlreadyRunning: "Previous run is still active; overlapping execution skipped.",
			toastRunFailed:      "Failed to start scheduled task: ",
			notifyFailedStatus:  "Failed",
			english:             true,
		}
	}
	return pageTexts{
		newTaskName:         "新任务",
		samplePrompt:        "检查一下未提交的改动，指出其中的问题。",
		paused:              "已停用",
		never:               "从未",
		errNameRequired:     "请填写任务名称。",
		errPromptRequired:   "请填写任务提示词。",
		errDailyTime:        "每日运行时间必须为 24 小时制 HH:MM（00:00–23:59）。",
		errInterval:         "间隔分钟数必须为 1 至 1440 的整数。",
		errSessionMissing:   "该执行会话已不存在或已被删除，无法跳转。",
		toastAlreadyRunning: "上次触发的会话仍在运行，已跳过重叠执行。",
		toastRunFailed:      "定时任务启动失败：",
		notifyFailedStatus:  "失败",
		english:             false,
	}
}
