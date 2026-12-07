// rail_meter.go 构建 Codex 侧栏环形配额指示器（rail_meter）原生文档及通用配额/文本清洗辅助函数。
package plugin

import (
	"fmt"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/uischema"
)

// RailMeterID 是 manifest.json 中声明的 rail_meter 原生槽位 ID。
const RailMeterID = "codex-quota"

// RailMeterInput 封装构建侧栏配额环形指示器文档所需的输入快照。
type RailMeterInput struct {
	Locale       string
	Snapshot     *protocol.AccountRateLimitSnapshot
	AuthRequired bool
	Error        string
	NowMs        int64
	IsThirdParty bool
}

// BuildRailMeterDocument 将账号配额快照映射为 uischema.SlotRailMeter 声明式文档。
// 第三方提供商、鉴权失效或无有效配额窗口时返回空节点数组以隐藏侧栏指示器。
func BuildRailMeterDocument(in RailMeterInput) uischema.Document {
	m := messagesFor(in.Locale)
	nowMs := in.NowMs
	if nowMs <= 0 {
		nowMs = time.Now().UnixMilli()
	}
	base := uischema.Document{
		SchemaVersion: uischema.SchemaVersion,
		Slot:          uischema.SlotRailMeter,
		ID:            RailMeterID,
		Title:         "Codex CLI",
		Icon:          "openai",
		Priority:      10,
	}
	if in.IsThirdParty || in.AuthRequired || in.Snapshot == nil {
		return base
	}

	snap := in.Snapshot
	var meters []uischema.Node
	// 外环优先承载次窗口（周配额），内环承载主窗口（5 小时配额）。
	if snap.Secondary != nil && isValidPercent(snap.Secondary.UsedPercent) {
		meters = append(meters, buildRailProgressNode(m, m.weeklyQuota, snap.Secondary, nowMs))
	}
	if snap.Primary != nil && isValidPercent(snap.Primary.UsedPercent) {
		meters = append(meters, buildRailProgressNode(m, m.fiveHourQuota, snap.Primary, nowMs))
	}
	if len(meters) == 0 {
		return base
	}

	if snap.PlanType != nil {
		if plan := formatPlanTypeLabel(m, *snap.PlanType); plan != "" {
			base.Subtitle = SanitizeTooltip(plan)
		}
	}
	nodes := make([]uischema.Node, 0, len(meters)+3)
	nodes = append(nodes, meters...)

	if credits := formatCreditsText(m, snap.Credits); credits != "" {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeKV,
			Key:   m.extraCreditsKey,
			Value: SanitizeText(credits),
			Mono:  true,
		})
	}
	if errMsg := strings.TrimSpace(in.Error); errMsg != "" {
		nodes = append(nodes, uischema.Node{
			Kind: uischema.NodeCallout,
			Tone: uischema.ToneWarning,
			Text: SanitizeText(errMsg),
		})
	}
	nodes = append(nodes, uischema.Node{
		Kind:  uischema.NodeButton,
		ID:    "refresh",
		Label: m.btnRefreshQuota,
		Style: uischema.StyleGhost,
	})
	base.Nodes = nodes
	return base
}

func buildRailProgressNode(m uiMessages, fallbackLabel string, win *protocol.AccountRateLimitWindow, nowMs int64) uischema.Node {
	used := clampPercent(win.UsedPercent)
	remaining := clampPercent(float64(100 - used))
	tone := uischema.ToneSuccess
	if remaining <= 10 {
		tone = uischema.ToneDanger
	} else if remaining <= 25 {
		tone = uischema.ToneWarning
	}
	label := formatWindowLabel(m, win.WindowDurationMins, fallbackLabel)
	tip := fmt.Sprintf(m.usedAndRemainingFmt, used, remaining)
	if reset := formatResetCountdown(m, win.ResetsAt, nowMs); reset != "" {
		tip += " · " + reset
	}
	return uischema.Node{
		Kind:    uischema.NodeProgress,
		Label:   SanitizeLabel(label),
		Value:   float64(remaining),
		Max:     100,
		Tone:    tone,
		Tooltip: SanitizeTooltip(tip),
	}
}

