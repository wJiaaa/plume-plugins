import type { PRCopy } from "./i18n"
import type { PRCheckItem, PRItem } from "./types"

export interface ThemeTokens {
  dark: boolean
  darkMix?: number
  bg: string
  shell: string
  sidebar: string
  card: string
  cardHover: string
  elevated: string
  settingsCard: string
  settingsCardBorder?: string
  input: string
  ink: string
  inkMuted: string
  inkFaint: string
  icon?: string
  accent: string
  accentDim: string
  line: string
  lineSoft: string
  danger: string
  warning: string
  ok: string
  violet?: string
  codeBg: string
  codeFg: string
  radiusCard: number
  radiusBtn: number
  radiusSM: number
  radiusXS: number
}

export const defaultTheme: ThemeTokens = {
  dark: false,
  darkMix: 0,
  bg: "#f5f5f7",
  shell: "#ffffff",
  sidebar: "#f6f6f8",
  card: "#f2f3f5",
  cardHover: "#eaecef",
  elevated: "#e4e6eb",
  settingsCard: "#ffffff",
  settingsCardBorder: "#e4e6eb",
  input: "#ffffff",
  ink: "#1c1e21",
  inkMuted: "#5c6470",
  inkFaint: "#8c94a0",
  icon: "#5c6470",
  accent: "#2563eb",
  accentDim: "rgba(37,99,235,0.12)",
  line: "#d8dce2",
  lineSoft: "#e6e8ec",
  danger: "#dc2626",
  warning: "#d97706",
  ok: "#16a34a",
  violet: "#8b5cf6",
  codeBg: "#f6f8fa",
  codeFg: "#1c1e21",
  radiusCard: 10,
  radiusBtn: 8,
  radiusSM: 6,
  radiusXS: 4,
}

export function darkMixOf(th: ThemeTokens): number {
  if (typeof th.darkMix === "number" && Number.isFinite(th.darkMix)) {
    return Math.max(0, Math.min(1, th.darkMix))
  }
  return th.dark ? 1 : 0
}

export function lerp(light: number, dark: number, mix: number): number {
  return light + (dark - light) * mix
}

export function withAlpha(hexOrRgb: string, alpha: number): string {
  const a = Math.max(0, Math.min(1, alpha))
  const s = (hexOrRgb || "").trim()
  if (s.startsWith("#")) {
    let h = s.slice(1)
    if (h.length === 3) {
      h = h[0] + h[0] + h[1] + h[1] + h[2] + h[2]
    }
    if (h.length >= 6) {
      const r = parseInt(h.slice(0, 2), 16)
      const g = parseInt(h.slice(2, 4), 16)
      const b = parseInt(h.slice(4, 6), 16)
      if (!Number.isNaN(r) && !Number.isNaN(g) && !Number.isNaN(b)) {
        return `rgba(${r},${g},${b},${a.toFixed(3)})`
      }
    }
  }
  const m = s.match(/^rgba?\(\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)/i)
  if (m) {
    return `rgba(${m[1]},${m[2]},${m[3]},${a.toFixed(3)})`
  }
  return s || "transparent"
}

export function inkTint(th: ThemeTokens, lightAlpha: number, darkAlpha: number): string {
  return withAlpha(th.ink, lerp(lightAlpha, darkAlpha, darkMixOf(th)))
}

export function sideCapsuleBg(th: ThemeTokens): string {
  return inkTint(th, 0.045, 0.06)
}

export function sideCapsuleHoverBg(th: ThemeTokens): string {
  return inkTint(th, 0.08, 0.11)
}

export function prStatusLook(item: PRItem): { icon: string; tone: string } {
  switch ((item.state || "").trim().toUpperCase()) {
    case "MERGED":
      return { icon: "git-merge", tone: "violet" }
    case "CLOSED":
      return { icon: "git-pull-request-closed", tone: "danger" }
    default:
      if (item.draft) {
        return { icon: "git-pull-request-draft", tone: "faint" }
      }
      return { icon: "git-pull-request", tone: "success" }
  }
}

export type PRCheckState = "none" | "success" | "failure" | "pending"

export function checkStateFromString(raw?: string): PRCheckState {
  switch ((raw || "").trim().toLowerCase()) {
    case "failure":
    case "failed":
    case "error":
    case "timed_out":
    case "cancelled":
    case "action_required":
      return "failure"
    case "success":
    case "passed":
    case "neutral":
    case "skipped":
      return "success"
    case "pending":
    case "in_progress":
    case "queued":
    case "running":
    case "waiting":
      return "pending"
    default:
      return "none"
  }
}

export function checkStateFromItem(item: PRItem): PRCheckState {
  return checkStateFromString(item.meta?.checks)
}

export function checkStateFromCheck(ch: PRCheckItem): PRCheckState {
  const c = checkStateFromString(ch.conclusion)
  if (c !== "none") return c
  const s = checkStateFromString(ch.status)
  if (s !== "none") return s
  return "pending"
}

export function hasFailedChecks(checks?: PRCheckItem[]): boolean {
  if (!checks || checks.length === 0) return false
  return checks.some((ch) => checkStateFromCheck(ch) === "failure")
}

export function sidebarCheckIcon(st: PRCheckState): { icon: string; tone: string } | null {
  switch (st) {
    case "success":
      return { icon: "check-circle", tone: "success" }
    case "failure":
      return { icon: "x-circle", tone: "danger" }
    case "pending":
      return { icon: "circle-dashed", tone: "faint" }
    default:
      return null
  }
}

