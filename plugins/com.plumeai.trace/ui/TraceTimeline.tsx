import { Box, Column, Row, Text, Show, For, createMemo, type ElementRef, type PointerEvent } from "mygo/ui"
import { PlumeButton } from "mygo/go"
import {
  entryEndMs,
  entryStartMs,
  formatDurationMs,
  formatMillisClock,
  type TimeRange,
  type TraceCopy,
  type TraceEntry,
} from "./i18n"
import type { ThemeTokens } from "./theme"

const TIMELINE_HEIGHT = 40
const BAR_HEIGHT = 10
const MIN_BAR_PX = 3
const REQ_TOP = 5
const TOOL_TOP = 23
const DRAG_THRESHOLD_PX = 4

// 对齐 mygo/ui/input.go PointerEventKind 枚举定义。
const POINTER_PRESS = 1
const POINTER_MOVE = 2
const POINTER_RELEASE = 3
const POINTER_CANCEL = 4

export interface TimelineSnapshot {
  calls: TraceEntry[]
  byId: Record<string, TraceEntry>
  fromMs: number
  toMs: number
}

export function buildTimelineSnapshot(all: TraceEntry[]): TimelineSnapshot {
  const calls: TraceEntry[] = []
  const byId: Record<string, TraceEntry> = {}
  let fromMs = 0
  let toMs = 0
  for (let i = 0; i < all.length; i++) {
    const e = all[i]
    if (e.source !== "request" && e.source !== "tool-call") continue
    calls.push(e)
    byId[e.id] = e
    const start = entryStartMs(e)
    const end = entryEndMs(e)
    if (fromMs === 0 || start < fromMs) fromMs = start
    if (end > toMs) toMs = end
  }
  if (toMs <= fromMs) {
    toMs = fromMs + 1
  }
  return { calls, byId, fromMs, toMs }
}

function barTooltip(e: TraceEntry): string {
  if (e.durationMs && e.durationMs > 0) {
    return `${e.summary}\n${formatDurationMs(e.durationMs)}`
  }
  return e.summary
}

