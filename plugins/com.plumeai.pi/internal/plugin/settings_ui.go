// settings_ui.go 基于 enginekit.BuildNativeSettingsDocument 构建 Pi Coding Agent 原生设置页文档。
package plugin

import (
	"fmt"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/engine"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/host"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	// NativeSettingsID 是 manifest.json 中声明的 native_settings 槽位 ID。
	NativeSettingsID = "pi-settings"

	ControlDefaultThinking    = "default_thinking"
	ControlSandboxMode        = "sandbox_mode"
	ControlProjectTrust       = "project_trust"
	ControlEnableBridge       = "enable_bridge"
	ControlLoadUserExtensions = "load_user_extensions"
	ControlOverridePath       = "override_path"
	ControlExtraArgs          = "extra_args"

	ActionRestartPool   = "restart_pool"
	ActionRefreshModels = "refresh_models"
	ActionSaveSettings  = "save_settings"

	maxSettingsModelsShown = 16
)

// SettingsFormDraft 保存原生设置页中的当前表单草稿与内联校验反馈。
type SettingsFormDraft struct {
	DefaultThinking    string
	SandboxMode        string
	ProjectTrust       string
	EnableBridge       bool
	LoadUserExtensions bool
	OverridePath       string
	ExtraArgsText      string
	DefaultThinkingErr string
	SandboxModeErr     string
	ProjectTrustErr    string
	OverridePathErr    string
	ExtraArgsErr       string
	FeedbackTone       uischema.Tone
	FeedbackMessage    string
}

// DraftFromSettings 从持久化 PluginSettings 初始化无错误的默认草稿。
func DraftFromSettings(s protocol.PluginSettings) SettingsFormDraft {
	think, err := engine.ValidateDefaultThinking(s.DefaultThinking)
	if err != nil {
		think = "auto"
	}
	sb, err := engine.ValidateSandboxMode(s.SandboxMode)
	if err != nil {
		sb = "workspace-write"
	}
	trust, err := engine.ValidateProjectTrust(s.ProjectTrust)
	if err != nil {
		trust = "no-approve"
	}
	return SettingsFormDraft{
		DefaultThinking:    think,
		SandboxMode:        sb,
		ProjectTrust:       trust,
		EnableBridge:       s.EnableBridge,
		LoadUserExtensions: s.LoadUserExtensions,
		OverridePath:       s.OverridePath,
		ExtraArgsText:      engine.FormatExtraArgsInput(s.ExtraArgs),
	}
}

// SettingsSnapshot 汇总构建 native_settings 文档所需的运行状态快照。
type SettingsSnapshot struct {
	Locale          string
	CLI             engine.CLIInfo
	PoolStatus      host.Status
	ActiveTurns     int
	Settings        protocol.PluginSettings
	Form            SettingsFormDraft
	Models          []pluginapi.EngineModel
	ModelsFromCache bool
	ModelsLoading   bool
	ModelsError     string
	RuntimeError    string
	NowMs           int64

	Packages        []engine.PiPackage
	PackagesLoaded  bool
	PackagesLoading bool
	PackagesError   string
	PkgOpRunning    bool
	PkgSourceInput  string
	PkgSourceErr    string
	PkgFeedbackTone uischema.Tone
	PkgFeedbackMsg  string
	PendingPkgOp    *PendingPackageOp
}

// BuildNativeSettingsDocument 构建 Pi Coding Agent 原生设置页声明式文档。
func BuildNativeSettingsDocument(s SettingsSnapshot) uischema.Document {
	m := messagesFor(s.Locale)
	now := time.Now()
	if s.NowMs > 0 {
		now = time.UnixMilli(s.NowMs)
	}

	topBtnLabel := m.btnRestartPool
	if !s.CLI.Found {
		topBtnLabel = m.btnRecheck
	}

	formErr, formOK := splitFormFeedback(s.Form)
	doc := enginekit.BuildNativeSettingsDocument(enginekit.NativeSettingsSpec{
		SlotID:           NativeSettingsID,
		Title:            "Pi Coding Agent",
		Subtitle:         m.settingsSubtitle,
		Icon:             "terminal",
		Locale:           s.Locale,
		Now:              now,
		KPIs:             buildSettingsKPIs(m, s),
		Alerts:           buildSettingsAlerts(m, s),
		TopActionID:      ActionRestartPool,
		TopActionLabel:   topBtnLabel,
		TopActionTooltip: m.btnRestartTip,
		PreferencesTitle: m.tabPrefs,
		PreferenceNodes:  buildPreferenceNodes(m, s.Form),
		SaveActionID:     ActionSaveSettings,
		SaveActionLabel:  m.btnSaveSettings,
		FormError:        formErr,
		FormSuccess:      formOK,
		Models:           s.Models,
		ModelsFromCache:  s.ModelsFromCache,
		ModelsLoading:    s.ModelsLoading,
		ModelsError:      s.ModelsError,
		RefreshActionID:  ActionRefreshModels,
		MaxModelsShown:   maxSettingsModelsShown,
		DiagnosticsTitle: m.tabDiagnostics,
		Diagnostics:      buildDiagnosticsItems(m, s),
		DiagnosticsHelp: &enginekit.CalloutSpec{
			Title: m.diagLoginTitle,
			Text:  m.diagLoginText,
			Tone:  uischema.ToneInfo,
		},
	})
	doc.Nodes = insertNodesBeforeDiagnostics(doc.Nodes, m.tabDiagnostics, buildPackagesSectionNodes(m, s))
	return doc
}

