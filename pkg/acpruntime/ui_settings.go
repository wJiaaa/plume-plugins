// ui_settings.go 构建单引擎 ACP 插件的原生设置页文档（复用 enginekit.BuildNativeSettingsDocument）。
package acpruntime

import (
	"fmt"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	ActionRecheck       = "recheck"
	ActionQueryUsage    = "query_usage"
	ActionRefreshModels = "refresh_models"
	ActionSaveSettings  = "save_settings"

	FieldOverridePath              = "override_path"
	FieldAutoTitleMode             = "auto_title_mode"
	FieldDisconnectRecoveryEnabled = "disconnect_recovery_enabled"
	FieldDisconnectMaxRetries      = "disconnect_max_retries"
	FieldSSEStallRecoveryEnabled   = "sse_stall_recovery_enabled"
	FieldSSEStallThresholdSec      = "sse_stall_threshold_sec"
	FieldSSEStallMaxRetries        = "sse_stall_max_retries"
	FieldAutoCompactEnabled        = "auto_compact_enabled"
	FieldAutoCompactThresholdPct   = "auto_compact_threshold_pct"

	maxDisplayModels = 24
)

// SettingsFormValues 表示单引擎原生设置页表单的当前展示值。
type SettingsFormValues struct {
	OverridePath              string
	AutoTitleMode             string
	DisconnectRecoveryEnabled bool
	DisconnectMaxRetries      string
	SSEStallRecoveryEnabled   bool
	SSEStallThresholdSec      string
	SSEStallMaxRetries        string
	AutoCompactEnabled        bool
	AutoCompactThresholdPct   string
}

