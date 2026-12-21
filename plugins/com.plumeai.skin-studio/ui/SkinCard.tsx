import { Box, Canvas, Column, Row, Text, Show, createSignal } from "mygo/ui"
import { PlumeIconButton } from "mygo/go"
import type { StudioCopy, StudioSkinCardData, StudioStaticSkinData } from "./i18n"

interface PreviewPalette {
  bgRoot: string
  bgMain: string
  bgSidebar: string
  bgElevated: string
  bgActive: string
  textPrimary: string
  textSecondary: string
  textTertiary: string
  accent: string
  accentDim: string
  border: string
  backdropFrom?: string
  backdropTo?: string
  active: boolean
}

function parseHexRGB(hex: string): [number, number, number] {
  const s = (hex || "").trim().replace(/^#/, "")
  if (s.length !== 6) return [32, 32, 36]
  const n = parseInt(s, 16)
  if (Number.isNaN(n)) return [32, 32, 36]
  return [(n >> 16) & 255, (n >> 8) & 255, n & 255]
}

function mixHex(a: string, b: string, t: number): string {
  const [ar, ag, ab] = parseHexRGB(a)
  const [br, bg, bb] = parseHexRGB(b)
  const r = Math.round(ar + (br - ar) * t)
  const g = Math.round(ag + (bg - ag) * t)
  const bl = Math.round(ab + (bb - ab) * t)
  const toHex = (v: number) => Math.max(0, Math.min(255, v)).toString(16).padStart(2, "0")
  return `#${toHex(r)}${toHex(g)}${toHex(bl)}`
}

function drawMiniWindow(p: any, r: { x: number; y: number; width: number; height: number }, pal: PreviewPalette) {
  const x = r.x
  const y = r.y
  const w = r.width
  const h = r.height
  if (w <= 8 || h <= 8) return

  p.clip(x, y, w, h, 8, () => {
    if (pal.backdropFrom && pal.backdropTo) {
      const bands = 10
      const bandH = h / bands + 1
      for (let i = 0; i < bands; i++) {
        const c = mixHex(pal.backdropFrom, pal.backdropTo, i / (bands - 1))
        p.fill(x, y + i * (h / bands), w, bandH, c, 0)
      }
    } else {
      p.fill(x, y, w, h, pal.bgRoot || pal.bgMain, 0)
    }

    const pad = 5
    const sideW = Math.max(26, Math.round(w * 0.28))
    const winX = x + pad
    const winY = y + pad
    const winW = w - pad * 2
    const winH = h - pad * 2
    p.fill(winX, winY, winW, winH, pal.bgMain, 5)
    p.fill(winX, winY, sideW, winH, pal.bgSidebar, 5)
    p.fill(winX + sideW - 4, winY, 4, winH, pal.bgSidebar, 0)
    p.line(winX + sideW, winY + 1, winX + sideW, winY + winH - 1, 1, pal.border)

    p.fillCircle(winX + 6, winY + 6, 1.5, pal.textTertiary)
    p.fillCircle(winX + 11, winY + 6, 1.5, pal.textTertiary)
    p.fillCircle(winX + 16, winY + 6, 1.5, pal.textTertiary)
    p.fill(winX + 5, winY + 14, sideW - 10, 6, pal.bgActive, 2.5)
    p.fill(winX + 5, winY + 24, sideW - 13, 4, pal.textTertiary, 2)
    p.fill(winX + 5, winY + 32, sideW - 16, 4, pal.textTertiary, 2)

    const mainX = winX + sideW + 6
    const mainW = Math.max(20, winW - sideW - 12)
    p.fill(mainX, winY + 6, Math.min(36, mainW * 0.45), 4, pal.textPrimary, 2)
    const cardY = winY + 15
    const cardH = Math.max(24, winH - 26)
    p.fill(mainX, cardY, mainW, cardH, pal.bgElevated, 4)
    p.border(mainX, cardY, mainW, cardH, pal.border, 1, 4)
    p.fill(mainX + 5, cardY + 6, Math.max(10, mainW - 14), 3.5, pal.textPrimary, 1.5)
    p.fill(mainX + 5, cardY + 12, Math.max(8, mainW - 24), 3, pal.textSecondary, 1.5)
    const pillW = Math.min(22, Math.max(12, mainW * 0.3))
    p.fill(mainX + 5, cardY + cardH - 10, pillW, 5, pal.accent, 2.5)
    p.fill(mainX + 8 + pillW, cardY + cardH - 10, Math.min(18, mainW * 0.24), 5, pal.accentDim, 2.5)

    p.border(winX, winY, winW, winH, pal.border, 1, 5)
  })

  if (pal.active) {
    p.border(x + 0.5, y + 0.5, w - 1, h - 1, pal.accent, 2, 8)
    p.fillCircle(x + w - 10, y + 10, 4.5, pal.accent)
    p.fillCircle(x + w - 10, y + 10, 1.8, "#FFFFFF")
  } else {
    p.border(x + 0.5, y + 0.5, w - 1, h - 1, pal.border, 1, 8)
  }
}

export function SkinCard(props: {
  skin: StudioSkinCardData
  copy: () => StudioCopy
  cursor: () => string
  busy: () => boolean
  onApply: (id: string) => void
  onCopy: (id: string) => void
  onAskDelete: (skin: StudioSkinCardData) => void
}) {
  const s = props.skin
  const [hovered, setHovered] = createSignal(false)
  const previewPal: PreviewPalette = {
    bgRoot: s.colors.bgRoot,
    bgMain: s.colors.bgMain,
    bgSidebar: s.colors.bgSidebar,
    bgElevated: s.colors.bgElevated,
    bgActive: s.colors.bgActive,
    textPrimary: s.colors.textPrimary,
    textSecondary: s.colors.textSecondary,
    textTertiary: s.colors.textTertiary,
    accent: s.colors.accent,
    accentDim: s.colors.accentDim,
    border: s.colors.border,
    backdropFrom: s.backdropFrom,
    backdropTo: s.backdropTo,
    active: s.active,
  }

  return (
    <Column
      onHover={(inHover: boolean) => setHovered(inHover)}
      style={{
        grow: 1,
        minWidth: 0,
        padding: 5,
        gap: 6,
        radius: 11,
        background: hovered() ? "surfaceHover" : "surface",
        borderWidth: 1,
        borderColor: s.active ? "accent" : hovered() ? "borderStrong" : "border",
        cursor: props.cursor(),
      }}
    >
      <Box
        style={{ width: "fill", height: 78, radius: 8, overflow: "clip", cursor: props.cursor() }}
        onClick={() => {
          if (!props.busy()) props.onApply(s.id)
        }}
      >
        <Canvas
          style={{ width: "fill", height: "fill", cursor: props.cursor() }}
          onDraw={(p, r) => drawMiniWindow(p, r, previewPal)}
        />
      </Box>

      <Row style={{ width: "fill", align: "center", gap: 2, padding: [0, 2] }}>
        <Box
          style={{ grow: 1, minWidth: 0, cursor: props.cursor() }}
          onClick={() => {
            if (!props.busy()) props.onApply(s.id)
          }}
        >
          <Text
            style={{
              fontSize: 12,
              fontWeight: s.active ? "semibold" : "medium",
              color: s.active ? "accent" : "text",
              singleLine: true,
              cursor: props.cursor(),
            }}
          >
            {s.name}
          </Text>
        </Box>

        <PlumeIconButton
          icon="copy"
          label={() => props.copy().copyJson}
          tooltip={() => props.copy().copyJson}
          tone="ghost"
          size={20}
          iconSize={11}
          disabled={() => props.busy()}
          onClick={() => props.onCopy(s.id)}
        />
        <Show when={!s.builtin}>
          <PlumeIconButton
            icon="trash"
            label={() => props.copy().deleteSkin}
            tooltip={() => props.copy().deleteSkin}
            tone="danger"
            size={20}
            iconSize={11}
            disabled={() => props.busy()}
            onClick={() => props.onAskDelete(s)}
          />
        </Show>
      </Row>
    </Column>
  )
}

export function StaticSkinCard(props: {
  skin: StudioStaticSkinData
  copy: () => StudioCopy
  cursor: () => string
  busy: () => boolean
  onSelect: (id: string) => void
}) {
  const s = props.skin
  const [hovered, setHovered] = createSignal(false)
  const previewPal: PreviewPalette = {
    bgRoot: s.bg,
    bgMain: s.bg,
    bgSidebar: s.sidebar,
    bgElevated: s.card,
    bgActive: s.card,
    textPrimary: s.ink,
    textSecondary: s.inkMuted,
    textTertiary: s.inkMuted,
    accent: s.accent,
    accentDim: s.card,
    border: s.border,
    backdropFrom: s.backdropFrom,
    backdropTo: s.backdropTo,
    active: s.active,
  }

  return (
    <Column
      onHover={(inHover: boolean) => setHovered(inHover)}
      style={{
        grow: 1,
        minWidth: 0,
        padding: 5,
        gap: 6,
        radius: 11,
        background: hovered() ? "surfaceHover" : "surface",
        borderWidth: 1,
        borderColor: s.active ? "accent" : hovered() ? "borderStrong" : "border",
        cursor: props.cursor(),
      }}
      onClick={() => {
        if (!props.busy()) props.onSelect(s.id)
      }}
    >
      <Box style={{ width: "fill", height: 78, radius: 8, overflow: "clip", cursor: props.cursor() }}>
        <Canvas
          style={{ width: "fill", height: "fill", cursor: props.cursor() }}
          onDraw={(p, r) => drawMiniWindow(p, r, previewPal)}
        />
      </Box>
      <Row style={{ width: "fill", align: "center", gap: 4, padding: [0, 2] }}>
        <Text
          style={{
            grow: 1,
            minWidth: 0,
            fontSize: 12,
            fontWeight: s.active ? "semibold" : "medium",
            color: s.active ? "accent" : "text",
            singleLine: true,
            cursor: props.cursor(),
          }}
        >
          {s.name}
        </Text>
        <Text style={{ fontSize: 10, color: "textMuted", singleLine: true, cursor: props.cursor() }}>
          {() => props.copy().externalBadge}
        </Text>
      </Row>
    </Column>
  )
}

export function SaveCurrentCard(props: {
  copy: () => StudioCopy
  cursor: () => string
  busy: () => boolean
  onOpenSave: () => void
}) {
  const [hovered, setHovered] = createSignal(false)
  return (
    <Column
      onHover={(inHover: boolean) => setHovered(inHover)}
      style={{
        grow: 1,
        minWidth: 0,
        minHeight: 110,
        padding: 10,
        gap: 4,
        radius: 11,
        align: "center",
        justify: "center",
        borderWidth: 1,
        borderStyle: "dashed",
        borderColor: hovered() ? "accent" : "border",
        background: hovered() ? "surfaceHover" : "transparent",
        cursor: props.cursor(),
      }}
      onClick={() => {
        if (!props.busy()) props.onOpenSave()
      }}
    >
      <Text style={{ fontSize: 18, color: "textMuted", cursor: props.cursor() }}>+</Text>
      <Text style={{ fontSize: 11.5, color: "textMuted", singleLine: true, cursor: props.cursor() }}>
        {() => props.copy().saveCurrent}
      </Text>
    </Column>
  )
}
