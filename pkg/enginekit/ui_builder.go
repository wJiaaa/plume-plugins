// ui_builder.go 提供符合 pkg/uischema v2 契约的标准外部引擎 native_settings 设置页构建器。
package enginekit

import (
	"fmt"
	"strings"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	// DefaultRefreshQuotaActionID 是侧栏配额指示器默认手动刷新动作 ID。
	DefaultRefreshQuotaActionID = "refresh"
	defaultMaxModelsShown       = 16
	defaultMaxQuotaWindows      = 8
)

// KPISpec 描述设置页顶部单个 KPI 摘要条目。
type KPISpec struct {
	Key     string
	Value   string
	Tooltip string
	Tone    uischema.Tone
}

// CalloutSpec 描述单个告警或提示条。
type CalloutSpec struct {
	Title string
	Text  string
	Tone  uischema.Tone
}

// KVItem 描述单条诊断或摘要键值行。
type KVItem struct {
	Key     string
	Value   string
	Tooltip string
	Mono    bool
	Tone    uischema.Tone
}

// QuotaWindow 描述单条标准化配额剩余进度窗口。
type QuotaWindow struct {
	Group            string
	Label            string
	RemainingPercent float64
	WindowHours      int
	ResetAt          *time.Time
	Tooltip          string
}

// QuotaSectionSpec 描述设置页中的纯手动配额查询区块配置（无后台自动轮询或回合末自动刷新）。
type QuotaSectionSpec struct {
	ActionID      string
	ButtonLabel   string
	StatusText    string
	Loading       bool
	Disabled      bool
	CircuitOpen   bool
	CircuitReason string
	Error         string
	FetchedAt     time.Time
	Windows       []QuotaWindow
	MaxWindows    int
}

// NativeSettingsSpec 汇总构建标准外部引擎 native_settings 文档所需的全部声明式数据。
type NativeSettingsSpec struct {
	SlotID            string
	Title             string
	Subtitle          string
	Icon              string
	Priority          int
	Locale            string
	Now               time.Time
	KPIs              []KPISpec
	Alerts            []CalloutSpec
	TopActionID       string
	TopActionLabel    string
	TopActionTooltip  string
	TopActionDisabled bool
	PreferencesTitle  string
	PreferenceNodes   []uischema.Node
	SaveActionID      string
	SaveActionLabel   string
	FormError         string
	FormSuccess       string
	Quota             *QuotaSectionSpec
	Models            []pluginapi.EngineModel
	ModelsFromCache   bool
	ModelsLoading     bool
	ModelsDisabled    bool
	ModelsError       string
	RefreshActionID   string
	MaxModelsShown    int
	DiagnosticsTitle  string
	Diagnostics       []KVItem
	DiagnosticsHelp   *CalloutSpec
}

