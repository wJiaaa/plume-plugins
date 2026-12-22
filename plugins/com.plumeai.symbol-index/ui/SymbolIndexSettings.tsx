import { Box, Column, Row, Text, Spacer, Show, For, createSignal, createMemo, onCleanup } from "mygo/ui"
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
  radiusSM,
  radiusXS,
  withAlpha,
  type ThemeTokens,
} from "./theme"

const VIEW_CACHE_KEY = "symbol-index:settings"
const SEARCH_DEBOUNCE_MS = 180
const MAX_LEGEND_LANGS = 8

interface CachedViewState {
  projects: ProjectChoice[]
  workspaceRoot: string
  workspaceName: string
  stats: IndexStats | null
  maxSymbols: number
  supportedLanguages: number
}

interface LangSegment {
  id: string
  label: string
  count: number
}

function sortedLanguageSegments(stats: IndexStats | null): LangSegment[] {
  if (!stats || !stats.byLanguage) return []
  const items: LangSegment[] = []
  for (const [id, count] of Object.entries(stats.byLanguage)) {
    if (count > 0) {
      items.push({ id, label: langDisplayName(id), count })
    }
  }
  items.sort((a, b) => (b.count !== a.count ? b.count - a.count : a.id.localeCompare(b.id)))
  return items
}

