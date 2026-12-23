export type HookScope = "user" | "project"
export type HookMode = "shell" | "process"
export type TrustStatus = "pending" | "approved" | "rejected"
export type RunStatus = "ok" | "blocked" | "untrusted" | "failed" | "timeout" | "async"

export type HookEventName =
  | "SessionStart"
  | "UserPromptSubmit"
  | "PreToolUse"
  | "PermissionRequest"
  | "PostToolUse"
  | "PostToolUseFailure"
  | "Stop"
  | "StopFailure"
  | "SessionEnd"

export const ALL_EVENTS: HookEventName[] = [
  "SessionStart",
  "UserPromptSubmit",
  "PreToolUse",
  "PermissionRequest",
  "PostToolUse",
  "PostToolUseFailure",
  "Stop",
  "StopFailure",
  "SessionEnd",
]

export const ALL_RUN_STATUSES: RunStatus[] = [
  "ok",
  "blocked",
  "untrusted",
  "failed",
  "timeout",
  "async",
]

export function isToolEvent(ev: HookEventName): boolean {
  return (
    ev === "PreToolUse" ||
    ev === "PermissionRequest" ||
    ev === "PostToolUse" ||
    ev === "PostToolUseFailure"
  )
}

export function isReasonEvent(ev: HookEventName): boolean {
  return ev === "SessionStart" || ev === "StopFailure" || ev === "SessionEnd"
}

export interface HookDefinition {
  id?: string
  name?: string
  description?: string
  type?: string
  mode?: HookMode
  command: string
  args?: string[]
  env?: Record<string, string>
  timeoutSeconds?: number
  timeout?: number
  async?: boolean
  background?: boolean
  statusMessage?: string
  enabled?: boolean
}

export interface ResolvedHook {
  scope: HookScope
  event: HookEventName
  groupIndex: number
  hookIndex: number
  matcher?: string
  fingerprint: string
  trust: TrustStatus
  definition: HookDefinition
}

export interface WorkspaceInspection {
  workspaceDir: string
  configPath: string
  trusted?: ResolvedHook[]
  pending?: ResolvedHook[]
  rejected?: ResolvedHook[]
  loadError?: string
}

export interface ProjectChoice {
  id: string
  name: string
  rootPath: string
}

export interface HooksListResponse {
  scope: HookScope
  workspaceDir: string
  projects: ProjectChoice[]
  entries: ResolvedHook[]
  inspection?: WorkspaceInspection
  loadError?: string
}

export interface PendingHooksResponse {
  sessionId?: string
  workspaceDir: string
  configPath: string
  pending: ResolvedHook[]
  loadError?: string
}

export interface RunRecord {
  id: string
  timestamp: number
  sessionId: string
  turnId?: string
  callId?: string
  event: HookEventName
  scope: HookScope
  hookName?: string
  matcher?: string
  fingerprint?: string
  command: string
  status: RunStatus
  exitCode: number
  durationMs: number
  summary?: string
  error?: string
  async?: boolean
}

export interface HookRunsPage {
  sessionId?: string
  items: RunRecord[]
  total: number
  scopedTotal: number
  offset: number
  limit: number
  hasMore: boolean
  hasDanger: boolean
  hasWarning: boolean
}

export interface HooksCopy {
  scopeGlobal: string
  scopeProject: string
  projectsLabel: string
  noProjectsHint: string
  refresh: string
  addHook: string
  editHook: string
  addForEvent: (ev: string) => string

  pendingBannerTitle: (n: number) => string
  pendingBannerDetail: string
  loadErrorTitle: string

  emptyGlobalTitle: string
  emptyGlobalDetail: string
  emptyProjectTitle: string
  emptyProjectDetail: string

  matcherAll: string
  modeShell: string
  modeProcess: string
  timeoutSec: (s: number) => string
  asyncBadge: string
  disabledBadge: string
  trustApproved: string
  trustRejected: string
  trustPending: string

  approveAction: string
  rejectAction: string
  revokeAction: string
  editAction: string
  deleteAction: string
  enableAction: string
  disableAction: string

  deleteConfirmTitle: (name: string) => string
  deleteConfirmDetail: string
  cancel: string
  save: string
  close: string
  confirmDelete: string

