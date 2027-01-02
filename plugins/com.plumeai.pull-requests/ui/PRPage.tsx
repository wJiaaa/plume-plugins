import {
  Box,
  Column,
  For,
  Row,
  Show,
  Spacer,
  Text,
  createMemo,
  createSignal,
  onCleanup,
} from "mygo/ui"
import {
  PlumeButton,
  PlumeChatPane,
  PlumeCollapse,
  PlumeConfirmDialog,
  PlumeEmptyState,
  PlumeHost,
  PlumeIcon,
  PlumeIconButton,
  PlumeMarkdown,
  PlumeResizer,
  PlumeScrollView,
  PlumeSkeleton,
  PlumeTextField,
  onEvent,
  useSignal,
} from "mygo/go"
import { copyForLocale } from "./i18n"
import { PRDiffSection } from "./PRDiffSection"
import {
  checkItemLook,
  checkStateFromCheck,
  checkStateFromItem,
  checksSummary,
  commitHeadline,
  defaultTheme,
  firstBodyLine,
  formatRelTime,
  hasFailedChecks,
  inkTint,
  isNoAccountsHint,
  isSafeHTTPURL,
  mergeStatusLabel,
  shortSHA,
  verdictLook,
  type ThemeTokens,
} from "./theme"
import {
  PR_VIEW_CACHE_KEY,
  accountDisplayTitle,
  platformInfoFor,
  type AccountView,
  type AccountsListResponse,
  type PRActionResponse,
  type PRCheckItem,
  type PRDetailMeta,
  type PRDetailMetaReviewer,
  type PRDetailResponse,
  type PRItem,
  type PRListResponse,
  type PRViewCache,
} from "./types"

const ASSISTANT_PANE_ID = "pr-review"

type ReviewAction = "approve" | "request_changes" | "comment"

interface DetailEntry {
  loading: boolean
  errText: string
  detail: PRDetailResponse | null
  meta: PRDetailMeta | null
  gen: number
}

interface ReviewDraft {
  body: string
  editSeq: number
  submitting: boolean
  errText: string
}

interface PendingConfirm {
  itemId: string
  accountLabel: string
  repo: string
  number: number
  action: ReviewAction
  body: string
  editSeq: number
}

interface TimelineEntry {
  key: string
  kind: "opened" | "commit" | "comment"
  author: string
  reviewState: string
  sha: string
  body: string
  atUnix: number
}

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
    // 快照写入失败时静默忽略
  }
}

function splitOwnerRepo(full: string): { owner: string; repo: string } {
  const clean = (full || "").trim().replace(/^\/+|\/+$/g, "")
  const idx = clean.lastIndexOf("/")
  if (idx <= 0 || idx >= clean.length - 1) return { owner: "", repo: clean }
  return { owner: clean.slice(0, idx), repo: clean.slice(idx + 1) }
}

function parseReviewersFromMeta(raw?: string): PRDetailMetaReviewer[] {
  const s = (raw || "").trim()
  if (!s) return []
  if (s.startsWith("[")) {
    try {
      const arr = JSON.parse(s)
      if (Array.isArray(arr)) return arr as PRDetailMetaReviewer[]
    } catch {
      // 回退逗号解析
    }
  }
  const out: PRDetailMetaReviewer[] = []
  for (const seg of s.split(",")) {
    const part = seg.trim()
    if (!part) continue
    const [login, state] = part.split(":")
    if (login && login.trim()) {
      out.push({ login: login.trim(), state: (state || "").trim() })
    }
  }
  return out
}

function parseLabelsFromMeta(raw?: string): string[] {
  const s = (raw || "").trim()
  if (!s) return []
  return s
    .split(",")
    .map((x) => x.trim())
    .filter(Boolean)
}

function mergeSummary(base: PRItem | undefined, det: PRItem | undefined, fallbackId: string): PRItem {
  const b = base || ({ id: fallbackId, title: "" } as PRItem)
  if (!det || (!det.number && !det.title)) return { ...b, id: b.id || fallbackId }
  const mergedMeta: Record<string, string> = { ...(b.meta || {}) }
  if (det.meta) {
    for (const k of Object.keys(det.meta)) {
      if (det.meta[k]) mergedMeta[k] = det.meta[k]
    }
  }
  return {
    ...b,
    ...det,
    id: det.id || b.id || fallbackId,
    repo: det.repo || b.repo,
    number: det.number || b.number,
    updatedAtUnix: det.updatedAtUnix || b.updatedAtUnix,
    url: det.url || b.url,
    meta: mergedMeta,
  }
}

