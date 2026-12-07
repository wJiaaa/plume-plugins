// Package ui 将 Antigravity 插件运行态映射为符合 pkg/uischema v2 契约的纯 Go 原生界面文档
// （native_settings 设置页与 rail_meter 侧栏配额表盘），彻底零 HTML/CSS/JS。
//
// rail_meter.go 构建侧栏配额环文档。
package ui

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/quota"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	RailMeterSlotID          = "acp-quota"
	RailMeterRefreshActionID = "refresh"
)

// RailMeterInput 描述渲染侧栏配额表盘所需的最小状态快照。
type RailMeterInput struct {
	Locale              string
	Snapshot            *quota.UsageSnapshot
	CircuitBroken       bool
	CircuitReason       string
	Error               string
	Loading             bool
	ReadyForManualQuery bool
	HadActiveMeter      bool
	Now                 time.Time
}

// BuiltRailMeter 包含可直接通过 Document.Validate() 的原生文档及隐藏标记。
type BuiltRailMeter struct {
	Document uischema.Document
	Hidden   bool
}

// BuildRailMeterDocument 生成 Antigravity 侧栏配额文档（满足 uischema v2 全部约束）。
func BuildRailMeterDocument(in RailMeterInput) BuiltRailMeter {
	m := messagesFor(in.Locale)
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	doc := uischema.Document{
		SchemaVersion: uischema.SchemaVersion,
		Slot:          uischema.SlotRailMeter,
		ID:            RailMeterSlotID,
		Title:         "Antigravity",
		Icon:          "gemini",
		Priority:      20,
	}

	hasWindows := in.Snapshot != nil && len(in.Snapshot.Windows) > 0
	if !hasWindows && !in.CircuitBroken && strings.TrimSpace(in.Error) == "" && !in.ReadyForManualQuery && !in.HadActiveMeter {
		return BuiltRailMeter{Document: doc, Hidden: true}
	}

	var nodes []uischema.Node
	if hasWindows {
		if in.Snapshot.FetchedAtMs > 0 {
			ts := time.UnixMilli(in.Snapshot.FetchedAtMs).Local().Format("15:04")
			doc.Subtitle = sanitizeTooltip(m.updatedAtPrefix + ts)
		}
		primary, secondaries := partitionQuotaGroups(in.Snapshot.Windows)
		outer, inner := pickConcentricWindows(primary)
		if outer != nil {
			nodes = append(nodes, buildQuotaProgressNode(m, outer, m.weeklyQuota, now))
		}
		if inner != nil {
			nodes = append(nodes, buildQuotaProgressNode(m, inner, m.fiveHourQuota, now))
		}
		if outer == nil && inner == nil && len(primary) > 0 {
			w := primary[0]
			nodes = append(nodes, buildQuotaProgressNode(m, &w, sanitizeLabel(w.Label, m.currentQuota), now))
		}
		if len(secondaries) > 4 {
			secondaries = secondaries[:4]
		}
		for _, sg := range secondaries {
			nodes = append(nodes, uischema.Node{
				Kind:  uischema.NodeKV,
				Key:   sanitizeLabel(localizeGroupName(m, sg.name), m.modelGroupFallback),
				Value: sanitizeText(fmt.Sprintf(m.remainingFmt, sg.minRemaining), "0%"),
				Mono:  true,
			})
		}
		if outer != nil {
			doc.Badge = sanitizeLabel(fmt.Sprintf("%.0f%%", outer.RemainingPercent), "")
			doc.Tooltip = sanitizeTooltip(formatResetTooltip(m, *outer, now))
		} else if inner != nil {
			doc.Badge = sanitizeLabel(fmt.Sprintf("%.0f%%", inner.RemainingPercent), "")
			doc.Tooltip = sanitizeTooltip(formatResetTooltip(m, *inner, now))
		}
	}

	if in.CircuitBroken {
		reason := strings.TrimSpace(in.CircuitReason)
		if reason == "" {
			reason = m.circuitDefaultReason
		}
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Tone:  uischema.ToneWarning,
			Title: m.circuitTitle,
			Text:  sanitizeText(reason, m.circuitFallback),
		})
	} else {
		if errMsg := strings.TrimSpace(in.Error); errMsg != "" {
			nodes = append(nodes, uischema.Node{
				Kind:  uischema.NodeCallout,
				Tone:  uischema.ToneWarning,
				Title: m.queryFailedTitle,
				Text:  sanitizeText(errMsg, m.retryLater),
			})
		} else if !hasWindows {
			nodes = append(nodes, uischema.Node{
				Kind:  uischema.NodeCallout,
				Tone:  uischema.ToneNeutral,
				Title: m.manualQueryTitle,
				Text:  m.manualQueryText,
			})
		}
		btnLabel := m.btnQueryQuota
		if in.Loading {
			btnLabel = m.btnQuerying
		} else if hasWindows {
			btnLabel = m.btnRefreshQuota
		}
		nodes = append(nodes, uischema.Node{
			Kind:     uischema.NodeButton,
			ID:       RailMeterRefreshActionID,
			Label:    btnLabel,
			Style:    uischema.StyleGhost,
			Disabled: in.Loading,
		})
	}

	doc.Nodes = nodes
	return BuiltRailMeter{Document: doc, Hidden: false}
}

