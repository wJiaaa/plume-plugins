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

export function radiusSM(th: ThemeTokens): number {
  return th.radiusSM && th.radiusSM > 0 ? th.radiusSM : 8
}

export function radiusXS(th: ThemeTokens): number {
  return th.radiusXS && th.radiusXS > 0 ? th.radiusXS : 6
}

export function radiusCard(th: ThemeTokens): number {
  return th.radiusCard && th.radiusCard > 0 ? th.radiusCard : 14
}
