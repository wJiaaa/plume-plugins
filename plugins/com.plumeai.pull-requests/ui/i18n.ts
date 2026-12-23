import type { Platform } from "./types"

export interface PRCopy {
  isEn: boolean
  // 侧栏
  refresh: string
  refreshing: string
  settingsHosting: string
  searchPlaceholder: string
  clearSearch: string
  filterAll: string
  filterReviewing: string
  filterAuthored: string
  groupWaitingReview: string
  groupAuthored: string
  groupReviewed: string
  emptyAddAccount: string
  emptyNoAccountsTitle: string
  hostsSupported: string
  emptyListTitle: string
  openExternal: string
  // 主舞台顶栏与空态
  tabSummary: string
  tabCode: string
  reloadDetail: string
  reviewWithAgent: string
  askAgent: string
  selectHintTitle: string
  emptyNoAccountsSub: string
  retry: string
  // 5 行元数据
  metaBranch: string
  metaReviewers: string
  metaNoReviewers: string
  metaComments: string
  metaCommentCount: (n: number) => string
  metaFiles: (n: number) => string
  metaStatus: string
  // 检查与合并状态
  sectionDescription: string
  noDescription: string
  sectionChecks: string
  noChecks: string
  checkPassed: string
  checkFailed: string
  checkPending: string
  envCheckSuccess: string
  envCheckFailure: string
  envCheckPending: string
  checksPassedSummary: (total: number) => string
  checksFailedSummary: (failed: number, total: number) => string
  checksRunningSummary: (pending: number, total: number) => string
  stateMerged: string
  stateClosed: string
  stateDraft: string
  stateConflicted: string
  stateReviewable: string
  // 活动时间线
  sectionActivity: string
  allInBrowser: string
  activityOpened: (author: string) => string
  activityNoText: string
  verdictApproved: string
  verdictRequested: string
  verdictDismissed: string
  verdictCommented: string
  // 底部评审栏与确认弹窗
  reviewPlaceholder: string
  btnApprove: string
  btnRequestChanges: string
  requestChangesTip: string
  btnPostComment: string
  reviewCommentRequired: string
  reviewReasonRequired: string
  confirmTitleApprove: string
  confirmTitleRequestChanges: string
  confirmTitleComment: string
  confirmMeta: (accountLabel: string, repo: string, num: number) => string
  confirmBodyEmpty: string
  confirmCancel: string
  confirmSubmit: string
  submitSuccess: (num: number) => string
  submitFailed: (err: string) => string
  // 右侧审查助手
  assistantTitle: string
  closeAssistant: string
  assistantPlaceholder: string
  draftedToAssistant: string
  // 代码差异
  diffUnified: string
  diffSplit: string
  diffWrap: string
  diffExpandAll: string
  diffCollapseAll: string
  diffCopyPath: string
  diffCopiedPath: string
  diffBinary: string
  diffLoading: string
  diffNoLineDiff: string
  diffEmpty: string
  diffTruncatedLines: string
  diffTruncatedFiles: (shown: number, total: number) => string
  // 相对时间
  relJustNow: string
  relMinutes: (n: number) => string
  relHours: (n: number) => string
  relDays: (n: number) => string
  relMonths: (n: number) => string
  relYears: (n: number) => string
  // 账号设置页
  settingsAddAccount: string
  settingsEditAccount: string
  settingsOpenPage: string
  settingsNoAccounts: string
  settingsTokenSaved: string
  settingsTokenMissing: string
  settingsDeleteBtn: string
  settingsDeleteTitle: string
  settingsDeleteDetail: (title: string) => string
  settingsPlatform: string
  settingsBaseUrl: string
  settingsToken: string
  settingsTokenHint: string
  settingsTokenPlaceholder: string
  settingsTokenEditPlaceholder: string
  settingsScopesLabel: string
  settingsCreateTokenLink: string
  settingsLabel: string
  settingsVerifying: string
  settingsVerifyAndSave: string
  settingsTokenRequired: string
  scopesFor: (platform: Platform) => string
  unsafeUrlBlocked: string
}

