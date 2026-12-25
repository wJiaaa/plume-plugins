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
// 浮层按最吃紧模型组优先展示全部分组的完整窗口进度条与重置倒计时，避免次分组被折叠或丢失分组归属。
func BuildRailMeterDocument(in RailMeterInput) BuiltRailMeter {
	m := quotaMessagesFor(in.Locale)
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}

	var (
		fetchedAt     time.Time
		ringWindows   []enginekit.QuotaWindow
		progressNodes []uischema.Node
	)
	if in.Snapshot != nil && len(in.Snapshot.Windows) > 0 {
		if in.Snapshot.FetchedAtMs > 0 {
			fetchedAt = time.UnixMilli(in.Snapshot.FetchedAtMs)
		}
		groups := groupQuotaWindows(in.Snapshot.Windows)
		multiGroup := len(groups) > 1
		shown := 0
		for _, g := range groups {
			remainingSlots := maxDisplayUsageWindows - shown
			if remainingSlots <= 0 {
				break
			}
			ordered := orderGroupWindows(g.windows)
			if len(ordered) > remainingSlots {
				ordered = ordered[:remainingSlots]
			}
			if len(ordered) == 0 {
				continue
			}
			if label := formatRailMeterGroupDivider(m, g.name, multiGroup); label != "" {
				progressNodes = append(progressNodes, uischema.Node{
					Kind:  uischema.NodeDivider,
					Label: label,
				})
			}
			for _, w := range ordered {
				fallback := enginekit.SanitizeUILabel(w.Label, m.currentQuota)
				progressNodes = append(progressNodes, buildRailMeterProgressNode(m, in.Locale, w, fallback, now))
				if len(ringWindows) < 2 {
					ringWindows = append(ringWindows, enginekit.QuotaWindow{
						Label:            localizeWindowLabel(m, w, fallback),
						RemainingPercent: w.RemainingPercent,
						WindowHours:      w.WindowHours,
						ResetAt:          parseResetTime(w.ResetAt),
						Tooltip:          formatResetTooltip(in.Locale, w, now),
					})
				}
				shown++
			}
		}
	}

	built := enginekit.BuildRailMeterDocument(enginekit.RailMeterSpec{
		SlotID:              RailMeterSlotID,
		Title:               "Antigravity",
		Icon:                "gemini",
		Priority:            20,
		Locale:              in.Locale,
		Now:                 now,
		FetchedAt:           fetchedAt,
		Windows:             ringWindows,
		CircuitBroken:       in.CircuitBroken,
		CircuitReason:       in.CircuitReason,
		Error:               in.Error,
		Loading:             in.Loading,
		ReadyForManualQuery: in.ReadyForManualQuery,
		HadActiveMeter:      in.HadActiveMeter,
		RefreshActionID:     RailMeterRefreshActionID,
	})
	if !built.Hidden && len(progressNodes) > 0 {
		// 复用 enginekit 生成的外壳元数据与尾部告警/手动刷新按钮，仅替换前段受 2 条上限截断的进度条节点。
		tailStart := 0
		for tailStart < len(built.Document.Nodes) && built.Document.Nodes[tailStart].Kind == uischema.NodeProgress {
			tailStart++
		}
		merged := make([]uischema.Node, 0, len(progressNodes)+len(built.Document.Nodes)-tailStart)
		merged = append(merged, progressNodes...)
		merged = append(merged, built.Document.Nodes[tailStart:]...)
		built.Document.Nodes = merged
	}
	return built
}

func formatRailMeterGroupDivider(m quotaMessages, rawGroup string, multiGroup bool) string {
	name := strings.TrimSpace(localizeGroupName(m, rawGroup))
	if multiGroup {
		return enginekit.SanitizeUILabel(name, m.modelGroupFallback)
	}
	if name == "" || strings.EqualFold(name, "Antigravity") {
		return ""
	}
	return enginekit.SanitizeUILabel(name, "")
}

func buildRailMeterProgressNode(m quotaMessages, locale string, w quota.UsageWindow, fallback string, now time.Time) uischema.Node {
	rem := enginekit.ClampPercent(w.RemainingPercent)
	return uischema.Node{
		Kind:    uischema.NodeProgress,
		Label:   enginekit.SanitizeUILabel(localizeWindowLabel(m, w, fallback), m.quotaWindowFallback),
		Value:   rem,
		Max:     100,
		Tone:    enginekit.ToneForRemainingPercent(rem),
		Tooltip: enginekit.SanitizeUITooltip(formatResetTooltip(locale, w, now)),
	}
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

func groupQuotaWindows(windows []quota.UsageWindow) []quotaGroupSummary {
	order := make([]string, 0, 4)
	byName := make(map[string]*quotaGroupSummary)
	for _, w := range windows {
		gName := strings.TrimSpace(w.Group)
		g := byName[gName]
		if g == nil {
			g = &quotaGroupSummary{name: gName, minRemaining: 101}
			byName[gName] = g
			order = append(order, gName)
		}
		g.windows = append(g.windows, w)
		rem := enginekit.ClampPercent(w.RemainingPercent)
		if rem < g.minRemaining {
			g.minRemaining = rem
		}
	}
	if len(order) == 0 {
		return nil
	}
	primaryIdx := 0
	for i := 1; i < len(order); i++ {
		if byName[order[i]].minRemaining < byName[order[primaryIdx]].minRemaining {
			primaryIdx = i
		}
	}
	groups := make([]quotaGroupSummary, 0, len(order))
	groups = append(groups, *byName[order[primaryIdx]])
	for i, name := range order {
		if i == primaryIdx {
			continue
		}
		groups = append(groups, *byName[name])
	}
	return groups
}

// orderGroupWindows 将单组配额按「周配额（外环）→ 5 小时配额（内环）→ 其余窗口」排序，
// 使顶栏双环优先映射周/5 小时同心环，同时完整保留全部窗口不截断。
func orderGroupWindows(windows []quota.UsageWindow) []quota.UsageWindow {
	if len(windows) <= 1 {
		return append([]quota.UsageWindow(nil), windows...)
	}
	outerIdx, innerIdx := -1, -1
	for i, w := range windows {
		lower := strings.ToLower(w.Label)
		// i18n-exempt: 识别上游窗口标签周期关键字。
		isWeekly := w.WindowHours >= 120 || strings.Contains(lower, "week") || strings.Contains(lower, "7d") || strings.Contains(w.Label, "周")
		isShort := (w.WindowHours > 0 && w.WindowHours <= 12) || strings.Contains(lower, "5h") || strings.Contains(lower, "5 hour") || strings.Contains(lower, "five hour") || strings.Contains(w.Label, "5 小时")
		if isWeekly {
			if outerIdx < 0 || w.RemainingPercent < windows[outerIdx].RemainingPercent {
				outerIdx = i
			}
		} else if isShort {
			if innerIdx < 0 || w.RemainingPercent < windows[innerIdx].RemainingPercent {
				innerIdx = i
			}
		}
	}
	out := make([]quota.UsageWindow, 0, len(windows))
	used := make([]bool, len(windows))
	if outerIdx >= 0 {
		out = append(out, windows[outerIdx])
		used[outerIdx] = true
	}
	if innerIdx >= 0 && !used[innerIdx] {
		out = append(out, windows[innerIdx])
		used[innerIdx] = true
	}
	for i, w := range windows {
		if !used[i] {
			out = append(out, w)
		}
	}
	return out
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
