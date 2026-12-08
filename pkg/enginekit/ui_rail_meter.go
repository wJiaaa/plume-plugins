// ui_rail_meter.go 实现纯手动刷新侧栏配额表盘（rail_meter）构建器、跨槽位文档发布及通用 UI 文案清洗辅助。
package enginekit

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

// RailMeterSpec 描述构建纯手动刷新侧栏配额指示器（rail_meter）的全部状态快照。
type RailMeterSpec struct {
	SlotID              string
	Title               string
	Subtitle            string
	Icon                string
	Priority            int
	Locale              string
	Now                 time.Time
	FetchedAt           time.Time
	Windows             []QuotaWindow
	SecondaryKVs        []KVItem
	CircuitBroken       bool
	CircuitReason       string
	Error               string
	Loading             bool
	ReadyForManualQuery bool
	HadActiveMeter      bool
	RefreshActionID     string
}

// BuiltRailMeter 封装生成的 rail_meter 文档与是否隐藏标志。
type BuiltRailMeter struct {
	Document uischema.Document
	Hidden   bool
}

// BuildRailMeterDocument 构建纯手动刷新侧栏配额文档（仅显式提供手动刷新按钮，绝不自动触发回合末后台刷配额）。
func BuildRailMeterDocument(spec RailMeterSpec) BuiltRailMeter {
	m := messagesFor(spec.Locale)
	now := spec.Now
	if now.IsZero() {
		now = time.Now()
	}
	actionID := strings.TrimSpace(spec.RefreshActionID)
	if actionID == "" {
		actionID = DefaultRefreshQuotaActionID
	}

	doc := uischema.Document{
		SchemaVersion: uischema.SchemaVersion,
		Slot:          uischema.SlotRailMeter,
		ID:            spec.SlotID,
		Title:         SanitizeUILabel(spec.Title, spec.SlotID),
		Icon:          spec.Icon,
		Priority:      spec.Priority,
	}

	hasWindows := len(spec.Windows) > 0
	if !hasWindows && !spec.CircuitBroken && strings.TrimSpace(spec.Error) == "" && !spec.ReadyForManualQuery && !spec.HadActiveMeter {
		return BuiltRailMeter{Document: doc, Hidden: true}
	}

	if sub := strings.TrimSpace(spec.Subtitle); sub != "" {
		doc.Subtitle = SanitizeUITooltip(sub)
	} else if !spec.FetchedAt.IsZero() {
		doc.Subtitle = SanitizeUITooltip(m.updatedAtPrefix + spec.FetchedAt.Local().Format("15:04"))
	}

	var nodes []uischema.Node
	if hasWindows {
		limit := len(spec.Windows)
		if limit > 2 {
			limit = 2
		}
		for _, w := range spec.Windows[:limit] {
			nodes = append(nodes, buildQuotaProgressNode(m, w, spec.Locale, now))
		}
		primary := spec.Windows[0]
		doc.Badge = SanitizeUILabel(fmt.Sprintf("%.0f%%", ClampPercent(primary.RemainingPercent)), "")
		doc.Tooltip = SanitizeUITooltip(quotaTooltip(primary, spec.Locale, now))
	}
	for _, kv := range spec.SecondaryKVs {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeKV,
			Key:   SanitizeUILabel(kv.Key, "-"),
			Value: SanitizeUIText(kv.Value, "-"),
			Mono:  kv.Mono,
			Tone:  validToneOrNeutral(kv.Tone),
		})
	}

	if spec.CircuitBroken {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Title: m.quotaCircuitTitle,
			Text:  SanitizeUIText(spec.CircuitReason, m.quotaCircuitFallback),
			Tone:  uischema.ToneWarning,
		})
	} else {
		if errMsg := strings.TrimSpace(spec.Error); errMsg != "" {
			nodes = append(nodes, uischema.Node{
				Kind:  uischema.NodeCallout,
				Title: m.quotaErrTitle,
				Text:  SanitizeUIText(errMsg, m.retryLater),
				Tone:  uischema.ToneWarning,
			})
		} else if !hasWindows {
			nodes = append(nodes, uischema.Node{
				Kind:  uischema.NodeCallout,
				Title: m.quotaManualTitle,
				Text:  m.quotaManualText,
				Tone:  uischema.ToneNeutral,
			})
		}
		btnLabel := m.btnQueryQuota
		if spec.Loading {
			btnLabel = m.btnQuerying
		} else if hasWindows {
			btnLabel = m.btnRefreshQuota
		}
		nodes = append(nodes, uischema.Node{
			Kind:     uischema.NodeButton,
			ID:       actionID,
			Label:    btnLabel,
			Style:    uischema.StyleGhost,
			Disabled: spec.Loading,
		})
	}
	doc.Nodes = nodes
	return BuiltRailMeter{Document: doc, Hidden: false}
}

