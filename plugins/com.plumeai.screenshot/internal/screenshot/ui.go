// ui.go 构建 com.plumeai.screenshot 的纯图标 composer_item 轻槽位文档。
// 设置页已全面迁移为原生 TSX 视图（ui/ScreenshotSettings.tsx），本文件不再维护任何声明式设置页节点。
package screenshot

import "github.com/wJiaaa/plume/pkg/uischema"

// BuildComposerItemDocument 构建输入框左下角纯图标截屏快捷按钮文档。
// 总开关关闭或隐藏输入框按钮时以 Disabled=true 发布，由宿主渲染为 0px 隐藏态。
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
