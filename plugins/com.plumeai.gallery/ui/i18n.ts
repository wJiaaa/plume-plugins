export interface GalleryCopy {
  isZh: boolean
  pageTitle: string
  countLabel: (count: number) => string
  searchPlaceholder: string
  clearSearch: string
  clearFilters: string
  filterAll: string
  filterGenerated: string
  filterAnnotated: string
  filterScreenshot: string
  allSessions: string
  sessionFilterLabel: string
  emptyTitle: string
  emptyBody: string
  noMatch: string
  retry: string
  dismiss: string
  today: string
  yesterday: string
  chainTip: (count: number) => string
  stepsCount: (count: number) => string
  detailLineage: string
  detailPrompt: string
  detailParams: string
  detailExtra: string
  detailModel: string
  factSize: string
  factRatio: string
  factQuality: string
  factAuto: string
  factDuration: string
  factKind: string
  factSource: string
  kindGenerated: string
  kindAnnotated: string
  kindScreenshot: string
  kindReference: string
  markedStep: string
  givenStep: string
  screenshotStep: string
  stepEdited: string
  stepDrawn: string
  stepAnnotated: string
  stepScreenshot: string
  noWords: string
  closeDetail: string
  previous: string
  next: string
  resizePanel: string
  zoom: string
  untitled: string
  locateChat: string
  copyImage: string
  copyPrompt: string
  copied: string
  saveAs: string
  revealInFinder: string
  attachToChat: string
  deleteImage: string
  deleteTitle: string
  deleteDetail: string
  deleteConfirm: string
  cancel: string
  revisedPrefix: string
  annotate: string
  markedAlt: string
  unmark: string
  editPlaceholder: string
  editMarkedPlaceholder: string
  editSend: string
  statusSent: string
  statusDrafted: string
  statusAttached: string
  statusCopied: string
  statusSaved: string
  statusRevealed: string
  statusDeleted: string
  lightboxClose: string
  lightboxZoomOut: string
  lightboxZoomIn: string
  lightboxZoomReset: string
  lightboxZoomFit: string
  lightboxCopy: string
  lightboxSaveAs: string
  lightboxAnnotate: string
  loading: string
  formatDayHeading: (day: Date, now: Date) => string
  formatWhen: (unixSec: number) => string
  formatClock: (unixSec: number) => string
}

const ZH_WEEKDAYS = ["周日", "周一", "周二", "周三", "周四", "周五", "周六"]
const EN_WEEKDAYS = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"]
const EN_MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"]

function pad2(n: number): string {
  return n < 10 ? `0${n}` : `${n}`
}

function formatClockCommon(unixSec: number): string {
  if (!unixSec || unixSec <= 0) return ""
  const d = new Date(unixSec * 1000)
  return `${pad2(d.getHours())}:${pad2(d.getMinutes())}`
}

function isSameCalendarDay(a: Date, b: Date): boolean {
  return a.getFullYear() === b.getFullYear() && a.getMonth() === b.getMonth() && a.getDate() === b.getDate()
}

function makeDayHeadingFormatter(isZh: boolean, todayText: string, yesterdayText: string) {
  return (day: Date, now: Date): string => {
    const today = new Date(now.getFullYear(), now.getMonth(), now.getDate())
    const yesterday = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 1)
    const target = new Date(day.getFullYear(), day.getMonth(), day.getDate())
    if (isSameCalendarDay(target, today)) return todayText
    if (isSameCalendarDay(target, yesterday)) return yesterdayText
    const sameYear = target.getFullYear() === today.getFullYear()
    if (isZh) {
      if (sameYear) {
        return `${target.getMonth() + 1}月${target.getDate()}日 ${ZH_WEEKDAYS[target.getDay()]}`
      }
      return `${target.getFullYear()}年${target.getMonth() + 1}月${target.getDate()}日`
    }
    if (sameYear) {
      return `${EN_WEEKDAYS[target.getDay()]}, ${EN_MONTHS[target.getMonth()]} ${target.getDate()}`
    }
    return `${EN_MONTHS[target.getMonth()]} ${target.getDate()}, ${target.getFullYear()}`
  }
}

