// settings_ui_sections.go 构建 Codex 原生设置页的偏好与安全、可用模型目录及运行诊断区块。
package plugin

import (
	"fmt"
	"math"
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/host"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func buildPreferencesTab(m uiMessages, form SettingsFormDraft) []uischema.Node {
	effortVal, effortOpts := buildEffortSelectOptions(m, form.DefaultEffort)
	nodes := []uischema.Node{
		{Kind: uischema.NodeDivider, Label: m.tabPrefs},
		{
			Kind:    uischema.NodeSelect,
			ID:      ControlDefaultEffort,
			Label:   m.fieldEffort,
			Value:   effortVal,
			Options: effortOpts,
			Tooltip: m.tipEffort,
		},
	}
	if form.DefaultEffortErr != "" {
		nodes = append(nodes, uischema.Node{Kind: uischema.NodeText, Text: SanitizeText(form.DefaultEffortErr), Tone: uischema.ToneDanger})
	}

	nodes = append(nodes,
		uischema.Node{
			Kind:    uischema.NodeToggle,
			ID:      ControlFastMode,
			Label:   m.fieldFastMode,
			Value:   form.FastMode,
			Tooltip: m.tipFastMode,
		},
		uischema.Node{Kind: uischema.NodeDivider},
		uischema.Node{
			Kind:        uischema.NodeInput,
			ID:          ControlOverridePath,
			Label:       m.fieldOverridePath,
			Value:       SanitizeText(form.OverridePath),
			Placeholder: m.phOverridePath,
			Tooltip:     m.tipOverridePath,
		},
	)
	if form.OverridePathErr != "" {
		nodes = append(nodes, uischema.Node{Kind: uischema.NodeText, Text: SanitizeText(form.OverridePathErr), Tone: uischema.ToneDanger})
	}

	nodes = append(nodes, uischema.Node{
		Kind:        uischema.NodeInput,
		ID:          ControlExtraArgs,
		Label:       m.fieldExtraArgs,
		Value:       SanitizeText(form.ExtraArgsText),
		Placeholder: m.phExtraArgs,
		Tooltip:     m.tipExtraArgs,
	})
	if form.ExtraArgsErr != "" {
		nodes = append(nodes, uischema.Node{Kind: uischema.NodeText, Text: SanitizeText(form.ExtraArgsErr), Tone: uischema.ToneDanger})
	}

	if form.FeedbackMessage != "" {
		tone := form.FeedbackTone
		if !tone.Valid() {
			tone = uischema.ToneInfo
		}
		nodes = append(nodes, uischema.Node{
			Kind: uischema.NodeCallout,
			Text: SanitizeText(form.FeedbackMessage),
			Tone: tone,
		})
	}

	nodes = append(nodes, uischema.Node{
		Kind:  uischema.NodeRow,
		Align: "end",
		Gap:   8,
		Children: []uischema.Node{
			{Kind: uischema.NodeButton, ID: ActionSaveSettings, Label: m.btnSaveSettings, Style: uischema.StylePrimary},
		},
	})
	return nodes
}

func buildModelsGroup(m uiMessages, s SettingsSnapshot) []uischema.Node {
	badgeText := m.modelsBadgeUnloaded
	badgeTone := uischema.ToneNeutral
	if len(s.Models) > 0 {
		src := m.modelsSrcLive
		if s.ModelsFromCache {
			src = m.modelsSrcCache
		}
		badgeText = fmt.Sprintf(m.modelsBadgeFmt, len(s.Models), src)
		badgeTone = uischema.ToneInfo
	}

	nodes := []uischema.Node{
		{
			Kind:  uischema.NodeRow,
			Gap:   8,
			Align: "between",
			Wrap:  true,
			Children: []uischema.Node{
				{Kind: uischema.NodeBadge, Text: SanitizeLabel(badgeText), Tone: badgeTone},
				{Kind: uischema.NodeButton, ID: ActionRefreshModels, Label: m.btnRefreshModels, Style: uischema.StyleSecondary},
			},
		},
	}

	if errMsg := strings.TrimSpace(s.ModelsError); errMsg != "" {
		nodes = append(nodes, uischema.Node{
			Kind: uischema.NodeCallout,
			Text: SanitizeText(errMsg),
			Tone: uischema.ToneWarning,
		})
	}

	if len(s.Models) == 0 {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeText,
			Text:  m.modelsEmptyText,
			Muted: true,
		})
		return nodes
	}

	limit := len(s.Models)
	if limit > maxSettingsModelsShown {
		limit = maxSettingsModelsShown
	}
	for i := 0; i < limit; i++ {
		mod := s.Models[i]
		key := strings.TrimSpace(mod.Name)
		if key == "" {
			key = mod.ModelID
		}
		parts := []string{mod.ModelID}
		if mod.ContextWindow > 0 {
			parts = append(parts, formatContextWindow(mod.ContextWindow))
		}
		if len(mod.ThinkingOptions) > 0 {
			efforts := make([]string, 0, len(mod.ThinkingOptions))
			for _, opt := range mod.ThinkingOptions {
				efforts = append(efforts, opt.ID)
			}
			parts = append(parts, m.thinkingPrefix+strings.Join(efforts, "/"))
		}
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeKV,
			Key:   SanitizeLabel(key),
			Value: SanitizeText(strings.Join(parts, " · ")),
			Mono:  true,
		})
	}
	if len(s.Models) > maxSettingsModelsShown {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeText,
			Text:  fmt.Sprintf(m.modelsMoreFmt, len(s.Models)-maxSettingsModelsShown),
			Muted: true,
		})
	}
	return nodes
}

