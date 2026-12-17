// ui_footer.go 构建侧栏底槽 120ms 悬停双色快捷浮层（SlotSidebarFooter）的声明式文档，
// 1:1 对齐三态主题分段器 + 两列 18×18 双色预览卡网格 + 标题栏「更多 >」入口，且体积严格远低于 64 KiB。
package plugin

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.skin-studio/internal/skin"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	// FooterSlotID 是清单声明的 sidebar_footer_item 槽位 ID。
	FooterSlotID = "footer"
	// ModalSlotID 是清单声明的 modal 槽位 ID。
	ModalSlotID = "studio"

	footerMaxGridItems = 24

	actOpenStudio       = "open_studio"
	actSystemTheme      = "sys_theme"
	actApplySkinPrefix  = "apply_skin__"
	actStaticSkinPrefix = "apply_static__"
)

// safeStaticKey 将任意第三方静态皮肤 ID（可能含冒号或点号）映射为符合 uischema 标识规范的确定性短键。
func safeStaticKey(extID string) string {
	sum := sha256.Sum256([]byte(extID))
	return "st_" + hex.EncodeToString(sum[:8])
}

func activeSkinIDFromState(st pluginapi.AppearanceStateResponse) string {
	if st.ActiveSkin == nil {
		return ""
	}
	return st.ActiveSkin.ID
}

func segmentedThemeValue(st pluginapi.AppearanceStateResponse) string {
	if st.ActiveSkin != nil && st.Source != "none" && st.Source != "" {
		return ""
	}
	switch st.ThemeSource {
	case "light", "dark", "system":
		return st.ThemeSource
	default:
		return "system"
	}
}

// BuildFooterDocument 生成侧栏底槽 120ms 悬停双色预览浮层的声明式 Document。
func BuildFooterDocument(msg Messages, st pluginapi.AppearanceStateResponse, library []skin.StudioSkin) uischema.Document {
	activeID := activeSkinIDFromState(st)
	items := make([]uischema.CardGridItem, 0, min(len(library)+len(st.StaticSkins), footerMaxGridItems))

	for _, s := range library {
		if len(items) >= footerMaxGridItems {
			break
		}
		items = append(items, uischema.CardGridItem{
			ID:              s.ID,
			Title:           msg.PresetDisplayName(s),
			Selected:        activeID != "" && activeID == s.ID,
			ActionID:        actApplySkinPrefix + s.ID,
			RequiresGesture: true,
			Preview:         skin.ToSwatchPreview(s),
		})
	}
	for _, ext := range st.StaticSkins {
		if len(items) >= footerMaxGridItems {
			break
		}
		sk := safeStaticKey(ext.ID)
		items = append(items, uischema.CardGridItem{
			ID:              sk,
			Title:           ext.Name,
			Selected:        activeID != "" && activeID == ext.ID,
			BadgeIcon:       "layers",
			BadgeTooltip:    msg.ExternalBadge,
			ActionID:        actStaticSkinPrefix + sk,
			RequiresGesture: true,
			Preview:         skin.StaticSkinSwatchPreview(ext),
		})
	}

	nodes := []uischema.Node{
		{
			Kind:            uischema.NodeSelect,
			ID:              actSystemTheme,
			Presentation:    "segmented",
			Value:           segmentedThemeValue(st),
			SubmitOnChange:  true,
			RequiresGesture: true,
			Options: []uischema.Option{
				{ID: "system", Label: msg.SystemTheme},
				{ID: "light", Label: msg.LightTheme},
				{ID: "dark", Label: msg.DarkTheme},
			},
		},
		{
			Kind: uischema.NodeCardGrid,
			CardGrid: &uischema.CardGridSpec{
				Layout:  "compact",
				Columns: 2,
				Gap:     6,
				Items:   items,
			},
		},
	}

	return uischema.Document{
		SchemaVersion: uischema.SchemaVersion,
		Slot:          uischema.SlotSidebarFooter,
		ID:            "skin_studio_footer",
		Title:         msg.Title,
		Icon:          "palette",
		Footer: &uischema.FooterSpec{
			Icon:                        "palette",
			Label:                       msg.Title,
			Tooltip:                     msg.Title,
			PopoverTitle:                msg.Title,
			PopoverWidth:                320,
			PopoverMaxHeight:            460,
			HeaderActionLabel:           msg.More,
			HeaderActionID:              actOpenStudio,
			HeaderActionRequiresGesture: true,
		},
		Nodes: nodes,
	}
}