type quotaGroupSummary struct {
	name         string
	windows      []quota.UsageWindow
	minRemaining float64
}

func partitionQuotaGroups(windows []quota.UsageWindow) ([]quota.UsageWindow, []quotaGroupSummary) {
	order := make([]string, 0, 4)
	byName := make(map[string]*quotaGroupSummary)
	for _, w := range windows {
		gName := strings.TrimSpace(w.Group)
		if gName == "" {
			gName = "Antigravity"
		}
		g := byName[gName]
		if g == nil {
			g = &quotaGroupSummary{name: gName, minRemaining: 101}
			byName[gName] = g
			order = append(order, gName)
		}
		g.windows = append(g.windows, w)
		if w.RemainingPercent < g.minRemaining {
			g.minRemaining = w.RemainingPercent
		}
	}
	primaryIdx := 0
	for i := 1; i < len(order); i++ {
		if byName[order[i]].minRemaining < byName[order[primaryIdx]].minRemaining {
			primaryIdx = i
		}
	}
	primary := byName[order[primaryIdx]].windows
	var secondaries []quotaGroupSummary
	for i, name := range order {
		if i == primaryIdx {
			continue
		}
		secondaries = append(secondaries, *byName[name])
	}
	return primary, secondaries
}

func pickConcentricWindows(windows []quota.UsageWindow) (outer, inner *quota.UsageWindow) {
	if len(windows) == 0 {
		return nil, nil
	}
	if len(windows) == 1 {
		w := windows[0]
		if w.WindowHours >= 24 {
			return &w, nil
		}
		return nil, &w
	}
	outerIdx, innerIdx := -1, -1
	for i, w := range windows {
		if w.WindowHours >= 120 || strings.Contains(strings.ToLower(w.Label), "week") || strings.Contains(w.Label, "周") {
			if outerIdx < 0 || w.RemainingPercent < windows[outerIdx].RemainingPercent {
				outerIdx = i
			}
		} else if w.WindowHours > 0 && w.WindowHours <= 12 || strings.Contains(strings.ToLower(w.Label), "5") {
			if innerIdx < 0 || w.RemainingPercent < windows[innerIdx].RemainingPercent {
				innerIdx = i
			}
		}
	}
	if outerIdx < 0 {
		outerIdx = 0
	}
	if innerIdx < 0 {
		for i := range windows {
			if i != outerIdx {
				innerIdx = i
				break
			}
		}
	}
	if outerIdx >= 0 {
		w := windows[outerIdx]
		outer = &w
	}
	if innerIdx >= 0 && innerIdx != outerIdx {
		w := windows[innerIdx]
		inner = &w
	}
	return outer, inner
}

func buildQuotaProgressNode(m uiMessages, w *quota.UsageWindow, fallbackLabel string, now time.Time) uischema.Node {
	lbl := localizeWindowLabel(m, *w, fallbackLabel)
	rem := math.Round(w.RemainingPercent*10) / 10
	if rem < 0 {
		rem = 0
	}
	if rem > 100 {
		rem = 100
	}
	return uischema.Node{
		Kind:    uischema.NodeProgress,
		Label:   sanitizeLabel(lbl, fallbackLabel),
		Value:   rem,
		Max:     100,
		Tone:    toneForRemaining(rem),
		Tooltip: sanitizeTooltip(formatResetTooltip(m, *w, now)),
	}
}