const ZH: PRCopy = {
  isEn: false,
  refresh: "刷新",
  refreshing: "刷新中…",
  settingsHosting: "代码托管",
  searchPlaceholder: "搜索 PR 标题、仓库、分支或 #编号…",
  clearSearch: "清空",
  filterAll: "全部",
  filterReviewing: "待审查",
  filterAuthored: "我创建",
  groupWaitingReview: "等你审查",
  groupAuthored: "我创建的",
  groupReviewed: "已审查",
  emptyAddAccount: "添加代码托管账号",
  emptyNoAccountsTitle: "尚未连接代码托管账号",
  hostsSupported: "支持 GitHub、GitLab、Gitea / Forgejo 与 Gitee",
  emptyListTitle: "暂无拉取请求",
  openExternal: "在浏览器中打开",
  tabSummary: "摘要",
  tabCode: "代码",
  reloadDetail: "刷新详情",
  reviewWithAgent: "用 Agent 审查",
  askAgent: "询问 Agent",
  selectHintTitle: "在左侧选择一条拉取请求查看详情",
  emptyNoAccountsSub: "连接账号后即可在此查看待审查与我创建的 PR，并直接在应用内预览 Diff 与提交审查意见。",
  retry: "重试",
  metaBranch: "分支",
  metaReviewers: "审查者",
  metaNoReviewers: "暂无审查者",
  metaComments: "评论",
  metaCommentCount: (n) => `${n} 条评论`,
  metaFiles: (n) => `${n} 个文件`,
  metaStatus: "状态",
  sectionDescription: "描述",
  noDescription: "无描述",
  sectionChecks: "检查",
  noChecks: "无检查",
  checkPassed: "通过",
  checkFailed: "失败",
  checkPending: "运行中",
  envCheckSuccess: "检查通过",
  envCheckFailure: "检查失败",
  envCheckPending: "检查运行中",
  checksPassedSummary: (total) => `全部 ${total} 项通过`,
  checksFailedSummary: (failed, total) => `${failed}/${total} 项失败`,
  checksRunningSummary: (pending, total) => `${pending}/${total} 项运行中`,
  stateMerged: "已合并",
  stateClosed: "已关闭",
  stateDraft: "草稿",
  stateConflicted: "存在冲突",
  stateReviewable: "可审查",
  sectionActivity: "活动",
  allInBrowser: "在浏览器中查看全部",
  activityOpened: (author) => `${author} 创建了拉取请求`,
  activityNoText: "无正文",
  verdictApproved: "已批准",
  verdictRequested: "待审查",
  verdictDismissed: "已驳回",
  verdictCommented: "已评论",
  reviewPlaceholder: "写下审查意见或评论（⌘/Ctrl+Enter 发表评论）…",
  btnApprove: "批准",
  btnRequestChanges: "请求修改",
  requestChangesTip: "请求修改需填写具体修改意见",
  btnPostComment: "发表评论",
  reviewCommentRequired: "请先输入评论内容",
  reviewReasonRequired: "请求修改需填写具体修改意见",
  confirmTitleApprove: "确认批准此拉取请求",
  confirmTitleRequestChanges: "确认请求修改",
  confirmTitleComment: "确认发表评论",
  confirmMeta: (acct, repo, num) => `将通过账号「${acct}」向 ${repo} #${num} 提交`,
  confirmBodyEmpty: "（未附带正文）",
  confirmCancel: "取消",
  confirmSubmit: "确认提交",
  submitSuccess: (num) => `已提交 #${num} 的审查意见`,
  submitFailed: (err) => `提交失败：${err}`,
  assistantTitle: "PR 审查助手",
  closeAssistant: "收起 PR 审查助手",
  assistantPlaceholder: "针对当前 PR 提问，或让 Agent 深度审查代码差异…",
  draftedToAssistant: "已将 PR 上下文填入右侧输入框，请确认后发送",
  diffUnified: "统一视图",
  diffSplit: "并排对比",
  diffWrap: "自动换行",
  diffExpandAll: "全部展开",
  diffCollapseAll: "全部收起",
  diffCopyPath: "复制文件路径",
  diffCopiedPath: "已复制路径",
  diffBinary: "二进制文件，无法展示行级差异",
  diffLoading: "加载补丁中…",
  diffNoLineDiff: "无行级差异",
  diffEmpty: "暂无代码差异",
  diffTruncatedLines: "该文件补丁过大，已截断部分行",
  diffTruncatedFiles: (shown, total) => `文件数量过多，仅展示前 ${shown} / ${total} 个文件`,
  relJustNow: "刚刚",
  relMinutes: (n) => `${n} 分钟前`,
  relHours: (n) => `${n} 小时前`,
  relDays: (n) => `${n} 天前`,
  relMonths: (n) => `${n} 个月前`,
  relYears: (n) => `${n} 年前`,
  settingsAddAccount: "添加账号",
  settingsEditAccount: "编辑账号",
  settingsOpenPage: "拉取请求",
  settingsNoAccounts: "尚未连接代码托管账号，点击「添加账号」配置 GitHub、GitLab、Gitea 或 Gitee。",
  settingsTokenSaved: "令牌已保存",
  settingsTokenMissing: "缺少令牌",
  settingsDeleteBtn: "删除",
  settingsDeleteTitle: "删除代码托管账号",
  settingsDeleteDetail: (title) => `确认删除账号「${title}」及其加密保存的个人访问令牌吗？`,
  settingsPlatform: "代码托管平台",
  settingsBaseUrl: "实例地址",
  settingsToken: "个人访问令牌（PAT）",
  settingsTokenHint: "加密存储于本机保险库，编辑时留空则保留现有令牌",
  settingsTokenPlaceholder: "粘贴个人访问令牌（PAT）",
  settingsTokenEditPlaceholder: "留空则保留当前已保存令牌",
  settingsScopesLabel: "所需令牌权限",
  settingsCreateTokenLink: "前往创建令牌",
  settingsLabel: "备注标签（可选）",
  settingsVerifying: "验证中…",
  settingsVerifyAndSave: "验证并保存",
  settingsTokenRequired: "请填写个人访问令牌（PAT）",
  scopesFor: (p) => {
    switch (p) {
      case "gitlab":
        return "需要 api 权限（仅只读浏览可勾选 read_api，发表评论与批准需 api）。"
      case "gitea":
        return "需要 read:user 与 write:repository（或 write:issue / write:pull_request）权限。"
      case "gitee":
        return "需要 projects、pull_requests 与 user_info 权限。"
      default:
        return "Classic Token 需勾选 repo（私有仓）或 public_repo（公开仓）与 read:user；Fine-grained Token 需 Pull requests（读写）与 Contents（只读）。"
    }
  },
  unsafeUrlBlocked: "已拦截不安全外链：仅允许打开 http:// 或 https:// 链接",
}

