export interface SkinColors {
  bgRoot: string
  bgMain: string
  bgSidebar: string
  bgElevated: string
  bgHover: string
  bgActive: string
  textPrimary: string
  textSecondary: string
  textTertiary: string
  accent: string
  accentDim: string
  border: string
}

export interface StudioSkinCardData {
  id: string
  name: string
  builtin: boolean
  base: "light" | "dark" | string
  active: boolean
  colors: SkinColors
  backdropFrom?: string
  backdropTo?: string
  hasMarkdown?: boolean
}

export interface StudioStaticSkinData {
  id: string
  name: string
  pluginId: string
  base: "light" | "dark" | string
  active: boolean
  bg: string
  sidebar: string
  card: string
  accent: string
  ink: string
  inkMuted: string
  border: string
  backdropFrom?: string
  backdropTo?: string
}

export interface StudioBackdropState {
  imageRef: string
  fit: string
  opacity: number
  filter: string
  onNewChat: boolean
  inChat: boolean
}

export interface StudioSnapshot {
  locale: string
  themeSource: string
  resolvedDark: boolean
  source: string
  activeId: string
  hasActiveSkin: boolean
  skinHasBackdrop: boolean
  grain: boolean
  backdrop: StudioBackdropState | null
  skins: StudioSkinCardData[]
  staticSkins: StudioStaticSkinData[]
}

export interface StudioCopy {
  title: string
  close: string
  skinsSection: string
  systemThemeLabel: string
  systemThemeLabels: string
  aiDesign: string
  importJson: string
  saveCurrent: string
  resetSkin: string
  copyJson: string
  deleteSkin: string
  externalBadge: string
  backdropSection: string
  backdropUpload: string
  backdropDropHint: string
  backdropPreview: string
  backdropClear: string
  backdropFit: string
  backdropFitLabels: string
  backdropOpacity: string
  backdropEffect: string
  backdropEffects: { id: string; label: string }[]
  backdropPlacement: string
  backdropOnNewChat: string
  backdropInChat: string
  backdropGrain: string
  backdropSkinOverrides: string
  saveTitle: string
  saveDesc: string
  saveNameLabel: string
  saveNamePlaceholder: string
  saveConfirm: string
  importTitle: string
  importDesc: string
  importPlaceholder: string
  importConfirm: string
  deleteTitle: string
  deleteDesc: (name: string) => string
  deleteConfirm: string
  cancel: string
  loading: string
}

const zhCopy: StudioCopy = {
  title: "换肤工坊",
  close: "关闭",
  skinsSection: "配色皮肤",
  systemThemeLabel: "系统外观",
  systemThemeLabels: "跟随系统,浅色,深色",
  aiDesign: "AI 设计",
  importJson: "导入 JSON",
  saveCurrent: "保存当前外观",
  resetSkin: "恢复默认",
  copyJson: "复制配色 JSON",
  deleteSkin: "删除自定义皮肤",
  externalBadge: "外部",
  backdropSection: "首页背景与质感",
  backdropUpload: "选择背景图",
  backdropDropHint: "拖放 PNG / JPG / WebP 图片到此处设置全局背景",
  backdropPreview: "预览背景原图",
  backdropClear: "清除背景",
  backdropFit: "铺放方式",
  backdropFitLabels: "铺满,平铺",
  backdropOpacity: "背景浓度",
  backdropEffect: "背景滤镜",
  backdropEffects: [
    { id: "none", label: "原图" },
    { id: "dither", label: "抖动像素" },
    { id: "ascii", label: "字符画" },
    { id: "halftone", label: "网点" },
    { id: "scanlines", label: "扫描线" },
    { id: "grid", label: "网格" },
    { id: "haze", label: "雾化" },
  ],
  backdropPlacement: "显示位置",
  backdropOnNewChat: "新对话页显示",
  backdropInChat: "对话中显示",
  backdropGrain: "无偏色磨砂颗粒",
  backdropSkinOverrides: "当前激活的皮肤自带专属背景，将优先于全局背景图生效。",
  saveTitle: "保存当前外观",
  saveDesc: "将当前激活的配色方案另存为自定义作品，便于随时切换或复制分享。",
  saveNameLabel: "皮肤名称",
  saveNamePlaceholder: "输入皮肤名称（最多 80 字）",
  saveConfirm: "保存",
  importTitle: "导入配色 JSON",
  importDesc: "粘贴符合换肤工坊格式的皮肤 JSON，校验颜色与文字对比度通过后将立即保存并应用。",
  importPlaceholder: "粘贴包含 name、base、colors 的 JSON 文本…",
  importConfirm: "导入并应用",
  deleteTitle: "删除自定义皮肤",
  deleteDesc: (name) => `确定删除自定义皮肤「${name}」吗？该操作不可撤销。`,
  deleteConfirm: "删除",
  cancel: "取消",
  loading: "加载中…",
}

const enCopy: StudioCopy = {
  title: "Skin Studio",
  close: "Close",
  skinsSection: "Color Skins",
  systemThemeLabel: "System theme",
  systemThemeLabels: "System,Light,Dark",
  aiDesign: "Design with AI",
  importJson: "Import JSON",
  saveCurrent: "Save current look",
  resetSkin: "Reset",
  copyJson: "Copy skin JSON",
  deleteSkin: "Delete custom skin",
  externalBadge: "External",
  backdropSection: "Backdrop & Texture",
  backdropUpload: "Choose image",
  backdropDropHint: "Drop a PNG / JPG / WebP image here to set the global backdrop",
  backdropPreview: "Preview backdrop image",
  backdropClear: "Clear",
  backdropFit: "Fit",
  backdropFitLabels: "Cover,Tile",
  backdropOpacity: "Opacity",
  backdropEffect: "Filter",
  backdropEffects: [
    { id: "none", label: "Original" },
    { id: "dither", label: "Dither" },
    { id: "ascii", label: "ASCII" },
    { id: "halftone", label: "Halftone" },
    { id: "scanlines", label: "Scanlines" },
    { id: "grid", label: "Grid" },
    { id: "haze", label: "Haze" },
  ],
  backdropPlacement: "Placement",
  backdropOnNewChat: "Show on new chat",
  backdropInChat: "Show in chat",
  backdropGrain: "Neutral film grain",
  backdropSkinOverrides: "The active skin provides its own backdrop, which overrides the global image.",
  saveTitle: "Save Current Look",
  saveDesc: "Save the currently active palette as a custom skin in your library.",
  saveNameLabel: "Skin name",
  saveNamePlaceholder: "Enter a name (max 80 chars)",
  saveConfirm: "Save",
  importTitle: "Import Skin JSON",
  importDesc: "Paste a Skin Studio JSON object. Valid skins are saved and applied immediately.",
  importPlaceholder: "Paste JSON containing name, base, and colors…",
  importConfirm: "Import & Apply",
  deleteTitle: "Delete Custom Skin",
  deleteDesc: (name) => `Delete custom skin "${name}"? This action cannot be undone.`,
  deleteConfirm: "Delete",
  cancel: "Cancel",
  loading: "Loading…",
}

export function copyForLocale(locale: string): StudioCopy {
  const norm = (locale || "").trim().toLowerCase()
  return norm.startsWith("en") ? enCopy : zhCopy
}