func localizeWindowLabel(m uiMessages, w quota.UsageWindow, fallback string) string {
	raw := strings.TrimSpace(w.Label)
	lower := strings.ToLower(raw)
	// i18n-exempt：识别上游或历史窗口标签关键字。
	switch {
	case w.WindowHours >= 120 || strings.Contains(lower, "week") || strings.Contains(lower, "7d") || strings.Contains(raw, "周"):
		return m.weeklyQuota
	case w.WindowHours == 5 || strings.Contains(lower, "five hour") || strings.Contains(lower, "5 hour") || strings.Contains(lower, "5h") || strings.Contains(raw, "5 小时"):
		return m.fiveHourQuota
	case w.WindowHours == 24 || strings.Contains(lower, "daily") || strings.Contains(lower, "24h"):
		return m.dailyQuota
	case w.WindowHours > 0 && w.WindowHours < 24:
		return fmt.Sprintf(m.hoursQuotaFmt, w.WindowHours)
	case raw != "":
		return raw
	default:
		return fallback
	}
}

func localizeGroupName(m uiMessages, raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	lower := strings.ToLower(s)
	hasModels := strings.HasSuffix(lower, " models") || strings.HasSuffix(lower, " model")
	if strings.HasSuffix(lower, " models") {
		s = strings.TrimSpace(s[:len(s)-len(" models")])
	} else if strings.HasSuffix(lower, " model") {
		s = strings.TrimSpace(s[:len(s)-len(" model")])
	}
	for idx := strings.Index(strings.ToLower(s), " and "); idx >= 0; idx = strings.Index(strings.ToLower(s), " and ") {
		s = strings.TrimSpace(s[:idx]) + " / " + strings.TrimSpace(s[idx+5:])
	}
	if hasModels && s != "" {
		return s + m.groupModelsSuffix
	}
	return s
}

func toneForRemaining(remPct float64) uischema.Tone {
	switch {
	case remPct <= 10:
		return uischema.ToneDanger
	case remPct <= 25:
		return uischema.ToneWarning
	default:
		return uischema.ToneSuccess
	}
}

func formatResetTooltip(m uiMessages, w quota.UsageWindow, now time.Time) string {
	if w.ResetAt == "" {
		return ""
	}
	t, err := time.Parse(time.RFC3339, w.ResetAt)
	if err != nil {
		return ""
	}
	diff := t.Sub(now)
	if diff <= 0 {
		return m.resetSoon
	}
	mins := int(diff.Minutes())
	if mins < 60 {
		return fmt.Sprintf(m.resetMinsFmt, max(1, mins))
	}
	hours := mins / 60
	remMins := mins % 60
	if hours < 24 {
		if remMins > 0 {
			return fmt.Sprintf(m.resetHoursMinsFmt, hours, remMins)
		}
		return fmt.Sprintf(m.resetHoursFmt, hours)
	}
	days := hours / 24
	remHours := hours % 24
	if remHours > 0 {
		return fmt.Sprintf(m.resetDaysHoursFmt, days, remHours)
	}
	return fmt.Sprintf(m.resetDaysFmt, days)
}

// sanitizeLabel 清理单行标题/标签文本：移除所有控制字符并限制在 uischema.MaxLabelRunes 内。
func sanitizeLabel(raw, fallback string) string {
	var b strings.Builder
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
	}
	s := strings.Join(strings.Fields(b.String()), " ")
	if s == "" {
		return fallback
	}
	runes := []rune(s)
	if len(runes) > uischema.MaxLabelRunes {
		return string(runes[:uischema.MaxLabelRunes-1]) + "…"
	}
	return s
}

// sanitizeTooltip 清理单行副标题/提示文本：移除所有控制字符并限制在 uischema.MaxTooltipRunes 内。
func sanitizeTooltip(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
	}
	s := strings.Join(strings.Fields(b.String()), " ")
	runes := []rune(s)
	if len(runes) > uischema.MaxTooltipRunes {
		return string(runes[:uischema.MaxTooltipRunes-1]) + "…"
	}
	return s
}

// sanitizeText 清理正文/多行文本：保留换行与制表符，移除非法控制字符并限制在 uischema.MaxTextRunes 内。
func sanitizeText(raw, fallback string) string {
	var b strings.Builder
	for _, r := range raw {
		if r == '\n' || r == '\t' {
			b.WriteRune(r)
		} else if r < 0x20 || r == 0x7f {
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
	}
	s := strings.TrimSpace(b.String())
	if s == "" {
		return fallback
	}
	runes := []rune(s)
	if len(runes) > uischema.MaxTextRunes {
		return string(runes[:uischema.MaxTextRunes-1]) + "…"
	}
	return s
}
