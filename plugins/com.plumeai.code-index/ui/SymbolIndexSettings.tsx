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
  lspMetaFor,
  type BootstrapResult,
  type IndexStats,
  type LSPProbeResponse,
  type LSPProbeStatus,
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
  radiusSM,
  radiusXS,
  withAlpha,
  type ThemeTokens,
} from "./theme"

const VIEW_CACHE_KEY = "code-index:settings"
const DEFAULT_SEARCH_LIMIT = 50
const COLD_SEARCH_COALESCE_MS = 80
const COPY_FEEDBACK_MS = 1600

interface CachedViewState {
  projects: ProjectChoice[]
  workspaceRoot: string
  workspaceName: string
  selectedOverride: string
  stats: IndexStats | null
  maxSymbols: number
  lspServers?: LSPProbeStatus[]
  lspPlatform?: string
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

  const [lspServers, setLspServers] = createSignal<LSPProbeStatus[]>(cached?.lspServers || [])
  const [lspPlatform, setLspPlatform] = createSignal<string>(cached?.lspPlatform || "darwin")
  const [lspProbing, setLspProbing] = createSignal<boolean>(false)
  const [lspExpanded, setLspExpanded] = createSignal<Record<string, boolean>>({})
  const [copiedText, setCopiedText] = createSignal<string>("")

  let statsSeq = 0
  let searchSeq = 0
  let lspSeq = 0
  let searchTimer: ReturnType<typeof setTimeout> | null = null
  let copiedTimer: ReturnType<typeof setTimeout> | null = null
  let lastSyncedSessionId = ""

  const persistCache = () => {
    const next: CachedViewState = {
      projects: projects(),
      workspaceRoot: workspaceRoot(),
      workspaceName: workspaceName(),
      selectedOverride: selectedOverride(),
      stats: stats(),
      maxSymbols: maxSymbols(),
      lspServers: lspServers(),
      lspPlatform: lspPlatform(),
    }
    PlumeHost.saveViewCache(VIEW_CACHE_KEY, next)
  }

  const clearPendingSearch = () => {
    if (searchTimer !== null) {
      clearTimeout(searchTimer)
      searchTimer = null
    }
  }