  eventFieldLabel: string
  matcherFieldLabel: string
  matcherHintTool: string
  matcherHintReason: string
  matcherHintGeneral: string
  nameFieldLabel: string
  namePlaceholder: string
  modeFieldLabel: string
  commandFieldLabel: string
  commandPlaceholderSh: string
  commandPlaceholderBin: string
  argsFieldLabel: string
  argsPlaceholder: string
  argsHint: string
  envFieldLabel: string
  envPlaceholder: string
  envHint: string
  timeoutFieldLabel: string
  timeoutPlaceholder: string
  asyncFieldLabel: string
  asyncFieldDetail: string
  enabledFieldLabel: string
  enabledFieldDetail: string
  autoTrustNotice: string
  errCommandRequired: string
  errTimeoutRange: string
  errUnclosedQuote: string
  errEnvLine: (line: string) => string

  eventDesc: Record<HookEventName, string>

  // PendingHooksModal
  pendingModalTitle: string
  pendingCountBadge: (n: number) => string
  pendingWorktreeNote: string
  pendingWorktreePath: (p: string) => string
  pendingConfigPath: (p: string) => string
  pendingSelectedCount: (sel: number, total: number) => string
  selectAll: string
  clearSelection: string
  pendingMatcherPrefix: (m: string) => string
  pendingTimeoutLabel: (s: number) => string
  pendingFingerprintLabel: (fp: string) => string
  pendingApproveBtn: string
  pendingRejectBtn: string
  pendingApproveSelected: string
  pendingRejectSelected: string
  pendingManageAll: string
  pendingEmptyTitle: string

  // HookRunsModal
  runsModalTitle: string
  runsSearchPlaceholder: string
  runsClearSearch: string
  runsAllStatuses: string
  runsAllEvents: string
  runsEmptyTitle: string
  runsEmptySubtitle: string
  runsFooterNote: string
  runsLoadMore: string
  runsScopeLabel: (sc: HookScope) => string
  runsNameLabel: (n: string) => string
  runsMatcherLabel: (m: string) => string
  runsTimeLabel: (t: string) => string
  runsCommandLabel: string
  runsSummaryLabel: string
  runsErrorLabel: string
  runsCopyBtn: string
  runsCopied: string
  statusLabels: Record<RunStatus, string>
}

