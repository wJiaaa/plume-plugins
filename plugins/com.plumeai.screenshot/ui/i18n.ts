export interface ScreenshotSettingsDTO {
  enabled: boolean
  shortcut: string
  shortcutDisabled: boolean
  activeShortcut: string
  saveDir: string
  downloadDir: string
  autoSave: boolean
  openEditor: boolean
  insertIntoComposer: boolean
  copyToClipboard: boolean
  showInComposer: boolean
}

export interface ShortcutStatusDTO {
  registered: boolean
  conflict: boolean
  invalid: boolean
  message: string
  accelerator: string
}

export interface ScreenPermissionDTO {
  granted: boolean
  platform: string
  guideText: string
}

export interface ScreenshotStateSnapshot {
  goos: string
  settings: ScreenshotSettingsDTO
  shortcutStatus: ShortcutStatusDTO
  permission: ScreenPermissionDTO
}

export interface ScreenshotCopy {
  statusEnabled: string
  statusDisabled: string
  triggerNow: string
  sectionShortcut: string
  sectionSave: string
  sectionReset: string
  enableTitle: string
  enableDetail: string
  shortcutTitle: string
  shortcutDetail: string
  shortcutPlaceholder: string
  shortcutRecording: string
  shortcutClear: string
  shortcutConflictTitle: string
  shortcutInvalid: string
  shortcutTaken: string
  shortcutConflictNotice: (detail: string) => string
  composerBtnTitle: string
  composerBtnDetail: string
  permTitle: string
  permGrantedBadge: string
  permDeniedBadge: string
  permGrantedDetail: string
  permDeniedDetail: string
  permCheck: string
  permGuide: string
  saveDirTitle: string
  saveDirEmpty: string
  saveDirPick: string
  saveDirChange: string
  saveDirClear: string
  chooseDirTitleSave: string
  downloadDirTitle: string
  downloadDirDesktop: string
  downloadDirPick: string
  downloadDirReset: string
  chooseDirTitleDL: string
  openEditorTitle: string
  openEditorDetail: string
  autoInsertTitle: string
  autoInsertDetail: string
  copyOnDoneTitle: string
  copyOnDoneDetail: string
  resetTitle: string
  resetDetail: string
  resetButton: string
  loadErrorTitle: string
  actionFailedPrefix: string
}

export function isEnglishLocale(locale: string): boolean {
  return (locale || "").trim().toLowerCase().startsWith("en")
}

