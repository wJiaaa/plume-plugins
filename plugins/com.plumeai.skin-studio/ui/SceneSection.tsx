import { Column, Row, For, createMemo } from "mygo/ui"
import type { StudioCopy, StudioSceneData } from "./i18n"
import { Tile, TilePad, chunk } from "./Tile"

const COLS = 3
// 与插件后端的 ThumbW、ThumbH 一致，一格画一个点，不缩放才不会糊。
const THUMB_W = 184
const THUMB_H = 96

interface ThumbLayer {
  light: string
  dark: string
  blocks: number[]
}

// 色块按 "x,y,宽,高" 用空格连成一串传过来，先摊平成数字，画的时候不再解析。
function parseThumb(scene?: StudioSceneData): ThumbLayer[] {
  return (scene?.thumb || []).map((ink) => ({ light: ink.light, dark: ink.dark, blocks: ink.blocks.split(/[ ,]/).map(Number) }))
}

function drawThumb(p: any, r: { x: number; y: number; width: number; height: number }, layers: ThumbLayer[], dark: boolean) {
  const ox = Math.round(r.x + (r.width - THUMB_W) / 2)
  const oy = Math.round(r.y + r.height - THUMB_H)
  for (const layer of layers) {
    const color = dark ? layer.dark : layer.light
    const b = layer.blocks
    for (let i = 0; i + 3 < b.length; i += 4) p.fill(ox + b[i], oy + b[i + 1], b[i + 2], b[i + 3], color, 0)
  }
}

// 「跟随节日」把几套节日布景各切一段拼起来，一眼看出它会跟着日子换。
const FESTIVALS = ["winter", "newyear", "spring"]

function drawFestivals(p: any, r: { x: number; y: number; width: number; height: number }, all: ThumbLayer[][], dark: boolean) {
  const w = r.width / all.length
  all.forEach((layers, i) => {
    p.clip(r.x + i * w, r.y, i < all.length - 1 ? w - 2 : w, r.height, 0, () => {
      // 每段都露出那一套最有代表性的左半边。
      drawThumb(p, { x: r.x + i * w - (r.width - THUMB_W) / 2, y: r.y, width: r.width, height: r.height }, layers, dark)
    })
  })
}

type Entry = { kind: "off" } | { kind: "scene"; scene: StudioSceneData }

export function SceneSection(props: {
  copy: () => StudioCopy
  cursor: () => string
  scenes: () => StudioSceneData[]
  busy: () => boolean
  dark: () => boolean
  onChoose: (id: string) => void
  onCopy: (id: string) => void
  onAskDelete: (scene: StudioSceneData) => void
}) {
  const rows = createMemo<Entry[][]>(() =>
    chunk<Entry>([...props.scenes().map((scene) => ({ kind: "scene" as const, scene })), { kind: "off" }], COLS),
  )
  const anyActive = () => props.scenes().some((s) => s.active)
  const shared = { height: THUMB_H, cursor: props.cursor, busy: props.busy }

  return (
    <Column style={{ width: "fill", gap: 16 }}>
      <For each={rows()}>
        {(row) => (
          <Row style={{ width: "fill", gap: 8, align: "stretch" }}>
            {row.map((entry) => {
              if (entry.kind === "off") {
                return (
                  <Tile
                    key="scene-off"
                    {...shared}
                    name={() => props.copy().sceneOff}
                    active={() => !anyActive()}
                    onChoose={() => props.onChoose("off")}
                    draw={(p, r) => p.fill(r.x + r.width / 2 - 8, r.y + r.height / 2 - 1, 16, 2, "#9AA0A8", 1)}
                  />
                )
              }
              const s = entry.scene
              const layers = parseThumb(s)
              const festivals = s.id === "auto" ? FESTIVALS.map((id) => parseThumb(props.scenes().find((it) => it.id === id))) : []
              return (
                <Tile
                  key={`scene-${s.id}`}
                  {...shared}
                  name={() => s.name}
                  active={() => s.active}
                  menu={() => {
                    if (s.id === "auto") return []
                    const copyItem = { id: "copy", title: props.copy().copyScene, icon: "copy" }
                    return s.builtin ? [copyItem] : [copyItem, { id: "delete", title: props.copy().deleteScene, icon: "trash", danger: true }]
                  }}
                  onMenu={(id) => (id === "delete" ? props.onAskDelete(s) : props.onCopy(s.id))}
                  onChoose={() => props.onChoose(s.id)}
                  draw={(p, r) => (festivals.length > 0 ? drawFestivals(p, r, festivals, props.dark()) : drawThumb(p, r, layers, props.dark()))}
                />
              )
            })}
            {Array.from({ length: COLS - row.length }).map((_, i) => (
              <TilePad key={`scene-pad-${i}`} />
            ))}
          </Row>
        )}
      </For>
    </Column>
  )
}
