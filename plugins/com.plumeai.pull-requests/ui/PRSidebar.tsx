import {
  Box,
  Column,
  For,
  Row,
  Show,
  Spacer,
  Text,
  createEffect,
  createMemo,
  createSignal,
  onCleanup,
} from "mygo/ui"
import {
  PlumeHost,
  PlumeIcon,
  PlumeIconButton,
  PlumeScrollView,
  PlumeSkeleton,
  PlumeTextField,
  onEvent,
  useSignal,
} from "mygo/go"
import { copyForLocale } from "./i18n"
import {
  checkStateFromItem,
  defaultTheme,
  formatRelTime,
  inkTint,
  isNoAccountsHint,
  isSafeHTTPURL,
  prStatusLook,
  sideCapsuleBg,
  sideCapsuleHoverBg,
  sidebarCheckIcon,
  withAlpha,
  type ThemeTokens,
} from "./theme"
import {
  PR_VIEW_CACHE_KEY,
  accountDisplayTitle,
  diffUpdatedIDs,
  itemGroups,
  matchesPRQuery,
  type AccountView,
  type AccountsListResponse,
  type PRActionResponse,
  type PRGroup,
  type PRItem,
  type PRListResponse,
  type PRViewCache,
} from "./types"

const STALE_REFRESH_MS = 45_000
const PERIODIC_REFRESH_MS = 120_000
const HIGHLIGHT_DURATION_MS = 3_000
const MAX_LIST_PAGES = 10

function loadPRCache(): PRViewCache | null {
  try {
    const raw = (PlumeHost as any).loadViewCache?.(PR_VIEW_CACHE_KEY)
    return raw && typeof raw === "object" ? (raw as PRViewCache) : null
  } catch {
    return null
  }
}

function patchPRCache(patch: Partial<PRViewCache>) {
  try {
    const prev = loadPRCache() || {}
    ;(PlumeHost as any).saveViewCache?.(PR_VIEW_CACHE_KEY, { ...prev, ...patch })
  } catch {
    // 快照写入失败时静默忽略，不影响主交互
  }
}

