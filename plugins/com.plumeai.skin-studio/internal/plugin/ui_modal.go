// ui_modal.go 构建居中半透明原生换肤工坊模态窗（SlotModal）与嵌入式子弹窗（保存/导入/删除确认），
// 支持首页背景图选图/拖放（不透明 ImageRef）、铺放/浓度/滤镜/位置/磨砂调节与大皮肤库分页，严格控制在 128 KiB 预算内。
package plugin

import (
	"fmt"
	"math"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.skin-studio/internal/skin"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	modalPageSize = 36

	actCloseStudio     = "close_studio"
	actAIDesign        = "ai_design"
	actOpenImport      = "open_import"
	actOpenSave        = "open_save"
	actOpenSaveCard    = "open_save_card"
	actResetSkin       = "reset_skin"
	actCopySkinPrefix  = "copy_skin__"
	actAskDeletePrefix = "ask_delete__"
	actPagePrev        = "page_prev"
	actPageNext        = "page_next"

	actBackdropUpload   = "backdrop_upload"
	actBackdropClear    = "backdrop_clear"
	actBackdropFit      = "backdrop_fit"
	actBackdropStrength = "backdrop_strength"
	actBackdropEffect   = "backdrop_effect"
	actBackdropOnNew    = "backdrop_on_new"
	actBackdropInChat   = "backdrop_in_chat"
	actGrainToggle      = "grain_toggle"

	actSubConfirmSave   = "confirm_save"
	actSubConfirmImport = "confirm_import"
	actSubConfirmDelete = "confirm_delete"
	actSubDismiss       = "dismiss_subdialog"

	fieldSaveName   = "save_skin_name"
	fieldImportJSON = "import_skin_json"
)

type modalSubKind int

const (
	subNone modalSubKind = iota
	subSaveCurrent
	subImportJSON
	subConfirmDelete
)

type modalUIState struct {
	page        int
	subKind     modalSubKind
	subError    string
	deleteID    string
	deleteTitle string
}

var strengthPresets = []struct {
	id    string
	label string
	value float64
}{
	{id: "str_8", label: "8%", value: 0.08},
	{id: "str_16", label: "16%", value: 0.16},
	{id: "str_24", label: "24%", value: 0.24},
	{id: "str_38", label: "38%", value: 0.38},
	{id: "str_52", label: "52%", value: 0.52},
}

func nearestStrengthOptionID(opacity float64) string {
	best := strengthPresets[2].id
	bestDiff := math.MaxFloat64
	for _, p := range strengthPresets {
		d := math.Abs(p.value - opacity)
		if d < bestDiff {
			bestDiff = d
			best = p.id
		}
	}
	return best
}

func strengthValueForOptionID(id string) (float64, bool) {
	for _, p := range strengthPresets {
		if p.id == id {
			return p.value, true
		}
	}
	return 0, false
}

