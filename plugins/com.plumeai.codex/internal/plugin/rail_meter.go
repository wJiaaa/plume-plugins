// rail_meter.go 基于 enginekit.BuildRailMeterDocument 构建 Codex 侧栏手动配额指示器文档及通用配额辅助。
package plugin

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/uischema"
)

// RailMeterID 是 manifest.json 中声明的 rail_meter 原生槽位 ID。
const RailMeterID = "codex-quota"

// RailMeterInput 封装构建侧栏配额环形指示器文档所需的输入快照。
type RailMeterInput struct {
	Locale         string
	Snapshot       *protocol.AccountRateLimitSnapshot
	AuthRequired   bool
	Error          string
	NowMs          int64
	IsThirdParty   bool
	Loading        bool
	HadActiveMeter bool
}

// BuildRailMeterDocument 基于 enginekit.BuildRailMeterDocument 将账号配额快照映射为纯手动刷新的 rail_meter 文档。
// 第三方提供商、初始未激活且无报错时返回空节点数组以隐藏侧栏指示器；已激活表盘遇刷新报错时保留错误提示与重试按钮。
func BuildRailMeterDocument(in RailMeterInput) uischema.Document {
	m := messagesFor(in.Locale)
	now := time.Now()
	if in.NowMs > 0 {
		now = time.UnixMilli(in.NowMs)
	}
	spec := enginekit.RailMeterSpec{
		SlotID:          RailMeterID,
		Title:           "Codex CLI",
		Icon:            "openai",
		Priority:        10,
		Locale:          in.Locale,
		Now:             now,
		Loading:         in.Loading,
		HadActiveMeter:  in.HadActiveMeter,
		RefreshActionID: enginekit.DefaultRefreshQuotaActionID,
	}
	if in.IsThirdParty {
		spec.HadActiveMeter = false
		return enginekit.BuildRailMeterDocument(spec).Document
	}
	spec.Error = strings.TrimSpace(in.Error)
	if in.AuthRequired {
		if !in.HadActiveMeter {
			spec.Error = ""
		}
		return enginekit.BuildRailMeterDocument(spec).Document
	}
	if in.Snapshot == nil {
		return enginekit.BuildRailMeterDocument(spec).Document
	}

	snap := in.Snapshot
	var windows []enginekit.QuotaWindow
	// 外环优先承载次窗口（周配额），内环承载主窗口（5 小时配额）。
	if snap.Secondary != nil && isValidPercent(snap.Secondary.UsedPercent) {
		windows = append(windows, toRailQuotaWindow(m, in.Locale, m.weeklyQuota, snap.Secondary, now))
	}
	if snap.Primary != nil && isValidPercent(snap.Primary.UsedPercent) {
		windows = append(windows, toRailQuotaWindow(m, in.Locale, m.fiveHourQuota, snap.Primary, now))
	}
	if len(windows) == 0 {
		return enginekit.BuildRailMeterDocument(spec).Document
	}
	spec.Windows = windows
	if snap.PlanType != nil {
		if plan := formatPlanTypeLabel(m, *snap.PlanType); plan != "" {
			spec.Subtitle = plan
		}
	}
	if credits := formatCreditsText(m, snap.Credits); credits != "" {
		spec.SecondaryKVs = []enginekit.KVItem{{
			Key:   m.extraCreditsKey,
			Value: credits,
			Mono:  true,
		}}
	}
	return enginekit.BuildRailMeterDocument(spec).Document
}

func toRailQuotaWindow(m uiMessages, locale, fallbackLabel string, win *protocol.AccountRateLimitWindow, now time.Time) enginekit.QuotaWindow {
	used := clampPercent(win.UsedPercent)
	remaining := clampPercent(float64(100 - used))
	label := formatWindowLabel(m, win.WindowDurationMins, fallbackLabel)
	resetAt := unixSecToTimePtr(win.ResetsAt)
	tip := fmt.Sprintf(m.usedAndRemainingFmt, used, remaining)
	if resetAt != nil {
		if cd := enginekit.FormatResetCountdown(*resetAt, now, locale); cd != "" {
			tip += " · " + cd
		}
	}
	return enginekit.QuotaWindow{
		Label:            label,
		RemainingPercent: float64(remaining),
		ResetAt:          resetAt,
		Tooltip:          tip,
	}
}

func unixSecToTimePtr(sec *float64) *time.Time {
	if sec == nil || math.IsNaN(*sec) || math.IsInf(*sec, 0) || *sec <= 0 {
		return nil
	}
	t := time.Unix(int64(math.Round(*sec)), 0)
	return &t
}

func isValidPercent(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func clampPercent(v float64) int {
	return int(math.Round(enginekit.ClampPercent(v)))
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

// FormatResetCountdown 复用 enginekit.FormatResetCountdown 格式化配额重置倒计时文本。
func FormatResetCountdown(resetsAtSec *float64, nowMs int64) string {
	resetAt := unixSecToTimePtr(resetsAtSec)
	if resetAt == nil {
		return ""
	}
	now := time.Now()
	if nowMs > 0 {
		now = time.UnixMilli(nowMs)
	}
	return enginekit.FormatResetCountdown(*resetAt, now, "zh-Hans")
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

// SanitizeLabel 复用 enginekit.SanitizeUILabel 清理控制字符并按 MaxLabelRunes 截断。
func SanitizeLabel(raw string) string {
	return enginekit.SanitizeUILabel(raw, "-")
}

// SanitizeTooltip 复用 enginekit.SanitizeUITooltip 清理并截断提示文本。
func SanitizeTooltip(raw string) string {
	return enginekit.SanitizeUITooltip(raw)
}

// SanitizeText 复用 enginekit.SanitizeUIText 清理正文非法控制字符并截断。
func SanitizeText(raw string) string {
	if raw == "" {
		return ""
	}
	return enginekit.SanitizeUIText(raw, "")
}