func buildDiagnosticsTab(m uiMessages, s SettingsSnapshot) []uischema.Node {
	cliPath := m.kpiCLINotFound
	if s.CLI.Found && strings.TrimSpace(s.CLI.Path) != "" {
		cliPath = s.CLI.Path
	}
	cliVer := m.diagUnknown
	if s.CLI.Found && s.CLI.Version != nil && strings.TrimSpace(*s.CLI.Version) != "" {
		cliVer = *s.CLI.Version
	}
	codexHome := m.diagUninitialized
	if s.HostStatus.CodexHome != nil && strings.TrimSpace(*s.HostStatus.CodexHome) != "" {
		codexHome = *s.HostStatus.CodexHome
	}
	userAgent := "-"
	if s.HostStatus.UserAgent != nil && strings.TrimSpace(*s.HostStatus.UserAgent) != "" {
		userAgent = *s.HostStatus.UserAgent
	}

	return []uischema.Node{
		{Kind: uischema.NodeDivider, Label: m.tabDiagnostics},
		{Kind: uischema.NodeKV, Key: m.diagCLIPath, Value: SanitizeText(cliPath), Mono: true},
		{Kind: uischema.NodeKV, Key: m.diagCLIVersion, Value: SanitizeText(cliVer), Mono: true},
		{Kind: uischema.NodeKV, Key: m.diagAppServer, Value: SanitizeText(formatHostStateText(m, s.HostStatus)), Mono: true},
		{Kind: uischema.NodeKV, Key: "$CODEX_HOME", Value: SanitizeText(codexHome), Mono: true},
		{Kind: uischema.NodeKV, Key: m.diagActiveTurns, Value: fmt.Sprintf("%d", s.ActiveTurns), Mono: true},
		{Kind: uischema.NodeKV, Key: m.diagUserAgent, Value: SanitizeText(userAgent), Mono: true},
		{
			Kind:  uischema.NodeCallout,
			Tone:  uischema.ToneInfo,
			Title: m.diagLoginTitle,
			Text:  fmt.Sprintf(m.diagLoginTextFmt, codexLoginCommand),
		},
	}
}

func buildEffortSelectOptions(m uiMessages, current string) (string, []uischema.Option) {
	opts := []uischema.Option{
		{ID: "auto", Label: m.optEffortAuto},
		{ID: "low", Label: m.optEffortLow},
		{ID: "medium", Label: m.optEffortMedium},
		{ID: "high", Label: m.optEffortHigh},
		{ID: "xhigh", Label: m.optEffortXHigh},
	}
	norm := strings.ToLower(strings.TrimSpace(current))
	if norm == "" {
		norm = "auto"
	}
	for _, o := range opts {
		if o.ID == norm {
			return norm, opts
		}
	}
	switch norm {
	case "none":
		opts = append(opts, uischema.Option{ID: "none", Label: m.optEffortNone})
		return norm, opts
	case "minimal":
		opts = append(opts, uischema.Option{ID: "minimal", Label: m.optEffortMinimal})
		return norm, opts
	case "max":
		opts = append(opts, uischema.Option{ID: "max", Label: m.optEffortMax})
		return norm, opts
	case "ultra":
		opts = append(opts, uischema.Option{ID: "ultra", Label: m.optEffortUltra})
		return norm, opts
	default:
		return "auto", opts
	}
}

func formatHostStateText(m uiMessages, st host.Status) string {
	switch st.State {
	case "running":
		if st.PID != nil && *st.PID > 0 {
			return fmt.Sprintf(m.hostRunningPIDFmt, *st.PID)
		}
		return m.hostRunning
	case "starting":
		return m.hostStarting
	default:
		return m.hostIdle
	}
}

func formatContextWindow(tokens int) string {
	if tokens >= 1000000 {
		return fmt.Sprintf("%.1fM", float64(tokens)/1000000.0)
	}
	if tokens >= 1000 {
		return fmt.Sprintf("%dk", tokens/1000)
	}
	return fmt.Sprintf("%d", tokens)
}

func pickPrimaryQuotaWindow(snap *protocol.AccountRateLimitSnapshot) *protocol.AccountRateLimitWindow {
	if snap == nil {
		return nil
	}
	if snap.Primary != nil && isValidPercent(snap.Primary.UsedPercent) {
		return snap.Primary
	}
	if snap.Secondary != nil && isValidPercent(snap.Secondary.UsedPercent) {
		return snap.Secondary
	}
	return nil
}

func quotaToneForRemaining(remaining int) uischema.Tone {
	switch {
	case remaining <= 10:
		return uischema.ToneDanger
	case remaining <= 25:
		return uischema.ToneWarning
	default:
		return uischema.ToneSuccess
	}
}

func formatShortWindowPrefix(mins *float64) string {
	if mins == nil || math.IsNaN(*mins) || math.IsInf(*mins, 0) || *mins <= 0 {
		return ""
	}
	m := int(math.Round(*mins))
	if m >= 1440 && m%1440 == 0 {
		return fmt.Sprintf("%dd", m/1440)
	}
	if m >= 60 && m%60 == 0 {
		return fmt.Sprintf("%dh", m/60)
	}
	return fmt.Sprintf("%dm", m)
}
