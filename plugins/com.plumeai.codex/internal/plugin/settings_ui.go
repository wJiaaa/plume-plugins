// settings_ui.go 基于 enginekit.BuildNativeSettingsDocument 构建 Codex CLI 原生设置页（native_settings）文档。
package plugin

import (
	"fmt"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/engine"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/host"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	// NativeSettingsID 是 manifest.json 中声明的 native_settings 槽位 ID。
	NativeSettingsID = "codex-settings"

	ControlOverridePath  = "override_path"
	ControlDefaultEffort = "default_effort"
	ControlFastMode      = "fast_mode"
	ControlAutoMarkRead  = "auto_mark_read"
	ControlExtraArgs     = "extra_args"

	ActionRestartServer = "restart_server"
	ActionReadQuota     = "read_quota"
	ActionRefreshModels = "refresh_models"
	ActionSaveSettings  = "save_settings"

	maxSettingsModelsShown = 20
	codexLoginCommand      = "codex login"
)

// SettingsFormDraft 保存用户在原生设置页中的当前表单草稿与内联校验提示。
type SettingsFormDraft struct {
	OverridePath     string
	DefaultEffort    string
	FastMode         bool
	AutoMarkRead     bool
	ExtraArgsText    string
	OverridePathErr  string
	DefaultEffortErr string
	ExtraArgsErr     string
	FeedbackTone     uischema.Tone
	FeedbackMessage  string
}

// DraftFromSettings 从持久化 PluginSettings 初始化无错误的默认表单草稿。
func DraftFromSettings(s protocol.PluginSettings) SettingsFormDraft {
	effort := strings.ToLower(strings.TrimSpace(s.DefaultEffort))
	if effort == "" {
		effort = "auto"
	}
	return SettingsFormDraft{
		OverridePath:  s.OverridePath,
		DefaultEffort: effort,
		FastMode:      s.FastMode,
		AutoMarkRead:  s.AutoMarkRead,
		ExtraArgsText: engine.FormatExtraArgsInput(s.ExtraArgs),
	}
}

// SettingsSnapshot 汇总构建 native_settings 文档所需的全部运行状态与缓存数据。
type SettingsSnapshot struct {
	Locale                 string
	CLI                    engine.CLIInfo
	HostStatus             host.Status
	ActiveTurns            int
	Form                   SettingsFormDraft
	Models                 []pluginapi.EngineModel
	ModelsFromCache        bool
	ModelsCachedAtMs       int64
	ModelsError            string
	RateLimits             *protocol.AccountRateLimitSnapshot
	RateLimitsAtMs         int64
	RateLimitsAuthRequired bool
	RateLimitsError        string
	RuntimeError           string
	NowMs                  int64
}

// BuildNativeSettingsDocument 委托 enginekit.BuildNativeSettingsDocument 构建 Codex CLI 原生设置页声明式文档。
func BuildNativeSettingsDocument(s SettingsSnapshot) uischema.Document {
	m := messagesFor(s.Locale)
	now := time.Now()
	if s.NowMs > 0 {
		now = time.UnixMilli(s.NowMs)
	}

	topBtnLabel := m.btnRestartServer
	if !s.CLI.Found {
		topBtnLabel = m.btnRecheck
	}

	formErr, formOK := splitFormFeedback(s.Form)
	return enginekit.BuildNativeSettingsDocument(enginekit.NativeSettingsSpec{
		SlotID:           NativeSettingsID,
		Title:            "Codex CLI",
		Subtitle:         m.settingsSubtitle,
		Icon:             "openai",
		Locale:           s.Locale,
		Now:              now,
		KPIs:             buildSettingsKPIs(m, s),
		Alerts:           buildSettingsAlerts(m, s),
		TopActionID:      ActionRestartServer,
		TopActionLabel:   topBtnLabel,
		TopActionTooltip: m.btnRestartTip,
		PreferencesTitle: m.tabPrefs,
		PreferenceNodes:  buildPreferenceNodes(m, s.Form),
		SaveActionID:     ActionSaveSettings,
		SaveActionLabel:  m.btnSaveSettings,
		FormError:        formErr,
		FormSuccess:      formOK,
		Quota:            buildSettingsQuotaSpec(m, s, now),
		Models:           s.Models,
		ModelsFromCache:  s.ModelsFromCache,
		ModelsError:      s.ModelsError,
		RefreshActionID:  ActionRefreshModels,
		MaxModelsShown:   maxSettingsModelsShown,
		DiagnosticsTitle: m.tabDiagnostics,
		Diagnostics:      buildDiagnosticsItems(m, s),
		DiagnosticsHelp: &enginekit.CalloutSpec{
			Title: m.diagLoginTitle,
			Text:  fmt.Sprintf(m.diagLoginTextFmt, codexLoginCommand),
			Tone:  uischema.ToneInfo,
		},
	})
}

