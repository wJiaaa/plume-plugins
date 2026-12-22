import { Box, Column, Row, Text, Show, createSignal, createMemo, createEffect } from "mygo/ui"
import {
  PlumeHost,
  PlumeCallout,
  PlumeEmptyState,
  PlumeIcon,
  PlumeIconButton,
  PlumeKeyScope,
  PlumePopover,
  PlumeResizer,
  PlumeTextField,
  useSignal,
  onEvent,
} from "mygo/go"
import {
  ALL_SOURCES,
  ALL_STATUSES,
  copyForLocale,
  countBySource,
  filterTraceEntries,
  formatExternalEngineTag,
  sourceLabel,
  statusLabel,
  summarizeTotals,
  type TimeRange,
  type TraceEntry,
  type TraceSnapshot,
} from "./i18n"
import { TraceDetail } from "./TraceDetail"
import { TraceList } from "./TraceList"
import { TraceTimeline } from "./TraceTimeline"
import { defaultTheme, withAlpha, type ThemeTokens } from "./theme"

const SPLIT_THRESHOLD_PX = 700
const DETAIL_MIN_WIDTH = 360
const DETAIL_MAX_WIDTH = 720
const DETAIL_DEFAULT_WIDTH = 380

interface PopoverItem {
  id?: string
  title?: string
  subtitle?: string
  trailingText?: string
  icon?: string
  kind?: "" | "item" | "checkbox" | "header" | "separator"
  checked?: boolean
  keepOpen?: boolean
  danger?: boolean
  disabled?: boolean
}

function clampDetailWidth(w: number, panelW: number): number {
  let clamped = Math.max(DETAIL_MIN_WIDTH, Math.min(DETAIL_MAX_WIDTH, w || DETAIL_DEFAULT_WIDTH))
  if (panelW > 0) {
    const maxAvail = panelW - 320
    if (maxAvail >= DETAIL_MIN_WIDTH && clamped > maxAvail) {
      clamped = maxAvail
    }
  }
  return clamped
}

