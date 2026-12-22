import { Box, Column, Row, Text, Spacer, Show, For, createSignal, createMemo, createEffect, onCleanup } from "mygo/ui"
import {
  PlumeHost,
  PlumeCard,
  PlumeButton,
  PlumeBadge,
  PlumeCallout,
  PlumeIcon,
  PlumeSelect,
  PlumeTextField,
  useSignal,
} from "mygo/go"
import {
  copyForLocale,
  type BootstrapResult,
  type IndexStats,
  type ProjectChoice,
  type SearchHit,
  type SearchResponse,
} from "./i18n"
import {
  defaultTheme,
  kindTone,
  langColor,
  langDisplayName,
  radiusBtn,
  withAlpha,
  type ThemeTokens,
} from "./theme"

const VIEW_CACHE_KEY = "symbol-index:settings"
const DEFAULT_SEARCH_LIMIT = 50
const COLD_SEARCH_COALESCE_MS = 80

interface CachedViewState {
  projects: ProjectChoice[]
  workspaceRoot: string
  workspaceName: string
  selectedOverride: string
  stats: IndexStats | null
  maxSymbols: number
}

interface LangSegment {
  id: string
  label: string
  count: number
  pct: string
}

function sortedLanguageSegments(stats: IndexStats | null): LangSegment[] {
  if (!stats || !stats.byLanguage) return []
  let total = 0
  const raw: { id: string; count: number }[] = []
  for (const [id, count] of Object.entries(stats.byLanguage)) {
    if (count > 0) {
      raw.push({ id, count })
      total += count
    }
  }
  if (total === 0) return []
  raw.sort((a, b) => (b.count !== a.count ? b.count - a.count : a.id.localeCompare(b.id)))
  return raw.map((item) => ({
    id: item.id,
    label: langDisplayName(item.id),
    count: item.count,
    pct: ((item.count * 100) / total).toFixed(1),
  }))
}