// NativeSettingsState 聚合生成单引擎 native_settings 原生 UI 文档所需的全部状态。
type NativeSettingsState struct {
	SlotID           string
	TitleZh          string
	TitleEn          string
	SubtitleZh       string
	SubtitleEn       string
	Icon             string
	Priority         int
	Engine           EngineSpec
	Locale           string
	CLI              VersionCheckResult
	SSHWarning       string
	AuthWarning      string
	ActiveProfiles   int
	ActiveTurns      int
	QuotaKPI         *enginekit.KPISpec
	QuotaSection     *enginekit.QuotaSectionSpec
	QuotaAlerts      []enginekit.CalloutSpec
	Models           []pluginapi.EngineModel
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

// BuildNativeSettingsDocument 构建符合 uischema v2 契约的单引擎原生设置页文档。
func BuildNativeSettingsDocument(st NativeSettingsState) uischema.Document {
	m := uiMessagesFor(st.Locale)
	now := st.Now
	if now.IsZero() {
		now = time.Now()
	}

	title := st.TitleZh
	subtitle := st.SubtitleZh
	loginGuide := st.Engine.AuthGuideZh
	if m.en {
		title = st.TitleEn
		subtitle = st.SubtitleEn
		loginGuide = st.Engine.AuthGuideEn
	}
	if strings.TrimSpace(title) == "" {
		title = st.Engine.DisplayName
	}
	if strings.TrimSpace(subtitle) == "" {
		subtitle = fmt.Sprintf(m.settingsSubtitleFmt, st.Engine.DisplayName)
	}
	if strings.TrimSpace(loginGuide) == "" {
		if strings.TrimSpace(st.Engine.AuthGuide) != "" {
			loginGuide = st.Engine.AuthGuide
		} else {
			loginGuide = fmt.Sprintf(m.diagLoginFallbackFmt, st.Engine.DisplayName)
		}
	}

	icon := st.Icon
	if icon == "" {
		icon = "terminal"
	}
	priority := st.Priority
	if priority <= 0 {
		priority = 20
	}
	ready := st.CLI.Found && st.CLI.Supported

	return enginekit.BuildNativeSettingsDocument(enginekit.NativeSettingsSpec{
		SlotID:           st.SlotID,
		Title:            title,
		Subtitle:         subtitle,
		Icon:             icon,
		Priority:         priority,
		Locale:           st.Locale,
		Now:              now,
		KPIs:             buildSingleEngineKPIs(m, st),
		Alerts:           buildSingleEngineAlerts(m, st, ready),
		TopActionID:      ActionRecheck,
		TopActionLabel:   m.btnRecheck,
		TopActionTooltip: fmt.Sprintf(m.btnRecheckTipFmt, st.Engine.DisplayName),
		PreferenceNodes:  buildSingleEnginePreferenceNodes(m, st),
		SaveActionID:     ActionSaveSettings,
		FormError:        st.FormError,
		FormSuccess:      st.FormSuccess,
		Quota:            st.QuotaSection,
		Models:           st.Models,
		ModelsFromCache:  st.ModelsFromCache,
		ModelsLoading:    st.ModelsLoading,
		ModelsDisabled:   !ready,
		ModelsError:      st.ModelsError,
		RefreshActionID:  ActionRefreshModels,
		MaxModelsShown:   maxDisplayModels,
		DiagnosticsTitle: m.diagTitle,
		Diagnostics:      buildSingleEngineDiagnostics(m, st),
		DiagnosticsHelp: &enginekit.CalloutSpec{
			Title: m.diagLoginTitle,
			Text:  loginGuide,
			Tone:  uischema.ToneInfo,
		},
	})
}

func buildSingleEngineKPIs(m uiMessages, st NativeSettingsState) []enginekit.KPISpec {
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

	cliLabel := fmt.Sprintf(m.kpiCLILabelFmt, shortEngineLabel(st.Engine.DisplayName))
	kpis := []enginekit.KPISpec{
		{
			Key:     cliLabel,
			Value:   cliVal,
			Tooltip: fmt.Sprintf(m.kpiCLITipFmt, st.ActiveProfiles, st.ActiveTurns),
			Tone:    cliTone,
		},
	}

	if st.QuotaKPI != nil {
		kpis = append(kpis, *st.QuotaKPI)
	}

	totalModels := len(st.Models)
	modelsTip := m.kpiModelsUnprobed
	modelsTone := uischema.ToneNeutral
	if totalModels > 0 {
		modelsTone = uischema.ToneInfo
		if st.ModelsFromCache {
			modelsTip = m.kpiModelsCache
		} else {
			modelsTip = m.kpiModelsLive
		}
	}
	kpis = append(kpis, enginekit.KPISpec{
		Key:     m.kpiModelsLabel,
		Value:   fmt.Sprintf("%d", totalModels),
		Tooltip: modelsTip,
		Tone:    modelsTone,
	})
	return kpis
}

func buildSingleEngineAlerts(m uiMessages, st NativeSettingsState, ready bool) []enginekit.CalloutSpec {
	var alerts []enginekit.CalloutSpec
	if !ready {
		cliErr := strings.TrimSpace(st.CLI.Error)
		if cliErr == "" {
			cliErr = fmt.Sprintf(m.cliMissingErrFmt, st.Engine.DisplayName, st.Engine.Binary)
		}
		tone := uischema.ToneDanger
		if st.CLI.Found {
			tone = uischema.ToneWarning
		}
		alerts = append(alerts, enginekit.CalloutSpec{Title: m.cliStatusErrTitle, Text: cliErr, Tone: tone})
	}
	if warn := strings.TrimSpace(st.SSHWarning); warn != "" {
		if !strings.Contains(warn, "`") && strings.TrimSpace(st.Engine.LoginCommand) != "" {
			warn = fmt.Sprintf(m.sshWarnLoginFmt, warn, strings.TrimSpace(st.Engine.LoginCommand))
		}
		alerts = append(alerts, enginekit.CalloutSpec{Title: m.sshWarnTitle, Text: warn, Tone: uischema.ToneWarning})
	}
	if authWarn := strings.TrimSpace(st.AuthWarning); authWarn != "" {
		alerts = append(alerts, enginekit.CalloutSpec{Title: m.authWarnTitle, Text: authWarn, Tone: uischema.ToneWarning})
	}
	if len(st.QuotaAlerts) > 0 {
		alerts = append(alerts, st.QuotaAlerts...)
	}
	return alerts
}

func buildSingleEnginePreferenceNodes(m uiMessages, st NativeSettingsState) []uischema.Node {
	var nodes []uischema.Node

	if st.Engine.SupportsAutoTitle {
		autoTitleVal := normalizeSelectValue(st.Form.AutoTitleMode, []string{"native_only", "dedicated"}, "native_only")
		nodes = append(nodes, uischema.Node{
			Kind:    uischema.NodeSelect,
			ID:      FieldAutoTitleMode,
			Label:   m.fieldAutoTitle,
			Value:   autoTitleVal,
			Tooltip: autoTitleModeTooltip(m, autoTitleVal),
			Options: []uischema.Option{
				{ID: "native_only", Label: m.optAutoTitleNative},
				{ID: "dedicated", Label: m.optAutoTitleDedicated},
			},
		})
	}

	if len(nodes) > 0 {
		nodes = append(nodes, uischema.Node{Kind: uischema.NodeDivider})
	}
	disconnectRetriesVal := normalizeSelectValue(st.Form.DisconnectMaxRetries, []string{"retry_1", "retry_2", "retry_3", "retry_4", "retry_5"}, "retry_2")
	nodes = append(nodes,
		uischema.Node{
			Kind:    uischema.NodeToggle,
			ID:      FieldDisconnectRecoveryEnabled,
			Label:   m.fieldDisconnectEnabled,
			Value:   st.Form.DisconnectRecoveryEnabled,
			Tooltip: m.tipDisconnectEnabled,
		},
		uischema.Node{
			Kind:    uischema.NodeSelect,
			ID:      FieldDisconnectMaxRetries,
			Label:   m.fieldDisconnectMaxRetries,
			Value:   disconnectRetriesVal,
			Tooltip: m.tipDisconnectMaxRetries,
			Options: []uischema.Option{
				{ID: "retry_1", Label: m.optSSEStallRetry1},
				{ID: "retry_2", Label: m.optSSEStallRetry2},
				{ID: "retry_3", Label: m.optSSEStallRetry3},
				{ID: "retry_4", Label: m.optRetry4},
				{ID: "retry_5", Label: m.optRetry5},
			},
		},
	)

	if st.Engine.SupportsSSEStallRecovery {
		if len(nodes) > 0 {
			nodes = append(nodes, uischema.Node{Kind: uischema.NodeDivider})
		}
		thresholdVal := normalizeSelectValue(st.Form.SSEStallThresholdSec, []string{"sec_120", "sec_180", "sec_300", "sec_600"}, "sec_180")
		retriesVal := normalizeSelectValue(st.Form.SSEStallMaxRetries, []string{"retry_1", "retry_2", "retry_3"}, "retry_2")
		nodes = append(nodes,
			uischema.Node{
				Kind:    uischema.NodeToggle,
				ID:      FieldSSEStallRecoveryEnabled,
				Label:   m.fieldSSEStallEnabled,
				Value:   st.Form.SSEStallRecoveryEnabled,
				Tooltip: m.tipSSEStallEnabled,
			},
			uischema.Node{
				Kind:    uischema.NodeSelect,
				ID:      FieldSSEStallThresholdSec,
				Label:   m.fieldSSEStallThreshold,
				Value:   thresholdVal,
				Tooltip: m.tipSSEStallThreshold,
				Options: []uischema.Option{
					{ID: "sec_120", Label: m.optSSEStallSec120},
					{ID: "sec_180", Label: m.optSSEStallSec180},
					{ID: "sec_300", Label: m.optSSEStallSec300},
					{ID: "sec_600", Label: m.optSSEStallSec600},
				},
			},
			uischema.Node{
				Kind:    uischema.NodeSelect,
				ID:      FieldSSEStallMaxRetries,
				Label:   m.fieldSSEStallRetries,
				Value:   retriesVal,
				Tooltip: m.tipSSEStallRetries,
				Options: []uischema.Option{
					{ID: "retry_1", Label: m.optSSEStallRetry1},
					{ID: "retry_2", Label: m.optSSEStallRetry2},
					{ID: "retry_3", Label: m.optSSEStallRetry3},
				},
			},
		)
	}

	if _, _, canCompact := supportsCompactionDialect(st.Engine.Dialect); canCompact {
		if len(nodes) > 0 {
			nodes = append(nodes, uischema.Node{Kind: uischema.NodeDivider})
		}
		pctVal := normalizeSelectValue(st.Form.AutoCompactThresholdPct, []string{"pct_75", "pct_80", "pct_85", "pct_90", "pct_95"}, "pct_90")
		nodes = append(nodes,
			uischema.Node{
				Kind:    uischema.NodeToggle,
				ID:      FieldAutoCompactEnabled,
				Label:   m.fieldAutoCompactEnabled,
				Value:   st.Form.AutoCompactEnabled,
				Tooltip: m.tipAutoCompactEnabled,
			},
			uischema.Node{
				Kind:    uischema.NodeSelect,
				ID:      FieldAutoCompactThresholdPct,
				Label:   m.fieldAutoCompactThreshold,
				Value:   pctVal,
				Tooltip: m.tipAutoCompactThreshold,
				Options: []uischema.Option{
					{ID: "pct_75", Label: m.optAutoCompactPct75},
					{ID: "pct_80", Label: m.optAutoCompactPct80},
					{ID: "pct_85", Label: m.optAutoCompactPct85},
					{ID: "pct_90", Label: m.optAutoCompactPct90},
					{ID: "pct_95", Label: m.optAutoCompactPct95},
				},
			},
		)
	}

	if len(nodes) > 0 {
		nodes = append(nodes, uischema.Node{Kind: uischema.NodeDivider})
	}
	nodes = append(nodes, uischema.Node{
		Kind:        uischema.NodeInput,
		ID:          FieldOverridePath,
		Label:       fmt.Sprintf(m.fieldOverrideFmt, st.Engine.Binary),
		Placeholder: fmt.Sprintf(m.phOverrideFmt, st.Engine.Binary),
		Tooltip:     m.tipOverridePath,
		Value:       enginekit.SanitizeUIText(st.Form.OverridePath, ""),
	})
	return nodes
}

func buildSingleEngineDiagnostics(m uiMessages, st NativeSettingsState) []enginekit.KVItem {
	label := shortEngineLabel(st.Engine.DisplayName)
	pathVal := st.CLI.Path
	if pathVal == "" {
		pathVal = m.kpiCLINotFound
	}
	verVal := st.CLI.Version
	if verVal == "" {
		verVal = m.diagUnknown
	}
	if strings.TrimSpace(st.Engine.MinVersion) != "" {
		verVal = fmt.Sprintf(m.diagVersionMinFmt, verVal, strings.TrimSpace(st.Engine.MinVersion))
	}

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
		cmdSummary = strings.Join(names, ", ")
	}

	return []enginekit.KVItem{
		{Key: fmt.Sprintf(m.diagCLIPathFmt, label), Value: pathVal, Mono: true},
		{Key: fmt.Sprintf(m.diagCLIVersionFmt, label), Value: verVal, Mono: true},
		{Key: m.diagPlatform, Value: platVal, Mono: true},
		{Key: m.diagPool, Value: fmt.Sprintf(m.diagPoolFmt, st.ActiveProfiles, st.ActiveTurns), Mono: true},
		{Key: m.diagCommands, Value: cmdSummary, Mono: true},
	}
}

func shortEngineLabel(displayName string) string {
	s := strings.TrimSpace(displayName)
	s = strings.TrimSuffix(s, " (ACP)")
	s = strings.TrimSuffix(s, "(ACP)")
	return strings.TrimSpace(s)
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
