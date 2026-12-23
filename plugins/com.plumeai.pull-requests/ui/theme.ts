export interface ThemeTokens {
  dark: boolean
  bg: string
  shell: string
  sidebar: string
  card: string
  cardHover: string
  elevated: string
  settingsCard: string
  input: string
  ink: string
  inkMuted: string
  inkFaint: string
  accent: string
  accentDim: string
  line: string
  lineSoft: string
  danger: string
  warning: string
  ok: string
  radiusCard: number
  radiusBtn: number
}

export const defaultTheme: ThemeTokens = {
  dark: false,
  bg: "#f6f7f9",
  shell: "#ffffff",
  sidebar: "#f6f7f9",
  card: "#f3f4f6",
  cardHover: "#eceef2",
  elevated: "#e5e7eb",
  settingsCard: "#ffffff",
  input: "#ffffff",
  ink: "#111827",
  inkMuted: "#6b7280",
  inkFaint: "#9ca3af",
  accent: "#2563eb",
  accentDim: "rgba(37,99,235,0.12)",
  line: "#e5e7eb",
  lineSoft: "#eceef2",
  danger: "#dc2626",
  warning: "#d97706",
  ok: "#16a34a",
  radiusCard: 10,
  radiusBtn: 7,
}

export function withAlpha(color: string, alpha: number): string {
  const s = (color || "").trim()
  const a = Math.max(0, Math.min(1, alpha))
  if (s.startsWith("#")) {
    const hex = s.slice(1)
    if (hex.length === 6 || hex.length === 8) {
      const r = parseInt(hex.slice(0, 2), 16)
      const g = parseInt(hex.slice(2, 4), 16)
      const b = parseInt(hex.slice(4, 6), 16)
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

export function inkTint(t: ThemeTokens, lightAlpha: number, darkAlpha: number): string {
  return withAlpha(t.ink, t.dark ? darkAlpha : lightAlpha)
}

export function clipRunes(text: string, max: number): string {
  const s = (text || "").trim()
  if (s.length <= max || max <= 3) return s
  return `${s.slice(0, max - 1)}…`
}

export function checkDotColor(state: string, t: ThemeTokens): string {
  switch ((state || "").toLowerCase()) {
    case "success":
    case "passed":
      return t.ok
    case "failure":
    case "failed":
    case "error":
      return t.danger
    case "pending":
    case "running":
      return t.warning
    default:
      return t.inkFaint
  }
}

export function fileStatusLook(status: string, t: ThemeTokens): { badge: string; color: string } {
  switch ((status || "").toLowerCase()) {
    case "added":
    case "add":
    case "a":
      return { badge: "A", color: t.ok }
    case "deleted":
    case "removed":
    case "delete":
    case "d":
      return { badge: "D", color: t.danger }
    case "renamed":
    case "rename":
    case "r":
      return { badge: "R", color: t.warning }
    default:
      return { badge: "M", color: t.accent }
  }
}

export function formatRelTime(unixSec: number, isEn: boolean): string {
  if (!unixSec || unixSec <= 0) return ""
  const diff = Math.max(0, Math.floor(Date.now() / 1000) - unixSec)
  if (diff < 60) return isEn ? "just now" : "刚刚"
  const mins = Math.floor(diff / 60)
  if (mins < 60) return isEn ? `${mins}m ago` : `${mins} 分钟前`
  const hrs = Math.floor(mins / 60)
  if (hrs < 24) return isEn ? `${hrs}h ago` : `${hrs} 小时前`
  const days = Math.floor(hrs / 24)
  if (days < 30) return isEn ? `${days}d ago` : `${days} 天前`
  const months = Math.floor(days / 30)
  return isEn ? `${months}mo ago` : `${months} 个月前`
}
