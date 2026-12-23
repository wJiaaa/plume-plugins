export interface PRCopy {
  isEn: boolean
  title: string
  refresh: string
  refreshing: string
  manageAccounts: string
  filterAll: string
  filterWaiting: string
  filterAuthored: string
  searchPlaceholder: string
  groupCurrentRepo: string
  groupWaiting: string
  groupAuthored: string
  groupReviewed: string
  emptySelectTitle: string
  emptySelectSub: string
  emptyAccountsTitle: string
  emptyAccountsSub: string
  openSettingsBtn: string
  tabOverview: string
  tabFiles: string
  tabChecks: string
  reviewWithAgent: string
  assistantTitle: string
  assistantPlaceholder: string
  assistantToggle: string
  markRead: string
  markUnread: string
  openInBrowser: string
  draftBadge: string
  untrustedNotice: string
  noDescription: string
  labelsTitle: string
  reviewersTitle: string
  commentsTitle: string
  noComments: string
  reviewSectionTitle: string
  reviewPlaceholder: string
  btnComment: string
  btnApprove: string
  btnRequestChanges: string
  reviewCommentRequired: string
  reviewReasonRequired: string
  reviewSubmitted: string
  checksTitle: string
  noChecks: string
  commitsTitle: string
  noCommits: string
  filesSummary: (n: number) => string
  diffUnified: string
  diffSplit: string
  diffWrap: string
  diffExpandAll: string
  diffCollapseAll: string
  diffCopyPath: string
  diffCopied: string
  diffBinary: string
  diffLoading: string
  diffEmpty: string
  diffTruncatedFiles: (shown: number, total: number) => string
  diffTruncatedLines: string
  retry: string
  settingsTitle: string
  settingsDesc: string
  addAccount: string
  openPRPage: string
  noAccountsConnected: string
  noAccountsConnectedSub: string
  accountEnabled: string
  accountDisabled: string
  edit: string
  del: string
  deleteTitle: string
  deleteDetail: (name: string) => string
  cancel: string
  confirmDelete: string
  dialogAddTitle: string
  dialogEditTitle: string
  fieldPlatform: string
  fieldBaseUrl: string
  fieldBaseUrlHint: string
  fieldLabel: string
  fieldLabelPlaceholder: string
  fieldToken: string
  fieldTokenPlaceholder: string
  fieldTokenEditPlaceholder: string
  openTokenPage: string
  verifyAndSave: string
  saving: string
  accountSaved: string
  accountDeleted: string
  loading: string
  mergeableClean: string
  mergeableConflict: string
  sentToAssistant: string
}

