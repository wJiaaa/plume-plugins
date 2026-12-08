// native_settings.go 将 Antigravity 插件状态映射为 enginekit.NativeSettingsSpec 并构建原生设置页文档。
package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/quota"
	"github.com/wJiaaa/plume/pkg/pluginapi"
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
	Commands         []acpkit.SlashCommand
	ModelsFromCache  bool
	ModelsCachedAtMs int64
	ModelsError      string
	ModelsLoading    bool
	Form             SettingsFormValues
	FormError        string
	FormSuccess      string
	Now              time.Time
}

// BuildNativeSettingsDocument 委托 enginekit.BuildNativeSettingsDocument 构建符合 uischema v2 契约的原生设置页文档。
func BuildNativeSettingsDocument(st NativeSettingsState) uischema.Document {
	m := messagesFor(st.Locale)
	now := st.Now
	if now.IsZero() {
		now = time.Now()
	}

	var fetchedAt time.Time
	var quotaWins []enginekit.QuotaWindow
	if st.UsageSnapshot != nil {
		if st.UsageSnapshot.FetchedAtMs > 0 {
			fetchedAt = time.UnixMilli(st.UsageSnapshot.FetchedAtMs)
		}
		quotaWins = make([]enginekit.QuotaWindow, 0, len(st.UsageSnapshot.Windows))
		for _, w := range st.UsageSnapshot.Windows {
			lbl := localizeWindowLabel(m, w, m.quotaWindowFallback)
			group := localizeGroupName(m, w.Group)
			quotaWins = append(quotaWins, enginekit.QuotaWindow{
				Group:            group,
				Label:            lbl,
				RemainingPercent: w.RemainingPercent,
				WindowHours:      w.WindowHours,
				ResetAt:          parseResetTime(w.ResetAt),
				Tooltip:          formatResetTooltip(st.Locale, w, now),
			})
		}
	}

	models := make([]pluginapi.EngineModel, 0, len(st.Models))
	for _, mod := range st.Models {
		opts := make([]pluginapi.EngineThinkingOption, 0, len(mod.ThinkingOptions))
		for _, t := range mod.ThinkingOptions {
			opts = append(opts, pluginapi.EngineThinkingOption{
				ID:        t,
				Label:     t,
				IsDefault: t == mod.DefaultThinking,
			})
		}
		models = append(models, pluginapi.EngineModel{
			EngineID:         antigravity.EngineID,
			ModelID:          mod.ID,
			Name:             mod.Name,
			ContextWindow:    mod.ContextWindow,
			SupportsThinking: len(opts) > 0,
			ThinkingOptions:  opts,
			SupportsImages:   mod.SupportsVision,
		})
	}

	return enginekit.BuildNativeSettingsDocument(enginekit.NativeSettingsSpec{
		SlotID:           SettingsSlotID,
		Title:            "Antigravity (ACP)",
		Subtitle:         m.settingsSubtitle,
		Icon:             "gemini",
		Priority:         20,
		Locale:           st.Locale,
		Now:              now,
		KPIs:             buildSettingsKPIs(m, st),
		Alerts:           buildSettingsAlerts(m, st),
		TopActionID:      ActionRecheck,
		TopActionLabel:   m.btnRecheck,
		TopActionTooltip: m.btnRecheckTip,
		PreferenceNodes:  buildPreferenceNodes(m, st),
		SaveActionID:     ActionSaveSettings,
		FormError:        st.FormError,
		FormSuccess:      st.FormSuccess,
		Quota: &enginekit.QuotaSectionSpec{
			ActionID:      ActionQueryUsage,
			Loading:       st.UsageLoading,
			Disabled:      !st.CLI.Supported,
			CircuitOpen:   st.UsageCircuitOpen,
			CircuitReason: st.UsageCircuitMsg,
			Error:         st.UsageError,
			FetchedAt:     fetchedAt,
			Windows:       quotaWins,
			MaxWindows:    maxDisplayUsageWindows,
		},
		Models:          models,
		ModelsFromCache: st.ModelsFromCache,
		ModelsLoading:   st.ModelsLoading,
		ModelsDisabled:  !st.CLI.Supported,
		ModelsError:     st.ModelsError,
		RefreshActionID: ActionRefreshModels,
		MaxModelsShown:  maxDisplayModels,
		Diagnostics:     buildDiagnosticItems(m, st),
		DiagnosticsHelp: &enginekit.CalloutSpec{
			Title: m.diagLoginTitle,
			Text:  fmt.Sprintf(m.diagLoginTextFmt, antigravity.AgyLoginCommand),
			Tone:  uischema.ToneInfo,
		},
	})
}

