// native_settings.go 将 com.plumeai.acp 5 个固定 ACP 槽位状态映射为 enginekit.NativeSettingsSpec 并构建分组原生设置页。
// 已彻底移除旧沙箱/权限策略/黑名单控件，Antigravity 配额区仅在 Antigravity 可用时展示。
package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/presets"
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

	FieldOverridePath            = "override_path"
	FieldOverridePathGemini      = "override_path_gemini"
	FieldOverridePathOpenCode    = "override_path_opencode"
	FieldOverridePathKiro        = "override_path_kiro"
	FieldOverridePathQwen        = "override_path_qwen"
	FieldAutoTitleMode           = "auto_title_mode"
	FieldSSEStallRecoveryEnabled = "sse_stall_recovery_enabled"
	FieldSSEStallThresholdSec    = "sse_stall_threshold_sec"
	FieldSSEStallMaxRetries      = "sse_stall_max_retries"

	maxDisplayModels       = 24
	maxDisplayUsageWindows = 8
)

// SettingsFormValues 表示原生设置页表单的当前展示值（5 固定槽位路径覆盖、自动标题模式与 Antigravity SSE 静默恢复配置）。
type SettingsFormValues struct {
	OverridePath            string
	OverridePathGemini      string
	OverridePathOpenCode    string
	OverridePathKiro        string
	OverridePathQwen        string
	AutoTitleMode           string
	SSEStallRecoveryEnabled bool
	SSEStallThresholdSec    string
	SSEStallMaxRetries      string
}

// EngineSlotStatus 描述单个固定 ACP 引擎槽位在设置页中的检测与模型状态。
type EngineSlotStatus struct {
	ID          string
	DisplayName string
	Binary      string
	Found       bool
	Supported   bool
	Path        string
	Version     string
	ModelCount  int
	Error       string
	AuthWarning string
}