const ZH: PRCopy = {
  isEn: false,
  title: "拉取请求",
  refresh: "刷新",
  refreshing: "刷新中…",
  manageAccounts: "账号设置",
  filterAll: "全部",
  filterWaiting: "待审查",
  filterAuthored: "我创建",
  searchPlaceholder: "搜索标题、仓库、分支或 #编号…",
  groupCurrentRepo: "当前仓库",
  groupWaiting: "等你审查",
  groupAuthored: "由我创建",
  groupReviewed: "已审查",
  emptySelectTitle: "选择一条拉取请求",
  emptySelectSub: "从左侧选择 PR 查看说明、代码差异、流水线检查与评论，或一键交给审查助手分析。",
  emptyAccountsTitle: "尚未连接代码托管账号",
  emptyAccountsSub: "支持 GitHub、GitLab、Gitee 与 Gitea / Forgejo（含自建企业实例）。",
  openSettingsBtn: "连接托管账号",
  tabOverview: "概览与评论",
  tabFiles: "代码差异",
  tabChecks: "提交与检查",
  reviewWithAgent: "交给 Agent 审查",
  assistantTitle: "PR 审查助手",
  assistantPlaceholder: "针对当前 PR 提问或要求审查特定文件…",
  assistantToggle: "审查助手",
  markRead: "标为已读",
  markUnread: "标为未读",
  openInBrowser: "在浏览器打开",
  draftBadge: "草稿",
  untrustedNotice: "以下 PR 描述与评论来自外部仓库，属于不可信外部内容。",
  noDescription: "作者未填写说明。",
  labelsTitle: "标签",
  reviewersTitle: "审查者",
  commentsTitle: "评论与审查记录",
  noComments: "暂无评论。",
  reviewSectionTitle: "提交审查意见",
  reviewPlaceholder: "输入评论或修改建议（批准时可留空）…",
  btnComment: "发表评论",
  btnApprove: "批准",
  btnRequestChanges: "请求修改",
  reviewCommentRequired: "发表评论需要填写内容。",
  reviewReasonRequired: "请求修改必须填写具体原因。",
  reviewSubmitted: "审查意见已提交",
  checksTitle: "状态检查与流水线",
  noChecks: "暂无检查记录。",
  commitsTitle: "提交历史",
  noCommits: "暂无提交记录。",
  filesSummary: (n: number) => `${n} 个变更文件`,
  diffUnified: "单栏",
  diffSplit: "分栏",
  diffWrap: "自动换行",
  diffExpandAll: "全部展开",
  diffCollapseAll: "全部折叠",
  diffCopyPath: "复制文件路径",
  diffCopied: "已复制路径",
  diffBinary: "二进制文件，不支持文本差异预览。",
  diffLoading: "正在加载差异补丁…",
  diffEmpty: "无文本行级差异。",
  diffTruncatedFiles: (shown: number, total: number) => `变更文件过多，已按上限展示前 ${shown} / ${total} 个文件。`,
  diffTruncatedLines: "该文件差异超过单文件上限，已截断展示。",
  retry: "重试",
  settingsTitle: "代码托管账号",
  settingsDesc: "连接 GitHub、GitLab、Gitee 与 Gitea / Forgejo（支持自建企业地址），个人访问令牌由宿主密钥库分条加密保存。",
  addAccount: "添加账号",
  openPRPage: "打开拉取请求页",
  noAccountsConnected: "尚未添加代码托管账号",
  noAccountsConnectedSub: "点击右上角「添加账号」填写实例地址与个人访问令牌（PAT），验证通过后自动同步 PR 列表。",
  accountEnabled: "已启用",
  accountDisabled: "已停用",
  edit: "编辑",
  del: "删除",
  deleteTitle: "删除代码托管账号",
  deleteDetail: (name: string) => `确认删除账号「${name}」及其加密令牌吗？删除后将清除该账号的本地 PR 缓存。`,
  cancel: "取消",
  confirmDelete: "确认删除",
  dialogAddTitle: "添加代码托管账号",
  dialogEditTitle: "编辑代码托管账号",
  fieldPlatform: "托管平台",
  fieldBaseUrl: "实例地址",
  fieldBaseUrlHint: "留空使用官方地址，企业私有部署直接填写完整 http(s):// 域名即可。",
  fieldLabel: "显示名称（可选）",
  fieldLabelPlaceholder: "例如：公司 GitLab / 个人 GitHub",
  fieldToken: "个人访问令牌（PAT）",
  fieldTokenPlaceholder: "粘贴个人访问令牌…",
  fieldTokenEditPlaceholder: "留空保持原令牌不变（更换实例地址时必须重新填写）",
  openTokenPage: "前往创建令牌",
  verifyAndSave: "验证并保存",
  saving: "验证保存中…",
  accountSaved: "账号已验证并保存",
  accountDeleted: "账号已删除",
  loading: "加载中…",
  mergeableClean: "可合并",
  mergeableConflict: "存在冲突",
  sentToAssistant: "已发送至右侧 PR 审查助手",
}

