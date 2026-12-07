// ui.go 构建 com.plumeai.screenshot 的 native_settings 原生设置页与纯图标 composer_item 文档。
package screenshot

import (
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

// BuildSettingsDocument 按当前语言、配置、快捷键冲突状态与系统录屏权限构造原生设置文档。
func BuildSettingsDocument(
	locale string,
	goos string,
	cfg Settings,
	hk pluginsdk.ShortcutStatusResult,
	perm pluginsdk.ScreenPermissionResult,
) uischema.Document {
	m := messagesFor(locale)
	enabled := cfg.EffectiveEnabled()
	activeShortcut := cfg.ActiveShortcut()
	hasProblem := enabled && activeShortcut != "" && (hk.Conflict || hk.Invalid)

	var nodes []uischema.Node

	// 顶部告警与操作按钮（仪表盘模式下渲染在分段标签栏上方及右侧）。
	if hasProblem {
		alertText := m.shortcutConflictNotice(hk.Message)
		if hk.Invalid {
			alertText = m.shortcutInvalid
		}
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Tone:  uischema.ToneDanger,
			Title: m.shortcutConflictTitle,
			Text:  alertText,
		})
	}
	nodes = append(nodes, uischema.Node{
		Kind:            uischema.NodeButton,
		ID:              "trigger_capture",
		Label:           m.triggerNow,
		Style:           uischema.StylePrimary,
		Disabled:        !enabled,
		RequiresGesture: true,
	})

	// 标签页一：快捷键与入口
	nodes = append(nodes, uischema.Node{
		Kind:  uischema.NodeDivider,
		Label: m.sectionShortcut,
	})
	nodes = append(nodes, uischema.Node{
		Kind:           uischema.NodeToggle,
		ID:             "enabled",
		Label:          m.enableTitle,
		Tooltip:        m.enableDetail,
		Value:          enabled,
		SubmitOnChange: true,
	})

	hkTip := m.shortcutDetail
	var hkTone uischema.Tone
	if hasProblem {
		hkTone = uischema.ToneDanger
		if hk.Invalid {
			hkTip = m.shortcutInvalid
		} else {
			hkTip = m.shortcutTaken
		}
	}
	nodes = append(nodes, uischema.Node{
		Kind:           uischema.NodeShortcut,
		ID:             "shortcut",
		Label:          m.shortcutTitle,
		Tooltip:        hkTip,
		Placeholder:    m.shortcutPlaceholder,
		Tone:           hkTone,
		Value:          activeShortcut,
		Disabled:       !enabled,
		SubmitOnChange: true,
	})
	nodes = append(nodes, uischema.Node{
		Kind:           uischema.NodeToggle,
		ID:             "show_in_composer",
		Label:          m.composerBtnTitle,
		Tooltip:        m.composerBtnDetail,
		Value:          cfg.EffectiveShowInComposer(),
		Disabled:       !enabled,
		SubmitOnChange: true,
	})

	if goos == "darwin" || perm.Platform == "darwin" {
		permStatusText := m.permDenied
		permTone := uischema.ToneWarning
		if perm.Granted {
			permStatusText = m.permGranted
			permTone = uischema.ToneSuccess
		}
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeRow,
			Align: "between",
			Children: []uischema.Node{
				{
					Kind: uischema.NodeStack,
					Children: []uischema.Node{
						{Kind: uischema.NodeText, Text: m.permTitle},
						{Kind: uischema.NodeText, Text: permStatusText, Tone: permTone},
					},
				},
				{
					Kind: uischema.NodeRow,
					Children: []uischema.Node{
						{Kind: uischema.NodeButton, ID: "check_perm", Label: m.permCheck, Style: uischema.StyleGhost},
						{Kind: uischema.NodeButton, ID: "open_perm", Label: m.permGuide, Style: uischema.StyleSecondary},
					},
				},
			},
		})
	}

	// 标签页二：保存与动作
	nodes = append(nodes, uischema.Node{
		Kind:  uischema.NodeDivider,
		Label: m.sectionSave,
	})

	saveDir := strings.TrimSpace(cfg.SaveDir)
	saveSub := m.saveDirEmpty
	savePickLabel := m.saveDirPick
	var saveBtns []uischema.Node
	if saveDir != "" {
		saveSub = saveDir
		savePickLabel = m.saveDirChange
		saveBtns = append(saveBtns, uischema.Node{
			Kind: uischema.NodeButton, ID: "clear_save_dir", Label: m.saveDirClear, Style: uischema.StyleGhost,
		})
	}
	saveBtns = append(saveBtns, uischema.Node{
		Kind: uischema.NodeButton, ID: "pick_save_dir", Label: savePickLabel, Style: uischema.StyleSecondary, RequiresGesture: true,
	})
	nodes = append(nodes, uischema.Node{
		Kind:  uischema.NodeRow,
		Align: "between",
		Children: []uischema.Node{
			{
				Kind: uischema.NodeStack,
				Children: []uischema.Node{
					{Kind: uischema.NodeText, Text: m.saveDirTitle},
					{Kind: uischema.NodeText, Text: saveSub, Muted: true, Mono: saveDir != ""},
				},
			},
			{Kind: uischema.NodeRow, Children: saveBtns},
		},
	})

	dlDir := strings.TrimSpace(cfg.DownloadDir)
	dlSub := m.downloadDirDesktop
	dlPickLabel := m.downloadDirPick
	var dlBtns []uischema.Node
	if dlDir != "" {
		dlSub = dlDir
		dlPickLabel = m.saveDirChange
		dlBtns = append(dlBtns, uischema.Node{
			Kind: uischema.NodeButton, ID: "clear_download_dir", Label: m.downloadDirReset, Style: uischema.StyleGhost,
		})
	}
	dlBtns = append(dlBtns, uischema.Node{
		Kind: uischema.NodeButton, ID: "pick_download_dir", Label: dlPickLabel, Style: uischema.StyleSecondary, RequiresGesture: true,
	})
	nodes = append(nodes, uischema.Node{
		Kind:  uischema.NodeRow,
		Align: "between",
		Children: []uischema.Node{
			{
				Kind: uischema.NodeStack,
				Children: []uischema.Node{
					{Kind: uischema.NodeText, Text: m.downloadDirTitle},
					{Kind: uischema.NodeText, Text: dlSub, Muted: true, Mono: dlDir != ""},
				},
			},
			{Kind: uischema.NodeRow, Children: dlBtns},
		},
	})

	nodes = append(nodes,
		uischema.Node{
			Kind:           uischema.NodeToggle,
			ID:             "open_editor",
			Label:          m.openEditorTitle,
			Tooltip:        m.openEditorDetail,
			Value:          cfg.EffectiveOpenEditor(),
			SubmitOnChange: true,
		},
		uischema.Node{
			Kind:           uischema.NodeToggle,
			ID:             "insert_into_composer",
			Label:          m.autoInsertTitle,
			Tooltip:        m.autoInsertDetail,
			Value:          cfg.InsertIntoComposer,
			SubmitOnChange: true,
		},
		uischema.Node{
			Kind:           uischema.NodeToggle,
			ID:             "copy_to_clipboard",
			Label:          m.copyOnDoneTitle,
			Tooltip:        m.copyOnDoneDetail,
			Value:          cfg.EffectiveCopyToClipboard(),
			SubmitOnChange: true,
		},
		uischema.Node{
			Kind:  uischema.NodeRow,
			Align: "between",
			Children: []uischema.Node{
				{
					Kind: uischema.NodeStack,
					Children: []uischema.Node{
						{Kind: uischema.NodeText, Text: m.resetTitle},
						{Kind: uischema.NodeText, Text: m.resetDetail, Muted: true},
					},
				},
				{Kind: uischema.NodeButton, ID: "reset_defaults", Label: m.resetButton, Style: uischema.StyleDanger},
			},
		},
	)

	return uischema.Document{
		SchemaVersion: uischema.SchemaVersion,
		Slot:          uischema.SlotNativeSettings,
		ID:            SettingsSlotID,
		Title:         m.docTitle,
		Subtitle:      m.docSubtitle,
		Icon:          "camera",
		Nodes:         nodes,
	}
}

// BuildComposerItemDocument 构建输入框左下角纯图标截屏快捷按钮文档。
// 总开关关闭或隐藏输入框按钮时以 Disabled=true 且空标题/空节点发布，由宿主渲染为 0px 隐藏态。
func BuildComposerItemDocument(locale, goos string, cfg Settings) uischema.Document {
	m := messagesFor(locale)
	visible := cfg.EffectiveEnabled() && cfg.EffectiveShowInComposer()
	doc := uischema.Document{
		SchemaVersion: uischema.SchemaVersion,
		Slot:          uischema.SlotComposerItem,
		ID:            ComposerSlotID,
		Icon:          "camera",
		Priority:      10,
		Disabled:      !visible,
	}
	if visible {
		doc.Tooltip = m.composerTooltip(FormatShortcutLabel(cfg.ActiveShortcut(), goos))
	}
	return doc
}