func buildSettingsKPIs(m uiMessages, st NativeSettingsState) []enginekit.KPISpec {
	cliVal := m.kpiCLINotFound
	cliTone := uischema.ToneDanger
	if st.CLI.Found {
		ver := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(st.CLI.Version), "v"), "V")
		switch {
		case ver != "":
			cliVal = "v" + ver
		case st.CLI.Supported:
			cliVal = m.kpiCLIReady
		default:
			cliVal = m.kpiCLIOld
		}
		if !st.CLI.Supported || strings.TrimSpace(st.AuthWarning) != "" {
			cliTone = uischema.ToneWarning
		} else {
			cliTone = uischema.ToneSuccess
		}
	}

	quotaVal := m.kpiQuotaUnqueried
	quotaTone := uischema.ToneNeutral
	quotaTip := m.kpiQuotaManualOnly
	switch {
	case st.UsageCircuitOpen:
		quotaVal = m.kpiQuotaBroken
		quotaTone = uischema.ToneWarning
	case st.UsageSnapshot != nil && len(st.UsageSnapshot.Windows) > 0:
		w := pickMostConstrainedWindow(st.UsageSnapshot.Windows)
		rem := enginekit.ClampPercent(w.RemainingPercent)
		group := localizeGroupName(m, w.Group)
		if group != "" {
			quotaVal = fmt.Sprintf(m.kpiRemainingGroupFmt, group, rem)
		} else {
			quotaVal = fmt.Sprintf(m.kpiRemainingFmt, rem)
		}
		quotaTone = enginekit.ToneForRemainingPercent(rem)
		if st.UsageSnapshot.FetchedAtMs > 0 {
			quotaTip = time.UnixMilli(st.UsageSnapshot.FetchedAtMs).Local().Format("15:04")
		}
	}

	modelsTip := m.kpiModelsUnprobed
	modelsTone := uischema.ToneNeutral
	if len(st.Models) > 0 {
		modelsTone = uischema.ToneInfo
		if st.ModelsFromCache {
			modelsTip = m.kpiModelsCache
		} else {
			modelsTip = m.kpiModelsLive
		}
	}

	return []enginekit.KPISpec{
		{Key: m.kpiCLILabel, Value: cliVal, Tooltip: fmt.Sprintf(m.kpiCLITipFmt, st.ActiveProfiles, st.ActiveTurns), Tone: cliTone},
		{Key: m.kpiQuotaLabel, Value: quotaVal, Tooltip: quotaTip, Tone: quotaTone},
		{Key: m.kpiModelsLabel, Value: fmt.Sprintf("%d", len(st.Models)), Tooltip: modelsTip, Tone: modelsTone},
	}
}

func buildSettingsAlerts(m uiMessages, st NativeSettingsState) []enginekit.CalloutSpec {
	var alerts []enginekit.CalloutSpec
	cliErr := strings.TrimSpace(st.CLI.Error)
	if cliErr == "" && !st.CLI.Found {
		cliErr = m.cliMissingErr
	}
	if cliErr != "" {
		alerts = append(alerts, enginekit.CalloutSpec{Title: m.cliStatusErrTitle, Text: cliErr, Tone: uischema.ToneDanger})
	}
	if warn := strings.TrimSpace(st.SSHWarning); warn != "" {
		if !strings.Contains(warn, "`") {
			warn = fmt.Sprintf(m.sshWarnLoginFmt, warn, antigravity.AgyLoginCommand)
		}
		alerts = append(alerts, enginekit.CalloutSpec{Title: m.sshWarnTitle, Text: warn, Tone: uischema.ToneWarning})
	}
	if authWarn := strings.TrimSpace(st.AuthWarning); authWarn != "" {
		if !strings.Contains(authWarn, "`") {
			authWarn = fmt.Sprintf(m.authWarnLoginFmt, authWarn, antigravity.AgyLoginCommand)
		}
		alerts = append(alerts, enginekit.CalloutSpec{Title: m.authWarnTitle, Text: authWarn, Tone: uischema.ToneWarning})
	}
	if st.UsageCircuitOpen {
		msg := strings.TrimSpace(st.UsageCircuitMsg)
		if msg == "" {
			msg = m.circuitSettingsDefault
		}
		alerts = append(alerts, enginekit.CalloutSpec{Title: m.circuitTitle, Text: msg, Tone: uischema.ToneWarning})
	}
	return alerts
}

func buildPreferenceNodes(m uiMessages, st NativeSettingsState) []uischema.Node {
	sandboxVal := normalizeSelectValue(st.Form.SandboxMode, []string{"workspace-write", "read-only", "none"}, "workspace-write")
	policyVal := normalizeSelectValue(st.Form.PermissionPolicy, []string{"follow", "ask", "auto"}, "follow")
	autoTitleVal := normalizeSelectValue(st.Form.AutoTitleMode, []string{"native_only", "dedicated"}, "native_only")

	return []uischema.Node{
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
			Value:       enginekit.SanitizeUIText(st.Form.OverridePath, ""),
		},
		{
			Kind:        uischema.NodeInput,
			ID:          FieldExtraBlockedRoots,
			Label:       m.fieldBlockedRoots,
			Placeholder: "/Users/me/private-keys",
			Tooltip:     m.tipBlockedRoots,
			Value:       enginekit.SanitizeUIText(st.Form.ExtraBlockedRoots, ""),
			Multiline:   true,
		},
	}
}

func buildDiagnosticItems(m uiMessages, st NativeSettingsState) []enginekit.KVItem {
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

	return []enginekit.KVItem{
		{Key: m.diagCLIPath, Value: pathVal, Mono: true},
		{Key: m.diagCLIVersion, Value: verVal, Mono: true},
		{Key: m.diagPlatform, Value: platVal, Mono: true},
		{Key: m.diagPool, Value: fmt.Sprintf(m.diagPoolFmt, st.ActiveProfiles, st.ActiveTurns), Mono: true},
		{Key: m.diagCommands, Value: cmdSummary, Mono: true},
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
