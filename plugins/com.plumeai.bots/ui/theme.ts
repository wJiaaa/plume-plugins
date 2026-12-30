import { useSignal } from "mygo/go"
import {
  BotRecord,
  GroupProject,
  GroupRecord,
  HostModelInfo,
  HostProjectInfo,
  PERM_ASK,
  PERM_AUTO,
  PERM_BYPASS,
  PERM_FOLLOW,
  SessionMeta,
} from "./types"
import { baseName } from "./i18n"

export interface HostThemeTokens {
  dark: boolean
  darkMix?: number
  bg: string
  shell: string
  sidebar: string
  card: string
  cardHover: string
  elevated: string
  settingsBg?: string
  settingsCard: string
  settingsCardBorder: string
  bubbleUserBg?: string
  input: string
  ink: string
  inkMuted: string
  inkFaint: string
  icon: string
  accent: string
  accentDim: string
  line: string
  lineSoft: string
  danger: string
  warning: string
  ok: string
  violet: string
  codeBg: string
  codeFg: string
  radiusCard: number
  radiusBubble?: number
  radiusBtn: number
  radiusSM: number
  radiusXS: number
}

export interface ThemeTokens {
  bg: string
  bgSoft: string
  bgRail: string
  card: string
  cardHover: string
  cardSelected: string
  input: string
  settingsBg: string
  settingsCard: string
  bubble: string
  line: string
  lineSoft: string
  // 弹窗底色比页面亮，深色下页面描边会看不见，弹窗里改用这两个。
  lineDialog: string
  ringEmpty: string
  ink: string
  inkSub: string
  inkMuted: string
  inkFaint: string
  accent: string
  accentText: string
  success: string
  warning: string
  danger: string
  info: string
  iconMuted: string
  rSM: number
  rBtn: number
  rCard: number
  rBubble: number
  rPill: number
  rSheet: number
  rChip: number
  dark: boolean
}

export const defaultTheme: ThemeTokens = {
  bg: "#ffffff",
  bgSoft: "#f7f7f8",
  bgRail: "#f3f4f6",
  card: "#ffffff",
  cardHover: "#f4f5f7",
  cardSelected: "#ebedf0",
  input: "#ffffff",
  settingsBg: "#f6f7f9",
  settingsCard: "#ffffff",
  bubble: "#f1f3f6",
  line: "#e5e7eb",
  lineSoft: "#eef0f3",
  lineDialog: "#e5e7eb",
  ringEmpty: "#9ca3af",
  ink: "#111827",
  inkSub: "#374151",
  inkMuted: "#6b7280",
  inkFaint: "#9ca3af",
  accent: "#2563eb",
  accentText: "accentText",
  success: "#16a34a",
  warning: "#d97706",
  danger: "#dc2626",
  info: "#2563eb",
  iconMuted: "#6b7280",
  rSM: 6,
  rBtn: 8,
  rCard: 12,
  rBubble: 16,
  rPill: 999,
  rSheet: 14,
  rChip: 999,
  dark: false,
}

export function useTheme(): () => ThemeTokens {
  const [sig] = useSignal<HostThemeTokens>("theme")
  return () => {
    const cur = sig()
    if (!cur || !cur.bg) return defaultTheme
    return {
      bg: cur.shell || cur.bg,
      bgSoft: cur.cardHover || defaultTheme.bgSoft,
      bgRail: cur.sidebar || cur.shell || defaultTheme.bgRail,
      card: cur.card || defaultTheme.card,
      cardHover: cur.cardHover || defaultTheme.cardHover,
      cardSelected: cur.elevated || cur.cardHover || defaultTheme.cardSelected,
      input: cur.input || cur.card || defaultTheme.input,
      settingsBg: cur.settingsBg || cur.shell || cur.bg || defaultTheme.settingsBg,
      settingsCard: cur.settingsCard || cur.card || defaultTheme.settingsCard,
      bubble: cur.bubbleUserBg || cur.cardHover || cur.elevated || defaultTheme.bubble,
      line: cur.line || defaultTheme.line,
      lineSoft: cur.lineSoft || cur.line || defaultTheme.lineSoft,
      lineDialog: cur.dark
        ? withAlpha(cur.ink || "#ffffff", 0.16)
        : cur.line || defaultTheme.lineDialog,
      ringEmpty: withAlpha(cur.inkFaint || defaultTheme.ringEmpty, 0.7),
      ink: cur.ink || defaultTheme.ink,
      inkSub: cur.ink || defaultTheme.inkSub,
      inkMuted: cur.inkMuted || defaultTheme.inkMuted,
      inkFaint: cur.inkFaint || defaultTheme.inkFaint,
      accent: cur.accent || defaultTheme.accent,
      accentText: "accentText",
      success: cur.ok || defaultTheme.success,
      warning: cur.warning || defaultTheme.warning,
      danger: cur.danger || defaultTheme.danger,
      info: cur.accent || defaultTheme.info,
      iconMuted: cur.icon || cur.inkMuted || defaultTheme.iconMuted,
      rSM: cur.radiusSM || defaultTheme.rSM,
      rBtn: cur.radiusBtn || defaultTheme.rBtn,
      rCard: cur.radiusCard || defaultTheme.rCard,
      rBubble: cur.radiusBubble || defaultTheme.rBubble,
      rPill: 999,
      rSheet: (cur.radiusCard || defaultTheme.rCard) + 2,
      rChip: 999,
      dark: Boolean(cur.dark),
    }
  }
}