const EN: PRCopy = {
  isEn: true,
  refresh: "Refresh",
  refreshing: "Refreshing…",
  settingsHosting: "Code Hosting",
  searchPlaceholder: "Search PR title, repo, branch, or #number…",
  clearSearch: "Clear",
  filterAll: "All",
  filterReviewing: "Reviewing",
  filterAuthored: "Created",
  groupWaitingReview: "Waiting for review",
  groupAuthored: "Created by me",
  groupReviewed: "Reviewed",
  emptyAddAccount: "Add code hosting account",
  emptyNoAccountsTitle: "No code hosting accounts connected",
  hostsSupported: "Supports GitHub, GitLab, Gitea / Forgejo, and Gitee",
  emptyListTitle: "No pull requests",
  openExternal: "Open in browser",
  tabSummary: "Summary",
  tabCode: "Code",
  reloadDetail: "Reload details",
  reviewWithAgent: "Review with Agent",
  askAgent: "Ask Agent",
  selectHintTitle: "Select a pull request on the left to inspect details",
  emptyNoAccountsSub: "Connect an account to browse pull requests, inspect diffs, and submit reviews directly in Plume.",
  retry: "Retry",
  metaBranch: "Branch",
  metaReviewers: "Reviewers",
  metaNoReviewers: "No reviewers",
  metaComments: "Comments",
  metaCommentCount: (n) => `${n} ${n === 1 ? "comment" : "comments"}`,
  metaFiles: (n) => `${n} ${n === 1 ? "file" : "files"}`,
  metaStatus: "Status",
  sectionDescription: "Description",
  noDescription: "No description provided.",
  sectionChecks: "Checks",
  noChecks: "No checks",
  checkPassed: "Passed",
  checkFailed: "Failed",
  checkPending: "Running",
  envCheckSuccess: "Checks passed",
  envCheckFailure: "Checks failed",
  envCheckPending: "Checks running",
  checksPassedSummary: (total) => `All ${total} passed`,
  checksFailedSummary: (failed, total) => `${failed}/${total} failed`,
  checksRunningSummary: (pending, total) => `${pending}/${total} running`,
  stateMerged: "Merged",
  stateClosed: "Closed",
  stateDraft: "Draft",
  stateConflicted: "Conflicted",
  stateReviewable: "Reviewable",
  sectionActivity: "Activity",
  allInBrowser: "View all in browser",
  activityOpened: (author) => `${author} opened this pull request`,
  activityNoText: "No body",
  verdictApproved: "Approved",
  verdictRequested: "Requested",
  verdictDismissed: "Dismissed",
  verdictCommented: "Commented",
  reviewPlaceholder: "Write review comment or feedback (⌘/Ctrl+Enter to post)…",
  btnApprove: "Approve",
  btnRequestChanges: "Request changes",
  requestChangesTip: "Requesting changes requires specific feedback",
  btnPostComment: "Post comment",
  reviewCommentRequired: "Please enter a comment first",
  reviewReasonRequired: "Please explain the requested changes",
  confirmTitleApprove: "Confirm approval",
  confirmTitleRequestChanges: "Confirm request changes",
  confirmTitleComment: "Confirm comment",
  confirmMeta: (acct, repo, num) => `Submit via "${acct}" to ${repo} #${num}`,
  confirmBodyEmpty: "(No comment body)",
  confirmCancel: "Cancel",
  confirmSubmit: "Submit",
  submitSuccess: (num) => `Submitted review for #${num}`,
  submitFailed: (err) => `Submit failed: ${err}`,
  assistantTitle: "PR Review Assistant",
  closeAssistant: "Close PR Review Assistant",
  assistantPlaceholder: "Ask about this PR or let Agent review the diff…",
  draftedToAssistant: "PR context drafted in assistant — review and send when ready",
  diffUnified: "Unified",
  diffSplit: "Split",
  diffWrap: "Word wrap",
  diffExpandAll: "Expand all",
  diffCollapseAll: "Collapse all",
  diffCopyPath: "Copy file path",
  diffCopiedPath: "Path copied",
  diffBinary: "Binary file — line diff unavailable",
  diffLoading: "Loading patch…",
  diffNoLineDiff: "No line diff",
  diffEmpty: "No code changes",
  diffTruncatedLines: "Patch is large; some lines were truncated",
  diffTruncatedFiles: (shown, total) => `Too many files; showing first ${shown} of ${total}`,
  relJustNow: "just now",
  relMinutes: (n) => `${n}m ago`,
  relHours: (n) => `${n}h ago`,
  relDays: (n) => `${n}d ago`,
  relMonths: (n) => `${n}mo ago`,
  relYears: (n) => `${n}y ago`,
  settingsAddAccount: "Add account",
  settingsEditAccount: "Edit account",
  settingsOpenPage: "Pull Requests",
  settingsNoAccounts: "No code hosting accounts connected. Click \"Add account\" to connect GitHub, GitLab, Gitea, or Gitee.",
  settingsTokenSaved: "Token saved",
  settingsTokenMissing: "Token missing",
  settingsDeleteBtn: "Delete",
  settingsDeleteTitle: "Delete code hosting account",
  settingsDeleteDetail: (title) => `Delete account "${title}" and its sealed personal access token?`,
  settingsPlatform: "Hosting platform",
  settingsBaseUrl: "Instance URL",
  settingsToken: "Personal Access Token (PAT)",
  settingsTokenHint: "Encrypted in local Vault; leave blank while editing to keep existing token",
  settingsTokenPlaceholder: "Paste personal access token (PAT)",
  settingsTokenEditPlaceholder: "Leave blank to keep saved token",
  settingsScopesLabel: "Required token scopes",
  settingsCreateTokenLink: "Create token",
  settingsLabel: "Label (optional)",
  settingsVerifying: "Verifying…",
  settingsVerifyAndSave: "Verify & Save",
  settingsTokenRequired: "Please enter a personal access token (PAT)",
  scopesFor: (p) => {
    switch (p) {
      case "gitlab":
        return "Requires api scope (read_api suffices for read-only browsing; api is needed for comments/approvals)."
      case "gitea":
        return "Requires read:user and write:repository (or write:issue / write:pull_request)."
      case "gitee":
        return "Requires projects, pull_requests, and user_info scopes."
      default:
        return "Classic PAT: repo (private) or public_repo + read:user. Fine-grained PAT: Pull requests (R/W) and Contents (Read)."
    }
  },
  unsafeUrlBlocked: "Blocked unsafe URL: only http:// and https:// links are allowed",
}

export function copyForLocale(locale: string | undefined): PRCopy {
  const low = (locale || "").trim().toLowerCase()
  return low.startsWith("en") ? EN : ZH
}
