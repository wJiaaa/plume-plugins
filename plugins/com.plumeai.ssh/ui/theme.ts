import { TERMINAL_THEME_LABELS_ZH } from "./i18n"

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

// withAlpha 将 #rrggbb 或 rgb/rgba 字符串按目标透明度重算为 rgba(...)，用于与原生 cur.Ink.Alpha(...) 对齐。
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

export function formatEndpoint(address: string, port: number): string {
  const host = (address || "").trim()
  const p = port || 22
  if (p === 22) return host
  if (host.includes(":") && !host.startsWith("[")) {
    return `[${host}]:${p}`
  }
  return `${host}:${p}`
}

export function clipRunes(text: string, max: number): string {
  const s = (text || "").trim()
  if (s.length <= max || max <= 3) return s
  return `${s.slice(0, max - 1)}…`
}

export interface TerminalColorScheme {
  id: string
  labelZh: string
  labelEn: string
  theme: {
    background: string
    foreground: string
    cursor: string
    cursorText: string
    selection: string
    palette: string[]
  } | null
}

export const DEFAULT_TERMINAL_THEME_ID = "termius"

// 预置经典终端配色方案（默认 Termius 深蓝黑底 + 翠绿字 + 品红 IP 槽位，亦可切回跟随 Plume 主题）。
export const TERMINAL_THEME_PRESETS: TerminalColorScheme[] = [
  {
    id: "termius",
    labelZh: TERMINAL_THEME_LABELS_ZH.termius,
    labelEn: "Termius Green",
    theme: {
      background: "#141729",
      foreground: "#10c96f",
      cursor: "#1de982",
      cursorText: "#141729",
      selection: "#263554",
      palette: [
        "#1c2138", "#ff5c7c", "#10c96f", "#f5c542", "#5b9bff", "#e04c9a", "#2dd4bf", "#d5e1f0",
        "#566180", "#ff7a94", "#34e88e", "#ffd76b", "#7db3ff", "#f062ae", "#5eead4", "#f4f8ff",
      ],
    },
  },
  {
    id: "auto",
    labelZh: TERMINAL_THEME_LABELS_ZH.auto,
    labelEn: "Follow Plume",
    theme: null,
  },
  {
    id: "dracula",
    labelZh: "Dracula",
    labelEn: "Dracula",
    theme: {
      background: "#282a36",
      foreground: "#f8f8f2",
      cursor: "#50fa7b",
      cursorText: "#282a36",
      selection: "#44475a",
      palette: [
        "#21222c", "#ff5555", "#50fa7b", "#f1fa8c", "#bd93f9", "#ff79c6", "#8be9fd", "#f8f8f2",
        "#6272a4", "#ff6e6e", "#69ff94", "#ffffa5", "#d6acff", "#ff92df", "#a4ffff", "#ffffff",
      ],
    },
  },
  {
    id: "tokyo-night",
    labelZh: "Tokyo Night",
    labelEn: "Tokyo Night",
    theme: {
      background: "#1a1b26",
      foreground: "#c0caf5",
      cursor: "#7aa2f7",
      cursorText: "#15161e",
      selection: "#33467c",
      palette: [
        "#15161e", "#f7768e", "#9ece6a", "#e0af68", "#7aa2f7", "#bb9af7", "#7dcfff", "#a9b1d6",
        "#414868", "#f7768e", "#9ece6a", "#e0af68", "#7aa2f7", "#bb9af7", "#7dcfff", "#c0caf5",
      ],
    },
  },
  {
    id: "catppuccin",
    labelZh: "Catppuccin",
    labelEn: "Catppuccin",
    theme: {
      background: "#1e1e2e",
      foreground: "#cdd6f4",
      cursor: "#f5e0dc",
      cursorText: "#1e1e2e",
      selection: "#45475a",
      palette: [
        "#45475a", "#f38ba8", "#a6e3a1", "#f9e2af", "#89b4fa", "#f5c2e7", "#94e2d5", "#bac2de",
        "#585b70", "#f7aec2", "#c2ecbf", "#fcd682", "#aeccfc", "#f398da", "#b1eae1", "#a6adc8",
      ],
    },
  },
  {
    id: "one-dark",
    labelZh: "One Dark",
    labelEn: "One Dark",
    theme: {
      background: "#21252b",
      foreground: "#abb2bf",
      cursor: "#61afef",
      cursorText: "#21252b",
      selection: "#323844",
      palette: [
        "#21252b", "#e06c75", "#98c379", "#e5c07b", "#61afef", "#c678dd", "#56b6c2", "#abb2bf",
        "#767676", "#e06c75", "#98c379", "#e5c07b", "#61afef", "#c678dd", "#56b6c2", "#e6e6e6",
      ],
    },
  },
  {
    id: "nord",
    labelZh: "Nord",
    labelEn: "Nord",
    theme: {
      background: "#2e3440",
      foreground: "#d8dee9",
      cursor: "#88c0d0",
      cursorText: "#2e3440",
      selection: "#434c5e",
      palette: [
        "#3b4252", "#bf616a", "#a3be8c", "#ebcb8b", "#81a1c1", "#b48ead", "#88c0d0", "#e5e9f0",
        "#596377", "#d06f79", "#b1d196", "#f0d399", "#8cafd2", "#c895bf", "#93ccdc", "#eceff4",
      ],
    },
  },
  {
    id: "matrix",
    labelZh: "Matrix",
    labelEn: "Matrix",
    theme: {
      background: "#0d1512",
      foreground: "#2fe07d",
      cursor: "#4dff9e",
      cursorText: "#0d1512",
      selection: "#1b382a",
      palette: [
        "#0f1c16", "#ff5c7c", "#2fe07d", "#e5c542", "#4aa3ff", "#e85ba8", "#35d4b8", "#c8f5dc",
        "#3f614e", "#ff7a94", "#5ef29e", "#ffd966", "#78bdff", "#ff78c0", "#66ebd4", "#eafff3",
      ],
    },
  },
]

export function normalizeTerminalThemeId(raw?: string): string {
  const id = (raw || "").trim().toLowerCase()
  return TERMINAL_THEME_PRESETS.some((p) => p.id === id) ? id : DEFAULT_TERMINAL_THEME_ID
}

export function resolveTerminalThemeJSON(raw?: string): string {
  const id = normalizeTerminalThemeId(raw)
  const found = TERMINAL_THEME_PRESETS.find((p) => p.id === id)
  if (!found || !found.theme) return ""
  return JSON.stringify(found.theme)
}

export function terminalThemeSelectOptions(locale: string): string {
  const isEn = (locale || "").trim().toLowerCase().startsWith("en")
  return JSON.stringify(
    TERMINAL_THEME_PRESETS.map((p) => ({ id: p.id, label: isEn ? p.labelEn : p.labelZh })),
  )
}
