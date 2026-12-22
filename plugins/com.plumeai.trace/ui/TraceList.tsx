import { Box, Column, Row, Text, Show, For, createMemo } from "mygo/ui"
import { PlumeIcon, PlumeScrollView } from "mygo/go"
import {
  entrySummaryText,
  formatDurationMs,
  sourceLabel,
  type TraceCopy,
  type TraceEntry,
} from "./i18n"
import { radiusSM, statusColor, withAlpha, type ThemeTokens } from "./theme"

const ROW_HEIGHT = 34

interface FlatTraceRow {
  key: string
  isTurn: boolean
  turn: number
  entryId: string
}

// TraceList 渲染按轮折叠的扁平调用轨迹列表，使用 PlumeScrollView 支持自动跟底、程序化定位与向上滚自动解除跟底。
export function TraceList(props: {
  entries: () => TraceEntry[]
  selectedId: () => string
  scrollTargetId: () => string
  scrollTargetSeq: () => number
  collapsedTurns: () => Record<number, boolean>
  followLatest: () => boolean
  copy: () => TraceCopy
  th: () => ThemeTokens
  onToggleTurn: (turn: number) => void
  onSelectEntry: (e: TraceEntry) => void
  onStopFollow: () => void
}) {
  const entryMap = createMemo(() => {
    const map: Record<string, TraceEntry> = {}
    const list = props.entries()
    for (let i = 0; i < list.length; i++) {
      map[list[i].id] = list[i]
    }
    return map
  })

  // 与原版 BuildTraceRows 一致：按轮次展平为单一列表，保持所有轮次头与条目之间统一 2px 间距。
  const flatRows = createMemo<FlatTraceRow[]>(() => {
    const list = props.entries()
    const collapsed = props.collapsedTurns()
    const out: FlatTraceRow[] = []
    let lastTurn = 0
    let turnBlock = 0
    for (let i = 0; i < list.length; i++) {
      const ent = list[i]
      const turn = ent.turn || 1
      if (turn !== lastTurn) {
        turnBlock++
        out.push({
          key: `turn-${turn}-${turnBlock}`,
          isTurn: true,
          turn,
          entryId: "",
        })
        lastTurn = turn
      }
      if (!collapsed[turn]) {
        out.push({
          key: `entry-${ent.id}`,
          isTurn: false,
          turn,
          entryId: ent.id,
        })
      }
    }
    return out
  })

  const rowKeys = createMemo(() => flatRows().map((r) => r.key))
  const rowByKey = createMemo(() => {
    const m: Record<string, FlatTraceRow> = {}
    const list = flatRows()
    for (let i = 0; i < list.length; i++) {
      m[list[i].key] = list[i]
    }
    return m
  })

  const targetScrollY = createMemo(() => {
    const targetId = props.scrollTargetId()
    if (!targetId) return 0
    const rows = flatRows()
    const stride = ROW_HEIGHT + 2
    for (let i = 0; i < rows.length; i++) {
      if (!rows[i].isTurn && rows[i].entryId === targetId) {
        return Math.max(0, 2 + i * stride - stride * 2)
      }
    }
    return 0
  })

  return (
    <PlumeScrollView
      key="trace-list-scroll"
      topInset={4}
      bottomInset={4}
      followBottom={() => props.followLatest() && props.selectedId() === ""}
      scrollToY={() => targetScrollY()}
      scrollSeq={() => props.scrollTargetSeq()}
      onScroll={(ev: { dx: number; dy: number; y: number; maxY: number }) => {
        if (ev && ev.dy < 0 && props.followLatest()) {
          props.onStopFollow()
        }
      }}
      style={{ width: "auto", grow: 1, minWidth: 0, height: "fill" }}
    >
      <Column
        key="trace-rows"
        style={{
          width: "fill",
          padding: [2, 6, 12, 6],
          gap: 2,
        }}
      >
        <For each={rowKeys()}>
          {(rk: string) => {
            const meta = rowByKey()[rk]
            if (meta && meta.isTurn) {
              const turn = meta.turn
              return (
                <TurnHeaderRow
                  rowKey={`trace-hdr-${rk}`}
                  turn={turn}
                  open={() => !props.collapsedTurns()[turn]}
                  copy={props.copy}
                  th={props.th}
                  onToggle={() => props.onToggleTurn(turn)}
                />
              )
            }
            const entId = meta ? meta.entryId : rk.slice(6)
            return (
              <TraceEntryRow
                entryId={entId}
                entry={() => entryMap()[entId]}
                selected={() => props.selectedId() === entId}
                copy={props.copy}
                th={props.th}
                onSelect={props.onSelectEntry}
              />
            )
          }}
        </For>
      </Column>
    </PlumeScrollView>
  )
}

