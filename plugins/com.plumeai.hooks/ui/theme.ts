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

export function withAlpha(color: string, alpha: number): string {
  const a = Math.max(0, Math.min(1, alpha))
  const rgba = parseRGBA(color)
  if (rgba) {
    const outA = Math.max(0, Math.min(1, rgba[3] * a))
    return `rgba(${rgba[0]},${rgba[1]},${rgba[2]},${outA.toFixed(3)})`
  }
  return (color || "").trim() || "transparent"
}

export function radiusCard(th: ThemeTokens): number {
  return th.radiusCard && th.radiusCard > 0 ? th.radiusCard : 14
}

export function radiusBtn(th: ThemeTokens): number {
  return th.radiusBtn && th.radiusBtn > 0 ? th.radiusBtn : 10
}

export function radiusSM(th: ThemeTokens): number {
  return th.radiusSM && th.radiusSM > 0 ? th.radiusSM : 8
}

export function radiusXS(th: ThemeTokens): number {
  return th.radiusXS && th.radiusXS > 0 ? th.radiusXS : 6
}

export function codeBg(th: ThemeTokens): string {
  return th.codeBg || (th.dark ? "#1b1d24" : "#ecedf0")
}

export function codeFg(th: ThemeTokens): string {
  return th.codeFg || th.ink
}

export function formatDurationMs(ms: number): string {
  if (!ms || ms < 0) return "0ms"
  if (ms < 1000) return `${ms}ms`
  return `${(ms / 1000).toFixed(2)}s`
}

export function formatTimestamp(ts: number): string {
  if (!ts || ts <= 0) return ""
  const ms = ts < 1_000_000_000_000 ? ts * 1000 : ts
  const d = new Date(ms)
  const pad = (n: number) => (n < 10 ? `0${n}` : `${n}`)
  return `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
}

export function formatArgs(args?: string[]): string {
  if (!args || args.length === 0) return ""
  return args
    .map((a) => {
      if (a === "" || /[\s"'\\]/.test(a)) {
        return `"${a.replace(/\\/g, "\\\\").replace(/"/g, '\\"')}"`
      }
      return a
    })
    .join(" ")
}

export function parseArgs(input: string): { args: string[]; error?: string } {
  const s = (input || "").trim()
  if (!s) return { args: [] }
  const out: string[] = []
  let cur = ""
  let inToken = false
  let quote: "" | "'" | '"' = ""
  for (let i = 0; i < s.length; i++) {
    const ch = s[i]
    if (quote) {
      if (ch === "\\" && quote === '"' && i + 1 < s.length) {
        i++
        cur += s[i]
      } else if (ch === quote) {
        quote = ""
      } else {
        cur += ch
      }
      continue
    }
    if (ch === '"' || ch === "'") {
      quote = ch
      inToken = true
      continue
    }
    if (ch === "\\" && i + 1 < s.length) {
      i++
      cur += s[i]
      inToken = true
      continue
    }
    if (/\s/.test(ch)) {
      if (inToken) {
        out.push(cur)
        cur = ""
        inToken = false
      }
      continue
    }
    cur += ch
    inToken = true
  }
  if (quote) {
    return { args: [], error: "unclosed_quote" }
  }
  if (inToken) {
    out.push(cur)
  }
  return { args: out }
}

export function formatEnvText(env?: Record<string, string>): string {
  if (!env) return ""
  const keys = Object.keys(env).sort()
  return keys.map((k) => `${k}=${env[k]}`).join("\n")
}

export function parseEnvText(input: string): { env: Record<string, string>; error?: string } {
  const out: Record<string, string> = {}
  const lines = (input || "").split(/\r?\n/)
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i].trim()
    if (!line || line.startsWith("#")) continue
    const idx = line.indexOf("=")
    if (idx <= 0) {
      return { env: {}, error: line }
    }
    const key = line.slice(0, idx).trim()
    if (!key || /[\s=]/.test(key)) {
      return { env: {}, error: line }
    }
    out[key] = line.slice(idx + 1)
  }
  return { env: out }
}