export function copyForLocale(locale: string): ScreenshotCopy {
  if (isEnglishLocale(locale)) {
    return {
      statusEnabled: "Enabled",
      statusDisabled: "Disabled",
      triggerNow: "Take Screenshot",
      sectionShortcut: "Shortcut & Entry",
      sectionSave: "Save & Actions",
      sectionReset: "Reset",
      enableTitle: "Enable screenshot",
      enableDetail: "Turn off to release the global shortcut and hide the composer button",
      shortcutTitle: "Global shortcut",
      shortcutDetail: "Click and press a modifier combo or F1–F12; Backspace clears, Esc cancels",
      shortcutPlaceholder: "Click to record",
      shortcutRecording: "Press shortcut…",
      shortcutClear: "Clear",
      shortcutConflictTitle: "Shortcut unavailable",
      shortcutInvalid: "Invalid shortcut format, please record again",
      shortcutTaken: "Shortcut is already in use by another app or plugin",
      shortcutConflictNotice: (detail: string) => {
        const d = (detail || "").trim()
        return d ? `Shortcut is already in use by another app or plugin (${d})` : "Shortcut is already in use by another app or plugin"
      },
      composerBtnTitle: "Show screenshot button in composer",
      composerBtnDetail: "Show a camera quick button on the left of the input toolbar",
      permTitle: "Screen Recording permission",
      permGrantedBadge: "Granted",
      permDeniedBadge: "Not granted",
      permGrantedDetail: "Ready for fullscreen freeze capture",
      permDeniedDetail: "Enable Plume in macOS Privacy & Security › Screen Recording",
      permCheck: "Re-check",
      permGuide: "Open Settings",
      saveDirTitle: "Auto-save folder",
      saveDirEmpty: "Off — do not write PNG files automatically on finish",
      saveDirPick: "Choose folder",
      saveDirChange: "Change",
      saveDirClear: "Clear",
      chooseDirTitleSave: "Choose auto-save folder",
      downloadDirTitle: "Download folder",
      downloadDirDesktop: "Default: Desktop",
      downloadDirPick: "Choose folder",
      downloadDirReset: "Use Desktop",
      chooseDirTitleDL: "Choose download folder",
      openEditorTitle: "Open annotation toolbar after selection",
      openEditorDetail: "Show inline editing tools immediately after dragging a region",
      autoInsertTitle: "Auto-insert into chat composer",
      autoInsertDetail: "Attach finished screenshots directly to the active chat input",
      copyOnDoneTitle: "Copy to clipboard on finish",
      copyOnDoneDetail: "Write PNG image to the system clipboard when done or saved",
      resetTitle: "Reset defaults",
      resetDetail: "Restore default shortcut (Alt+A) and capture preferences",
      resetButton: "Reset",
      loadErrorTitle: "Failed to load screenshot settings",
      actionFailedPrefix: "Operation failed",
    }
  }
  return {
    statusEnabled: "已启用",
    statusDisabled: "已停用",
    triggerNow: "立即截屏",
    sectionShortcut: "快捷键与入口",
    sectionSave: "保存与动作",
    sectionReset: "恢复默认",
    enableTitle: "启用屏幕截图",
    enableDetail: "关闭后释放全局截屏快捷键并隐藏输入框快捷按钮",
    shortcutTitle: "截屏全局快捷键",
    shortcutDetail: "点击后按下含修饰键的组合键或 F1–F12；退格键清空，Esc 取消",
    shortcutPlaceholder: "点击录制快捷键",
    shortcutRecording: "请按下组合键…",
    shortcutClear: "清空",
    shortcutConflictTitle: "快捷键不可用",
    shortcutInvalid: "快捷键格式无效，请重新录制",
    shortcutTaken: "快捷键已被其他应用或插件占用，请更换组合键",
    shortcutConflictNotice: (detail: string) => {
      const d = (detail || "").trim()
      return d ? `快捷键已被其他应用或插件占用，请更换组合键 (${d})` : "快捷键已被其他应用或插件占用，请更换组合键"
    },
    composerBtnTitle: "在对话输入框显示截屏按钮",
    composerBtnDetail: "在输入框左下角展示圆形相机快捷入口",
    permTitle: "屏幕录制权限",
    permGrantedBadge: "已授权",
    permDeniedBadge: "未授权",
    permGrantedDetail: "可正常定格全屏截屏",
    permDeniedDetail: "请在「系统设置 › 隐私与安全性 › 屏幕录制」中勾选 Plume",
    permCheck: "重新检测",
    permGuide: "前往授权",
    saveDirTitle: "自动保存位置",
    saveDirEmpty: "未开启，完成截屏时不自动落盘",
    saveDirPick: "选择文件夹",
    saveDirChange: "更改",
    saveDirClear: "清除",
    chooseDirTitleSave: "选择截屏自动保存文件夹",
    downloadDirTitle: "下载保存位置",
    downloadDirDesktop: "默认保存到系统桌面",
    downloadDirPick: "选择文件夹",
    downloadDirReset: "恢复桌面",
    chooseDirTitleDL: "选择截屏下载文件夹",
    openEditorTitle: "截屏后打开图片编辑/标注",
    openEditorDetail: "拉出选区后展示箭头、马赛克、文字等标注工具栏",
    autoInsertTitle: "自动插入到对话框",
    autoInsertDetail: "完成截屏后直接将图片附件插入当前会话输入框并唤醒窗口",
    copyOnDoneTitle: "完成编辑后复制到剪贴板",
    copyOnDoneDetail: "点击完成或下载时将截屏 PNG 写入系统剪贴板",
    resetTitle: "恢复默认设置",
    resetDetail: "还原默认快捷键（Alt+A）及截后动作开关",
    resetButton: "恢复默认",
    loadErrorTitle: "加载截屏设置失败",
    actionFailedPrefix: "操作失败",
  }
}

export function formatShortcutLabel(acc: string, goos: string): string {
  const trimmed = (acc || "").trim()
  if (!trimmed) return ""
  const parts = trimmed
    .split("+")
    .map((p) => p.trim())
    .filter(Boolean)
  if (goos === "darwin") {
    return parts
      .map((tok) => {
        if (tok === "CmdOrCtrl" || tok === "Cmd") return "⌘"
        if (tok === "Ctrl") return "⌃"
        if (tok === "Alt") return "⌥"
        if (tok === "Shift") return "⇧"
        return tok
      })
      .join(" ")
  }
  return parts.map((tok) => (tok === "CmdOrCtrl" ? "Ctrl" : tok)).join("+")
}
