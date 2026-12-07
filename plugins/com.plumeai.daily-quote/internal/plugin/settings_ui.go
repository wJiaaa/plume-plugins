// settings_ui.go 构建 welcome_line 与 native_settings 两类声明式原生轻槽位文档。
package plugin

import (
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.daily-quote/internal/quotes"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	// WelcomeLineID 是 manifest.json 中声明的 welcome_line 槽位 ID。
	WelcomeLineID = "daily-quote"
	// NativeSettingsID 是 manifest.json 中声明的 native_settings 槽位 ID。
	NativeSettingsID = "daily-quote-settings"

	ControlEnabled      = "enabled"
	ControlSource       = "source"
	ControlCustomQuotes = "custom_quotes"

	ActionNextQuote    = "next_quote"
	ActionResetToday   = "reset_today"
	ActionSaveSettings = "save_settings"
)

// SettingsFormDraft 保存原生设置页中的当前草稿、字段校验错误与操作反馈。
type SettingsFormDraft struct {
	Enabled          bool
	Source           quotes.SourceMode
	CustomQuotesText string
	CustomQuotesErr  string
	FeedbackTone     uischema.Tone
	FeedbackMessage  string
}

// DraftFromSettings 从持久化 Settings 构造干净表单草稿。
func DraftFromSettings(s quotes.Settings) SettingsFormDraft {
	return SettingsFormDraft{
		Enabled:          s.Enabled,
		Source:           quotes.NormalizeSource(string(s.Source)),
		CustomQuotesText: quotes.FormatCustomQuotes(s.CustomQuotes),
	}
}

// SettingsSnapshot 汇总构建原生设置页所需的实时状态与表单草稿。
type SettingsSnapshot struct {
	Locale    string
	Settings  quotes.Settings
	Selection quotes.Selection
	Offset    int
	Form      SettingsFormDraft
}

// BuildWelcomeLineDocument 构造 welcome_line 轻槽位文档；禁用或无语录时返回 Disabled 文档通知宿主干净隐藏。
func BuildWelcomeLineDocument(enabled bool, text string) uischema.Document {
	clean := quotes.SanitizeQuote(text)
	if !enabled || clean == "" {
		return uischema.Document{
			SchemaVersion: uischema.SchemaVersion,
			Slot:          uischema.SlotWelcomeLine,
			ID:            WelcomeLineID,
			Badge:         "hidden",
			Icon:          "sparkles",
			Disabled:      true,
		}
	}
	return uischema.Document{
		SchemaVersion: uischema.SchemaVersion,
		Slot:          uischema.SlotWelcomeLine,
		ID:            WelcomeLineID,
		Title:         clean,
		Icon:          "sparkles",
	}
}

// BuildNativeSettingsDocument 构建简洁的单卡 Satin 原生设置页文档，严格满足 uischema.Document.Validate 约束。
func BuildNativeSettingsDocument(s SettingsSnapshot) uischema.Document {
	m := messagesFor(s.Locale)

	badgeText := m.badgeToday
	badgeTone := uischema.ToneInfo
	previewTone := uischema.ToneInfo
	previewText := s.Selection.Text
	if !s.Settings.Enabled {
		badgeText = m.badgeHidden
		badgeTone = uischema.ToneNeutral
		previewTone = uischema.ToneNeutral
		previewText = m.previewHidden
	} else if s.Offset != 0 {
		badgeText = m.badgeShifted
		badgeTone = uischema.ToneInfo
	}
	if strings.TrimSpace(previewText) == "" {
		previewText = m.previewHidden
	}

	nodes := make([]uischema.Node, 0, 12)
	// 第一组：当前语录实时预览与快捷切换工具栏。
	nodes = append(nodes,
		uischema.Node{
			Kind:  uischema.NodeRow,
			Align: "between",
			Gap:   8,
			Wrap:  true,
			Children: []uischema.Node{
				{
					Kind: uischema.NodeBadge,
					Text: badgeText,
					Tone: badgeTone,
				},
				{
					Kind:     uischema.NodeButton,
					ID:       ActionNextQuote,
					Label:    m.btnNextQuote,
					Style:    uischema.StyleSecondary,
					Tooltip:  m.btnNextTip,
					Disabled: !s.Settings.Enabled || s.Selection.Total <= 1,
				},
				{
					Kind:     uischema.NodeButton,
					ID:       ActionResetToday,
					Label:    m.btnResetToday,
					Style:    uischema.StyleGhost,
					Tooltip:  m.btnResetTip,
					Disabled: !s.Settings.Enabled || s.Offset == 0,
				},
			},
		},
		uischema.Node{
			Kind:  uischema.NodeCallout,
			Title: m.previewTitle,
			Text:  previewText,
			Tone:  previewTone,
		},
	)
	if s.Settings.Enabled && s.Selection.UsingFallback {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeText,
			Text:  m.fallbackNote,
			Muted: true,
		})
	}

	// 无标签分割线：在同一张 Satin 卡片内分隔「实时预览」与「偏好配置」。
	nodes = append(nodes, uischema.Node{Kind: uischema.NodeDivider})

	// 第二组：显示开关、来源分段选择、多行自定义语录与脏态保存栏。
	sourceVal := string(quotes.NormalizeSource(string(s.Form.Source)))
	nodes = append(nodes,
		uischema.Node{
			Kind:    uischema.NodeToggle,
			ID:      ControlEnabled,
			Label:   m.fieldEnabled,
			Value:   s.Form.Enabled,
			Tooltip: m.tipEnabled,
		},
		uischema.Node{
			Kind:    uischema.NodeSelect,
			ID:      ControlSource,
			Label:   m.fieldSource,
			Value:   sourceVal,
			Tooltip: m.tipSource,
			Options: []uischema.Option{
				{ID: string(quotes.SourceBuiltin), Label: m.optSourceBuiltin},
				{ID: string(quotes.SourceCustom), Label: m.optSourceCustom},
				{ID: string(quotes.SourceMixed), Label: m.optSourceMixed},
			},
		},
		uischema.Node{
			Kind:        uischema.NodeInput,
			ID:          ControlCustomQuotes,
			Label:       m.fieldCustomQuotes,
			Value:       s.Form.CustomQuotesText,
			Placeholder: m.phCustomQuotes,
			Tooltip:     m.tipCustomQuotes,
			Multiline:   true,
		},
	)

	if s.Form.CustomQuotesErr != "" {
		nodes = append(nodes, uischema.Node{
			Kind: uischema.NodeText,
			Text: s.Form.CustomQuotesErr,
			Tone: uischema.ToneDanger,
		})
	}
	if s.Form.FeedbackMessage != "" {
		tone := s.Form.FeedbackTone
		if !tone.Valid() {
			tone = uischema.ToneInfo
		}
		nodes = append(nodes, uischema.Node{
			Kind: uischema.NodeCallout,
			Text: s.Form.FeedbackMessage,
			Tone: tone,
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
				Label: m.btnSave,
				Style: uischema.StylePrimary,
			},
		},
	})

	return uischema.Document{
		SchemaVersion: uischema.SchemaVersion,
		Slot:          uischema.SlotNativeSettings,
		ID:            NativeSettingsID,
		Title:         m.title,
		Subtitle:      m.subtitle,
		Icon:          "sparkles",
		Nodes:         nodes,
	}
}
