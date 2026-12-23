export interface QuoteState {
  enabled: boolean
  source: string
  customQuotes: string[]
  customQuotesText: string
  favorites: string[]
  text: string
  dayKey: string
  index: number
  total: number
  offset: number
  usingFallback: boolean
  isFavorite: boolean
  locale: string
}

export interface QuoteCopy {
  title: string
  panelSubtitle: string
  loadingQuote: string
  emptyQuote: string
  favoritesCount: (n: number) => string
  sourceBuiltin: string
  sourceCustom: string
  sourceMixed: string
  sourceLabels: string
  statusHidden: string
  statusPreview: string
  statusToday: string
  fallbackWarning: string
  prevBtn: string
  switchingBtn: string
  nextBtn: string
  resetBtn: string
  favoritedBtn: string
  favoriteBtn: string
  copyBtn: string
  removeBtn: string
  copiedCurrent: string
  copiedFavorite: string
  noticeReset: string
  noticeFavAdded: string
  noticeFavRemoved: string
  noticeQuickAdded: string
  noticeSaved: string
  tabFavorites: string
  tabQuickAdd: string
  favoritesEmptyTitle: string
  favoritesEmptyDesc: string
  quickAddTitle: string
  quickAddDesc: string
  quickAddPlaceholder: string
  quickAddBtn: string
  welcomeToggleTitle: string
  welcomeToggleDesc: string
  sourceTitle: string
  sourceDescBuiltin: string
  sourceDescCustom: string
  sourceDescMixed: string
  customTitle: string
  customStats: (lines: number, chars: number) => string
  customPlaceholder: string
  nativeHint: string
  savingBtn: string
  saveBtn: string
}

const zhCopy: QuoteCopy = {
  title: "每日一句",
  panelSubtitle: "← / → 键盘切句 · 同步更新新对话欢迎页",
  loadingQuote: "正在加载今日语录...",
  emptyQuote: "暂无可展示语录",
  favoritesCount: (n) => `收藏 ${n}`,
  sourceBuiltin: "内置精选",
  sourceCustom: "仅自定义",
  sourceMixed: "混合轮换",
  sourceLabels: "内置精选,仅自定义,混合轮换",
  statusHidden: "欢迎页已隐藏",
  statusPreview: "已切换预览",
  statusToday: "今日语录",
  fallbackWarning: "当前选择「仅自定义」但列表为空，已自动回退展示内置精选语录。",
  prevBtn: "上一句",
  switchingBtn: "切换中...",
  nextBtn: "换一句",
  resetBtn: "恢复今日",
  favoritedBtn: "已收藏",
  favoriteBtn: "收藏",
  copyBtn: "复制",
  removeBtn: "移除",
  copiedCurrent: "已复制当前语录",
  copiedFavorite: "已复制收藏语录",
  noticeReset: "已恢复今日语录",
  noticeFavAdded: "已加入收藏夹",
  noticeFavRemoved: "已移出收藏夹",
  noticeQuickAdded: "已收录到自定义语录",
  noticeSaved: "每日一句设置已保存",
  tabFavorites: "收藏夹",
  tabQuickAdd: "快速记一句",
  favoritesEmptyTitle: "还没有收藏的语录",
  favoritesEmptyDesc: "点击上方「收藏」按钮，把喜欢的句子留在这里随时回看。",
  quickAddTitle: "收录一句自己的灵感",
  quickAddDesc: "保存后自动加入自定义语录库；若当前为「内置精选」，将自动切为「混合轮换」。",
  quickAddPlaceholder: "写一句想在每天新对话看到的句子，回车收录...",
  quickAddBtn: "收录",
  welcomeToggleTitle: "在新对话欢迎页展示每日一句",
  welcomeToggleDesc: "关闭后欢迎页问候下方保持空白，右侧面板仍可随时打开查看",
  sourceTitle: "语录来源",
  sourceDescBuiltin: "仅展示插件内置双语精选语录",
  sourceDescCustom: "优先展示下方自定义语录（为空时自动回退内置）",
  sourceDescMixed: "合并自定义语录与内置精选语录共同轮换",
  customTitle: "自定义语录（每行一条）",
  customStats: (lines, chars) => `${lines} / 100 条 · ${chars} / 2048 字`,
  customPlaceholder: "每行输入一条你喜欢的句子，例如：\n写好每一行克制而清晰的代码。\n慢慢来，反而比较快。",
  nativeHint: "原生 TSX 渲染（presentation: tsx · 零 WebView）",
  savingBtn: "保存中...",
  saveBtn: "保存设置",
}

const enCopy: QuoteCopy = {
  title: "Daily Quote",
  panelSubtitle: "← / → switch quotes · syncs with new-chat welcome",
  loadingQuote: "Loading today's quote...",
  emptyQuote: "No quotes available",
  favoritesCount: (n) => `Saved ${n}`,
  sourceBuiltin: "Built-in",
  sourceCustom: "Custom only",
  sourceMixed: "Mixed",
  sourceLabels: "Built-in,Custom only,Mixed",
  statusHidden: "Hidden on welcome",
  statusPreview: "Previewing",
  statusToday: "Today's quote",
  fallbackWarning: "Custom-only mode is empty; showing built-in quotes as fallback.",
  prevBtn: "Previous",
  switchingBtn: "Switching...",
  nextBtn: "Next quote",
  resetBtn: "Back to today",
  favoritedBtn: "Saved",
  favoriteBtn: "Save",
  copyBtn: "Copy",
  removeBtn: "Remove",
  copiedCurrent: "Quote copied",
  copiedFavorite: "Saved quote copied",
  noticeReset: "Restored today's quote",
  noticeFavAdded: "Added to favorites",
  noticeFavRemoved: "Removed from favorites",
  noticeQuickAdded: "Added to custom quotes",
  noticeSaved: "Daily Quote settings saved",
  tabFavorites: "Favorites",
  tabQuickAdd: "Quick add",
  favoritesEmptyTitle: "No saved quotes yet",
  favoritesEmptyDesc: "Click Save above to keep favorite quotes here for quick review.",
  quickAddTitle: "Add your own quote",
  quickAddDesc: "Appends to your custom library; if currently Built-in, switches automatically to Mixed.",
  quickAddPlaceholder: "Write a quote to see on new chats, press Enter to save...",
  quickAddBtn: "Add",
  welcomeToggleTitle: "Show Daily Quote on new-chat welcome",
  welcomeToggleDesc: "When off, the welcome page stays clean while the side panel remains available",
  sourceTitle: "Quote source",
  sourceDescBuiltin: "Show only the built-in bilingual curated quotes",
  sourceDescCustom: "Prefer your custom quotes below (falls back to built-in when empty)",
  sourceDescMixed: "Rotate across both custom and built-in quotes",
  customTitle: "Custom quotes (one per line)",
  customStats: (lines, chars) => `${lines} / 100 lines · ${chars} / 2048 chars`,
  customPlaceholder: "Enter one quote per line, for example:\nWrite clear, restrained code.\nSlow is smooth, smooth is fast.",
  nativeHint: "Native TSX rendering (presentation: tsx · zero WebView)",
  savingBtn: "Saving...",
  saveBtn: "Save settings",
}

export function copyForLocale(locale: string): QuoteCopy {
  const norm = (locale || "").trim().toLowerCase()
  return norm.startsWith("en") ? enCopy : zhCopy
}
