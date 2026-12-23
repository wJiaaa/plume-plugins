export interface BriefCopy {
  title: string
  statusReady: string
  statusWriting: string
  statusFailed: string
  approvedPlan: string
  previewBtn: string
  previewTooltip: string
  backgroundLabel: string
  focusLabel: string
  filesLabel: string
  previewUnavailable: string
  english: boolean
}

const zhCopy: BriefCopy = {
  title: "审阅简报",
  statusReady: "已就绪",
  statusWriting: "正在写入简报…",
  statusFailed: "写入失败",
  approvedPlan: "含已批准计划",
  previewBtn: "预览 intent.md",
  previewTooltip: "在右侧预览面板打开审阅简报 intent.md",
  backgroundLabel: "背景",
  focusLabel: "关注点",
  filesLabel: "涉及文件",
  previewUnavailable: "当前环境未提供文件预览能力",
  english: false,
}

const enCopy: BriefCopy = {
  title: "Review Brief",
  statusReady: "Ready",
  statusWriting: "Writing brief…",
  statusFailed: "Failed",
  approvedPlan: "Approved Plan",
  previewBtn: "Preview intent.md",
  previewTooltip: "Open review brief intent.md in the preview panel",
  backgroundLabel: "Background",
  focusLabel: "Focus",
  filesLabel: "Files",
  previewUnavailable: "File preview is unavailable",
  english: true,
}

export function copyForLocale(locale: string | undefined | null): BriefCopy {
  const norm = (locale || "").trim().toLowerCase()
  if (norm.startsWith("en")) {
    return enCopy
  }
  return zhCopy
}

export function formatFileCount(copy: BriefCopy, n: number): string {
  if (copy.english) {
    return n === 1 ? "1 file" : `${n} files`
  }
  return `${n} 个文件`
}