// BuildModalDocument 生成居中半透明原生换肤工坊模态窗及当前嵌入式子弹窗的声明式 Document。
func BuildModalDocument(
	msg Messages,
	st pluginapi.AppearanceStateResponse,
	library []skin.StudioSkin,
	uiSt modalUIState,
) uischema.Document {
	activeID := activeSkinIDFromState(st)
	hasActiveSkin := st.ActiveSkin != nil && st.Source != "none" && st.Source != ""

	nodes := make([]uischema.Node, 0, 8)
	nodes = append(nodes, buildBackdropSectionNodes(msg, st)...)

	nodes = append(nodes,
		uischema.Node{
			Kind:  uischema.NodeRow,
			Gap:   8,
			Align: "between",
			Children: []uischema.Node{
				{Kind: uischema.NodeText, Text: msg.SkinsSection},
				{
					Kind:  uischema.NodeRow,
					Gap:   4,
					Align: "center",
					Children: []uischema.Node{
						{
							Kind:            uischema.NodeButton,
							ID:              actAIDesign,
							Label:           msg.AIDesign,
							Icon:            "paintbrush",
							Style:           uischema.StyleGhost,
							RequiresGesture: true,
						},
						{
							Kind:  uischema.NodeButton,
							ID:    actOpenImport,
							Label: msg.ImportJSON,
							Icon:  "clipboard-paste",
							Style: uischema.StyleGhost,
						},
						{
							Kind:            uischema.NodeButton,
							ID:              actResetSkin,
							Label:           msg.ResetSkin,
							Icon:            "rotate-ccw",
							Style:           uischema.StyleGhost,
							Disabled:        !hasActiveSkin,
							RequiresGesture: true,
						},
					},
				},
			},
		},
		uischema.Node{
			Kind:  uischema.NodeRow,
			Gap:   12,
			Align: "center",
			Wrap:  true,
			Children: []uischema.Node{
				{Kind: uischema.NodeText, Text: msg.SystemThemeLabel, Muted: true},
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
			},
		},
	)

	allCards := buildAllSkinCards(msg, activeID, library, st.StaticSkins)
	totalCards := len(allCards)
	totalPages := max(1, (totalCards+modalPageSize-1)/modalPageSize)
	page := uiSt.page
	if page < 0 {
		page = 0
	}
	if page >= totalPages {
		page = totalPages - 1
	}
	startIdx := page * modalPageSize
	endIdx := min(totalCards, startIdx+modalPageSize)
	pageCards := allCards[startIdx:endIdx]

	if totalPages > 1 {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeRow,
			Gap:   8,
			Align: "center",
			Children: []uischema.Node{
				{
					Kind:     uischema.NodeButton,
					ID:       actPagePrev,
					Label:    msg.PrevPage,
					Style:    uischema.StyleGhost,
					Disabled: page == 0,
				},
				{
					Kind:  uischema.NodeText,
					Text:  msg.PageInfo(page+1, totalPages, totalCards),
					Muted: true,
				},
				{
					Kind:     uischema.NodeButton,
					ID:       actPageNext,
					Label:    msg.NextPage,
					Style:    uischema.StyleGhost,
					Disabled: page >= totalPages-1,
				},
			},
		})
	}

	var addCard *uischema.CardAddSpec
	if hasActiveSkin {
		addCard = &uischema.CardAddSpec{
			ID:    actOpenSaveCard,
			Label: msg.SaveCurrent,
			Icon:  "plus",
		}
	}
	nodes = append(nodes, uischema.Node{
		Kind: uischema.NodeCardGrid,
		CardGrid: &uischema.CardGridSpec{
			Layout:       "card",
			MinCardWidth: 120,
			Gap:          12,
			ThumbHeight:  84,
			Items:        pageCards,
			AddCard:      addCard,
		},
	})

	doc := uischema.Document{
		SchemaVersion: uischema.SchemaVersion,
		Slot:          uischema.SlotModal,
		ID:            "skin_studio_modal",
		Title:         msg.Title,
		Icon:          "palette",
		Modal: &uischema.ModalSpec{
			MaxWidth:        660,
			MaxHeight:       760,
			BackdropStyle:   "translucent",
			DismissActionID: actCloseStudio,
		},
		SubDialog: buildModalSubDialog(msg, uiSt),
		Nodes:     nodes,
	}
	return doc
}

