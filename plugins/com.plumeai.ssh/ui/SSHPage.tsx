import { Column, Row, Box, Show, createSignal, createMemo, createEffect } from "mygo/ui"
import {
  PlumeHost,
  PlumeEmptyState,
  PlumeFileDropZone,
  PlumeTerminal,
  useSignal,
  onEvent,
} from "mygo/go"
import {
  copyForLocale,
  type ConnectErrorState,
  type PendingConnect,
  type SSHMetrics,
  type SSHSession,
  type SSHStateSnapshot,
  type SSHTransfer,
} from "./i18n"
import { ConnectingStage, syncPendingList } from "./ConnectingStage"
import {
  AssistantSidebarPane,
  ConnectErrorBanner,
  DisconnectedBar,
  InfoNoticeBanner,
  MetricsBar,
  PageTopBar,
} from "./PageBanners"
import { SFTPDrawer } from "./SFTPDrawer"
import {
  DEFAULT_TERMINAL_THEME_ID,
  defaultTheme,
  normalizeTerminalThemeId,
  resolveTerminalThemeJSON,
  type ThemeTokens,
} from "./theme"

const ASSISTANT_WIDE_WIDTH = 340
const ASSISTANT_NARROW_WIDTH = 290
const ASSISTANT_COMPACT_AT = 1080

function defaultSFTPHeightForSurface(totalH: number): number {
  if (!totalH || totalH <= 0) return 244
  return Math.min(280, Math.max(180, Math.round(totalH * 0.36)))
}

const SSH_VIEW_CACHE_KEY = "ssh-ws"

function loadSSHViewCache(): SSHStateSnapshot | null {
  try {
    const raw = (PlumeHost as any).loadViewCache?.(SSH_VIEW_CACHE_KEY)
    return raw && typeof raw === "object" ? (raw as SSHStateSnapshot) : null
  } catch {
    return null
  }
}

function patchSSHViewCache(patch: Partial<SSHStateSnapshot>) {
  try {
    const prev = loadSSHViewCache() || ({} as SSHStateSnapshot)
    ;(PlumeHost as any).saveViewCache?.(SSH_VIEW_CACHE_KEY, { ...prev, ...patch })
  } catch {
    // 宿主不支持或快照超限时静默回落至常规异步拉取
  }
}