export default function SymbolIndexSettings() {
  const [hostLocale] = useSignal<string>("locale")
  const [hostSessionId] = useSignal<string>("sessionId")
  const [themeSig] = useSignal<ThemeTokens>("theme")
  const th = () => themeSig() || defaultTheme
  const copy = createMemo(() => copyForLocale(hostLocale()))

  const cached = PlumeHost.loadViewCache(VIEW_CACHE_KEY) as CachedViewState | null

  const [projects, setProjects] = createSignal<ProjectChoice[]>(cached?.projects || [])
  const [workspaceRoot, setWorkspaceRoot] = createSignal<string>(cached?.workspaceRoot || "")
  const [workspaceName, setWorkspaceName] = createSignal<string>(cached?.workspaceName || "")
  const [selectedOverride, setSelectedOverride] = createSignal<string>(cached?.selectedOverride || "")
  const [stats, setStats] = createSignal<IndexStats | null>(cached?.stats || null)
  const [maxSymbols, setMaxSymbols] = createSignal<number>(cached?.maxSymbols || 40000)
  const [bootstrapped, setBootstrapped] = createSignal<boolean>(Boolean(cached))

  const [rebuilding, setRebuilding] = createSignal<boolean>(false)
  const [statsError, setStatsError] = createSignal<string>("")

  const [query, setQuery] = createSignal<string>("")
  const [tooShort, setTooShort] = createSignal<boolean>(false)
  const [searchError, setSearchError] = createSignal<string>("")
  const [hasResult, setHasResult] = createSignal<boolean>(false)
  const [hits, setHits] = createSignal<SearchHit[]>([])
  const [totalMatches, setTotalMatches] = createSignal<number>(0)

  let statsSeq = 0
  let searchSeq = 0
  let searchTimer: ReturnType<typeof setTimeout> | null = null
  let lastSyncedSessionId = ""

  const persistCache = () => {
    const next: CachedViewState = {
      projects: projects(),
      workspaceRoot: workspaceRoot(),
      workspaceName: workspaceName(),
      selectedOverride: selectedOverride(),
      stats: stats(),
      maxSymbols: maxSymbols(),
    }
    PlumeHost.saveViewCache(VIEW_CACHE_KEY, next)
  }

  const clearPendingSearch = () => {
    if (searchTimer !== null) {
      clearTimeout(searchTimer)
      searchTimer = null
    }
  }

  const clearSearchResults = () => {
    clearPendingSearch()
    searchSeq++
    setTooShort(false)
    setSearchError("")
    setHasResult(false)
    setHits([])
    setTotalMatches(0)
  }

  const runBootstrap = async (preferredRoot?: string) => {
    const seq = ++statsSeq
    try {
      const res = (await PlumeHost.rpc("symbols.bootstrap", {
        workspaceRoot: preferredRoot || "",
      })) as BootstrapResult
      if (seq !== statsSeq) return
      const prevRoot = workspaceRoot()
      const nextRoot = res?.workspaceRoot || ""
      setProjects(Array.isArray(res?.projects) ? res.projects : [])
      setWorkspaceRoot(nextRoot)
      setWorkspaceName(res?.workspaceName || "")
      setStats(res?.stats || null)
      if (res?.maxSymbols && res.maxSymbols > 0) setMaxSymbols(res.maxSymbols)
      setBootstrapped(true)
      setStatsError("")
      if (prevRoot && nextRoot && prevRoot !== nextRoot) {
        clearSearchResults()
      }
      persistCache()
    } catch (e: any) {
      if (seq !== statsSeq) return
      setBootstrapped(true)
      setStatsError(String(e?.message ?? e))
    }
  }

  const bootTimer = setTimeout(() => {
    lastSyncedSessionId = hostSessionId() || ""
    void runBootstrap(selectedOverride())
  }, 0)

  createEffect(() => {
    const sid = hostSessionId() || ""
    if (!bootstrapped()) return
    if (sid === lastSyncedSessionId) return
    lastSyncedSessionId = sid
    if (selectedOverride() === "") {
      void runBootstrap("")
    }
  })

  onCleanup(() => {
    clearTimeout(bootTimer)
    clearPendingSearch()
    statsSeq++
    searchSeq++
  })

  const handleSelectWorkspace = (nextRoot: string) => {
    const trimmed = (nextRoot || "").trim()
    if (!trimmed || trimmed === workspaceRoot()) return
    const matched = projects().find((p) => p.rootPath === trimmed)
    setSelectedOverride(trimmed)
    setWorkspaceRoot(trimmed)
    setWorkspaceName(matched ? matched.name : trimmed)
    setStats(null)
    setStatsError("")
    setRebuilding(false)
    clearSearchResults()
    persistCache()

    const seq = ++statsSeq
    void (async () => {
      try {
        const res = (await PlumeHost.rpc("symbols.stats", {
          workspaceRoot: trimmed,
        })) as { stats?: IndexStats | null }
        if (seq !== statsSeq) return
        setStats(res?.stats || null)
        persistCache()
      } catch (e: any) {
        if (seq !== statsSeq) return
        setStatsError(String(e?.message ?? e))
      }
    })()
  }

  const executeSearch = async (rawQuery: string) => {
    const root = workspaceRoot()
    const trimmed = (rawQuery || "").trim()
    clearPendingSearch()
    const seq = ++searchSeq
    setSearchError("")

    if (trimmed === "") {
      setTooShort(false)
      setHasResult(false)
      setHits([])
      setTotalMatches(0)
      return
    }
    if ([...trimmed].length < 2) {
      setTooShort(true)
      setHasResult(false)
      setHits([])
      setTotalMatches(0)
      return
    }
    setTooShort(false)
    if (!root) {
      setSearchError(copy().noWorkspaceHint)
      return
    }

    try {
      const res = (await PlumeHost.rpc("symbols.search", {
        workspaceRoot: root,
        query: trimmed,
        limit: DEFAULT_SEARCH_LIMIT,
      })) as SearchResponse
      if (seq !== searchSeq) return
      if (res?.tooShort) {
        setTooShort(true)
        setHasResult(false)
        setHits([])
        setTotalMatches(0)
        return
      }
      setTooShort(false)
      setSearchError("")
      setHasResult(true)
      setHits(Array.isArray(res?.hits) ? res.hits : [])
      setTotalMatches(res?.totalMatches || 0)
      if (res?.stats && (res.stats.workspaceRoot || res.stats.fileCount > 0 || res.stats.symbolCount > 0)) {
        setStats(res.stats)
        persistCache()
      }
    } catch (e: any) {
      if (seq !== searchSeq) return
      setHasResult(false)
      setSearchError(String(e?.message ?? e))
    }
  }

  const handleRebuild = async () => {
    const root = workspaceRoot()
    if (!root || rebuilding()) return
    setRebuilding(true)
    setStatsError("")
    const seq = ++statsSeq
    try {
      const res = (await PlumeHost.rpc("symbols.rebuild", {
        workspaceRoot: root,
      })) as { stats?: IndexStats | null }
      if (seq !== statsSeq) return
      if (res?.stats) {
        setStats(res.stats)
        persistCache()
      }
      const curQ = query().trim()
      if ([...curQ].length >= 2) {
        void executeSearch(curQ)
      }
    } catch (e: any) {
      if (seq !== statsSeq) return
      setStatsError(String(e?.message ?? e))
    } finally {
      if (seq === statsSeq) {
        setRebuilding(false)
      }
    }
  }

  const handleQueryChange = (next: string) => {
    setQuery(next)
    clearPendingSearch()
    const trimmed = (next || "").trim()
    if (trimmed === "" || [...trimmed].length < 2) {
      void executeSearch(next)
      return
    }
    if (stats() !== null) {
      void executeSearch(next)
      return
    }
    setTooShort(false)
    setSearchError("")
    searchTimer = setTimeout(() => {
      searchTimer = null
      void executeSearch(next)
    }, COLD_SEARCH_COALESCE_MS)
  }

  const handleSearchSubmit = (val: string) => {
    void executeSearch(val)
  }

  const handleClearSearch = () => {
    setQuery("")
    clearSearchResults()
  }

  const handleOpenHit = async (hit: SearchHit) => {
    const root = workspaceRoot()
    if (!root || !hit?.symbol?.file) return
    setSearchError("")
    try {
      await PlumeHost.rpcWithGesture("symbols.openFile", {
        workspaceRoot: root,
        file: hit.symbol.file,
        line: hit.symbol.line || 1,
      })
    } catch (e: any) {
      setSearchError(String(e?.message ?? e))
    }
  }

  const projectOptionsJson = createMemo(() =>
    JSON.stringify(
      projects().map((p) => ({
        id: p.rootPath,
        label: p.name,
      })),
    ),
  )

  const langSegments = createMemo(() => sortedLanguageSegments(stats()))
  const langSegmentKeys = createMemo(() => langSegments().map((seg) => seg.id))
  const langSegmentMap = createMemo(() => {
    const m: Record<string, LangSegment> = {}
    for (const seg of langSegments()) m[seg.id] = seg
    return m
  })

  const hitKeys = createMemo(() =>
    hits().map(
      (h, idx) =>
        `${idx}:${h.symbol.kind}:${h.symbol.file}:${h.symbol.line}:${h.symbol.container || ""}:${h.symbol.name}`,
    ),
  )
  const hitByKey = createMemo(() => {
    const m: Record<string, SearchHit> = {}
    const list = hits()
    for (let i = 0; i < list.length; i++) {
      const h = list[i]
      m[`${i}:${h.symbol.kind}:${h.symbol.file}:${h.symbol.line}:${h.symbol.container || ""}:${h.symbol.name}`] = h
    }
    return m
  })

  const cacheStatusText = createMemo(() => {
    const st = stats()
    if (!st) return copy().cacheCold
    return st.cacheHit ? copy().cacheReady : copy().cacheBuilt
  })

  const cacheStatusColor = () => {
    const st = stats()
    if (!st) return th().inkFaint
    return st.cacheHit ? th().ok : th().accent
  }

  return (
    <Column style={{ width: "fill", gap: 20 }}>
      <Show when={() => statsError() !== ""}>
        <PlumeCallout tone="danger" text={() => statsError()} />
      </Show>

      <Show when={() => bootstrapped() && workspaceRoot() === ""}>
        <PlumeCallout tone="info" icon="folder" text={() => copy().noWorkspaceHint} />
      </Show>

      <Show when={() => Boolean(stats()?.truncated)}>
        <PlumeCallout
          tone="warning"
          title={() => copy().truncatedTitle}
          text={() => copy().truncatedDetail(maxSymbols())}
        />
      </Show>

      <Show when={() => workspaceRoot() !== ""}>
        <Column style={{ width: "fill", gap: 8 }}>
          <Text
            style={{
              fontSize: 11.5,
              fontWeight: "medium",
              letterSpacing: 0.32,
              color: () => th().inkMuted,
              padding: [0, 4, 0, 4],
            }}
          >
            {() => copy().sectionTitle}
          </Text>

          <PlumeCard key="sym-stats-card" variant="settings" flush style={{ width: "fill" }}>
            <Row
              style={{
                width: "fill",
                padding: [12, 16, 12, 16],
                align: "center",
                gapX: 12,
                gapY: 8,
                wrap: true,
              }}
            >
              <Show when={() => projects().length > 1}>
                <PlumeSelect
                  key="sym-ws-select"
                  label={() => copy().workspaceLabel}
                  value={() => workspaceRoot()}
                  options={() => projectOptionsJson()}
                  width={240}
                  menuWidth={260}
                  onChange={handleSelectWorkspace}
                />
                <Spacer />
              </Show>

              <Show when={() => projects().length <= 1}>
                <Row style={{ grow: 1, minWidth: 0, align: "center", gap: 6 }}>
                  <PlumeIcon name="folder" size={14} tone="muted" />
                  <Text
                    style={{
                      fontSize: 13,
                      fontWeight: "medium",
                      color: () => th().ink,
                      singleLine: true,
                      noShrink: true,
                    }}
                  >
                    {() => workspaceName() || workspaceRoot()}
                  </Text>
                  <Text
                    style={{
                      grow: 1,
                      minWidth: 0,
                      font: "monospace",
                      fontSize: 11.5,
                      color: () => th().inkFaint,
                      singleLine: true,
                      ellipsis: "…",
                    }}
                  >
                    {() => workspaceRoot()}
                  </Text>
                </Row>
              </Show>

              <PlumeButton
                key="sym-rebuild-btn"
                text={() => (rebuilding() ? copy().rebuilding : copy().rebuild)}
                icon="refresh"
                tone="outline"
                size="md"
                disabled={() => rebuilding() || workspaceRoot() === ""}
                onClick={() => {
                  void handleRebuild()
                }}
              />
            </Row>

            <Row
              style={{
                width: "fill",
                padding: [12, 16, 12, 16],
                gapX: 16,
                gapY: 10,
                wrap: true,
                borderWidth: [1, 0, 0, 0],
                borderColor: () => th().lineSoft,
              }}
            >
              <Column style={{ grow: 1, basis: 130, minWidth: 0, gap: 2 }}>
                <Text style={{ fontSize: 11.5, color: () => th().inkFaint, singleLine: true }}>
                  {() => copy().statFiles}
                </Text>
                <Text
                  style={{
                    font: "monospace",
                    fontSize: 17,
                    fontWeight: "semibold",
                    color: () => th().ink,
                    singleLine: true,
                  }}
                >
                  {() => (stats()?.fileCount || 0).toLocaleString()}
                </Text>
              </Column>

              <Column style={{ grow: 1, basis: 150, minWidth: 0, gap: 2 }}>
                <Text style={{ fontSize: 11.5, color: () => th().inkFaint, singleLine: true }}>
                  {() => copy().statSymbols}
                </Text>
                <Row style={{ align: "end", gap: 4 }}>
                  <Text
                    style={{
                      font: "monospace",
                      fontSize: 17,
                      fontWeight: "semibold",
                      color: () => th().ink,
                      singleLine: true,
                    }}
                  >
                    {() => (stats()?.symbolCount || 0).toLocaleString()}
                  </Text>
                  <Text
                    style={{
                      font: "monospace",
                      fontSize: 12,
                      color: () => th().inkFaint,
                      paddingBottom: 1,
                      singleLine: true,
                    }}
                  >
                    {() => `/ ${maxSymbols().toLocaleString()}`}
                  </Text>
                </Row>
              </Column>

              <Column style={{ grow: 1, basis: 120, minWidth: 0, gap: 2 }}>
                <Text style={{ fontSize: 11.5, color: () => th().inkFaint, singleLine: true }}>
                  {() => copy().statCache}
                </Text>
                <Row style={{ height: 22, align: "center", gap: 6 }}>
                  <Box
                    style={{
                      width: 6,
                      height: 6,
                      radius: 3,
                      noShrink: true,
                      background: cacheStatusColor,
                    }}
                  />
                  <Text
                    style={{
                      fontSize: 13,
                      fontWeight: "medium",
                      color: () => th().ink,
                      singleLine: true,
                    }}
                  >
                    {() => cacheStatusText()}
                  </Text>
                </Row>
              </Column>
            </Row>

            <Show when={() => langSegments().length > 0}>
              <Column style={{ width: "fill", padding: [0, 16, 12, 16], gap: 8 }}>
                <Row
                  style={{
                    width: "fill",
                    height: 6,
                    radius: 3,
                    overflow: "clip",
                    gap: 2,
                    background: () => th().elevated,
                  }}
                >
                  <For each={langSegmentKeys()}>
                    {(langId: string) => {
                      const seg = () => langSegmentMap()[langId]
                      return (
                        <Box
                          key={`sym-bar-${langId}`}
                          style={{
                            grow: () => seg()?.count || 1,
                            height: 6,
                            background: () => langColor(langId, th()),
                          }}
                        />
                      )
                    }}
                  </For>
                </Row>

                <Row style={{ width: "fill", gapX: 12, gapY: 4, wrap: true }}>
                  <For each={langSegmentKeys()}>
                    {(langId: string) => {
                      const seg = () => langSegmentMap()[langId]
                      return (
                        <Row key={`sym-leg-${langId}`} style={{ align: "center", gap: 4, noShrink: true }}>
                          <Box
                            style={{
                              width: 6,
                              height: 6,
                              radius: 3,
                              noShrink: true,
                              background: () => langColor(langId, th()),
                            }}
                          />
                          <Text style={{ fontSize: 11.5, color: () => th().inkMuted, singleLine: true }}>
                            {() => seg()?.label || langId}
                          </Text>
                          <Text
                            style={{
                              font: "monospace",
                              fontSize: 10.5,
                              color: () => th().inkFaint,
                              singleLine: true,
                            }}
                          >
                            {() => {
                              const cur = seg()
                              if (!cur) return "0 (0.0%)"
                              return `${cur.count.toLocaleString()} (${cur.pct}%)`
                            }}
                          </Text>
                        </Row>
                      )
                    }}
                  </For>
                </Row>
              </Column>
            </Show>

            <Column
              style={{
                width: "fill",
                padding: [10, 16, 12, 16],
                gap: 8,
                borderWidth: [1, 0, 0, 0],
                borderColor: () => th().lineSoft,
                background: () => withAlpha(th().elevated, th().dark ? 0.28 : 0.32),
              }}
            >
              <PlumeTextField
                key="sym-search-input"
                label={() => copy().searchLabel}
                value={() => query()}
                placeholder={() => copy().searchPlaceholder}
                prefixIcon="search"
                height={32}
                fontSize={13}
                clearable
                onChange={handleQueryChange}
                onSubmit={handleSearchSubmit}
                onClear={handleClearSearch}
              />

              <Show when={() => tooShort()}>
                <Text style={{ fontSize: 12, color: () => th().warning }}>
                  {() => copy().searchTooShort}
                </Text>
              </Show>

              <Show when={() => searchError() !== ""}>
                <Text style={{ fontSize: 12, color: () => th().danger }}>
                  {() => searchError()}
                </Text>
              </Show>

              <Show when={() => hasResult() && hits().length === 0}>
                <Text style={{ fontSize: 12, color: () => th().inkFaint }}>
                  {() => copy().searchNoResults}
                </Text>
              </Show>

              <Show when={() => hasResult() && hits().length > 0}>
                <Column style={{ width: "fill", gap: 6 }}>
                  <Text style={{ fontSize: 11.5, color: () => th().inkFaint }}>
                    {() => copy().searchSummary(hits().length, totalMatches())}
                  </Text>

                  <Column
                    style={{
                      width: "fill",
                      gap: 2,
                      borderWidth: 1,
                      overflow: "clip",
                      radius: () => radiusBtn(th()),
                      background: () => th().shell,
                      borderColor: () => th().lineSoft,
                    }}
                  >
                    <For each={hitKeys()}>
                      {(hk: string) => {
                        const hit = hitByKey()[hk]
                        if (!hit) return null
                        const sym = hit.symbol
                        const fullName = sym.container ? `${sym.container}.${sym.name}` : sym.name
                        const loc = `${sym.file}:${sym.line}`
                        return (
                          <Row
                            key={`sym-hit-${hk}`}
                            focusable
                            label={`${fullName} ${loc}`}
                            style={{
                              width: "fill",
                              padding: [8, 12, 8, 12],
                              gap: 8,
                              align: "center",
                              cursor: "pointer",
                              background: "transparent",
                              hover: () => ({
                                background: withAlpha(th().cardHover, 0.7),
                              }),
                              pressed: () => ({
                                background: withAlpha(th().elevated, 0.75),
                              }),
                            }}
                            onClick={() => {
                              void handleOpenHit(hit)
                            }}
                          >
                            <PlumeBadge text={sym.kind} tone={kindTone(sym.kind)} dot={false} />
                            <Text
                              style={{
                                font: "monospace",
                                fontSize: 12.5,
                                fontWeight: "medium",
                                color: () => th().ink,
                                singleLine: true,
                                ellipsis: "…",
                                shrink: 1,
                                minWidth: 40,
                              }}
                            >
                              {fullName}
                            </Text>
                            <Spacer />
                            <Text
                              style={{
                                font: "monospace",
                                fontSize: 11.5,
                                color: () => th().inkMuted,
                                singleLine: true,
                                ellipsis: "…",
                                shrink: 1,
                                minWidth: 0,
                              }}
                            >
                              {loc}
                            </Text>
                          </Row>
                        )
                      }}
                    </For>
                  </Column>
                </Column>
              </Show>
            </Column>
          </PlumeCard>
        </Column>
      </Show>
    </Column>
  )
}