const zhCopy: GalleryCopy = {
  isZh: true,
  pageTitle: "画廊",
  countLabel: (count) => `${count} 张图`,
  searchPlaceholder: "搜索说过的话、提示词或对话",
  clearSearch: "清空搜索",
  clearFilters: "清除筛选",
  filterAll: "全部",
  filterGenerated: "生图",
  filterAnnotated: "批注",
  filterScreenshot: "截屏",
  allSessions: "全部对话",
  sessionFilterLabel: "按来源对话筛选",
  emptyTitle: "还没有图片",
  emptyBody: "在对话中生成图片、标注图片或截屏后，所有图片都会自动收在这里。",
  noMatch: "没有找到相关的图片",
  retry: "重试",
  dismiss: "关闭",
  today: "今天",
  yesterday: "昨天",
  chainTip: (count) => `共 ${count} 步衍生`,
  stepsCount: (count) => `${count} 步`,
  detailLineage: "衍生谱系",
  detailPrompt: "提示词",
  detailParams: "参数",
  detailExtra: "扩展参数",
  detailModel: "模型",
  factSize: "尺寸",
  factRatio: "比例",
  factQuality: "清晰度",
  factAuto: "自动",
  factDuration: "耗时",
  factKind: "类型",
  factSource: "来源",
  kindGenerated: "生图",
  kindAnnotated: "批注",
  kindScreenshot: "截屏",
  kindReference: "参考图",
  markedStep: "在图上做了标注",
  givenStep: "你附上的图片",
  screenshotStep: "屏幕截图",
  stepEdited: "修改",
  stepDrawn: "生成",
  stepAnnotated: "批注",
  stepScreenshot: "截屏",
  noWords: "（没有文字说明）",
  closeDetail: "返回画廊",
  previous: "上一张",
  next: "下一张",
  resizePanel: "调整信息栏宽度",
  zoom: "放大查看",
  untitled: "未命名对话",
  locateChat: "在对话中查看",
  copyImage: "复制图片",
  copyPrompt: "复制提示词",
  copied: "已复制",
  saveAs: "另存为…",
  revealInFinder: "在访达中定位",
  attachToChat: "附加到对话",
  deleteImage: "从画廊移除",
  deleteTitle: "从画廊移除这张图片？",
  deleteDetail: "仅从共享画廊移除记录与元数据；若该图片仍在对话消息中使用，对话里的图片会继续正常显示。",
  deleteConfirm: "确认移除",
  cancel: "取消",
  revisedPrefix: "服务商改写为：",
  annotate: "在图上标注",
  markedAlt: "标注过的图",
  unmark: "去掉标注",
  editPlaceholder: "想怎么改？回车发到这张图所在的对话",
  editMarkedPlaceholder: "照标注怎么改？回车发到对话里",
  editSend: "发到对话",
  statusSent: "已发送到对话",
  statusDrafted: "已载入对话草稿框",
  statusAttached: "已附加到对话输入框",
  statusCopied: "已复制图片",
  statusSaved: "已保存图片",
  statusRevealed: "已在访达中定位",
  statusDeleted: "已从画廊移除",
  lightboxClose: "关闭预览",
  lightboxZoomOut: "缩小",
  lightboxZoomIn: "放大",
  lightboxZoomReset: "恢复适应窗口",
  lightboxZoomFit: "适应窗口",
  lightboxCopy: "复制图片",
  lightboxSaveAs: "另存为…",
  lightboxAnnotate: "在图上标注",
  loading: "正在加载…",
  formatDayHeading: makeDayHeadingFormatter(true, "今天", "昨天"),
  formatWhen: (unixSec) => {
    if (!unixSec || unixSec <= 0) return ""
    const d = new Date(unixSec * 1000)
    return `${d.getMonth() + 1}月${d.getDate()}日 ${pad2(d.getHours())}:${pad2(d.getMinutes())}`
  },
  formatClock: formatClockCommon,
}

