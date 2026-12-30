export interface BotRecord {
  id: string
  name: string
  avatar: string
  description: string
  instructions?: string
  model: string
  permission: string
  allowPeerContact?: boolean
  sessionId: string
  pinned?: boolean
  muted?: boolean
  order?: number
  createdAt: number
  pendingSkills?: number
}

export interface BotPatch {
  id: string
  name?: string
  avatar?: string
  description?: string
  instructions?: string
  model?: string
  permission?: string
  allowPeerContact?: boolean
  memoryOff?: boolean
  pinned?: boolean
  muted?: boolean
}

export interface GroupProject {
  dir: string
  id?: string
  name?: string
}

export interface GroupMemberSession {
  dir: string
  sessionId: string
}

export interface GroupMember {
  botId: string
  sessionId?: string
  sessions?: GroupMemberSession[]
}

export interface GroupRecord {
  id: string
  name: string
  members: GroupMember[]
  owner: string
  projects?: GroupProject[]
  pinned?: boolean
  muted?: boolean
  archived?: boolean
  order?: number
  createdAt: number
  lastAt?: number
  lastAuthor?: string
  lastText?: string
}

export interface GroupPatch {
  id: string
  name?: string
  members?: string[]
  owner?: string
  projects?: GroupProject[]
  pinned?: boolean
  muted?: boolean
  archived?: boolean
}

export interface GroupMessage {
  seq: number
  at: number
  author: string
  text: string
  attachments?: string[]
  replyTo?: number
  by?: string
  project?: string
  status?: string
  reason?: string
  error?: string
  notice?: string
  noticeArg?: string
}

export interface ReplyJob {
  id: number
  botId: string
  sessionId?: string
  trigger: number
  round: number
  state: string
  merge?: boolean
  startedAt?: number
  replySeq?: number
}

export interface RouteInfo {
  owner: string
  state: string
  picked?: string[]
  reason?: string
}

export interface ReplyRound {
  seq: number
  route?: RouteInfo | null
  jobs?: ReplyJob[]
}

export interface PendingProject {
  seq: number
  dir: string
  name: string
}

export interface SkillItem {
  name: string
  description: string
  content: string
  enabled: boolean
}

export interface SkillDraft {
  name: string
  description: string
  content: string
  replaces?: boolean
}

export interface MemoryState {
  enabled: boolean
  entries: string[]
}

export interface SessionMeta {
  preview?: string
  updatedAt: number
  running?: boolean
  awaitingApproval?: boolean
  failed?: boolean
  modelId?: string
}

export interface SessionLive {
  activity?: string
  streamingText?: string
  awaitingApproval?: boolean
}

export interface HostModelInfo {
  id: string
  modelId: string
  name: string
  provider: string
  window?: string
  engine?: boolean
}

export interface HostProjectInfo {
  id: string
  name: string
  path: string
}

export interface PathPickResult {
  status: string
  paths?: string[]
  error?: string
}

export interface GroupDraft {
  name: string
  picked: string[]
  owner: string
}

// ComposerInsert 是一次“往输入框光标处插入文字并聚焦”的请求，seq 每次加一。
export interface ComposerInsert {
  text: string
  seq: number
}

export interface RequestFocus {
  sessionId: string
  seq: number
}

export const RPC = {
  list: "bots.list",
  get: "bots.get",
  create: "bots.create",
  update: "bots.update",
  reorder: "bots.reorder",
  delete: "bots.delete",
  groupsList: "bots.groups.list",
  groupsCreate: "bots.groups.create",
  groupsUpdate: "bots.groups.update",
  groupsDelete: "bots.groups.delete",
  groupMessages: "bots.group.messages",
  groupSend: "bots.group.send",
  groupProjectConfirm: "bots.group.project.confirm",
  groupStop: "bots.group.stop",
  groupRetry: "bots.group.retry",
  groupState: "bots.group.state",
  skillsList: "bots.skills.list",
  skillsSet: "bots.skills.set",
  skillsDraft: "bots.skills.draft",
  skillsSave: "bots.skills.save",
  skillsDelete: "bots.skills.delete",
  memoryGet: "bots.memory.get",
  memorySet: "bots.memory.set",
} as const

export const TOPICS = {
  changed: "bots.changed",
  groupActivity: "bots.group.activity",
  sessionLive: "bots.session.live",
} as const

export const LOCAL_KEY = {
  bots: "bots.records",
  groups: "bots.groups",
  loaded: "bots.loaded",
  groupsLoaded: "bots.groupsLoaded",
  loadErr: "bots.loadErr",
  selected: "bots.selected",
  tab: "bots.tab",
  seen: "bots.seen",
  metas: "bots.metas",
  lives: "bots.lives",
  newBot: "bots.newBot",
  newGroup: "bots.newGroup",
  deleteBot: "bots.deleteBot",
  deleteGroup: "bots.deleteGroup",
  groupDraft: "bots.groupDraft",
} as const

export const TAB_CHAT = 0
export const TAB_CONFIG = 1

export const PERM_FOLLOW = ""
export const PERM_AUTO = "auto"
export const PERM_ASK = "ask"
export const PERM_BYPASS = "bypass"

export const AUTHOR_USER = "user"
export const AUTHOR_SYSTEM = "system"

export const JOB_QUEUED = "queued"
export const JOB_RUNNING = "running"
export const JOB_DONE = "done"
export const JOB_STOPPED = "stopped"
export const JOB_FAILED = "failed"

export const ROUTE_JUDGING = "judging"
export const ROUTE_PICKED = "picked"
export const ROUTE_SELF = "self"
export const ROUTE_UNSURE = "unsure"
export const ROUTE_FAILED = "failed"
export const ROUTE_TIMED_OUT = "timed_out"
export const ROUTE_INTERRUPTED = "interrupted"
export const ROUTE_STOPPED = "stopped"

export const FAIL_ERROR = "error"
export const FAIL_MAX_TURNS = "max_turns"
export const FAIL_STALLED = "stalled"
export const FAIL_INTERRUPTED = "interrupted"
export const FAIL_NO_REPLY = "no_reply"
export const FAIL_NOT_STARTED = "not_started"
export const FAIL_UNAVAILABLE = "unavailable"

export const NOTICE_PROJECT_ADDED = "project_added"
export const NOTICE_PROJECT_SUGGEST = "project_suggest"

export const MIN_GROUP_MEMBERS = 2
export const MAX_INSTRUCTION_RUNES = 8000
export const MAX_MEMORY_RUNES = 500
export const MAX_SKILL_NAME_LEN = 64
export const MAX_SKILL_DESC_RUNES = 1024
export const MAX_SKILL_CONTENT_BYTES = 32 * 1024

export function isGroupID(id: string): boolean {
  return id.length === 13 && id[0] === "g"
}

export function visibleMsg(m: GroupMessage): boolean {
  return (
    m.author !== AUTHOR_SYSTEM ||
    m.notice === NOTICE_PROJECT_ADDED ||
    m.notice === NOTICE_PROJECT_SUGGEST
  )
}