func splitFormFeedback(form SettingsFormDraft) (errMsg, okMsg string) {
	msg := strings.TrimSpace(form.FeedbackMessage)
	if msg == "" {
		return "", ""
	}
	if form.FeedbackTone == uischema.ToneDanger {
		return msg, ""
	}
	if form.FeedbackTone == uischema.ToneSuccess {
		return "", msg
	}
	return "", ""
}

func buildSettingsKPIs(m uiMessages, s SettingsSnapshot) []enginekit.KPISpec {
	return []enginekit.KPISpec{
		buildCLIKPISpec(m, s),
		buildQuotaKPISpec(m, s),
		buildModelsKPISpec(m, s),
	}
}

func buildSettingsAlerts(m uiMessages, s SettingsSnapshot) []enginekit.CalloutSpec {
	var alerts []enginekit.CalloutSpec
	alertMsg := strings.TrimSpace(s.RuntimeError)
	if alertMsg == "" && !s.CLI.Found {
		alertMsg = strings.TrimSpace(s.CLI.Error)
		if alertMsg == "" {
			alertMsg = m.cliMissingErr
		}
	}
	if alertMsg != "" {
		alerts = append(alerts, enginekit.CalloutSpec{
			Title: m.envErrTitle,
			Text:  alertMsg,
			Tone:  uischema.ToneDanger,
		})
	}
	if s.CLI.Found && s.RateLimitsAuthRequired {
		authMsg := strings.TrimSpace(s.RateLimitsError)
		if authMsg == "" {
			authMsg = fmt.Sprintf(m.authMissingFmt, codexLoginCommand)
		} else if !strings.Contains(authMsg, "`"+codexLoginCommand+"`") {
			authMsg = fmt.Sprintf(m.authAppendFmt, authMsg, codexLoginCommand)
		}
		alerts = append(alerts, enginekit.CalloutSpec{
			Title: m.authNeededTitle,
			Text:  authMsg,
			Tone:  uischema.ToneWarning,
		})
	}
	return alerts
}

func buildCLIKPISpec(m uiMessages, s SettingsSnapshot) enginekit.KPISpec {
	val := m.kpiCLINotFound
	tone := uischema.ToneDanger
	if s.CLI.Found {
		val = m.kpiCLIFound
		if s.CLI.Version != nil {
			ver := strings.TrimSpace(*s.CLI.Version)
			ver = strings.TrimPrefix(strings.TrimPrefix(ver, "v"), "V")
			if ver != "" {
				val = "v" + ver
			}
		}
		if s.RateLimitsAuthRequired {
			tone = uischema.ToneWarning
		} else {
			tone = uischema.ToneSuccess
		}
	}
	return enginekit.KPISpec{
		Key:     m.kpiCLILabel,
		Value:   val,
		Tooltip: formatHostStateText(m, s.HostStatus),
		Tone:    tone,
	}
}

