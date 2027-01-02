export type Platform = "github" | "gitlab" | "gitea" | "gitee"

export interface AccountView {
  id: string
  platform: Platform
  baseUrl: string
  label: string
  username: string
  displayName?: string
  avatarUrl?: string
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

export interface PRItem {
  id: string
  title: string
  subtitle?: string
  repo?: string
  number?: number
  state?: string
  draft?: boolean
  author?: string
  branchHead?: string
  branchBase?: string
  url?: string
  unread?: boolean
  added?: number
  removed?: number
  changedFiles?: number
  updatedAtUnix?: number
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
  assistantSessionId?: string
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
  body: string
  path?: string
  line?: number
  createdAtUnix?: number
}

export interface PRCheckItem {
  name: string
  status?: string
  conclusion?: string
  url?: string
}

export interface PRDetailResponse {
  item: PRItem
  body?: string
  untrusted?: boolean
  files?: PRFile[]
  totalFiles?: number
  truncatedFiles?: boolean
  comments?: PRCommentItem[]
  checks?: PRCheckItem[]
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

export interface PRActionResponse {
  ok: boolean
  message?: string
  openUrl?: string
  draftText?: string
  promptText?: string
  assistantSessionId?: string
  refreshList?: boolean
  refreshDetail?: boolean
  unread?: boolean
}

export interface PRViewCache {
  accountsKnown?: boolean
  accounts?: AccountView[]
  accountErrors?: Record<string, string>
  listLoaded?: boolean
  items?: PRItem[]
  selectedItemId?: string
  emptyHint?: string
  fetchedAtUnix?: number
  chatWidth?: number
  assistantSessionId?: string
}

export const PR_VIEW_CACHE_KEY = "pr-workspace-v2"

export interface PlatformInfo {
  id: Platform
  name: string
  defaultBaseUrl: string
  tokenCreatePath: string
}

export const PLATFORMS: PlatformInfo[] = [
  {
    id: "github",
    name: "GitHub",
    defaultBaseUrl: "https://github.com",
    tokenCreatePath: "/settings/tokens/new?scopes=repo,read:user&description=Plume",
  },
  {
    id: "gitlab",
    name: "GitLab",
    defaultBaseUrl: "https://gitlab.com",
    tokenCreatePath: "/-/user_settings/personal_access_tokens?name=Plume&scopes=api",
  },
  {
    id: "gitea",
    name: "Gitea / Forgejo",
    defaultBaseUrl: "https://gitea.com",
    tokenCreatePath: "/user/settings/applications",
  },
  {
    id: "gitee",
    name: "Gitee",
    defaultBaseUrl: "https://gitee.com",
    tokenCreatePath: "/profile/personal_access_tokens/new",
  },
]

export function platformInfoFor(p: string): PlatformInfo {
  const low = (p || "").trim().toLowerCase()
  return PLATFORMS.find((x) => x.id === low) || PLATFORMS[0]
}

export function accountDisplayTitle(a: AccountView): string {
  const lbl = (a.label || "").trim()
  if (lbl) return lbl
  const user = (a.username || "").trim()
  if (user) return `${platformInfoFor(a.platform).name} (@${user})`
  return platformInfoFor(a.platform).name
}

export function accountSubtitle(a: AccountView): string {
  const parts: string[] = []
  if ((a.username || "").trim()) parts.push(`@${a.username.trim()}`)
  if ((a.baseUrl || "").trim()) parts.push(a.baseUrl.trim())
  return parts.join(" · ")
}

export function tokenCreateUrlFor(platform: string, baseUrl: string): string {
  const info = platformInfoFor(platform)
  const clean = (baseUrl || info.defaultBaseUrl).trim().replace(/\/+$/, "")
  return `${clean}${info.tokenCreatePath}`
}

export type PRGroup = "waiting_review" | "authored" | "reviewed"

export function itemGroups(it: PRItem): PRGroup[] {
  const raw = (it.meta?.groups || "").trim()
  if (!raw) return ["waiting_review"]
  const out: PRGroup[] = []
  for (const seg of raw.split(",")) {
    const g = seg.trim()
    if (g === "waiting_review" || g === "authored" || g === "reviewed") {
      if (!out.includes(g)) out.push(g)
    }
  }
  return out.length > 0 ? out : ["waiting_review"]
}

export function matchesPRQuery(it: PRItem, q: string): boolean {
  if (!q) return true
  const numQ = q.startsWith("#") ? q.slice(1) : q
  const fields = [
    it.title,
    it.repo,
    it.branchHead,
    it.branchBase,
    it.author,
    it.state,
    it.meta?.platform,
    it.meta?.accountLabel,
    it.meta?.accountId,
  ]
  for (const f of fields) {
    if (f && f.toLowerCase().includes(q)) return true
  }
  if (it.draft && "draft".includes(q)) return true
  if (it.number && numQ) {
    const numStr = String(it.number)
    if (numStr === numQ || `#${numStr}`.includes(q)) return true
  }
  return false
}

export function diffUpdatedIDs(prev: PRItem[], next: PRItem[]): string[] {
  const prevMap = new Map<string, PRItem>()
  for (const p of prev) prevMap.set(p.id, p)
  const changed: string[] = []
  for (const n of next) {
    const old = prevMap.get(n.id)
    if (
      !old ||
      old.updatedAtUnix !== n.updatedAtUnix ||
      old.title !== n.title ||
      old.meta?.checks !== n.meta?.checks ||
      old.meta?.headSha !== n.meta?.headSha
    ) {
      changed.push(n.id)
    }
  }
  return changed
}
