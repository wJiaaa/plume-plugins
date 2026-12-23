export type Platform = "github" | "gitlab" | "gitee" | "gitea"

export interface PRBadge {
  text: string
  tone?: string
  icon?: string
}

export interface PRActionSpec {
  id: string
  label: string
  icon?: string
  tone?: string
  style?: string
  requiresBody?: boolean
  disabled?: boolean
}

export interface PRItem {
  id: string
  title: string
  subtitle?: string
  repo?: string
  number?: number
  state?: string
  author?: string
  avatarUrl?: string
  branchHead?: string
  branchBase?: string
  draft?: boolean
  unread?: boolean
  updatedAtUnix?: number
  added?: number
  removed?: number
  changedFiles?: number
  badges?: PRBadge[]
  url?: string
  untrusted?: boolean
  meta?: Record<string, string>
}

export interface PRListResponse {
  items: PRItem[]
  total: number
  offset: number
  limit: number
  hasMore: boolean
  nextCursor?: string
  unread: number
  filters?: string[]
  emptyHint?: string
  selectedItemId?: string
  accountErrors?: Record<string, string>
  fetchedAtUnix?: number
}

export interface PRFile {
  path: string
  oldPath?: string
  status?: string
  added?: number
  removed?: number
  binary?: boolean
  tooLarge?: boolean
  patchRef?: string
  version?: string
  inlinePatch?: string
}

export interface PRCommentItem {
  id: string
  author?: string
  avatarUrl?: string
  body: string
  path?: string
  line?: number
  createdAtUnix?: number
  untrusted?: boolean
}

export interface PRCheckItem {
  name: string
  status: string
  conclusion?: string
  url?: string
}

export interface PRDetailResponse {
  item: PRItem
  body?: string
  untrusted?: boolean
  files: PRFile[]
  totalFiles: number
  truncatedFiles?: boolean
  comments?: PRCommentItem[]
  checks?: PRCheckItem[]
  actions?: PRActionSpec[]
}

export interface PRPatchResponse {
  itemId: string
  filePath: string
  patchRef?: string
  version?: string
  patch?: string
  oldText?: string
  newText?: string
  binary?: boolean
  truncated?: boolean
  byteSize?: number
}

export interface PRActionResponse {
  ok: boolean
  message?: string
  refreshList?: boolean
  refreshDetail?: boolean
  unread?: boolean
  promptText?: string
  openUrl?: string
  draftText?: string
}

export interface PRDetailMetaReviewer {
  login: string
  state: string
}

export interface PRDetailMetaCommit {
  sha: string
  message: string
  author: string
  createdAtUnix: number
}

export interface PRDetailMeta {
  accountLabel?: string
  labels?: string[]
  reviewers?: PRDetailMetaReviewer[]
  mergeable?: string
  createdAtUnix?: number
  headSha?: string
  commentCount?: number
  commits?: PRDetailMetaCommit[]
  commentReviewStates?: Record<string, string>
}

export interface AccountView {
  id: string
  platform: Platform
  baseUrl: string
  label: string
  username: string
  displayName?: string
  enabled: boolean
  hasToken: boolean
  createdAt?: string
  updatedAt?: string
}

export interface AccountsListResponse {
  accounts: AccountView[]
  accountErrors?: Record<string, string>
  fetchedAtUnix?: number
}

export interface PRViewCache {
  items?: PRItem[]
  selectedItemId?: string
  emptyHint?: string
  accountErrors?: Record<string, string>
  fetchedAtUnix?: number
}

export interface PlatformInfo {
  id: Platform
  name: string
  defaultBaseUrl: string
  tokenCreatePath: string
  scopesZh: string
  scopesEn: string
}

export const PLATFORMS: PlatformInfo[] = [
  {
    id: "github",
    name: "GitHub",
    defaultBaseUrl: "https://github.com",
    tokenCreatePath: "/settings/tokens/new?description=Plume+Pull+Requests&scopes=repo",
    scopesZh: "Classic Token 需勾选 repo（私有仓）或 public_repo（公开仓）；Fine-grained Token 需 Pull requests（读/写）与 Commit statuses（只读）。",
    scopesEn: "Classic token: repo (private) or public_repo (public). Fine-grained: Pull requests (read/write) & Commit statuses (read).",
  },
  {
    id: "gitlab",
    name: "GitLab",
    defaultBaseUrl: "https://gitlab.com",
    tokenCreatePath: "/-/user_settings/personal_access_tokens",
    scopesZh: "需要 api 权限（仅只读浏览可勾选 read_api，发表评论与批准需要 api）。",
    scopesEn: "Requires api scope (read_api for read-only browsing; api to post comments and approvals).",
  },
  {
    id: "gitee",
    name: "Gitee",
    defaultBaseUrl: "https://gitee.com",
    tokenCreatePath: "/profile/personal_access_tokens/new",
    scopesZh: "需要 projects、pull_requests 与 user_info 权限（仅扫描最近推送的 20 个仓库）。",
    scopesEn: "Requires projects, pull_requests, and user_info scopes (scans the 20 most recently pushed repos).",
  },
  {
    id: "gitea",
    name: "Gitea / Forgejo",
    defaultBaseUrl: "https://gitea.com",
    tokenCreatePath: "/user/settings/applications",
    scopesZh: "需要 read:user 与 write:repository（或 write:issue）权限以查看与审查 PR。",
    scopesEn: "Requires read:user and write:repository (or write:issue) scopes to browse and review PRs.",
  },
]

export function platformInfoFor(id: string): PlatformInfo {
  const low = (id || "").toLowerCase()
  return PLATFORMS.find((p) => p.id === low) || PLATFORMS[0]
}

export function tokenCreateUrlFor(platform: string, baseUrl: string): string {
  const meta = platformInfoFor(platform)
  const raw = (baseUrl || "").trim() || meta.defaultBaseUrl
  const norm = raw.includes("://") ? raw : `https://${raw}`
  return `${norm.replace(/\/+$/, "")}${meta.tokenCreatePath}`
}

export const PR_VIEW_CACHE_KEY = "pr-ws"
