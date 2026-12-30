import { Column, Row, For, createMemo } from "mygo/ui"
import type { StudioCopy, StudioSkinCardData, StudioStaticSkinData } from "./i18n"
import { Tile, TilePad, chunk } from "./Tile"

const COLS = 4
const PREVIEW_H = 80

interface Look {
  main: string
  side: string
  ink: string
  muted: string
  accent: string
  line: string
  from?: string
  to?: string
}

type Rect = { x: number; y: number; width: number; height: number }

function mixHex(a: string, b: string, t: number): string {
  const at = (hex: string, i: number) => parseInt((hex || "").replace(/^#/, "").slice(i, i + 2), 16) || 0
  const part = (i: number) =>
    Math.round(at(a, i) + (at(b, i) - at(a, i)) * t)
      .toString(16)
      .padStart(2, "0")
  return `#${part(0)}${part(2)}${part(4)}`
}

// 一套配色只画四样：侧栏、正文底、两行字和一点强调色，够看出感觉就行。
function drawLook(p: any, r: Rect, look: Look) {
  const { x, y, width: w, height: h } = r
  const side = Math.round(w * 0.3)
  if (look.from && look.to) {
    const bands = 12
    for (let i = 0; i < bands; i++) p.fill(x, y + (i * h) / bands, w, h / bands + 1, mixHex(look.from, look.to, i / (bands - 1)), 0)
  } else {
    p.fill(x, y, w, h, look.main, 0)
    p.fill(x, y, side, h, look.side, 0)
  }
  p.fill(x + 10, y + 14, side - 20, 3, look.muted, 1.5)
  p.fill(x + 10, y + 23, side - 26, 3, look.muted, 1.5)
  p.fill(x + side + 12, y + 14, (w - side) * 0.42, 4, look.ink, 2)
  p.fill(x + side + 12, y + 25, (w - side) * 0.62, 3, look.muted, 1.5)
  p.fill(x + side + 12, y + h - 20, 20, 7, look.accent, 3.5)
  p.border(x + 0.5, y + 0.5, w - 1, h - 1, look.line, 1, 10)
}

// 「默认」跟着系统走，左浅右深各画一半。
function drawDefault(p: any, r: Rect) {
  const half = r.width / 2
  p.fill(r.x, r.y, half, r.height, "#FFFFFF", 0)
  p.fill(r.x + half, r.y, half, r.height, "#1B1B1B", 0)
  p.fill(r.x + 12, r.y + 14, half - 30, 4, "#1A1A1A", 2)
  p.fill(r.x + 12, r.y + 25, half - 22, 3, "#B8BCC2", 1.5)
  p.fill(r.x + half + 12, r.y + 14, half - 30, 4, "#F5F5F5", 2)
  p.fill(r.x + half + 12, r.y + 25, half - 22, 3, "#6B6F76", 1.5)
  p.fill(r.x + 12, r.y + r.height - 20, 20, 7, "#339CFF", 3.5)
  p.fill(r.x + half + 12, r.y + r.height - 20, 20, 7, "#339CFF", 3.5)
  p.border(r.x + 0.5, r.y + 0.5, r.width - 1, r.height - 1, "#8A8F9840", 1, 10)
}

type Entry = { kind: "default" } | { kind: "studio"; skin: StudioSkinCardData } | { kind: "static"; skin: StudioStaticSkinData }

export function SkinSection(props: {
  copy: () => StudioCopy
  cursor: () => string
  busy: () => boolean
  hasActiveSkin: () => boolean
  skins: () => StudioSkinCardData[]
  staticSkins: () => StudioStaticSkinData[]
  onReset: () => void
  onApply: (id: string) => void
  onSelectStatic: (id: string) => void
  onCopy: (id: string) => void
  onAskDelete: (skin: StudioSkinCardData) => void
}) {
  const rows = createMemo<Entry[][]>(() =>
    chunk<Entry>(
      [
        { kind: "default" },
        ...props.skins().map((skin) => ({ kind: "studio" as const, skin })),
        ...props.staticSkins().map((skin) => ({ kind: "static" as const, skin })),
      ],
      COLS,
    ),
  )
  const shared = { height: PREVIEW_H, cursor: props.cursor, busy: props.busy }

  return (
    <Column style={{ width: "fill", gap: 16 }}>
      <For each={rows()}>
        {(row) => (
          <Row style={{ width: "fill", gap: 8, align: "stretch" }}>
            {row.map((entry) => {
              if (entry.kind === "default") {
                return (
                  <Tile
                    key="skin-default"
                    {...shared}
                    name={() => props.copy().skinDefault}
                    active={() => !props.hasActiveSkin()}
                    onChoose={() => {
                      if (props.hasActiveSkin()) props.onReset()
                    }}
                    draw={drawDefault}
                  />
                )
              }
              if (entry.kind === "static") {
                const s = entry.skin
                const look: Look = { main: s.bg, side: s.sidebar, ink: s.ink, muted: s.inkMuted, accent: s.accent, line: s.border, from: s.backdropFrom, to: s.backdropTo }
                return (
                  <Tile
                    key={`skin-ext-${s.id}`}
                    {...shared}
                    name={() => s.name}
                    active={() => s.active}
                    onChoose={() => props.onSelectStatic(s.id)}
                    draw={(p, r) => drawLook(p, r, look)}
                  />
                )
              }
              const s = entry.skin
              const c = s.colors
              const look: Look = { main: c.bgMain, side: c.bgSidebar, ink: c.textPrimary, muted: c.textTertiary, accent: c.accent, line: c.border, from: s.backdropFrom, to: s.backdropTo }
              return (
                <Tile
                  key={`skin-${s.id}`}
                  {...shared}
                  name={() => s.name}
                  active={() => s.active}
                  menu={() => {
                    const copyItem = { id: "copy", title: props.copy().copyJson, icon: "copy" }
                    return s.builtin ? [copyItem] : [copyItem, { id: "delete", title: props.copy().deleteSkin, icon: "trash", danger: true }]
                  }}
                  onMenu={(id) => (id === "delete" ? props.onAskDelete(s) : props.onCopy(s.id))}
                  onChoose={() => props.onApply(s.id)}
                  draw={(p, r) => drawLook(p, r, look)}
                />
              )
            })}
            {Array.from({ length: COLS - row.length }).map((_, i) => (
              <TilePad key={`skin-pad-${i}`} />
            ))}
          </Row>
        )}
      </For>
    </Column>
  )
}
