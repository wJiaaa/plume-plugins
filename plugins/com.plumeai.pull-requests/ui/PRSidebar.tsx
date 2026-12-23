import { Box, Column, For, Row, Show, Spacer, Text, createEffect, createMemo, createSignal } from "mygo/ui"
import {
  PlumeCallout,
  PlumeIcon,
  PlumeIconButton,
  PlumeScrollView,
  PlumeSegmented,
  PlumeTextField,
  PlumeHost,
  onEvent,
  useSignal,
} from "mygo/go"
import { copyForLocale } from "./i18n"
import {
  checkDotColor,
  clipRunes,
  defaultTheme,
  formatRelTime,
  inkTint,
  withAlpha,
  type ThemeTokens,
} from "./theme"
import {
  PR_VIEW_CACHE_KEY,
  type PRItem,
  type PRListResponse,
  type PRViewCache,
} from "./types"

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
    // 宿主不支持或快照超限时静默忽略
  }
}

interface PRSection {
  key: string
  label: string
  items: PRItem[]
}

function itemGroups(it: PRItem): string[] {
  const raw = (it.meta?.groups || "").trim()
  if (!raw) return ["waiting_review"]
  return raw.split(",").map((s) => s.trim()).filter(Boolean)
}

function matchesQuery(it: PRItem, q: string): boolean {
  if (!q) return true
  const numQ = q.startsWith("#") ? q.slice(1) : q
  const fields = [
    it.title,
    it.repo,
    it.author,
    it.branchHead,
    it.branchBase,
    it.meta?.platform,
    it.meta?.accountLabel,
  ]
  for (const f of fields) {
    if (f && f.toLowerCase().includes(q)) return true
  }
  if (it.number && numQ && String(it.number).includes(numQ)) return true
  return false
}

