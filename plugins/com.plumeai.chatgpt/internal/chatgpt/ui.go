// ui.go 构建 com.plumeai.chatgpt 的 native_settings 原生设置页声明式文档（支持中英双语、分操作忙碌态、节点数上限保护与全状态恢复）。
package chatgpt

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/wJiaaa/plume/pkg/uischema"
)

// maxSettingsModelNodes 限制设置页内联渲染的模型 KV 条数，避免大目录触发 uischema.MaxNodes（128）校验失败导致界面卡死。
const maxSettingsModelNodes = 40

type busyOpKind int

const (
	busyNone busyOpKind = iota
	busyAuthorizing
	busySyncingModels
	busyDisconnecting
)

type errOpKind int

const (
	errNone errOpKind = iota
	errAuth
	errSync
	errDisconnect
)

// SettingsViewState 汇总原生设置页单次渲染所需的连接状态、忙碌类型与最近错误来源。
type SettingsViewState struct {
	State     AuthState
	Connected bool
	BusyOp    busyOpKind
	LastErr   string
	ErrOp     errOpKind
}

// BuildSettingsDocument 按当前语言与设置页视图快照构建原生设置文档。
func BuildSettingsDocument(locale string, view SettingsViewState) uischema.Document {
	m := messagesFor(locale)
	st := view.State
	connected := view.Connected
	busy := view.BusyOp != busyNone
	models := effectiveModels(st)
	isReauth := st.Status == StatusReauthRequired
	// 仅在状态机已显式记录非空 Scopes 时判断缺失共享权限，兼容仅填 connected=true 的轻量快照构造。
	sharingOff := connected && len(st.Scopes) > 0 && !st.HasSharingScope()
	usable := connected && !sharingOff

	statusVal := m.statusDisconnected
	statusTone := uischema.ToneNeutral
	switch {
	case view.BusyOp == busyAuthorizing:
		statusVal = m.statusAuthorizing
		statusTone = uischema.ToneInfo
	case view.BusyOp == busySyncingModels:
		statusVal = m.statusSyncingModels
		statusTone = uischema.ToneInfo
	case view.BusyOp == busyDisconnecting:
		statusVal = m.statusDisconnecting
		statusTone = uischema.ToneInfo
	case isReauth:
		statusVal = m.statusReauthRequired
		statusTone = uischema.ToneDanger
	case sharingOff:
		statusVal = m.statusSharingOff
		statusTone = uischema.ToneWarning
	case usable && st.Enabled:
		statusVal = m.statusConnected
		statusTone = uischema.ToneSuccess
	case usable && !st.Enabled:
		statusVal = m.statusPaused
		statusTone = uischema.ToneWarning
	}

	accountVal := m.accountNone
	if label := formatAccountLabel(st); label != "" && (connected || isReauth || st.HasValidClientID()) {
		accountVal = label
	} else if connected {
		accountVal = m.statusConnected
	}

	modelCountVal := "0"
	if usable {
		modelCountVal = m.modelCountValue(len(models))
	}

	// 顶栏 KPI 与告警/主操作区（仪表盘模式下渲染在分段标签栏上方）。
	nodes := []uischema.Node{
		{
			Kind:  uischema.NodeKV,
			Key:   m.statusLabel,
			Value: statusVal,
			Tone:  statusTone,
		},
		{
			Kind:  uischema.NodeKV,
			Key:   m.accountLabel,
			Value: truncateRunes(accountVal, 80),
			Mono:  accountVal != m.accountNone,
		},
		{
			Kind:  uischema.NodeKV,
			Key:   m.modelsCountLabel,
			Value: modelCountVal,
			Mono:  true,
		},
	}

	if trimmedErr := strings.TrimSpace(view.LastErr); trimmedErr != "" {
		errTitle := m.errorTitle
		switch view.ErrOp {
		case errSync:
			errTitle = m.errorSyncTitle
		case errDisconnect:
			errTitle = m.errorDisconnectTitle
		}
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Tone:  uischema.ToneDanger,
			Title: errTitle,
			Text:  truncateRunes(trimmedErr, 400),
		})
	} else if isReauth {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Tone:  uischema.ToneDanger,
			Title: m.reauthTitle,
			Text:  m.reauthDetail,
		})
	} else if sharingOff {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Tone:  uischema.ToneWarning,
			Title: m.sharingOffTitle,
			Text:  m.sharingOffDetail,
		})
	} else if usable && !st.Enabled {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Tone:  uischema.ToneWarning,
			Title: m.pausedTitle,
			Text:  m.pausedDetail,
		})
	}

	// 仅浏览器授权进行中才显示「取消授权」；同步模型或断开连接时保持禁用态主按钮，避免出现无效取消入口。
	switch {
	case view.BusyOp == busyAuthorizing:
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeButton,
			ID:    "cancel_auth",
			Label: m.cancelAuthBtn,
			Style: uischema.StyleSecondary,
		})
	case isReauth:
		nodes = append(nodes, uischema.Node{
			Kind:            uischema.NodeButton,
			ID:              "reconnect",
			Label:           m.reconnectBtn,
			Style:           uischema.StylePrimary,
			Disabled:        busy,
			RequiresGesture: true,
		})
	case sharingOff:
		nodes = append(nodes, uischema.Node{
			Kind:            uischema.NodeButton,
			ID:              "enable_sharing",
			Label:           m.enableSharingBtn,
			Style:           uischema.StylePrimary,
			Disabled:        busy,
			RequiresGesture: true,
		})
	case !connected:
		nodes = append(nodes, uischema.Node{
			Kind:            uischema.NodeButton,
			ID:              "connect",
			Label:           m.connectBtn,
			Style:           uischema.StylePrimary,
			Disabled:        busy,
			RequiresGesture: true,
		})
	default:
		nodes = append(nodes, uischema.Node{
			Kind:            uischema.NodeButton,
			ID:              "open_usage",
			Label:           m.usageLinkBtn,
			Style:           uischema.StyleSecondary,
			Disabled:        busy,
			RequiresGesture: true,
		})
	}

	// 标签页一：订阅账号与连接操作。
	nodes = append(nodes, uischema.Node{
		Kind:  uischema.NodeDivider,
		Label: m.sectionAccount,
	})
	switch {
	case !connected:
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Tone:  uischema.ToneInfo,
			Title: m.disconnectedHintTitle,
			Text:  m.disconnectedHintDetail,
		})
		if st.HasValidClientID() {
			nodes = append(nodes, uischema.Node{
				Kind:  uischema.NodeRow,
				Align: "between",
				Children: []uischema.Node{
					{
						Kind: uischema.NodeStack,
						Children: []uischema.Node{
							{Kind: uischema.NodeText, Text: m.accountLabel},
							{Kind: uischema.NodeText, Text: truncateRunes(accountVal, 120), Muted: true, Mono: true},
						},
					},
					{
						Kind: uischema.NodeRow,
						Children: []uischema.Node{
							{
								Kind:            uischema.NodeButton,
								ID:              "switch_account",
								Label:           m.useAnotherAccountBtn,
								Style:           uischema.StyleSecondary,
								Disabled:        busy,
								RequiresGesture: true,
							},
						},
					},
				},
			})
		}
	case sharingOff:
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeRow,
			Align: "between",
			Children: []uischema.Node{
				{
					Kind: uischema.NodeStack,
					Children: []uischema.Node{
						{Kind: uischema.NodeText, Text: m.accountLabel},
						{Kind: uischema.NodeText, Text: truncateRunes(accountVal, 120), Muted: true, Mono: true},
					},
				},
				{
					Kind: uischema.NodeRow,
					Children: []uischema.Node{
						{
							Kind:            uischema.NodeButton,
							ID:              "switch_account",
							Label:           m.switchAccountBtn,
							Style:           uischema.StyleSecondary,
							Disabled:        busy,
							RequiresGesture: true,
						},
						{
							Kind:     uischema.NodeButton,
							ID:       "disconnect",
							Label:    m.disconnectBtn,
							Style:    uischema.StyleDanger,
							Disabled: busy,
						},
					},
				},
			},
		})
	default:
		nodes = append(nodes,
			uischema.Node{
				Kind:           uischema.NodeToggle,
				ID:             "enabled",
				Label:          m.enableToggleLabel,
				Tooltip:        m.enableToggleTip,
				Value:          st.Enabled,
				Disabled:       busy,
				SubmitOnChange: true,
			},
			uischema.Node{
				Kind:  uischema.NodeRow,
				Align: "between",
				Children: []uischema.Node{
					{
						Kind: uischema.NodeStack,
						Children: []uischema.Node{
							{Kind: uischema.NodeText, Text: m.accountLabel},
							{Kind: uischema.NodeText, Text: truncateRunes(accountVal, 120), Muted: true, Mono: true},
						},
					},
					{
						Kind: uischema.NodeRow,
						Children: []uischema.Node{
							{
								Kind:            uischema.NodeButton,
								ID:              "switch_account",
								Label:           m.switchAccountBtn,
								Style:           uischema.StyleSecondary,
								Disabled:        busy,
								RequiresGesture: true,
							},
							{
								Kind:            uischema.NodeButton,
								ID:              "switch_workspace",
								Label:           m.switchWorkspaceBtn,
								Tooltip:         m.switchWorkspaceTip,
								Style:           uischema.StyleSecondary,
								Disabled:        busy,
								RequiresGesture: true,
							},
							{
								Kind:     uischema.NodeButton,
								ID:       "disconnect",
								Label:    m.disconnectBtn,
								Style:    uischema.StyleDanger,
								Disabled: busy,
							},
						},
					},
				},
			},
		)
	}

	// 标签页二：暴露模型清单与手动同步动作。
	nodes = append(nodes, uischema.Node{
		Kind:  uischema.NodeDivider,
		Label: m.sectionModels,
	})
	if usable {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeRow,
			Align: "between",
			Children: []uischema.Node{
				{Kind: uischema.NodeText, Text: m.modelsHint, Muted: true},
				{
					Kind:     uischema.NodeButton,
					ID:       "sync_models",
					Label:    m.syncModelsBtn,
					Style:    uischema.StyleSecondary,
					Disabled: busy,
				},
			},
		})
	} else {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeText,
			Text:  m.modelsHint,
			Muted: true,
		})
	}
	if len(models) == 0 && st.ModelsInitialized {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeText,
			Text:  m.modelsEmptyHint,
			Muted: true,
		})
	}
	shownModels := 0
	for _, mdl := range models {
		key := strings.TrimSpace(mdl.Name)
		if key == "" {
			key = strings.TrimSpace(mdl.ModelID)
		}
		if key == "" {
			continue
		}
		if shownModels >= maxSettingsModelNodes {
			break
		}
		val := strings.TrimSpace(mdl.ModelID)
		switch {
		case mdl.ContextWindow > 0 && mdl.MaxOutputTokens > 0:
			val = fmt.Sprintf("%s · %dk ctx · %dk max", val, mdl.ContextWindow/1000, mdl.MaxOutputTokens/1000)
		case mdl.ContextWindow > 0:
			val = fmt.Sprintf("%s · %dk ctx", val, mdl.ContextWindow/1000)
		}
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeKV,
			Key:   truncateRunes(key, 64),
			Value: truncateRunes(val, 120),
			Mono:  true,
		})
		shownModels++
	}
	if len(models) > shownModels && shownModels > 0 {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeText,
			Text:  m.modelsTruncatedHint(shownModels, len(models)),
			Muted: true,
		})
	}

	return uischema.Document{
		SchemaVersion: uischema.SchemaVersion,
		Slot:          uischema.SlotNativeSettings,
		ID:            NativeSettingsSlotID,
		Title:         m.docTitle,
		Subtitle:      m.docSubtitle,
		Icon:          "openai",
		Nodes:         nodes,
	}
}

func effectiveModels(st AuthState) []ProviderModel {
	if len(st.Models) > 0 {
		out := make([]ProviderModel, len(st.Models))
		for i, m := range st.Models {
			m = clearLegacyFallbackTemplate(m)
			m.Pricing = ZeroPricing()
			out[i] = m
		}
		return out
	}
	if st.ModelsInitialized {
		return []ProviderModel{}
	}
	return DefaultModels()
}

func truncateRunes(s string, maxRunes int) string {
	s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " "))
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	r := []rune(s)
	return string(r[:maxRunes-1]) + "…"
}