// TracePanel 是官方市场插件 com.plumeai.trace 的右侧调用轨迹主面板（⌘L / Ctrl+L）。
export default function TracePanel() {
  const [hostSessionId] = useSignal<string>("sessionId")
  const [hostLocale] = useSignal<string>("locale")
  const [themeSig] = useSignal<ThemeTokens>("theme")
  const [surfaceWidth] = useSignal<number>("surfaceWidth")

  const th = () => themeSig() || defaultTheme
  const copy = createMemo(() => copyForLocale(hostLocale()))

  const [entries, setEntries] = createSignal<TraceEntry[]>([])
  const [activeSessionId, setActiveSessionId] = createSignal("")
  const [engineId, setEngineId] = createSignal("")
  const [fromHistory, setFromHistory] = createSignal(false)
  const [droppedCount, setDroppedCount] = createSignal(0)
  const [loading, setLoading] = createSignal(false)
  const [loadError, setLoadError] = createSignal("")
  const [exportError, setExportError] = createSignal("")
  const [exportNotice, setExportNotice] = createSignal("")

  const [query, setQuery] = createSignal("")
  const [selectedSources, setSelectedSources] = createSignal<Record<string, boolean>>({})
  const [selectedStatus, setSelectedStatus] = createSignal("")
  const [timeRange, setTimeRange] = createSignal<TimeRange | null>(null)
  const [collapsedTurns, setCollapsedTurns] = createSignal<Record<number, boolean>>({})
  const [followLatest, setFollowLatest] = createSignal(true)

  const [selectedId, setSelectedId] = createSignal("")
  const [scrollTargetId, setScrollTargetId] = createSignal("")
  const [scrollTargetSeq, setScrollTargetSeq] = createSignal(0)
  const [detailTab, setDetailTab] = createSignal(0)
  const [detailScrollSeq, setDetailScrollSeq] = createSignal(0)
  const [detailWidth, setDetailWidth] = createSignal(DETAIL_DEFAULT_WIDTH)

  const [filterOpen, setFilterOpen] = createSignal(false)
  const [exportOpen, setExportOpen] = createSignal(false)

  let loadSeq = 0
  let prevHostSession: string | null = null

  const filteredEntries = createMemo(() =>
    filterTraceEntries(entries(), query(), selectedSources(), selectedStatus(), timeRange()),
  )
  const sourceCounts = createMemo(() => countBySource(entries()))
  const totals = createMemo(() => summarizeTotals(entries()))
  const narrow = createMemo(() => {
    const w = surfaceWidth()
    return w > 0 && w < SPLIT_THRESHOLD_PX
  })
  const effectiveDetailWidth = createMemo(() => clampDetailWidth(detailWidth(), surfaceWidth()))
  const maxDetailWidth = createMemo(() => {
    const w = surfaceWidth()
    if (w > 0) {
      const avail = w - 320
      if (avail >= DETAIL_MIN_WIDTH) return Math.min(DETAIL_MAX_WIDTH, avail)
    }
    return DETAIL_MAX_WIDTH
  })

  const selectedEntry = createMemo<TraceEntry | null>(() => {
    const id = selectedId()
    if (!id) return null
    const all = entries()
    for (let i = 0; i < all.length; i++) {
      if (all[i].id === id) return all[i]
    }
    return null
  })

  const hasSelectedSources = createMemo(() => {
    const m = selectedSources()
    return Object.keys(m).some((k) => m[k])
  })
  const hasCollapsedTurns = createMemo(() => {
    const m = collapsedTurns()
    return Object.keys(m).some((k) => m[Number(k)])
  })
  const hasAnyFilter = createMemo(
    () =>
      query().trim() !== "" ||
      hasSelectedSources() ||
      selectedStatus() !== "" ||
      timeRange() !== null,
  )
  const externalEngineTag = createMemo(() => formatExternalEngineTag(engineId()))

  const resetSessionTransientState = () => {
    setSelectedId("")
    setScrollTargetId("")
    setTimeRange(null)
    setExportNotice("")
    setExportError("")
    setFilterOpen(false)
    setExportOpen(false)
  }

  // 分页拉取当前目标会话的完整轨迹快照，确保单次 RPC 始终低于 256 KiB 帧上限。
  const loadSnapshot = async (opts?: { sessionId?: string; silent?: boolean }) => {
    const seq = ++loadSeq
    const silent = Boolean(opts?.silent)
    if (!silent) {
      setLoading(true)
    }
    setLoadError("")
    try {
      const requestedSid = opts?.sessionId !== undefined ? opts.sessionId : hostSessionId() || ""
      const collected: TraceEntry[] = []
      let offset = 0
      let lastSnap: TraceSnapshot | null = null

      while (true) {
        const res = (await PlumeHost.rpc("trace.snapshot", {
          sessionId: requestedSid,
          offset,
        })) as TraceSnapshot
        if (seq !== loadSeq) return
        lastSnap = res
        if (Array.isArray(res?.entries) && res.entries.length > 0) {
          for (let i = 0; i < res.entries.length; i++) {
            collected.push(res.entries[i])
          }
        }
        if (!res?.hasMore || res.nextOffset <= offset) {
          break
        }
        offset = res.nextOffset
      }

      if (seq !== loadSeq) return
      const nextSid = String(lastSnap?.sessionId || requestedSid || "")
      if (nextSid !== activeSessionId()) {
        resetSessionTransientState()
        setActiveSessionId(nextSid)
      }
      setEntries(collected)
      setEngineId(String(lastSnap?.engineId || ""))
      setFromHistory(Boolean(lastSnap?.fromHistory))
      setDroppedCount(Number(lastSnap?.droppedCount || 0))
    } catch (e: any) {
      if (seq !== loadSeq) return
      setLoadError(String(e?.message ?? e))
    } finally {
      if (seq === loadSeq) setLoading(false)
    }
  }

  // 监听宿主主舞台会话切换，始终跟随当前激活会话。
  // 通过 0ms 宏任务触发拉取与状态重置，确保不在 createEffect 同步阶段写信号触发 MyGo OwnedWrites。
  createEffect(() => {
    const sid = (hostSessionId() || "").trim()
    if (prevHostSession === sid) return
    const hadSession = prevHostSession !== null
    prevHostSession = sid
    setTimeout(() => {
      if (hadSession) {
        resetSessionTransientState()
      }
      void loadSnapshot({ sessionId: sid })
    }, 0)
  })

  // 接收后端节流推送的增量更新通知。
  onEvent("trace.updated", (p: any) => {
    const evSid = String(p?.sessionId || "")
    const curTarget = activeSessionId() || (hostSessionId() || "").trim()
    if (!evSid || evSid === curTarget) {
      void loadSnapshot({ sessionId: curTarget, silent: true })
    }
  })

  // 接收后端异步导出完成/取消/报错结果（避开 ui.rpc 30s 超时对系统另存为对话框的截断）。
  onEvent("trace.exportResult", (p: any) => {
    const errMsg = String(p?.error || "").trim()
    if (errMsg) {
      setExportNotice("")
      setExportError(errMsg)
      return
    }
    if (p?.cancelled) {
      return
    }
    const fmtLabel = String(p?.format || "json").toUpperCase()
    const count = Number(p?.count || 0)
    setExportError("")
    setExportNotice(copy().exportedOK(fmtLabel, count))
  })

  const handleClearFilters = () => {
    setQuery("")
    setSelectedSources({})
    setSelectedStatus("")
    setTimeRange(null)
  }

  const handleToggleTurn = (turn: number) => {
    setCollapsedTurns((cur) => {
      const next = { ...cur }
      if (next[turn]) {
        delete next[turn]
      } else {
        next[turn] = true
      }
      return next
    })
  }

  const handleToggleCollapseAll = () => {
    if (hasCollapsedTurns()) {
      setCollapsedTurns({})
      return
    }
    const all = entries()
    const next: Record<number, boolean> = {}
    for (let i = 0; i < all.length; i++) {
      next[all[i].turn || 1] = true
    }
    setCollapsedTurns(next)
  }

  const handleSelectEntry = (ent: TraceEntry, scrollList = false) => {
    setSelectedId(ent.id)
    setDetailScrollSeq((n) => n + 1)
    setCollapsedTurns((cur) => {
      const turn = ent.turn || 1
      if (!cur[turn]) return cur
      const next = { ...cur }
      delete next[turn]
      return next
    })
    if (scrollList) {
      setFollowLatest(false)
      setScrollTargetId(ent.id)
      setScrollTargetSeq((n) => n + 1)
    }
  }

  const handleChangeDetailTab = (tab: number) => {
    setDetailTab(tab)
    setDetailScrollSeq((n) => n + 1)
  }

  const filterBtnActive = () => filterOpen() || hasSelectedSources() || selectedStatus() !== ""

  const filterItemsJSON = createMemo(() => {
    const c = copy()
    const counts = sourceCounts()
    const srcMap = selectedSources()
    const curSt = selectedStatus()
    const items: PopoverItem[] = []

    items.push({
      id: "src:__all__",
      title: c.filterAll,
      kind: "checkbox",
      checked: !hasSelectedSources(),
      keepOpen: true,
    })
    for (let i = 0; i < ALL_SOURCES.length; i++) {
      const src = ALL_SOURCES[i]
      const cnt = counts[src] || 0
      items.push({
        id: `src:${src}`,
        title: sourceLabel(c, src),
        trailingText: cnt > 0 ? String(cnt) : "",
        kind: "checkbox",
        checked: Boolean(srcMap[src]),
        keepOpen: true,
      })
    }

    items.push({ kind: "separator" })
    items.push({ kind: "header", title: c.filterStatusHeader })
    items.push({
      id: "st:__all__",
      title: c.filterAll,
      kind: "checkbox",
      checked: curSt === "",
      keepOpen: true,
    })
    for (let i = 0; i < ALL_STATUSES.length; i++) {
      const st = ALL_STATUSES[i]
      items.push({
        id: `st:${st}`,
        title: statusLabel(c, st),
        kind: "checkbox",
        checked: curSt === st,
        keepOpen: true,
      })
    }
    return JSON.stringify(items)
  })

  const handleFilterSelect = (id: string) => {
    if (id === "src:__all__") {
      setSelectedSources({})
      return
    }
    if (id.startsWith("src:")) {
      const src = id.slice(4)
      setSelectedSources((cur) => {
        const next = { ...cur }
        if (next[src]) {
          delete next[src]
        } else {
          next[src] = true
        }
        return next
      })
      return
    }
    if (id === "st:__all__") {
      setSelectedStatus("")
      return
    }
    if (id.startsWith("st:")) {
      const st = id.slice(3)
      setSelectedStatus((cur) => (cur === st ? "" : st))
    }
  }

  const exportItemsJSON = createMemo(() => {
    const c = copy()
    const items: PopoverItem[] = []
    if (hasAnyFilter()) {
      items.push(
        { id: "filtered:json", title: c.exportFilteredJSON, kind: "item" },
        { id: "filtered:md", title: c.exportFilteredMD, kind: "item" },
        { kind: "separator" },
        { id: "all:json", title: c.exportAllJSON, kind: "item" },
        { id: "all:md", title: c.exportAllMD, kind: "item" },
      )
    } else {
      items.push(
        { id: "all:json", title: c.exportJSON, kind: "item" },
        { id: "all:md", title: c.exportMD, kind: "item" },
      )
    }
    return JSON.stringify(items)
  })

  const handleExportSelect = async (id: string) => {
    const [scope, fmt] = id.split(":")
    const format = fmt === "md" ? "md" : "json"
    const entryIds = scope === "filtered" ? filteredEntries().map((e) => e.id) : []
    setExportError("")
    setExportNotice("")
    try {
      const res: any = await PlumeHost.rpcWithGesture("trace.export", {
        sessionId: activeSessionId() || hostSessionId() || "",
        format,
        entryIds,
      })
      if (res && !res.pending && !res.cancelled) {
        const fmtLabel = String(res.format || format).toUpperCase()
        const count = Number(res.count || 0)
        setExportNotice(copy().exportedOK(fmtLabel, count))
      }
    } catch (e: any) {
      setExportError(String(e?.message ?? e))
    }
  }

  const activeError = () => (loadError().trim() || exportError().trim())

  const bodyMode = createMemo(() => {
    const all = entries()
    if (loading() && all.length === 0) return "loading"
    if (filteredEntries().length === 0) {
      return all.length > 0 ? "no-match" : "empty"
    }
    return "list"
  })

  return (
    <PlumeKeyScope
      key="trace-panel-keys"
      keys="Escape"
      focusable
      style={{
        width: "fill",
        height: "fill",
        minWidth: 0,
        minHeight: 0,
      }}
      onKey={(k: string) => {
        if (k !== "Escape") return
        if (filterOpen()) {
          setFilterOpen(false)
          return
        }
        if (exportOpen()) {
          setExportOpen(false)
          return
        }
        if (selectedId() !== "") {
          setSelectedId("")
        }
      }}
    >
      <Column
        key="trace-panel-root"
        style={{
          width: "fill",
          height: "fill",
          minWidth: 0,
          minHeight: 0,
        }}
      >
        {/* 顶部工具栏：搜索 + 多选筛选 + 刷新 + 折叠/展开 + 跟随最新 + 导出 */}
        <Row
          key="trace-toolbar"
          style={{
            width: "fill",
            noShrink: true,
            padding: [6, 8, 6, 8],
            gap: 4,
            align: "center",
            borderWidth: [0, 0, 1, 0],
            borderColor: () => th().lineSoft,
          }}
        >
          <PlumeTextField
            key="trace-search-input"
            value={query}
            label={() => copy().searchPlaceholder}
            placeholder={() => copy().searchPlaceholder}
            prefixIcon="search"
            height={28}
            fontSize={12.5}
            cardBg
            clearable
            style={{
              width: "auto",
              grow: 1,
              minWidth: 0,
              focusWithin: () => ({ borderColor: withAlpha(th().accent, 0.55) }),
            }}
            onChange={(v: string) => setQuery(v)}
            onClear={() => setQuery("")}
          />

          <PlumePopover
            key="trace-filter-popover"
            open={filterOpen}
            label={() => copy().filter}
            placement="bottom"
            align="end"
            width={224}
            maxHeight={340}
            items={filterItemsJSON}
            style={{ noShrink: true }}
            onClose={() => setFilterOpen(false)}
            onSelect={handleFilterSelect}
          >
            <PlumeIconButton
              key="trace-filter-btn"
              icon="list-filter"
              label={() => copy().filter}
              tooltip={() => copy().filter}
              tone="ghost"
              size={28}
              iconSize={14}
              active={filterBtnActive}
              style={{
                background: () => (filterBtnActive() ? th().cardHover : "transparent"),
                hover: () => ({ background: th().cardHover }),
                pressed: () => ({ background: th().elevated }),
              }}
              onClick={() => {
                setExportOpen(false)
                setFilterOpen((v) => !v)
              }}
            />
          </PlumePopover>

          <PlumeIconButton
            key="trace-refresh-btn"
            icon="refresh-cw"
            label={() => copy().refresh}
            tooltip={() => copy().refresh}
            tone="ghost"
            size={28}
            iconSize={14}
            onClick={() => {
              void loadSnapshot({ sessionId: activeSessionId() || hostSessionId() || "" })
            }}
          />

          <PlumeIconButton
            key="trace-collapse-btn"
            icon={() => (hasCollapsedTurns() ? "chevrons-up-down" : "chevrons-down-up")}
            label={() => (hasCollapsedTurns() ? copy().expandAll : copy().collapseAll)}
            tooltip={() => (hasCollapsedTurns() ? copy().expandAll : copy().collapseAll)}
            tone="ghost"
            size={28}
            iconSize={14}
            onClick={handleToggleCollapseAll}
          />

          <PlumeIconButton
            key="trace-follow-btn"
            icon="arrow-down-to-line"
            label={() => copy().followLatest}
            tooltip={() => copy().followLatest}
            tone="ghost"
            size={28}
            iconSize={14}
            active={followLatest}
            style={{
              background: () => (followLatest() ? th().cardHover : "transparent"),
              hover: () => ({ background: th().cardHover }),
              pressed: () => ({ background: th().elevated }),
            }}
            onClick={() => setFollowLatest((v) => !v)}
          />

          <PlumePopover
            key="trace-export-popover"
            open={exportOpen}
            label={() => copy().exportLabel}
            placement="bottom"
            align="end"
            width={196}
            maxHeight={240}
            items={exportItemsJSON}
            style={{ noShrink: true }}
            onClose={() => setExportOpen(false)}
            onSelect={(id: string) => {
              void handleExportSelect(id)
            }}
          >
            <PlumeIconButton
              key="trace-export-btn"
              icon="download"
              label={() => copy().exportLabel}
              tooltip={() => copy().exportLabel}
              tone="ghost"
              size={28}
              iconSize={14}
              active={exportOpen}
              style={{
                background: () => (exportOpen() ? th().cardHover : "transparent"),
                hover: () => ({ background: th().cardHover }),
                pressed: () => ({ background: th().elevated }),
              }}
              onClick={() => {
                setFilterOpen(false)
                setExportOpen((v) => !v)
              }}
            />
          </PlumePopover>
        </Row>

        {/* 40px 两行可框选时间线 */}
        <TraceTimeline
          entries={entries}
          selectedId={selectedId}
          timeRange={timeRange}
          surfaceWidth={surfaceWidth}
          copy={copy}
          th={th}
          onChangeTimeRange={setTimeRange}
          onSelectEntry={(ent) => handleSelectEntry(ent, true)}
        />

        {/* 统计条：筛选/总数、外置引擎/历史标签、导出提示、工具次数、Token、费用 */}
        <Row
          key="trace-totals-bar"
          style={{
            width: "fill",
            noShrink: true,
            padding: [4, 12, 6, 12],
            gap: 8,
            align: "center",
          }}
        >
          <Text style={{ fontSize: 12, color: () => th().inkFaint, singleLine: true }}>
            {() => `${filteredEntries().length}/${entries().length}`}
          </Text>

          <Show when={() => fromHistory()}>
            <Text style={{ fontSize: 12, color: () => th().inkFaint, singleLine: true, noShrink: true }}>
              {() => copy().historyBadge}
            </Text>
          </Show>

          <Show when={() => externalEngineTag() !== ""}>
            <Text style={{ fontSize: 12, color: () => th().inkMuted, singleLine: true, noShrink: true }}>
              {() => externalEngineTag()}
            </Text>
          </Show>

          <Show when={() => exportNotice() !== "" && exportError() === ""}>
            <Text style={{ fontSize: 12, color: () => th().ok, singleLine: true }}>
              {() => exportNotice()}
            </Text>
          </Show>

          <Box style={{ grow: 1 }} />

          <Row
            tooltip={() => copy().toolsLabel}
            style={{ align: "center", gap: 3, noShrink: true }}
          >
            <PlumeIcon name="square-terminal" size={11} tone="faint" />
            <Text style={{ fontSize: 12, color: () => th().inkFaint, singleLine: true }}>
              {() => String(totals().tools)}
            </Text>
          </Row>

          <Row
            tooltip={() => copy().tokensLabel}
            style={{ align: "center", gap: 3, noShrink: true }}
          >
            <PlumeIcon name="zap" size={11} tone="faint" />
            <Text style={{ fontSize: 12, color: () => th().inkFaint, singleLine: true }}>
              {() => String(totals().tokens)}
            </Text>
          </Row>

          <Show when={() => totals().cost > 0}>
            <Text style={{ fontSize: 12, color: () => th().inkFaint, singleLine: true }}>
              {() => `$${totals().cost.toFixed(2)}`}
            </Text>
          </Show>
        </Row>

        {/* 丢帧告警横幅 */}
        <Show when={() => droppedCount() > 0}>
          <Box style={{ width: "fill", padding: [0, 10, 6, 10], noShrink: true }}>
            <PlumeCallout
              tone="warning"
              icon="triangle-alert"
              text={() => copy().droppedNotice(droppedCount())}
            />
          </Box>
        </Show>

        {/* 加载/导出错误横幅 */}
        <Show when={() => activeError() !== ""}>
          <Box style={{ width: "fill", padding: [0, 10, 6, 10], noShrink: true }}>
            <PlumeCallout tone="danger" icon="circle-alert" text={() => activeError()}>
              <Row style={{ width: "fill", justify: "end" }}>
                <PlumeIconButton
                  key="trace-dismiss-err"
                  icon="x"
                  label={() => copy().dismissError}
                  tone="ghost"
                  size={20}
                  iconSize={12}
                  onClick={() => {
                    setLoadError("")
                    setExportError("")
                  }}
                />
              </Row>
            </PlumeCallout>
          </Box>
        </Show>

        {/* 主体区域：加载态 / 空态 / 无匹配 / 列表与详情分栏 */}
        <Show when={() => bodyMode() === "loading"}>
          <Box
            key="trace-loading"
            style={{
              width: "fill",
              grow: 1,
              padding: 16,
              align: "center",
              justify: "center",
            }}
          >
            <Text style={{ fontSize: 12, color: () => th().inkFaint }}>
              {() => copy().loading}
            </Text>
          </Box>
        </Show>

        <Show when={() => bodyMode() === "empty"}>
          <PlumeEmptyState
            key="trace-empty"
            icon="history"
            title={() => copy().title}
            subtitle={() => copy().empty}
            style={{ width: "fill", grow: 1, minHeight: 0 }}
          />
        </Show>

        <Show when={() => bodyMode() === "no-match"}>
          <PlumeEmptyState
            key="trace-no-match"
            icon="history"
            title={() => copy().title}
            subtitle={() => copy().noMatch}
            actionLabel={() => copy().clearFilters}
            actionTone="outline"
            style={{ width: "fill", grow: 1, minHeight: 0 }}
            onAction={handleClearFilters}
          />
        </Show>

        <Show when={() => bodyMode() === "list"}>
          <Row
            key="trace-body"
            style={{
              width: "fill",
              grow: 1,
              minWidth: 0,
              minHeight: 0,
              align: "stretch",
            }}
          >
            <Show when={() => !(narrow() && selectedEntry() !== null)}>
              <TraceList
                entries={filteredEntries}
                selectedId={selectedId}
                scrollTargetId={scrollTargetId}
                scrollTargetSeq={scrollTargetSeq}
                collapsedTurns={collapsedTurns}
                followLatest={followLatest}
                copy={copy}
                th={th}
                onToggleTurn={handleToggleTurn}
                onSelectEntry={(ent) => handleSelectEntry(ent, false)}
                onStopFollow={() => setFollowLatest(false)}
              />
            </Show>

            <Show when={() => selectedEntry() !== null}>
              <Show when={() => !narrow()}>
                <PlumeResizer
                  key="trace-detail-resizer"
                  axis="horizontal"
                  invert
                  value={() => effectiveDetailWidth()}
                  min={DETAIL_MIN_WIDTH}
                  max={() => maxDetailWidth()}
                  defaultSize={DETAIL_DEFAULT_WIDTH}
                  hitSize={8}
                  label={() => copy().resizeDetail}
                  onChange={(nextW: number) => setDetailWidth(nextW)}
                />
              </Show>
              <TraceDetail
                entry={selectedEntry}
                allEntries={entries}
                filteredEntries={filteredEntries}
                tab={detailTab}
                scrollSeq={detailScrollSeq}
                narrow={narrow}
                width={effectiveDetailWidth}
                copy={copy}
                th={th}
                onChangeTab={handleChangeDetailTab}
                onClose={() => setSelectedId("")}
                onSelectEntry={(ent) => handleSelectEntry(ent, true)}
              />
            </Show>
          </Row>
        </Show>
      </Column>
    </PlumeKeyScope>
  )
}