const ZH_COPY: HooksCopy = {
  scopeGlobal: "全局",
  scopeProject: "项目",
  projectsLabel: "项目工作区",
  noProjectsHint: "当前还没有已登记的项目工作区，请先在侧栏打开或添加项目后再配置项目级钩子。",
  refresh: "刷新",
  addHook: "新建钩子",
  editHook: "编辑钩子",
  addForEvent: (ev) => `为 ${ev} 添加钩子`,

  pendingBannerTitle: (n) => `该项目有 ${n} 条待审核钩子`,
  pendingBannerDetail: "来自 .plume/config.json 的项目级钩子在当前工作树尚未授信，未批准前会自动跳过，不会执行。",
  loadErrorTitle: "读取钩子配置失败",

  emptyGlobalTitle: "尚未配置全局钩子",
  emptyGlobalDetail: "全局钩子保存在插件私有数据目录，对所有会话与工作区生效；适合通知提醒、审计日志或通用守卫。",
  emptyProjectTitle: "当前项目尚未配置项目级钩子",
  emptyProjectDetail: "项目级钩子写入当前工作区的 .plume/config.json，并与仓库代码同行；每条指纹按工作树独立授信。",

  matcherAll: "匹配全部 (*)",
  modeShell: "Shell",
  modeProcess: "进程",
  timeoutSec: (s) => `${s}s`,
  asyncBadge: "后台异步",
  disabledBadge: "已停用",
  trustApproved: "已信任",
  trustRejected: "已拒绝",
  trustPending: "待审核",

  approveAction: "信任",
  rejectAction: "拒绝",
  revokeAction: "撤回",
  editAction: "编辑",
  deleteAction: "删除",
  enableAction: "启用",
  disableAction: "停用",

  deleteConfirmTitle: (name) => `删除钩子「${name}」？`,
  deleteConfirmDetail: "删除后将立即从配置文件中移除该条规则，且不会影响其他钩子的信任状态。",
  cancel: "取消",
  save: "保存",
  close: "关闭",
  confirmDelete: "删除",

  eventFieldLabel: "生命周期事件",
  matcherFieldLabel: "匹配词（Matcher，可留空匹配全部）",
  matcherHintTool: "如 Bash|Write|Edit 或正则 ^mcp__",
  matcherHintReason: "如 startup|resume 或 deleted|archived|moved|quit",
  matcherHintGeneral: "留空或 * 匹配全部触发",
  nameFieldLabel: "名称（可选）",
  namePlaceholder: "例如：敏感文件检查 / 完成提醒",
  modeFieldLabel: "执行模式",
  commandFieldLabel: "执行命令",
  commandPlaceholderSh: "如 python3 \"$PLUME_PROJECT_DIR/scripts/hook.py\"",
  commandPlaceholderBin: "如 /usr/bin/env 或 python3（不含参数）",
  argsFieldLabel: "参数（空格分隔，支持引号）",
  argsPlaceholder: "如 ${PLUME_PROJECT_DIR}/scripts/hook.py --strict",
  argsHint: "直接按独立 argv 启动子进程，不经过 Shell 解析，天然杜绝命令注入。",
  envFieldLabel: "附加环境变量（可选，每行 KEY=VALUE）",
  envPlaceholder: "如 HOOK_STRICT=1",
  envHint: "支持 ${PLUME_PROJECT_DIR} 与 ${PLUME_SESSION_ID} 占位符；运行记录展示时会自动脱敏。",
  timeoutFieldLabel: "超时时间（秒）",
  timeoutPlaceholder: "60",
  asyncFieldLabel: "后台异步运行",
  asyncFieldDetail: "开启后不阻塞当前对话与工具执行，结果仅记录在内存运行历史中。",
  enabledFieldLabel: "启用此钩子",
  enabledFieldDetail: "停用后保留配置与既有信任指纹，不再响应触发。",
  autoTrustNotice: "保存后将写入当前工作区的 .plume/config.json，并仅自动授信本次新建/编辑的这一条指纹，不会连带批准文件内其他未审钩子。",
  errCommandRequired: "请输入要执行的命令。",
  errTimeoutRange: "超时时间必须为正整数（单位：秒，默认 60）。",
  errUnclosedQuote: "参数中存在未闭合的引号。",
  errEnvLine: (line) => `环境变量格式无效（需 KEY=VALUE）：${line}`,

  eventDesc: {
    SessionStart: "会话首次发起对话或恢复续跑时触发，可注入初始上下文。",
    UserPromptSubmit: "用户提交消息前触发，可附加上下文或拦截提交。",
    PreToolUse: "调用工具前触发，可拒绝、要求人工确认、预批准普通工具或改写参数。",
    PermissionRequest: "即将弹出人工审批卡前触发，可自动拒绝或放行非受保护操作。",
    PostToolUse: "工具执行成功后触发，可向模型追加反馈上下文。",
    PostToolUseFailure: "工具执行失败后触发，可追加排查提示或记录告警。",
    Stop: "模型自然结束当前回复时触发，最多可请求续跑 3 次。",
    StopFailure: "回合因出错、中止、超步数、停滞或崩溃恢复中断时触发（通知类）。",
    SessionEnd: "会话删除、归档、切换工作目录或应用退出时触发（通知类）。",
  },

  pendingModalTitle: "审查当前工作树待审核项目钩子",
  pendingCountBadge: (n) => `待审核 ${n} 条`,
  pendingWorktreeNote: "信任记录按当前工作树独立保存（绝不跨 git worktree 自动共享）。",
  pendingWorktreePath: (p) => `工作树路径：${p}`,
  pendingConfigPath: (p) => `配置文件：${p}`,
  pendingSelectedCount: (sel, total) => `已勾选 ${sel} / ${total} 条`,
  selectAll: "全选",
  clearSelection: "取消全选",
  pendingMatcherPrefix: (m) => `匹配：${m}`,
  pendingTimeoutLabel: (s) => `超时：${s}s`,
  pendingFingerprintLabel: (fp) => `SHA-256 指纹：${fp}`,
  pendingApproveBtn: "批准信任",
  pendingRejectBtn: "拒绝",
  pendingApproveSelected: "批准所选",
  pendingRejectSelected: "拒绝所选",
  pendingManageAll: "在设置中管理",
  pendingEmptyTitle: "当前工作区已无待审核钩子",

  runsModalTitle: "钩子运行记录（最近 500 条）",
  runsSearchPlaceholder: "按命令、事件、匹配词或摘要筛选…",
  runsClearSearch: "清除搜索",
  runsAllStatuses: "全部状态",
  runsAllEvents: "全部事件",
  runsEmptyTitle: "暂无匹配的钩子运行记录",
  runsEmptySubtitle: "钩子执行后会自动脱敏并记录于此（单会话最多保留 500 条内存记录）。",
  runsFooterNote: "所有命令与输出摘要均已脱敏处理，纯内存环形缓冲上限 500 条。",
  runsLoadMore: "加载更多",
  runsScopeLabel: (sc) => `作用域：${sc === "project" ? "项目" : "全局"}`,
  runsNameLabel: (n) => `名称：${n}`,
  runsMatcherLabel: (m) => `匹配词：${m}`,
  runsTimeLabel: (t) => `时间：${t}`,
  runsCommandLabel: "脱敏命令：",
  runsSummaryLabel: "结果摘要：",
  runsErrorLabel: "错误明细：",
  runsCopyBtn: "复制命令",
  runsCopied: "已复制",
  statusLabels: {
    ok: "成功",
    blocked: "已拦截",
    untrusted: "未信任跳过",
    failed: "失败",
    timeout: "超时",
    async: "后台运行",
  },
}

