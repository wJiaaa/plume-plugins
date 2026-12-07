// native_settings.go 构建 Antigravity 原生设置页（SlotNativeSettings），
// 负责设置页顶层文档拼装、顶部 3-KPI 摘要与告警，以及「配额与模型」标签页的配额区块。
package ui

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/acp"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/quota"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	SettingsSlotID = "acp-settings"

	ActionRecheck       = "recheck"
	ActionQueryUsage    = "query_usage"
	ActionRefreshModels = "refresh_models"
	ActionSaveSettings  = "save_settings"

	FieldOverridePath      = "override_path"
	FieldSandboxMode       = "sandbox_mode"
	FieldPermissionPolicy  = "permission_policy"
	FieldAutoTitleMode     = "auto_title_mode"
	FieldExtraBlockedRoots = "extra_blocked_roots"

	maxDisplayModels       = 16
	maxDisplayUsageWindows = 8
)

// SettingsFormValues 表示原生设置页表单的当前展示值。
type SettingsFormValues struct {
	OverridePath      string
	SandboxMode       string
	PermissionPolicy  string
	AutoTitleMode     string
	ExtraBlockedRoots string
}

// NativeSettingsState 聚合生成 native_settings 原生 UI 文档所需的全部状态。
type NativeSettingsState struct {
	Locale           string
	CLI              antigravity.VersionCheckResult
	SSHWarning       string
	AuthWarning      string
	ActiveProfiles   int
	ActiveTurns      int
	UsageSnapshot    *quota.UsageSnapshot
	UsageCircuitOpen bool
	UsageCircuitMsg  string
	UsageError       string
	UsageLoading     bool
	Models           []antigravity.DiscoveredModel
	Commands         []acp.SlashCommand
	ModelsFromCache  bool
	ModelsCachedAtMs int64
	ModelsError      string
	ModelsLoading    bool
	Form             SettingsFormValues
	FormError        string
	FormSuccess      string
	Now              time.Time
}

// BuildNativeSettingsDocument 构建并通过所有长度、节点数、控件数与合法性约束的 native_settings 文档。
func BuildNativeSettingsDocument(st NativeSettingsState) uischema.Document {
	m := messagesFor(st.Locale)
	now := st.Now
	if now.IsZero() {
		now = time.Now()
	}

	nodes := make([]uischema.Node, 0, 56)
	nodes = append(nodes, buildPreambleSection(m, st)...)
	nodes = append(nodes, buildPreferencesTab(m, st)...)
	nodes = append(nodes, buildQuotaAndModelsTab(m, st, now)...)
	nodes = append(nodes, buildDiagnosticsTab(m, st)...)

	return uischema.Document{
		SchemaVersion: uischema.SchemaVersion,
		Slot:          uischema.SlotNativeSettings,
		ID:            SettingsSlotID,
		Title:         "Antigravity (ACP)",
		Subtitle:      sanitizeTooltip(m.settingsSubtitle),
		Icon:          "gemini",
		Priority:      20,
		Nodes:         nodes,
	}
}

