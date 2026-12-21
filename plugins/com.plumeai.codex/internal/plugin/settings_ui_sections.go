// settings_ui_sections.go 构建 Codex 原生设置页的偏好控件节点与运行诊断键值对。
package plugin

import (
	"fmt"
	"math"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/host"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func buildPreferenceNodes(m uiMessages, form SettingsFormDraft) []uischema.Node {
	effortVal, effortOpts := buildEffortSelectOptions(m, form.DefaultEffort)
	nodes := []uischema.Node{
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
		uischema.Node{
			Kind:    uischema.NodeToggle,
			ID:      ControlAutoMarkRead,
			Label:   m.fieldAutoMarkRead,
			Value:   form.AutoMarkRead,
			Tooltip: m.tipAutoMarkRead,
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

	if form.FeedbackMessage != "" && form.FeedbackTone != uischema.ToneDanger && form.FeedbackTone != uischema.ToneSuccess {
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
	return nodes
}

func buildDiagnosticsItems(m uiMessages, s SettingsSnapshot) []enginekit.KVItem {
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

	return []enginekit.KVItem{
		{Key: m.diagCLIPath, Value: cliPath, Mono: true},
		{Key: m.diagCLIVersion, Value: cliVer, Mono: true},
		{Key: m.diagAppServer, Value: formatHostStateText(m, s.HostStatus), Mono: true},
		{Key: "$CODEX_HOME", Value: codexHome, Mono: true},
		{Key: m.diagActiveTurns, Value: fmt.Sprintf("%d", s.ActiveTurns), Mono: true},
		{Key: m.diagUserAgent, Value: userAgent, Mono: true},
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