function TurnHeaderRow(props: {
  rowKey: string
  turn: number
  open: () => boolean
  copy: () => TraceCopy
  th: () => ThemeTokens
  onToggle: () => void
}) {
  return (
    <Row
      key={props.rowKey}
      focusable
      label={() => props.copy().turnLabel(props.turn)}
      style={{
        width: "fill",
        height: ROW_HEIGHT,
        padding: [0, 10, 0, 10],
        gap: 6,
        align: "center",
        radius: () => radiusSM(props.th()),
        cursor: "pointer",
        background: () => props.th().card,
        hover: () => ({
          background: props.th().cardHover,
        }),
        pressed: () => ({
          background: props.th().elevated,
        }),
      }}
      onClick={props.onToggle}
    >
      <Box
        style={{
          width: 12,
          height: 12,
          align: "center",
          justify: "center",
          noShrink: true,
          rotate: () => (props.open() ? 90 : 0),
        }}
      >
        <PlumeIcon name="chevron-right" size={12} tone="faint" />
      </Box>
      <Text
        style={{
          grow: 1,
          minWidth: 0,
          fontSize: 12,
          fontWeight: "medium",
          color: () => props.th().inkFaint,
          singleLine: true,
        }}
      >
        {() => props.copy().turnLabel(props.turn)}
      </Text>
    </Row>
  )
}

export function TraceEntryRow(props: {
  entryId: string
  entry: () => TraceEntry | undefined
  selected: () => boolean
  copy: () => TraceCopy
  th: () => ThemeTokens
  onSelect: (e: TraceEntry) => void
}) {
  const labelText = () => {
    const ent = props.entry()
    if (!ent) return ""
    return `#${ent.seq} ${sourceLabel(props.copy(), ent.source)} ${entrySummaryText(props.copy(), ent)}`
  }

  return (
    <Row
      key={`trace-entry-${props.entryId}`}
      focusable
      label={() => labelText()}
      style={{
        width: "fill",
        height: ROW_HEIGHT,
        padding: [0, 10, 0, 10],
        gap: 8,
        align: "center",
        radius: () => radiusSM(props.th()),
        cursor: "pointer",
        background: () => (props.selected() ? props.th().cardHover : "transparent"),
        hover: () => ({
          background: props.selected()
            ? props.th().cardHover
            : withAlpha(props.th().cardHover, 0.65),
        }),
        pressed: () => ({
          background: props.th().cardHover,
        }),
      }}
      onClick={() => {
        const ent = props.entry()
        if (ent) props.onSelect(ent)
      }}
    >
      <Text
        style={{
          width: 28,
          textAlign: "end",
          fontSize: 12,
          color: () => props.th().inkFaint,
          singleLine: true,
          ellipsis: true,
          noShrink: true,
        }}
      >
        {() => {
          const ent = props.entry()
          return ent ? String(ent.seq) : ""
        }}
      </Text>

      <Box
        style={{
          width: 6,
          height: 6,
          radius: 3,
          noShrink: true,
          background: () => statusColor(props.th(), props.entry()?.status),
        }}
      />

      <Text
        style={{
          width: 74,
          fontSize: 12,
          color: () => props.th().inkFaint,
          singleLine: true,
          ellipsis: true,
          noShrink: true,
        }}
      >
        {() => {
          const ent = props.entry()
          return ent ? sourceLabel(props.copy(), ent.source) : ""
        }}
      </Text>

      <Text
        style={{
          grow: 1,
          minWidth: 0,
          fontSize: 12.5,
          color: () => props.th().inkMuted,
          singleLine: true,
          ellipsis: true,
        }}
      >
        {() => {
          const ent = props.entry()
          return ent ? entrySummaryText(props.copy(), ent) : ""
        }}
      </Text>

      <Show when={() => (props.entry()?.durationMs || 0) > 0}>
        <Text
          style={{
            fontSize: 12,
            color: () => props.th().inkFaint,
            singleLine: true,
            noShrink: true,
          }}
        >
          {() => formatDurationMs(props.entry()?.durationMs)}
        </Text>
      </Show>
    </Row>
  )
}