// SSHPage 1:1 对齐原版主舞台（page.go + terminal_pane.go）：
// 中栏（38px 顶栏标签条 + 28px 独立监控条 + 受管终端画布 + 被动断连保活重连条 + 底部 SFTP 抽屉）+ 右栏（响应式/可拖拽运维助手）。
export default function SSHPage() {
  const [hostLocale] = useSignal<string>("locale")
  const [themeSig] = useSignal<ThemeTokens>("theme")
  const [windowActive] = useSignal<boolean>("windowActive")
  const [windowHidden] = useSignal<boolean>("windowHidden")
  const [surfaceVisible] = useSignal<boolean>("surfaceVisible")
  const [surfaceWidth] = useSignal<number>("surfaceWidth")
  const [surfaceHeight] = useSignal<number>("surfaceHeight")
  const th = () => themeSig() || defaultTheme
  const copy = createMemo(() => copyForLocale(hostLocale()))

  // 第 0 帧从宿主轻量视图缓存同步水合（对齐旧内置 ViewCache），切回主舞台即刻渲染标签与活终端，后台再静默刷新。
  const cachedSnap = loadSSHViewCache()
  const initSessions = Array.isArray(cachedSnap?.sessions) ? cachedSnap.sessions : []
  const initPending = Array.isArray(cachedSnap?.pendingConnections) ? cachedSnap.pendingConnections : []
  const initActiveId =
    (cachedSnap?.activeConnectionId &&
    initSessions.some((s) => s.connectionId === cachedSnap.activeConnectionId)
      ? cachedSnap.activeConnectionId
      : initSessions[0]?.connectionId) || ""

  const [sessions, setSessions] = createSignal<SSHSession[]>(initSessions)
  const [pendingConnects, setPendingConnects] = createSignal<PendingConnect[]>(initPending)
  const [activePendingId, setActivePendingId] = createSignal(
    initSessions.length === 0 && initPending.length > 0 ? initPending[0].attemptId : "",
  )
  const [loaded, setLoaded] = createSignal(cachedSnap !== null)
  const [transfers, setTransfers] = createSignal<SSHTransfer[]>(
    Array.isArray(cachedSnap?.transfers) ? cachedSnap.transfers : [],
  )
  const [activeId, setActiveId] = createSignal(initActiveId)
  const [fontSize, setFontSize] = createSignal(cachedSnap?.settings?.terminalFontSize || 13)
  const [termTheme, setTermTheme] = createSignal(
    cachedSnap?.settings?.terminalTheme
      ? normalizeTerminalThemeId(cachedSnap.settings.terminalTheme)
      : DEFAULT_TERMINAL_THEME_ID,
  )
  const [termHighlight, setTermHighlight] = createSignal(
    typeof cachedSnap?.settings?.terminalHighlight === "boolean"
      ? cachedSnap.settings.terminalHighlight
      : true,
  )
  const [defaultTimeoutSec, setDefaultTimeoutSec] = createSignal(
    cachedSnap?.settings?.defaultTimeoutSec || 60,
  )
  const [autoPauseOnBlur, setAutoPauseOnBlur] = createSignal(
    typeof cachedSnap?.settings?.autoPauseMetricsOnBlur === "boolean"
      ? cachedSnap.settings.autoPauseMetricsOnBlur
      : true,
  )
  const [metricsPaused, setMetricsPaused] = createSignal(Boolean(cachedSnap?.metricsPaused))
  const [pendingApprovals, setPendingApprovals] = createSignal(
    Number(cachedSnap?.pendingApprovals || 0),
  )
  const [sftpOpen, setSftpOpen] = createSignal(false)
  const [sftpDir, setSftpDir] = createSignal("")
  const [customSftpHeight, setCustomSftpHeight] = createSignal(
    typeof cachedSnap?.sftpHeight === "number" && cachedSnap.sftpHeight > 0
      ? cachedSnap.sftpHeight
      : 0,
  )
  const initAssistantOpen = Boolean(cachedSnap?.assistantOpen)
  const [chatOpen, setChatOpen] = createSignal(initAssistantOpen)
  const [assistantSessionId, setAssistantSessionId] = createSignal(
    typeof cachedSnap?.assistantSessionId === "string" ? cachedSnap.assistantSessionId : "",
  )
  let persistedAssistantOpen = initAssistantOpen
  let assistantOpenEpoch = 0
  let inFlightAssistantOpen = 0
  let assistantTempOpened = false
  const [customAssistantWidth, setCustomAssistantWidth] = createSignal(
    typeof cachedSnap?.assistantWidth === "number" && cachedSnap.assistantWidth > 0
      ? cachedSnap.assistantWidth
      : 0,
  )
  const [connectErr, setConnectErr] = createSignal<ConnectErrorState | null>(null)
  const [infoMsg, setInfoMsg] = createSignal("")

  const retainedDisconnected = new Map<string, SSHSession>()
  const cancelledTransfers = new Set<string>()

  const defaultAssistantWidth = () => {
    const w = surfaceWidth()
    return w > 0 && w < ASSISTANT_COMPACT_AT ? ASSISTANT_NARROW_WIDTH : ASSISTANT_WIDE_WIDTH
  }
  const effectiveAssistantWidth = () => {
    const custom = customAssistantWidth()
    return custom > 0 ? custom : defaultAssistantWidth()
  }
  const effectiveSftpHeight = () => {
    const custom = customSftpHeight()
    return custom > 0 ? custom : defaultSFTPHeightForSurface(surfaceHeight())
  }

  const activeSession = createMemo<SSHSession | null>(() => {
    const id = activeId()
    return sessions().find((s) => s.connectionId === id) || sessions()[0] || null
  })
  const activePending = createMemo<PendingConnect | null>(() => {
    const pid = activePendingId()
    return pid ? pendingConnects().find((p) => p.attemptId === pid) || null : null
  })

  const activeTransfers = createMemo<SSHTransfer[]>(() => {
    const cid = activeSession()?.connectionId || ""
    if (!cid) return []
    return transfers().filter((t) => t.connectionId === cid)
  })

  const mergeWithRetained = (liveList: SSHSession[]): SSHSession[] => {
    const out: SSHSession[] = []
    const seen = new Set<string>()
    for (const s of liveList) {
      retainedDisconnected.delete(s.connectionId)
      seen.add(s.connectionId)
      out.push(s)
    }
    for (const [cid, dead] of retainedDisconnected.entries()) {
      if (!seen.has(cid)) {
        out.push(dead)
      }
    }
    return out
  }

  const applySnapshot = (snap: SSHStateSnapshot, reqAssistantEpoch?: number) => {
    if (!snap) return
    const merged = mergeWithRetained(Array.isArray(snap.sessions) ? snap.sessions : [])
    setSessions(merged)
    const nextPending = Array.isArray(snap.pendingConnections) ? snap.pendingConnections : []
    setPendingConnects(nextPending)
    if (activePendingId() && !nextPending.some((p) => p.attemptId === activePendingId())) {
      setActivePendingId(merged.length === 0 && nextPending.length > 0 ? nextPending[0].attemptId : "")
    } else if (!activePendingId() && merged.length === 0 && nextPending.length > 0) {
      setActivePendingId(nextPending[0].attemptId)
    }
    const rawTransfers = Array.isArray(snap.transfers) ? snap.transfers : []
    setTransfers(
      rawTransfers.map((t) =>
        cancelledTransfers.has(t.transferId) && (t.state === "running" || t.state === "pending")
          ? { ...t, state: "cancelled" }
          : t,
      ),
    )
    const curActive = activeId()
    const stillValid = curActive && merged.some((s) => s.connectionId === curActive)
    if (snap.activeConnectionId && !retainedDisconnected.has(curActive)) {
      setActiveId(snap.activeConnectionId)
    } else if (!stillValid) {
      setActiveId(merged[0]?.connectionId || "")
    }
    if (!merged.some((s) => s.connected)) {
      setSftpOpen(false)
    }
    setMetricsPaused(Boolean(snap.metricsPaused))
    setPendingApprovals(Number(snap.pendingApprovals || 0))
    if (snap.settings?.terminalFontSize) setFontSize(snap.settings.terminalFontSize)
    if (snap.settings?.terminalTheme) setTermTheme(normalizeTerminalThemeId(snap.settings.terminalTheme))
    if (typeof snap.settings?.terminalHighlight === "boolean") setTermHighlight(snap.settings.terminalHighlight)
    if (snap.settings?.defaultTimeoutSec) setDefaultTimeoutSec(snap.settings.defaultTimeoutSec)
    if (typeof snap.settings?.autoPauseMetricsOnBlur === "boolean") {
      setAutoPauseOnBlur(snap.settings.autoPauseMetricsOnBlur)
    }
    if (
      typeof snap.assistantOpen === "boolean" &&
      (reqAssistantEpoch === undefined || reqAssistantEpoch === assistantOpenEpoch)
    ) {
      persistedAssistantOpen = snap.assistantOpen
      if (!assistantTempOpened) {
        setChatOpen(snap.assistantOpen)
      }
    }
    if (typeof snap.assistantWidth === "number" && snap.assistantWidth > 0) {
      setCustomAssistantWidth(snap.assistantWidth)
    }
    if (typeof snap.assistantSessionId === "string" && snap.assistantSessionId.trim() !== "") {
      setAssistantSessionId(snap.assistantSessionId.trim())
    }
    if (typeof snap.sftpHeight === "number" && snap.sftpHeight > 0) {
      setCustomSftpHeight(snap.sftpHeight)
    }
    if (snap.recoveredNotice) {
      setConnectErr({ hostId: "", message: snap.recoveredNotice })
    }
    patchSSHViewCache({
      ...snap,
      sessions: merged,
      pendingConnections: nextPending,
      activeConnectionId: activeId(),
      assistantOpen: persistedAssistantOpen,
      assistantSessionId: assistantSessionId(),
    })
  }

  const loadState = async () => {
    const reqAssistantEpoch = assistantOpenEpoch
    try {
      const snap = (await PlumeHost.rpc("ssh.state", { connectionId: activeId() })) as SSHStateSnapshot
      applySnapshot(snap, reqAssistantEpoch)
    } catch (e: any) {
      setConnectErr({ hostId: "", message: String(e?.message ?? e) })
    } finally {
      setLoaded(true)
    }
  }

  // 监听窗口/独立页可见性、失焦与活跃连接变化，同步 5s 远端指标探针启停状态（切离保活页时暂停轮询）。
  let lastVisKey = ""
  createEffect(() => {
    const visible = !windowHidden() && surfaceVisible()
    const focused = visible && windowActive()
    const sess = activeSession()
    const cid = sess && sess.connected ? sess.connectionId : ""
    const key = `${visible ? 1 : 0}:${focused ? 1 : 0}:${cid}`
    if (key === lastVisKey) return
    lastVisKey = key
    void PlumeHost.rpc("ssh.visibility", { visible, focused, connectionId: cid })
      .then((res: any) => {
        if (res && typeof res.metricsActive === "boolean") {
          setMetricsPaused(!res.metricsActive)
        }
      })
      .catch(() => {})
  })

  const updatePendingAfterEvent = (p: any, focusAttempt: boolean) => {
    const attempt = p?.attempt as PendingConnect | undefined
    const removeId = !focusAttempt && p?.attemptId ? String(p.attemptId) : ""
    const next = syncPendingList(pendingConnects(), p?.pendingConnections, focusAttempt ? attempt : null, removeId)
    setPendingConnects(next)
    patchSSHViewCache({ pendingConnections: next })
    if (focusAttempt && attempt?.attemptId) {
      setActivePendingId(attempt.attemptId)
    } else if (activePendingId() && !next.some((x) => x.attemptId === activePendingId())) {
      setActivePendingId(sessions().length === 0 && next.length > 0 ? next[0].attemptId : "")
    }
  }

  onEvent("ssh.connecting", (p: any) => {
    setConnectErr(null)
    updatePendingAfterEvent(p, true)
  })
  onEvent("ssh.connect_cancelled", (p: any) => {
    updatePendingAfterEvent(p, false)
  })
  onEvent("ssh.tofu_required", (p: any) => {
    updatePendingAfterEvent(p, false)
  })
  onEvent("ssh.connected", (p: any) => {
    const cid = String(p?.activeConnectionId || p?.session?.connectionId || "")
    const nextPending = syncPendingList(
      pendingConnects(),
      p?.pendingConnections,
      null,
      p?.attemptId ? String(p.attemptId) : "",
    )
    setPendingConnects(nextPending)
    if (cid) {
      retainedDisconnected.delete(cid)
      setActivePendingId("")
      setActiveId(cid)
    }
    setConnectErr(null)
    void loadState()
  })

  onEvent("ssh.disconnected", (p: any) => {
    const cid = String(p?.connectionId || "")
    const manual = Boolean(p?.manual)
    const exitCode = Number(p?.exitCode || 0)
    if (!cid) {
      void loadState()
      return
    }
    if (manual) {
      retainedDisconnected.delete(cid)
      setSessions((cur) => {
        const next = cur.filter((s) => s.connectionId !== cid)
        if (activeId() === cid) {
          setActiveId(next[0]?.connectionId || "")
        }
        if (!next.some((s) => s.connected)) setSftpOpen(false)
        patchSSHViewCache({ sessions: next, activeConnectionId: activeId() })
        return next
      })
      void loadState()
      return
    }
    // 非主动断连保留标签页并标注退出码，方便用户直接点击底栏「重连」。
    setSessions((cur) => {
      const next = cur.map((s) => {
        if (s.connectionId !== cid) return s
        const dead: SSHSession = { ...s, connected: false, exitCode }
        retainedDisconnected.set(cid, dead)
        return dead
      })
      if (!next.some((s) => s.connected)) setSftpOpen(false)
      patchSSHViewCache({ sessions: next })
      return next
    })
  })

  onEvent("ssh.focus_session", (p: any) => {
    setActivePendingId("")
    if (p?.activeConnectionId) {
      const nextId = String(p.activeConnectionId)
      setActiveId(nextId)
      patchSSHViewCache({ activeConnectionId: nextId })
    }
  })

  onEvent("ssh.connect_error", (p: any) => {
    updatePendingAfterEvent(p, false)
    if (!p?.message) return
    setConnectErr({
      hostId: String(p.hostId || ""),
      message: String(p.message),
      hostKeyMismatch: Boolean(p.hostKeyMismatch),
      addr: p.addr ? String(p.addr) : undefined,
      keyType: p.keyType ? String(p.keyType) : undefined,
      fingerprint: p.fingerprint ? String(p.fingerprint) : undefined,
      expectedFingerprint: p.expectedFingerprint ? String(p.expectedFingerprint) : undefined,
    })
  })

  onEvent("ssh.approvals_changed", (p: any) => {
    const count = Number(p?.pendingApprovals || 0)
    const delta = Number(p?.delta || 0)
    setPendingApprovals(count)
    if (delta > 0 && !chatOpen()) {
      // 新增待审批命令时临时拉起审批面板，不覆写用户持久化偏好。
      assistantTempOpened = true
      setChatOpen(true)
    }
  })

  onEvent("ssh.settings_updated", (p: any) => {
    if (p?.terminalFontSize) setFontSize(Number(p.terminalFontSize))
    if (p?.terminalTheme) setTermTheme(normalizeTerminalThemeId(String(p.terminalTheme)))
    if (typeof p?.terminalHighlight === "boolean") setTermHighlight(Boolean(p.terminalHighlight))
    if (p?.defaultTimeoutSec) setDefaultTimeoutSec(Number(p.defaultTimeoutSec))
    if (typeof p?.autoPauseMetricsOnBlur === "boolean") setAutoPauseOnBlur(Boolean(p.autoPauseMetricsOnBlur))
  })

  onEvent("ssh.ui_prefs_updated", (p: any) => {
    if (typeof p?.assistantOpen === "boolean" && inFlightAssistantOpen === 0) {
      assistantTempOpened = false
      persistedAssistantOpen = p.assistantOpen
      setChatOpen(p.assistantOpen)
      patchSSHViewCache({ assistantOpen: p.assistantOpen })
    }
    if (typeof p?.assistantWidth === "number" && p.assistantWidth > 0) {
      setCustomAssistantWidth(p.assistantWidth)
    }
    if (typeof p?.assistantSessionId === "string" && p.assistantSessionId.trim() !== "") {
      const sid = p.assistantSessionId.trim()
      setAssistantSessionId(sid)
      patchSSHViewCache({ assistantSessionId: sid })
    }
    if (typeof p?.sftpHeight === "number" && p.sftpHeight > 0) {
      setCustomSftpHeight(p.sftpHeight)
    }
  })

  onEvent("ssh.metrics", (p: any) => {
    const cid = String(p?.connectionId || "")
    const m = p?.metrics as SSHMetrics | undefined
    if (!cid || !m) return
    setSessions((cur) => cur.map((s) => (s.connectionId === cid ? { ...s, metrics: m } : s)))
  })

  onEvent("ssh.transfer", (p: any) => {
    const t = p?.transfer as SSHTransfer | undefined
    if (!t?.transferId) return
    if (cancelledTransfers.has(t.transferId)) {
      if (t.state === "running" || t.state === "pending") return
      if (t.state === "cancelled" || t.state === "completed" || t.state === "failed") {
        cancelledTransfers.delete(t.transferId)
      }
    }
    setTransfers((cur) => {
      const exists = cur.some((x) => x.transferId === t.transferId)
      return exists ? cur.map((x) => (x.transferId === t.transferId ? t : x)) : [...cur, t]
    })
  })

  setTimeout(() => {
    void loadState()
  }, 0)

  const ensureAssistantSession = async (): Promise<string> => {
    const existing = assistantSessionId().trim()
    if (existing) return existing
    try {
      const res = (await PlumeHost.rpc("ssh.assistant.ensure", {})) as { assistantSessionId?: string }
      const sid = typeof res?.assistantSessionId === "string" ? res.assistantSessionId.trim() : ""
      if (sid) {
        setAssistantSessionId(sid)
        patchSSHViewCache({ assistantSessionId: sid })
      }
      return sid
    } catch {
      return ""
    }
  }

  const commitAssistantOpen = (open: boolean) => {
    assistantOpenEpoch++
    inFlightAssistantOpen++
    assistantTempOpened = false
    persistedAssistantOpen = open
    setChatOpen(open)
    patchSSHViewCache({ assistantOpen: open })
    if (open && !assistantSessionId().trim()) {
      void ensureAssistantSession()
    }
    void PlumeHost.rpc("ssh.ui_prefs", { op: "set_assistant_open", assistantOpen: open })
      .catch(() => {})
      .finally(() => {
        inFlightAssistantOpen = Math.max(0, inFlightAssistantOpen - 1)
      })
  }

  const commitAssistantWidth = (w: number) => {
    const rounded = Math.round(w)
    setCustomAssistantWidth(rounded)
    patchSSHViewCache({ assistantWidth: rounded })
    void PlumeHost.rpc("ssh.ui_prefs", { op: "set_assistant_width", assistantWidth: rounded }).catch(() => {})
  }

  const commitSFTPHeight = (h: number) => {
    const rounded = Math.round(h)
    setCustomSftpHeight(rounded)
    patchSSHViewCache({ sftpHeight: rounded })
    void PlumeHost.rpc("ssh.ui_prefs", { op: "set_sftp_height", sftpHeight: rounded }).catch(() => {})
  }

  const selectSession = (cid: string) => {
    setActivePendingId("")
    setActiveId(cid)
    patchSSHViewCache({ activeConnectionId: cid })
    if (!retainedDisconnected.has(cid)) {
      void PlumeHost.rpc("ssh.focus", { connectionId: cid }).catch(() => {})
    }
  }
  const handleCancelPending = (attemptId: string) => {
    if (!attemptId) return
    const next = pendingConnects().filter((p) => p.attemptId !== attemptId)
    setPendingConnects(next)
    patchSSHViewCache({ pendingConnections: next })
    if (activePendingId() === attemptId) {
      setActivePendingId(sessions().length === 0 && next.length > 0 ? next[0].attemptId : "")
    }
    void PlumeHost.rpc("ssh.connect.cancel", { attemptId }).catch(() => {})
  }

  const handleDisconnect = async (cid: string) => {
    retainedDisconnected.delete(cid)
    setSessions((cur) => {
      const next = cur.filter((s) => s.connectionId !== cid)
      const nextActive = activeId() === cid ? next[0]?.connectionId || "" : activeId()
      if (activeId() === cid) setActiveId(nextActive)
      if (!next.some((s) => s.connected)) setSftpOpen(false)
      patchSSHViewCache({ sessions: next, activeConnectionId: nextActive })
      return next
    })
    try {
      await PlumeHost.rpc("ssh.disconnect", { connectionId: cid })
    } catch {
      // 已被动断连的会话后端可能已清理，忽略未找到错误
    }
    void loadState()
  }

  const handleReconnect = async (sess: SSHSession) => {
    if (!sess.hostId) return
    setConnectErr(null)
    retainedDisconnected.delete(sess.connectionId)
    setSessions((cur) => cur.filter((s) => s.connectionId !== sess.connectionId))
    try {
      await PlumeHost.rpc("ssh.disconnect", { connectionId: sess.connectionId }).catch(() => {})
      await PlumeHost.rpc("ssh.connect", { hostId: sess.hostId })
      void loadState()
    } catch (e: any) {
      setConnectErr({ hostId: sess.hostId, message: String(e?.message ?? e) })
    }
  }

  const handleRetryConnect = async (hostId: string) => {
    if (!hostId) return
    setConnectErr(null)
    try {
      await PlumeHost.rpc("ssh.connect", { hostId })
      void loadState()
    } catch (e: any) {
      setConnectErr({ hostId, message: String(e?.message ?? e) })
    }
  }

  const handleReplaceKeyReconnect = async (err: ConnectErrorState) => {
    if (!err.addr || !err.fingerprint) return
    setConnectErr(null)
    try {
      await PlumeHost.rpc("ssh.tofu.trust", {
        addr: err.addr,
        keyType: err.keyType || "",
        fingerprint: err.fingerprint,
      })
      if (err.hostId) {
        await PlumeHost.rpc("ssh.connect", { hostId: err.hostId })
        void loadState()
      }
    } catch (e: any) {
      setConnectErr({ hostId: err.hostId, message: String(e?.message ?? e) })
    }
  }

  const handleAskAI = async () => {
    const sess = activeSession()
    if (!sess) return
    const wasClosed = !chatOpen()
    commitAssistantOpen(true)
    try {
      const tail = PlumeHost.captureTerminalTail(sess.connectionId, 200)
      const prompt = `SSH ${sess.hostName} (${sess.user}@${sess.addr}, session_id=${sess.connectionId}):\n\n\`\`\`text\n${tail}\n\`\`\``
      const sid = assistantSessionId().trim() || (await ensureAssistantSession())
      const trySend = () => {
        if (!sid) return false
        try {
          return Boolean(PlumeHost.sendToChatPane(sid, prompt))
        } catch {
          return false
        }
      }
      // 助手收起态下 <PlumeChatPane> 尚未挂载，先让宿主完成视图挂载再投递，避免误回落剪贴板。
      if (wasClosed) {
        await new Promise((resolve) => setTimeout(resolve, 60))
      }
      let sent = trySend()
      if (!sent && wasClosed) {
        await new Promise((resolve) => setTimeout(resolve, 120))
        sent = trySend()
      }
      if (!sent) {
        await PlumeHost.copyText(prompt)
        setInfoMsg(copy().askAICopiedFallback)
      }
    } catch (e: any) {
      setConnectErr({ hostId: "", message: String(e?.message ?? e) })
    }
  }

  const handleSelectTerminalTheme = (nextThemeId: string) => {
    const normalized = normalizeTerminalThemeId(nextThemeId)
    setTermTheme(normalized)
    void PlumeHost.rpc("ssh.settings.save", {
      defaultTimeoutSec: defaultTimeoutSec(),
      autoPauseMetricsOnBlur: autoPauseOnBlur(),
      terminalFontSize: fontSize(),
      terminalTheme: normalized,
      terminalHighlight: termHighlight(),
    }).catch(() => {})
  }

  const handleCopyTail = async () => {
    const sess = activeSession()
    if (!sess) return
    try {
      const tail = PlumeHost.captureTerminalTail(sess.connectionId, 100)
      await PlumeHost.copyText(tail)
      setInfoMsg(copy().copied)
    } catch (e: any) {
      setConnectErr({ hostId: "", message: String(e?.message ?? e) })
    }
  }

  const handleOptimisticCancelTransfer = (transferId: string) => {
    if (!transferId) return
    cancelledTransfers.add(transferId)
    setTransfers((cur) => cur.map((t) => (t.transferId === transferId ? { ...t, state: "cancelled" } : t)))
  }

  const handleUploadPaths = async (paths: string[], remoteDir: string) => {
    const sess = activeSession()
    if (!sess || !sess.connected || paths.length === 0) return
    let targetDir = (remoteDir || sftpDir() || "").trim()
    if (!targetDir) {
      try {
        const ls = await PlumeHost.rpc("ssh.sftp.list", { connectionId: sess.connectionId, dir: "" })
        targetDir = String(ls?.dir || "/")
        setSftpDir(targetDir)
      } catch {
        targetDir = "/"
      }
    }
    for (const p of paths) {
      try {
        await PlumeHost.rpc("ssh.sftp.upload", {
          connectionId: sess.connectionId,
          localPath: p,
          remoteDir: targetDir,
        })
      } catch (e: any) {
        setConnectErr({ hostId: "", message: String(e?.message ?? e) })
      }
    }
  }

  const validMetrics = createMemo<SSHMetrics | null>(() => {
    const m = activeSession()?.metrics
    if (!m || m.err) return null
    if (m.memTotalBytes === 0 && m.diskTotalBytes === 0 && m.cpuPercent === 0) return null
    return m
  })

  const assistantButtonLabel = () => {
    const base = copy().assistant
    if (!chatOpen() && pendingApprovals() > 0) {
      return `${base} (${pendingApprovals()})`
    }
    return base
  }

  return (
    <Row
      key="ssh-rail-page"
      style={{
        width: "fill",
        height: "fill",
        minWidth: 0,
        minHeight: 0,
        background: () => th().shell,
        align: "stretch",
        overflow: "clip",
      }}
    >
      {/* 中栏主舞台：38px 顶栏标签条 + 28px 资源监控条 + 受管终端画布 + 底部 SFTP 抽屉 */}
      <Column
        key="ssh-center-col"
        style={{
          grow: 1,
          minWidth: 260,
          height: "fill",
          background: () => th().shell,
          overflow: "clip",
        }}
      >
        <PageTopBar
          sessions={sessions}
          pendingConnects={pendingConnects}
          activeSession={activeSession}
          activePendingId={activePendingId}
          sftpOpen={sftpOpen}
          chatOpen={chatOpen}
          assistantLabel={assistantButtonLabel}
          copy={copy}
          th={th}
          onSelectSession={selectSession}
          onCloseSession={(cid) => {
            void handleDisconnect(cid)
          }}
          onSelectPending={setActivePendingId}
          onCancelPending={handleCancelPending}
          onToggleSFTP={() => setSftpOpen(!sftpOpen())}
          onAskAI={() => {
            void handleAskAI()
          }}
          onToggleChat={() => commitAssistantOpen(!chatOpen())}
        />

        <ConnectErrorBanner
          error={connectErr}
          copy={copy}
          onCopy={(text) => {
            void PlumeHost.copyText(text).then(() => setInfoMsg(copy().copied)).catch(() => {})
          }}
          onRetry={(hid) => {
            void handleRetryConnect(hid)
          }}
          onReplaceKey={(err) => {
            void handleReplaceKeyReconnect(err)
          }}
          onDismiss={() => setConnectErr(null)}
        />

        <InfoNoticeBanner message={infoMsg} copy={copy} onDismiss={() => setInfoMsg("")} />

        <Show when={() => loaded() && activePending() === null && activeSession() === null}>
          <Box
            key="ssh-term-empty-wrap"
            style={{
              grow: 1,
              minHeight: 0,
              width: "fill",
              align: "center",
              justify: "center",
              padding: 24,
            }}
          >
            <PlumeEmptyState
              key="ssh-term-empty"
              icon="square-terminal"
              title={() => copy().railTitle}
              subtitle={() => copy().emptySessionsHint}
            />
          </Box>
        </Show>

        <Show when={() => activePending() !== null}>
          <ConnectingStage pending={activePending} copy={copy} th={th} onCancel={handleCancelPending} />
        </Show>

        <Show when={() => activePending() === null && activeSession() !== null}>
          <MetricsBar
            session={activeSession}
            metrics={validMetrics}
            paused={metricsPaused}
            locale={hostLocale}
            terminalTheme={termTheme}
            copy={copy}
            th={th}
            onChangeTerminalTheme={handleSelectTerminalTheme}
            onCopyTail={() => {
              void handleCopyTail()
            }}
          />

          <PlumeFileDropZone
            key="ssh-term-drop-wrap"
            wrapOnly
            multiple
            style={{
              width: "fill",
              grow: 1,
              minHeight: 120,
              borderWidth: 0,
              radius: 0,
              overflow: "clip",
            }}
            onResult={(res: any) => {
              if (res && res.status === "ok" && Array.isArray(res.paths) && res.paths.length > 0) {
                setSftpOpen(true)
                void handleUploadPaths(res.paths, sftpDir())
              }
            }}
          >
            <PlumeTerminal
              key="ssh-main-term"
              streamId={() => activeSession()?.connectionId || ""}
              fontSize={() => fontSize()}
              theme={() => resolveTerminalThemeJSON(termTheme())}
              style={{ width: "fill", grow: 1, minHeight: 0 }}
            />

            <DisconnectedBar
              session={activeSession}
              copy={copy}
              th={th}
              onReconnect={(sess) => {
                void handleReconnect(sess)
              }}
            />
          </PlumeFileDropZone>
        </Show>

        <Show when={() => activePending() === null && sftpOpen() && activeSession() !== null && Boolean(activeSession()?.connected)}>
          <SFTPDrawer
            connectionId={() => activeSession()?.connectionId || ""}
            transfers={activeTransfers}
            height={effectiveSftpHeight}
            defaultHeight={() => defaultSFTPHeightForSurface(surfaceHeight())}
            onHeightChange={setCustomSftpHeight}
            onHeightCommit={commitSFTPHeight}
            copy={copy}
            onDirChange={setSftpDir}
            onUploadPaths={handleUploadPaths}
            onOptimisticCancel={handleOptimisticCancelTransfer}
            onClose={() => setSftpOpen(false)}
          />
        </Show>
      </Column>

      {/* 右栏：响应式 340/290px（<1080px 自动收窄）且支持拖拽持久化调宽的运维助手 */}
      <AssistantSidebarPane
        open={chatOpen}
        sessionId={assistantSessionId}
        width={effectiveAssistantWidth}
        defaultWidth={defaultAssistantWidth}
        copy={copy}
        th={th}
        onWidthChange={setCustomAssistantWidth}
        onWidthCommit={commitAssistantWidth}
        onClose={() => commitAssistantOpen(false)}
      />
    </Row>
  )
}