export default function PRSidebar() {
  const [hostLocale] = useSignal<string>("locale")
  const [themeSig] = useSignal<ThemeTokens>("theme")
  const [windowActive] = useSignal<boolean>("windowActive")
  const th = () => themeSig() || defaultTheme
  const copy = createMemo(() => copyForLocale(hostLocale()))

  const cached = loadPRCache()
  const [items, setItems] = createSignal<PRItem[]>(Array.isArray(cached?.items) ? cached!.items! : [])
  const [selectedId, setSelectedId] = createSignal<string>(cached?.selectedItemId || "")
  const [emptyHint, setEmptyHint] = createSignal<string>(cached?.emptyHint || "")
  const [accountErrors, setAccountErrors] = createSignal<Record<string, string>>(cached?.accountErrors || {})
  const [filterIdx, setFilterIdx] = createSignal<number>(0) // 0=all, 1=waiting_review, 2=authored
  const [query, setQuery] = createSignal<string>("")
  const [loading, setLoading] = createSignal<boolean>(false)
  const [errMsg, setErrMsg] = createSignal<string>("")

  let lastRefreshAt = 0

  const fetchList = async (forceRefresh: boolean) => {
    setLoading(true)
    setErrMsg("")
    try {
      const resp = (await PlumeHost.rpc("pr.list", {
        limit: 200,
        refresh: forceRefresh,
      })) as PRListResponse
      const nextItems = Array.isArray(resp?.items) ? resp.items : []
      const nextSelected = resp?.selectedItemId || selectedId() || nextItems[0]?.id || ""
      setItems(nextItems)
      if (nextSelected && nextSelected !== selectedId()) {
        setSelectedId(nextSelected)
      }
      setEmptyHint(resp?.emptyHint || "")
      setAccountErrors(resp?.accountErrors || {})
      lastRefreshAt = Date.now()
      patchPRCache({
        items: nextItems,
        selectedItemId: nextSelected,
        emptyHint: resp?.emptyHint || "",
        accountErrors: resp?.accountErrors || {},
        fetchedAtUnix: resp?.fetchedAtUnix || 0,
      })
    } catch (e: any) {
      setErrMsg(String(e?.message ?? e))
    } finally {
      setLoading(false)
    }
  }

  setTimeout(() => {
    void fetchList(false)
  }, 0)

  onEvent("pr.selected", (payload: any) => {
    const id = String(payload?.itemId || "").trim()
    if (id) {
      setSelectedId(id)
      patchPRCache({ selectedItemId: id })
    }
  })

  onEvent("pr.updated", () => {
    void fetchList(false)
  })

  onEvent("pr.accounts.changed", () => {
    void fetchList(true)
  })

  createEffect(() => {
    if (windowActive() && lastRefreshAt > 0 && Date.now() - lastRefreshAt > 120_000 && !loading()) {
      void fetchList(true)
    }
  })

  const waitingCount = createMemo(() => {
    return items().filter((it) => itemGroups(it).includes("waiting_review")).length
  })

  const sections = createMemo<PRSection[]>(() => {
    const c = copy()
    const q = query().trim().toLowerCase()
    const fIdx = filterIdx()
    const list = items().filter((it) => {
      if (!matchesQuery(it, q)) return false
      const g = itemGroups(it)
      if (fIdx === 1) return g.includes("waiting_review")
      if (fIdx === 2) return g.includes("authored")
      return true
    })

    const curRepo: PRItem[] = []
    const waiting: PRItem[] = []
    const authored: PRItem[] = []
    const reviewed: PRItem[] = []

    for (const it of list) {
      if (it.meta?.currentRepo === "true") {
        curRepo.push(it)
        continue
      }
      const g = itemGroups(it)
      if (g.includes("waiting_review")) waiting.push(it)
      else if (g.includes("authored")) authored.push(it)
      else reviewed.push(it)
    }

    const out: PRSection[] = []
    if (curRepo.length > 0) out.push({ key: "cur", label: c.groupCurrentRepo, items: curRepo })
    if (waiting.length > 0) out.push({ key: "wait", label: c.groupWaiting, items: waiting })
    if (authored.length > 0) out.push({ key: "auth", label: c.groupAuthored, items: authored })
    if (reviewed.length > 0) out.push({ key: "rev", label: c.groupReviewed, items: reviewed })
    return out
  })

  const firstAccountErr = createMemo(() => {
    const errs = accountErrors()
    for (const k of Object.keys(errs)) {
      if (errs[k]) return errs[k]
    }
    return ""
  })

  const handleSelect = (id: string) => {
    setSelectedId(id)
    patchPRCache({ selectedItemId: id })
    void PlumeHost.rpc("pr.select", { itemId: id })
    ;(PlumeHost as any).closeSidebarDrawer?.()
  }

  const handleOpenSettings = () => {
    void PlumeHost.rpcWithGesture("pr.open_settings", {})
  }

  return (
    <Column style={{ width: "fill", height: "fill", gap: 8, padding: [8, 8, 8, 8] }}>
      <Row style={{ width: "fill", align: "center", gap: 6, noShrink: true }}>
        <PlumeIcon name="git-pull-request" size={14} tone="accent" />
        <Text style={{ fontSize: 13.5, fontWeight: "semibold", color: () => th().ink, singleLine: true }}>
          {() => copy().title}
        </Text>
        <Show when={() => waitingCount() > 0}>
          <Box
            style={{
              padding: [1, 6, 1, 6],
              radius: 99,
              background: () => withAlpha(th().warning, th().dark ? 0.24 : 0.14),
            }}
          >
            <Text style={{ fontSize: 11, fontWeight: "medium", color: () => th().warning }}>
              {() => String(waitingCount())}
            </Text>
          </Box>
        </Show>
        <Spacer />
        <PlumeIconButton
          key="pr-sb-refresh"
          icon="refresh-cw"
          size={24}
          iconSize={13}
          tooltip={() => copy().refresh}
          disabled={loading}
          onClick={() => void fetchList(true)}
        />
        <PlumeIconButton
          key="pr-sb-settings"
          icon="settings"
          size={24}
          iconSize={13}
          tooltip={() => copy().manageAccounts}
          onClick={handleOpenSettings}
        />
      </Row>

      <PlumeSegmented
        key="pr-sb-filter"
        labels={() => `${copy().filterAll},${copy().filterWaiting},${copy().filterAuthored}`}
        selected={filterIdx}
        compact
        fillWidth
        onChange={(idx: number) => setFilterIdx(idx)}
      />

      <PlumeTextField
        key="pr-sb-search"
        value={query}
        prefixIcon="search"
        placeholder={() => copy().searchPlaceholder}
        clearable
        height={28}
        fontSize={12}
        onChange={(v: string) => setQuery(v)}
      />

      <Show when={() => errMsg() !== ""}>
        <PlumeCallout tone="danger" text={errMsg} />
      </Show>

      <Show when={() => errMsg() === "" && firstAccountErr() !== ""}>
        <PlumeCallout tone="warning" text={firstAccountErr} />
      </Show>

      <PlumeScrollView key="pr-sb-scroll" style={{ width: "fill", grow: 1, minHeight: 0 }}>
        <Column style={{ width: "fill", gap: 10, padding: [2, 0, 12, 0] }}>
          <Show when={() => sections().length === 0}>
            <Column style={{ width: "fill", padding: [20, 8, 20, 8], align: "center", gap: 6 }}>
              <Text style={{ fontSize: 12, color: () => th().inkMuted }}>
                {() => (loading() ? copy().loading : emptyHint() || copy().emptyAccountsTitle)}
              </Text>
            </Column>
          </Show>

          <For each={sections} keyFn={(sec: PRSection) => sec.key}>
            {(sec: PRSection) => (
              <Column style={{ width: "fill", gap: 3 }}>
                <Row style={{ width: "fill", padding: [2, 6, 2, 6], align: "center", gap: 6 }}>
                  <Text style={{ fontSize: 11, fontWeight: "semibold", color: () => th().inkFaint }}>
                    {sec.label}
                  </Text>
                  <Text style={{ fontSize: 10.5, color: () => th().inkFaint }}>
                    {String(sec.items.length)}
                  </Text>
                </Row>

                <For each={() => sec.items} keyFn={(it: PRItem) => it.id}>
                  {(it: PRItem) => {
                    const isSel = () => selectedId() === it.id
                    return (
                      <Column
                        key={`pr-row-${it.id}`}
                        style={{
                          width: "fill",
                          padding: [7, 8, 7, 8],
                          gap: 3,
                          radius: () => th().radiusBtn,
                          cursor: "pointer",
                          background: () => (isSel() ? th().accentDim : "transparent"),
                          hover: () => ({
                            background: isSel() ? th().accentDim : inkTint(th(), 0.05, 0.08),
                          }),
                        }}
                        onClick={() => handleSelect(it.id)}
                      >
                        <Row style={{ width: "fill", align: "center", gap: 6 }}>
                          <Show when={() => Boolean(it.unread)}>
                            <Box
                              style={{
                                width: 6,
                                height: 6,
                                radius: 99,
                                noShrink: true,
                                background: () => th().accent,
                              }}
                            />
                          </Show>
                          <Text
                            style={{
                              grow: 1,
                              minWidth: 0,
                              fontSize: 12.5,
                              fontWeight: () => (isSel() || it.unread ? "semibold" : "medium"),
                              singleLine: true,
                              color: () => (isSel() ? th().accent : th().ink),
                            }}
                          >
                            {clipRunes(it.title, 72)}
                          </Text>
                        </Row>

                        <Row style={{ width: "fill", align: "center", gap: 6 }}>
                          <Box
                            style={{
                              width: 6,
                              height: 6,
                              radius: 99,
                              noShrink: true,
                              background: () => checkDotColor(it.meta?.checks || "", th()),
                            }}
                          />
                          <Text
                            style={{
                              grow: 1,
                              minWidth: 0,
                              fontSize: 11,
                              singleLine: true,
                              color: () => th().inkMuted,
                            }}
                          >
                            {`${it.repo || ""} #${it.number || 0}`}
                          </Text>
                          <Show when={() => Boolean(it.updatedAtUnix)}>
                            <Text style={{ fontSize: 10.5, noShrink: true, color: () => th().inkFaint }}>
                              {() => formatRelTime(it.updatedAtUnix || 0, copy().isEn)}
                            </Text>
                          </Show>
                        </Row>
                      </Column>
                    )
                  }}
                </For>
              </Column>
            )}
          </For>
        </Column>
      </PlumeScrollView>
    </Column>
  )
}