export function checkItemLook(
  st: PRCheckState,
  copy: PRCopy,
  th: ThemeTokens,
): { icon: string; tone: string; color: string; label: string } {
  switch (st) {
    case "success":
      return { icon: "check", tone: "success", color: th.ok, label: copy.checkPassed }
    case "failure":
      return { icon: "close", tone: "danger", color: th.danger, label: copy.checkFailed }
    default:
      return { icon: "circle-dashed", tone: "faint", color: th.inkFaint, label: copy.checkPending }
  }
}

export function checksSummary(
  agg: PRCheckState,
  checks: PRCheckItem[] | undefined,
  copy: PRCopy,
  th: ThemeTokens,
): { text: string; color: string } {
  if (!checks || checks.length === 0) {
    switch (agg) {
      case "failure":
        return { text: copy.envCheckFailure, color: th.danger }
      case "success":
        return { text: copy.envCheckSuccess, color: th.ok }
      case "pending":
        return { text: copy.envCheckPending, color: th.inkFaint }
      default:
        return { text: copy.noChecks, color: th.inkFaint }
    }
  }
  let failed = 0
  let pending = 0
  for (const ch of checks) {
    const s = checkStateFromCheck(ch)
    if (s === "failure") failed++
    else if (s === "pending") pending++
  }
  if (failed > 0) return { text: copy.checksFailedSummary(failed, checks.length), color: th.danger }
  if (pending > 0) return { text: copy.checksRunningSummary(pending, checks.length), color: th.inkFaint }
  return { text: copy.checksPassedSummary(checks.length), color: th.ok }
}

export function verdictLook(state: string, copy: PRCopy, th: ThemeTokens): { label: string; color: string } {
  switch ((state || "").trim().toUpperCase()) {
    case "APPROVED":
      return { label: copy.verdictApproved, color: th.ok }
    case "CHANGES_REQUESTED":
      return { label: copy.btnRequestChanges, color: th.danger }
    case "REQUESTED":
      return { label: copy.verdictRequested, color: th.inkFaint }
    case "DISMISSED":
      return { label: copy.verdictDismissed, color: th.inkFaint }
    default:
      return { label: copy.verdictCommented, color: th.inkFaint }
  }
}

export function mergeStatusLabel(item: PRItem, mergeableOverride: string | undefined, copy: PRCopy): string {
  switch ((item.state || "").trim().toUpperCase()) {
    case "MERGED":
      return copy.stateMerged
    case "CLOSED":
      return copy.stateClosed
  }
  if (item.draft) return copy.stateDraft
  const m = (mergeableOverride || item.meta?.mergeable || "").trim().toUpperCase()
  if (m === "CONFLICTING") return copy.stateConflicted
  return copy.stateReviewable
}

export function fileStatusLook(
  status: string,
  th: ThemeTokens,
): { badge: string; color: string; code: string } {
  const s = (status || "").trim().toLowerCase()
  if (s === "added" || s === "a") return { badge: "A", color: th.ok, code: "A" }
  if (s === "deleted" || s === "removed" || s === "d") return { badge: "D", color: th.danger, code: "D" }
  if (s === "renamed" || s === "r") return { badge: "R", color: th.accent, code: "R" }
  return { badge: "M", color: th.warning, code: "M" }
}

export function formatRelTime(unixSec: number, copy: PRCopy, nowMs = Date.now()): string {
  if (!unixSec || unixSec <= 0) return ""
  const minutes = Math.round((nowMs / 1000 - unixSec) / 60)
  if (minutes < 1) return copy.relJustNow
  if (minutes < 60) return copy.relMinutes(minutes)
  const hours = Math.round(minutes / 60)
  if (hours < 24) return copy.relHours(hours)
  const days = Math.round(hours / 24)
  if (days < 30) return copy.relDays(days)
  const months = Math.round(days / 30)
  if (months < 12) return copy.relMonths(months)
  const years = Math.round(months / 12)
  return copy.relYears(years)
}

export function firstBodyLine(body: string): string {
  for (const raw of (body || "").split("\n")) {
    const cleaned = raw.replace(/^[#>\-*\s\t]+/, "").trim()
    if (cleaned) return cleaned
  }
  return (body || "").trim()
}

export function shortSHA(sha: string): string {
  const s = (sha || "").trim()
  return s.length > 7 ? s.slice(0, 7) : s
}

export function commitHeadline(msg: string): string {
  const idx = (msg || "").indexOf("\n")
  return (idx >= 0 ? msg.slice(0, idx) : msg || "").trim()
}

export function isNoAccountsHint(hint: string): boolean {
  const low = (hint || "").trim().toLowerCase()
  if (!low) return false
  return (
    low.includes("no connected") ||
    low.includes("no enabled") ||
    low.includes("connect a git") ||
    low.includes("\u5c1a\u672a\u8fde\u63a5") ||
    low.includes("\u6ca1\u6709\u5df2\u542f\u7528")
  )
}

export function isSafeHTTPURL(raw: string): boolean {
  const u = (raw || "").trim()
  if (!u || u.startsWith("\\\\") || u.startsWith("//")) return false
  return /^https?:\/\/[^/\s@]+/i.test(u)
}
