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

export const LB_BACKDROP = "rgba(12,12,14,0.92)"
export const LB_GLASS_BG = "rgba(20,20,22,0.72)"
export const LB_GLASS_BORDER = "rgba(255,255,255,0.14)"
export const LB_GLASS_HOVER = "rgba(255,255,255,0.16)"
export const LB_WHITE = "#ffffff"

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