export default function PRPage() {
  const [hostLocale] = useSignal<string>("locale")
  const [themeSig] = useSignal<ThemeTokens>("theme")
  const [surfaceWidth] = useSignal<number>("surfaceWidth")
  const th = () => themeSig() || defaultTheme
  const copy = createMemo(() => copyForLocale(hostLocale()))

  const cached = loadPRCache()
  const [items, setItems] = createSignal<PRItem[]>(Array.isArray(cached?.items) ? cached!.items! : [])
  const [accounts, setAccounts] = createSignal<AccountView[]>(
    Array.isArray(cached?.accounts) ? cached!.accounts! : [],
  )
  const [accountsKnown, setAccountsKnown] = createSignal<boolean>(Boolean(cached?.accountsKnown))
  const [listLoaded, setListLoaded] = createSignal<boolean>(Boolean(cached?.listLoaded))
  const [emptyHint, setEmptyHint] = createSignal<string>(cached?.emptyHint || "")
  const [selectedId, setSelectedId] = createSignal<string>(cached?.selectedItemId || "")

  // 切换 PR 保持当前 Tab（summary / code），不强行跳回摘要
  const [detailTab, setDetailTab] = createSignal<"summary" | "code">("summary")
  const [detailsMap, setDetailsMap] = createSignal<Record<string, DetailEntry>>({})
  const [invalidateSeq, setInvalidateSeq] = createSignal<number>(0)

  // Flat 折叠区状态：默认仅展开描述，首次加载有失败检查自动展开检查区，单条评论默认展开
  const [summaryOpen, setSummaryOpen] = createSignal<boolean>(true)
  const [checksOpen, setChecksOpen] = createSignal<boolean>(false)
  const [activityOpen, setActivityOpen] = createSignal<boolean>(false)
  const [activityExp, setActivityExp] = createSignal<Record<string, boolean>>({})

  // 按 PR 独立隔离评审草稿，切换 PR 不丢失未提交意见
  const [draftsByPR, setDraftsByPR] = createSignal<Record<string, ReviewDraft>>({})
  const [pendingConfirm, setPendingConfirm] = createSignal<PendingConfirm | null>(null)

  // 右侧审查助手默认隐藏，点击顶栏 Bot 图标或底部「询问 Agent」时才滑出；保留上次拖拽宽度
  const [chatOpen, setChatOpen] = createSignal<boolean>(false)
  const [assistantSessionId, setAssistantSessionId] = createSignal<string>(
    typeof cached?.assistantSessionId === "string" ? cached.assistantSessionId : "",
  )
  const initChatW =
    typeof cached?.chatWidth === "number" && cached.chatWidth >= 260 && cached.chatWidth <= 760
      ? cached.chatWidth
      : 360
  const [chatWidth, setChatWidth] = createSignal<number>(initChatW)

  let disposed = false
  let detailGenSeq = 0
  let openedKey = ""

  onCleanup(() => {
    disposed = true
  })

  const hasAccounts = createMemo(() => {
    if (accountsKnown()) return accounts().length > 0
    if (items().length > 0) return true
    return !isNoAccountsHint(emptyHint())
  })

  const isInitialPending = createMemo(
    () =>
      (!accountsKnown() && !listLoaded() && accounts().length === 0 && items().length === 0) ||
      (hasAccounts() && !listLoaded() && items().length === 0),
  )

  const itemById = (id: string): PRItem | undefined => items().find((x) => x.id === id)

  const getDraft = (id: string): ReviewDraft =>
    draftsByPR()[id] || { body: "", editSeq: 0, submitting: false, errText: "" }

  const updateDraft = (id: string, fn: (cur: ReviewDraft) => ReviewDraft) => {
    setDraftsByPR((prev) => {
      const cur = prev[id] || { body: "", editSeq: 0, submitting: false, errText: "" }
      return { ...prev, [id]: fn(cur) }
    })
  }

  const loadDetail = async (id: string, force: boolean) => {
    const target = (id || "").trim()
    if (!target) return
    if (!force) {
      const existing = detailsMap()[target]
      if (existing && (existing.loading || existing.detail)) return
    }
    if (force) {
      setInvalidateSeq((n) => n + 1)
    }
    const gen = ++detailGenSeq
    setDetailsMap((prev) => ({
      ...prev,
      [target]: {
        loading: true,
        errText: "",
        detail: force ? null : prev[target]?.detail || null,
        meta: force ? null : prev[target]?.meta || null,
        gen,
      },
    }))

    try {
      const det = (await PlumeHost.rpc("pr.detail", {
        itemId: target,
        refresh: force,
      })) as PRDetailResponse
      if (disposed || detailsMap()[target]?.gen !== gen) return
      if (det.item && !det.item.id) det.item.id = target

      setDetailsMap((prev) => ({
        ...prev,
        [target]: {
          loading: false,
          errText: "",
          detail: det,
          meta: prev[target]?.meta || null,
          gen,
        },
      }))

      if (selectedId() === target && openedKey !== target) {
        openedKey = target
        if (hasFailedChecks(det.checks)) {
          setChecksOpen(true)
        }
        if (det.comments && det.comments.length === 1) {
          const c0 = det.comments[0]
          const ck = c0.id ? `c-${c0.id}` : "c-0"
          setActivityExp({ [ck]: true })
        }
      }

      const acctId = (det.item?.meta?.accountId || itemById(target)?.meta?.accountId || "").trim()
      const { owner, repo } = splitOwnerRepo(det.item?.repo || itemById(target)?.repo || "")
      const num = det.item?.number || itemById(target)?.number || 0
      if (acctId && owner && repo && num > 0) {
        try {
          const m = (await PlumeHost.rpc("pr.detail_meta", {
            accountId: acctId,
            owner,
            repo,
            number: num,
          })) as PRDetailMeta
          if (!disposed && detailsMap()[target]?.gen === gen) {
            setDetailsMap((prev) => {
              const cur = prev[target]
              if (!cur || cur.gen !== gen) return prev
              return { ...prev, [target]: { ...cur, meta: m } }
            })
          }
        } catch {
          // 元数据增强拉取失败不阻断主体详情阅读
        }
      }
    } catch (e: any) {
      if (disposed || detailsMap()[target]?.gen !== gen) return
      setDetailsMap((prev) => ({
        ...prev,
        [target]: {
          loading: false,
          errText: String(e?.message ?? e),
          detail: prev[target]?.detail || null,
          meta: prev[target]?.meta || null,
          gen,
        },
      }))
    }
  }

  const bootstrap = async (forceList: boolean) => {
    try {
      const [listResp, acctResp] = await Promise.all([
        PlumeHost.rpc("pr.list", { limit: 200, refresh: forceList }) as Promise<PRListResponse>,
        PlumeHost.rpc("pr.accounts.list", {}).catch(() => null) as Promise<AccountsListResponse | null>,
      ])
      if (disposed) return
      if (acctResp && Array.isArray(acctResp.accounts)) {
        setAccounts(acctResp.accounts)
        setAccountsKnown(true)
      }
      const nextItems = Array.isArray(listResp?.items) ? listResp.items : []
      setItems(nextItems)
      setListLoaded(true)
      setEmptyHint(listResp?.emptyHint || "")
      if (typeof listResp?.assistantSessionId === "string" && listResp.assistantSessionId.trim() !== "") {
        const sid = listResp.assistantSessionId.trim()
        setAssistantSessionId(sid)
        patchPRCache({ assistantSessionId: sid })
      }
      let pick = selectedId()
      if (pick && !nextItems.some((x) => x.id === pick)) pick = ""
      if (!pick) pick = listResp?.selectedItemId || nextItems[0]?.id || ""
      if (pick) {
        setSelectedId(pick)
        void loadDetail(pick, false)
      } else {
        setSelectedId("")
      }
    } catch {
      if (!disposed) setListLoaded(true)
    }
  }

  setTimeout(() => {
    if (!disposed) void bootstrap(false)
  }, 0)

  onEvent("pr.selected", (payload: any) => {
    const id = String(payload?.itemId || "").trim()
    if (!id) return
    const changed = id !== selectedId()
    setSelectedId(id)
    if (changed) {
      openedKey = ""
      setSummaryOpen(true)
      setChecksOpen(false)
      setActivityOpen(false)
      setActivityExp({})
    }
    void loadDetail(id, false)
  })

  onEvent("pr.updated", (payload: any) => {
    const changedId = String(payload?.itemId || "").trim()
    if (changedId && typeof payload?.unread === "boolean") {
      const nextUnread = Boolean(payload.unread)
      setItems((prev) => prev.map((it) => (it.id === changedId ? { ...it, unread: nextUnread } : it)))
      return
    }
    const cur = selectedId()
    if (cur && (!changedId || changedId === cur)) {
      void loadDetail(cur, Boolean(payload?.refreshDetail))
    } else if (!cur) {
      void bootstrap(false)
    }
  })

  onEvent("pr.accounts.changed", () => {
    void bootstrap(true)
  })

  const curEntry = createMemo<DetailEntry | null>(() => {
    const id = selectedId()
    if (!id) return null
    return detailsMap()[id] || null
  })

  const curSummary = createMemo<PRItem>(() => {
    const id = selectedId()
    return mergeSummary(itemById(id), curEntry()?.detail?.item, id)
  })

  const curDraft = createMemo<ReviewDraft>(() => getDraft(selectedId()))

  const resolveAccountLabel = (it: PRItem): string => {
    const metaLbl = (curEntry()?.meta?.accountLabel || "").trim()
    if (metaLbl) return metaLbl
    const itemLbl = (it.meta?.accountLabel || "").trim()
    if (itemLbl) return itemLbl
    const aid = (it.meta?.accountId || "").trim()
    if (aid) {
      const found = accounts().find((a) => a.id === aid)
      if (found) return accountDisplayTitle(found)
      return aid
    }
    return platformInfoFor(it.meta?.platform || "").name
  }

  const openExternalSafe = (url: string) => {
    const u = (url || "").trim()
    if (!u) return
    if (!isSafeHTTPURL(u)) {
      PlumeHost.notify(copy().unsafeUrlBlocked, "error")
      return
    }
    void PlumeHost.openExternal(u).catch((err: any) => {
      if (!disposed) PlumeHost.notify(String(err?.message ?? err) || copy().unsafeUrlBlocked, "error")
    })
  }

  const handleHandoffAgent = async (isAsk: boolean) => {
    const id = selectedId()
    if (!id) return
    const wasOpen = chatOpen()
    setChatOpen(true)
    try {
      const resp = (await PlumeHost.rpc("pr.action", {
        itemId: id,
        actionId: isAsk ? "ask_agent" : "review_with_agent",
      })) as PRActionResponse
      const prompt = (resp?.promptText || resp?.draftText || "").trim()
      let sid = (resp?.assistantSessionId || assistantSessionId() || "").trim()
      if (!sid) {
        try {
          const ensured = (await PlumeHost.rpc("pr.assistant.ensure", {})) as { assistantSessionId?: string }
          sid = (ensured?.assistantSessionId || "").trim()
        } catch {
          // 忽略确保会话失败，后续按空 sid 安全返回
        }
      }
      if (sid && sid !== assistantSessionId()) {
        setAssistantSessionId(sid)
        patchPRCache({ assistantSessionId: sid })
      }
      if (!prompt || !sid || disposed || !chatOpen()) return
      const tryDeliver = async (allowRetry: boolean) => {
        if (disposed || !chatOpen()) return
        try {
          const ok = await PlumeHost.draftToChatPane(sid, prompt)
          if (ok) {
            PlumeHost.notify(copy().draftedToAssistant, "info")
            return
          }
          // DraftToChatPane 返回 false 时宿主已归还瞬态手势，等待子窗格首帧挂载后重试一次
          if (allowRetry && !disposed && chatOpen()) {
            setTimeout(() => {
              void tryDeliver(false)
            }, 48)
          }
        } catch (err: any) {
          if (!disposed) PlumeHost.notify(String(err?.message ?? err), "error")
        }
      }
      if (wasOpen) {
        await tryDeliver(true)
      } else {
        setTimeout(() => {
          void tryDeliver(true)
        }, 16)
      }
    } catch (e: any) {
      if (!disposed) PlumeHost.notify(String(e?.message ?? e), "error")
    }
  }

  const requestReviewConfirm = (act: ReviewAction) => {
    const id = selectedId()
    if (!id) return
    const d = getDraft(id)
    if (d.submitting) return
    const trimmed = d.body.trim()
    if (act === "request_changes" && !trimmed) {
      updateDraft(id, (cur) => ({ ...cur, errText: copy().reviewReasonRequired }))
      return
    }
    if (act === "comment" && !trimmed) {
      updateDraft(id, (cur) => ({ ...cur, errText: copy().reviewCommentRequired }))
      return
    }
    updateDraft(id, (cur) => ({ ...cur, errText: "" }))
    const sum = curSummary()
    // 冻结目标坐标与正文快照，防止弹框期间切 PR 串发
    setPendingConfirm({
      itemId: id,
      accountLabel: resolveAccountLabel(sum),
      repo: sum.repo || "",
      number: sum.number || 0,
      action: act,
      body: d.body,
      editSeq: d.editSeq,
    })
  }

  const executeConfirmedReview = async () => {
    const sub = pendingConfirm()
    if (!sub) return
    setPendingConfirm(null)
    const curD = getDraft(sub.itemId)
    if (curD.submitting) return
    updateDraft(sub.itemId, (cur) => ({ ...cur, submitting: true, errText: "" }))
    try {
      const resp = (await PlumeHost.rpc("pr.action", {
        itemId: sub.itemId,
        actionId: sub.action,
        body: sub.body,
      })) as PRActionResponse
      if (disposed) return
      if (resp && resp.ok === false) {
        throw new Error(resp.message || "review submission rejected")
      }
      // 仅当提交飞行期间草稿未被用户继续改写才清空，防止抹掉新输入内容
      updateDraft(sub.itemId, (cur) => {
        const unchanged = cur.body === sub.body && cur.editSeq === sub.editSeq
        return {
          ...cur,
          submitting: false,
          errText: "",
          body: unchanged ? "" : cur.body,
        }
      })
      PlumeHost.notify(copy().submitSuccess(sub.number), "success")
      setInvalidateSeq((n) => n + 1)
      if (resp?.refreshDetail || selectedId() === sub.itemId) {
        void loadDetail(sub.itemId, true)
      }
      if (resp?.refreshList) {
        void bootstrap(true)
      }
    } catch (e: any) {
      if (disposed) return
      const msg = copy().submitFailed(String(e?.message ?? e))
      // 提交失败严禁清空草稿，完整保留正文并在目标 PR 内联报错
      updateDraft(sub.itemId, (cur) => ({ ...cur, submitting: false, errText: msg }))
      PlumeHost.notify(msg, "error")
    }
  }

  const mainContentWidth = createMemo(() => {
    const w = surfaceWidth() || 1000
    return chatOpen() ? Math.max(420, w - chatWidth() - 12) : w
  })

  const sortedChecks = createMemo<PRCheckItem[]>(() => {
    const raw = curEntry()?.detail?.checks || []
    const rank = (ch: PRCheckItem) => {
      const s = checkStateFromCheck(ch)
      if (s === "failure") return 0
      if (s === "pending") return 1
      return 2
    }
    return [...raw].sort((a, b) => {
      const d = rank(a) - rank(b)
      if (d !== 0) return d
      return a.name.localeCompare(b.name)
    })
  })

  const timelineEntries = createMemo<TimelineEntry[]>(() => {
    const pr = curSummary()
    const det = curEntry()?.detail
    const meta = curEntry()?.meta
    const out: TimelineEntry[] = []

    let createdUnix = meta?.createdAtUnix || 0
    if (!createdUnix && pr.meta?.createdAtUnix) {
      const n = parseInt(pr.meta.createdAtUnix, 10)
      if (!Number.isNaN(n) && n > 0) createdUnix = n
    }
    if (pr.author && createdUnix > 0) {
      out.push({
        key: "opened",
        kind: "opened",
        author: pr.author,
        reviewState: "",
        sha: "",
        body: copy().activityOpened(pr.author),
        atUnix: createdUnix,
      })
    }
    if (meta?.commits && meta.commits.length > 0) {
      meta.commits.forEach((cm, i) => {
        out.push({
          key: `k-${i}`,
          kind: "commit",
          author: cm.author || "",
          reviewState: "",
          sha: shortSHA(cm.sha),
          body: commitHeadline(cm.message),
          atUnix: cm.createdAtUnix || 0,
        })
      })
    }
    if (det?.comments && det.comments.length > 0) {
      det.comments.forEach((cm, i) => {
        const revSt = (cm.id && meta?.commentReviewStates?.[cm.id]) || ""
        out.push({
          key: cm.id ? `c-${cm.id}` : `c-${i}`,
          kind: "comment",
          author: cm.author || "",
          reviewState: revSt,
          sha: "",
          body: cm.body || "",
          atUnix: cm.createdAtUnix || 0,
        })
      })
    }
    out.sort((a, b) => {
      if (!a.atUnix || !b.atUnix) return 0
      return a.atUnix - b.atUnix
    })
    return out
  })

  const reviewersList = createMemo<PRDetailMetaReviewer[]>(() => {
    const meta = curEntry()?.meta
    if (meta?.reviewers && meta.reviewers.length > 0) return meta.reviewers
    return parseReviewersFromMeta(curSummary().meta?.reviewers)
  })

  const labelsList = createMemo<string[]>(() => {
    const meta = curEntry()?.meta
    if (meta?.labels && meta.labels.length > 0) return meta.labels
    return parseLabelsFromMeta(curSummary().meta?.labels)
  })

  const commentCount = createMemo<number>(() => {
    const meta = curEntry()?.meta
    if (meta && (meta.commentCount || 0) > 0) return meta.commentCount || 0
    const raw = (curSummary().meta?.commentCount || "").trim()
    if (raw) {
      const n = parseInt(raw, 10)
      if (!Number.isNaN(n) && n > 0) return n
    }
    return curEntry()?.detail?.comments?.length || 0
  })

  const fileCount = createMemo<number>(() => {
    const det = curEntry()?.detail
    if (det && (det.totalFiles || 0) > 0) return det.totalFiles || 0
    if (det && det.files && det.files.length > 0) return det.files.length
    return curSummary().changedFiles || 0
  })

  const renderFlatDisclosure = (
    key: string,
    titleFn: () => string,
    countFn: () => string,
    isFirst: boolean,
    openFn: () => boolean,
    onToggle: () => void,
    trailing: any,
    body: any,
  ) => {
    const [hdrHover, setHdrHover] = createSignal(false)
    return (
      <Column
        key={key}
        style={{
          width: "fill",
          borderWidth: isFirst ? 0 : [1, 0, 0, 0],
          borderColor: () => th().lineSoft,
        }}
      >
        <Row style={{ width: "fill", align: "center", gap: 4 }}>
          <Row
            key={`${key}-toggle`}
            style={{
              grow: 1,
              minWidth: 0,
              padding: [10, 6, 10, 0],
              gap: 6,
              align: "center",
              cursor: "pointer",
            }}
            onHover={(h: boolean) => setHdrHover(h)}
            onClick={onToggle}
          >
            <PlumeIcon
              key={`${key}-chev`}
              name="chevron-right"
              size={13}
              tone={() => (hdrHover() ? "muted" : "faint")}
              rotate={() => (openFn() ? 90 : 0)}
            />
            <Text
              style={{
                fontSize: 13.5,
                fontWeight: "medium",
                singleLine: true,
                noShrink: true,
                color: () => (hdrHover() ? th().ink : th().inkMuted),
              }}
            >
              {titleFn}
            </Text>
            <Show when={() => countFn() !== ""}>
              <Text style={{ fontSize: 11.5, color: () => th().inkFaint, singleLine: true, noShrink: true }}>
                {countFn}
              </Text>
            </Show>
            <Spacer />
          </Row>
          {trailing}
        </Row>

        <PlumeCollapse key={`${key}-body`} open={openFn}>
          <Box style={{ width: "fill", padding: [0, 0, 12, 0] }}>{body}</Box>
        </PlumeCollapse>
      </Column>
    )
  }

  // 统一单行基准高度为 20pt 并与芯片等高，避免切换 PR 时在纯文本与审查者/标签芯片间产生垂直跳动。
  const renderMetaRow = (iconName: string, labelFn: () => string, value: any) => (
    <Row style={{ width: "fill", gap: 12, align: "start" }}>
      <Row style={{ width: 104, height: 20, noShrink: true, gap: 8, align: "center" }}>
        <PlumeIcon name={iconName} size={13} tone="faint" />
        <Text style={{ fontSize: 12, color: () => th().inkFaint, singleLine: true }}>{labelFn}</Text>
      </Row>
      <Row
        style={{
          grow: 1,
          minWidth: 0,
          minHeight: 20,
          wrap: true,
          gap: 6,
          align: "center",
          alignContent: "center",
        }}
      >
        {value}
      </Row>
    </Row>
  )

  const renderStageSkeleton = () => (
    <Column
      key="pr-stage-sk"
      style={{
        grow: 1,
        minWidth: 0,
        width: "fill",
        height: "fill",
        background: () => th().shell,
      }}
    >
      <Row
        style={{
          width: "fill",
          height: 44,
          padding: [0, 16, 0, 16],
          gap: 8,
          align: "center",
          noShrink: true,
        }}
      >
        <PlumeSkeleton key="pr-sk-t1" shape="pill" width={54} height={22} />
        <PlumeSkeleton key="pr-sk-t2" shape="pill" width={54} height={22} />
        <Spacer />
        <PlumeSkeleton key="pr-sk-a1" shape="rect" width={24} height={24} />
        <PlumeSkeleton key="pr-sk-a2" shape="rect" width={24} height={24} />
      </Row>
      <Column style={{ width: "fill", padding: [8, 20, 20, 20], gap: 14 }}>
        <PlumeSkeleton key="pr-sk-h1" shape="text" widthPercent={62} height={20} />
        <PlumeSkeleton key="pr-sk-by" shape="text" widthPercent={42} height={12} />
        <Column style={{ width: "fill", gap: 10, paddingTop: 6 }}>
          <PlumeSkeleton key="pr-sk-m1" shape="text" widthPercent={55} height={12} />
          <PlumeSkeleton key="pr-sk-m2" shape="text" widthPercent={40} height={12} />
          <PlumeSkeleton key="pr-sk-m3" shape="text" widthPercent={48} height={12} />
        </Column>
        <Column style={{ width: "fill", gap: 8, paddingTop: 12 }}>
          <PlumeSkeleton key="pr-sk-b1" shape="text" widthPercent={90} height={12} />
          <PlumeSkeleton key="pr-sk-b2" shape="text" widthPercent={78} height={12} />
          <PlumeSkeleton key="pr-sk-b3" shape="text" widthPercent={64} height={12} />
        </Column>
      </Column>
    </Column>
  )

  const confirmTitle = () => {
    const p = pendingConfirm()
    if (!p) return ""
    if (p.action === "approve") return copy().confirmTitleApprove
    if (p.action === "request_changes") return copy().confirmTitleRequestChanges
    return copy().confirmTitleComment
  }

  return (
    <Row key="pr-page" style={{ width: "fill", height: "fill", background: () => th().shell }}>
      <Column style={{ grow: 1, minWidth: 0, height: "fill" }}>
        <Show when={isInitialPending}>{renderStageSkeleton()}</Show>

        <Show when={() => !isInitialPending() && !hasAccounts()}>
          <Box
            key="pr-signed-out-stage"
            style={{
              width: "fill",
              grow: 1,
              align: "center",
              justify: "center",
              padding: [24, 24, 24, 24],
            }}
          >
            <PlumeEmptyState
              key="pr-empty-signed-out"
              icon="git-pull-request"
              title={() => copy().emptyNoAccountsTitle}
              subtitle={() => copy().hostsSupported}
              actionLabel={() => copy().emptyAddAccount}
              actionTone="primary"
              onAction={() => void PlumeHost.rpcWithGesture("pr.open_settings", {})}
            />
          </Box>
        </Show>

        <Show when={() => !isInitialPending() && hasAccounts() && !selectedId()}>
          <Column key="pr-detail-empty" style={{ grow: 1, minWidth: 0, height: "fill" }}>
            <Box style={{ width: "fill", height: 44, noShrink: true }} />
            <Box
              style={{
                grow: 1,
                width: "fill",
                padding: [24, 24, 24, 24],
                align: "center",
                justify: "center",
              }}
            >
              <Text style={{ fontSize: 13, color: () => th().inkFaint, textAlign: "center" }}>
                {() => copy().selectHintTitle}
              </Text>
            </Box>
          </Column>
        </Show>

        <Show when={() => !isInitialPending() && hasAccounts() && Boolean(selectedId())}>
          <Column key="pr-detail-pane" style={{ grow: 1, minWidth: 0, height: "fill" }}>
            {/* 1. 44px 极简顶栏：摘要 / 代码两 Tab + 刷新 / 浏览器打开 / Agent 审查三个图标钮 */}
            <Row
              key="pr-detail-hdr"
              style={{
                width: "fill",
                height: 44,
                noShrink: true,
                padding: [0, 12, 0, 12],
                gap: 4,
                align: "center",
              }}
            >
              {(
                [
                  { id: "summary" as const, label: () => copy().tabSummary },
                  { id: "code" as const, label: () => copy().tabCode },
                ] as const
              ).map((tab) => {
                const isAct = () => detailTab() === tab.id
                return (
                  <Box
                    key={`pr-tab-${tab.id}`}
                    style={{
                      height: 26,
                      padding: [0, 10, 0, 10],
                      align: "center",
                      justify: "center",
                      noShrink: true,
                      radius: () => th().radiusBtn,
                      cursor: "pointer",
                      background: () => (isAct() ? inkTint(th(), 0.07, 0.12) : "transparent"),
                      hover: () => ({ background: th().cardHover }),
                      pressed: () => ({ background: th().elevated, scale: 0.985 }),
                    }}
                    onClick={() => setDetailTab(tab.id)}
                  >
                    <Text
                      style={{
                        fontSize: 13,
                        singleLine: true,
                        color: () => (isAct() ? th().ink : th().inkMuted),
                      }}
                    >
                      {() => tab.label()}
                    </Text>
                  </Box>
                )
              })}

              <Spacer />

              <PlumeIconButton
                key="pr-detail-reload-btn"
                icon="refresh-cw"
                size={26}
                iconSize={13}
                tooltip={() => copy().reloadDetail}
                disabled={() => Boolean(curEntry()?.loading)}
                onClick={() => void loadDetail(selectedId(), true)}
              />
              <Show when={() => Boolean(curSummary().url)}>
                <PlumeIconButton
                  key="pr-open-web-btn"
                  icon="external-link"
                  size={26}
                  iconSize={13}
                  tooltip={() => copy().openExternal}
                  onClick={() => openExternalSafe(curSummary().url || "")}
                />
              </Show>
              <PlumeIconButton
                key="pr-review-agent-btn"
                icon="bot"
                size={26}
                iconSize={13}
                active={chatOpen}
                tooltip={() => (chatOpen() ? copy().closeAssistant : copy().reviewWithAgent)}
                onClick={() => {
                  if (chatOpen()) {
                    setChatOpen(false)
                    return
                  }
                  void handleHandoffAgent(false)
                }}
              />
            </Row>

            {/* 2. 错误重试条 */}
            <Show when={() => Boolean(curEntry()?.errText)}>
              <Row
                key="pr-detail-err"
                style={{
                  noShrink: true,
                  width: "fill",
                  margin: [4, 16, 8, 16],
                  padding: [8, 12, 8, 12],
                  gap: 8,
                  align: "center",
                  borderWidth: 1,
                  radius: () => th().radiusBtn,
                  borderColor: () => th().line,
                }}
              >
                <Text style={{ fontSize: 12, lineHeight: 1.4, color: () => th().danger, grow: 1, minWidth: 0 }}>
                  {() => curEntry()?.errText || ""}
                </Text>
                <PlumeButton
                  key="pr-detail-retry"
                  text={() => copy().retry}
                  tone="outline"
                  size="xs"
                  onClick={() => void loadDetail(selectedId(), true)}
                />
              </Row>
            </Show>

            {/* 3. 主体区：摘要 / 代码 */}
            <Show when={() => detailTab() === "summary"}>
              <PlumeScrollView
                key="pr-detail-scroll"
                topInset={4}
                bottomInset={10}
                style={{ width: "fill", grow: 1, minHeight: 0 }}
              >
                <Column key="pr-summary-body" style={{ width: "fill", padding: [4, 20, 24, 20] }}>
                  {/* H1 标题 */}
                  <Text
                    selectable
                    style={{
                      fontSize: 18,
                      fontWeight: "semibold",
                      lineHeight: 1.35,
                      color: () => th().ink,
                    }}
                  >
                    {() => curSummary().title}
                  </Text>

                  {/* Byline：头像 + 作者 + · + 相对时间 + 仓库 #编号 */}
                  <Row
                    key="pr-byline"
                    style={{
                      width: "fill",
                      padding: [8, 0, 16, 0],
                      gap: 8,
                      align: "center",
                    }}
                  >
                    <Box
                      style={{
                        width: 17,
                        height: 17,
                        radius: 8.5,
                        align: "center",
                        justify: "center",
                        noShrink: true,
                        background: () => inkTint(th(), 0.055, 0.1),
                      }}
                    >
                      <PlumeIcon name="user" size={10} tone="muted" />
                    </Box>
                    <Show when={() => Boolean(curSummary().author)}>
                      <Text style={{ fontSize: 12, color: () => th().inkMuted, singleLine: true, noShrink: true }}>
                        {() => curSummary().author || ""}
                      </Text>
                    </Show>
                    <Show
                      when={() =>
                        Boolean(curEntry()?.meta?.createdAtUnix || curSummary().updatedAtUnix)
                      }
                    >
                      <Row style={{ gap: 8, align: "center", noShrink: true }}>
                        <Text style={{ fontSize: 12, color: () => th().inkFaint, singleLine: true }}>·</Text>
                        <Text style={{ fontSize: 12, color: () => th().inkFaint, singleLine: true }}>
                          {() =>
                            formatRelTime(
                              curEntry()?.meta?.createdAtUnix || curSummary().updatedAtUnix || 0,
                              copy(),
                            )
                          }
                        </Text>
                      </Row>
                    </Show>
                    <Text
                      style={{
                        fontSize: 12,
                        color: () => th().inkFaint,
                        singleLine: true,
                        shrink: 1,
                        minWidth: 0,
                      }}
                    >
                      {() => `${curSummary().repo || ""} #${curSummary().number || 0}`}
                    </Text>
                  </Row>

                  {/* 5 行对齐元数据网格 */}
                  <Column key="pr-meta-grid" style={{ width: "fill", gap: 8 }}>
                    {renderMetaRow(
                      "git-branch",
                      () => copy().metaBranch,
                      <>
                        <Show when={() => Boolean(curSummary().branchHead)}>
                          <Text
                            style={{
                              fontFamily: "monospace",
                              fontSize: 12,
                              color: () => th().ink,
                              singleLine: true,
                            }}
                          >
                            {() => curSummary().branchHead || ""}
                          </Text>
                        </Show>
                        <Show when={() => Boolean(curSummary().branchBase)}>
                          <Row style={{ gap: 6, align: "center" }}>
                            <Text style={{ fontSize: 12, color: () => th().inkFaint, singleLine: true }}>›</Text>
                            <Text
                              style={{
                                fontFamily: "monospace",
                                fontSize: 12,
                                color: () => th().inkMuted,
                                singleLine: true,
                              }}
                            >
                              {() => curSummary().branchBase || ""}
                            </Text>
                          </Row>
                        </Show>
                        <Show when={() => (curSummary().added || 0) > 0}>
                          <Text style={{ fontSize: 12, color: () => th().ok, singleLine: true }}>
                            {() => `+${curSummary().added || 0}`}
                          </Text>
                        </Show>
                        <Show when={() => (curSummary().removed || 0) > 0}>
                          <Text style={{ fontSize: 12, color: () => th().danger, singleLine: true }}>
                            {() => `-${curSummary().removed || 0}`}
                          </Text>
                        </Show>
                        <Show when={() => fileCount() > 0}>
                          <Text style={{ fontSize: 12, color: () => th().inkFaint, singleLine: true }}>
                            {() => copy().metaFiles(fileCount())}
                          </Text>
                        </Show>
                      </>,
                    )}

                    {renderMetaRow(
                      "users",
                      () => copy().metaReviewers,
                      <>
                        <Show when={() => reviewersList().length === 0}>
                          <Text style={{ fontSize: 12, color: () => th().inkFaint, singleLine: true }}>
                            {() => copy().metaNoReviewers}
                          </Text>
                        </Show>
                        <For each={reviewersList} keyFn={(rv: PRDetailMetaReviewer) => rv.login}>
                          {(rv: PRDetailMetaReviewer) => {
                            const vl = () => verdictLook(rv.state, copy(), th())
                            return (
                              <Row
                                style={{
                                  noShrink: true,
                                  height: 20,
                                  padding: [0, 6, 0, 6],
                                  gap: 4,
                                  align: "center",
                                  radius: () => th().radiusSM,
                                  background: () => th().card,
                                }}
                              >
                                <Text style={{ fontSize: 12, color: () => th().ink, singleLine: true }}>
                                  {rv.login}
                                </Text>
                                <Text style={{ fontSize: 12, color: () => vl().color, singleLine: true }}>
                                  {() => vl().label}
                                </Text>
                              </Row>
                            )
                          }}
                        </For>
                      </>,
                    )}

                    {renderMetaRow(
                      "message-square",
                      () => copy().metaComments,
                      <Text style={{ fontSize: 12, color: () => th().ink, singleLine: true }}>
                        {() => copy().metaCommentCount(commentCount())}
                      </Text>,
                    )}

                    {renderMetaRow(
                      "circle",
                      () => copy().sectionChecks,
                      <Text
                        style={{
                          fontSize: 12,
                          singleLine: true,
                          color: () =>
                            checksSummary(
                              checkStateFromItem(curSummary()),
                              curEntry()?.detail?.checks,
                              copy(),
                              th(),
                            ).color,
                        }}
                      >
                        {() =>
                          checksSummary(
                            checkStateFromItem(curSummary()),
                            curEntry()?.detail?.checks,
                            copy(),
                            th(),
                          ).text
                        }
                      </Text>,
                    )}

                    {renderMetaRow(
                      "git-pull-request",
                      () => copy().metaStatus,
                      <>
                        <Text style={{ fontSize: 12, color: () => th().ink, singleLine: true }}>
                          {() => mergeStatusLabel(curSummary(), curEntry()?.meta?.mergeable, copy())}
                        </Text>
                        <For each={labelsList} keyFn={(lb: string) => lb}>
                          {(lb: string) => (
                            <Box
                              style={{
                                noShrink: true,
                                height: 20,
                                padding: [0, 6, 0, 6],
                                align: "center",
                                justify: "center",
                                radius: () => th().radiusSM,
                                background: () => th().card,
                              }}
                            >
                              <Text style={{ fontSize: 11.5, color: () => th().inkMuted, singleLine: true }}>
                                {lb}
                              </Text>
                            </Box>
                          )}
                        </For>
                      </>,
                    )}
                  </Column>

                  {/* 详情正文加载骨架 */}
                  <Show when={() => Boolean(curEntry()?.loading) && !curEntry()?.detail}>
                    <Column key="pr-summary-sk" style={{ width: "fill", marginTop: 18, gap: 10 }}>
                      <PlumeSkeleton key="pr-sum-sk1" shape="text" widthPercent={88} height={12} />
                      <PlumeSkeleton key="pr-sum-sk2" shape="text" widthPercent={74} height={12} />
                      <PlumeSkeleton key="pr-sum-sk3" shape="text" widthPercent={60} height={12} />
                    </Column>
                  </Show>

                  {/* 3 个 Flat 折叠分区（零卡片边框，仅区与区之间 1px LineSoft 顶线） */}
                  <Show when={() => !curEntry()?.loading || Boolean(curEntry()?.detail)}>
                    <Column key="pr-summary-sections" style={{ width: "fill", margin: [16, 0, 12, 0] }}>
                      {renderFlatDisclosure(
                        "pr-sec-desc",
                        () => copy().sectionDescription,
                        () => "",
                        true,
                        summaryOpen,
                        () => setSummaryOpen(!summaryOpen()),
                        null,
                        <>
                          <Show when={() => Boolean((curEntry()?.detail?.body || "").trim())}>
                            <PlumeMarkdown source={() => curEntry()?.detail?.body || ""} />
                          </Show>
                          <Show when={() => !(curEntry()?.detail?.body || "").trim()}>
                            <Text style={{ fontSize: 13, color: () => th().inkFaint }}>
                              {() => copy().noDescription}
                            </Text>
                          </Show>
                        </>,
                      )}

                      <Show when={() => sortedChecks().length > 0}>
                        {renderFlatDisclosure(
                          "pr-sec-checks",
                          () => copy().sectionChecks,
                          () => String(sortedChecks().length),
                          false,
                          checksOpen,
                          () => setChecksOpen(!checksOpen()),
                          null,
                          <Column style={{ width: "fill" }}>
                            <For
                              each={sortedChecks}
                              keyFn={(ch: PRCheckItem) => `${ch.name}::${ch.status || ""}::${ch.conclusion || ""}`}
                            >
                              {(ch: PRCheckItem) => {
                                const [rowHover, setRowHover] = createSignal(false)
                                const st = checkStateFromCheck(ch)
                                const look = () => checkItemLook(st, copy(), th())
                                return (
                                  <Row
                                    key={`pr-chk-${ch.name}`}
                                    style={{
                                      width: "fill",
                                      height: 32,
                                      padding: [0, 4, 0, 4],
                                      gap: 10,
                                      align: "center",
                                      radius: () => th().radiusSM,
                                      hover: () => ({ background: th().cardHover }),
                                    }}
                                    onHover={(h: boolean) => setRowHover(h)}
                                  >
                                    <PlumeIcon name={() => look().icon} size={13} tone={() => look().tone} />
                                    <Text
                                      style={{
                                        grow: 1,
                                        minWidth: 0,
                                        fontSize: 13,
                                        singleLine: true,
                                        color: () => th().ink,
                                      }}
                                    >
                                      {ch.name}
                                    </Text>
                                    <Show when={() => Boolean(ch.url) && rowHover()}>
                                      <PlumeIconButton
                                        key={`pr-chk-url-${ch.name}`}
                                        icon="external-link"
                                        size={22}
                                        iconSize={12}
                                        tooltip={() => copy().openExternal}
                                        onClick={() => openExternalSafe(ch.url || "")}
                                      />
                                    </Show>
                                    <Text
                                      style={{
                                        fontSize: 12,
                                        singleLine: true,
                                        noShrink: true,
                                        color: () => look().color,
                                      }}
                                    >
                                      {() => look().label}
                                    </Text>
                                  </Row>
                                )
                              }}
                            </For>
                          </Column>,
                        )}
                      </Show>

                      <Show when={() => timelineEntries().length > 0}>
                        {renderFlatDisclosure(
                          "pr-sec-activity",
                          () => copy().sectionActivity,
                          () => String(timelineEntries().length),
                          false,
                          activityOpen,
                          () => setActivityOpen(!activityOpen()),
                          <Show when={() => Boolean(curSummary().url)}>
                            <PlumeIconButton
                              key="pr-act-ext"
                              icon="external-link"
                              size={22}
                              iconSize={12}
                              tooltip={() => copy().allInBrowser}
                              onClick={() => openExternalSafe(curSummary().url || "")}
                            />
                          </Show>,
                          <Column style={{ width: "fill", gap: 6 }}>
                            <For each={timelineEntries} keyFn={(e: TimelineEntry) => e.key}>
                              {(e: TimelineEntry) => {
                                if (e.kind === "opened" || e.kind === "commit") {
                                  return (
                                    <Row
                                      key={`pr-ev-${e.key}`}
                                      style={{
                                        width: "fill",
                                        padding: [4, 12, 4, 12],
                                        gap: 10,
                                        align: "center",
                                      }}
                                    >
                                      <PlumeIcon
                                        name={e.kind === "opened" ? "git-pull-request" : "git-commit"}
                                        size={13}
                                        tone={e.kind === "opened" ? "success" : "faint"}
                                      />
                                      <Text
                                        style={{
                                          grow: 1,
                                          minWidth: 0,
                                          fontSize: 13,
                                          singleLine: true,
                                          color: () => th().inkMuted,
                                        }}
                                      >
                                        {e.body}
                                      </Text>
                                      <Show when={() => e.kind === "commit" && Boolean(e.author)}>
                                        <Text
                                          style={{
                                            fontSize: 12,
                                            color: () => th().inkFaint,
                                            singleLine: true,
                                            noShrink: true,
                                          }}
                                        >
                                          {e.author}
                                        </Text>
                                      </Show>
                                      <Show when={() => Boolean(e.sha)}>
                                        <Text
                                          style={{
                                            fontFamily: "monospace",
                                            fontSize: 12,
                                            color: () => th().inkFaint,
                                            singleLine: true,
                                            noShrink: true,
                                          }}
                                        >
                                          {e.sha}
                                        </Text>
                                      </Show>
                                      <Show when={() => e.atUnix > 0}>
                                        <Text
                                          style={{
                                            fontSize: 12,
                                            color: () => th().inkFaint,
                                            singleLine: true,
                                            noShrink: true,
                                          }}
                                        >
                                          {() => formatRelTime(e.atUnix, copy())}
                                        </Text>
                                      </Show>
                                    </Row>
                                  )
                                }

                                const hasBody = Boolean(e.body.trim())
                                const isExp = () => Boolean(activityExp()[e.key]) && hasBody
                                const preview = firstBodyLine(e.body)
                                return (
                                  <Column
                                    key={`pr-cmt-${e.key}`}
                                    style={{
                                      width: "fill",
                                      borderWidth: 1,
                                      overflow: "clip",
                                      radius: () => th().radiusBtn,
                                      borderColor: () => th().lineSoft,
                                    }}
                                  >
                                    <Row
                                      key={`pr-cmt-hd-${e.key}`}
                                      style={{
                                        width: "fill",
                                        padding: [8, 12, 8, 12],
                                        gap: 8,
                                        align: "center",
                                        cursor: hasBody ? "pointer" : "default",
                                        hover: () => (hasBody ? { background: th().cardHover } : {}),
                                      }}
                                      onClick={() => {
                                        if (!hasBody) return
                                        setActivityExp((prev) => ({ ...prev, [e.key]: !prev[e.key] }))
                                      }}
                                    >
                                      <PlumeIcon
                                        key={`pr-cmt-chev-${e.key}`}
                                        name="chevron-right"
                                        size={12}
                                        tone="faint"
                                        rotate={() => (isExp() ? 90 : 0)}
                                      />
                                      <Box
                                        style={{
                                          width: 18,
                                          height: 18,
                                          radius: 9,
                                          align: "center",
                                          justify: "center",
                                          noShrink: true,
                                          background: () => inkTint(th(), 0.055, 0.1),
                                        }}
                                      >
                                        <PlumeIcon name="user" size={11} tone="muted" />
                                      </Box>
                                      <Text style={{ fontSize: 13, color: () => th().ink, singleLine: true, noShrink: true }}>
                                        {e.author}
                                      </Text>
                                      <Show when={() => Boolean(e.reviewState)}>
                                        <Text
                                          style={{
                                            fontSize: 12,
                                            color: () => th().inkFaint,
                                            singleLine: true,
                                            noShrink: true,
                                          }}
                                        >
                                          {() => verdictLook(e.reviewState, copy(), th()).label}
                                        </Text>
                                      </Show>
                                      <Show when={() => !isExp()}>
                                        <Text
                                          style={{
                                            grow: 1,
                                            minWidth: 0,
                                            fontSize: 12,
                                            singleLine: true,
                                            color: () => th().inkFaint,
                                          }}
                                        >
                                          {() => preview || copy().activityNoText}
                                        </Text>
                                      </Show>
                                      <Show when={isExp}>
                                        <Spacer />
                                      </Show>
                                      <Show when={() => e.atUnix > 0}>
                                        <Text
                                          style={{
                                            fontSize: 12,
                                            color: () => th().inkFaint,
                                            singleLine: true,
                                            noShrink: true,
                                          }}
                                        >
                                          {() => formatRelTime(e.atUnix, copy())}
                                        </Text>
                                      </Show>
                                    </Row>
                                    <PlumeCollapse key={`pr-cmt-body-${e.key}`} open={isExp}>
                                      <Box style={{ width: "fill", padding: [0, 12, 12, 12] }}>
                                        <PlumeMarkdown source={e.body} />
                                      </Box>
                                    </PlumeCollapse>
                                  </Column>
                                )
                              }}
                            </For>
                          </Column>,
                        )}
                      </Show>
                    </Column>

                    {/* 底部轻量「询问 Agent」ghost 按钮 */}
                    <Row style={{ width: "fill" }}>
                      <PlumeButton
                        key="pr-ask-agent-btn"
                        text={() => copy().askAgent}
                        icon="message-square"
                        iconSize={13}
                        tone="ghost"
                        size="sm"
                        onClick={() => void handleHandoffAgent(true)}
                      />
                    </Row>
                  </Show>
                </Column>
              </PlumeScrollView>
            </Show>

            <Show when={() => detailTab() === "code"}>
              <Show when={() => Boolean(curEntry()?.detail)}>
                <PRDiffSection
                  prId={selectedId}
                  detail={() => curEntry()!.detail!}
                  surfaceWidth={mainContentWidth}
                  invalidateSeq={invalidateSeq}
                  copy={copy}
                  th={th}
                />
              </Show>
              <Show when={() => !curEntry()?.detail && Boolean(curEntry()?.loading)}>
                <Column style={{ grow: 1, width: "fill", padding: [8, 20, 20, 20], gap: 10 }}>
                  <PlumeSkeleton key="pr-dsk-1" shape="text" widthPercent={45} height={14} />
                  <PlumeSkeleton key="pr-dsk-2" shape="rect" widthPercent={100} height={120} />
                </Column>
              </Show>
              <Show when={() => !curEntry()?.detail && !curEntry()?.loading}>
                <Box style={{ grow: 1, width: "fill", align: "center", justify: "center" }}>
                  <Text style={{ fontSize: 13, color: () => th().inkFaint }}>{() => copy().diffEmpty}</Text>
                </Box>
              </Show>
            </Show>

            {/* 4. 底部常驻评审条（融于 Shell 底色、切 Tab 不卸载不失焦、左批准/请求修改 ghost + 右唯一主按钮发表评论） */}
            <Column
              key="pr-review-bar"
              style={{
                width: "fill",
                noShrink: true,
                padding: [4, 16, 12, 16],
                gap: 6,
                background: () => th().shell,
              }}
            >
              <Show when={() => curDraft().errText !== ""}>
                <Text style={{ fontSize: 12, lineHeight: 1.4, color: () => th().danger }}>
                  {() => curDraft().errText}
                </Text>
              </Show>

              <PlumeTextField
                key="pr-review-ta"
                value={() => curDraft().body}
                multiline
                height={66}
                padX={12}
                padY={8}
                fontSize={13}
                placeholder={() => copy().reviewPlaceholder}
                disabled={() => curDraft().submitting}
                onChange={(next: string) => {
                  const id = selectedId()
                  if (!id) return
                  updateDraft(id, (cur) => ({ ...cur, body: next, editSeq: cur.editSeq + 1 }))
                }}
                onSubmit={() => requestReviewConfirm("comment")}
              />

              <Row key="pr-review-actions" style={{ width: "fill", align: "center", gap: 6 }}>
                <PlumeButton
                  key="pr-btn-approve"
                  text={() => copy().btnApprove}
                  icon="check"
                  iconSize={13}
                  tone="ghost"
                  size="sm"
                  disabled={() => curDraft().submitting}
                  onClick={() => requestReviewConfirm("approve")}
                />
                <PlumeButton
                  key="pr-btn-reqchanges"
                  text={() => copy().btnRequestChanges}
                  tooltip={() => copy().requestChangesTip}
                  icon="close"
                  iconSize={13}
                  tone="ghost"
                  size="sm"
                  disabled={() => curDraft().submitting}
                  onClick={() => requestReviewConfirm("request_changes")}
                />
                <Spacer />
                <PlumeButton
                  key="pr-btn-comment"
                  text={() => copy().btnPostComment}
                  icon="send-plane"
                  iconSize={13}
                  tone="primary"
                  size="sm"
                  disabled={() => curDraft().submitting}
                  onClick={() => requestReviewConfirm("comment")}
                />
              </Row>
            </Column>
          </Column>
        </Show>
      </Column>

      {/* 方案 1：右侧可收起审查助手（平时隐藏，点顶栏 Bot 图标或底部询问 Agent 展开并预填草稿不自动发送，已展开时再点顶栏 Bot 图标收起；左边缘支持左右拖拽调宽与双击复位） */}
      <Show when={chatOpen}>
        <Column
          key="pr-chat-drawer"
          style={{
            width: () => chatWidth(),
            height: "fill",
            borderWidth: [0, 0, 0, 1],
            borderColor: () => th().lineSoft,
            noShrink: true,
          }}
        >
          <PlumeResizer
            key="pr-chat-resizer"
            axis="horizontal"
            edge="left"
            invert
            hitSize={8}
            value={() => chatWidth()}
            min={260}
            max={() => Math.max(320, Math.min(720, (surfaceWidth() || 1000) - 320))}
            defaultSize={360}
            label={() => copy().assistantTitle}
            onChange={(v: number) => setChatWidth(v)}
            onCommit={(v: number) => {
              setChatWidth(v)
              patchPRCache({ chatWidth: v })
            }}
          />
          <Row
            style={{
              width: "fill",
              height: 44,
              padding: [0, 10, 0, 14],
              align: "center",
              gap: 6,
              noShrink: true,
              borderWidth: [0, 0, 1, 0],
              borderColor: () => th().lineSoft,
            }}
          >
            <PlumeIcon name="bot" size={14} tone="muted" />
            <Text style={{ grow: 1, minWidth: 0, fontSize: 13, fontWeight: "medium", color: () => th().ink }}>
              {() => copy().assistantTitle}
            </Text>
            <PlumeIconButton
              key="pr-chat-close"
              icon="close"
              size={24}
              iconSize={13}
              tooltip={() => copy().closeAssistant}
              onClick={() => setChatOpen(false)}
            />
          </Row>
          <Box style={{ width: "fill", grow: 1, minHeight: 0 }}>
            <PlumeChatPane
              key="pr-assistant-pane"
              paneId={ASSISTANT_PANE_ID}
              sessionId={assistantSessionId}
              title=""
              placeholder={() => copy().assistantPlaceholder}
              readOnly={false}
            />
          </Box>
        </Column>
      </Show>

      {/* 二次提交确认弹窗（冻结账号、仓库 #编号与正文预览快照） */}
      <PlumeConfirmDialog
        key="pr-review-confirm"
        open={() => pendingConfirm() !== null}
        width={460}
        title={confirmTitle}
        detail={() => {
          const p = pendingConfirm()
          return p ? copy().confirmMeta(p.accountLabel, p.repo, p.number) : ""
        }}
        cancelLabel={() => copy().confirmCancel}
        confirmLabel={() => copy().confirmSubmit}
        confirmTone={() => (pendingConfirm()?.action === "request_changes" ? "danger" : "primary")}
        onCancel={() => setPendingConfirm(null)}
        onConfirm={() => void executeConfirmedReview()}
      >
        <Box
          key="pr-confirm-body-box"
          style={{
            width: "fill",
            maxHeight: 180,
            padding: [10, 12, 10, 12],
            borderWidth: 1,
            overflow: "clip",
            radius: () => th().radiusSM,
            background: () => th().settingsCard,
            borderColor: () => th().settingsCardBorder || th().lineSoft,
          }}
        >
          <Text style={{ fontSize: 13, lineHeight: 1.5, color: () => th().ink }}>
            {() => {
              const txt = (pendingConfirm()?.body || "").trim()
              return txt || copy().confirmBodyEmpty
            }}
          </Text>
        </Box>
      </PlumeConfirmDialog>
    </Row>
  )
}