func insertNodesBeforeDiagnostics(nodes []uischema.Node, diagTitle string, extra []uischema.Node) []uischema.Node {
	if len(extra) == 0 {
		return nodes
	}
	target := enginekit.SanitizeUILabel(diagTitle, diagTitle)
	for i, nd := range nodes {
		if nd.Kind == uischema.NodeDivider && nd.Label == target {
			out := make([]uischema.Node, 0, len(nodes)+len(extra))
			out = append(out, nodes[:i]...)
			out = append(out, extra...)
			out = append(out, nodes[i:]...)
			return out
		}
	}
	return append(nodes, extra...)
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
	cliVal := m.kpiCLINotFound
	cliTone := uischema.ToneDanger
	if s.CLI.Found {
		cliVal = m.kpiCLIFound
		cliTone = uischema.ToneSuccess
		if s.CLI.Version != nil {
			ver := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(*s.CLI.Version), "v"), "V")
			if ver != "" {
				cliVal = "v" + ver
			}
		}
	}

	poolTone := uischema.ToneNeutral
	poolTip := m.kpiPoolIdleTip
	if s.PoolStatus.ActiveProcesses > 0 {
		poolTone = uischema.ToneInfo
		poolTip = m.kpiPoolActiveTip
	}

	modelsTone := uischema.ToneNeutral
	modelsTip := m.kpiModelsEmpty
	if len(s.Models) > 0 {
		modelsTone = uischema.ToneInfo
		if s.ModelsFromCache {
			modelsTip = m.kpiModelsCache
		} else {
			modelsTip = m.kpiModelsLive
		}
	}

	return []enginekit.KPISpec{
		{Key: m.kpiCLILabel, Value: cliVal, Tooltip: s.CLI.Path, Tone: cliTone},
		{Key: m.kpiPoolLabel, Value: fmt.Sprintf(m.kpiPoolValueFmt, s.PoolStatus.ActiveProcesses), Tooltip: poolTip, Tone: poolTone},
		{Key: m.kpiModelsLabel, Value: fmt.Sprintf("%d", len(s.Models)), Tooltip: modelsTip, Tone: modelsTone},
	}
}

func buildSettingsAlerts(m uiMessages, s SettingsSnapshot) []enginekit.CalloutSpec {
	alertMsg := strings.TrimSpace(s.RuntimeError)
	if alertMsg == "" && !s.CLI.Found {
		alertMsg = strings.TrimSpace(s.CLI.Error)
		if alertMsg == "" {
			alertMsg = m.cliMissingErr
		}
	}
	if alertMsg == "" {
		return nil
	}
	return []enginekit.CalloutSpec{{
		Title: m.envErrTitle,
		Text:  alertMsg,
		Tone:  uischema.ToneDanger,
	}}
}

