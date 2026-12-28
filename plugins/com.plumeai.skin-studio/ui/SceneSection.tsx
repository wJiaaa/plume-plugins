import { Box, Canvas, Column, Row, Text, Spacer, Show, For, createMemo, createSignal } from "mygo/ui"
import { PlumeButton, PlumeIconButton } from "mygo/go"
import type { StudioCopy, StudioSceneData } from "./i18n"

const COLS = 4
// 不满一行时的占位，内边距和边框与卡片一致，这样各行的列宽才对得齐。
export const PAD_STYLE = { grow: 1, minWidth: 0, padding: 5, borderWidth: 1, borderColor: "transparent" }
const THUMB_W = 148
const THUMB_H = 78

interface ThumbLayer {
  light: string
  dark: string
  blocks: number[]
}

// 色块按 "x,y,宽,高" 用空格连成一串传过来，先摊平成数字，画的时候不再解析。
function parseThumb(scene: StudioSceneData): ThumbLayer[] {
  return (scene.thumb || []).map((ink) => ({
    light: ink.light,
    dark: ink.dark,
    blocks: ink.blocks.split(/[ ,]/).map(Number),
  }))
}

function drawThumb(p: any, r: { x: number; y: number; width: number; height: number }, layers: ThumbLayer[], dark: boolean) {
  const ox = Math.round(r.x + (r.width - THUMB_W) / 2)
  const oy = Math.round(r.y + r.height - THUMB_H)
  for (const layer of layers) {
    const color = dark ? layer.dark : layer.light
    const b = layer.blocks
    for (let i = 0; i + 3 < b.length; i += 4) {
      p.fill(ox + b[i], oy + b[i + 1], b[i + 2], b[i + 3], color, 0)
    }
  }
}

function SceneCard(props: {
  scene: StudioSceneData
  copy: () => StudioCopy
  cursor: () => string
  busy: () => boolean
  dark: () => boolean
  onChoose: (id: string) => void
  onCopy: (id: string) => void
  onAskDelete: (scene: StudioSceneData) => void
}) {
  const s = props.scene
  const layers = parseThumb(s)
  const [hovered, setHovered] = createSignal(false)
  const choose = () => {
    if (!props.busy()) props.onChoose(s.id)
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
        style={{ width: "fill", height: THUMB_H, radius: 8, overflow: "clip", background: "background", cursor: props.cursor() }}
        onClick={choose}
      >
        <Canvas
          style={{ width: "fill", height: "fill", cursor: props.cursor() }}
          onDraw={(p, r) => drawThumb(p, r, layers, props.dark())}
        />
      </Box>

      <Row style={{ width: "fill", height: 20, align: "center", gap: 2, padding: [0, 2] }}>
        <Box style={{ grow: 1, minWidth: 0, cursor: props.cursor() }} onClick={choose}>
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
        <Show when={s.id !== "auto"}>
          <PlumeIconButton
            icon="copy"
            label={() => props.copy().copyScene}
            tooltip={() => props.copy().copyScene}
            tone="ghost"
            size={20}
            iconSize={11}
            disabled={() => props.busy()}
            onClick={() => props.onCopy(s.id)}
          />
        </Show>
        <Show when={!s.builtin}>
          <PlumeIconButton
            icon="trash"
            label={() => props.copy().deleteScene}
            tooltip={() => props.copy().deleteScene}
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
  const rows = createMemo<StudioSceneData[][]>(() => {
    const all = props.scenes()
    const out: StudioSceneData[][] = []
    for (let i = 0; i < all.length; i += COLS) out.push(all.slice(i, i + COLS))
    return out
  })
  const anyActive = () => props.scenes().some((s) => s.active)

  return (
    <Column style={{ width: "fill", gap: 10 }}>
      <Row style={{ width: "fill", align: "center", gap: 8 }}>
        <Text style={{ fontSize: 13, fontWeight: "semibold" }}>{() => props.copy().sceneSection}</Text>
        <Spacer />
        <PlumeButton
          text={() => props.copy().sceneOff}
          tone="ghost"
          size="sm"
          disabled={() => props.busy() || !anyActive()}
          onClick={() => props.onChoose("off")}
        />
      </Row>
      <For each={rows()}>
        {(row) => (
          <Row style={{ width: "fill", gap: 10, align: "stretch" }}>
            {row.map((scene) => (
              <SceneCard
                key={`scene-${scene.id}`}
                scene={scene}
                copy={props.copy}
                cursor={props.cursor}
                busy={props.busy}
                dark={props.dark}
                onChoose={props.onChoose}
                onCopy={props.onCopy}
                onAskDelete={props.onAskDelete}
              />
            ))}
            {Array.from({ length: COLS - row.length }).map((_, i) => (
              <Box key={`scene-pad-${i}`} style={PAD_STYLE} />
            ))}
          </Row>
        )}
      </For>
    </Column>
  )
}