// BuildNativeSettingsDocument 构建标准外部引擎原生设置页文档（严格满足 uischema v2 长度与节点上限）。
func BuildNativeSettingsDocument(spec NativeSettingsSpec) uischema.Document {
	m := messagesFor(spec.Locale)
	now := spec.Now
	if now.IsZero() {
		now = time.Now()
	}

	nodes := make([]uischema.Node, 0, 48)
	for _, kpi := range spec.KPIs {
		nodes = append(nodes, uischema.Node{
			Kind:    uischema.NodeKV,
			Key:     SanitizeUILabel(kpi.Key, "-"),
			Value:   SanitizeUIText(kpi.Value, "-"),
			Tooltip: SanitizeUITooltip(kpi.Tooltip),
			Tone:    validToneOrNeutral(kpi.Tone),
		})
	}
	for _, alert := range spec.Alerts {
		if strings.TrimSpace(alert.Text) == "" {
			continue
		}
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Title: SanitizeUILabel(alert.Title, ""),
			Text:  SanitizeUIText(alert.Text, "-"),
			Tone:  validToneOrNeutral(alert.Tone),
		})
	}
	if spec.TopActionID != "" && strings.TrimSpace(spec.TopActionLabel) != "" {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeRow,
			Align: "end",
			Gap:   8,
			Children: []uischema.Node{{
				Kind:     uischema.NodeButton,
				ID:       spec.TopActionID,
				Label:    SanitizeUILabel(spec.TopActionLabel, spec.TopActionID),
				Style:    uischema.StyleGhost,
				Tooltip:  SanitizeUITooltip(spec.TopActionTooltip),
				Disabled: spec.TopActionDisabled,
			}},
		})
	}

	if len(spec.PreferenceNodes) > 0 || spec.SaveActionID != "" {
		prefTitle := strings.TrimSpace(spec.PreferencesTitle)
		if prefTitle == "" {
			prefTitle = m.tabPrefs
		}
		nodes = append(nodes, uischema.Node{Kind: uischema.NodeDivider, Label: SanitizeUILabel(prefTitle, m.tabPrefs)})
		nodes = append(nodes, spec.PreferenceNodes...)
		if errMsg := strings.TrimSpace(spec.FormError); errMsg != "" {
			nodes = append(nodes, uischema.Node{
				Kind:  uischema.NodeCallout,
				Title: m.formErrTitle,
				Text:  SanitizeUIText(errMsg, m.retryLater),
				Tone:  uischema.ToneDanger,
			})
		} else if okMsg := strings.TrimSpace(spec.FormSuccess); okMsg != "" {
			nodes = append(nodes, uischema.Node{
				Kind:  uischema.NodeCallout,
				Title: m.formOKTitle,
				Text:  SanitizeUIText(okMsg, m.formOKTitle),
				Tone:  uischema.ToneSuccess,
			})
		}
		if spec.SaveActionID != "" {
			saveLbl := strings.TrimSpace(spec.SaveActionLabel)
			if saveLbl == "" {
				saveLbl = m.btnSaveSettings
			}
			nodes = append(nodes, uischema.Node{
				Kind:  uischema.NodeRow,
				Align: "end",
				Gap:   8,
				Children: []uischema.Node{{
					Kind:  uischema.NodeButton,
					ID:    spec.SaveActionID,
					Label: SanitizeUILabel(saveLbl, m.btnSaveSettings),
					Style: uischema.StylePrimary,
				}},
			})
		}
	}

	if spec.Quota != nil || len(spec.Models) > 0 || spec.RefreshActionID != "" || spec.ModelsError != "" {
		nodes = append(nodes, uischema.Node{Kind: uischema.NodeDivider, Label: m.tabQuotaModels})
		if spec.Quota != nil {
			nodes = append(nodes, buildQuotaSectionNodes(m, *spec.Quota, spec.Locale, now)...)
			nodes = append(nodes, uischema.Node{Kind: uischema.NodeDivider})
		}
		nodes = append(nodes, buildModelsSectionNodes(m, spec)...)
	}

	if len(spec.Diagnostics) > 0 || spec.DiagnosticsHelp != nil {
		diagTitle := strings.TrimSpace(spec.DiagnosticsTitle)
		if diagTitle == "" {
			diagTitle = m.tabDiagnostics
		}
		nodes = append(nodes, uischema.Node{Kind: uischema.NodeDivider, Label: SanitizeUILabel(diagTitle, m.tabDiagnostics)})
		for _, item := range spec.Diagnostics {
			nodes = append(nodes, uischema.Node{
				Kind:    uischema.NodeKV,
				Key:     SanitizeUILabel(item.Key, "-"),
				Value:   SanitizeUIText(item.Value, "-"),
				Tooltip: SanitizeUITooltip(item.Tooltip),
				Mono:    item.Mono,
				Tone:    validToneOrNeutral(item.Tone),
			})
		}
		if spec.DiagnosticsHelp != nil && strings.TrimSpace(spec.DiagnosticsHelp.Text) != "" {
			nodes = append(nodes, uischema.Node{
				Kind:  uischema.NodeCallout,
				Title: SanitizeUILabel(spec.DiagnosticsHelp.Title, ""),
				Text:  SanitizeUIText(spec.DiagnosticsHelp.Text, "-"),
				Tone:  validToneOrNeutral(spec.DiagnosticsHelp.Tone),
			})
		}
	}

	return uischema.Document{
		SchemaVersion: uischema.SchemaVersion,
		Slot:          uischema.SlotNativeSettings,
		ID:            spec.SlotID,
		Title:         SanitizeUILabel(spec.Title, spec.SlotID),
		Subtitle:      SanitizeUITooltip(spec.Subtitle),
		Icon:          spec.Icon,
		Priority:      spec.Priority,
		Nodes:         nodes,
	}
}