func buildPreferenceNodes(m uiMessages, form SettingsFormDraft) []uischema.Node {
	thinkOpts := []uischema.Option{
		{ID: "auto", Label: m.optThinkAuto},
		{ID: "off", Label: m.optThinkOff},
		{ID: "minimal", Label: m.optThinkMinimal},
		{ID: "low", Label: m.optThinkLow},
		{ID: "medium", Label: m.optThinkMedium},
		{ID: "high", Label: m.optThinkHigh},
		{ID: "xhigh", Label: m.optThinkXHigh},
		{ID: "max", Label: m.optThinkMax},
	}
	sbOpts := []uischema.Option{
		{ID: "workspace-write", Label: m.optSandboxWS},
		{ID: "none", Label: m.optSandboxNone},
	}
	trustOpts := []uischema.Option{
		{ID: "no-approve", Label: m.optTrustNoApprove},
		{ID: "saved", Label: m.optTrustSaved},
		{ID: "approve", Label: m.optTrustApprove},
	}

	nodes := []uischema.Node{
		{
			Kind:    uischema.NodeSelect,
			ID:      ControlDefaultThinking,
			Label:   m.fieldThinking,
			Value:   form.DefaultThinking,
			Options: thinkOpts,
			Tooltip: m.tipThinking,
		},
	}
	if form.DefaultThinkingErr != "" {
		nodes = append(nodes, uischema.Node{Kind: uischema.NodeText, Text: enginekit.SanitizeUIText(form.DefaultThinkingErr, "-"), Tone: uischema.ToneDanger})
	}

	nodes = append(nodes, uischema.Node{
		Kind:    uischema.NodeSelect,
		ID:      ControlSandboxMode,
		Label:   m.fieldSandbox,
		Value:   form.SandboxMode,
		Options: sbOpts,
		Tooltip: m.tipSandbox,
	})
	if form.SandboxModeErr != "" {
		nodes = append(nodes, uischema.Node{Kind: uischema.NodeText, Text: enginekit.SanitizeUIText(form.SandboxModeErr, "-"), Tone: uischema.ToneDanger})
	}

	nodes = append(nodes, uischema.Node{
		Kind:    uischema.NodeSelect,
		ID:      ControlProjectTrust,
		Label:   m.fieldProjectTrust,
		Value:   form.ProjectTrust,
		Options: trustOpts,
		Tooltip: m.tipProjectTrust,
	})
	if form.ProjectTrustErr != "" {
		nodes = append(nodes, uischema.Node{Kind: uischema.NodeText, Text: enginekit.SanitizeUIText(form.ProjectTrustErr, "-"), Tone: uischema.ToneDanger})
	}

	nodes = append(nodes,
		uischema.Node{
			Kind:    uischema.NodeToggle,
			ID:      ControlEnableBridge,
			Label:   m.fieldEnableBridge,
			Value:   form.EnableBridge,
			Tooltip: m.tipEnableBridge,
		},
		uischema.Node{
			Kind:    uischema.NodeToggle,
			ID:      ControlLoadUserExtensions,
			Label:   m.fieldLoadUserExt,
			Value:   form.LoadUserExtensions,
			Tooltip: m.tipLoadUserExt,
		},
		uischema.Node{Kind: uischema.NodeDivider},
		uischema.Node{
			Kind:        uischema.NodeInput,
			ID:          ControlOverridePath,
			Label:       m.fieldOverridePath,
			Value:       enginekit.SanitizeUIText(form.OverridePath, ""),
			Placeholder: m.phOverridePath,
			Tooltip:     m.tipOverridePath,
		},
	)
	if form.OverridePathErr != "" {
		nodes = append(nodes, uischema.Node{Kind: uischema.NodeText, Text: enginekit.SanitizeUIText(form.OverridePathErr, "-"), Tone: uischema.ToneDanger})
	}

	nodes = append(nodes, uischema.Node{
		Kind:        uischema.NodeInput,
		ID:          ControlExtraArgs,
		Label:       m.fieldExtraArgs,
		Value:       enginekit.SanitizeUIText(form.ExtraArgsText, ""),
		Placeholder: m.phExtraArgs,
		Tooltip:     m.tipExtraArgs,
	})
	if form.ExtraArgsErr != "" {
		nodes = append(nodes, uischema.Node{Kind: uischema.NodeText, Text: enginekit.SanitizeUIText(form.ExtraArgsErr, "-"), Tone: uischema.ToneDanger})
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
	bridgeState := m.diagBridgeOff
	if s.Settings.EnableBridge {
		if strings.TrimSpace(s.PoolStatus.BridgeError) != "" {
			bridgeState = fmt.Sprintf(m.diagBridgeErrFmt, s.PoolStatus.BridgeError)
		} else {
			bridgeState = m.diagBridgeReady
		}
	}
	return []enginekit.KVItem{
		{Key: m.diagCLIPath, Value: cliPath, Mono: true},
		{Key: m.diagCLIVersion, Value: cliVer, Mono: true},
		{Key: m.diagActiveProcs, Value: fmt.Sprintf("%d", s.PoolStatus.ActiveProcesses), Mono: true},
		{Key: m.diagActiveTurns, Value: fmt.Sprintf("%d", s.ActiveTurns), Mono: true},
		{Key: m.diagBridgeStatus, Value: bridgeState, Mono: true},
	}
}