func buildQuotaKPISpec(m uiMessages, s SettingsSnapshot) enginekit.KPISpec {
	val := m.kpiQuotaUnqueried
	tone := uischema.ToneNeutral
	tip := m.kpiQuotaManualTip

	if s.RateLimitsAuthRequired {
		val = m.kpiQuotaNotLoggedIn
		tone = uischema.ToneWarning
	} else if s.RateLimits != nil {
		if s.RateLimitsAtMs > 0 {
			tip = m.updatedAtPrefix + time.UnixMilli(s.RateLimitsAtMs).Local().Format("15:04")
		}
		if win := pickPrimaryQuotaWindow(s.RateLimits); win != nil {
			used := clampPercent(win.UsedPercent)
			remaining := clampPercent(float64(100 - used))
			if prefix := formatShortWindowPrefix(win.WindowDurationMins); prefix != "" {
				val = fmt.Sprintf(m.kpiQuotaRemainPrefFmt, prefix, remaining)
			} else {
				val = fmt.Sprintf(m.kpiQuotaRemainFmt, remaining)
			}
			tone = enginekit.ToneForRemainingPercent(float64(remaining))
		} else {
			val = m.kpiQuotaNoWindow
		}
	}
	return enginekit.KPISpec{Key: m.kpiQuotaLabel, Value: val, Tooltip: tip, Tone: tone}
}

func buildModelsKPISpec(m uiMessages, s SettingsSnapshot) enginekit.KPISpec {
	tip := m.kpiModelsUnloaded
	tone := uischema.ToneNeutral
	if len(s.Models) > 0 {
		tone = uischema.ToneInfo
		if s.ModelsFromCache {
			tip = m.kpiModelsCache
		} else {
			tip = m.kpiModelsLive
		}
	}
	return enginekit.KPISpec{
		Key:     m.kpiModelsLabel,
		Value:   fmt.Sprintf("%d", len(s.Models)),
		Tooltip: tip,
		Tone:    tone,
	}
}

func buildSettingsQuotaSpec(m uiMessages, s SettingsSnapshot, now time.Time) *enginekit.QuotaSectionSpec {
	statusText := m.quotaManualStatus
	if s.RateLimits != nil {
		parts := make([]string, 0, 3)
		if s.RateLimits.PlanType != nil {
			if plan := formatPlanTypeLabel(m, *s.RateLimits.PlanType); plan != "" {
				parts = append(parts, plan)
			}
		}
		if credits := formatCreditsText(m, s.RateLimits.Credits); credits != "" {
			parts = append(parts, m.creditsPrefix+credits)
		}
		if s.RateLimitsAtMs > 0 {
			parts = append(parts, m.updatedAtPrefix+time.UnixMilli(s.RateLimitsAtMs).Local().Format("15:04"))
		}
		if len(parts) > 0 {
			statusText = strings.Join(parts, " · ")
		}
	}

	errMsg := strings.TrimSpace(s.RateLimitsError)
	if errMsg != "" && s.RateLimitsAuthRequired && !strings.Contains(errMsg, "`"+codexLoginCommand+"`") {
		errMsg = fmt.Sprintf(m.authAppendFmt, errMsg, codexLoginCommand)
	}

	var fetchedAt time.Time
	if s.RateLimitsAtMs > 0 {
		fetchedAt = time.UnixMilli(s.RateLimitsAtMs)
	}

	var windows []enginekit.QuotaWindow
	if s.RateLimits != nil {
		if s.RateLimits.Primary != nil && isValidPercent(s.RateLimits.Primary.UsedPercent) {
			windows = append(windows, toSettingsQuotaWindow(m, s.Locale, m.quotaPrimaryFallback, s.RateLimits.Primary, now))
		}
		if s.RateLimits.Secondary != nil && isValidPercent(s.RateLimits.Secondary.UsedPercent) {
			windows = append(windows, toSettingsQuotaWindow(m, s.Locale, m.quotaSecondaryFallback, s.RateLimits.Secondary, now))
		}
	}

	return &enginekit.QuotaSectionSpec{
		ActionID:    ActionReadQuota,
		ButtonLabel: m.btnQueryQuota,
		StatusText:  statusText,
		Error:       errMsg,
		FetchedAt:   fetchedAt,
		Windows:     windows,
	}
}

func toSettingsQuotaWindow(m uiMessages, locale, fallbackLabel string, win *protocol.AccountRateLimitWindow, now time.Time) enginekit.QuotaWindow {
	used := clampPercent(win.UsedPercent)
	remaining := clampPercent(float64(100 - used))
	label := formatWindowLabel(m, win.WindowDurationMins, fallbackLabel) + m.quotaRemainingSuffix
	resetAt := unixSecToTimePtr(win.ResetsAt)
	tip := fmt.Sprintf(m.usedOnlyFmt, used)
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