func buildPreambleSection(m uiMessages, st NativeSettingsState) []uischema.Node {
	nodes := []uischema.Node{
		buildCLIKPINode(m, st),
		buildUsageKPINode(m, st),
		buildModelsKPINode(m, st),
	}

	cliErr := strings.TrimSpace(st.CLI.Error)
	if cliErr == "" && !st.CLI.Found {
		cliErr = m.cliMissingErr
	}
	if cliErr != "" {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Tone:  uischema.ToneDanger,
			Title: m.cliStatusErrTitle,
			Text:  sanitizeText(cliErr, m.cliCheckHint),
		})
	} else if st.CLI.Found && st.CLI.Supported && st.CLI.Outdated {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Tone:  uischema.ToneWarning,
			Title: m.cliOutdatedTitle,
			Text:  sanitizeText(fmt.Sprintf(m.cliOutdatedTextFmt, st.CLI.Version, antigravity.RecommendedMinVersion), m.cliCheckHint),
		})
	}
	if warn := strings.TrimSpace(st.SSHWarning); warn != "" {
		if !strings.Contains(warn, "`") {
			warn = fmt.Sprintf(m.sshWarnLoginFmt, warn, antigravity.AgyLoginCommand)
		}
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Tone:  uischema.ToneWarning,
			Title: m.sshWarnTitle,
			Text:  sanitizeText(warn, m.sshWarnFallback),
		})
	}
	if authWarn := strings.TrimSpace(st.AuthWarning); authWarn != "" {
		if !strings.Contains(authWarn, "`") {
			authWarn = fmt.Sprintf(m.authWarnLoginFmt, authWarn, antigravity.AgyLoginCommand)
		}
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Tone:  uischema.ToneWarning,
			Title: m.authWarnTitle,
			Text:  sanitizeText(authWarn, m.authWarnFallback),
		})
	}
	if st.UsageCircuitOpen {
		msg := strings.TrimSpace(st.UsageCircuitMsg)
		if msg == "" {
			msg = m.circuitSettingsDefault
		}
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Tone:  uischema.ToneWarning,
			Title: m.circuitTitle,
			Text:  sanitizeText(msg, m.circuitFallback),
		})
	}

	nodes = append(nodes, uischema.Node{
		Kind:  uischema.NodeRow,
		Align: "end",
		Gap:   8,
		Children: []uischema.Node{
			{
				Kind:    uischema.NodeButton,
				ID:      ActionRecheck,
				Label:   m.btnRecheck,
				Style:   uischema.StyleGhost,
				Tooltip: m.btnRecheckTip,
			},
		},
	})
	return nodes
}

func buildCLIKPINode(m uiMessages, st NativeSettingsState) uischema.Node {
	val := m.kpiCLINotFound
	tone := uischema.ToneDanger
	if st.CLI.Found {
		ver := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(st.CLI.Version), "v"), "V")
		if ver != "" {
			val = "v" + ver
		} else if st.CLI.Supported {
			val = m.kpiCLIReady
		} else {
			val = m.kpiCLIOld
		}
		switch {
		case !st.CLI.Supported || st.CLI.Outdated || strings.TrimSpace(st.AuthWarning) != "":
			tone = uischema.ToneWarning
		default:
			tone = uischema.ToneSuccess
		}
	}
	return uischema.Node{
		Kind:    uischema.NodeKV,
		Key:     m.kpiCLILabel,
		Value:   sanitizeText(val, "-"),
		Tooltip: sanitizeTooltip(fmt.Sprintf(m.kpiCLITipFmt, st.ActiveProfiles, st.ActiveTurns)),
		Tone:    tone,
	}
}

func buildUsageKPINode(m uiMessages, st NativeSettingsState) uischema.Node {
	val := m.kpiQuotaUnqueried
	tone := uischema.ToneNeutral
	tip := m.kpiQuotaNoPoll

	switch {
	case st.UsageCircuitOpen:
		val = m.kpiQuotaBroken
		tone = uischema.ToneWarning
	case st.UsageSnapshot != nil && len(st.UsageSnapshot.Windows) > 0:
		w := pickMostConstrainedWindow(st.UsageSnapshot.Windows)
		rem := clampPercentValue(w.RemainingPercent)
		group := localizeGroupName(m, w.Group)
		if group != "" {
			val = fmt.Sprintf(m.kpiRemainingGroupFmt, group, rem)
		} else {
			val = fmt.Sprintf(m.kpiRemainingFmt, rem)
		}
		tone = kpiToneForRemaining(rem)
		if st.UsageSnapshot.FetchedAtMs > 0 {
			tip = m.updatedAtPrefix + time.UnixMilli(st.UsageSnapshot.FetchedAtMs).Local().Format("15:04")
		}
	}

	return uischema.Node{
		Kind:    uischema.NodeKV,
		Key:     m.kpiQuotaLabel,
		Value:   sanitizeText(val, "-"),
		Tooltip: sanitizeTooltip(tip),
		Tone:    tone,
	}
}

func buildModelsKPINode(m uiMessages, st NativeSettingsState) uischema.Node {
	tip := m.kpiModelsUnprobed
	tone := uischema.ToneNeutral
	if len(st.Models) > 0 {
		tone = uischema.ToneInfo
		if st.ModelsFromCache {
			tip = m.kpiModelsCache
		} else {
			tip = m.kpiModelsLive
		}
	}
	return uischema.Node{
		Kind:    uischema.NodeKV,
		Key:     m.kpiModelsLabel,
		Value:   fmt.Sprintf("%d", len(st.Models)),
		Tooltip: sanitizeTooltip(tip),
		Tone:    tone,
	}
}