func isValidPercent(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func clampPercent(v float64) int {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	n := int(math.Round(v))
	if n < 0 {
		return 0
	}
	if n > 100 {
		return 100
	}
	return n
}

// FormatPlanTypeLabel 将 Codex 套餐枚举转为中文可读标签。
func FormatPlanTypeLabel(planType string) string {
	return formatPlanTypeLabel(zhHansMessages, planType)
}

func formatPlanTypeLabel(m uiMessages, planType string) string {
	switch strings.ToLower(strings.TrimSpace(planType)) {
	case "":
		return ""
	case "free":
		return "Free"
	case "go":
		return "Go"
	case "plus":
		return "Plus"
	case "pro":
		return "Pro"
	case "prolite":
		return "Pro Lite"
	case "team":
		return "Team"
	case "self_serve_business_usage_based":
		return m.planBusinessUsage
	case "business":
		return "Business"
	case "enterprise_cbp_usage_based":
		return m.planEnterpriseUsage
	case "enterprise":
		return "Enterprise"
	case "edu":
		return "Edu"
	default:
		return strings.TrimSpace(planType)
	}
}

// FormatWindowLabel 按配额窗口分钟数格式化标签名称。
func FormatWindowLabel(mins *float64, fallback string) string {
	return formatWindowLabel(zhHansMessages, mins, fallback)
}

func formatWindowLabel(m uiMessages, mins *float64, fallback string) string {
	if mins == nil || math.IsNaN(*mins) || math.IsInf(*mins, 0) || *mins <= 0 {
		return fallback
	}
	v := int(math.Round(*mins))
	if v >= 10080 && v%10080 == 0 {
		w := v / 10080
		if w == 1 {
			return m.weeklyQuota
		}
		return fmt.Sprintf(m.weeksQuotaFmt, w)
	}
	if v >= 1440 && v%1440 == 0 {
		return fmt.Sprintf(m.daysQuotaFmt, v/1440)
	}
	if v >= 60 && v%60 == 0 {
		return fmt.Sprintf(m.hoursQuotaFmt, v/60)
	}
	return fmt.Sprintf(m.minsQuotaFmt, v)
}

// FormatResetCountdown 格式化配额重置倒计时文本。
func FormatResetCountdown(resetsAtSec *float64, nowMs int64) string {
	return formatResetCountdown(zhHansMessages, resetsAtSec, nowMs)
}

func formatResetCountdown(m uiMessages, resetsAtSec *float64, nowMs int64) string {
	if resetsAtSec == nil || math.IsNaN(*resetsAtSec) || math.IsInf(*resetsAtSec, 0) || *resetsAtSec <= 0 {
		return ""
	}
	diffSec := int64(math.Round((*resetsAtSec*1000 - float64(nowMs)) / 1000.0))
	if diffSec <= 0 {
		return m.resetSoon
	}
	days := diffSec / 86400
	hours := (diffSec % 86400) / 3600
	mins := (diffSec % 3600) / 60
	if days > 0 {
		if hours > 0 {
			return fmt.Sprintf(m.resetDaysHoursFmt, days, hours)
		}
		return fmt.Sprintf(m.resetDaysFmt, days)
	}
	if hours > 0 {
		if mins > 0 {
			return fmt.Sprintf(m.resetHoursMinsFmt, hours, mins)
		}
		return fmt.Sprintf(m.resetHoursFmt, hours)
	}
	if mins < 1 {
		mins = 1
	}
	return fmt.Sprintf(m.resetMinsFmt, mins)
}

// FormatCreditsText 格式化账号额外余额展示文案。
func FormatCreditsText(credits *protocol.AccountCreditsSnapshot) string {
	return formatCreditsText(zhHansMessages, credits)
}

func formatCreditsText(m uiMessages, credits *protocol.AccountCreditsSnapshot) string {
	if credits == nil {
		return ""
	}
	if credits.Unlimited {
		return m.creditsUnlimited
	}
	if credits.Balance != nil && strings.TrimSpace(*credits.Balance) != "" {
		return strings.TrimSpace(*credits.Balance)
	}
	if credits.HasCredits {
		return m.creditsAvailable
	}
	return ""
}

// SanitizeLabel 清理控制字符并按 uischema.MaxLabelRunes 截断短标签，保证不触发校验失败。
func SanitizeLabel(raw string) string {
	s := sanitizeSingleLine(raw, uischema.MaxLabelRunes)
	if s == "" {
		return "-"
	}
	return s
}

// SanitizeTooltip 清理控制字符并按 uischema.MaxTooltipRunes 截断提示文本。
func SanitizeTooltip(raw string) string {
	return sanitizeSingleLine(raw, uischema.MaxTooltipRunes)
}

// SanitizeText 清理除 \n/\t 外的控制字符并按 uischema.MaxTextRunes 截断正文文本。
func SanitizeText(raw string) string {
	if raw == "" {
		return ""
	}
	raw = strings.ToValidUTF8(raw, "\uFFFD")
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\r", "\n")
	var b strings.Builder
	b.Grow(len(raw))
	count := 0
	for _, r := range raw {
		if r != '\n' && r != '\t' && (r < 0x20 || r == 0x7f || unicode.IsControl(r)) {
			continue
		}
		if count >= uischema.MaxTextRunes-3 {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
		count++
	}
	return b.String()
}

func sanitizeSingleLine(raw string, maxRunes int) string {
	if raw == "" {
		return ""
	}
	raw = strings.ToValidUTF8(raw, "\uFFFD")
	var b strings.Builder
	b.Grow(len(raw))
	count := 0
	for _, r := range raw {
		if r == '\n' || r == '\r' || r == '\t' {
			r = ' '
		} else if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			continue
		}
		if count >= maxRunes-3 {
			if utf8.RuneCountInString(raw) > maxRunes {
				b.WriteString("...")
				break
			}
		}
		if count >= maxRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	return strings.TrimSpace(b.String())
}
