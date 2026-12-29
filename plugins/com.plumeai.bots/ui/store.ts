import { createSignal } from "mygo/ui"
import { PlumeHost, onEvent } from "mygo/go"
import {
  AUTHOR_USER,
  BotPatch,
  BotRecord,
  GroupDraft,
  GroupMessage,
  GroupPatch,
  GroupRecord,
  HostModelInfo,
  HostProjectInfo,
  JOB_QUEUED,
  JOB_RUNNING,
  LOCAL_KEY,
  PendingProject,
  RPC,
  ReplyJob,
  ReplyRound,
  ComposerInsert,
  RequestFocus,
  ROUTE_JUDGING,
  SessionLive,
  SessionMeta,
  TAB_CHAT,
  TAB_CONFIG,
  TOPICS,
  isGroupID,
  visibleMsg,
} from "./types"
import {
  sortedBotIDs,
  sortedGroupIDs,
  textModels,
} from "./theme"

const EMPTY_META: SessionMeta = { updatedAt: 0 }
const EMPTY_LIVE: SessionLive = {}

export interface GroupConvState {
  gid: string
  msgs: () => GroupMessage[]
  rounds: () => ReplyRound[]
  active: () => boolean
  loaded: () => boolean
  pending: () => PendingProject | null
  draft: () => string
  setDraft: (v: string) => void
  atts: () => string[]
  setAtts: (v: string[]) => void
  sending: () => boolean
  sendErr: () => string
  want: () => RequestFocus
  focusRequest: (sessionId: string) => void
  editSeq: () => number
  editDraft: () => string
  setEditDraft: (v: string) => void
  editAtts: () => string[]
  editBusy: () => boolean
  editErr: () => string
  isRunning: () => boolean
  judgingOwner: () => string
  lastUserSeq: () => number
  canEdit: (seq: number) => boolean
  asking: (seq: number) => boolean
  replySession: (seq: number) => string
  waitingJobs: () => ReplyJob[]
  mergeQueuedBotIDs: () => string[]
  superseded: (m: GroupMessage) => boolean
  refresh: () => void
  send: () => void
  stop: (botId?: string) => void
  insert: () => ComposerInsert
  mention: (botId: string) => void
  retry: (seq: number) => Promise<void>
  confirmProject: (seq: number, accept: boolean) => void
  beginEdit: (m: GroupMessage) => void
  cancelEdit: () => void
  submitEdit: () => void
}

export interface BotsStore {
  bots: () => BotRecord[]
  groups: () => GroupRecord[]
  loaded: () => boolean
  groupsLoaded: () => boolean
  loadErr: () => string
  selected: () => string
  tab: () => number
  newBotOpen: () => boolean
  newGroupOpen: () => boolean
  deleteBotId: () => string
  deleteGroupId: () => string
  seenMap: () => Record<string, number>
  metaOf: (sessionId: string) => SessionMeta
  liveOf: (sessionId: string) => SessionLive
  botById: (id: string) => BotRecord | undefined
  groupById: (id: string) => GroupRecord | undefined
  botName: (id: string) => string
  groupBots: (g: GroupRecord) => BotRecord[]
  ownedGroupNames: (botId: string, sep: string) => string
  models: () => HostModelInfo[]
  defaultModel: () => string
  projects: () => HostProjectInfo[]
  unreadBot: (b: BotRecord) => boolean
  unreadGroup: (g: GroupRecord) => boolean
  markSeen: (id: string, at: number) => void
  requestLoad: () => void
  requestGroups: () => void
  selectItem: (id: string, tab?: number) => void
  setTab: (tab: number) => void
  openNewBot: () => void
  closeNewBot: () => void
  openNewGroup: () => void
  closeNewGroup: () => void
  setDeleteBotId: (id: string) => void
  setDeleteGroupId: (id: string) => void
  saveGroupDraft: (d: GroupDraft) => void
  takeGroupDraft: () => GroupDraft | null
  resumeGroupDraft: (newBotId?: string) => void
  applyBot: (b: BotRecord) => void
  removeBotLocal: (id: string) => void
  setPendingSkills: (id: string, n: number) => void
  completeCreateBot: (b: BotRecord, focus: boolean) => void
  patchBot: (patch: BotPatch) => Promise<BotRecord>
  deleteBot: (id: string) => Promise<void>
  reorderBots: (ids: string[]) => Promise<void>
  applyGroup: (g: GroupRecord) => void
  removeGroupLocal: (id: string) => void
  patchGroup: (patch: GroupPatch) => Promise<GroupRecord>
  createGroup: (name: string, members: string[], owner: string) => Promise<GroupRecord>
  deleteGroup: (id: string) => Promise<void>
  reorderGroups: (ids: string[]) => Promise<void>
  conv: (gid: string) => GroupConvState
  canRetry: (c: GroupConvState, m: GroupMessage) => boolean
  focusSession: (sessionId: string) => boolean
}