func buildQuotaAndModelsTab(m uiMessages, st NativeSettingsState, now time.Time) []uischema.Node {
	nodes := []uischema.Node{
		{Kind: uischema.NodeDivider, Label: m.tabQuotaModels},
	}
	nodes = append(nodes, buildUsageGroup(m, st, now)...)
	nodes = append(nodes, uischema.Node{Kind: uischema.NodeDivider})
	nodes = append(nodes, buildCatalogGroup(m, st)...)
	return nodes
}

func buildUsageGroup(m uiMessages, st NativeSettingsState, now time.Time) []uischema.Node {
	btnLabel := m.btnQueryQuota
	if st.UsageLoading {
		btnLabel = m.btnQuerying
	}
	statusText := m.quotaNoPollManual
	if st.UsageCircuitOpen {
		statusText = m.quotaBrokenShort
	} else if st.UsageSnapshot != nil && len(st.UsageSnapshot.Windows) > 0 && st.UsageSnapshot.FetchedAtMs > 0 {
		ts := time.UnixMilli(st.UsageSnapshot.FetchedAtMs).Local().Format("15:04")
		statusText = fmt.Sprintf(m.quotaNoPollUpdatedFmt, ts)
	}

	nodes := []uischema.Node{
		{
			Kind:  uischema.NodeRow,
			Align: "between",
			Gap:   8,
			Wrap:  true,
			Children: []uischema.Node{
				{Kind: uischema.NodeText, Text: sanitizeText(statusText, m.kpiQuotaNoPoll), Muted: true},
				{
					Kind:     uischema.NodeButton,
					ID:       ActionQueryUsage,
					Label:    btnLabel,
					Style:    uischema.StyleSecondary,
					Disabled: st.UsageCircuitOpen || st.UsageLoading || !st.CLI.Supported,
				},
			},
		},
	}

	if st.UsageCircuitOpen {
		msg := strings.TrimSpace(st.UsageCircuitMsg)
		if msg == "" {
			msg = m.circuitSettingsDefault
		}
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Tone:  uischema.ToneWarning,
			Title: m.circuitTitle,
			Text:  sanitizeText(msg, m.circuitFallback),
		})
	} else if errMsg := strings.TrimSpace(st.UsageError); errMsg != "" {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Tone:  uischema.ToneWarning,
			Title: m.quotaLastErrTitle,
			Text:  sanitizeText(errMsg, m.retryLater),
		})
	}

	if st.UsageSnapshot == nil || len(st.UsageSnapshot.Windows) == 0 {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeText,
			Text:  m.quotaUnqueriedText,
			Muted: true,
		})
		return nodes
	}

	wins := st.UsageSnapshot.Windows
	if len(wins) > maxDisplayUsageWindows {
		wins = wins[:maxDisplayUsageWindows]
	}
	for i := range wins {
		w := wins[i]
		lbl := localizeWindowLabel(m, w, m.quotaWindowFallback)
		group := localizeGroupName(m, w.Group)
		if group != "" && !strings.Contains(lbl, group) {
			lbl = fmt.Sprintf("%s · %s", group, lbl)
		}
		rem := clampPercentValue(w.RemainingPercent)
		nodes = append(nodes, uischema.Node{
			Kind:    uischema.NodeProgress,
			Label:   sanitizeLabel(lbl, m.quotaWindowFallback),
			Value:   rem,
			Max:     100,
			Tone:    toneForRemaining(rem),
			Tooltip: sanitizeTooltip(formatResetTooltip(m, w, now)),
		})
	}
	return nodes
}

func clampPercentValue(v float64) float64 {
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

func kpiToneForRemaining(remPct float64) uischema.Tone {
	switch {
	case remPct <= 10:
		return uischema.ToneDanger
	case remPct <= 25:
		return uischema.ToneWarning
	default:
		return uischema.ToneSuccess
	}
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