export default function PRSidebar() {
  const [hostLocale] = useSignal<string>("locale")
  const [themeSig] = useSignal<ThemeTokens>("theme")
  const [windowActive] = useSignal<boolean>("windowActive")
  const [surfaceVisible] = useSignal<boolean>("surfaceVisible")
  const th = () => themeSig() || defaultTheme
  const copy = createMemo(() => copyForLocale(hostLocale()))

  const cached = loadPRCache()
  const [items, setItems] = createSignal<PRItem[]>(Array.isArray(cached?.items) ? cached!.items! : [])
  const [accounts, setAccounts] = createSignal<AccountView[]>(
    Array.isArray(cached?.accounts) ? cached!.accounts! : [],
  )
  const [accountsKnown, setAccountsKnown] = createSignal<boolean>(Boolean(cached?.accountsKnown))
  const [listLoaded, setListLoaded] = createSignal<boolean>(Boolean(cached?.listLoaded))
  const [selectedId, setSelectedId] = createSignal<string>(cached?.selectedItemId || "")
  const [emptyHint, setEmptyHint] = createSignal<string>(cached?.emptyHint || "")
  const [accountErrors, setAccountErrors] = createSignal<Record<string, string>>(cached?.accountErrors || {})
  const [listFilter, setListFilter] = createSignal<"all" | "reviewing" | "authored">("all")
  const [filterAccount, setFilterAccount] = createSignal<string>("")
  const [query, setQuery] = createSignal<string>("")
  const [loading, setLoading] = createSignal<boolean>(false)
  const [errMsg, setErrMsg] = createSignal<string>("")
  const [highlighted, setHighlighted] = createSignal<Record<string, boolean>>({})

  let disposed = false
  let listGen = 0
  let accountsGen = 0
  let lastFetchedAtMs = (cached?.fetchedAtUnix || 0) * 1000
  let lastNetworkErr = Object.keys(cached?.accountErrors || {}).length > 0
  let highlightTimer: any = null

  const clearHighlightTimer = () => {
    if (highlightTimer) {
      clearTimeout(highlightTimer)
      highlightTimer = null
    }
  }

  const hasAccounts = createMemo(() => {
    if (accountsKnown()) return accounts().length > 0
    if (items().length > 0) return true
    return !isNoAccountsHint(emptyHint())
  })

  const enabledAccounts = createMemo<AccountView[]>(() => {
    if (accountsKnown()) {
      return accounts().filter((a) => a.enabled)
    }
    const seen = new Set<string>()
    const out: AccountView[] = []
    for (const it of items()) {
      const aid = (it.meta?.accountId || "").trim()
      if (!aid || seen.has(aid)) continue
      seen.add(aid)
      out.push({
        id: aid,
        platform: ((it.meta?.platform || "github").trim().toLowerCase() as any) || "github",
        baseUrl: "",
        label: (it.meta?.accountLabel || "").trim(),
        username: "",
        enabled: true,
        hasToken: true,
      })
    }
    return out
  })

  const isInitialLoading = createMemo(
    () =>
      !accountsKnown() &&
      !listLoaded() &&
      accounts().length === 0 &&
      items().length === 0 &&
      errMsg() === "",
  )

  const isInitialListPending = createMemo(
    () => isInitialLoading() || (hasAccounts() && !listLoaded() && items().length === 0 && errMsg() === ""),
  )

  const fetchAccounts = async () => {
    const gen = ++accountsGen
    try {
      const resp = (await PlumeHost.rpc("pr.accounts.list", {})) as AccountsListResponse
      if (disposed || gen !== accountsGen) return
      const nextAccts = Array.isArray(resp?.accounts) ? resp.accounts : []
      const nextErrs = resp?.accountErrors || {}
      setAccounts(nextAccts)
      setAccountsKnown(true)
      if (Object.keys(nextErrs).length > 0 || !loading()) {
        setAccountErrors(nextErrs)
      }
      if (resp?.fetchedAtUnix && resp.fetchedAtUnix > 0) {
        const ts = resp.fetchedAtUnix * 1000
        if (ts > lastFetchedAtMs) lastFetchedAtMs = ts
      }
      if (filterAccount() && !nextAccts.some((a) => a.id === filterAccount() && a.enabled)) {
        setFilterAccount("")
      }
      patchPRCache({
        accountsKnown: true,
        accounts: nextAccts,
        accountErrors: nextErrs,
        fetchedAtUnix: Math.floor(lastFetchedAtMs / 1000),
      })
    } catch {
      // 列表加载失败主提示优先，此处静默降级
    }
  }

  const fetchList = async (forceRefresh: boolean) => {
    const gen = ++listGen
    setLoading(true)
    setErrMsg("")
    try {
      const acc: PRItem[] = []
      let offset = 0
      let cursor = ""
      let lastResp: PRListResponse | null = null

      for (let pageIdx = 0; pageIdx < MAX_LIST_PAGES; pageIdx++) {
        const resp = (await PlumeHost.rpc("pr.list", {
          limit: 200,
          offset,
          cursor,
          refresh: forceRefresh && pageIdx === 0,
        })) as PRListResponse
        if (disposed || gen !== listGen) return
        lastResp = resp
        const pageItems = Array.isArray(resp?.items) ? resp.items : []
        acc.push(...pageItems)
        const nextOffset = offset + pageItems.length
        const nextCursor = (resp?.nextCursor || "").trim()
        if (!resp?.hasMore || pageItems.length === 0 || (!nextCursor && nextOffset >= (resp?.total || 0))) {
          break
        }
        offset = nextOffset
        cursor = nextCursor
      }

      if (disposed || gen !== listGen || !lastResp) return

      const prevItems = items()
      if (forceRefresh && prevItems.length > 0 && acc.length > 0) {
        const changed = diffUpdatedIDs(prevItems, acc)
        if (changed.length > 0) {
          const nextHL: Record<string, boolean> = {}
          for (const id of changed) nextHL[id] = true
          setHighlighted(nextHL)
          clearHighlightTimer()
          highlightTimer = setTimeout(() => {
            if (!disposed) setHighlighted({})
          }, HIGHLIGHT_DURATION_MS)
        }
      }

      setItems(acc)
      setListLoaded(true)
      setEmptyHint(lastResp.emptyHint || "")
      const errs = lastResp.accountErrors || {}
      setAccountErrors(errs)
      lastNetworkErr = Object.keys(errs).length > 0
      if (forceRefresh) {
        lastFetchedAtMs = Date.now()
      } else if (lastResp.fetchedAtUnix && lastResp.fetchedAtUnix > 0) {
        lastFetchedAtMs = lastResp.fetchedAtUnix * 1000
      }

      let curSel = selectedId()
      if (curSel && !acc.some((x) => x.id === curSel)) {
        curSel = ""
      }
      if (!curSel) {
        curSel = lastResp.selectedItemId || acc[0]?.id || ""
      }
      if (curSel && curSel !== selectedId()) {
        // 自动选中首条 PR 时绝不消耗未读状态
        setSelectedId(curSel)
      }

      patchPRCache({
        listLoaded: true,
        items: acc,
        selectedItemId: curSel,
        emptyHint: lastResp.emptyHint || "",
        accountErrors: errs,
        fetchedAtUnix: Math.floor(lastFetchedAtMs / 1000),
      })
      void fetchAccounts()
    } catch (e: any) {
      if (disposed || gen !== listGen) return
      lastNetworkErr = true
      setErrMsg(String(e?.message ?? e))
    } finally {
      if (!disposed && gen === listGen) {
        setLoading(false)
      }
    }
  }

  const maybeStaleRefresh = () => {
    if (disposed || loading() || !hasAccounts()) return
    const stale = lastFetchedAtMs <= 0 || Date.now() - lastFetchedAtMs >= STALE_REFRESH_MS
    if (lastNetworkErr || stale) {
      void fetchList(true)
    }
  }

  setTimeout(() => {
    if (disposed) return
    void fetchList(false)
    void fetchAccounts()
  }, 0)

  const periodicTimer = setInterval(() => {
    if (!disposed && windowActive() && surfaceVisible() && hasAccounts() && !loading()) {
      maybeStaleRefresh()
    }
  }, PERIODIC_REFRESH_MS)

  onCleanup(() => {
    disposed = true
    clearInterval(periodicTimer)
    clearHighlightTimer()
  })

  onEvent("pr.selected", (payload: any) => {
    const id = String(payload?.itemId || "").trim()
    if (id && id !== selectedId()) {
      setSelectedId(id)
      patchPRCache({ selectedItemId: id })
    }
  })

  onEvent("pr.updated", (payload: any) => {
    const targetId = String(payload?.itemId || "").trim()
    if (targetId && typeof payload?.unread === "boolean") {
      const nextUnread = Boolean(payload.unread)
      setItems((prev) => prev.map((it) => (it.id === targetId ? { ...it, unread: nextUnread } : it)))
      return
    }
    void fetchList(false)
  })

  onEvent("pr.accounts.changed", () => {
    lastFetchedAtMs = 0
    void fetchAccounts()
    void fetchList(true)
  })

  let prevActive = windowActive() && surfaceVisible()
  createEffect(() => {
    const active = windowActive() && surfaceVisible()
    const was = prevActive
    prevActive = active
    if (active && !was) {
      maybeStaleRefresh()
    }
  })

  const itemsById = createMemo(() => {
    const map = new Map<string, PRItem>()
    for (const it of items()) map.set(it.id, it)
    return map
  })

  const grouped = createMemo(() => {
    const q = query().trim().toLowerCase()
    const acctF = filterAccount().trim()
    const tab = listFilter()

    const filtered = items()
      .filter((it) => {
        if (acctF && (it.meta?.accountId || "").trim() !== acctF) return false
        return matchesPRQuery(it, q)
      })
      .sort((a, b) => {
        const ua = a.updatedAtUnix || 0
        const ub = b.updatedAtUnix || 0
        if (ua !== ub) return ub - ua
        return a.id.localeCompare(b.id)
      })

    const waiting: PRItem[] = []
    const authored: PRItem[] = []
    const reviewed: PRItem[] = []

    for (const it of filtered) {
      for (const g of itemGroups(it)) {
        if (g === "waiting_review") waiting.push(it)
        else if (g === "authored") authored.push(it)
        else if (g === "reviewed") reviewed.push(it)
      }
    }

    if (tab === "reviewing") {
      return { waiting, authored: [] as PRItem[], reviewed: [] as PRItem[], total: waiting.length }
    }
    if (tab === "authored") {
      return { waiting: [] as PRItem[], authored, reviewed: [] as PRItem[], total: authored.length }
    }
    return { waiting, authored, reviewed, total: waiting.length + authored.length + reviewed.length }
  })

  const firstError = createMemo(() => {
    if (errMsg()) return errMsg()
    const errs = accountErrors()
    const acctF = filterAccount().trim()
    if (acctF && errs[acctF]) return errs[acctF]
    for (const a of enabledAccounts()) {
      if (errs[a.id]) return errs[a.id]
    }
    for (const k of Object.keys(errs)) {
      if (errs[k]) return errs[k]
    }
    return ""
  })

  const setItemUnreadLocal = (id: string, unread: boolean) => {
    setItems((prev) => prev.map((it) => (it.id === id ? { ...it, unread } : it)))
  }

  const handleSelectRow = (it: PRItem) => {
    const id = it.id
    setSelectedId(id)
    patchPRCache({ selectedItemId: id })
    void PlumeHost.rpc("pr.select", { itemId: id })
    if (it.unread) {
      setItemUnreadLocal(id, false)
      void (async () => {
        try {
          const resp = (await PlumeHost.rpc("pr.action", {
            itemId: id,
            actionId: "mark_read",
          })) as PRActionResponse
          if (!disposed && typeof resp?.unread === "boolean") {
            setItemUnreadLocal(id, resp.unread)
          }
        } catch {
          if (!disposed) setItemUnreadLocal(id, true)
        }
      })()
    }
    const ctx = (PlumeHost as any).context?.() ?? (PlumeHost as any).info?.()?.context
    if (ctx && Boolean(ctx.drawer)) {
      ;(PlumeHost as any).closeSidebarDrawer?.()
    }
  }

  const handleOpenExternal = (url: string) => {
    if (!isSafeHTTPURL(url)) {
      PlumeHost.notify(copy().unsafeUrlBlocked, "error")
      return
    }
    void PlumeHost.openExternal(url).catch((err: any) => {
      if (!disposed) PlumeHost.notify(String(err?.message ?? err) || copy().unsafeUrlBlocked, "error")
    })
  }

  const handleOpenSettings = () => {
    void PlumeHost.rpcWithGesture("pr.open_settings", {})
  }

  const filterButtons: Array<{ id: "all" | "reviewing" | "authored"; label: () => string }> = [
    { id: "all", label: () => copy().filterAll },
    { id: "reviewing", label: () => copy().filterReviewing },
    { id: "authored", label: () => copy().filterAuthored },
  ]

  const renderGroup = (
    group: PRGroup,
    titleFn: () => string,
    itemsFn: () => PRItem[],
    emphasize: boolean,
    isFirstFn: () => boolean,
  ) => {
    return (
      <Show when={() => itemsFn().length > 0}>
        <Column
          key={`pr-sec-wrap-${group}`}
          style={{
            width: "fill",
            paddingTop: () => (isFirstFn() ? 0 : 14),
          }}
        >
          <Box
            key={`pr-grp-hd-box-${group}`}
            style={{
              width: "fill",
              position: "sticky",
              top: 0,
              zIndex: 20,
              background: () => th().bg,
            }}
          >
            <Row
              key={`pr-grp-hd-${group}`}
              style={{
                width: "fill",
                height: 28,
                padding: [0, 8, 0, 8],
                gap: 4,
                align: "center",
              }}
            >
              <Text
                style={{
                  fontSize: 13,
                  fontWeight: "medium",
                  singleLine: true,
                  color: () => th().inkFaint,
                }}
              >
                {titleFn}
              </Text>
              <Spacer />
              <Text
                style={{
                  fontSize: 11.5,
                  singleLine: true,
                  noShrink: true,
                  color: () => (emphasize ? th().accent : th().inkFaint),
                }}
              >
                {() => String(itemsFn().length)}
              </Text>
            </Row>
          </Box>

          <Column style={{ width: "fill", gap: 2 }}>
              <For each={itemsFn} keyFn={(it: PRItem) => it.id}>
                {(initItem: PRItem) => {
                  const [hovered, setHovered] = createSignal(false)
                  const cur = () => itemsById().get(initItem.id) || initItem
                  const isSel = () => selectedId() === initItem.id
                  const isUnread = () => emphasize && Boolean(cur().unread)
                  const isHL = () => Boolean(highlighted()[initItem.id])
                  const st = () => prStatusLook(cur())
                  const subRepo = `${initItem.repo || ""} #${initItem.number || 0}`
                  const tip = [
                    subRepo,
                    initItem.title,
                    initItem.author ? `${initItem.author}${initItem.branchHead ? ` · ${initItem.branchHead}` : ""}` : "",
                  ]
                    .filter(Boolean)
                    .join("\n")
                  const chkLook = () => sidebarCheckIcon(checkStateFromItem(cur()))
                  const revState = () => (cur().meta?.reviewState || "").trim().toUpperCase()
                  const hasUrl = () => Boolean(cur().url)

                  return (
                    <Box
                      key={`pr-row-${group}-${initItem.id}`}
                      tooltip={tip}
                      style={{
                        width: "fill",
                        radius: () => th().radiusBtn,
                        background: () => {
                          if (isSel()) return inkTint(th(), 0.06, 0.11)
                          if (isHL()) return withAlpha(th().accent, th().dark ? 0.16 : 0.1)
                          return "transparent"
                        },
                        hover: () => ({
                          background: isSel() ? inkTint(th(), 0.085, 0.14) : th().cardHover,
                        }),
                        pressed: () => ({ background: th().elevated, scale: 0.99 }),
                      }}
                      onHover={(h: boolean) => setHovered(h)}
                    >
                      <Row
                        key={`pr-row-btn-${group}-${initItem.id}`}
                        style={{
                          width: "fill",
                          align: "center",
                          gap: 8,
                          cursor: "pointer",
                          padding: () => (hovered() && hasUrl() ? [6, 34, 6, 10] : [6, 8, 6, 10]),
                        }}
                        onClick={() => handleSelectRow(cur())}
                      >
                        <PlumeIcon name={() => st().icon} size={14} tone={() => st().tone} />

                        <Column style={{ grow: 1, minWidth: 0, gap: 2 }}>
                          <Row style={{ width: "fill", align: "center", gap: 5 }}>
                            <Text
                              style={{
                                grow: 1,
                                minWidth: 0,
                                fontSize: 13,
                                singleLine: true,
                                fontWeight: () => (isSel() || isUnread() ? "medium" : "regular"),
                                color: () => th().ink,
                              }}
                            >
                              {() => cur().title}
                            </Text>
                            <Show when={() => !(hovered() && hasUrl()) && Boolean(cur().updatedAtUnix)}>
                              <Text
                                style={{
                                  fontSize: 11,
                                  singleLine: true,
                                  noShrink: true,
                                  color: () => th().inkFaint,
                                }}
                              >
                                {() => formatRelTime(cur().updatedAtUnix || 0, copy())}
                              </Text>
                            </Show>
                          </Row>

                          <Row style={{ width: "fill", align: "center", gap: 5 }}>
                            <Box
                              style={{
                                width: 13,
                                height: 13,
                                radius: 6.5,
                                align: "center",
                                justify: "center",
                                noShrink: true,
                                background: () => inkTint(th(), 0.055, 0.1),
                              }}
                            >
                              <PlumeIcon name="user" size={8} tone="muted" />
                            </Box>
                            <Text
                              style={{
                                grow: 1,
                                minWidth: 0,
                                fontSize: 11.5,
                                singleLine: true,
                                color: () => th().inkMuted,
                              }}
                            >
                              {subRepo}
                            </Text>
                            <Show when={() => !(hovered() && hasUrl())}>
                              <Row style={{ align: "center", gap: 4, noShrink: true }}>
                                <Show when={() => chkLook() !== null}>
                                  <PlumeIcon
                                    name={() => chkLook()?.icon || "circle-dashed"}
                                    size={11}
                                    tone={() => chkLook()?.tone || "faint"}
                                  />
                                </Show>
                                <Show when={() => revState() === "APPROVED"}>
                                  <PlumeIcon name="check" size={11} tone="success" />
                                </Show>
                                <Show when={() => revState() === "CHANGES_REQUESTED"}>
                                  <PlumeIcon name="triangle-alert" size={11} tone="danger" />
                                </Show>
                                <Show when={() => (cur().added || 0) > 0}>
                                  <Text style={{ fontSize: 11, color: () => th().ok, singleLine: true, noShrink: true }}>
                                    {() => `+${cur().added || 0}`}
                                  </Text>
                                </Show>
                                <Show when={() => (cur().removed || 0) > 0}>
                                  <Text
                                    style={{ fontSize: 11, color: () => th().danger, singleLine: true, noShrink: true }}
                                  >
                                    {() => `-${cur().removed || 0}`}
                                  </Text>
                                </Show>
                              </Row>
                            </Show>
                          </Row>
                        </Column>
                      </Row>

                      <Show when={() => hovered() && hasUrl()}>
                        <Row
                          key={`pr-row-ext-wrap-${group}-${initItem.id}`}
                          style={{
                            position: "absolute",
                            right: 6,
                            top: 0,
                            bottom: 0,
                            align: "center",
                            gap: 2,
                          }}
                        >
                          <PlumeIconButton
                            key={`pr-row-ext-${group}-${initItem.id}`}
                            icon="external-link"
                            size={22}
                            iconSize={13}
                            tooltip={() => copy().openExternal}
                            onClick={() => handleOpenExternal(cur().url || "")}
                          />
                        </Row>
                      </Show>
                    </Box>
                  )
                }}
              </For>
            </Column>
        </Column>
      </Show>
    )
  }

  return (
    <Column key="pr-sidebar-root" style={{ width: "fill", grow: 1, minHeight: 0 }}>
      <Column
        key="pr-sidebar-top"
        style={{
          width: "fill",
          noShrink: true,
          padding: [0, 10, 4, 10],
          gap: 6,
        }}
      >
        <Show when={() => !isInitialLoading() && !hasAccounts()}>
          <Row
            key="pr-add-account-btn"
            style={{
              width: "fill",
              height: 32,
              padding: [0, 10, 0, 10],
              gap: 8,
              align: "center",
              radius: () => th().radiusBtn,
              cursor: "pointer",
              background: () => sideCapsuleBg(th()),
              hover: () => ({ background: sideCapsuleHoverBg(th()) }),
              pressed: () => ({ background: th().elevated, scale: 0.985 }),
            }}
            onClick={handleOpenSettings}
          >
            <PlumeIcon name="user-plus" size={15} tone="ink" />
            <Text style={{ fontSize: 13.5, fontWeight: "medium", singleLine: true, color: () => th().ink }}>
              {() => copy().emptyAddAccount}
            </Text>
          </Row>
        </Show>

        <Show when={() => !isInitialLoading() && hasAccounts()}>
          <Row key="pr-sidebar-top-row" style={{ width: "fill", gap: 6, align: "center" }}>
            <Row
              key="pr-refresh-btn"
              style={{
                grow: 1,
                minWidth: 0,
                height: 32,
                padding: [0, 10, 0, 10],
                gap: 8,
                align: "center",
                radius: () => th().radiusBtn,
                cursor: () => (loading() ? "default" : "pointer"),
                background: () => sideCapsuleBg(th()),
                hover: () => ({ background: loading() ? sideCapsuleBg(th()) : sideCapsuleHoverBg(th()) }),
                pressed: () => ({
                  background: loading() ? sideCapsuleBg(th()) : th().elevated,
                  scale: loading() ? 1 : 0.985,
                }),
              }}
              onClick={() => {
                if (!loading()) {
                  void fetchList(true)
                  void fetchAccounts()
                }
              }}
            >
              <PlumeIcon
                key="pr-refresh-ic"
                name="refresh-cw"
                size={14.5}
                tone={() => (loading() ? "muted" : "ink")}
                spin={loading}
              />
              <Text
                style={{
                  fontSize: 13.5,
                  fontWeight: "medium",
                  singleLine: true,
                  color: () => (loading() ? th().inkMuted : th().ink),
                }}
              >
                {() => (loading() ? copy().refreshing : copy().refresh)}
              </Text>
            </Row>

            <Box
              key="pr-settings-btn"
              tooltip={() => copy().settingsHosting}
              style={{
                width: 32,
                height: 32,
                noShrink: true,
                align: "center",
                justify: "center",
                radius: () => th().radiusBtn,
                cursor: "pointer",
                background: () => sideCapsuleBg(th()),
                hover: () => ({ background: sideCapsuleHoverBg(th()) }),
                pressed: () => ({ background: th().elevated, scale: 0.985 }),
              }}
              onClick={handleOpenSettings}
            >
              <PlumeIcon name="settings-2" size={14.5} tone="icon" />
            </Box>
          </Row>

          <PlumeTextField
            key="pr-search-input"
            value={query}
            prefixIcon="search"
            placeholder={() => copy().searchPlaceholder}
            clearable
            height={30}
            fontSize={12.5}
            focusAccent
            onChange={(v: string) => setQuery(v)}
            onEscape={() => setQuery("")}
          />

          <Row key="pr-filter-bar" style={{ width: "fill", gap: 4, align: "center" }}>
            {filterButtons.map((fb) => {
              const isAct = () => listFilter() === fb.id
              return (
                <Box
                  key={`pr-filter-${fb.id}`}
                  style={{
                    grow: 1,
                    minWidth: 0,
                    height: 28,
                    padding: [0, 6, 0, 6],
                    align: "center",
                    justify: "center",
                    radius: () => th().radiusBtn,
                    cursor: "pointer",
                    background: () => (isAct() ? inkTint(th(), 0.08, 0.13) : inkTint(th(), 0.025, 0.065)),
                    hover: () => ({ background: th().cardHover }),
                    pressed: () => ({ background: th().elevated, scale: 0.985 }),
                  }}
                  onClick={() => setListFilter(fb.id)}
                >
                  <Text
                    style={{
                      fontSize: 12,
                      singleLine: true,
                      fontWeight: () => (isAct() ? "medium" : "regular"),
                      color: () => (isAct() ? th().ink : th().inkMuted),
                    }}
                  >
                    {() => fb.label()}
                  </Text>
                </Box>
              )
            })}
          </Row>
        </Show>

        <Show when={() => enabledAccounts().length > 1}>
          <Row key="pr-acct-tabs" style={{ width: "fill", gap: 4, align: "center", wrap: true }}>
            <Box
              key="pr-acct-tab-all"
              style={{
                height: 24,
                padding: [0, 7, 0, 7],
                align: "center",
                justify: "center",
                noShrink: true,
                radius: () => th().radiusBtn,
                cursor: "pointer",
                background: () => (filterAccount() === "" ? inkTint(th(), 0.07, 0.12) : "transparent"),
                hover: () => ({ background: th().cardHover }),
                pressed: () => ({ scale: 0.985 }),
              }}
              onClick={() => setFilterAccount("")}
            >
              <Text
                style={{
                  fontSize: 11.5,
                  singleLine: true,
                  color: () => (filterAccount() === "" ? th().ink : th().inkMuted),
                }}
              >
                {() => copy().filterAll}
              </Text>
            </Box>

            <For each={enabledAccounts} keyFn={(a: AccountView) => a.id}>
              {(a: AccountView) => {
                const isAct = () => filterAccount() === a.id
                const hasErr = () => Boolean(accountErrors()[a.id])
                return (
                  <Row
                    key={`pr-acct-tab-${a.id}`}
                    style={{
                      height: 24,
                      maxWidth: 132,
                      padding: [0, 7, 0, 7],
                      gap: 5,
                      align: "center",
                      noShrink: true,
                      radius: () => th().radiusBtn,
                      cursor: "pointer",
                      background: () => (isAct() ? inkTint(th(), 0.07, 0.12) : "transparent"),
                      hover: () => ({ background: th().cardHover }),
                      pressed: () => ({ scale: 0.985 }),
                    }}
                    onClick={() => setFilterAccount(a.id)}
                  >
                    <PlumeIcon name={`brand:${a.platform}`} size={14} />
                    <Text
                      style={{
                        fontSize: 11.5,
                        singleLine: true,
                        shrink: 1,
                        minWidth: 0,
                        color: () => (isAct() ? th().ink : th().inkMuted),
                      }}
                    >
                      {accountDisplayTitle(a)}
                    </Text>
                    <Show when={hasErr}>
                      <PlumeIcon name="circle-alert" size={11} tone="danger" />
                    </Show>
                  </Row>
                )
              }}
            </For>
          </Row>
        </Show>
      </Column>

      <PlumeScrollView
        key="pr-list-scroll"
        topInset={4}
        bottomInset={4}
        edgeFade
        style={{ width: "fill", grow: 1, minHeight: 0 }}
      >
        <Column key="pr-list-body" style={{ width: "fill", padding: [6, 10, 8, 10] }}>
          <Show when={isInitialListPending}>
            <Column key="pr-sidebar-sk" style={{ width: "fill", padding: [6, 0, 6, 0], gap: 10 }}>
              <PlumeSkeleton key="pr-sk-sec" shape="text" width={74} height={10} />
              {[
                [86, 58],
                [72, 48],
                [92, 64],
                [68, 52],
                [82, 60],
                [76, 46],
              ].map(([tw, sw], i) => (
                <Column key={`pr-sk-r-${i}`} style={{ width: "fill", padding: [6, 4, 6, 4], gap: 6 }}>
                  <Row style={{ width: "fill", align: "center", gap: 6 }}>
                    <PlumeSkeleton key={`pr-sk-d-${i}`} shape="circle" height={12} />
                    <PlumeSkeleton key={`pr-sk-t-${i}`} shape="text" widthPercent={tw} height={12} />
                  </Row>
                  <Box style={{ width: "fill", padding: [0, 0, 0, 18] }}>
                    <PlumeSkeleton key={`pr-sk-s-${i}`} shape="text" widthPercent={sw} height={10} />
                  </Box>
                </Column>
              ))}
            </Column>
          </Show>

          <Show when={() => !isInitialListPending()}>
            <Show when={() => !hasAccounts()}>
              <Column
                key="pr-sidebar-signed-out"
                style={{ width: "fill", padding: [24, 8, 24, 8], gap: 6, align: "center" }}
              >
                <Text
                  style={{
                    fontSize: 13,
                    lineHeight: 1.5,
                    color: () => th().inkFaint,
                    textAlign: "center",
                  }}
                >
                  {() => copy().emptyNoAccountsTitle}
                </Text>
                <Text
                  style={{
                    fontSize: 11.5,
                    lineHeight: 1.45,
                    color: () => th().inkFaint,
                    textAlign: "center",
                  }}
                >
                  {() => copy().hostsSupported}
                </Text>
              </Column>
            </Show>

            <Show when={() => firstError() !== ""}>
              <Box
                key="pr-acct-err-notice"
                style={{
                  width: "fill",
                  marginBottom: 8,
                  padding: [6, 10, 6, 10],
                  borderWidth: 1,
                  radius: () => th().radiusBtn,
                  borderColor: () => th().line,
                }}
              >
                <Text style={{ fontSize: 11.5, lineHeight: 1.45, color: () => th().danger }}>
                  {firstError}
                </Text>
              </Box>
            </Show>

            <Show when={() => hasAccounts() && grouped().total === 0 && !loading()}>
              <Column
                key="pr-sidebar-empty"
                style={{ width: "fill", padding: [24, 8, 24, 8], align: "center" }}
              >
                <Text
                  style={{
                    fontSize: 13,
                    lineHeight: 1.625,
                    color: () => th().inkFaint,
                    textAlign: "center",
                  }}
                >
                  {() => copy().emptyListTitle}
                </Text>
              </Column>
            </Show>

            {renderGroup(
              "waiting_review",
              () => copy().groupWaitingReview,
              () => grouped().waiting,
              true,
              () => true,
            )}
            {renderGroup(
              "authored",
              () => copy().groupAuthored,
              () => grouped().authored,
              false,
              () => grouped().waiting.length === 0,
            )}
            {renderGroup(
              "reviewed",
              () => copy().groupReviewed,
              () => grouped().reviewed,
              false,
              () => grouped().waiting.length === 0 && grouped().authored.length === 0,
            )}
          </Show>
        </Column>
      </PlumeScrollView>
    </Column>
  )
}