func buildBackdropSectionNodes(msg Messages, st pluginapi.AppearanceStateResponse) []uischema.Node {
	bg := st.GlobalBackdrop
	hasBG := bg != nil && bg.ImageRef != ""
	grainOn := st.Grain != ""

	dropNode := uischema.Node{
		Kind: uischema.NodeFileDrop,
		FileDrop: &uischema.FileDropSpec{
			ID:          "backdrop_drop",
			Accept:      "image",
			DropHint:    msg.BackdropDropHint,
			UploadLabel: msg.BackdropUpload,
			ActionID:    actBackdropUpload,
		},
	}
	grainNode := uischema.Node{
		Kind:           uischema.NodeToggle,
		ID:             actGrainToggle,
		Label:          msg.BackdropGrain,
		Tooltip:        msg.BackdropGrainDetail,
		Value:          grainOn,
		SubmitOnChange: true,
	}

	headerChildren := make([]uischema.Node, 0, 3)
	if hasBG {
		headerChildren = append(headerChildren,
			uischema.Node{
				Kind: uischema.NodeImage,
				Image: &uischema.ImageSpec{
					ImageRef:     bg.ImageRef,
					Width:        40,
					Height:       26,
					Fit:          "cover",
					FallbackIcon: "file-image",
				},
			},
			dropNode,
			uischema.Node{
				Kind:            uischema.NodeButton,
				ID:              actBackdropClear,
				Label:           msg.BackdropClear,
				Style:           uischema.StyleGhost,
				RequiresGesture: true,
			},
		)
	} else {
		headerChildren = append(headerChildren, dropNode, grainNode)
	}

	cardChildren := make([]uischema.Node, 0, 8)
	cardChildren = append(cardChildren, uischema.Node{
		Kind:     uischema.NodeRow,
		Gap:      8,
		Align:    "end",
		Children: headerChildren,
	})

	if st.ActiveSkin != nil && st.ActiveSkin.Background != nil && (st.ActiveSkin.Background.ImageRef != "" || st.ActiveSkin.Background.AssetPath != "") {
		cardChildren = append(cardChildren, uischema.Node{
			Kind: uischema.NodeCallout,
			Tone: uischema.ToneInfo,
			Icon: "info",
			Text: msg.BackdropSkinOverrides,
		})
	}

	if hasBG {
		fitVal := bg.Fit
		if fitVal != "tile" {
			fitVal = "cover"
		}
		effVal := bg.Filter
		if effVal == "" {
			effVal = "none"
		}
		onNew := true
		if bg.OnNewChat != nil {
			onNew = *bg.OnNewChat
		}
		inChat := true
		if bg.InChat != nil {
			inChat = *bg.InChat
		}

		strOpts := make([]uischema.Option, len(strengthPresets))
		for i, p := range strengthPresets {
			strOpts[i] = uischema.Option{ID: p.id, Label: p.label}
		}
		effOpts := []uischema.Option{
			{ID: "none", Label: msg.BackdropEffectNone},
			{ID: "dither", Label: msg.BackdropEffectDither},
			{ID: "ascii", Label: msg.BackdropEffectASCII},
			{ID: "halftone", Label: msg.BackdropEffectHalf},
			{ID: "scanlines", Label: msg.BackdropEffectScan},
			{ID: "grid", Label: msg.BackdropEffectGrid},
			{ID: "haze", Label: msg.BackdropEffectHaze},
		}

		cardChildren = append(cardChildren,
			uischema.Node{
				Kind:  uischema.NodeRow,
				Gap:   8,
				Align: "between",
				Wrap:  true,
				Children: []uischema.Node{
					{Kind: uischema.NodeText, Text: msg.BackdropFit, Muted: true},
					{
						Kind:           uischema.NodeSelect,
						ID:             actBackdropFit,
						Presentation:   "segmented",
						Value:          fitVal,
						SubmitOnChange: true,
						Options: []uischema.Option{
							{ID: "cover", Label: msg.BackdropFitCover},
							{ID: "tile", Label: msg.BackdropFitTile},
						},
					},
				},
			},
			uischema.Node{
				Kind:  uischema.NodeRow,
				Gap:   8,
				Align: "between",
				Wrap:  true,
				Children: []uischema.Node{
					{Kind: uischema.NodeText, Text: msg.BackdropStrength, Muted: true},
					{
						Kind:           uischema.NodeSelect,
						ID:             actBackdropStrength,
						Presentation:   "chips",
						Value:          nearestStrengthOptionID(bg.Opacity),
						SubmitOnChange: true,
						Options:        strOpts,
					},
				},
			},
			uischema.Node{
				Kind:           uischema.NodeSelect,
				ID:             actBackdropEffect,
				Label:          msg.BackdropEffect,
				Presentation:   "chips",
				Value:          effVal,
				SubmitOnChange: true,
				Options:        effOpts,
			},
			uischema.Node{
				Kind:  uischema.NodeRow,
				Gap:   8,
				Align: "between",
				Wrap:  true,
				Children: []uischema.Node{
					{Kind: uischema.NodeText, Text: msg.BackdropPlacement, Muted: true},
					{
						Kind:  uischema.NodeRow,
						Gap:   12,
						Align: "center",
						Wrap:  true,
						Children: []uischema.Node{
							{
								Kind:           uischema.NodeToggle,
								ID:             actBackdropOnNew,
								Label:          msg.BackdropOnNewChat,
								Value:          onNew,
								SubmitOnChange: true,
							},
							{
								Kind:           uischema.NodeToggle,
								ID:             actBackdropInChat,
								Label:          msg.BackdropInChat,
								Value:          inChat,
								SubmitOnChange: true,
							},
						},
					},
				},
			},
			uischema.Node{Kind: uischema.NodeDivider},
			grainNode,
		)
	}

	return []uischema.Node{{
		Kind:     uischema.NodeCallout,
		Tone:     uischema.ToneNeutral,
		Icon:     "file-image",
		Title:    msg.BackdropSection,
		Children: cardChildren,
	}}
}