// NativeSettingsState 聚合生成 native_settings 原生 UI 文档所需的全部状态。
type NativeSettingsState struct {
	Locale           string
	CLI              antigravity.VersionCheckResult
	Slots            []EngineSlotStatus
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
	AllModels        []pluginapi.EngineModel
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

// BuildNativeSettingsDocument 委托 enginekit.BuildNativeSettingsDocument 构建符合 uischema v2 契约的 5 槽位原生设置页文档。
func BuildNativeSettingsDocument(st NativeSettingsState) uischema.Document {
	m := messagesFor(st.Locale)
	now := st.Now
	if now.IsZero() {
		now = time.Now()
	}

	models := st.AllModels
	if len(models) == 0 && len(st.Models) > 0 {
		models = make([]pluginapi.EngineModel, 0, len(st.Models))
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
	}

	var quotaSpec *enginekit.QuotaSectionSpec
	// 仅当 Antigravity CLI 可用时渲染 Antigravity 专属配额区。
	if st.CLI.Found && st.CLI.Supported {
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
		quotaSpec = &enginekit.QuotaSectionSpec{
			ActionID:      ActionQueryUsage,
			Loading:       st.UsageLoading,
			Disabled:      false,
			CircuitOpen:   st.UsageCircuitOpen,
			CircuitReason: st.UsageCircuitMsg,
			Error:         st.UsageError,
			FetchedAt:     fetchedAt,
			Windows:       quotaWins,
			MaxWindows:    maxDisplayUsageWindows,
		}
	}

	anyReady := st.CLI.Found && st.CLI.Supported
	for _, sl := range st.Slots {
		if sl.Found && sl.Supported {
			anyReady = true
			break
		}
	}

	return enginekit.BuildNativeSettingsDocument(enginekit.NativeSettingsSpec{
		SlotID:           SettingsSlotID,
		Title:            m.settingsTitle,
		Subtitle:         m.settingsSubtitle,
		Icon:             "gemini",
		Priority:         20,
		Locale:           st.Locale,
		Now:              now,
		KPIs:             buildSettingsKPIs(m, st, len(models)),
		Alerts:           buildSettingsAlerts(m, st, anyReady),
		TopActionID:      ActionRecheck,
		TopActionLabel:   m.btnRecheck,
		TopActionTooltip: m.btnRecheckTip,
		PreferenceNodes:  buildPreferenceNodes(m, st),
		SaveActionID:     ActionSaveSettings,
		FormError:        st.FormError,
		FormSuccess:      st.FormSuccess,
		Quota:            quotaSpec,
		Models:           models,
		ModelsFromCache:  st.ModelsFromCache,
		ModelsLoading:    st.ModelsLoading,
		ModelsDisabled:   !anyReady,
		ModelsError:      st.ModelsError,
		RefreshActionID:  ActionRefreshModels,
		MaxModelsShown:   maxDisplayModels,
		DiagnosticsTitle: m.diagTitle,
		Diagnostics:      buildDiagnosticItems(m, st),
		DiagnosticsHelp: &enginekit.CalloutSpec{
			Title: m.diagLoginTitle,
			Text:  m.diagLoginText,
			Tone:  uischema.ToneInfo,
		},
	})
}

func buildSettingsKPIs(m uiMessages, st NativeSettingsState, totalModels int) []enginekit.KPISpec {
	totalSlots := len(st.Slots)
	readySlots := 0
	for _, sl := range st.Slots {
		if sl.Found && sl.Supported {
			readySlots++
		}
	}

	var firstKPI enginekit.KPISpec
	if totalSlots > 0 {
		tone := uischema.ToneDanger
		if readySlots > 0 {
			tone = uischema.ToneSuccess
		}
		firstKPI = enginekit.KPISpec{
			Key:     m.kpiSlotsLabel,
			Value:   fmt.Sprintf(m.kpiSlotsFmt, readySlots, totalSlots),
			Tooltip: fmt.Sprintf(m.kpiCLITipFmt, st.ActiveProfiles, st.ActiveTurns),
			Tone:    tone,
		}
	} else {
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
		firstKPI = enginekit.KPISpec{
			Key:     m.kpiCLILabel,
			Value:   cliVal,
			Tooltip: fmt.Sprintf(m.kpiCLITipFmt, st.ActiveProfiles, st.ActiveTurns),
			Tone:    cliTone,
		}
	}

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

	kpis := []enginekit.KPISpec{firstKPI}
	if st.CLI.Found && st.CLI.Supported {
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
		kpis = append(kpis, enginekit.KPISpec{Key: m.kpiQuotaLabel, Value: quotaVal, Tooltip: quotaTip, Tone: quotaTone})
	}
	kpis = append(kpis, enginekit.KPISpec{
		Key:     m.kpiModelsLabel,
		Value:   fmt.Sprintf("%d", totalModels),
		Tooltip: modelsTip,
		Tone:    modelsTone,
	})
	return kpis
}

func buildSettingsAlerts(m uiMessages, st NativeSettingsState, anyReady bool) []enginekit.CalloutSpec {
	var alerts []enginekit.CalloutSpec
	if !anyReady {
		cliErr := strings.TrimSpace(st.CLI.Error)
		if cliErr == "" {
			cliErr = m.cliMissingErr
		}
		alerts = append(alerts, enginekit.CalloutSpec{Title: m.cliStatusErrTitle, Text: cliErr, Tone: uischema.ToneDanger})
	} else if st.CLI.Found && !st.CLI.Supported && strings.TrimSpace(st.CLI.Error) != "" {
		alerts = append(alerts, enginekit.CalloutSpec{Title: m.cliStatusErrTitle, Text: strings.TrimSpace(st.CLI.Error), Tone: uischema.ToneWarning})
	}
	if warn := strings.TrimSpace(st.SSHWarning); warn != "" {
		if !strings.Contains(warn, "`") {
			warn = fmt.Sprintf(m.sshWarnLoginFmt, warn, antigravity.AgyLoginCommand)
		}
		alerts = append(alerts, enginekit.CalloutSpec{Title: m.sshWarnTitle, Text: warn, Tone: uischema.ToneWarning})
	}
	if authWarn := strings.TrimSpace(st.AuthWarning); authWarn != "" {
		alerts = append(alerts, enginekit.CalloutSpec{Title: m.authWarnTitle, Text: authWarn, Tone: uischema.ToneWarning})
	}
	for _, sl := range st.Slots {
		if aw := strings.TrimSpace(sl.AuthWarning); aw != "" && aw != strings.TrimSpace(st.AuthWarning) {
			alerts = append(alerts, enginekit.CalloutSpec{Title: sl.DisplayName + " — " + m.authWarnTitle, Text: aw, Tone: uischema.ToneWarning})
		}
	}
	if st.CLI.Found && st.CLI.Supported && st.UsageCircuitOpen {
		msg := strings.TrimSpace(st.UsageCircuitMsg)
		if msg == "" {
			msg = m.circuitSettingsDefault
		}
		alerts = append(alerts, enginekit.CalloutSpec{Title: m.circuitTitle, Text: msg, Tone: uischema.ToneWarning})
	}
	return alerts
}

func buildPreferenceNodes(m uiMessages, st NativeSettingsState) []uischema.Node {
	autoTitleVal := normalizeSelectValue(st.Form.AutoTitleMode, []string{"native_only", "dedicated"}, "native_only")
	thresholdVal := normalizeSelectValue(st.Form.SSEStallThresholdSec, []string{"sec_120", "sec_180", "sec_300", "sec_600"}, "sec_180")
	retriesVal := normalizeSelectValue(st.Form.SSEStallMaxRetries, []string{"retry_1", "retry_2", "retry_3"}, "retry_2")

	slotField := func(id, displayName, binary, val string) uischema.Node {
		return uischema.Node{
			Kind:        uischema.NodeInput,
			ID:          id,
			Label:       fmt.Sprintf(m.fieldOverrideFmt, displayName, binary),
			Placeholder: fmt.Sprintf(m.phOverrideFmt, binary),
			Tooltip:     m.tipOverridePath,
			Value:       enginekit.SanitizeUIText(val, ""),
		}
	}

	return []uischema.Node{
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
			Kind:    uischema.NodeToggle,
			ID:      FieldSSEStallRecoveryEnabled,
			Label:   m.fieldSSEStallEnabled,
			Value:   st.Form.SSEStallRecoveryEnabled,
			Tooltip: m.tipSSEStallEnabled,
		},
		{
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
		{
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
		{Kind: uischema.NodeDivider},
		slotField(FieldOverridePath, "Antigravity", "agy", st.Form.OverridePath),
		slotField(FieldOverridePathGemini, "Gemini CLI", "gemini", st.Form.OverridePathGemini),
		slotField(FieldOverridePathOpenCode, "OpenCode", "opencode", st.Form.OverridePathOpenCode),
		slotField(FieldOverridePathKiro, "Kiro CLI", "kiro-cli", st.Form.OverridePathKiro),
		slotField(FieldOverridePathQwen, "Qwen Code", "qwen", st.Form.OverridePathQwen),
	}
}

func buildDiagnosticItems(m uiMessages, st NativeSettingsState) []enginekit.KVItem {
	var items []enginekit.KVItem
	if len(st.Slots) > 0 {
		for _, sl := range st.Slots {
			key := fmt.Sprintf(m.diagSlotStatusFmt, sl.DisplayName, sl.Binary)
			val := m.diagSlotMissing
			if sl.Found {
				detail := sl.Path
				if sl.Version != "" {
					detail = "v" + strings.TrimPrefix(strings.TrimPrefix(sl.Version, "v"), "V") + " · " + detail
				}
				if sl.ModelCount > 0 {
					detail += " (" + fmt.Sprintf(m.diagSlotModelsFmt, sl.ModelCount) + ")"
				}
				if !sl.Supported && sl.Error != "" {
					val = sl.Error
				} else {
					val = fmt.Sprintf(m.diagSlotReadyFmt, detail)
				}
			}
			items = append(items, enginekit.KVItem{Key: key, Value: val, Mono: true})
		}
	} else {
		pathVal := st.CLI.Path
		if pathVal == "" {
			pathVal = m.kpiCLINotFound
		}
		verVal := st.CLI.Version
		if verVal == "" {
			verVal = m.diagUnknown
		}
		verVal = fmt.Sprintf(m.diagVersionFmt, verVal, antigravity.MinVersion)
		items = append(items,
			enginekit.KVItem{Key: m.diagCLIPath, Value: pathVal, Mono: true},
			enginekit.KVItem{Key: m.diagCLIVersion, Value: verVal, Mono: true},
		)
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
		cmdSummary = strings.Join(names, ", ") + m.diagCommandsSuffix
	}

	items = append(items,
		enginekit.KVItem{Key: m.diagPlatform, Value: platVal, Mono: true},
		enginekit.KVItem{Key: m.diagPool, Value: fmt.Sprintf(m.diagPoolFmt, st.ActiveProfiles, st.ActiveTurns), Mono: true},
		enginekit.KVItem{Key: m.diagCommands, Value: cmdSummary, Mono: true},
	)
	return items
}

// FieldIDForEngine 返回指定固定槽位在原生设置表单中的字段 ID。
func FieldIDForEngine(engineID string) string {
	switch strings.ToLower(strings.TrimSpace(engineID)) {
	case presets.EngineGemini:
		return FieldOverridePathGemini
	case presets.EngineOpenCode:
		return FieldOverridePathOpenCode
	case presets.EngineKiro:
		return FieldOverridePathKiro
	case presets.EngineQwen:
		return FieldOverridePathQwen
	default:
		return FieldOverridePath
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
