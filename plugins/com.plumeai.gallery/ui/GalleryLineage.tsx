import {
  Box,
  Canvas,
  Column,
  For,
  Row,
  Show,
  Text,
  createEffect,
  createMemo,
  createPath,
  createSignal,
} from "mygo/ui"
import { PlumeImageRef } from "mygo/go"
import type { GalleryCopy } from "./i18n"
import {
  LINEAGE_CLEAR,
  LINEAGE_FIRST,
  LINEAGE_INSET,
  LINEAGE_LANE,
  LINEAGE_RADIUS,
  LINEAGE_ROW_H,
  LINEAGE_THUMB,
  LINEAGE_THUMB_PX,
  LINEAGE_TOP,
  itemDisplayWords,
} from "./layout"
import { withAlpha, type ThemeTokens } from "./theme"
import type { GalleryItem, LineageLinkLayout, LineageNodeLayout } from "./types"

function nodeStepTitle(copy: GalleryCopy, item: GalleryItem, layout?: LineageNodeLayout): string {
  const kind = (item.kind || "generated").toLowerCase()
  if (layout?.isAnnotation || kind === "annotated") return copy.markedStep
  if (layout?.isReference || kind === "reference") return copy.givenStep
  const words = itemDisplayWords(item)
  if (words) return words
  if (kind === "screenshot") return copy.screenshotStep
  return copy.noWords
}

function nodeStepMeta(copy: GalleryCopy, item: GalleryItem, layout?: LineageNodeLayout): string {
  const parts: string[] = []
  const kind = (item.kind || "generated").toLowerCase()
  if (kind === "generated" || kind === "") {
    const hasParents = (layout?.parents && layout.parents.length > 0) || (item.parentIds && item.parentIds.length > 0)
    parts.push(hasParents ? copy.stepEdited : copy.stepDrawn)
  } else if (layout?.isAnnotation || kind === "annotated") {
    parts.push(copy.stepAnnotated)
  } else if (kind === "screenshot") {
    parts.push(copy.stepScreenshot)
  }
  const clock = copy.formatClock(item.createdAtUnix || 0)
  if (clock) parts.push(clock)
  if ((kind === "generated" || kind === "") && item.batchCount && item.batchCount > 1) {
    const idx = Math.max(0, item.batchIndex || 0)
    parts.push(`${idx + 1}/${item.batchCount}`)
  }
  return parts.join(" · ")
}

function drawLineageLinks(
  p: any,
  r: { x: number; y: number; width: number; height: number },
  column: number,
  th: ThemeTokens,
  links: LineageLinkLayout[],
) {
  if (!links || links.length === 0) return
  const quiet = createPath().cap("round").join("round")
  const onPath = createPath().cap("round").join("round")
  let hasQuiet = false
  let hasOnPath = false

  const centre = r.x + column + LINEAGE_THUMB / 2
  const edge = r.x + column - LINEAGE_CLEAR

  for (const link of links) {
    const dst = link.onPath ? onPath : quiet
    if (link.onPath) hasOnPath = true
    else hasQuiet = true

    if (link.lane < 0) {
      const y0 = r.y + link.from * LINEAGE_ROW_H + LINEAGE_TOP + LINEAGE_THUMB + LINEAGE_CLEAR
      const y1 = r.y + link.to * LINEAGE_ROW_H + LINEAGE_TOP - LINEAGE_CLEAR
      dst.moveTo(centre, y0).lineTo(centre, y1)
      continue
    }

    const x = r.x + column - LINEAGE_FIRST - link.lane * LINEAGE_LANE
    const top = r.y + link.from * LINEAGE_ROW_H + LINEAGE_ROW_H / 2
    const bot = r.y + link.to * LINEAGE_ROW_H + LINEAGE_ROW_H / 2
    dst
      .moveTo(edge, top)
      .lineTo(x + LINEAGE_RADIUS, top)
      .quadTo(x, top, x, top + LINEAGE_RADIUS)
      .lineTo(x, bot - LINEAGE_RADIUS)
      .quadTo(x, bot, x + LINEAGE_RADIUS, bot)
      .lineTo(edge, bot)
  }

  if (hasQuiet) {
    p.strokePath(quiet, 1.5, withAlpha(th.ink, 0.24))
  }
  if (hasOnPath) {
    p.strokePath(onPath, 1.5, withAlpha(th.accent, 0.8))
  }
}