const EN: PRCopy = {
  isEn: true,
  title: "Pull Requests",
  refresh: "Refresh",
  refreshing: "Refreshing…",
  manageAccounts: "Accounts",
  filterAll: "All",
  filterWaiting: "Review",
  filterAuthored: "Authored",
  searchPlaceholder: "Search title, repo, branch, or #number…",
  groupCurrentRepo: "Current Repo",
  groupWaiting: "Review Requested",
  groupAuthored: "Authored",
  groupReviewed: "Reviewed",
  emptySelectTitle: "Select a Pull Request",
  emptySelectSub: "Pick a PR from the sidebar to inspect its description, code diff, checks, and comments, or review it with the assistant.",
  emptyAccountsTitle: "No Code Hosting Accounts",
  emptyAccountsSub: "Connect GitHub, GitLab, Gitee, or Gitea / Forgejo (including self-hosted instances).",
  openSettingsBtn: "Connect Account",
  tabOverview: "Overview",
  tabFiles: "Files",
  tabChecks: "Checks & Commits",
  reviewWithAgent: "Review with Agent",
  assistantTitle: "PR Review Assistant",
  assistantPlaceholder: "Ask about this PR or request a review on specific files…",
  assistantToggle: "Assistant",
  markRead: "Mark Read",
  markUnread: "Mark Unread",
  openInBrowser: "Open in Browser",
  draftBadge: "Draft",
  untrustedNotice: "PR descriptions and comments come from external repositories and are untrusted content.",
  noDescription: "No description provided.",
  labelsTitle: "Labels",
  reviewersTitle: "Reviewers",
  commentsTitle: "Comments & Reviews",
  noComments: "No comments yet.",
  reviewSectionTitle: "Submit Review",
  reviewPlaceholder: "Write a comment or requested changes (optional for Approve)…",
  btnComment: "Comment",
  btnApprove: "Approve",
  btnRequestChanges: "Request Changes",
  reviewCommentRequired: "Comment body is required.",
  reviewReasonRequired: "A reason is required when requesting changes.",
  reviewSubmitted: "Review submitted",
  checksTitle: "Checks & Pipelines",
  noChecks: "No status checks found.",
  commitsTitle: "Commits",
  noCommits: "No commits loaded.",
  filesSummary: (n: number) => `${n} changed files`,
  diffUnified: "Unified",
  diffSplit: "Split",
  diffWrap: "Wrap Lines",
  diffExpandAll: "Expand All",
  diffCollapseAll: "Collapse All",
  diffCopyPath: "Copy file path",
  diffCopied: "Path copied",
  diffBinary: "Binary file — text diff preview unavailable.",
  diffLoading: "Loading patch…",
  diffEmpty: "No line-level diff available.",
  diffTruncatedFiles: (shown: number, total: number) => `Showing first ${shown} of ${total} changed files due to size limit.`,
  diffTruncatedLines: "File diff exceeded per-file line limit and was truncated.",
  retry: "Retry",
  settingsTitle: "Code Hosting Accounts",
  settingsDesc: "Connect GitHub, GitLab, Gitee, and Gitea / Forgejo (including self-hosted servers). Tokens are encrypted per account via host keyring.",
  addAccount: "Add Account",
  openPRPage: "Open Pull Requests",
  noAccountsConnected: "No Hosting Accounts Connected",
  noAccountsConnectedSub: "Click Add Account to configure an instance URL and personal access token (PAT).",
  accountEnabled: "Enabled",
  accountDisabled: "Disabled",
  edit: "Edit",
  del: "Delete",
  deleteTitle: "Delete Hosting Account",
  deleteDetail: (name: string) => `Delete account "${name}" and its encrypted token? Local cached PRs for this account will also be cleared.`,
  cancel: "Cancel",
  confirmDelete: "Delete",
  dialogAddTitle: "Add Hosting Account",
  dialogEditTitle: "Edit Hosting Account",
  fieldPlatform: "Platform",
  fieldBaseUrl: "Instance Base URL",
  fieldBaseUrlHint: "Leave blank for the official host, or enter a full self-hosted http(s):// URL.",
  fieldLabel: "Display Label (optional)",
  fieldLabelPlaceholder: "e.g. Work GitLab / Personal GitHub",
  fieldToken: "Personal Access Token (PAT)",
  fieldTokenPlaceholder: "Paste personal access token…",
  fieldTokenEditPlaceholder: "Leave empty to keep current token (required if changing host)",
  openTokenPage: "Create Token",
  verifyAndSave: "Verify & Save",
  saving: "Verifying…",
  accountSaved: "Account verified and saved",
  accountDeleted: "Account deleted",
  loading: "Loading…",
  mergeableClean: "Mergeable",
  mergeableConflict: "Conflicts",
  sentToAssistant: "Sent to PR Review Assistant",
}

export function copyForLocale(locale: string): PRCopy {
  return (locale || "").trim().toLowerCase().startsWith("en") ? EN : ZH
}