func buildQuotaSectionNodes(m uiMessages, q QuotaSectionSpec, locale string, now time.Time) []uischema.Node {
	status := strings.TrimSpace(q.StatusText)
	if status == "" {
		if !q.FetchedAt.IsZero() {
			status = fmt.Sprintf(m.quotaUpdatedStatusFmt, q.FetchedAt.Local().Format("15:04"))
		} else {
			status = m.quotaManualStatus
		}
	}
	btnLabel := strings.TrimSpace(q.ButtonLabel)
	if q.Loading {
		btnLabel = m.btnQuerying
	} else if btnLabel == "" {
		btnLabel = m.btnQueryQuota
	}

	rowChildren := []uischema.Node{
		{Kind: uischema.NodeText, Text: SanitizeUIText(status, m.quotaManualStatus), Muted: true},
	}
	if q.ActionID != "" {
		rowChildren = append(rowChildren, uischema.Node{
			Kind:     uischema.NodeButton,
			ID:       q.ActionID,
			Label:    SanitizeUILabel(btnLabel, m.btnQueryQuota),
			Style:    uischema.StyleSecondary,
			Disabled: q.Disabled || q.Loading || q.CircuitOpen,
		})
	}
	nodes := []uischema.Node{{
		Kind:     uischema.NodeRow,
		Align:    "between",
		Gap:      8,
		Wrap:     true,
		Children: rowChildren,
	}}

	if q.CircuitOpen {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Title: m.quotaCircuitTitle,
			Text:  SanitizeUIText(q.CircuitReason, m.quotaCircuitFallback),
			Tone:  uischema.ToneWarning,
		})
	} else if errMsg := strings.TrimSpace(q.Error); errMsg != "" {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Title: m.quotaErrTitle,
			Text:  SanitizeUIText(errMsg, m.retryLater),
			Tone:  uischema.ToneWarning,
		})
	}

	if len(q.Windows) == 0 {
		nodes = append(nodes, uischema.Node{Kind: uischema.NodeText, Text: m.quotaEmptyText, Muted: true})
		return nodes
	}
	limit := q.MaxWindows
	if limit <= 0 {
		limit = defaultMaxQuotaWindows
	}
	if limit > len(q.Windows) {
		limit = len(q.Windows)
	}
	for _, w := range q.Windows[:limit] {
		nodes = append(nodes, buildQuotaProgressNode(m, w, locale, now))
	}
	return nodes
}

func buildModelsSectionNodes(m uiMessages, spec NativeSettingsSpec) []uischema.Node {
	badge := uischema.Node{Kind: uischema.NodeBadge, Text: m.modelsBadgeUnloaded, Tone: uischema.ToneNeutral}
	if len(spec.Models) > 0 {
		if spec.ModelsFromCache {
			badge = uischema.Node{Kind: uischema.NodeBadge, Text: fmt.Sprintf(m.modelsBadgeCacheFmt, len(spec.Models)), Tone: uischema.ToneInfo}
		} else {
			badge = uischema.Node{Kind: uischema.NodeBadge, Text: fmt.Sprintf(m.modelsBadgeLiveFmt, len(spec.Models)), Tone: uischema.ToneSuccess}
		}
	}
	rowChildren := []uischema.Node{badge}
	if spec.RefreshActionID != "" {
		btnLabel := m.btnRefreshModels
		if spec.ModelsLoading {
			btnLabel = m.btnProbing
		}
		rowChildren = append(rowChildren, uischema.Node{
			Kind:     uischema.NodeButton,
			ID:       spec.RefreshActionID,
			Label:    btnLabel,
			Style:    uischema.StyleSecondary,
			Disabled: spec.ModelsLoading || spec.ModelsDisabled,
		})
	}
	nodes := []uischema.Node{{
		Kind:     uischema.NodeRow,
		Align:    "between",
		Gap:      8,
		Wrap:     true,
		Children: rowChildren,
	}}
	if errMsg := strings.TrimSpace(spec.ModelsError); errMsg != "" {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Title: m.modelsErrTitle,
			Text:  SanitizeUIText(errMsg, m.retryLater),
			Tone:  uischema.ToneDanger,
		})
	}
	if len(spec.Models) == 0 {
		nodes = append(nodes, uischema.Node{Kind: uischema.NodeText, Text: m.modelsEmptyText, Muted: true})
		return nodes
	}
	maxShown := spec.MaxModelsShown
	if maxShown <= 0 {
		maxShown = defaultMaxModelsShown
	}
	if maxShown > len(spec.Models) {
		maxShown = len(spec.Models)
	}
	for _, mod := range spec.Models[:maxShown] {
		key := strings.TrimSpace(mod.Name)
		if key == "" {
			key = mod.ModelID
		}
		parts := []string{mod.ModelID}
		if mod.ContextWindow > 0 {
			parts = append(parts, formatContextWindow(mod.ContextWindow))
		}
		if len(mod.ThinkingOptions) > 0 {
			ids := make([]string, 0, len(mod.ThinkingOptions))
			for _, opt := range mod.ThinkingOptions {
				ids = append(ids, opt.ID)
			}
			parts = append(parts, m.thinkingPrefix+strings.Join(ids, "/"))
		}
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeKV,
			Key:   SanitizeUILabel(key, mod.ModelID),
			Value: SanitizeUIText(strings.Join(parts, " · "), mod.ModelID),
			Mono:  true,
		})
	}
	if len(spec.Models) > maxShown {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeText,
			Text:  fmt.Sprintf(m.modelsMoreFmt, len(spec.Models)-maxShown),
			Muted: true,
		})
	}
	return nodes
}