const enCopy: GalleryCopy = {
  isZh: false,
  pageTitle: "Gallery",
  countLabel: (count) => (count === 1 ? "1 picture" : `${count} pictures`),
  searchPlaceholder: "Search what you asked, prompts or conversations",
  clearSearch: "Clear search",
  clearFilters: "Clear filters",
  filterAll: "All",
  filterGenerated: "Generated",
  filterAnnotated: "Annotated",
  filterScreenshot: "Screenshots",
  allSessions: "All conversations",
  sessionFilterLabel: "Filter by conversation",
  emptyTitle: "No pictures yet",
  emptyBody: "Images generated in chat, annotated pictures, and screenshots will all appear here.",
  noMatch: "No pictures match",
  retry: "Retry",
  dismiss: "Dismiss",
  today: "Today",
  yesterday: "Yesterday",
  chainTip: (count) => `${count} steps in this picture's history`,
  stepsCount: (count) => (count === 1 ? "1 step" : `${count} steps`),
  detailLineage: "How it was made",
  detailPrompt: "Prompt",
  detailParams: "Details",
  detailExtra: "Extra parameters",
  detailModel: "Model",
  factSize: "Size",
  factRatio: "Aspect ratio",
  factQuality: "Quality",
  factAuto: "Auto",
  factDuration: "Took",
  factKind: "Type",
  factSource: "Source",
  kindGenerated: "Generated",
  kindAnnotated: "Annotated",
  kindScreenshot: "Screenshot",
  kindReference: "Reference",
  markedStep: "Marked up the picture",
  givenStep: "A picture you attached",
  screenshotStep: "Screenshot",
  stepEdited: "Edited",
  stepDrawn: "Drawn",
  stepAnnotated: "Annotated",
  stepScreenshot: "Screenshot",
  noWords: "(no message)",
  closeDetail: "Back to the gallery",
  previous: "Previous picture",
  next: "Next picture",
  resizePanel: "Resize the side panel",
  zoom: "View full size",
  untitled: "Untitled conversation",
  locateChat: "Show in conversation",
  copyImage: "Copy image",
  copyPrompt: "Copy prompt",
  copied: "Copied",
  saveAs: "Save as…",
  revealInFinder: "Reveal in Finder",
  attachToChat: "Attach to conversation",
  deleteImage: "Remove from gallery",
  deleteTitle: "Remove this picture from Gallery?",
  deleteDetail: "Only removes this shared gallery entry. Images referenced in existing conversations remain intact.",
  deleteConfirm: "Remove",
  cancel: "Cancel",
  revisedPrefix: "The provider rewrote it as: ",
  annotate: "Annotate the picture",
  markedAlt: "Annotated picture",
  unmark: "Drop the annotations",
  editPlaceholder: "What should change? Enter sends it to this picture's conversation",
  editMarkedPlaceholder: "How should it change, going by your marks? Enter sends it",
  editSend: "Send to the conversation",
  statusSent: "Sent to conversation",
  statusDrafted: "Loaded into conversation draft",
  statusAttached: "Attached to conversation draft",
  statusCopied: "Image copied",
  statusSaved: "Image saved",
  statusRevealed: "Revealed in file manager",
  statusDeleted: "Removed from gallery",
  lightboxClose: "Close preview",
  lightboxZoomOut: "Zoom out",
  lightboxZoomIn: "Zoom in",
  lightboxZoomReset: "Reset zoom",
  lightboxZoomFit: "Fit to window",
  lightboxCopy: "Copy image",
  lightboxSaveAs: "Save as…",
  lightboxAnnotate: "Annotate the picture",
  loading: "Loading…",
  formatDayHeading: makeDayHeadingFormatter(false, "Today", "Yesterday"),
  formatWhen: (unixSec) => {
    if (!unixSec || unixSec <= 0) return ""
    const d = new Date(unixSec * 1000)
    return `${EN_MONTHS[d.getMonth()]} ${d.getDate()}, ${pad2(d.getHours())}:${pad2(d.getMinutes())}`
  },
  formatClock: formatClockCommon,
}

export function copyForLocale(locale?: string): GalleryCopy {
  const low = (locale || "").trim().toLowerCase()
  if (low.startsWith("en")) return enCopy
  return zhCopy
}