const EN_COPY: HooksCopy = {
  scopeGlobal: "Global",
  scopeProject: "Project",
  projectsLabel: "Project Workspace",
  noProjectsHint: "No registered project workspaces yet. Open or add a project in the sidebar first.",
  refresh: "Refresh",
  addHook: "New Hook",
  editHook: "Edit Hook",
  addForEvent: (ev) => `Add hook for ${ev}`,

  pendingBannerTitle: (n) => (n === 1 ? "1 pending project hook" : `${n} pending project hooks`),
  pendingBannerDetail: "Project hooks from .plume/config.json are not yet trusted for this worktree and are skipped until approved.",
  loadErrorTitle: "Failed to load hook configuration",

  emptyGlobalTitle: "No global hooks configured",
  emptyGlobalDetail: "Global hooks are stored in this plugin's private data directory and apply across all sessions.",
  emptyProjectTitle: "No project hooks in this workspace",
  emptyProjectDetail: "Project hooks live in .plume/config.json and require per-worktree fingerprint approval before running.",

  matcherAll: "Match all (*)",
  modeShell: "Shell",
  modeProcess: "Process",
  timeoutSec: (s) => `${s}s`,
  asyncBadge: "Async",
  disabledBadge: "Disabled",
  trustApproved: "Trusted",
  trustRejected: "Rejected",
  trustPending: "Pending",

  approveAction: "Trust",
  rejectAction: "Reject",
  revokeAction: "Revoke",
  editAction: "Edit",
  deleteAction: "Delete",
  enableAction: "Enable",
  disableAction: "Disable",

  deleteConfirmTitle: (name) => `Delete hook "${name}"?`,
  deleteConfirmDetail: "This removes the hook from configuration without altering trust records of other hooks.",
  cancel: "Cancel",
  save: "Save",
  close: "Close",
  confirmDelete: "Delete",

  eventFieldLabel: "Lifecycle Event",
  matcherFieldLabel: "Matcher (leave blank to match all)",
  matcherHintTool: "e.g. Bash|Write|Edit or regex ^mcp__",
  matcherHintReason: "e.g. startup|resume or deleted|archived|moved|quit",
  matcherHintGeneral: "Blank or * matches every trigger",
  nameFieldLabel: "Name (optional)",
  namePlaceholder: "e.g. Secret file guard / Done alert",
  modeFieldLabel: "Execution Mode",
  commandFieldLabel: "Command",
  commandPlaceholderSh: 'e.g. python3 "$PLUME_PROJECT_DIR/scripts/hook.py"',
  commandPlaceholderBin: "e.g. /usr/bin/env or python3 (binary only)",
  argsFieldLabel: "Arguments (space-separated, quotes supported)",
  argsPlaceholder: "e.g. ${PLUME_PROJECT_DIR}/scripts/hook.py --strict",
  argsHint: "Launches directly with argv without shell parsing, preventing shell injection.",
  envFieldLabel: "Extra Environment Variables (optional, KEY=VALUE per line)",
  envPlaceholder: "e.g. HOOK_STRICT=1",
  envHint: "Supports ${PLUME_PROJECT_DIR} and ${PLUME_SESSION_ID}; secrets are redacted in run logs.",
  timeoutFieldLabel: "Timeout (seconds)",
  timeoutPlaceholder: "60",
  asyncFieldLabel: "Run asynchronously in background",
  asyncFieldDetail: "Does not block turns or tools; output is recorded in the in-memory run log.",
  enabledFieldLabel: "Enable this hook",
  enabledFieldDetail: "Disabling preserves the definition and existing trust fingerprint.",
  autoTrustNotice: "Saving writes to .plume/config.json and automatically trusts ONLY this single created/edited hook fingerprint for this workspace.",
  errCommandRequired: "Command is required.",
  errTimeoutRange: "Timeout must be a positive integer in seconds (default 60).",
  errUnclosedQuote: "Unclosed quote in arguments.",
  errEnvLine: (line) => `Invalid env entry (expected KEY=VALUE): ${line}`,

  eventDesc: {
    SessionStart: "Runs once when a session starts or resumes; may inject initial context.",
    UserPromptSubmit: "Runs before sending a user prompt; may append context or block.",
    PreToolUse: "Runs before a tool executes; may deny, ask, allow non-protected calls, or patch input.",
    PermissionRequest: "Runs right before showing a human approval card; may deny or allow non-protected calls.",
    PostToolUse: "Runs after a tool succeeds; may append feedback context.",
    PostToolUseFailure: "Runs after a tool fails; may append guidance or log alerts.",
    Stop: "Runs when the assistant naturally finishes a turn; may request up to 3 continuations.",
    StopFailure: "Notification when a turn stops due to error, abort, max turns, stall, or crash recovery.",
    SessionEnd: "Notification when a session is deleted, archived, moved to another workspace, or app quits.",
  },

  pendingModalTitle: "Review Pending Project Hooks",
  pendingCountBadge: (n) => `${n} pending`,
  pendingWorktreeNote: "Trust decisions are saved independently per worktree (never shared across git worktrees).",
  pendingWorktreePath: (p) => `Worktree: ${p}`,
  pendingConfigPath: (p) => `Config: ${p}`,
  pendingSelectedCount: (sel, total) => `${sel} / ${total} selected`,
  selectAll: "Select All",
  clearSelection: "Clear",
  pendingMatcherPrefix: (m) => `Match: ${m}`,
  pendingTimeoutLabel: (s) => `Timeout: ${s}s`,
  pendingFingerprintLabel: (fp) => `SHA-256: ${fp}`,
  pendingApproveBtn: "Approve",
  pendingRejectBtn: "Reject",
  pendingApproveSelected: "Approve selected",
  pendingRejectSelected: "Reject selected",
  pendingManageAll: "Manage in Settings",
  pendingEmptyTitle: "No pending hooks in this workspace",

  runsModalTitle: "Hook Run History (Last 500)",
  runsSearchPlaceholder: "Filter by command, event, matcher, or summary…",
  runsClearSearch: "Clear search",
  runsAllStatuses: "All statuses",
  runsAllEvents: "All events",
  runsEmptyTitle: "No matching hook runs",
  runsEmptySubtitle: "Hook runs are automatically redacted and stored in memory (up to 500 per session).",
  runsFooterNote: "Commands and summaries are redacted; in-memory ring buffer holds up to 500 entries.",
  runsLoadMore: "Load More",
  runsScopeLabel: (sc) => `Scope: ${sc === "project" ? "Project" : "Global"}`,
  runsNameLabel: (n) => `Name: ${n}`,
  runsMatcherLabel: (m) => `Matcher: ${m}`,
  runsTimeLabel: (t) => `Time: ${t}`,
  runsCommandLabel: "Command: ",
  runsSummaryLabel: "Summary: ",
  runsErrorLabel: "Error: ",
  runsCopyBtn: "Copy command",
  runsCopied: "Copied",
  statusLabels: {
    ok: "OK",
    blocked: "Blocked",
    untrusted: "Untrusted",
    failed: "Failed",
    timeout: "Timeout",
    async: "Async",
  },
}

export function copyForLocale(locale: string): HooksCopy {
  const norm = (locale || "").trim().toLowerCase()
  if (norm.startsWith("en")) {
    return EN_COPY
  }
  return ZH_COPY
}