func buildQuotaProgressNode(m uiMessages, w QuotaWindow, locale string, now time.Time) uischema.Node {
	rem := ClampPercent(w.RemainingPercent)
	label := strings.TrimSpace(w.Label)
	if group := strings.TrimSpace(w.Group); group != "" && !strings.Contains(label, group) {
		if label == "" {
			label = group
		} else {
			label = group + " · " + label
		}
	}
	return uischema.Node{
		Kind:    uischema.NodeProgress,
		Label:   SanitizeUILabel(label, m.windowFallback),
		Value:   rem,
		Max:     100,
		Tone:    ToneForRemainingPercent(rem),
		Tooltip: SanitizeUITooltip(quotaTooltip(w, locale, now)),
	}
}

func quotaTooltip(w QuotaWindow, locale string, now time.Time) string {
	if tip := strings.TrimSpace(w.Tooltip); tip != "" {
		return tip
	}
	if w.ResetAt != nil && !w.ResetAt.IsZero() {
		return FormatResetCountdown(*w.ResetAt, now, locale)
	}
	return ""
}

// PublishDocumentExplicit 显式指定 surfaceID/slotID 发布声明式 UI 文档，避免跨槽位推送被当前 callScope 覆盖。
func PublishDocumentExplicit(host *pluginsdk.Host, surfaceID, slotID string, revision uint64, doc uischema.Document) error {
	if host == nil {
		return nil
	}
	if err := doc.Validate(); err != nil {
		return fmt.Errorf("enginekit: validate ui document %s: %w", doc.ID, err)
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	if len(raw) > uischema.MaxDocumentBytes {
		return fmt.Errorf("enginekit: ui document %s exceeds 64 KiB limit (%d bytes)", doc.ID, len(raw))
	}
	return host.PublishUI(context.Background(), pluginapi.UIPublishBody{
		SurfaceID: surfaceID,
		SlotID:    slotID,
		Revision:  revision,
		Document:  raw,
	})
}

// ClampPercent 将百分比收敛至 [0, 100] 并保留 1 位小数，过滤 NaN/Inf。
func ClampPercent(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	rem := math.Round(v*10) / 10
	if rem < 0 {
		return 0
	}
	if rem > 100 {
		return 100
	}
	return rem
}

// ToneForRemainingPercent 按剩余配额百分比返回语义色等级（<=10 Danger，<=25 Warning，其余 Success）。
func ToneForRemainingPercent(remPct float64) uischema.Tone {
	switch {
	case remPct <= 10:
		return uischema.ToneDanger
	case remPct <= 25:
		return uischema.ToneWarning
	default:
		return uischema.ToneSuccess
	}
}

// formatContextWindow 格式化上下文窗口 token 数（如 1.0M、200k）。
func formatContextWindow(tokens int) string {
	if tokens >= 1000000 {
		return fmt.Sprintf("%.1fM", float64(tokens)/1000000.0)
	}
	if tokens >= 1000 {
		return fmt.Sprintf("%dk", tokens/1000)
	}
	return fmt.Sprintf("%d", tokens)
}

// FormatResetCountdown 格式化双语配额重置倒计时文案。
func FormatResetCountdown(resetAt, now time.Time, locale string) string {
	if resetAt.IsZero() {
		return ""
	}
	m := messagesFor(locale)
	diff := resetAt.Sub(now)
	if diff <= 0 {
		return m.resetSoon
	}
	mins := int(diff.Minutes())
	if mins < 60 {
		if mins < 1 {
			mins = 1
		}
		return fmt.Sprintf(m.resetMinsFmt, mins)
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

// SanitizeUILabel 清理单行控制字符并按 uischema.MaxLabelRunes 截断。
func SanitizeUILabel(raw, fallback string) string {
	s := sanitizeSingleLineUI(raw, uischema.MaxLabelRunes)
	if s == "" {
		return fallback
	}
	return s
}

// SanitizeUITooltip 清理单行控制字符并按 uischema.MaxTooltipRunes 截断。
func SanitizeUITooltip(raw string) string {
	return sanitizeSingleLineUI(raw, uischema.MaxTooltipRunes)
}

// SanitizeUIText 清理多行正文中的非法控制字符（保留 \n/\t）并按 uischema.MaxTextRunes 截断。
func SanitizeUIText(raw, fallback string) string {
	raw = SanitizeUTF8(raw)
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\r", "\n")
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if r == '\n' || r == '\t' {
			b.WriteRune(r)
		} else if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
	}
	s := strings.TrimSpace(b.String())
	if s == "" {
		return fallback
	}
	if utf8.RuneCountInString(s) <= uischema.MaxTextRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:uischema.MaxTextRunes-1]) + "…"
}

func sanitizeSingleLineUI(raw string, maxRunes int) string {
	raw = SanitizeUTF8(raw)
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) || unicode.IsSpace(r) {
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
	}
	s := strings.Join(strings.Fields(b.String()), " ")
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes-1]) + "…"
}

func validToneOrNeutral(t uischema.Tone) uischema.Tone {
	if t.Valid() {
		return t
	}
	return uischema.ToneNeutral
}
