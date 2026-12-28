// i18n.go 提供 com.plumeai.skin-studio 全量简体中文与英文词表，确保生产源码零未国际化的硬编码中文。
package plugin

import (
	"errors"
	"fmt"
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.skin-studio/internal/skin"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

// Messages 聚合换肤工坊插件全部界面、提示、工具与错误文案。
type Messages struct {
	Title            string
	More             string
	SystemThemeLabel string
	SystemTheme      string
	LightTheme       string
	DarkTheme        string
	ResetSkin        string
	AIDesign         string
	AIDesignPrompt   string
	ImportJSON       string
	SaveCurrent      string
	CopyJSON         string
	DeleteSkin       string
	ExternalBadge    string
	BuiltinBadge     string
	CustomBadge      string

	BackdropSection       string
	BackdropUpload        string
	BackdropDropHint      string
	BackdropClear         string
	BackdropFit           string
	BackdropFitCover      string
	BackdropFitTile       string
	BackdropStrength      string
	BackdropEffect        string
	BackdropEffectNone    string
	BackdropEffectDither  string
	BackdropEffectASCII   string
	BackdropEffectHalf    string
	BackdropEffectScan    string
	BackdropEffectGrid    string
	BackdropEffectHaze    string
	BackdropPlacement     string
	BackdropOnNewChat     string
	BackdropInChat        string
	BackdropGrain         string
	BackdropGrainDetail   string
	BackdropSkinOverrides string

	SkinsSection string
	PrevPage     string
	NextPage     string
	PageInfoFmt  string

	SaveDialogTitle   string
	SaveDialogDesc    string
	SaveNameLabel     string
	SaveNameHolder    string
	SaveConfirm       string
	ImportDialogTitle string
	ImportDialogDesc  string
	ImportJSONLabel   string
	ImportJSONHolder  string
	ImportConfirm     string
	DeleteDialogTitle string
	DeleteDialogDescF string
	DeleteConfirm     string
	Cancel            string

	ToastCopied          string
	ToastSaved           string
	ToastImported        string
	ToastDeleted         string
	ToastReset           string
	ToastBackdropSet     string
	ToastBackdropCleared string
	ToastDrafted         string
	CmdOpened            string
	CmdSwitchedFmt       string
	CmdReset             string
	CmdUnknownFmt        string

	ErrInvalidSkin     string
	ErrInvalidName     string
	ErrInvalidBase     string
	ErrInvalidColors   string
	ErrInvalidTokens   string
	ErrInvalidBackdrop string
	ErrInvalidMarkdown string
	ErrLowContrast     string
	ErrMissingSkin     string
	ErrNoCurrent       string
	ErrBuiltinSkin     string

	SceneSection      string
	SceneAuto         string
	SceneNames        map[string]string
	ToastSceneDeleted string
	ErrSceneMissing   string
	ErrSceneBuiltin   string
	ErrSceneTooMany   string
	ErrSceneInvalidF  string

	PresetNames map[string]string
}

var messagesZhHans = Messages{
	Title:            "换肤工坊",
	More:             "更多",
	SystemThemeLabel: "系统外观",
	SystemTheme:      "跟随系统",
	LightTheme:       "浅色",
	DarkTheme:        "深色",
	ResetSkin:        "恢复默认",
	AIDesign:         "AI 设计",
	AIDesignPrompt:   "请使用 skin_studio_theme 工具为我设计并应用一套温和、清晰、适合长时间阅读的 Plume 配色皮肤，保证正文与代码块/行内代码合成后对比度 >= 4.5:1（暖色画布上的 inline-code-bg 建议基于 var(--plume-ink) 取 4%–8% 透明度），如有需要也可附带可选的 markdown 阅读排版建议，并说明配色灵感。如果我还要首页布景，就按 plume-theme 技能一起做。我想要：",
	ImportJSON:       "导入 JSON",
	SaveCurrent:      "保存当前外观",
	CopyJSON:         "复制配色 JSON",
	DeleteSkin:       "删除自定义皮肤",
	ExternalBadge:    "来自外部皮肤插件（只读）",
	BuiltinBadge:     "内置预设",
	CustomBadge:      "自定义皮肤",

	BackdropSection:       "首页背景与质感",
	BackdropUpload:        "选择背景图",
	BackdropDropHint:      "拖放 PNG / JPG / WebP 图片到此处设置全局背景",
	BackdropClear:         "清除背景",
	BackdropFit:           "铺放方式",
	BackdropFitCover:      "铺满",
	BackdropFitTile:       "平铺",
	BackdropStrength:      "背景浓度",
	BackdropEffect:        "背景滤镜",
	BackdropEffectNone:    "原图",
	BackdropEffectDither:  "抖动像素",
	BackdropEffectASCII:   "字符画",
	BackdropEffectHalf:    "网点",
	BackdropEffectScan:    "扫描线",
	BackdropEffectGrid:    "网格",
	BackdropEffectHaze:    "雾化",
	BackdropPlacement:     "显示位置",
	BackdropOnNewChat:     "新对话页显示",
	BackdropInChat:        "对话中显示",
	BackdropGrain:         "无偏色磨砂颗粒",
	BackdropGrainDetail:   "开启后在全局界面叠加轻微无偏色颗粒纹理",
	BackdropSkinOverrides: "当前激活的皮肤自带专属背景，将优先于全局背景图生效。",

	SkinsSection: "配色皮肤",
	PrevPage:     "上一页",
	NextPage:     "下一页",
	PageInfoFmt:  "第 %d / %d 页（共 %d 套）",

	SaveDialogTitle:   "保存当前外观",
	SaveDialogDesc:    "将当前激活的配色方案另存为自定义作品，便于随时切换或复制分享。",
	SaveNameLabel:     "皮肤名称",
	SaveNameHolder:    "输入皮肤名称（最多 80 字）",
	SaveConfirm:       "保存",
	ImportDialogTitle: "导入配色 JSON",
	ImportDialogDesc:  "粘贴符合换肤工坊格式的皮肤 JSON，校验颜色与文字对比度通过后将立即保存并应用。",
	ImportJSONLabel:   "皮肤 JSON",
	ImportJSONHolder:  "粘贴包含 name、base、colors 的 JSON 文本…",
	ImportConfirm:     "导入并应用",
	DeleteDialogTitle: "删除自定义皮肤",
	DeleteDialogDescF: "确定删除自定义皮肤「%s」吗？该操作不可撤销。",
	DeleteConfirm:     "删除",
	Cancel:            "取消",

	ToastCopied:          "已复制配色 JSON 到剪贴板",
	ToastSaved:           "已保存到自定义皮肤库",
	ToastImported:        "已导入并应用新皮肤",
	ToastDeleted:         "已删除自定义皮肤",
	ToastReset:           "已恢复默认外观",
	ToastBackdropSet:     "已更新全局背景图",
	ToastBackdropCleared: "已清除全局背景图",
	ToastDrafted:         "已在当前对话填入 AI 换肤提示",
	CmdOpened:            "已打开换肤工坊",
	CmdSwitchedFmt:       "已切换皮肤：%s",
	CmdReset:             "已恢复默认外观",
	CmdUnknownFmt:        "未找到 ID 为 %q 的皮肤",

	ErrInvalidSkin:     "皮肤 JSON 格式无效，请检查语法与必填字段",
	ErrInvalidName:     "皮肤名称不能为空且不超过 80 个字符",
	ErrInvalidBase:     "皮肤基调仅支持 light 或 dark",
	ErrInvalidColors:   "必须提供全部 12 个有效的 #RRGGBB 基础颜色",
	ErrInvalidTokens:   "包含未在白名单内或非法的 CSS Token 覆写值",
	ErrInvalidBackdrop: "渐变底纹需要合法的 #RRGGBB 起止色",
	ErrInvalidMarkdown: "可选阅读排版建议的参数超出允许的预设或范围（inlineTintPct 0–14，lineHeightPct 145–195）",
	ErrLowContrast:     "文字或代码区与背景合成后对比度不足（正文及代码文字需 >= 4.5:1，弱文字需 >= 3:1）",
	ErrMissingSkin:     "未找到对应的皮肤条目",
	ErrNoCurrent:       "当前未启用工坊皮肤，无法另存当前外观",
	ErrBuiltinSkin:     "内置预设与第三方只读皮肤不可删除",

	SceneSection:      "首页布景",
	SceneAuto:         "跟随节日",
	SceneNames:        map[string]string{"winter": "冬日", "newyear": "新年", "spring": "春节", "autumn": "秋日", "sea": "海底", "camp": "露营", "space": "太空"},
	ToastSceneDeleted: "已删除布景",
	ErrSceneMissing:   "找不到这套布景",
	ErrSceneBuiltin:   "自带的布景不能删除",
	ErrSceneTooMany:   "自制布景已经存满，先删掉几套",
	ErrSceneInvalidF:  "布景文件有误：%s",

	PresetNames: map[string]string{
		"light-t3-code":       "T3 Code 浅色",
		"dark-t3-code":        "T3 Code 深色",
		"light-clawd":         "Clawd 浅色",
		"dark-clawd":          "Clawd 深色",
		"light-mint":          "薄荷清晨",
		"light-peach":         "蜜桃奶油",
		"dark-graphite":       "石墨",
		"dark-berry":          "午夜莓果",
		"dark-teal":           "深海青",
		"light-tone-sky":      "晴空",
		"light-tone-lavender": "薰衣草雾",
		"light-tone-celadon":  "青瓷",
	},
}

var messagesEn = Messages{
	Title:            "Skin Studio",
	More:             "More",
	SystemThemeLabel: "System theme",
	SystemTheme:      "System",
	LightTheme:       "Light",
	DarkTheme:        "Dark",
	ResetSkin:        "Reset",
	AIDesign:         "Design with AI",
	AIDesignPrompt:   "Use skin_studio_theme to design and apply a fresh, comfortable Plume color skin whose text and composited code/inline-code colors meet WCAG >= 4.5:1 contrast (with optional markdown typography suggestion), and briefly describe the palette. If I also want a home scene, follow the plume-theme skill. I want:",
	ImportJSON:       "Import JSON",
	SaveCurrent:      "Save current look",
	CopyJSON:         "Copy skin JSON",
	DeleteSkin:       "Delete custom skin",
	ExternalBadge:    "From external skin plugin (read-only)",
	BuiltinBadge:     "Built-in preset",
	CustomBadge:      "Custom skin",

	BackdropSection:       "Backdrop & Texture",
	BackdropUpload:        "Choose image",
	BackdropDropHint:      "Drop a PNG / JPG / WebP image here to set the global backdrop",
	BackdropClear:         "Clear",
	BackdropFit:           "Fit",
	BackdropFitCover:      "Cover",
	BackdropFitTile:       "Tile",
	BackdropStrength:      "Opacity",
	BackdropEffect:        "Filter",
	BackdropEffectNone:    "Original",
	BackdropEffectDither:  "Dither",
	BackdropEffectASCII:   "ASCII",
	BackdropEffectHalf:    "Halftone",
	BackdropEffectScan:    "Scanlines",
	BackdropEffectGrid:    "Grid",
	BackdropEffectHaze:    "Haze",
	BackdropPlacement:     "Placement",
	BackdropOnNewChat:     "Show on new chat",
	BackdropInChat:        "Show in chat",
	BackdropGrain:         "Neutral film grain",
	BackdropGrainDetail:   "Adds subtle neutral film grain across the interface",
	BackdropSkinOverrides: "The active skin provides its own backdrop, which overrides the global image.",

	SkinsSection: "Color Skins",
	PrevPage:     "Previous",
	NextPage:     "Next",
	PageInfoFmt:  "Page %d / %d (%d skins)",

	SaveDialogTitle:   "Save Current Look",
	SaveDialogDesc:    "Save the currently active palette as a custom skin in your library.",
	SaveNameLabel:     "Skin name",
	SaveNameHolder:    "Enter a name (max 80 chars)",
	SaveConfirm:       "Save",
	ImportDialogTitle: "Import Skin JSON",
	ImportDialogDesc:  "Paste a Skin Studio JSON object. Valid skins are saved and applied immediately.",
	ImportJSONLabel:   "Skin JSON",
	ImportJSONHolder:  "Paste JSON containing name, base, and colors…",
	ImportConfirm:     "Import & Apply",
	DeleteDialogTitle: "Delete Custom Skin",
	DeleteDialogDescF: "Delete custom skin %q? This action cannot be undone.",
	DeleteConfirm:     "Delete",
	Cancel:            "Cancel",

	ToastCopied:          "Copied skin JSON to clipboard",
	ToastSaved:           "Saved to custom skins",
	ToastImported:        "Imported and applied skin",
	ToastDeleted:         "Deleted custom skin",
	ToastReset:           "Restored default appearance",
	ToastBackdropSet:     "Updated global backdrop",
	ToastBackdropCleared: "Cleared global backdrop",
	ToastDrafted:         "Inserted AI skin design prompt into composer",
	CmdOpened:            "Opened Skin Studio",
	CmdSwitchedFmt:       "Applied skin: %s",
	CmdReset:             "Restored default appearance",
	CmdUnknownFmt:        "Skin %q not found",

	ErrInvalidSkin:     "Invalid skin JSON syntax or missing required fields",
	ErrInvalidName:     "Skin name must be 1..80 characters",
	ErrInvalidBase:     "Skin base must be light or dark",
	ErrInvalidColors:   "All 12 #RRGGBB color roles are required",
	ErrInvalidTokens:   "Invalid or disallowed CSS token override",
	ErrInvalidBackdrop: "Backdrop gradient requires valid #RRGGBB endpoints",
	ErrInvalidMarkdown: "Optional markdown suggestion must use supported presets and ranges (inlineTintPct 0-14, lineHeightPct 145-195)",
	ErrLowContrast:     "Insufficient WCAG contrast (primary, secondary, and composited code text >= 4.5:1; tertiary >= 3:1)",
	ErrMissingSkin:     "Skin not found",
	ErrNoCurrent:       "No active Studio skin to save",
	ErrBuiltinSkin:     "Built-in and third-party skins cannot be deleted",

	SceneSection:      "Home scene",
	SceneAuto:         "Follow the holidays",
	SceneNames:        map[string]string{"winter": "Winter", "newyear": "New Year", "spring": "Spring Festival", "autumn": "Autumn", "sea": "Under the sea", "camp": "Campsite", "space": "Outer space"},
	ToastSceneDeleted: "Deleted scene",
	ErrSceneMissing:   "Scene not found",
	ErrSceneBuiltin:   "Built-in scenes cannot be deleted",
	ErrSceneTooMany:   "No room for more scenes. Delete a few first.",
	ErrSceneInvalidF:  "Invalid scene file: %s",

	PresetNames: map[string]string{
		"light-t3-code":       "T3 Code Light",
		"dark-t3-code":        "T3 Code Dark",
		"light-clawd":         "Clawd Light",
		"dark-clawd":          "Clawd Dark",
		"light-mint":          "Mint Morning",
		"light-peach":         "Peach Cream",
		"dark-graphite":       "Graphite",
		"dark-berry":          "Midnight Berry",
		"dark-teal":           "Deep Teal",
		"light-tone-sky":      "Clear Sky",
		"light-tone-lavender": "Lavender Mist",
		"light-tone-celadon":  "Celadon",
	},
}

// MessagesFor 返回与宿主语言对应的词表（默认简体中文）。
func MessagesFor(locale string) Messages {
	loc := strings.ToLower(strings.TrimSpace(locale))
	if strings.HasPrefix(loc, "en") {
		return messagesEn
	}
	if loc == strings.ToLower(pluginapi.LocaleEn) {
		return messagesEn
	}
	return messagesZhHans
}

// PresetDisplayName 返回预设在当前语言下的展示名；自定义皮肤保留原名。
func (m Messages) PresetDisplayName(s skin.StudioSkin) string {
	if s.Builtin {
		if loc, ok := m.PresetNames[s.ID]; ok && loc != "" {
			return loc
		}
	}
	return s.Name
}

// ErrorText 将内部领域错误映射为面向用户的本地化提示。
func (m Messages) ErrorText(err error) string {
	if err == nil {
		return ""
	}
	switch skin.ErrorCodeOf(err) {
	case skin.ErrInvalidSkin:
		return m.ErrInvalidSkin
	case skin.ErrInvalidName:
		return m.ErrInvalidName
	case skin.ErrInvalidBase:
		return m.ErrInvalidBase
	case skin.ErrInvalidColors:
		return m.ErrInvalidColors
	case skin.ErrInvalidTokens:
		return m.ErrInvalidTokens
	case skin.ErrInvalidBackdrop:
		return m.ErrInvalidBackdrop
	case skin.ErrInvalidMarkdown:
		return m.ErrInvalidMarkdown
	case skin.ErrLowContrast:
		return m.ErrLowContrast
	case skin.ErrMissingSkin:
		return m.ErrMissingSkin
	case skin.ErrNoCurrent:
		return m.ErrNoCurrent
	case skin.ErrBuiltinSkin:
		return m.ErrBuiltinSkin
	default:
		return err.Error()
	}
}

// SceneErrorText 把布景相关的错误换成给用户看的话。
func (m Messages) SceneErrorText(err error) string {
	switch {
	case errors.Is(err, errSceneMissing):
		return m.ErrSceneMissing
	case errors.Is(err, errSceneBuiltin):
		return m.ErrSceneBuiltin
	case errors.Is(err, errTooManyScenes):
		return m.ErrSceneTooMany
	default:
		return fmt.Sprintf(m.ErrSceneInvalidF, err)
	}
}

// DeleteDesc 返回删除确认弹窗正文。
func (m Messages) DeleteDesc(name string) string {
	return fmt.Sprintf(m.DeleteDialogDescF, name)
}

// PageInfo 返回分页提示文案。
func (m Messages) PageInfo(page, totalPages, totalItems int) string {
	return fmt.Sprintf(m.PageInfoFmt, page, totalPages, totalItems)
}
