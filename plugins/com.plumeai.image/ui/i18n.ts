export interface ImageCardCopy {
  isZh: boolean
  generating: string
  stageBrief: string
  stageDraft: string
  stageScene: string
  stageDetail: string
  stageFinish: string
  retrying: string
  editBtn: string
  downloadBtn: string
  loadFailed: string
  partial: (missing: number) => string
  failedTitle: string
  quotaSpent: (model: string) => string
  resetsIn: (span: string) => string
  notAllowed: (model: string) => string
  notAllowedHint: string
  refused: string
  refusedHint: string
  menuOpenInTab: string
  menuAddToChat: string
  menuView: string
  menuCopy: string
  menuAnnotate: string
  menuReveal: string
  menuDownload: string
  toastCopied: string
  toastSaved: string
  toastAttached: string
}

const zhCopy: ImageCardCopy = {
  isZh: true,
  generating: "正在生成图片",
  stageBrief: "正在理解需求",
  stageDraft: "勾勒初稿",
  stageScene: "铺陈画面",
  stageDetail: "打磨细节",
  stageFinish: "最后润色",
  retrying: "连接不稳，正在重试",
  editBtn: "编辑",
  downloadBtn: "下载",
  loadFailed: "图片加载失败",
  partial: (missing) => `${missing} 张没有生成出来`,
  failedTitle: "图片没有生成出来",
  quotaSpent: (model) => (model ? `${model} 的额度用完了` : "图像模型的额度用完了"),
  resetsIn: (span) => `约 ${span} 后恢复`,
  notAllowed: (model) => (model ? `这个密钥不能使用 ${model}` : "当前密钥不能使用目标图像模型"),
  notAllowedHint: "到服务商后台给这个密钥开放该模型，或改用包含它的分组地址",
  refused: "这次请求被内容安全策略拒绝了",
  refusedHint: "同样的请求再发也会被拒，换个说法或去掉它不允许的内容",
  menuOpenInTab: "在新标签页中打开图片",
  menuAddToChat: "添加到聊天",
  menuView: "查看大图",
  menuCopy: "复制图片",
  menuAnnotate: "批注",
  menuReveal: "在文件管理器中显示",
  menuDownload: "下载副本",
  toastCopied: "已复制图片到剪贴板",
  toastSaved: "已保存图片",
  toastAttached: "已添加到对话输入框",
}

const enCopy: ImageCardCopy = {
  isZh: false,
  generating: "Generating image",
  stageBrief: "Reading the brief",
  stageDraft: "Making the first draft",
  stageScene: "Setting the scene",
  stageDetail: "Refining the details",
  stageFinish: "Final touches",
  retrying: "Connection hiccup — retrying",
  editBtn: "Edit",
  downloadBtn: "Download",
  loadFailed: "The picture could not be loaded",
  partial: (missing) => `${missing} picture(s) didn't arrive`,
  failedTitle: "The picture didn't come through",
  quotaSpent: (model) => (model ? `${model} is out of quota` : "Image model is out of quota"),
  resetsIn: (span) => `Resets in about ${span}`,
  notAllowed: (model) => (model ? `This key can't use ${model}` : "This key can't use the selected image model"),
  notAllowedHint: "Allow the model for this key in the provider's console, or use the address of a group that includes it",
  refused: "The request was refused under the content policy",
  refusedHint: "Sending it again will be refused the same way; rephrase it or leave out what the policy objects to",
  menuOpenInTab: "Open image in a new tab",
  menuAddToChat: "Add to chat",
  menuView: "View full size",
  menuCopy: "Copy image",
  menuAnnotate: "Annotate",
  menuReveal: "Show in file manager",
  menuDownload: "Download a copy",
  toastCopied: "Image copied to clipboard",
  toastSaved: "Image saved",
  toastAttached: "Added to chat composer",
}

export function copyForLocale(locale?: string): ImageCardCopy {
  const low = (locale || "").trim().toLowerCase()
  if (low.startsWith("en")) return enCopy
  return zhCopy
}