// TraceTimeline 渲染 40px 两行可框选时间线（上行 request 蓝色、下行 tool-call 绿色、错误红色）。
export function TraceTimeline(props: {
  entries: () => TraceEntry[]
  selectedId: () => string
  timeRange: () => TimeRange | null
  surfaceWidth: () => number
  copy: () => TraceCopy
  th: () => ThemeTokens
  onChangeTimeRange: (r: TimeRange | null) => void
  onSelectEntry: (e: TraceEntry) => void
}) {
  const timelineSnap = createMemo(() => buildTimelineSnapshot(props.entries()))
  const callIds = createMemo(() => timelineSnap().calls.map((c) => c.id))

  let trackEl: ElementRef | null = null
  let dragging = false
  let didDrag = false
  let dragStartX = 0
  let dragStartMs = 0

  // 时间线轨道宽度始终随面板 surfaceWidth 响应式更新（左右各 12px 内边距），避免缩放窗口后比例锁死。
  const effectiveTrackWidth = createMemo(() => {
    const sw = props.surfaceWidth()
    return sw > 24 ? sw - 24 : 320
  })

  const posToMs = (x: number): number => {
    const snap = timelineSnap()
    const w = trackEl?.bounds?.().width || effectiveTrackWidth()
    if (w <= 0) return snap.fromMs
    const span = Math.max(1, snap.toMs - snap.fromMs)
    const frac = Math.min(1, Math.max(0, x / w))
    return snap.fromMs + Math.round(frac * span)
  }

  const applyRange = (a: number, b: number) => {
    const from = Math.min(a, b)
    const to = Math.max(a, b)
    props.onChangeTimeRange({ from, to })
  }

  const handleTrackPointer = (ev: PointerEvent) => {
    if (!ev) return
    switch (ev.kind) {
      case POINTER_PRESS:
        if (ev.button === 0) {
          dragging = true
          didDrag = false
          dragStartX = ev.x
          dragStartMs = posToMs(ev.x)
        }
        break
      case POINTER_MOVE:
        if (dragging && Math.abs(ev.x - dragStartX) >= DRAG_THRESHOLD_PX) {
          didDrag = true
          applyRange(dragStartMs, posToMs(ev.x))
        }
        break
      case POINTER_RELEASE:
        if (dragging) {
          if (Math.abs(ev.x - dragStartX) >= DRAG_THRESHOLD_PX) {
            didDrag = true
            applyRange(dragStartMs, posToMs(ev.x))
          }
          dragging = false
        }
        break
      case POINTER_CANCEL:
        dragging = false
        break
    }
  }

  const rangeGeom = createMemo(() => {
    const tr = props.timeRange()
    const trackW = effectiveTrackWidth()
    if (!tr || trackW <= 0) return null
    const snap = timelineSnap()
    const span = Math.max(1, snap.toMs - snap.fromMs)
    const left = Math.max(0, Math.min(trackW, ((tr.from - snap.fromMs) / span) * trackW))
    const right = Math.max(left + 2, Math.min(trackW, ((tr.to - snap.fromMs) / span) * trackW))
    return { left, width: Math.max(2, right - left) }
  })

  return (
    <Show when={() => callIds().length > 0}>
      <Column
        key="trace-tl-wrap"
        style={{
          width: "fill",
          noShrink: true,
          padding: [6, 12, 2, 12],
          gap: 4,
        }}
      >
        <Box
          key="trace-timeline-track"
          label={() => props.copy().timelineLabel}
          ref={(el: ElementRef) => {
            trackEl = el
          }}
          style={{
            width: "fill",
            height: TIMELINE_HEIGHT,
            position: "relative",
            overflow: "clip",
            cursor: "crosshair",
            borderWidth: [0, 0, 1, 0],
            borderColor: () => props.th().lineSoft,
          }}
          onPointer={handleTrackPointer}
        >
          <For each={callIds()}>
            {(entId: string) => {
              const barGeom = createMemo(() => {
                const snap = timelineSnap()
                const ent = snap.byId[entId]
                const trackW = effectiveTrackWidth()
                if (!ent || trackW <= 0) {
                  return { left: 0, width: MIN_BAR_PX, top: REQ_TOP }
                }
                const span = Math.max(1, snap.toMs - snap.fromMs)
                const start = entryStartMs(ent)
                const end = entryEndMs(ent)
                const left = Math.max(0, ((start - snap.fromMs) / span) * trackW)
                let width = Math.max(MIN_BAR_PX, (Math.max(1, end - start) / span) * trackW)
                if (left + width > trackW) {
                  width = Math.max(MIN_BAR_PX, trackW - left)
                }
                const top = ent.source === "tool-call" ? TOOL_TOP : REQ_TOP
                return { left, width, top }
              })

              const barColor = () => {
                const cur = props.th()
                const ent = timelineSnap().byId[entId]
                if (!ent) return cur.accent
                if (ent.status === "error") return cur.danger
                if (ent.source === "tool-call") return cur.ok
                return cur.accent
              }

              const isSelected = () => props.selectedId() === entId

              return (
                <Box
                  key={`trace-tl-bar-${entId}`}
                  label={() => timelineSnap().byId[entId]?.summary || entId}
                  tooltip={() => {
                    const ent = timelineSnap().byId[entId]
                    return ent ? barTooltip(ent) : ""
                  }}
                  style={{
                    position: "absolute",
                    left: () => barGeom().left,
                    top: () => barGeom().top,
                    width: () => barGeom().width,
                    height: BAR_HEIGHT,
                    radius: 3,
                    cursor: "pointer",
                    background: barColor,
                    opacity: () => (isSelected() ? 1 : 0.68),
                    borderWidth: () => (isSelected() ? 1 : 0),
                    borderColor: () => props.th().inkMuted,
                    hover: () => ({
                      opacity: 1,
                      borderWidth: 1,
                      borderColor: props.th().inkMuted,
                    }),
                  }}
                  onClick={() => {
                    if (didDrag) {
                      didDrag = false
                      return
                    }
                    const ent = timelineSnap().byId[entId]
                    if (ent) props.onSelectEntry(ent)
                  }}
                />
              )
            }}
          </For>

          <Show when={() => rangeGeom() !== null}>
            <Box
              key="trace-tl-range"
              passThrough
              style={{
                position: "absolute",
                top: 0,
                bottom: 0,
                left: () => rangeGeom()?.left || 0,
                width: () => rangeGeom()?.width || 0,
                background: () => props.th().accentDim,
                borderWidth: 1,
                borderColor: () => props.th().accent,
              }}
            />
          </Show>
        </Box>

        <Row
          key="trace-tl-foot"
          style={{
            width: "fill",
            align: "center",
            gap: 6,
          }}
        >
          <Text style={{ fontSize: 11.5, color: () => props.th().inkFaint, singleLine: true }}>
            {() => formatMillisClock(timelineSnap().fromMs)}
          </Text>
          <Box style={{ grow: 1 }} />
          <Show when={() => props.timeRange() !== null}>
            <PlumeButton
              key="trace-tl-clear-range"
              text={() => props.copy().clearRange}
              tone="ghost"
              size="xs"
              onClick={() => props.onChangeTimeRange(null)}
            />
            <Box style={{ grow: 1 }} />
          </Show>
          <Text style={{ fontSize: 11.5, color: () => props.th().inkFaint, singleLine: true }}>
            {() => {
              const s = timelineSnap()
              return formatDurationMs(s.toMs - s.fromMs)
            }}
          </Text>
        </Row>
      </Column>
    </Show>
  )
}