  const clearCopiedTimer = () => {
    if (copiedTimer !== null) {
      clearTimeout(copiedTimer)
      copiedTimer = null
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

  const runLSPProbe = async (wsRoot: string) => {
    const seq = ++lspSeq
    setLspProbing(true)
    try {
      const res = (await PlumeHost.rpc("lsp.probe", {
        workspaceRoot: wsRoot || "",
      })) as LSPProbeResponse
      if (seq !== lspSeq) return
      if (Array.isArray(res?.servers)) {
        setLspServers(res.servers)
      }
      if (res?.platform) {
        setLspPlatform(res.platform)
      }
      persistCache()
    } catch {
      // 探测异常时不破坏既有符号索引状态，允许用户再次点击「重新探测」。
    } finally {
      if (seq === lspSeq) {
        setLspProbing(false)
      }
    }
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
      void runLSPProbe(nextRoot)
    } catch (e: any) {
      if (seq !== statsSeq) return
      setBootstrapped(true)
      setStatsError(String(e?.message ?? e))
      void runLSPProbe(workspaceRoot())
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
    clearCopiedTimer()
    statsSeq++
    searchSeq++
    lspSeq++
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
    void runLSPProbe(trimmed)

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

  const handleCopyText = (text: string, toastMsg: string) => {
    if (!text) return
    void PlumeHost.copyText(text)
      .then(() => {
        setCopiedText(text)
        clearCopiedTimer()
        copiedTimer = setTimeout(() => {
          copiedTimer = null
          if (copiedText() === text) {
            setCopiedText("")
          }
        }, COPY_FEEDBACK_MS)
        if (toastMsg) {
          PlumeHost.notify(toastMsg, "success")
        }
      })
      .catch(() => {})
  }

  const toggleLSPExpanded = (lang: string) => {
    const cur = lspExpanded()
    setLspExpanded({
      ...cur,
      [lang]: !cur[lang],
    })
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

  const lspLangKeys = createMemo(() => lspServers().map((s) => s.language))
  const lspByLang = createMemo(() => {
    const m: Record<string, LSPProbeStatus> = {}
    for (const s of lspServers()) m[s.language] = s
    return m
  })
  const lspReadyCount = createMemo(() => lspServers().filter((s) => s.found).length)
  const lspTotalCount = createMemo(() => (lspServers().length > 0 ? lspServers().length : 5))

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

      <Column style={{ width: "fill", gap: 8 }}>
        <Row style={{ width: "fill", align: "center", gap: 8, padding: [0, 4, 0, 4] }}>
          <Text
            style={{
              fontSize: 11.5,
              fontWeight: "medium",
              letterSpacing: 0.32,
              color: () => th().inkMuted,
              singleLine: true,
            }}
          >
            {() => copy().lspSectionTitle}
          </Text>
          <PlumeBadge
            text={() => copy().lspReadySummary(lspReadyCount(), lspTotalCount())}
            tone="neutral"
            dot={false}
          />
          <Spacer />
          <PlumeButton
            key="lsp-refresh-btn"
            text={() => (lspProbing() ? copy().lspProbing : copy().lspRefresh)}
            icon="refresh-cw"
            tone="ghost"
            size="sm"
            disabled={() => lspProbing()}
            onClick={() => {
              void runLSPProbe(workspaceRoot())
            }}
          />
        </Row>

        <Show when={() => lspServers().length === 0 && lspProbing()}>
          <Text style={{ fontSize: 12, color: () => th().inkFaint, padding: [4, 4, 4, 4] }}>
            {() => copy().lspProbing}
          </Text>
        </Show>

        <Show when={() => lspServers().length > 0}>
          <PlumeCard key="lsp-status-card" variant="settings" flush style={{ width: "fill", padding: [4, 0, 4, 0], gap: 2 }}>
            <For each={lspLangKeys()}>
              {(langId: string) => {
                const item = () => lspByLang()[langId]
                const meta = () => lspMetaFor(langId, lspPlatform(), copy().isEn)
                const isExpanded = () => Boolean(lspExpanded()[langId])
                const cmdIndices = () => meta().commands.map((_, idx) => idx)

                return (
                  <Column key={`lsp-row-${langId}`} style={{ width: "fill" }}>
                    <Row
                      style={{
                        width: "fill",
                        wrap: true,
                        padding: [10, 16, 10, 16],
                        gapX: 12,
                        gapY: 8,
                        align: "center",
                        background: "transparent",
                        hover: () => ({
                          background: withAlpha(th().cardHover, th().dark ? 0.48 : 0.6),
                        }),
                      }}
                    >
                      <Row style={{ grow: 1, basis: 180, minWidth: 0, align: "center", gap: 12 }}>
                        <Box
                          style={{
                            width: 26,
                            height: 26,
                            align: "center",
                            justify: "center",
                            noShrink: true,
                            radius: () => radiusSM(th()),
                            background: () => withAlpha(langColor(langId, th()), th().dark ? 0.18 : 0.12),
                          }}
                        >
                          <Text
                            style={{
                              font: "monospace",
                              fontSize: 10.5,
                              fontWeight: "semibold",
                              color: () => langColor(langId, th()),
                              singleLine: true,
                            }}
                          >
                            {() => meta().abbr}
                          </Text>
                        </Box>

                        <Column style={{ grow: 1, minWidth: 0, gap: 2 }}>
                          <Row style={{ width: "fill", align: "center", gapX: 6, gapY: 2, wrap: true }}>
                            <Text
                              style={{
                                fontSize: 13,
                                fontWeight: "medium",
                                color: () => th().ink,
                                singleLine: true,
                              }}
                            >
                              {() => item()?.displayName || langDisplayName(langId)}
                            </Text>

                            <Show when={() => Boolean(item()?.found && item()?.serverName)}>
                              <Box
                                style={{
                                  padding: [1, 6, 1, 6],
                                  noShrink: true,
                                  radius: () => radiusXS(th()),
                                  background: () => th().elevated,
                                }}
                              >
                                <Text
                                  style={{
                                    font: "monospace",
                                    fontSize: 10.5,
                                    color: () => th().inkMuted,
                                    singleLine: true,
                                  }}
                                >
                                  {() => item()?.serverName || ""}
                                </Text>
                              </Box>
                            </Show>

                            <Show when={() => Boolean(item()?.found && (item()?.runningPid || 0) > 0)}>
                              <Text
                                style={{
                                  font: "monospace",
                                  fontSize: 10.5,
                                  color: () => th().inkFaint,
                                  singleLine: true,
                                }}
                              >
                                {() => copy().lspRunningBadge(item()?.runningPid || 0)}
                              </Text>
                            </Show>
                          </Row>

                          <Show when={() => Boolean(item()?.found)}>
                            <Text
                              style={{
                                font: "monospace",
                                fontSize: 11.5,
                                color: () => th().inkFaint,
                                singleLine: true,
                                ellipsis: "…",
                              }}
                            >
                              {() => item()?.binaryPath || ""}
                            </Text>
                          </Show>

                          <Show when={() => !item()?.found && meta().expected !== ""}>
                            <Text
                              style={{
                                fontSize: 11.5,
                                color: () => th().inkFaint,
                                singleLine: true,
                                ellipsis: "…",
                              }}
                            >
                              {() => `${copy().lspNeedsPrefix}${meta().expected}`}
                            </Text>
                          </Show>
                        </Column>
                      </Row>

                      <Row style={{ align: "center", gap: 10, noShrink: true }}>
                        <Row style={{ align: "center", gap: 4, noShrink: true }}>
                          <Box
                            style={{
                              width: 6,
                              height: 6,
                              radius: 3,
                              noShrink: true,
                              background: () => (item()?.found ? th().ok : th().warning),
                            }}
                          />
                          <Text
                            style={{
                              fontSize: 12,
                              color: () => (item()?.found ? th().ink : th().inkMuted),
                              singleLine: true,
                            }}
                          >
                            {() => (item()?.found ? copy().lspFoundBadge : copy().lspMissingBadge)}
                          </Text>
                        </Row>

                        <Row style={{ minWidth: 84, justify: "end", align: "center", noShrink: true }}>
                          <Show when={() => Boolean(item()?.found)}>
                            <PlumeButton
                              key={`lsp-copypath-${langId}`}
                              text={() => {
                                const p = item()?.binaryPath || ""
                                return p !== "" && copiedText() === p ? copy().copiedStatus : copy().copyPath
                              }}
                              icon={() => {
                                const p = item()?.binaryPath || ""
                                return p !== "" && copiedText() === p ? "check" : "copy"
                              }}
                              tone="ghost"
                              size="sm"
                              disabled={() => !item()?.binaryPath}
                              onClick={() => {
                                const p = item()?.binaryPath || ""
                                handleCopyText(p, copy().copyPathToast)
                              }}
                            />
                          </Show>

                          <Show when={() => !item()?.found}>
                            <PlumeButton
                              key={`lsp-toggle-${langId}`}
                              text={() => (isExpanded() ? copy().lspCollapseGuide : copy().lspInstallGuide)}
                              icon={() => (isExpanded() ? "chevron-up" : "chevron-down")}
                              tone={() => (isExpanded() ? "secondary" : "outline")}
                              size="sm"
                              onClick={() => toggleLSPExpanded(langId)}
                            />
                          </Show>
                        </Row>
                      </Row>
                    </Row>

                    <Show when={() => !item()?.found && isExpanded()}>
                      <Column
                        key={`lsp-drawer-${langId}`}
                        style={{
                          width: "fill",
                          padding: [10, 16, 12, 54],
                          gap: 6,
                          borderWidth: [1, 0, 0, 0],
                          borderColor: () => th().lineSoft,
                          background: () => withAlpha(th().elevated, th().dark ? 0.32 : 0.36),
                        }}
                      >
                        <Text style={{ fontSize: 11.5, color: () => th().inkMuted }}>
                          {() => copy().lspInstallGuideHint}
                        </Text>

                        <For each={cmdIndices()}>
                          {(idx: number) => {
                            const cmd = () => meta().commands[idx]
                            return (
                              <Row
                                key={`lsp-cmd-${langId}-${idx}`}
                                style={{
                                  width: "fill",
                                  padding: [6, 8, 6, 10],
                                  gap: 8,
                                  borderWidth: 1,
                                  align: "center",
                                  radius: () => radiusSM(th()),
                                  background: () => th().shell,
                                  borderColor: () => th().lineSoft,
                                }}
                              >
                                <Show when={() => Boolean(cmd()?.tag)}>
                                  <Box
                                    style={{
                                      padding: [1, 6, 1, 6],
                                      noShrink: true,
                                      radius: () => radiusXS(th()),
                                      background: () => th().elevated,
                                    }}
                                  >
                                    <Text
                                      style={{
                                        fontSize: 10.5,
                                        color: () => th().inkFaint,
                                        singleLine: true,
                                      }}
                                    >
                                      {() => cmd()?.tag || ""}
                                    </Text>
                                  </Box>
                                </Show>

                                <Text
                                  style={{
                                    grow: 1,
                                    minWidth: 0,
                                    font: "monospace",
                                    fontSize: 11.5,
                                    color: () => th().ink,
                                    singleLine: true,
                                    ellipsis: "…",
                                  }}
                                >
                                  {() => cmd()?.command || ""}
                                </Text>

                                <PlumeButton
                                  key={`lsp-copy-${langId}-${idx}`}
                                  text={() => {
                                    const c = cmd()?.command || ""
                                    return c !== "" && copiedText() === c ? copy().copiedStatus : copy().copyAction
                                  }}
                                  icon={() => {
                                    const c = cmd()?.command || ""
                                    return c !== "" && copiedText() === c ? "check" : "copy"
                                  }}
                                  tone="ghost"
                                  size="xs"
                                  onClick={() => {
                                    const c = cmd()?.command || ""
                                    handleCopyText(c, copy().copyCmdToast)
                                  }}
                                />
                              </Row>
                            )
                          }}
                        </For>
                      </Column>
                    </Show>
                  </Column>
                )
              }}
            </For>
          </PlumeCard>
        </Show>
      </Column>
    </Column>
  )
}
