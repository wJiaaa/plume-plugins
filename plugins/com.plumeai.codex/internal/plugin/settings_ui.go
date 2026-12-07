// settings_ui.go 构建 Codex CLI 纯 Go 原生设置页（native_settings）文档入口、顶部 3-KPI 摘要与配额区块。
package plugin

import (
	"fmt"
	"strings"
	"time"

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

// BuildNativeSettingsDocument 构建 Codex CLI 原生设置页声明式文档，严格满足 uischema.Document.Validate 约束。
func BuildNativeSettingsDocument(s SettingsSnapshot) uischema.Document {
	m := messagesFor(s.Locale)
	nowMs := s.NowMs
	if nowMs <= 0 {
		nowMs = time.Now().UnixMilli()
	}

	nodes := make([]uischema.Node, 0, 48)
	nodes = append(nodes, buildPreambleSection(m, s)...)
	nodes = append(nodes, buildPreferencesTab(m, s.Form)...)
	nodes = append(nodes, buildQuotaAndModelsTab(m, s, nowMs)...)
	nodes = append(nodes, buildDiagnosticsTab(m, s)...)

	return uischema.Document{
		SchemaVersion: uischema.SchemaVersion,
		Slot:          uischema.SlotNativeSettings,
		ID:            NativeSettingsID,
		Title:         "Codex CLI",
		Subtitle:      m.settingsSubtitle,
		Icon:          "openai",
		Nodes:         nodes,
	}
}

func buildPreambleSection(m uiMessages, s SettingsSnapshot) []uischema.Node {
	nodes := []uischema.Node{
		buildCLIKPINode(m, s),
		buildQuotaKPINode(m, s),
		buildModelsKPINode(m, s),
	}

	alertMsg := strings.TrimSpace(s.RuntimeError)
	if alertMsg == "" && !s.CLI.Found {
		alertMsg = strings.TrimSpace(s.CLI.Error)
		if alertMsg == "" {
			alertMsg = m.cliMissingErr
		}
	}
	if alertMsg != "" {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Title: m.envErrTitle,
			Text:  SanitizeText(alertMsg),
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
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Title: m.authNeededTitle,
			Text:  SanitizeText(authMsg),
			Tone:  uischema.ToneWarning,
		})
	}

	btnLabel := m.btnRestartServer
	if !s.CLI.Found {
		btnLabel = m.btnRecheck
	}
	nodes = append(nodes, uischema.Node{
		Kind:  uischema.NodeRow,
		Align: "end",
		Gap:   8,
		Children: []uischema.Node{
			{
				Kind:    uischema.NodeButton,
				ID:      ActionRestartServer,
				Label:   btnLabel,
				Style:   uischema.StyleGhost,
				Tooltip: m.btnRestartTip,
			},
		},
	})
	return nodes
}

func buildCLIKPINode(m uiMessages, s SettingsSnapshot) uischema.Node {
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
	return uischema.Node{
		Kind:    uischema.NodeKV,
		Key:     m.kpiCLILabel,
		Value:   SanitizeText(val),
		Tooltip: SanitizeTooltip(formatHostStateText(m, s.HostStatus)),
		Tone:    tone,
	}
}

func buildQuotaKPINode(m uiMessages, s SettingsSnapshot) uischema.Node {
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
		win := pickPrimaryQuotaWindow(s.RateLimits)
		if win != nil {
			used := clampPercent(win.UsedPercent)
			remaining := clampPercent(float64(100 - used))
			prefix := formatShortWindowPrefix(win.WindowDurationMins)
			if prefix != "" {
				val = fmt.Sprintf(m.kpiQuotaRemainPrefFmt, prefix, remaining)
			} else {
				val = fmt.Sprintf(m.kpiQuotaRemainFmt, remaining)
			}
			tone = quotaToneForRemaining(remaining)
		} else {
			val = m.kpiQuotaNoWindow
		}
	}

	return uischema.Node{
		Kind:    uischema.NodeKV,
		Key:     m.kpiQuotaLabel,
		Value:   SanitizeText(val),
		Tooltip: SanitizeTooltip(tip),
		Tone:    tone,
	}
}

func buildModelsKPINode(m uiMessages, s SettingsSnapshot) uischema.Node {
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
	return uischema.Node{
		Kind:    uischema.NodeKV,
		Key:     m.kpiModelsLabel,
		Value:   fmt.Sprintf("%d", len(s.Models)),
		Tooltip: SanitizeTooltip(tip),
		Tone:    tone,
	}
}

func buildQuotaAndModelsTab(m uiMessages, s SettingsSnapshot, nowMs int64) []uischema.Node {
	nodes := []uischema.Node{
		{Kind: uischema.NodeDivider, Label: m.tabQuotaModels},
	}
	nodes = append(nodes, buildQuotaGroup(m, s, nowMs)...)
	nodes = append(nodes, uischema.Node{Kind: uischema.NodeDivider})
	nodes = append(nodes, buildModelsGroup(m, s)...)
	return nodes
}

func buildQuotaGroup(m uiMessages, s SettingsSnapshot, nowMs int64) []uischema.Node {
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

	nodes := []uischema.Node{
		{
			Kind:  uischema.NodeRow,
			Gap:   8,
			Align: "between",
			Wrap:  true,
			Children: []uischema.Node{
				{Kind: uischema.NodeText, Text: SanitizeText(statusText), Muted: true},
				{Kind: uischema.NodeButton, ID: ActionReadQuota, Label: m.btnQueryQuota, Style: uischema.StyleSecondary},
			},
		},
	}

	if msg := strings.TrimSpace(s.RateLimitsError); msg != "" {
		tone := uischema.ToneDanger
		if s.RateLimitsAuthRequired {
			tone = uischema.ToneWarning
			if !strings.Contains(msg, "`"+codexLoginCommand+"`") {
				msg = fmt.Sprintf(m.authAppendFmt, msg, codexLoginCommand)
			}
		}
		nodes = append(nodes, uischema.Node{
			Kind: uischema.NodeCallout,
			Text: SanitizeText(msg),
			Tone: tone,
		})
	}

	if s.RateLimits == nil {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeText,
			Text:  m.quotaEmptyText,
			Muted: true,
		})
		return nodes
	}

	windowCount := 0
	if s.RateLimits.Primary != nil && isValidPercent(s.RateLimits.Primary.UsedPercent) {
		nodes = append(nodes, buildSettingsQuotaProgress(m, m.quotaPrimaryFallback, s.RateLimits.Primary, nowMs))
		windowCount++
	}
	if s.RateLimits.Secondary != nil && isValidPercent(s.RateLimits.Secondary.UsedPercent) {
		nodes = append(nodes, buildSettingsQuotaProgress(m, m.quotaSecondaryFallback, s.RateLimits.Secondary, nowMs))
		windowCount++
	}
	if windowCount == 0 {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeText,
			Text:  m.quotaNoWindowsText,
			Muted: true,
		})
	}
	return nodes
}

func buildSettingsQuotaProgress(m uiMessages, fallbackLabel string, win *protocol.AccountRateLimitWindow, nowMs int64) uischema.Node {
	used := clampPercent(win.UsedPercent)
	remaining := clampPercent(float64(100 - used))
	tone := uischema.ToneSuccess
	if remaining <= 10 {
		tone = uischema.ToneDanger
	} else if remaining <= 25 {
		tone = uischema.ToneWarning
	}
	label := formatWindowLabel(m, win.WindowDurationMins, fallbackLabel) + m.quotaRemainingSuffix
	tip := fmt.Sprintf(m.usedOnlyFmt, used)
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