export function useLocale(): () => string {
  const [sig] = useSignal<string>("locale")
  return () => String(sig() || "zh-Hans")
}

export function useFontSize(): () => number {
  const [sig] = useSignal<number>("fontSize")
  return () => {
    const v = Number(sig() || 0)
    return v > 0 ? v : 14
  }
}

export function usePermissionMode(): () => string {
  const [sig] = useSignal<string>("permissionMode")
  return () => String(sig() || "auto")
}

export function withAlpha(hex: string, alpha: number): string {
  const c = String(hex || "").trim()
  if (!c.startsWith("#")) return c
  const raw = c.slice(1)
  if (raw.length === 6) {
    const r = parseInt(raw.slice(0, 2), 16)
    const g = parseInt(raw.slice(2, 4), 16)
    const b = parseInt(raw.slice(4, 6), 16)
    return `rgba(${r},${g},${b},${alpha})`
  }
  return c
}

export const AVATAR_KEYS: string[] = [
  "fox",
  "cat",
  "shiba",
  "rabbit",
  "panda",
  "bear",
  "owl",
  "penguin",
  "koala",
  "otter",
  "deer",
  "duck",
  "squirrel",
  "whale",
  "hedgehog",
  "sheep",
]

export function avatarAssetRef(key: string): string {
  const k = AVATAR_KEYS.includes(key) ? key : "fox"
  return `asset://avatars/${k}.png`
}

export function nextAvatar(bots: BotRecord[]): string {
  const used = new Set(bots.map((b) => b.avatar))
  for (const k of AVATAR_KEYS) {
    if (!used.has(k)) return k
  }
  return AVATAR_KEYS[bots.length % AVATAR_KEYS.length]
}

export const PERM_VALUES: readonly string[] = [PERM_FOLLOW, PERM_AUTO, PERM_ASK]

export function permIndex(p: string): number {
  const idx = PERM_VALUES.indexOf(p)
  return idx >= 0 ? idx : 0
}

export function permValue(idx: number): string {
  return idx >= 0 && idx < PERM_VALUES.length ? PERM_VALUES[idx] : PERM_FOLLOW
}

export function permRank(p: string): number {
  if (p === PERM_ASK) return 0
  if (p === PERM_AUTO) return 1
  return 2
}

export function permAllowed(p: string, globalPerm: string): boolean {
  return !(globalPerm === PERM_ASK && p === PERM_AUTO)
}

export function effectivePerm(own: string, globalPerm: string): string {
  const g =
    globalPerm === PERM_ASK || globalPerm === PERM_AUTO || globalPerm === PERM_BYPASS
      ? globalPerm
      : PERM_AUTO
  if (own === PERM_FOLLOW || permRank(own) >= permRank(g)) {
    return g
  }
  return own
}

export type BotRowStatusKind = "idle" | "running" | "waiting" | "failed" | "unread"

export function statusOf(m: SessionMeta): "idle" | "running" | "waiting" | "failed" {
  if (m.awaitingApproval) return "waiting"
  if (m.running) return "running"
  if (m.failed) return "failed"
  return "idle"
}

export function botStatus(b: BotRecord, m: SessionMeta): "idle" | "running" | "waiting" | "failed" {
  const st = statusOf(m)
  if ((b.pendingSkills || 0) > 0 && (st === "idle" || st === "failed")) {
    return "waiting"
  }
  return st
}

