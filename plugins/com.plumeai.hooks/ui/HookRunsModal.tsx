import { Box, Column, Row, Text, Spacer, Show, For, createSignal, createMemo, createEffect } from "mygo/ui"
import {
  PlumeHost,
  PlumeButton,
  PlumeIconButton,
  PlumeBadge,
  PlumeIcon,
  PlumeTextField,
  PlumeEmptyState,
  PlumeScrollView,
  useSignal,
  onEvent,
} from "mygo/go"
import {
  ALL_EVENTS,
  ALL_RUN_STATUSES,
  copyForLocale,
  type HookEventName,
  type HookRunsPage,
  type RunRecord,
  type RunStatus,
} from "./i18n"
import {
  defaultTheme,
  formatDurationMs,
  formatTimestamp,
  radiusCard,
  radiusSM,
  type ThemeTokens,
} from "./theme"

const PAGE_LIMIT = 60

function statusBadgeTone(st: RunStatus): string {
  switch (st) {
    case "ok":
      return "success"
    case "blocked":
    case "untrusted":
      return "warning"
    case "failed":
    case "timeout":
      return "danger"
    case "async":
      return "info"
    default:
      return "neutral"
  }
}

export default function HookRunsModal() {
  PlumeHost.setModalStyle({ maxWidth: 680, maxHeight: 640, backdropStyle: "standard" })

  const [hostLocale] = useSignal<string>("locale")
  const [hostSessionId] = useSignal<string>("sessionId")
  const [themeSig] = useSignal<ThemeTokens>("theme")
  const th = () => themeSig() || defaultTheme
  const copy = createMemo(() => copyForLocale(hostLocale()))

  const [query, setQuery] = createSignal<string>("")
  const [filterStatus, setFilterStatus] = createSignal<RunStatus | "">("")
  const [filterEvent, setFilterEvent] = createSignal<HookEventName | "">("")
  const [items, setItems] = createSignal<RunRecord[]>([])
  const [total, setTotal] = createSignal<number>(0)
  const [scopedTotal, setScopedTotal] = createSignal<number>(0)
  const [hasMore, setHasMore] = createSignal<boolean>(false)
  const [expanded, setExpanded] = createSignal<Record<string, boolean>>({})
  const [copiedId, setCopiedId] = createSignal<string>("")
  const [loading, setLoading] = createSignal<boolean>(false)
  const [resolvedSessionId, setResolvedSessionId] = createSignal<string>("")

  const normalizedHostSessionId = () => {
    const sid = (hostSessionId() || "").trim()
    return sid === "hooks-runs-modal" ? "" : sid
  }

  let reqSeq = 0

  const fetchRuns = async (opts?: { append?: boolean }) => {
    const seq = ++reqSeq
    const append = Boolean(opts?.append)
    const offset = append ? items().length : 0
    setLoading(true)
    try {
      const page = (await PlumeHost.rpc("hooks.runs", {
        sessionId: normalizedHostSessionId(),
        query: query(),
        status: filterStatus(),
        event: filterEvent(),
        offset,
        limit: PAGE_LIMIT,
      })) as HookRunsPage
      if (seq !== reqSeq) return
      const nextItems = Array.isArray(page.items) ? page.items : []
      if (append) {
        setItems((cur) => [...cur, ...nextItems])
      } else {
        setItems(nextItems)
      }
      if (page.sessionId) {
        setResolvedSessionId(page.sessionId)
      }
      setTotal(page.total || 0)
      setScopedTotal(page.scopedTotal || 0)
      setHasMore(Boolean(page.hasMore))
    } catch {
      if (seq !== reqSeq) return
    } finally {
      if (seq === reqSeq) setLoading(false)
    }
  }

  // 会话 ID、搜索词、状态或事件筛选变化时自动拉取。
  createEffect(() => {
    void hostSessionId()
    void query()
    void filterStatus()
    void filterEvent()
    void fetchRuns({ append: false })
  })

  onEvent("hooks.runsUpdated", (p: any) => {
    const evSid = String(p?.sessionId || "").trim()
    const curSid = normalizedHostSessionId() || resolvedSessionId()
    if (!evSid || !curSid || evSid === curSid) {
      void fetchRuns({ append: false })
    }
  })

  const toggleExpand = (id: string) => {
    setExpanded((cur) => ({ ...cur, [id]: !cur[id] }))
  }

  const handleCopyCommand = async (id: string, text: string) => {
    try {
      await PlumeHost.copyText(text)
    } catch {
      try {
        await PlumeHost.rpc("hooks.copy", { text })
      } catch {
        return
      }
    }
    setCopiedId(id)
    setTimeout(() => {
      if (copiedId() === id) setCopiedId("")
    }, 1500)
  }

  return (
    <Column
      key="hooks-runs-modal-shell"
      style={{ width: "100%", height: "100%", padding: 20, gap: 12 }}
    >
      {/* 顶栏 */}
      <Row style={{ width: "100%", alignItems: "center", gap: 8 }}>
        <PlumeIcon name="history" size={16} tone="muted" />
        <Text style={{ fontSize: 16, fontWeight: 600, color: () => th().ink }}>
          {() => copy().runsModalTitle}
        </Text>
        <PlumeBadge text={() => `${total()} / ${scopedTotal()}`} tone="neutral" />
        <Spacer />
        <PlumeIconButton
          key="hooks-runs-refresh"
          icon="refresh-cw"
          label={() => copy().refresh}
          tooltip={() => copy().refresh}
          tone="muted"
          size={28}
          iconSize={13}
          disabled={() => loading()}
          onClick={() => void fetchRuns({ append: false })}
        />
        <PlumeIconButton
          key="hooks-runs-x"
          icon="x"
          label={() => copy().close}
          tone="muted"
          size={28}
          iconSize={14}
          onClick={() => PlumeHost.closeModal()}
        />
      </Row>

      {/* 搜索 + 7 状态筛选 + 10 事件筛选 */}
      <Column style={{ width: "100%", gap: 8 }}>
        <Row style={{ width: "100%", alignItems: "center", gap: 6 }}>
          <Box style={{ flexGrow: 1, minWidth: 0 }}>
            <PlumeTextField
              key="hooks-runs-search"
              value={() => query()}
              onChange={(v: string) => setQuery(v)}
              prefixIcon="search"
              placeholder={() => copy().runsSearchPlaceholder}
              label={() => copy().runsSearchPlaceholder}
              focusAccent
            />
          </Box>
          <Show when={query() !== ""}>
            <PlumeIconButton
              key="hooks-runs-clear"
              icon="x"
              label={() => copy().runsClearSearch}
              tooltip={() => copy().runsClearSearch}
              tone="muted"
              size={28}
              iconSize={13}
              onClick={() => setQuery("")}
            />
          </Show>
        </Row>

        {/* 7 个状态筛选胶囊 */}
        <Row style={{ width: "100%", flexWrap: "wrap", gap: 4, alignItems: "center" }}>
          <Box
            key="hooks-runs-st-all"
            onClick={() => setFilterStatus("")}
            style={{
              height: 24,
              paddingLeft: 9,
              paddingRight: 9,
              borderRadius: 999,
              borderWidth: 1,
              borderColor: () => (filterStatus() === "" ? th().accent : th().line),
              background: () => (filterStatus() === "" ? th().accentDim : th().settingsCard),
              alignItems: "center",
              justifyContent: "center",
            }}
          >
            <Text style={{ fontSize: 11.5, fontWeight: 500, color: () => (filterStatus() === "" ? th().accent : th().inkMuted) }}>
              {() => copy().runsAllStatuses}
            </Text>
          </Box>
          <For each={ALL_RUN_STATUSES} key={(st) => st}>
            {(st) => {
              const active = () => filterStatus() === st
              return (
                <Box
                  key={`hooks-runs-st-${st}`}
                  onClick={() => setFilterStatus(st)}
                  style={{
                    height: 24,
                    paddingLeft: 9,
                    paddingRight: 9,
                    borderRadius: 999,
                    borderWidth: 1,
                    borderColor: () => (active() ? th().accent : th().line),
                    background: () => (active() ? th().accentDim : th().settingsCard),
                    alignItems: "center",
                    justifyContent: "center",
                  }}
                >
                  <Text style={{ fontSize: 11.5, fontWeight: 500, color: () => (active() ? th().accent : th().inkMuted) }}>
                    {() => copy().statusLabels[st]}
                  </Text>
                </Box>
              )
            }}
          </For>
        </Row>

        {/* 10 个事件筛选胶囊 */}
        <Row style={{ width: "100%", flexWrap: "wrap", gap: 4, alignItems: "center" }}>
          <Box
            key="hooks-runs-ev-all"
            onClick={() => setFilterEvent("")}
            style={{
              height: 22,
              paddingLeft: 8,
              paddingRight: 8,
              borderRadius: 999,
              borderWidth: 1,
              borderColor: () => (filterEvent() === "" ? th().accent : th().line),
              background: () => (filterEvent() === "" ? th().accentDim : th().settingsCard),
              alignItems: "center",
              justifyContent: "center",
            }}
          >
            <Text style={{ fontSize: 11, color: () => (filterEvent() === "" ? th().accent : th().inkMuted) }}>
              {() => copy().runsAllEvents}
            </Text>
          </Box>
          <For each={ALL_EVENTS} key={(ev) => ev}>
            {(ev) => {
              const active = () => filterEvent() === ev
              return (
                <Box
                  key={`hooks-runs-ev-${ev}`}
                  onClick={() => setFilterEvent(ev)}
                  style={{
                    height: 22,
                    paddingLeft: 8,
                    paddingRight: 8,
                    borderRadius: 999,
                    borderWidth: 1,
                    borderColor: () => (active() ? th().accent : th().line),
                    background: () => (active() ? th().accentDim : th().settingsCard),
                    alignItems: "center",
                    justifyContent: "center",
                  }}
                >
                  <Text style={{ fontFamily: "monospace", fontSize: 11, color: () => (active() ? th().accent : th().inkMuted) }}>
                    {ev}
                  </Text>
                </Box>
              )
            }}
          </For>
        </Row>
      </Column>

      {/* 空态 / 可展开运行记录列表 */}
      <Box style={{ width: "100%", flexGrow: 1, minHeight: 200 }}>
        <Show when={items().length === 0}>
          <PlumeEmptyState
            key="hooks-runs-empty"
            icon="webhook"
            title={() => copy().runsEmptyTitle}
            subtitle={() => copy().runsEmptySubtitle}
          />
        </Show>
        <Show when={items().length > 0}>
          <PlumeScrollView key="hooks-runs-scroll" topInset={2} bottomInset={4}>
            <Column style={{ width: "100%", gap: 6, paddingRight: 4 }}>
              <For each={items()} key={(rec) => rec.id}>
                {(rec) => {
                  const isOpen = () => Boolean(expanded()[rec.id])
                  const metaParts = () => {
                    const c = copy()
                    const parts = [c.runsScopeLabel(rec.scope)]
                    if (rec.hookName) parts.push(c.runsNameLabel(rec.hookName))
                    if (rec.matcher) parts.push(c.runsMatcherLabel(rec.matcher))
                    const ts = formatTimestamp(rec.timestamp)
                    if (ts) parts.push(c.runsTimeLabel(ts))
                    return parts.join(" · ")
                  }
                  return (
                    <Column
                      key={`hooks-run-row-${rec.id}`}
                      style={{
                        width: "100%",
                        borderWidth: 1,
                        borderColor: () => th().line,
                        borderRadius: () => radiusCard(th()),
                        background: () => th().settingsCard,
                        overflow: "hidden",
                      }}
                    >
                      <Row
                        key={`hooks-run-hd-${rec.id}`}
                        onClick={() => toggleExpand(rec.id)}
                        style={{
                          width: "100%",
                          paddingTop: 8,
                          paddingBottom: 8,
                          paddingLeft: 10,
                          paddingRight: 10,
                          alignItems: "center",
                          gap: 8,
                        }}
                      >
                        <PlumeIcon
                          name={() => (isOpen() ? "chevron-down" : "chevron-right")}
                          size={12}
                          tone="muted"
                        />
                        <PlumeBadge text={() => copy().statusLabels[rec.status] || rec.status} tone={statusBadgeTone(rec.status)} dot />
                        <PlumeBadge text={rec.event} tone="neutral" />
                        <Text
                          style={{
                            fontFamily: "monospace",
                            fontSize: 12,
                            color: () => th().ink,
                            flexGrow: 1,
                            minWidth: 0,
                            maxLines: 1,
                          }}
                        >
                          {rec.command}
                        </Text>
                        <Text style={{ fontFamily: "monospace", fontSize: 11, color: () => th().inkMuted }}>
                          {`exit ${rec.exitCode}`}
                        </Text>
                        <Text style={{ fontFamily: "monospace", fontSize: 11, color: () => th().inkFaint }}>
                          {formatDurationMs(rec.durationMs)}
                        </Text>
                      </Row>

                      <Show when={isOpen()}>
                        <Column
                          key={`hooks-run-det-${rec.id}`}
                          style={{
                            width: "100%",
                            paddingTop: 8,
                            paddingBottom: 10,
                            paddingLeft: 12,
                            paddingRight: 12,
                            gap: 6,
                            borderTopWidth: 1,
                            borderColor: () => th().lineSoft,
                            background: () => th().input,
                          }}
                        >
                          <Text style={{ fontSize: 11.5, color: () => th().inkFaint }}>{metaParts}</Text>

                          <Row style={{ width: "100%", alignItems: "center", gap: 6 }}>
                            <Text
                              style={{
                                fontFamily: "monospace",
                                fontSize: 12,
                                color: () => th().ink,
                                flexGrow: 1,
                                minWidth: 0,
                              }}
                            >
                              {() => `${copy().runsCommandLabel}${rec.command}`}
                            </Text>
                            <PlumeIconButton
                              key={`hooks-run-cp-${rec.id}`}
                              icon={() => (copiedId() === rec.id ? "check" : "copy")}
                              label={() => (copiedId() === rec.id ? copy().runsCopied : copy().runsCopyBtn)}
                              tooltip={() => (copiedId() === rec.id ? copy().runsCopied : copy().runsCopyBtn)}
                              tone="muted"
                              size={24}
                              iconSize={12}
                              onClick={() => void handleCopyCommand(rec.id, rec.command)}
                            />
                          </Row>

                          <Show when={Boolean((rec.summary || "").trim())}>
                            <Box
                              style={{
                                width: "100%",
                                paddingTop: 6,
                                paddingBottom: 6,
                                paddingLeft: 8,
                                paddingRight: 8,
                                borderWidth: 1,
                                borderColor: () => th().lineSoft,
                                borderRadius: () => radiusSM(th()),
                                background: () => th().settingsCard,
                              }}
                            >
                              <Text style={{ fontSize: 12, lineHeight: 1.45, color: () => th().inkMuted }}>
                                {() => `${copy().runsSummaryLabel}${(rec.summary || "").trim()}`}
                              </Text>
                            </Box>
                          </Show>

                          <Show when={Boolean((rec.error || "").trim())}>
                            <Text style={{ fontSize: 12, lineHeight: 1.45, color: () => th().danger }}>
                              {() => `${copy().runsErrorLabel}${(rec.error || "").trim()}`}
                            </Text>
                          </Show>
                        </Column>
                      </Show>
                    </Column>
                  )
                }}
              </For>

              <Show when={hasMore()}>
                <Row style={{ width: "100%", justifyContent: "center", paddingTop: 4 }}>
                  <PlumeButton
                    key="hooks-runs-more"
                    text={() => copy().runsLoadMore}
                    tone="secondary"
                    size="sm"
                    disabled={() => loading()}
                    onClick={() => void fetchRuns({ append: true })}
                  />
                </Row>
              </Show>
            </Column>
          </PlumeScrollView>
        </Show>
      </Box>

      {/* 底栏 */}
      <Row style={{ width: "100%", alignItems: "center", gap: 8 }}>
        <Text style={{ fontSize: 11.5, color: () => th().inkFaint, flexGrow: 1, minWidth: 0 }}>
          {() => copy().runsFooterNote}
        </Text>
        <PlumeButton
          key="hooks-runs-close"
          text={() => copy().close}
          tone="secondary"
          size="md"
          onClick={() => PlumeHost.closeModal()}
        />
      </Row>
    </Column>
  )
}
