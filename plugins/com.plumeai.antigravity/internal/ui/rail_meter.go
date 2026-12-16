// Package ui 实现 Antigravity 侧栏配额环文档、原生设置页配额区构建及 5 分钟冷却自动刷新控制器。
package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpruntime"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.antigravity/internal/quota"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	RailMeterSlotID          = "antigravity-quota"
	RailMeterRefreshActionID = enginekit.DefaultRefreshQuotaActionID
	maxDisplayUsageWindows   = 8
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

// BuiltRailMeter 复用 enginekit.BuiltRailMeter。
type BuiltRailMeter = enginekit.BuiltRailMeter

// BuildRailMeterDocument 委托 enginekit.BuildRailMeterDocument 生成 Antigravity 侧栏配额文档。
func BuildRailMeterDocument(in RailMeterInput) BuiltRailMeter {
	m := quotaMessagesFor(in.Locale)
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}

	var (
		fetchedAt    time.Time
		windows      []enginekit.QuotaWindow
		secondaryKVs []enginekit.KVItem
	)
	if in.Snapshot != nil && len(in.Snapshot.Windows) > 0 {
		if in.Snapshot.FetchedAtMs > 0 {
			fetchedAt = time.UnixMilli(in.Snapshot.FetchedAtMs)
		}
		primary, secondaries := partitionQuotaGroups(in.Snapshot.Windows)
		outer, inner := pickConcentricWindows(primary)
		toWindow := func(w quota.UsageWindow, fallback string) enginekit.QuotaWindow {
			return enginekit.QuotaWindow{
				Label:            localizeWindowLabel(m, w, fallback),
				RemainingPercent: w.RemainingPercent,
				WindowHours:      w.WindowHours,
				ResetAt:          parseResetTime(w.ResetAt),
				Tooltip:          formatResetTooltip(in.Locale, w, now),
			}
		}
		if outer != nil {
			windows = append(windows, toWindow(*outer, m.weeklyQuota))
		}
		if inner != nil {
			windows = append(windows, toWindow(*inner, m.fiveHourQuota))
		}
		if len(windows) == 0 && len(primary) > 0 {
			w := primary[0]
			windows = append(windows, toWindow(w, enginekit.SanitizeUILabel(w.Label, m.currentQuota)))
		}
		if len(secondaries) > 4 {
			secondaries = secondaries[:4]
		}
		for _, sg := range secondaries {
			secondaryKVs = append(secondaryKVs, enginekit.KVItem{
				Key:   enginekit.SanitizeUILabel(localizeGroupName(m, sg.name), m.modelGroupFallback),
				Value: fmt.Sprintf(m.remainingFmt, sg.minRemaining),
				Mono:  true,
			})
		}
	}

	return enginekit.BuildRailMeterDocument(enginekit.RailMeterSpec{
		SlotID:              RailMeterSlotID,
		Title:               "Antigravity",
		Icon:                "gemini",
		Priority:            20,
		Locale:              in.Locale,
		Now:                 now,
		FetchedAt:           fetchedAt,
		Windows:             windows,
		SecondaryKVs:        secondaryKVs,
		CircuitBroken:       in.CircuitBroken,
		CircuitReason:       in.CircuitReason,
		Error:               in.Error,
		Loading:             in.Loading,
		ReadyForManualQuery: in.ReadyForManualQuery,
		HadActiveMeter:      in.HadActiveMeter,
		RefreshActionID:     RailMeterRefreshActionID,
	})
}

