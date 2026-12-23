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
		summary = t.formatExtraFailures(summary, extra)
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
