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

export interface StudioSceneData {
  id: string
  name: string
  builtin: boolean
  active: boolean
  thumb?: { light: string; dark: string; blocks: string }[]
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
  scenes: StudioSceneData[]
}

export interface StudioCopy {
  title: string
  close: string
  tabs: string
  more: string
  skinDefault: string
  aiDesign: string
  importJson: string
  saveCurrent: string
  copyJson: string
  deleteSkin: string
  backdropUpload: string
  backdropDropHint: string
  backdropPreview: string
  backdropReplace: string
  backdropClear: string
  backdropFit: string
  backdropFitLabels: string
  backdropOpacity: string
  backdropEffect: string
  backdropEffects: { id: string; label: string }[]
  backdropOnNewChat: string
  backdropInChat: string
  backdropGrain: string
  backdropSkinOverrides: string
  sceneOff: string
  copyScene: string
  deleteScene: string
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
  tabs: "布景,配色,背景图",
  more: "更多",
  skinDefault: "默认",
  aiDesign: "让 AI 设计一套",
  importJson: "导入",
  saveCurrent: "保存当前配色",
  copyJson: "复制配色",
  deleteSkin: "删除",
  backdropUpload: "选择图片",
  backdropDropHint: "把图片拖到这里，支持 PNG、JPG、WebP",
  backdropPreview: "查看原图",
  backdropReplace: "换一张",
  backdropClear: "移除",
  backdropFit: "铺放",
  backdropFitLabels: "铺满,平铺",
  backdropOpacity: "浓度",
  backdropEffect: "滤镜",
  backdropEffects: [
    { id: "none", label: "原图" },
    { id: "dither", label: "抖动像素" },
    { id: "ascii", label: "字符画" },
    { id: "halftone", label: "网点" },
    { id: "scanlines", label: "扫描线" },
    { id: "grid", label: "网格" },
    { id: "haze", label: "雾化" },
  ],
  backdropOnNewChat: "在首页显示",
  backdropInChat: "在对话里显示",
  backdropGrain: "磨砂颗粒",
  backdropSkinOverrides: "现在这套配色自带背景，换成别的配色后才会显示这张图。",
  sceneOff: "无",
  copyScene: "复制布景",
  deleteScene: "删除",
  saveTitle: "保存当前配色",
  saveDesc: "存成自己的一套，之后可以随时换回来。",
  saveNameLabel: "名字",
  saveNamePlaceholder: "给它起个名字",
  saveConfirm: "保存",
  importTitle: "导入",
  importDesc: "粘贴别人分享的配色或布景，检查通过后马上换上。",
  importPlaceholder: "在这里粘贴…",
  importConfirm: "导入",
  deleteTitle: "删除配色",
  deleteDesc: (name) => `「${name}」删除后找不回来。`,
  deleteConfirm: "删除",
  cancel: "取消",
  loading: "加载中…",
}

const enCopy: StudioCopy = {
  title: "Skin Studio",
  close: "Close",
  tabs: "Scenes,Colors,Background",
  more: "More",
  skinDefault: "Default",
  aiDesign: "Design one with AI",
  importJson: "Import",
  saveCurrent: "Save current colors",
  copyJson: "Copy colors",
  deleteSkin: "Delete",
  backdropUpload: "Choose image",
  backdropDropHint: "Drop an image here. PNG, JPG or WebP.",
  backdropPreview: "View image",
  backdropReplace: "Replace",
  backdropClear: "Remove",
  backdropFit: "Fit",
  backdropFitLabels: "Cover,Tile",
  backdropOpacity: "Strength",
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
  backdropOnNewChat: "Show on home",
  backdropInChat: "Show in chats",
  backdropGrain: "Film grain",
  backdropSkinOverrides: "These colors come with their own background. Your image shows once you pick other colors.",
  sceneOff: "None",
  copyScene: "Copy scene",
  deleteScene: "Delete",
  saveTitle: "Save current colors",
  saveDesc: "Keep this look so you can switch back anytime.",
  saveNameLabel: "Name",
  saveNamePlaceholder: "Give it a name",
  saveConfirm: "Save",
  importTitle: "Import",
  importDesc: "Paste colors or a scene someone shared. It’s applied once it passes the checks.",
  importPlaceholder: "Paste here…",
  importConfirm: "Import",
  deleteTitle: "Delete colors",
  deleteDesc: (name) => `“${name}” will be gone for good.`,
  deleteConfirm: "Delete",
  cancel: "Cancel",
  loading: "Loading…",
}

export function copyForLocale(locale: string): StudioCopy {
  const norm = (locale || "").trim().toLowerCase()
  return norm.startsWith("en") ? enCopy : zhCopy
}