// BuildSettingsQuotaParts 为单引擎原生设置页构建 Antigravity 配额 KPI、配额卡片区与熔断告警。
func BuildSettingsQuotaParts(
	locale string,
	cli acpruntime.VersionCheckResult,
	snap *quota.UsageSnapshot,
	circuitOpen bool,
	circuitMsg string,
	usageErr string,
	loading bool,
	now time.Time,
) (*enginekit.KPISpec, *enginekit.QuotaSectionSpec, []enginekit.CalloutSpec) {
	if !cli.Found || !cli.Supported {
		return nil, nil, nil
	}
	m := quotaMessagesFor(locale)
	if now.IsZero() {
		now = time.Now()
	}

	quotaVal := m.kpiQuotaUnqueried
	quotaTone := uischema.ToneNeutral
	quotaTip := m.kpiQuotaAutoTip
	switch {
	case circuitOpen:
		quotaVal = m.kpiQuotaBroken
		quotaTone = uischema.ToneWarning
	case snap != nil && len(snap.Windows) > 0:
		w := pickMostConstrainedWindow(snap.Windows)
		rem := enginekit.ClampPercent(w.RemainingPercent)
		group := localizeGroupName(m, w.Group)
		if group != "" {
			quotaVal = fmt.Sprintf(m.kpiRemainingGroupFmt, group, rem)
		} else {
			quotaVal = fmt.Sprintf(m.kpiRemainingFmt, rem)
		}
		quotaTone = enginekit.ToneForRemainingPercent(rem)
		if snap.FetchedAtMs > 0 {
			quotaTip = time.UnixMilli(snap.FetchedAtMs).Local().Format("15:04")
		}
	}
	kpi := &enginekit.KPISpec{
		Key:     m.kpiQuotaLabel,
		Value:   quotaVal,
		Tooltip: quotaTip,
		Tone:    quotaTone,
	}

	var fetchedAt time.Time
	var quotaWins []enginekit.QuotaWindow
	if snap != nil {
		if snap.FetchedAtMs > 0 {
			fetchedAt = time.UnixMilli(snap.FetchedAtMs)
		}
		quotaWins = make([]enginekit.QuotaWindow, 0, len(snap.Windows))
		for _, w := range snap.Windows {
			quotaWins = append(quotaWins, enginekit.QuotaWindow{
				Group:            localizeGroupName(m, w.Group),
				Label:            localizeWindowLabel(m, w, m.quotaWindowFallback),
				RemainingPercent: w.RemainingPercent,
				WindowHours:      w.WindowHours,
				ResetAt:          parseResetTime(w.ResetAt),
				Tooltip:          formatResetTooltip(locale, w, now),
			})
		}
	}
	section := &enginekit.QuotaSectionSpec{
		ActionID:      acpruntime.ActionQueryUsage,
		Loading:       loading,
		Disabled:      false,
		CircuitOpen:   circuitOpen,
		CircuitReason: circuitMsg,
		Error:         usageErr,
		FetchedAt:     fetchedAt,
		Windows:       quotaWins,
		MaxWindows:    maxDisplayUsageWindows,
	}

	var alerts []enginekit.CalloutSpec
	if circuitOpen {
		msg := strings.TrimSpace(circuitMsg)
		if msg == "" {
			msg = m.circuitSettingsDefault
		}
		alerts = append(alerts, enginekit.CalloutSpec{
			Title: m.circuitTitle,
			Text:  msg,
			Tone:  uischema.ToneWarning,
		})
	}
	return kpi, section, alerts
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
		// i18n-exempt: 识别上游窗口标签周期关键字。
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

func pickMostConstrainedWindow(windows []quota.UsageWindow) quota.UsageWindow {
	best := windows[0]
	for _, w := range windows[1:] {
		if w.RemainingPercent < best.RemainingPercent {
			best = w
		}
	}
	return best
}

func localizeWindowLabel(m quotaMessages, w quota.UsageWindow, fallback string) string {
	raw := strings.TrimSpace(w.Label)
	lower := strings.ToLower(raw)
	// i18n-exempt：识别上游与中文解析生成的窗口标签周期关键字。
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

func localizeGroupName(m quotaMessages, raw string) string {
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

func parseResetTime(raw string) *time.Time {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(raw))
	if err != nil {
		return nil
	}
	return &t
}

func formatResetTooltip(locale string, w quota.UsageWindow, now time.Time) string {
	resetAt := parseResetTime(w.ResetAt)
	if resetAt == nil {
		return ""
	}
	s := enginekit.FormatResetCountdown(*resetAt, now, locale)
	m := quotaMessagesFor(locale)
	if s == "" || m.en || s == m.resetSoonText || m.resetApproxPrefix == "" {
		return s
	}
	return m.resetApproxPrefix + s
}