function readLocal<T>(key: string, fallback: T): T {
  try {
    const raw = (PlumeHost as any).getLocalState?.(key)
    return raw !== undefined && raw !== null ? (raw as T) : fallback
  } catch {
    return fallback
  }
}

function writeLocal(key: string, value: any): void {
  try {
    ;(PlumeHost as any).setLocalState?.(key, value)
  } catch {
    // ignore outside local-bus hosts
  }
}

function rpcErrText(err: any): string {
  if (!err) return ""
  if (typeof err === "string") return err
  if (typeof err.message === "string") return err.message
  return String(err)
}

export function createBotsStore(): BotsStore {
  const [bots, setBots] = createSignal<BotRecord[]>(readLocal<BotRecord[]>(LOCAL_KEY.bots, []))
  const [groups, setGroups] = createSignal<GroupRecord[]>(
    readLocal<GroupRecord[]>(LOCAL_KEY.groups, []),
  )
  const [loaded, setLoaded] = createSignal<boolean>(readLocal<boolean>(LOCAL_KEY.loaded, false))
  const [groupsLoaded, setGroupsLoaded] = createSignal<boolean>(
    readLocal<boolean>(LOCAL_KEY.groupsLoaded, false),
  )
  const [loadErr, setLoadErr] = createSignal<string>(readLocal<string>(LOCAL_KEY.loadErr, ""))
  const [selected, setSelected] = createSignal<string>(readLocal<string>(LOCAL_KEY.selected, ""))
  const [tab, setTabSig] = createSignal<number>(readLocal<number>(LOCAL_KEY.tab, TAB_CHAT))
  const [newBotOpen, setNewBotOpen] = createSignal<boolean>(
    readLocal<boolean>(LOCAL_KEY.newBot, false),
  )
  const [newGroupOpen, setNewGroupOpen] = createSignal<boolean>(
    readLocal<boolean>(LOCAL_KEY.newGroup, false),
  )
  const [deleteBotId, setDeleteBotIdSig] = createSignal<string>(
    readLocal<string>(LOCAL_KEY.deleteBot, ""),
  )
  const [deleteGroupId, setDeleteGroupIdSig] = createSignal<string>(
    readLocal<string>(LOCAL_KEY.deleteGroup, ""),
  )
  const [seenMap, setSeenMap] = createSignal<Record<string, number>>(
    readLocal<Record<string, number>>(LOCAL_KEY.seen, {}),
  )
  const [metas, setMetas] = createSignal<Record<string, SessionMeta>>(
    readLocal<Record<string, SessionMeta>>(LOCAL_KEY.metas, {}),
  )
  const [lives, setLives] = createSignal<Record<string, SessionLive>>(
    readLocal<Record<string, SessionLive>>(LOCAL_KEY.lives, {}),
  )

  let pendingFocusSession = ""
  let loadingBots = false
  let reloadBotsPending = false
  let loadingGroups = false
  let reloadGroupsPending = false
  const convMap = new Map<string, GroupConvState>()
  const draftBackup = new Map<string, string>()

  const hostModels = (): HostModelInfo[] => {
    try {
      return ((PlumeHost as any).models?.() || []) as HostModelInfo[]
    } catch {
      return []
    }
  }

  const hostDefaultModel = (): string => {
    try {
      const def = String((PlumeHost as any).defaultModel?.() || "")
      if (def) return def
      const list = textModels(hostModels())
      return list.length > 0 ? list[0].id : ""
    } catch {
      return ""
    }
  }

  const hostProjects = (): HostProjectInfo[] => {
    try {
      return ((PlumeHost as any).projects?.() || []) as HostProjectInfo[]
    } catch {
      return []
    }
  }

  const metaOf = (sessionId: string): SessionMeta => {
    if (!sessionId) return EMPTY_META
    return metas()[sessionId] || EMPTY_META
  }

  const liveOf = (sessionId: string): SessionLive => {
    if (!sessionId) return EMPTY_LIVE
    return lives()[sessionId] || EMPTY_LIVE
  }

  const botById = (id: string): BotRecord | undefined => {
    if (!id) return undefined
    return bots().find((b) => b.id === id)
  }

  const groupById = (id: string): GroupRecord | undefined => {
    if (!id || !isGroupID(id)) return undefined
    return groups().find((g) => g.id === id)
  }

  const botName = (id: string): string => botById(id)?.name || ""

  const groupBots = (g: GroupRecord): BotRecord[] => {
    const out: BotRecord[] = []
    for (const m of g.members || []) {
      const b = botById(m.botId)
      if (b) out.push(b)
    }
    return out
  }

  const ownedGroupNames = (botId: string, sep: string): string =>
    groups()
      .filter((g) => g.owner === botId)
      .map((g) => g.name)
      .join(sep)

  const syncSeen = (next: Record<string, number>): void => {
    setSeenMap(next)
    writeLocal(LOCAL_KEY.seen, next)
  }

  const markSeen = (id: string, at: number): void => {
    if (!id) return
    const cur = seenMap()
    if (cur[id] !== undefined && cur[id] >= at) return
    syncSeen({ ...cur, [id]: at })
  }

  const unreadBot = (b: BotRecord): boolean => {
    if (b.muted || selected() === b.id) return false
    const at = seenMap()[b.id]
    if (at === undefined) return false
    const m = metaOf(b.sessionId)
    return !m.running && (m.updatedAt || 0) > at
  }

  const unreadGroup = (g: GroupRecord): boolean => {
    if (g.muted || selected() === g.id) return false
    const at = seenMap()[g.id]
    if (at === undefined) return false
    return (g.lastAt || 0) > at
  }

  const setSelection = (id: string, nextTab: number): void => {
    if (selected() !== id) {
      // 正开着的对话不算未读；离开时记下看到了哪里。
      if (selected()) markSeen(selected(), Date.now())
      setSelected(id)
      writeLocal(LOCAL_KEY.selected, id)
    }
    if (tab() !== nextTab) {
      setTabSig(nextTab)
      writeLocal(LOCAL_KEY.tab, nextTab)
    }
  }

  const fallbackSelection = (botList: BotRecord[], groupList: GroupRecord[]): string => {
    const bIds = sortedBotIDs(botList, metaOf, "")
    if (bIds.length > 0) return bIds[0]
    const gIds = sortedGroupIDs(groupList, "")
    if (gIds.length > 0) return gIds[0]
    return ""
  }

  const focusSession = (sessionId: string): boolean => {
    const sid = String(sessionId || "").trim()
    if (!sid) return false
    for (const b of bots()) {
      if (b.sessionId === sid) {
        setSelection(b.id, TAB_CHAT)
        pendingFocusSession = ""
        return true
      }
    }
    for (const g of groups()) {
      for (const m of g.members || []) {
        if (m.sessionId === sid) {
          setSelection(g.id, TAB_CHAT)
          pendingFocusSession = ""
          return true
        }
        if ((m.sessions || []).some((s) => s.sessionId === sid)) {
          setSelection(g.id, TAB_CHAT)
          pendingFocusSession = ""
          return true
        }
      }
    }
    pendingFocusSession = sid
    return false
  }

  const ensureSelection = (
    botList: BotRecord[],
    groupList: GroupRecord[],
    botsReady = loaded(),
    groupsReady = groupsLoaded(),
  ): void => {
    if (pendingFocusSession) {
      if (focusSession(pendingFocusSession)) return
      if (botsReady && groupsReady) pendingFocusSession = ""
    }
    const sel = selected()
    if (sel && botList.some((b) => b.id === sel)) return
    if (sel && isGroupID(sel) && !groupsReady) return
    if (sel && groupList.some((g) => g.id === sel)) return
    // Wait for bots.list before falling back to a group so initial default always prefers partners.
    if (!botsReady && botList.length === 0) return
    setSelection(fallbackSelection(botList, groupList), TAB_CHAT)
  }

  const applyBot = (rec: BotRecord): void => {
    const cur = bots()
    const idx = cur.findIndex((x) => x.id === rec.id)
    const clean: BotRecord = {
      ...rec,
      instructions: "",
      pendingSkills: idx >= 0 && rec.pendingSkills === undefined ? cur[idx].pendingSkills : rec.pendingSkills,
    }
    const next = idx >= 0 ? [...cur.slice(0, idx), clean, ...cur.slice(idx + 1)] : [...cur, clean]
    setBots(next)
    writeLocal(LOCAL_KEY.bots, next)
  }

  const removeBotLocal = (id: string): void => {
    const next = bots().filter((x) => x.id !== id)
    setBots(next)
    writeLocal(LOCAL_KEY.bots, next)
    const curSeen = { ...seenMap() }
    delete curSeen[id]
    syncSeen(curSeen)
    if (selected() === id) {
      setSelection(fallbackSelection(next, groups()), TAB_CHAT)
    }
  }

  const setPendingSkills = (id: string, n: number): void => {
    const cur = bots()
    const idx = cur.findIndex((x) => x.id === id)
    if (idx < 0 || (cur[idx].pendingSkills || 0) === n) return
    const next = [...cur]
    next[idx] = { ...cur[idx], pendingSkills: n }
    setBots(next)
    writeLocal(LOCAL_KEY.bots, next)
  }

  const completeCreateBot = (b: BotRecord, focus: boolean): void => {
    applyBot(b)
    markSeen(b.id, b.createdAt || Date.now())
    if (focus) {
      setSelection(b.id, TAB_CHAT)
    }
  }

  const patchBot = async (patch: BotPatch): Promise<BotRecord> => {
    const res = (await PlumeHost.rpc(RPC.update, patch)) as { bot: BotRecord }
    if (res?.bot) applyBot(res.bot)
    return res.bot
  }

  const deleteBot = async (id: string): Promise<void> => {
    await PlumeHost.rpc(RPC.delete, { id })
    removeBotLocal(id)
    requestGroups()
  }

  const reorderBots = async (ids: string[]): Promise<void> => {
    const res = (await PlumeHost.rpc(RPC.reorder, { ids })) as { bots?: BotRecord[] }
    if (Array.isArray(res?.bots)) {
      setBots(res.bots)
      writeLocal(LOCAL_KEY.bots, res.bots)
    } else {
      requestLoad()
    }
  }

  const applyGroup = (g: GroupRecord): void => {
    const cur = groups()
    const idx = cur.findIndex((x) => x.id === g.id)
    const next = idx >= 0 ? [...cur.slice(0, idx), g, ...cur.slice(idx + 1)] : [...cur, g]
    setGroups(next)
    writeLocal(LOCAL_KEY.groups, next)
  }

  const removeGroupLocal = (id: string): void => {
    const next = groups().filter((x) => x.id !== id)
    setGroups(next)
    writeLocal(LOCAL_KEY.groups, next)
    convMap.delete(id)
    draftBackup.delete(id)
    const curSeen = { ...seenMap() }
    delete curSeen[id]
    syncSeen(curSeen)
    if (selected() === id) {
      setSelection(fallbackSelection(bots(), next), TAB_CHAT)
    }
  }

  const patchGroup = async (patch: GroupPatch): Promise<GroupRecord> => {
    const res = (await PlumeHost.rpc(RPC.groupsUpdate, patch)) as { group: GroupRecord }
    if (res?.group) applyGroup(res.group)
    return res.group
  }

  const createGroup = async (
    name: string,
    members: string[],
    owner: string,
  ): Promise<GroupRecord> => {
    const res = (await PlumeHost.rpc(RPC.groupsCreate, { name, members, owner })) as {
      group: GroupRecord
    }
    if (res?.group) {
      applyGroup(res.group)
      markSeen(res.group.id, res.group.createdAt || Date.now())
      setSelection(res.group.id, TAB_CHAT)
    }
    return res.group
  }

  const deleteGroup = async (id: string): Promise<void> => {
    await PlumeHost.rpc(RPC.groupsDelete, { id })
    removeGroupLocal(id)
  }

  const reorderGroups = async (ids: string[]): Promise<void> => {
    const res = (await PlumeHost.rpc(RPC.reorder, { groupIds: ids })) as { groups?: GroupRecord[] }
    if (Array.isArray(res?.groups)) {
      setGroups(res.groups)
      writeLocal(LOCAL_KEY.groups, res.groups)
    } else {
      requestGroups()
    }
  }

  const requestLoad = (): void => {
    if (loadingBots) {
      reloadBotsPending = true
      return
    }
    loadingBots = true
    void PlumeHost.rpc(RPC.list, {})
      .then((raw: any) => {
        const list = Array.isArray(raw?.bots) ? (raw.bots as BotRecord[]) : []
        if (raw?.metas && typeof raw.metas === "object") {
          const merged = { ...metas(), ...(raw.metas as Record<string, SessionMeta>) }
          setMetas(merged)
          writeLocal(LOCAL_KEY.metas, merged)
        }
        setLoadErr("")
        writeLocal(LOCAL_KEY.loadErr, "")
        setBots(list)
        writeLocal(LOCAL_KEY.bots, list)
        setLoaded(true)
        writeLocal(LOCAL_KEY.loaded, true)

        const curSeen = { ...seenMap() }
        let seenChanged = false
        for (const b of list) {
          if (curSeen[b.id] === undefined) {
            curSeen[b.id] = metaOf(b.sessionId).updatedAt || b.createdAt || 0
            seenChanged = true
          }
        }
        if (seenChanged) syncSeen(curSeen)
        ensureSelection(list, groups(), true, groupsLoaded())
      })
      .catch((err: any) => {
        const msg = rpcErrText(err)
        setLoadErr(msg)
        writeLocal(LOCAL_KEY.loadErr, msg)
      })
      .finally(() => {
        loadingBots = false
        if (reloadBotsPending) {
          reloadBotsPending = false
          requestLoad()
        }
      })
  }

  const requestGroups = (): void => {
    if (loadingGroups) {
      reloadGroupsPending = true
      return
    }
    loadingGroups = true
    void PlumeHost.rpc(RPC.groupsList, {})
      .then((raw: any) => {
        const list = Array.isArray(raw?.groups) ? (raw.groups as GroupRecord[]) : []
        setGroups(list)
        writeLocal(LOCAL_KEY.groups, list)
        setGroupsLoaded(true)
        writeLocal(LOCAL_KEY.groupsLoaded, true)

        const curSeen = { ...seenMap() }
        let seenChanged = false
        for (const g of list) {
          if (curSeen[g.id] === undefined) {
            curSeen[g.id] = Math.max(g.lastAt || 0, g.createdAt || 0)
            seenChanged = true
          }
        }
        if (seenChanged) syncSeen(curSeen)
        ensureSelection(bots(), list, loaded(), true)
      })
      .catch(() => {})
      .finally(() => {
        loadingGroups = false
        if (reloadGroupsPending) {
          reloadGroupsPending = false
          requestGroups()
        }
      })
  }

  const createGroupConv = (gid: string): GroupConvState => {
    const [msgs, setMsgs] = createSignal<GroupMessage[]>([])
    const [rounds, setRounds] = createSignal<ReplyRound[]>([])
    const [active, setActive] = createSignal<boolean>(false)
    const [convLoaded, setConvLoaded] = createSignal<boolean>(false)
    const [pending, setPending] = createSignal<PendingProject | null>(null)
    const [draft, setDraftSig] = createSignal<string>(draftBackup.get(gid) || "")
    const [atts, setAtts] = createSignal<string[]>([])
    const [sending, setSending] = createSignal<boolean>(false)
    const [sendErr, setSendErr] = createSignal<string>("")
    const [want, setWant] = createSignal<RequestFocus>({ sessionId: "", seq: 0 })
    const [insert, setInsert] = createSignal<ComposerInsert>({ text: "", seq: 0 })

    const [editSeq, setEditSeq] = createSignal<number>(0)
    const [editDraft, setEditDraft] = createSignal<string>("")
    const [editAtts, setEditAtts] = createSignal<string[]>([])
    const [editBusy, setEditBusy] = createSignal<boolean>(false)
    const [editErr, setEditErr] = createSignal<string>("")

    let msgEpoch = 0
    let mGen = 0
    let sGen = 0
    let mLoading = false
    let mPending = false
    let sLoading = false
    let sPending = false
    let editReqSeq = 0
    let editReqID = ""
    let editReqText = ""

    const setDraft = (v: string): void => {
      setDraftSig(v)
      if (v.trim()) draftBackup.set(gid, v)
      else draftBackup.delete(gid)
    }

    const lastUserSeq = (): number => {
      const list = msgs()
      for (let i = list.length - 1; i >= 0; i--) {
        if (list[i].author === AUTHOR_USER) return list[i].seq
      }
      return 0
    }

    const isRunning = (): boolean => {
      if (active()) return true
      for (const r of rounds()) {
        if (r.route && r.route.state === ROUTE_JUDGING) return true
        for (const j of r.jobs || []) {
          if (j.state === JOB_QUEUED || j.state === JOB_RUNNING) return true
        }
      }
      return false
    }

    const judgingOwner = (): string => {
      const rs = rounds()
      if (rs.length === 0) return ""
      const rt = rs[rs.length - 1].route
      return rt && rt.state === ROUTE_JUDGING ? rt.owner : ""
    }

    const canEdit = (seq: number): boolean => seq > 0 && !isRunning() && lastUserSeq() === seq

    const clearEdit = (): void => {
      setEditSeq(0)
      setEditDraft("")
      setEditAtts([])
      setEditBusy(false)
      setEditErr("")
      editReqID = ""
      editReqText = ""
    }

    const mergeMessages = (have: GroupMessage[], fresh: GroupMessage[]): GroupMessage[] => {
      if (!fresh || fresh.length === 0) return have
      const out = have.slice()
      let lastSeq = out.length > 0 ? out[out.length - 1].seq : 0
      for (const m of fresh) {
        if (m.seq > lastSeq) {
          out.push(m)
          lastSeq = m.seq
        }
      }
      return out
    }

    const loadMessages = (): void => {
      if (mLoading) {
        mPending = true
        return
      }
      mLoading = true
      const reqGen = mGen
      const cur = msgs()
      const after = cur.length > 0 ? cur[cur.length - 1].seq : 0
      const args: Record<string, any> = { id: gid, after }
      if (msgEpoch > 0) args.epoch = msgEpoch
      void PlumeHost.rpc(RPC.groupMessages, args)
        .then((res: any) => {
          if (reqGen !== mGen) return
          const resEpoch = Number(res?.epoch || 0)
          if (resEpoch >= msgEpoch) {
            const incoming = Array.isArray(res?.messages) ? (res.messages as GroupMessage[]) : []
            if (res?.replace) {
              setMsgs(incoming)
              const es = editSeq()
              if (es > 0 && !incoming.some((m) => m.seq === es && m.author === AUTHOR_USER)) {
                clearEdit()
              }
            } else {
              setMsgs(mergeMessages(msgs(), incoming))
            }
            msgEpoch = Math.max(msgEpoch, resEpoch)
            setConvLoaded(true)
          }
        })
        .catch(() => {})
        .finally(() => {
          mLoading = false
          if (mPending) {
            mPending = false
            loadMessages()
          }
        })
    }

    const loadState = (): void => {
      if (sLoading) {
        sPending = true
        return
      }
      sLoading = true
      const reqGen = sGen
      void PlumeHost.rpc(RPC.groupState, { id: gid })
        .then((res: any) => {
          if (reqGen !== sGen) return
          const resEpoch = Number(res?.epoch || 0)
          if (res?.lives && typeof res.lives === "object") {
            const merged = { ...lives(), ...(res.lives as Record<string, SessionLive>) }
            setLives(merged)
            writeLocal(LOCAL_KEY.lives, merged)
          }
          if (resEpoch >= msgEpoch) {
            let needMsgs = false
            if (resEpoch > msgEpoch) {
              mGen++
              mLoading = false
              mPending = false
              needMsgs = true
            }
            setRounds(Array.isArray(res?.rounds) ? (res.rounds as ReplyRound[]) : [])
            setActive(Boolean(res?.active))
            setPending(res?.pendingProject || null)
            if (needMsgs) loadMessages()
          }
        })
        .catch(() => {})
        .finally(() => {
          sLoading = false
          if (sPending) {
            sPending = false
            loadState()
          }
        })
    }

    const refresh = (): void => {
      loadMessages()
      loadState()
    }

    const knownProjectsPayload = () =>
      hostProjects().map((p) => ({ id: p.id, name: p.name, path: p.path }))

    const send = (): void => {
      const text = draft().trim()
      const files = atts()
      if ((!text && files.length === 0) || !groupById(gid) || sending()) return
      setSending(true)
      setSendErr("")
      // 先清空输入框再发，发送途中接着打的字不会被抹掉；没发出去时把原文放回来。
      setDraft("")
      setAtts([])
      void PlumeHost.rpc(RPC.groupSend, {
        id: gid,
        text,
        attachments: files,
        knownProjects: knownProjectsPayload(),
      })
        .then((res: any) => {
          const msg = res?.message as GroupMessage | undefined
          const epoch = Number(res?.epoch || 0)
          if (msg && msg.seq > 0 && epoch >= msgEpoch) {
            setMsgs(mergeMessages(msgs(), [msg]))
            msgEpoch = Math.max(msgEpoch, epoch)
          }
          refresh()
          requestGroups()
        })
        .catch((err: any) => {
          const typed = draft().trim()
          setDraft(typed ? `${text}\n${typed}` : text)
          setAtts([...files, ...atts().filter((p) => !files.includes(p))])
          setSendErr(rpcErrText(err))
        })
        .finally(() => {
          setSending(false)
        })
    }

    const stop = (botId = ""): void => {
      void PlumeHost.rpc(RPC.groupStop, { id: gid, botId })
        .catch(() => {})
        .finally(() => loadState())
    }

    // mention 把“@名字 ”插到输入框光标处并聚焦；已经提到过它时只聚焦。
    const mention = (botId: string): void => {
      const name = botName(botId)
      if (!name) return
      const tag = `@${name}`
      setInsert((prev) => ({
        text: draft().includes(tag) ? "" : `${tag} `,
        seq: prev.seq + 1,
      }))
    }

    const retry = async (seq: number): Promise<void> => {
      try {
        await PlumeHost.rpc(RPC.groupRetry, { id: gid, seq })
      } finally {
        loadState()
      }
    }

    const confirmProject = (seq: number, accept: boolean): void => {
      const cur = pending()
      if (!cur || cur.seq !== seq) return
      setPending(null)
      void PlumeHost.rpc(RPC.groupProjectConfirm, { id: gid, seq, accept })
        .catch((err: any) => {
          setSendErr(rpcErrText(err))
        })
        .finally(() => {
          refresh()
          requestGroups()
        })
    }

    const beginEdit = (m: GroupMessage): void => {
      if (m.author !== AUTHOR_USER || !canEdit(m.seq) || editBusy()) return
      setEditSeq(m.seq)
      setEditDraft(m.text)
      setEditAtts([...(m.attachments || [])])
      setEditErr("")
      setEditBusy(false)
      editReqText = m.text
      editReqSeq++
      editReqID = `${gid}-edit-${m.seq}-${editReqSeq}`
    }

    const cancelEdit = (): void => {
      if (editBusy()) return
      clearEdit()
    }

    const submitEdit = (): void => {
      const es = editSeq()
      if (es <= 0 || editBusy() || !groupById(gid)) return
      const text = editDraft().trim()
      const files = [...editAtts()]
      if (!text && files.length === 0) return
      if (text !== editReqText || !editReqID) {
        editReqText = text
        editReqSeq++
        editReqID = `${gid}-edit-${es}-${editReqSeq}`
      }
      setEditBusy(true)
      setEditErr("")
      void PlumeHost.rpc(RPC.groupSend, {
        id: gid,
        text,
        attachments: files,
        knownProjects: knownProjectsPayload(),
        editSeq: es,
        requestId: editReqID,
      })
        .then((res: any) => {
          const replacement = res?.message as GroupMessage | undefined
          const kept = msgs().filter((m) => m.seq < es)
          if (replacement && replacement.seq > 0) kept.push(replacement)
          setMsgs(kept)
          setRounds(rounds().filter((r) => r.seq < es))
          const p = pending()
          if (p && p.seq >= es) setPending(null)
          clearEdit()
          msgEpoch = Math.max(msgEpoch, Number(res?.epoch || 0))
          mGen++
          sGen++
          mLoading = false
          mPending = false
          sLoading = false
          sPending = false
          requestGroups()
          refresh()
        })
        .catch((err: any) => {
          setEditBusy(false)
          setEditErr(rpcErrText(err))
        })
    }

    const latestJobs = (state: string): ReplyJob[] => {
      const out: ReplyJob[] = []
      for (const r of rounds()) {
        for (const j of r.jobs || []) {
          if (j.state === state) out.push(j)
        }
      }
      out.sort((a, b) => a.id - b.id)
      return out
    }

    const waitingJobs = (): ReplyJob[] => {
      const seen = new Set<string>()
      const out: ReplyJob[] = []
      for (const j of latestJobs(JOB_QUEUED)) {
        if (j.merge || seen.has(j.botId)) continue
        seen.add(j.botId)
        out.push(j)
      }
      return out
    }

    const mergeQueuedBotIDs = (): string[] => {
      const out: string[] = []
      for (const j of latestJobs(JOB_QUEUED)) {
        if (j.merge && !out.includes(j.botId)) out.push(j.botId)
      }
      return out
    }

    const replySession = (seq: number): string => {
      for (const r of rounds()) {
        for (const j of r.jobs || []) {
          if (j.replySeq === seq) return j.sessionId || ""
        }
      }
      return ""
    }

    const superseded = (m: GroupMessage): boolean =>
      msgs().some(
        (x) =>
          visibleMsg(x) &&
          x.seq > m.seq &&
          x.author === m.author &&
          x.replyTo === m.replyTo,
      )

    return {
      gid,
      msgs,
      rounds,
      active,
      loaded: convLoaded,
      pending,
      draft,
      setDraft,
      atts,
      setAtts,
      sending,
      sendErr,
      want,
      focusRequest: (sessionId: string) =>
        setWant((prev) => ({ sessionId, seq: prev.seq + 1 })),
      editSeq,
      editDraft,
      setEditDraft,
      editAtts,
      editBusy,
      editErr,
      isRunning,
      judgingOwner,
      lastUserSeq,
      canEdit,
      asking: (seq: number) => (pending()?.seq || 0) === seq,
      replySession,
      waitingJobs,
      mergeQueuedBotIDs,
      superseded,
      refresh,
      send,
      stop,
      insert,
      mention,
      retry,
      confirmProject,
      beginEdit,
      cancelEdit,
      submitEdit,
    }
  }

  const conv = (gid: string): GroupConvState => {
    let c = convMap.get(gid)
    if (!c) {
      c = createGroupConv(gid)
      convMap.set(gid, c)
    }
    return c
  }

  const canRetry = (c: GroupConvState, m: GroupMessage): boolean => {
    const g = groupById(c.gid)
    if (!g || !(g.members || []).some((x) => x.botId === m.author)) return false
    if (c.superseded(m)) return false
    for (const r of c.rounds()) {
      for (const j of r.jobs || []) {
        if (
          j.botId === m.author &&
          j.trigger === m.replyTo &&
          (j.state === JOB_QUEUED || j.state === JOB_RUNNING)
        ) {
          return false
        }
      }
    }
    return true
  }

  // Subscribe to backend events + cross-slot local bus updates.
  onEvent(TOPICS.changed, () => {
    requestLoad()
    requestGroups()
  })

  onEvent(TOPICS.groupActivity, (payload: any) => {
    requestGroups()
    const gid = String(payload?.groupId || "").trim()
    const existing = gid ? convMap.get(gid) : undefined
    if (existing) existing.refresh()
  })

  onEvent(TOPICS.sessionLive, (payload: any) => {
    const sid = String(payload?.sessionId || "").trim()
    if (!sid) return
    if (payload?.meta) {
      const next = { ...metas(), [sid]: payload.meta as SessionMeta }
      setMetas(next)
      writeLocal(LOCAL_KEY.metas, next)
    }
    if (payload?.live) {
      const next = { ...lives(), [sid]: payload.live as SessionLive }
      setLives(next)
      writeLocal(LOCAL_KEY.lives, next)
    }
  })

  onEvent("localState", (ev: any) => {
    const k = String(ev?.key || "")
    const v = ev?.value
    switch (k) {
      case LOCAL_KEY.bots:
        if (Array.isArray(v)) setBots(v as BotRecord[])
        break
      case LOCAL_KEY.groups:
        if (Array.isArray(v)) setGroups(v as GroupRecord[])
        break
      case LOCAL_KEY.loaded:
        setLoaded(Boolean(v))
        break
      case LOCAL_KEY.groupsLoaded:
        setGroupsLoaded(Boolean(v))
        break
      case LOCAL_KEY.loadErr:
        setLoadErr(String(v || ""))
        break
      case LOCAL_KEY.selected:
        setSelected(String(v || ""))
        break
      case LOCAL_KEY.tab:
        setTabSig(Number(v || TAB_CHAT))
        break
      case LOCAL_KEY.seen:
        if (v && typeof v === "object") setSeenMap(v as Record<string, number>)
        break
      case LOCAL_KEY.metas:
        if (v && typeof v === "object") setMetas(v as Record<string, SessionMeta>)
        break
      case LOCAL_KEY.lives:
        if (v && typeof v === "object") setLives(v as Record<string, SessionLive>)
        break
      case LOCAL_KEY.newBot:
        setNewBotOpen(Boolean(v))
        break
      case LOCAL_KEY.newGroup:
        setNewGroupOpen(Boolean(v))
        break
      case LOCAL_KEY.deleteBot:
        setDeleteBotIdSig(String(v || ""))
        break
      case LOCAL_KEY.deleteGroup:
        setDeleteGroupIdSig(String(v || ""))
        break
    }
  })

  return {
    bots,
    groups,
    loaded,
    groupsLoaded,
    loadErr,
    selected,
    tab,
    newBotOpen,
    newGroupOpen,
    deleteBotId,
    deleteGroupId,
    seenMap,
    metaOf,
    liveOf,
    botById,
    groupById,
    botName,
    groupBots,
    ownedGroupNames,
    models: hostModels,
    defaultModel: hostDefaultModel,
    projects: hostProjects,
    unreadBot,
    unreadGroup,
    markSeen,
    requestLoad,
    requestGroups,
    selectItem: (id: string, nextTab = TAB_CHAT) => setSelection(id, nextTab),
    setTab: (nextTab: number) => {
      setTabSig(nextTab)
      writeLocal(LOCAL_KEY.tab, nextTab)
    },
    openNewBot: () => {
      setNewBotOpen(true)
      writeLocal(LOCAL_KEY.newBot, true)
    },
    closeNewBot: () => {
      setNewBotOpen(false)
      writeLocal(LOCAL_KEY.newBot, false)
    },
    openNewGroup: () => {
      setNewGroupOpen(true)
      writeLocal(LOCAL_KEY.newGroup, true)
    },
    closeNewGroup: () => {
      setNewGroupOpen(false)
      writeLocal(LOCAL_KEY.newGroup, false)
    },
    setDeleteBotId: (id: string) => {
      setDeleteBotIdSig(id)
      writeLocal(LOCAL_KEY.deleteBot, id)
    },
    setDeleteGroupId: (id: string) => {
      setDeleteGroupIdSig(id)
      writeLocal(LOCAL_KEY.deleteGroup, id)
    },
    saveGroupDraft: (d: GroupDraft) => {
      writeLocal(LOCAL_KEY.groupDraft, d)
    },
    takeGroupDraft: (): GroupDraft | null => {
      const cur = readLocal<GroupDraft | null>(LOCAL_KEY.groupDraft, null)
      if (cur) writeLocal(LOCAL_KEY.groupDraft, null)
      return cur
    },
    resumeGroupDraft: (newBotId?: string) => {
      const cur = readLocal<GroupDraft | null>(LOCAL_KEY.groupDraft, null)
      if (!cur) return
      const next: GroupDraft = {
        name: cur.name,
        owner: cur.owner,
        picked: newBotId ? [...cur.picked, newBotId] : [...cur.picked],
      }
      writeLocal(LOCAL_KEY.groupDraft, next)
      setNewGroupOpen(true)
      writeLocal(LOCAL_KEY.newGroup, true)
    },
    applyBot,
    removeBotLocal,
    setPendingSkills,
    completeCreateBot,
    patchBot,
    deleteBot,
    reorderBots,
    applyGroup,
    removeGroupLocal,
    patchGroup,
    createGroup,
    deleteGroup,
    reorderGroups,
    conv,
    canRetry,
    focusSession,
  }
}