export function GalleryLineage(props: {
  currentId: () => string
  family: () => GalleryItem[]
  nodes: () => LineageNodeLayout[]
  links: () => LineageLinkLayout[]
  lanes: () => number
  copy: () => GalleryCopy
  theme: () => ThemeTokens
  onSelect: (item: GalleryItem) => void
}) {
  const nodeMap = createMemo(() => {
    const map = new Map<string, LineageNodeLayout>()
    for (const n of props.nodes()) {
      map.set(n.id, n)
    }
    return map
  })

  const columnOffset = createMemo(() => {
    const lanes = props.lanes()
    if (lanes > 0) {
      return LINEAGE_FIRST + 3 + (lanes - 1) * LINEAGE_LANE
    }
    return LINEAGE_INSET
  })

  let linksCanvasEl: any = null
  createEffect(() => {
    props.theme()
    props.links()
    props.lanes()
    props.family()
    linksCanvasEl?.repaint?.()
  })

  return (
    <Column key="gallery-lineage-sec" style={{ width: "fill" }}>
      <Row
        key="gallery-lineage-head"
        style={{ align: "end", gap: 8, marginBottom: 8 }}
      >
        <Text
          style={{
            fontSize: 12,
            fontWeight: "medium",
            color: () => props.theme().inkMuted,
          }}
        >
          {() => props.copy().detailLineage}
        </Text>
        <Text
          style={{
            fontSize: 11.5,
            color: () => props.theme().inkFaint,
          }}
        >
          {() => props.copy().stepsCount(props.family().length)}
        </Text>
      </Row>

      <Box
        key="gallery-lineage-list"
        style={{
          position: "relative",
          width: "fill",
          height: () => Math.max(LINEAGE_ROW_H, props.family().length * LINEAGE_ROW_H),
        }}
      >
        <Column key="gallery-lineage-rows" style={{ width: "fill" }}>
          <For each={props.family()}>
            {(member: GalleryItem) => {
              const [hovered, setHovered] = createSignal(false)
              const active = () => member.id === props.currentId()
              const layoutNode = () => nodeMap().get(member.id)
              const isMutedTitle = () => {
                const ln = layoutNode()
                const k = (member.kind || "").toLowerCase()
                return Boolean(ln?.isReference || ln?.isAnnotation || k === "reference" || k === "annotated")
              }
              const words = () => nodeStepTitle(props.copy(), member, layoutNode())
              const meta = () => nodeStepMeta(props.copy(), member, layoutNode())

              let ringCanvasEl: any = null
              createEffect(() => {
                props.theme()
                active()
                ringCanvasEl?.repaint?.()
              })

              return (
                <Box
                  key={`glin-row-${member.id}`}
                  style={{
                    width: "fill",
                    height: LINEAGE_ROW_H,
                    paddingLeft: () => Math.max(0, columnOffset() - LINEAGE_INSET),
                  }}
                >
                  <Row
                    key={`glin-step-${member.id}`}
                    label={words()}
                    tooltip={words()}
                    onHover={(inH: boolean) => setHovered(inH)}
                    onClick={() => props.onSelect(member)}
                    style={{
                      width: "fill",
                      height: "fill",
                      align: "center",
                      gap: 12,
                      paddingTop: 0,
                      paddingRight: 12,
                      paddingBottom: 0,
                      paddingLeft: LINEAGE_INSET,
                      radius: () => props.theme().radiusBtn,
                      cursor: "pointer",
                      background: () => {
                        const th = props.theme()
                        if (active()) return th.cardHover
                        if (hovered()) return withAlpha(th.cardHover, 0.6)
                        return "transparent"
                      },
                    }}
                  >
                    <Box
                      key={`glin-thumb-${member.id}`}
                      style={{
                        position: "relative",
                        width: LINEAGE_THUMB,
                        height: LINEAGE_THUMB,
                        noShrink: true,
                      }}
                    >
                      <PlumeImageRef
                        key={`glin-img-${member.id}`}
                        mediaRef={member.thumbRef || member.mediaRef}
                        maxSide={LINEAGE_THUMB_PX}
                        width={LINEAGE_THUMB}
                        height={LINEAGE_THUMB}
                        fit="cover"
                        fallbackIcon="images"
                        fallbackIconSize={16}
                        style={() => ({
                          borderWidth: 0,
                          background: props.theme().card,
                          radius: props.theme().radiusBtn,
                        })}
                      />

                      <Show when={active()}>
                        <Canvas
                          ref={(el: any) => {
                            ringCanvasEl = el
                          }}
                          passThrough
                          style={{
                            position: "absolute",
                            top: -4,
                            left: -4,
                            width: LINEAGE_THUMB + 8,
                            height: LINEAGE_THUMB + 8,
                          }}
                          onDraw={(p: any, r: { x: number; y: number; width: number; height: number }) => {
                            const th = props.theme()
                            p.border(
                              r.x + 1.25,
                              r.y + 1.25,
                              LINEAGE_THUMB + 5.5,
                              LINEAGE_THUMB + 5.5,
                              th.accent,
                              1.5,
                              th.radiusBtn + 2.75,
                            )
                          }}
                        />
                      </Show>
                    </Box>

                    <Column style={{ grow: 1, minWidth: 0, gap: 2 }}>
                      <Text
                        style={{
                          fontSize: 13,
                          singleLine: true,
                          color: () => (isMutedTitle() ? props.theme().inkMuted : props.theme().ink),
                        }}
                      >
                        {words}
                      </Text>
                      <Text
                        style={{
                          fontSize: 11.5,
                          singleLine: true,
                          color: () => props.theme().inkFaint,
                        }}
                      >
                        {meta}
                      </Text>
                    </Column>
                  </Row>
                </Box>
              )
            }}
          </For>
        </Column>

        <Show when={() => props.links().length > 0}>
          <Canvas
            key="gallery-lineage-links"
            ref={(el: any) => {
              linksCanvasEl = el
            }}
            passThrough
            style={{
              position: "absolute",
              top: 0,
              left: 0,
              right: 0,
              bottom: 0,
            }}
            onDraw={(p: any, r: { x: number; y: number; width: number; height: number }) => {
              drawLineageLinks(p, r, columnOffset(), props.theme(), props.links())
            }}
          />
        </Show>
      </Box>
    </Column>
  )
}