func buildAllSkinCards(
	msg Messages,
	activeID string,
	library []skin.StudioSkin,
	staticSkins []pluginapi.AppearanceStaticSkinSummary,
) []uischema.CardGridItem {
	out := make([]uischema.CardGridItem, 0, len(library)+len(staticSkins))
	for _, s := range library {
		corners := []uischema.CardCornerAction{
			{ID: actCopySkinPrefix + s.ID, Icon: "copy", Tooltip: msg.CopyJSON},
		}
		if !s.Builtin {
			corners = append(corners, uischema.CardCornerAction{
				ID:      actAskDeletePrefix + s.ID,
				Icon:    "trash",
				Tooltip: msg.DeleteSkin,
				Danger:  true,
			})
		}
		out = append(out, uischema.CardGridItem{
			ID:              s.ID,
			Title:           msg.PresetDisplayName(s),
			Selected:        activeID != "" && activeID == s.ID,
			ActionID:        actApplySkinPrefix + s.ID,
			RequiresGesture: true,
			Preview:         skin.ToSwatchPreview(s),
			CornerActions:   corners,
		})
	}
	for _, ext := range staticSkins {
		sk := safeStaticKey(ext.ID)
		out = append(out, uischema.CardGridItem{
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
	return out
}

func buildModalSubDialog(msg Messages, uiSt modalUIState) *uischema.SubDialogSpec {
	switch uiSt.subKind {
	case subSaveCurrent:
		nodes := []uischema.Node{
			{Kind: uischema.NodeText, Text: msg.SaveDialogDesc, Muted: true},
			{
				Kind:        uischema.NodeInput,
				ID:          fieldSaveName,
				Label:       msg.SaveNameLabel,
				Placeholder: msg.SaveNameHolder,
				Required:    true,
			},
		}
		if uiSt.subError != "" {
			nodes = append(nodes, uischema.Node{
				Kind: uischema.NodeCallout,
				Tone: uischema.ToneDanger,
				Text: uiSt.subError,
			})
		}
		return &uischema.SubDialogSpec{
			ID:              "save_current",
			Title:           msg.SaveDialogTitle,
			ConfirmLabel:    msg.SaveConfirm,
			CancelLabel:     msg.Cancel,
			SubmitActionID:  actSubConfirmSave,
			DismissActionID: actSubDismiss,
			Nodes:           nodes,
		}

	case subImportJSON:
		nodes := []uischema.Node{
			{Kind: uischema.NodeText, Text: msg.ImportDialogDesc, Muted: true},
			{
				Kind:        uischema.NodeInput,
				ID:          fieldImportJSON,
				Label:       msg.ImportJSONLabel,
				Placeholder: msg.ImportJSONHolder,
				Multiline:   true,
				Required:    true,
			},
		}
		if uiSt.subError != "" {
			nodes = append(nodes, uischema.Node{
				Kind: uischema.NodeCallout,
				Tone: uischema.ToneDanger,
				Text: uiSt.subError,
			})
		}
		return &uischema.SubDialogSpec{
			ID:              "import_json",
			Title:           msg.ImportDialogTitle,
			ConfirmLabel:    msg.ImportConfirm,
			CancelLabel:     msg.Cancel,
			SubmitActionID:  actSubConfirmImport,
			DismissActionID: actSubDismiss,
			RequiresGesture: true,
			Nodes:           nodes,
		}

	case subConfirmDelete:
		return &uischema.SubDialogSpec{
			ID:              fmt.Sprintf("delete_%s", uiSt.deleteID),
			Title:           msg.DeleteDialogTitle,
			ConfirmLabel:    msg.DeleteConfirm,
			CancelLabel:     msg.Cancel,
			Danger:          true,
			SubmitActionID:  actSubConfirmDelete,
			DismissActionID: actSubDismiss,
			RequiresGesture: true,
			Nodes: []uischema.Node{
				{Kind: uischema.NodeText, Text: msg.DeleteDesc(uiSt.deleteTitle)},
			},
		}
	default:
		return nil
	}
}
