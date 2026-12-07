// native_settings_sections.go 构建 Antigravity 原生设置页的偏好与安全表单、模型目录与运行诊断区块。
package ui

import (
	"fmt"
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func buildPreferencesTab(m uiMessages, st NativeSettingsState) []uischema.Node {
	sandboxVal := normalizeSelectValue(st.Form.SandboxMode, []string{"workspace-write", "read-only", "none"}, "workspace-write")
	policyVal := normalizeSelectValue(st.Form.PermissionPolicy, []string{"follow", "ask", "auto"}, "follow")
	autoTitleVal := normalizeSelectValue(st.Form.AutoTitleMode, []string{"native_only", "dedicated"}, "native_only")

	nodes := []uischema.Node{
		{Kind: uischema.NodeDivider, Label: m.tabPrefs},
		{
			Kind:    uischema.NodeSelect,
			ID:      FieldSandboxMode,
			Label:   m.fieldSandbox,
			Value:   sandboxVal,
			Tooltip: sandboxModeTooltip(m, sandboxVal),
			Options: []uischema.Option{
				{ID: "workspace-write", Label: m.optSandboxWrite},
				{ID: "read-only", Label: m.optSandboxReadOnly},
				{ID: "none", Label: m.optSandboxNone},
			},
		},
		{
			Kind:    uischema.NodeSelect,
			ID:      FieldPermissionPolicy,
			Label:   m.fieldPolicy,
			Value:   policyVal,
			Tooltip: permissionPolicyTooltip(m, policyVal),
			Options: []uischema.Option{
				{ID: "follow", Label: m.optPolicyFollow},
				{ID: "ask", Label: m.optPolicyAsk},
				{ID: "auto", Label: m.optPolicyAuto},
			},
		},
		{
			Kind:    uischema.NodeSelect,
			ID:      FieldAutoTitleMode,
			Label:   m.fieldAutoTitle,
			Value:   autoTitleVal,
			Tooltip: autoTitleModeTooltip(m, autoTitleVal),
			Options: []uischema.Option{
				{ID: "native_only", Label: m.optAutoTitleNative},
				{ID: "dedicated", Label: m.optAutoTitleDedicated},
			},
		},
		{Kind: uischema.NodeDivider},
		{
			Kind:        uischema.NodeInput,
			ID:          FieldOverridePath,
			Label:       m.fieldOverridePath,
			Placeholder: m.phOverridePath,
			Tooltip:     m.tipOverridePath,
			Value:       sanitizeText(st.Form.OverridePath, ""),
		},
		{
			Kind:        uischema.NodeInput,
			ID:          FieldExtraBlockedRoots,
			Label:       m.fieldBlockedRoots,
			Placeholder: "/Users/me/private-keys",
			Tooltip:     m.tipBlockedRoots,
			Value:       sanitizeText(st.Form.ExtraBlockedRoots, ""),
			Multiline:   true,
		},
	}

	if errMsg := strings.TrimSpace(st.FormError); errMsg != "" {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Tone:  uischema.ToneDanger,
			Title: m.formErrTitle,
			Text:  sanitizeText(errMsg, m.formErrFallback),
		})
	} else if okMsg := strings.TrimSpace(st.FormSuccess); okMsg != "" {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Tone:  uischema.ToneSuccess,
			Title: m.formOKTitle,
			Text:  sanitizeText(okMsg, m.formOKFallback),
		})
	}

	nodes = append(nodes, uischema.Node{
		Kind:  uischema.NodeRow,
		Align: "end",
		Gap:   8,
		Children: []uischema.Node{
			{
				Kind:  uischema.NodeButton,
				ID:    ActionSaveSettings,
				Label: m.btnSaveSettings,
				Style: uischema.StylePrimary,
			},
		},
	})
	return nodes
}

