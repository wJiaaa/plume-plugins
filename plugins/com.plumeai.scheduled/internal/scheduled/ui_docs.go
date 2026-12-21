// ui_docs.go 构造定时任务市场插件的双语文案、斜杠命令声明、输入框上方失败提醒槽位（composer_above）
// 与原生插件设置概览卡（native_settings）声明式文档。
package scheduled

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	cmdOpenPage = "scheduled"
	cmdCheckDue = "scheduled-check"

	actionAlertLook      = "look"
	actionAlertDismiss   = "dismiss"
	actionOpenPage       = "open_page"
	actionCheckDue       = "check_due"
	notifActionFocusTask = "focus_task"

	maxAlertSummaryRunes = 240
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

func buildCommandDecls(locale string, tasks []Task) []pluginapi.CommandDecl {
	t := textsForLocale(locale)
	enabled, unseen := 0, 0
	for _, item := range tasks {
		if item.Enabled {
			enabled++
		}
		if item.UnseenFailure {
			unseen++
		}
	}
	return []pluginapi.CommandDecl{
		{
			Name:        cmdOpenPage,
			Prefix:      "/",
			Title:       t.cmdOpenTitle,
			Description: t.cmdOpenDesc(len(tasks), enabled, unseen),
		},
		{
			Name:        cmdCheckDue,
			Prefix:      "/",
			Title:       t.cmdCheckTitle,
			Description: t.cmdCheckDesc,
		},
	}
}

func buildAlertDocument(locale string, tasks []Task) uischema.Document {
	t := textsForLocale(locale)
	var unseen []Task
	for _, item := range tasks {
		if item.UnseenFailure {
			unseen = append(unseen, item)
		}
	}
	if len(unseen) == 0 {
		return uischema.Document{
			SchemaVersion: uischema.SchemaVersion,
			ID:            AlertSlotID,
			Slot:          uischema.SlotComposerAbove,
			Title:         t.alertTitle,
		}
	}
	first := unseen[0]
	summary := t.formatFailureLine(first)
	if extra := len(unseen) - 1; extra > 0 {
		if t.english {
			summary = truncateRunes(fmt.Sprintf("%s (+%d more)", summary, extra), maxAlertSummaryRunes)
		} else {
			summary = truncateRunes(fmt.Sprintf("%s（另有 %d 条失败）", summary, extra), maxAlertSummaryRunes)
		}
	}
	return uischema.Document{
		SchemaVersion: uischema.SchemaVersion,
		ID:            AlertSlotID,
		Slot:          uischema.SlotComposerAbove,
		Title:         t.alertTitle,
		Nodes: []uischema.Node{
			{
				Kind:  uischema.NodeCallout,
				Tone:  uischema.ToneDanger,
				Title: t.notifyFailedTitle,
				Text:  summary,
				Children: []uischema.Node{
					{
						Kind:  uischema.NodeRow,
						Gap:   8,
						Align: "end",
						Children: []uischema.Node{
							{
								Kind:            uischema.NodeButton,
								ID:              actionAlertLook,
								Label:           t.lookBtn,
								Style:           uischema.StylePrimary,
								RequiresGesture: true,
							},
							{
								Kind:  uischema.NodeButton,
								ID:    actionAlertDismiss,
								Label: t.dismissBtn,
								Style: uischema.StyleGhost,
							},
						},
					},
				},
			},
		},
	}
}

func buildSettingsDocument(locale string, tasks []Task) uischema.Document {
	t := textsForLocale(locale)
	enabled, unseen := 0, 0
	for _, item := range tasks {
		if item.Enabled {
			enabled++
		}
		if item.UnseenFailure {
			unseen++
		}
	}
	enabledTone := uischema.ToneNeutral
	if enabled > 0 {
		enabledTone = uischema.ToneSuccess
	}
	unseenTone := uischema.ToneNeutral
	if unseen > 0 {
		unseenTone = uischema.ToneDanger
	}
	return uischema.Document{
		SchemaVersion: uischema.SchemaVersion,
		ID:            SettingsSlotID,
		Slot:          uischema.SlotNativeSettings,
		Title:         t.pluginName,
		Nodes: []uischema.Node{
			{
				Kind:  uischema.NodeRow,
				Gap:   8,
				Wrap:  true,
				Align: "center",
				Children: []uischema.Node{
					{Kind: uischema.NodeBadge, Text: fmt.Sprintf("%s: %d", t.settingsTotal, len(tasks)), Tone: uischema.ToneNeutral},
					{Kind: uischema.NodeBadge, Text: fmt.Sprintf("%s: %d", t.settingsEnabled, enabled), Tone: enabledTone},
					{Kind: uischema.NodeBadge, Text: fmt.Sprintf("%s: %d", t.settingsUnseen, unseen), Tone: unseenTone},
				},
			},
			{Kind: uischema.NodeDivider},
			{
				Kind:  uischema.NodeCallout,
				Tone:  uischema.ToneInfo,
				Title: t.policyTitle,
				Text:  t.policyDesc,
			},
			{
				Kind:  uischema.NodeRow,
				Gap:   8,
				Wrap:  true,
				Align: "start",
				Children: []uischema.Node{
					{
						Kind:            uischema.NodeButton,
						ID:              actionOpenPage,
						Label:           t.openPageBtn,
						Style:           uischema.StylePrimary,
						RequiresGesture: true,
					},
					{
						Kind:  uischema.NodeButton,
						ID:    actionCheckDue,
						Label: t.checkNowBtn,
						Style: uischema.StyleSecondary,
					},
				},
			},
		},
	}
}

func sanitizeSingleLine(raw string, maxRunes int) string {
	clean := strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' {
			return ' '
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, raw))
	for strings.Contains(clean, "  ") {
		clean = strings.ReplaceAll(clean, "  ", " ")
	}
	return truncateRunes(clean, maxRunes)
}

func truncateRunes(s string, limit int) string {
	if limit <= 0 || utf8.RuneCountInString(s) <= limit {
		return s
	}
	out := make([]rune, 0, limit)
	for _, r := range s {
		if len(out) >= limit-1 {
			break
		}
		out = append(out, r)
	}
	return string(out) + "…"
}