// 群的状态看成员：有人等批准最要紧，其次是有人在回复。回复没成的提示在群里就地显示，左栏不重复。
export function groupStatus(
  g: GroupRecord,
  metaOf: (sessionId: string) => SessionMeta,
): "idle" | "running" | "waiting" {
  let running = false
  for (const m of g.members || []) {
    for (const sid of [m.sessionId || "", ...(m.sessions || []).map((s) => s.sessionId)]) {
      if (!sid) continue
      const st = statusOf(metaOf(sid))
      if (st === "waiting") return "waiting"
      if (st === "running") running = true
    }
  }
  return running ? "running" : "idle"
}

export function toListRowStatus(
  st: "idle" | "running" | "waiting" | "failed",
  unread: boolean,
): BotRowStatusKind {
  if (st !== "idle") return st
  return unread ? "unread" : "idle"
}

export function plainLine(text: string): string {
  let t = String(text || "").trim()
  const noHash = t.replace(/^#+/, "")
  if (noHash.length < t.length && noHash.startsWith(" ")) {
    t = noHash.trimStart()
  } else if (t.startsWith(">")) {
    t = t.slice(1).trimStart()
  } else if (t.length > 2 && "-*+".includes(t[0]) && t[1] === " ") {
    t = t.slice(2)
  } else {
    t = t.replace(/^\d+[.)]\s+/, "")
  }
  return t.replace(/\*\*|__|~~|`/g, "").trim()
}

interface SidebarKey {
  id: string
  pinned: boolean
  order: number
  at: number
}

function compareSidebar(a: SidebarKey, b: SidebarKey): number {
  if (a.pinned !== b.pinned) return a.pinned ? -1 : 1
  if ((a.order === 0) !== (b.order === 0)) return a.order === 0 ? -1 : 1
  if (a.order !== b.order) return a.order - b.order
  if (a.at !== b.at) return b.at - a.at
  return a.id < b.id ? -1 : a.id > b.id ? 1 : 0
}

export function sortedBotIDs(
  bots: BotRecord[],
  metaOf: (sessionId: string) => SessionMeta,
  query: string,
): string[] {
  const q = String(query || "").trim().toLowerCase()
  const items: SidebarKey[] = []
  for (const b of bots) {
    if (q && !b.name.toLowerCase().includes(q)) continue
    const m = metaOf(b.sessionId)
    items.push({
      id: b.id,
      pinned: Boolean(b.pinned),
      order: b.order || 0,
      at: Math.max(m.updatedAt || 0, b.createdAt || 0),
    })
  }
  items.sort(compareSidebar)
  return items.map((x) => x.id)
}

function filterGroupIDs(groups: GroupRecord[], query: string, archived: boolean): string[] {
  const q = String(query || "").trim().toLowerCase()
  const items: SidebarKey[] = []
  for (const g of groups) {
    if (Boolean(g.archived) !== archived) continue
    if (q && !g.name.toLowerCase().includes(q)) continue
    items.push({
      id: g.id,
      pinned: archived ? false : Boolean(g.pinned),
      order: archived ? 0 : g.order || 0,
      at: Math.max(g.lastAt || 0, g.createdAt || 0),
    })
  }
  items.sort(compareSidebar)
  return items.map((x) => x.id)
}

export function sortedGroupIDs(groups: GroupRecord[], query: string): string[] {
  return filterGroupIDs(groups, query, false)
}

export function archivedGroupIDs(groups: GroupRecord[], query: string): string[] {
  return filterGroupIDs(groups, query, true)
}

export function heir(g: GroupRecord, botId: string): string {
  if (g.owner !== botId) return ""
  for (const m of g.members || []) {
    if (m.botId !== botId) return m.botId
  }
  return ""
}

export function projectTitle(pj: GroupProject, known: HostProjectInfo[]): string {
  for (const k of known || []) {
    if ((pj.id && k.id === pj.id) || k.path === pj.dir) {
      return k.name
    }
  }
  if (pj.name) return pj.name
  return baseName(pj.dir)
}

export function charCount(text: string): number {
  return Array.from(String(text || "")).length
}

export function textModels(models: HostModelInfo[]): HostModelInfo[] {
  return (models || []).filter((m) => !m.engine)
}

export function findTextModel(models: HostModelInfo[], id: string): string {
  if (!id) return ""
  const found = textModels(models).find((m) => m.id === id || m.modelId === id)
  return found ? found.id : ""
}

export function uniqueBotName(bots: BotRecord[], base: string): string {
  const taken = new Set(bots.map((b) => b.name.toLowerCase()))
  if (!taken.has(base.toLowerCase())) return base
  for (let i = 2; i < 1000; i++) {
    const cand = `${base} ${i}`
    if (!taken.has(cand.toLowerCase())) return cand
  }
  return base
}