export default function SymbolIndexSettings() {
  const [hostLocale] = useSignal<string>("locale")
  const [themeSig] = useSignal<ThemeTokens>("theme")
  const th = () => themeSig() || defaultTheme
  const copy = createMemo(() => copyForLocale(hostLocale()))

  const cached = PlumeHost.loadViewCache(VIEW_CACHE_KEY) as CachedViewState | null

  const [projects, setProjects] = createSignal<ProjectChoice[]>(cached?.projects || [])
  const [workspaceRoot, setWorkspaceRoot] = createSignal<string>(cached?.workspaceRoot || "")
  const [workspaceName, setWorkspaceName] = createSignal<string>(cached?.workspaceName || "")
  const [stats, setStats] = createSignal<IndexStats | null>(cached?.stats || null)
  const [maxSymbols, setMaxSymbols] = createSignal<number>(cached?.maxSymbols || 40000)
  const [supportedLanguages, setSupportedLanguages] = createSignal<number>(cached?.supportedLanguages || 20)
  const [bootstrapped, setBootstrapped] = createSignal<boolean>(Boolean(cached))

  const [rebuilding, setRebuilding] = createSignal<boolean>(false)
  const [errText, setErrText] = createSignal<string>("")

  const [query, setQuery] = createSignal<string>("")
  const [searching, setSearching] = createSignal<boolean>(false)
  const [tooShort, setTooShort] = createSignal<boolean>(false)
  const [hasSearched, setHasSearched] = createSignal<boolean>(false)
  const [lastSearchedQuery, setLastSearchedQuery] = createSignal<string>("")
  const [hits, setHits] = createSignal<SearchHit[]>([])
  const [totalMatches, setTotalMatches] = createSignal<number>(0)

  let statsSeq = 0
  let searchSeq = 0
  let debounceTimer: ReturnType<typeof setTimeout> | null = null

  const persistCache = () => {
    const next: CachedViewState = {
      projects: projects(),
      workspaceRoot: workspaceRoot(),
      workspaceName: workspaceName(),
      stats: stats(),
      maxSymbols: maxSymbols(),
      supportedLanguages: supportedLanguages(),
    }
    PlumeHost.saveViewCache(VIEW_CACHE_KEY, next)
  }

  const clearPendingDebounce = () => {
    if (debounceTimer !== null) {
      clearTimeout(debounceTimer)
      debounceTimer = null
    }
  }

  const resetSearchState = () => {
    clearPendingDebounce()
    searchSeq++
    setSearching(false)
    setTooShort(false)
    setHasSearched(false)
    setLastSearchedQuery("")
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
      setProjects(Array.isArray(res?.projects) ? res.projects : [])
      setWorkspaceRoot(res?.workspaceRoot || "")
      setWorkspaceName(res?.workspaceName || "")
      setStats(res?.stats || null)
      if (res?.maxSymbols && res.maxSymbols > 0) setMaxSymbols(res.maxSymbols)
      if (res?.supportedLanguages && res.supportedLanguages > 0) setSupportedLanguages(res.supportedLanguages)
      setBootstrapped(true)
      setErrText("")
      persistCache()
    } catch (e: any) {
      if (seq !== statsSeq) return
      setBootstrapped(true)
      setErrText(String(e?.message ?? e))
    }
  }

  const bootTimer = setTimeout(() => {
    void runBootstrap(workspaceRoot())
  }, 0)

  onCleanup(() => {
    clearTimeout(bootTimer)
    clearPendingDebounce()
    statsSeq++
    searchSeq++
  })

  const handleSelectWorkspace = (nextRoot: string) => {
    const trimmed = (nextRoot || "").trim()
    if (!trimmed || trimmed === workspaceRoot()) return
    const matched = projects().find((p) => p.rootPath === trimmed)
    setWorkspaceRoot(trimmed)
    setWorkspaceName(matched ? matched.name : trimmed)
    setStats(null)
    setErrText("")
    resetSearchState()
    setQuery("")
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
        setErrText(String(e?.message ?? e))
      }
    })()
  }

  const handleRebuild = async () => {
    const root = workspaceRoot()
    if (!root || rebuilding()) return
    setRebuilding(true)
    setErrText("")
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
      if (curQ.length >= 2) {
        void executeSearch(curQ)
      }
    } catch (e: any) {
      if (seq !== statsSeq) return
      setErrText(String(e?.message ?? e))
    } finally {
      setRebuilding(false)
    }
  }

  const executeSearch = async (rawQuery: string) => {
    const root = workspaceRoot()
    const q = (rawQuery || "").trim()
    if (!root || q === "") {
      resetSearchState()
      return
    }
    if ([...q].length < 2) {
      clearPendingDebounce()
      searchSeq++
      setSearching(false)
      setTooShort(true)
      setHasSearched(false)
      setHits([])
      setTotalMatches(0)
      return
    }

    const seq = ++searchSeq
    setTooShort(false)
    setSearching(true)
    setErrText("")
    try {
      const res = (await PlumeHost.rpc("symbols.search", {
        workspaceRoot: root,
        query: q,
        limit: 30,
      })) as SearchResponse
      if (seq !== searchSeq) return
      if (res?.tooShort) {
        setTooShort(true)
        setHasSearched(false)
        setHits([])
        setTotalMatches(0)
        return
      }
      setTooShort(false)
      setHasSearched(true)
      setLastSearchedQuery(q)
      setHits(Array.isArray(res?.hits) ? res.hits : [])
      setTotalMatches(res?.totalMatches || 0)
      if (res?.stats) {
        setStats(res.stats)
        persistCache()
      }
    } catch (e: any) {
      if (seq !== searchSeq) return
      setErrText(String(e?.message ?? e))
    } finally {
      if (seq === searchSeq) {
        setSearching(false)
      }
    }
  }

  const handleQueryChange = (next: string) => {
    setQuery(next)
    clearPendingDebounce()
    const trimmed = (next || "").trim()
    if (trimmed === "") {
      resetSearchState()
      return
    }
    if ([...trimmed].length < 2) {
      searchSeq++
      setSearching(false)
      setTooShort(true)
      setHasSearched(false)
      setHits([])
      setTotalMatches(0)
      return
    }
    setTooShort(false)
    debounceTimer = setTimeout(() => {
      debounceTimer = null
      void executeSearch(trimmed)
    }, SEARCH_DEBOUNCE_MS)
  }

  const handleSearchSubmit = (val: string) => {
    clearPendingDebounce()
    void executeSearch(val)
  }

  const handleClearSearch = () => {
    setQuery("")
    resetSearchState()
  }

  const handleOpenHit = async (hit: SearchHit) => {
    const root = workspaceRoot()
    if (!root || !hit?.symbol?.file) return
    setErrText("")
    try {
      await PlumeHost.rpcWithGesture("symbols.openFile", {
        workspaceRoot: root,
        file: hit.symbol.file,
        line: hit.symbol.line || 1,
      })
    } catch (e: any) {
      setErrText(String(e?.message ?? e))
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
  const legendKeys = createMemo(() => langSegments().slice(0, MAX_LEGEND_LANGS).map((seg) => seg.id))

  const hitKeys = createMemo(() =>
    hits().map((h, idx) => `${idx}:${h.symbol.kind}:${h.symbol.file}:${h.symbol.line}:${h.symbol.container || ""}:${h.symbol.name}`),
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

  const cacheSubtext = createMemo(() => {
    const st = stats()
    if (!st) return copy().cacheColdHint
    const ms = Math.round((st.buildDuration || 0) / 1_000_000)
    const parts: string[] = [copy().durationLabel(ms)]
    const skipped = copy().skippedSummary(st.skippedLarge || 0, st.skippedBinary || 0)
    if (skipped) parts.push(skipped)
    return parts.join(" · ")
  })

  return (
    <Column style={{ width: "fill", gap: 16 }}>
      <Row style={{ width: "fill", gap: 10, align: "center" }}>
        <Box
          style={{
            width: 30,
            height: 30,
            align: "center",
            justify: "center",
            noShrink: true,
            radius: () => radiusSM(th()),
            background: () => withAlpha(th().accent, 0.12),
          }}
        >
          <PlumeIcon name="braces" size={16} tone="accent" />
        </Box>
        <Column style={{ grow: 1, minWidth: 0, gap: 2 }}>
          <Text style={{ fontSize: 15, fontWeight: "semibold", color: () => th().ink }}>
            {() => copy().title}
          </Text>
          <Text style={{ fontSize: 12.5, color: () => th().inkMuted }}>
            {() => copy().subtitle}
          </Text>
        </Column>
      </Row>

      <Show when={() => errText() !== ""}>
        <PlumeCallout tone="danger" text={() => errText()} />
      </Show>

      <Show when={() => bootstrapped() && workspaceRoot() === ""}>
        <PlumeCallout tone="info" icon="folder" text={() => copy().noWorkspaceHint} />
      </Show>

      <Show when={() => workspaceRoot() !== ""}>
        <PlumeCard key="sym-main-card" variant="settings" flush dividers style={{ width: "fill" }}>
          <Row
            style={{
              width: "fill",
              padding: [12, 16, 12, 16],
              align: "center",
              gap: 10,
              wrap: true,
            }}
          >
            <Show when={() => projects().length > 1}>
              <Row style={{ grow: 1, minWidth: 0, align: "center", gap: 10 }}>
                <PlumeSelect
                  key="sym-ws-select"
                  label={() => copy().workspaceLabel}
                  value={() => workspaceRoot()}
                  options={() => projectOptionsJson()}
                  width={210}
                  menuWidth={260}
                  onChange={handleSelectWorkspace}
                />
                <Text
                  style={{
                    grow: 1,
                    minWidth: 0,
                    font: "monospace",
                    fontSize: 11.5,
                    color: () => th().inkFaint,
                    singleLine: true,
                    ellipsis: "...",
                  }}
                >
                  {() => workspaceRoot()}
                </Text>
              </Row>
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
                    ellipsis: "...",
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
              tone="secondary"
              size="sm"
              disabled={() => rebuilding() || workspaceRoot() === ""}
              onClick={() => {
                void handleRebuild()
              }}
            />
          </Row>

          <Row
            style={{
              width: "fill",
              padding: [14, 16, 14, 16],
              gap: 16,
              wrap: true,
            }}
          >
            <Column style={{ grow: 1, minWidth: 110, gap: 4 }}>
              <Text style={{ fontSize: 11.5, color: () => th().inkMuted }}>
                {() => copy().statFiles}
              </Text>
              <Text
                style={{
                  font: "monospace",
                  fontSize: 18,
                  fontWeight: "semibold",
                  color: () => (stats() ? th().ink : th().inkFaint),
                  singleLine: true,
                }}
              >
                {() => (stats() ? (stats()!.fileCount || 0).toLocaleString() : "-")}
              </Text>
            </Column>

            <Column style={{ grow: 1, minWidth: 130, gap: 4 }}>
              <Text style={{ fontSize: 11.5, color: () => th().inkMuted }}>
                {() => copy().statSymbols}
              </Text>
              <Row style={{ align: "end", gap: 4 }}>
                <Text
                  style={{
                    font: "monospace",
                    fontSize: 18,
                    fontWeight: "semibold",
                    color: () => (stats() ? th().ink : th().inkFaint),
                    singleLine: true,
                  }}
                >
                  {() => (stats() ? (stats()!.symbolCount || 0).toLocaleString() : "-")}
                </Text>
                <Text
                  style={{
                    font: "monospace",
                    fontSize: 11.5,
                    color: () => th().inkFaint,
                    singleLine: true,
                  }}
                >
                  {() => `/ ${maxSymbols().toLocaleString()}`}
                </Text>
              </Row>
            </Column>

            <Column style={{ grow: 2, minWidth: 180, gap: 4 }}>
              <Text style={{ fontSize: 11.5, color: () => th().inkMuted }}>
                {() => copy().statCache}
              </Text>
              <Row style={{ align: "center", gap: 6 }}>
                <Box
                  style={{
                    width: 7,
                    height: 7,
                    radius: 4,
                    noShrink: true,
                    background: cacheStatusColor,
                  }}
                />
                <Text
                  style={{
                    fontSize: 13,
                    fontWeight: "medium",
                    color: () => (stats() ? th().ink : th().inkMuted),
                    singleLine: true,
                  }}
                >
                  {() => cacheStatusText()}
                </Text>
              </Row>
              <Text style={{ fontSize: 11, color: () => th().inkFaint, singleLine: true, ellipsis: "..." }}>
                {() => cacheSubtext()}
              </Text>
            </Column>
          </Row>

          <Show when={() => langSegments().length > 0}>
            <Column style={{ width: "fill", padding: [12, 16, 14, 16], gap: 10 }}>
              <Row style={{ width: "fill", align: "center", gap: 8 }}>
                <Text style={{ fontSize: 12, fontWeight: "medium", color: () => th().inkMuted }}>
                  {() => copy().languagesTitle}
                </Text>
                <Spacer />
                <Text style={{ font: "monospace", fontSize: 11, color: () => th().inkFaint }}>
                  {() => copy().languagesSummary(langSegments().length, supportedLanguages())}
                </Text>
              </Row>

              <Row
                style={{
                  width: "fill",
                  height: 8,
                  radius: 4,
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
                          height: 8,
                          background: () => langColor(langId, th()),
                        }}
                      />
                    )
                  }}
                </For>
              </Row>

              <Row style={{ width: "fill", gap: 12, wrap: true }}>
                <For each={legendKeys()}>
                  {(langId: string) => {
                    const seg = () => langSegmentMap()[langId]
                    return (
                      <Row key={`sym-leg-${langId}`} style={{ align: "center", gap: 5, noShrink: true }}>
                        <Box
                          style={{
                            width: 7,
                            height: 7,
                            radius: 4,
                            noShrink: true,
                            background: () => langColor(langId, th()),
                          }}
                        />
                        <Text style={{ fontSize: 11.5, color: () => th().inkMuted, singleLine: true }}>
                          {() => seg()?.label || langId}
                        </Text>
                        <Text style={{ font: "monospace", fontSize: 11, color: () => th().inkFaint, singleLine: true }}>
                          {() => (seg()?.count || 0).toLocaleString()}
                        </Text>
                      </Row>
                    )
                  }}
                </For>
              </Row>
            </Column>
          </Show>

          <Column style={{ width: "fill", padding: [12, 16, 14, 16], gap: 10 }}>
            <PlumeTextField
              key="sym-search-input"
              label={() => copy().searchLabel}
              value={() => query()}
              placeholder={() => copy().searchPlaceholder}
              prefixIcon="search"
              clearable
              onChange={handleQueryChange}
              onSubmit={handleSearchSubmit}
              onClear={handleClearSearch}
              onEscape={handleClearSearch}
            />

            <Show when={() => tooShort()}>
              <Text style={{ fontSize: 11.5, color: () => th().warning }}>
                {() => copy().searchTooShort}
              </Text>
            </Show>

            <Show when={() => searching()}>
              <Text style={{ fontSize: 11.5, color: () => th().inkFaint }}>
                {() => copy().searching}
              </Text>
            </Show>

            <Show when={() => !searching() && hasSearched() && hits().length === 0}>
              <Text style={{ fontSize: 12, color: () => th().inkMuted }}>
                {() => copy().searchNoResults(lastSearchedQuery())}
              </Text>
            </Show>

            <Show when={() => !searching() && hits().length > 0}>
              <Column style={{ width: "fill", gap: 6 }}>
                <Text style={{ fontSize: 11.5, color: () => th().inkFaint }}>
                  {() => copy().searchSummary(hits().length, totalMatches())}
                </Text>

                <Column style={{ width: "fill", gap: 2 }}>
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
                            padding: [7, 10, 7, 10],
                            gap: 8,
                            align: "center",
                            cursor: "pointer",
                            radius: () => radiusXS(th()),
                            background: "transparent",
                            hover: () => ({
                              background: withAlpha(th().cardHover, 0.72),
                            }),
                            pressed: () => ({
                              background: withAlpha(th().elevated, 0.8),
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
                              noShrink: true,
                            }}
                          >
                            {fullName}
                          </Text>
                          <Spacer />
                          <Text
                            style={{
                              font: "monospace",
                              fontSize: 11.5,
                              color: () => th().inkFaint,
                              singleLine: true,
                              ellipsis: "...",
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
      </Show>

      <Show when={() => Boolean(stats()?.truncated)}>
        <PlumeCallout
          tone="warning"
          title={() => copy().truncatedTitle}
          text={() => copy().truncatedDetail(maxSymbols())}
        />
      </Show>
    </Column>
  )
}