func buildCatalogGroup(m uiMessages, st NativeSettingsState) []uischema.Node {
	srcBadge := uischema.Node{Kind: uischema.NodeBadge, Text: m.modelsBadgeUnprobed, Tone: uischema.ToneNeutral}
	if len(st.Models) > 0 {
		if st.ModelsFromCache {
			srcBadge = uischema.Node{Kind: uischema.NodeBadge, Text: fmt.Sprintf(m.modelsBadgeCacheFmt, len(st.Models)), Tone: uischema.ToneInfo}
		} else {
			srcBadge = uischema.Node{Kind: uischema.NodeBadge, Text: fmt.Sprintf(m.modelsBadgeLiveFmt, len(st.Models)), Tone: uischema.ToneSuccess}
		}
	}
	btnLabel := m.btnRefreshModels
	if st.ModelsLoading {
		btnLabel = m.btnProbing
	}

	nodes := []uischema.Node{
		{
			Kind:  uischema.NodeRow,
			Align: "between",
			Gap:   8,
			Wrap:  true,
			Children: []uischema.Node{
				srcBadge,
				{
					Kind:     uischema.NodeButton,
					ID:       ActionRefreshModels,
					Label:    btnLabel,
					Style:    uischema.StyleSecondary,
					Disabled: st.ModelsLoading || !st.CLI.Supported,
				},
			},
		},
	}

	if errMsg := strings.TrimSpace(st.ModelsError); errMsg != "" {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Tone:  uischema.ToneDanger,
			Title: m.modelsErrTitle,
			Text:  sanitizeText(errMsg, m.modelsErrFallback),
		})
	}

	if len(st.Models) == 0 {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeText,
			Text:  m.modelsEmptyText,
			Muted: true,
		})
		return nodes
	}

	limit := len(st.Models)
	if limit > maxDisplayModels {
		limit = maxDisplayModels
	}
	for i := 0; i < limit; i++ {
		mod := st.Models[i]
		details := make([]string, 0, 3)
		if mod.ID != "" {
			details = append(details, mod.ID)
		}
		if mod.ContextWindow > 0 {
			details = append(details, formatContextWindow(mod.ContextWindow))
		}
		if len(mod.ThinkingOptions) > 0 {
			details = append(details, m.thinkingPrefix+strings.Join(mod.ThinkingOptions, "/"))
		}
		val := strings.Join(details, " · ")
		if val == "" {
			val = mod.ID
		}
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeKV,
			Key:   sanitizeLabel(mod.Name, mod.ID),
			Value: sanitizeText(val, "-"),
			Mono:  true,
		})
	}
	if len(st.Models) > maxDisplayModels {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeText,
			Text:  fmt.Sprintf(m.modelsMoreFmt, len(st.Models)-maxDisplayModels),
			Muted: true,
		})
	}
	return nodes
}

func buildDiagnosticsTab(m uiMessages, st NativeSettingsState) []uischema.Node {
	pathVal := st.CLI.Path
	if pathVal == "" {
		pathVal = m.kpiCLINotFound
	}
	verVal := st.CLI.Version
	if verVal == "" {
		verVal = m.diagUnknown
	}
	verVal = fmt.Sprintf(m.diagVersionFmt, verVal, antigravity.MinVersion)

	platVal := st.CLI.Platform
	if platVal == "" {
		platVal = "unknown"
	}
	if st.CLI.Fingerprint != "" {
		fp := st.CLI.Fingerprint
		if len(fp) > 16 {
			fp = fp[:16]
		}
		platVal = fmt.Sprintf("%s / %s", platVal, fp)
	}

	cmdSummary := m.diagCommandsNone
	if len(st.Commands) > 0 {
		names := make([]string, 0, len(st.Commands))
		for _, c := range st.Commands {
			names = append(names, "/"+strings.TrimLeft(c.Name, "/"))
		}
		cmdSummary = strings.Join(names, ", ") + m.diagCommandsSuffix
	}

	return []uischema.Node{
		{Kind: uischema.NodeDivider, Label: m.tabDiagnostics},
		{Kind: uischema.NodeKV, Key: m.diagCLIPath, Value: sanitizeText(pathVal, "-"), Mono: true},
		{Kind: uischema.NodeKV, Key: m.diagCLIVersion, Value: sanitizeText(verVal, "-"), Mono: true},
		{Kind: uischema.NodeKV, Key: m.diagPlatform, Value: sanitizeText(platVal, "-"), Mono: true},
		{
			Kind:  uischema.NodeKV,
			Key:   m.diagPool,
			Value: fmt.Sprintf(m.diagPoolFmt, st.ActiveProfiles, st.ActiveTurns),
			Mono:  true,
		},
		{Kind: uischema.NodeKV, Key: m.diagCommands, Value: sanitizeText(cmdSummary, "-"), Mono: true},
		{
			Kind:  uischema.NodeCallout,
			Tone:  uischema.ToneInfo,
			Title: m.diagLoginTitle,
			Text:  fmt.Sprintf(m.diagLoginTextFmt, antigravity.AgyLoginCommand),
		},
	}
}

func sandboxModeTooltip(m uiMessages, mode string) string {
	switch mode {
	case "read-only":
		return m.tipSandboxReadOnly
	case "none":
		return m.tipSandboxNone
	default:
		return m.tipSandboxWrite
	}
}

func permissionPolicyTooltip(m uiMessages, policy string) string {
	switch policy {
	case "ask":
		return m.tipPolicyAsk
	case "auto":
		return m.tipPolicyAuto
	default:
		return m.tipPolicyFollow
	}
}

func autoTitleModeTooltip(m uiMessages, mode string) string {
	if mode == "dedicated" {
		return m.tipAutoTitleDedicated
	}
	return m.tipAutoTitleNative
}

func normalizeSelectValue(cur string, allowed []string, fallback string) string {
	trimmed := strings.TrimSpace(cur)
	for _, a := range allowed {
		if trimmed == a {
			return trimmed
		}
	}
	return fallback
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
