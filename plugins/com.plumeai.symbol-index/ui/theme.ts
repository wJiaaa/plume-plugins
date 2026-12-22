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

export function radiusSM(th: ThemeTokens): number {
  return th.radiusSM && th.radiusSM > 0 ? th.radiusSM : 8
}

export function radiusXS(th: ThemeTokens): number {
  return th.radiusXS && th.radiusXS > 0 ? th.radiusXS : 6
}

const LANG_COLORS_LIGHT: Record<string, string> = {
  go: "#0284c7",
  typescript: "#2563eb",
  javascript: "#d97706",
  python: "#3b82f6",
  rust: "#c2410c",
  java: "#b45309",
  kotlin: "#7c3aed",
  c: "#4f46e5",
  cpp: "#6366f1",
  csharp: "#9333ea",
  swift: "#ea580c",
  ruby: "#dc2626",
  php: "#4f5d95",
  scala: "#be123c",
  dart: "#0891b2",
  lua: "#1d4ed8",
  shell: "#059669",
  sql: "#0d9488",
  vue: "#16a34a",
  svelte: "#f97316",
}

const LANG_COLORS_DARK: Record<string, string> = {
  go: "#38bdf8",
  typescript: "#60a5fa",
  javascript: "#fbbf24",
  python: "#60a5fa",
  rust: "#fb923c",
  java: "#f59e0b",
  kotlin: "#a78bfa",
  c: "#818cf8",
  cpp: "#818cf8",
  csharp: "#c084fc",
  swift: "#fb923c",
  ruby: "#fb7185",
  php: "#93c5fd",
  scala: "#fda4af",
  dart: "#22d3ee",
  lua: "#60a5fa",
  shell: "#34d399",
  sql: "#2dd4bf",
  vue: "#4ade80",
  svelte: "#fb923c",
}

export function langColor(lang: string, th: ThemeTokens): string {
  const key = (lang || "").trim().toLowerCase()
  const table = th.dark ? LANG_COLORS_DARK : LANG_COLORS_LIGHT
  return table[key] || th.accent
}

const LANG_LABELS: Record<string, string> = {
  go: "Go",
  typescript: "TypeScript",
  javascript: "JavaScript",
  python: "Python",
  rust: "Rust",
  java: "Java",
  kotlin: "Kotlin",
  c: "C",
  cpp: "C++",
  csharp: "C#",
  swift: "Swift",
  ruby: "Ruby",
  php: "PHP",
  scala: "Scala",
  dart: "Dart",
  lua: "Lua",
  shell: "Shell",
  sql: "SQL",
  vue: "Vue",
  svelte: "Svelte",
}

export function langDisplayName(lang: string): string {
  const key = (lang || "").trim().toLowerCase()
  return LANG_LABELS[key] || lang
}

export function kindTone(kind: string): "info" | "success" | "warning" | "neutral" {
  switch ((kind || "").toLowerCase()) {
    case "func":
    case "method":
      return "info"
    case "class":
    case "struct":
    case "interface":
    case "trait":
      return "success"
    case "type":
    case "enum":
    case "const":
      return "warning"
    default:
      return "neutral"
  }
}
