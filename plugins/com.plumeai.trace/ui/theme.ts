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
  codeBg?: string
  codeFg?: string
  radiusCard: number
  radiusBtn: number
  radiusSM?: number
  radiusXS?: number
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
  codeBg: "#ecedf0",
  codeFg: "#111827",
  radiusCard: 14,
  radiusBtn: 10,
  radiusSM: 8,
  radiusXS: 6,
}

function parseRGBA(color: string): [number, number, number, number] | null {
  const s = (color || "").trim()
  if (s.startsWith("#")) {
    const hex = s.slice(1)
    if (hex.length === 6 || hex.length === 8) {
      const r = parseInt(hex.slice(0, 2), 16)
      const g = parseInt(hex.slice(2, 4), 16)
      const b = parseInt(hex.slice(4, 6), 16)
      const a = hex.length === 8 ? parseInt(hex.slice(6, 8), 16) / 255 : 1
      if (!Number.isNaN(r) && !Number.isNaN(g) && !Number.isNaN(b) && !Number.isNaN(a)) {
        return [r, g, b, Math.max(0, Math.min(1, a))]
      }
    }
  }
  const m = s.match(/^rgba?\(\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)(?:\s*,\s*([0-9.]+))?\s*\)$/i)
  if (m) {
    const a = m[4] !== undefined ? parseFloat(m[4]) : 1
    if (!Number.isNaN(a)) {
      return [Number(m[1]), Number(m[2]), Number(m[3]), Math.max(0, Math.min(1, a))]
    }
  }
  return null
}

// withAlpha 按比例叠乘现有不透明度（rgba[3] * alpha），严格对齐 Go mygo/style.Color.Alpha 行为，
// 防止把深色主题下 rgba(242,242,247,0.075) 误改写为高不透明度浅灰白。
export function withAlpha(color: string, alpha: number): string {
  const a = Math.max(0, Math.min(1, alpha))
  const rgba = parseRGBA(color)
  if (rgba) {
    const outA = Math.max(0, Math.min(1, rgba[3] * a))
    return `rgba(${rgba[0]},${rgba[1]},${rgba[2]},${outA.toFixed(3)})`
  }
  return (color || "").trim() || "transparent"
}

function toHex2(n: number): string {
  const v = Math.max(0, Math.min(255, Math.round(n)))
  return v < 16 ? `0${v.toString(16)}` : v.toString(16)
}

// mixWithBlack 将色值按比例向纯黑混色，用于旧版宿主未提供 codeBg 令牌时还原原生 p.Bg.Mix(black, ratio)。
function mixWithBlack(color: string, ratio: number): string {
  const rgba = parseRGBA(color)
  if (!rgba) return color
  const keep = 1 - Math.max(0, Math.min(1, ratio))
  return `#${toHex2(rgba[0] * keep)}${toHex2(rgba[1] * keep)}${toHex2(rgba[2] * keep)}`
}

export function statusColor(th: ThemeTokens, status?: string): string {
  switch (status) {
    case "running":
      return th.accent
    case "done":
      return th.ok
    case "error":
      return th.danger
    case "cancelled":
    case "interrupted":
      return th.warning
    default:
      return th.inkFaint
  }
}

export function codeSurfaceBg(th: ThemeTokens): string {
  if (th.codeBg && th.codeBg.trim() !== "") return th.codeBg
  return mixWithBlack(th.bg || th.shell, th.dark ? 0.18 : 0.04)
}

export function codeSurfaceFg(th: ThemeTokens): string {
  if (th.codeFg && th.codeFg.trim() !== "") return th.codeFg
  return th.ink
}

export function radiusSM(th: ThemeTokens): number {
  return th.radiusSM && th.radiusSM > 0 ? th.radiusSM : 8
}

export function radiusXS(th: ThemeTokens): number {
  return th.radiusXS && th.radiusXS > 0 ? th.radiusXS : 6
}
