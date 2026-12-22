import { Column, Row, Text, Show, For, createSignal, createMemo } from "mygo/ui"
import {
  PlumeHost,
  PlumeIconButton,
  PlumeIcon,
  PlumeKeyScope,
  PlumeTextField,
  PlumeScrollView,
  PlumeConfirmDialog,
  PlumeCallout,
  useSignal,
  onEvent,
} from "mygo/go"
import {
  copyForLocale,
  type ImportPreview,
  type LocalConfigHost,
  type PendingConnect,
  type SSHHostView,
  type SSHSession,
  type SSHStateSnapshot,
  type TOFUChallenge,
} from "./i18n"
import { HostFormDialog, TOFUDialog } from "./HostFormDialog"
import { BatchDialog, ImportConfigDialog, ImportExcelDialog } from "./ImportBatchDialogs"
import {
  buildHostSections,
  filterAndSortHosts,
  HostRow,
  SectionHeader,
  SidebarOpsButton,
  type HostSection,
} from "./SidebarRows"
import { defaultTheme, formatEndpoint, inkTint, type ThemeTokens } from "./theme"

const SSH_VIEW_CACHE_KEY = "ssh-ws"

function loadSidebarViewCache(): SSHStateSnapshot | null {
  try {
    const raw = (PlumeHost as any).loadViewCache?.(SSH_VIEW_CACHE_KEY)
    return raw && typeof raw === "object" ? (raw as SSHStateSnapshot) : null
  } catch {
    return null
  }
}

function saveSidebarViewCache(snap: SSHStateSnapshot) {
  try {
    const prev = loadSidebarViewCache() || ({} as SSHStateSnapshot)
    ;(PlumeHost as any).saveViewCache?.(SSH_VIEW_CACHE_KEY, { ...prev, ...snap })
  } catch {
    // 宿主未提供或超限时静默忽略
  }
}

// SSHSidebar 1:1 对齐原版单列主机树侧栏（sidebar_hosts.go + sidebar_hosts_rows.go + sidebar_ops_bar.go）：
// 顶部新建主机胶囊 + 常驻保焦搜索框（支持 Esc/↑/↓/Enter）+ 双行运维栏 + 右键/键盘导航主机树。
export default function SSHSidebar() {
  const [hostLocale] = useSignal<string>("locale")
  const [themeSig] = useSignal<ThemeTokens>("theme")
  const th = () => themeSig() || defaultTheme
  const copy = createMemo(() => copyForLocale(hostLocale()))

  const cachedSnap = loadSidebarViewCache()
  const [hosts, setHosts] = createSignal<SSHHostView[]>(
    Array.isArray(cachedSnap?.hosts) ? cachedSnap.hosts : [],
  )
  const [sessions, setSessions] = createSignal<SSHSession[]>(
    Array.isArray(cachedSnap?.sessions) ? cachedSnap.sessions : [],
  )
  const [pendingHostIds, setPendingHostIds] = createSignal<string[]>(
    Array.isArray(cachedSnap?.pendingConnections)
      ? cachedSnap.pendingConnections.map((p) => p.hostId)
      : [],
  )
  const [optimisticHostIds, setOptimisticHostIds] = createSignal<string[]>([])
  const [activeConnId, setActiveConnId] = createSignal(cachedSnap?.activeConnectionId || "")
  const [selectedHostId, setSelectedHostId] = createSignal("")
  const [pinnedIds, setPinnedIds] = createSignal<string[]>(
    Array.isArray(cachedSnap?.pinnedHostIds) ? cachedSnap.pinnedHostIds : [],
  )
  const [collapsed, setCollapsed] = createSignal<string[]>(
    Array.isArray(cachedSnap?.collapsedGroups) ? cachedSnap.collapsedGroups : [],
  )
  const [loaded, setLoaded] = createSignal(cachedSnap !== null)
  const [query, setQuery] = createSignal("")
  const [errMsg, setErrMsg] = createSignal("")

  const [formOpen, setFormOpen] = createSignal(false)
  const [editing, setEditing] = createSignal<SSHHostView | null>(null)
  const [formGroupHint, setFormGroupHint] = createSignal("")
  const [deleteTarget, setDeleteTarget] = createSignal<SSHHostView | null>(null)
  const [tofu, setTofu] = createSignal<TOFUChallenge | null>(null)
  const [configOpen, setConfigOpen] = createSignal(false)
  const [configHosts, setConfigHosts] = createSignal<LocalConfigHost[]>([])
  const [xlsxPreview, setXlsxPreview] = createSignal<ImportPreview | null>(null)
  const [batchOpen, setBatchOpen] = createSignal(false)

  let uiPrefsGen = 0

  const syncPendingFromPayload = (list?: PendingConnect[], addHostId?: string, dropHostId?: string) => {
    if (Array.isArray(list)) {
      setPendingHostIds(list.map((p) => p.hostId))
      return
    }
    if (addHostId) {
      setPendingHostIds((cur) => (cur.includes(addHostId) ? cur : [...cur, addHostId]))
    }
    if (dropHostId) {
      setPendingHostIds((cur) => cur.filter((id) => id !== dropHostId))
    }
  }

  const loadState = async () => {
    try {
      const snap = (await PlumeHost.rpc("ssh.state", {})) as SSHStateSnapshot
      if (snap && typeof snap === "object") {
        saveSidebarViewCache(snap)
      }
      setHosts(Array.isArray(snap?.hosts) ? snap.hosts : [])
      setSessions(Array.isArray(snap?.sessions) ? snap.sessions : [])
      syncPendingFromPayload(snap?.pendingConnections)
      if (snap?.activeConnectionId !== undefined) setActiveConnId(snap.activeConnectionId || "")
      setPinnedIds(Array.isArray(snap?.pinnedHostIds) ? snap.pinnedHostIds : [])
      setCollapsed(Array.isArray(snap?.collapsedGroups) ? snap.collapsedGroups : [])
    } catch (e: any) {
      setErrMsg(String(e?.message ?? e))
    } finally {
      setLoaded(true)
    }
  }

  onEvent("ssh.hosts_changed", () => {
    void loadState()
  })
  onEvent("ssh.connecting", (p: any) => {
    syncPendingFromPayload(p?.pendingConnections, p?.attempt?.hostId ? String(p.attempt.hostId) : "")
  })
  onEvent("ssh.connect_cancelled", (p: any) => {
    syncPendingFromPayload(p?.pendingConnections, "", p?.hostId ? String(p.hostId) : "")
  })
  onEvent("ssh.connect_error", (p: any) => {
    syncPendingFromPayload(p?.pendingConnections, "", p?.hostId ? String(p.hostId) : "")
  })
  onEvent("ssh.connected", (p: any) => {
    syncPendingFromPayload(p?.pendingConnections, "", p?.session?.hostId ? String(p.session.hostId) : "")
    if (p?.activeConnectionId) setActiveConnId(String(p.activeConnectionId))
    void loadState()
  })
  onEvent("ssh.disconnected", () => {
    void loadState()
  })
  onEvent("ssh.focus_session", (p: any) => {
    if (p?.activeConnectionId) setActiveConnId(String(p.activeConnectionId))
    if (p?.hostId) setSelectedHostId(String(p.hostId))
  })
  onEvent("ssh.ui_prefs_updated", (p: any) => {
    uiPrefsGen++
    if (Array.isArray(p?.pinnedHostIds)) setPinnedIds(p.pinnedHostIds)
    if (Array.isArray(p?.collapsedGroups)) setCollapsed(p.collapsedGroups)
  })
  onEvent("ssh.tofu_required", (p: any) => {
    syncPendingFromPayload(p?.pendingConnections, "", p?.hostId ? String(p.hostId) : "")
    if (p?.addr && p?.fingerprint) setTofu(p as TOFUChallenge)
  })

  setTimeout(() => {
    void loadState()
  }, 0)

  const isPinned = (id: string) => pinnedIds().includes(id)
  const isHostConnected = (hostId: string) => sessions().some((s) => s.hostId === hostId && s.connected)
  const isHostConnecting = (hostId: string) =>
    optimisticHostIds().includes(hostId) || pendingHostIds().includes(hostId)
  const activeSessionHostId = createMemo(() => {
    const cid = activeConnId()
    const match = sessions().find((s) => s.connectionId === cid)
    return match?.hostId || ""
  })
  const isHostActive = (hostId: string) => {
    const sel = selectedHostId()
    if (sel) return sel === hostId
    return activeSessionHostId() === hostId
  }

  const filteredHosts = createMemo(() => filterAndSortHosts(hosts(), pinnedIds(), query()))

  const sections = createMemo<HostSection[]>(() =>
    buildHostSections(filteredHosts(), pinnedIds(), query(), copy()),
  )

  const visibleHostIds = createMemo<string[]>(() => {
    const colSet = new Set(collapsed())
    const out: string[] = []
    for (const sec of sections()) {
      if (sec.collapsible && colSet.has(sec.key)) continue
      for (const h of sec.hosts) out.push(h.id)
    }
    return out
  })

  const moveSelection = (delta: number) => {
    const vis = visibleHostIds()
    if (vis.length === 0) return
    const cur = selectedHostId() || activeSessionHostId()
    const idx = vis.indexOf(cur)
    if (idx < 0) {
      setSelectedHostId(delta >= 0 ? vis[0] : vis[vis.length - 1])
      return
    }
    const nextIdx = Math.max(0, Math.min(vis.length - 1, idx + delta))
    setSelectedHostId(vis[nextIdx])
  }

  const activateSelectedHost = () => {
    const vis = visibleHostIds()
    if (vis.length === 0) return
    const cur = selectedHostId()
    const target = cur && vis.includes(cur) ? cur : vis[0]
    if (target) void connectOrFocusHost(target, false)
  }

  const handleListKey = (keyName: string) => {
    if (keyName === "ArrowDown") {
      moveSelection(1)
    } else if (keyName === "ArrowUp") {
      moveSelection(-1)
    } else if (keyName === "Enter") {
      activateSelectedHost()
    }
  }

  const openNewHost = (groupHint: string) => {
    setEditing(null)
    setFormGroupHint(groupHint)
    setFormOpen(true)
  }

  const connectOrFocusHost = async (hostId: string, forceNew: boolean) => {
    setErrMsg("")
    setSelectedHostId(hostId)
    if (!forceNew) {
      if (isHostConnecting(hostId)) return
      const existing = sessions().find((s) => s.hostId === hostId && s.connected)
      if (existing) {
        setActiveConnId(existing.connectionId)
        try {
          await PlumeHost.rpc("ssh.focus", { connectionId: existing.connectionId })
        } catch {
          // 忽略聚焦失败，回落建连
        }
        return
      }
    }
    setOptimisticHostIds((cur) => (cur.includes(hostId) ? cur : [...cur, hostId]))
    try {
      const res = await PlumeHost.rpc("ssh.connect", forceNew ? { hostId, forceNew: true } : { hostId })
      if (res?.hostKeyUnknown && res?.tofu) {
        setTofu(res.tofu as TOFUChallenge)
      }
    } catch {
      // 建连错误已由后端经 ssh.connect_error 广播至主舞台统一错误恢复横幅展示，避免侧栏重复弹错。
    } finally {
      setOptimisticHostIds((cur) => cur.filter((id) => id !== hostId))
    }
  }

  const togglePin = async (hostId: string) => {
    try {
      await PlumeHost.rpc("ssh.ui_prefs", { op: "toggle_pin", hostId })
    } catch (e: any) {
      setErrMsg(String(e?.message ?? e))
    }
  }

  const toggleSection = async (secKey: string) => {
    const prev = collapsed().slice()
    const nextCollapsed = !prev.includes(secKey)
    const opGen = ++uiPrefsGen
    setCollapsed(nextCollapsed ? [...prev, secKey] : prev.filter((k) => k !== secKey))
    try {
      const res = await PlumeHost.rpc("ssh.ui_prefs", {
        op: "set_group_collapsed",
        groupKey: secKey,
        collapsed: nextCollapsed,
      })
      if (Array.isArray(res?.collapsedGroups)) {
        setCollapsed(res.collapsedGroups)
      }
    } catch (e: any) {
      if (uiPrefsGen === opGen) {
        setCollapsed(prev)
      }
      setErrMsg(String(e?.message ?? e))
    }
  }

  const handleOpenImportConfig = async () => {
    setErrMsg("")
    try {
      const res = await PlumeHost.rpc("ssh.import.local_list", {})
      setConfigHosts(Array.isArray(res?.hosts) ? res.hosts : [])
      setConfigOpen(true)
    } catch (e: any) {
      setErrMsg(String(e?.message ?? e))
    }
  }

  const handleCommitConfig = async (aliases: string[]) => {
    try {
      const res = await PlumeHost.rpc("ssh.import.local_commit", { aliases })
      setConfigOpen(false)
      if (res?.imported > 0) {
        PlumeHost.notify(`${copy().importConfirm}: ${res.imported}`, "success")
      }
      void loadState()
    } catch (e: any) {
      setErrMsg(String(e?.message ?? e))
    }
  }

  const handlePickImportExcel = async () => {
    setErrMsg("")
    try {
      const picked = await PlumeHost.pickFiles({
        title: copy().importExcel,
        extensions: ["xlsx"],
        filterName: "Excel (.xlsx)",
      })
      if (!picked || picked.status !== "ok" || !picked.paths?.length) return
      const prev = await PlumeHost.rpc("ssh.import.xlsx_preview", { path: picked.paths[0] })
      setXlsxPreview(prev as ImportPreview)
    } catch (e: any) {
      setErrMsg(String(e?.message ?? e))
    }
  }

  const handleCommitExcel = async (prev: ImportPreview, selectedRowNums: number[]) => {
    try {
      const res = await PlumeHost.rpc("ssh.import.xlsx_commit", {
        path: prev.path,
        selectedRowNums,
      })
      setXlsxPreview(null)
      if (res?.imported > 0) {
        PlumeHost.notify(`${copy().importConfirm}: ${res.imported}`, "success")
      }
      void loadState()
    } catch (e: any) {
      setErrMsg(String(e?.message ?? e))
    }
  }

  const handleExportTemplate = async () => {
    setErrMsg("")
    try {
      const picked = await PlumeHost.pickDirectory({ title: copy().exportTemplate })
      if (!picked || picked.status !== "ok" || !picked.paths?.length) return
      const res = await PlumeHost.rpc("ssh.import.xlsx_template", { dir: picked.paths[0] })
      if (res?.path) {
        PlumeHost.notify(`${copy().exportTemplate}: ${res.path}`, "success")
      }
    } catch (e: any) {
      setErrMsg(String(e?.message ?? e))
    }
  }

  return (
    <Column
      key="ssh-sidebar-root"
      style={{ width: "fill", height: "fill", minWidth: 0, minHeight: 0 }}
    >
      {/* 顶部固定区：0px 齐平「新对话」的 32px 新建主机胶囊 + 30px 搜索框 + 248px 双行紧凑操作栏 */}
      <Column
        key="ssh-sidebar-top"
        style={{ width: "fill", noShrink: true, padding: [0, 10, 4, 10], gap: 6 }}
      >
        <Row
          key="ssh-add-host-btn"
          style={{
            width: "fill",
            height: 32,
            padding: [0, 10, 0, 10],
            gap: 8,
            align: "center",
            cursor: "pointer",
            radius: () => th().radiusBtn,
            background: () => inkTint(th(), 0.045, 0.06),
            hover: () => ({ background: inkTint(th(), 0.08, 0.11) }),
            pressed: () => ({ background: th().elevated }),
          }}
          onClick={() => openNewHost("")}
        >
          <PlumeIcon name="plus" size={15} />
          <Text
            style={{
              fontSize: 13.5,
              fontWeight: "medium",
              singleLine: true,
              color: () => th().ink,
            }}
          >
            {() => copy().newHost}
          </Text>
        </Row>

        <PlumeTextField
          key="ssh-host-search"
          prefixIcon="search"
          height={30}
          fontSize={12.5}
          cardBg
          focusAccent
          clearable
          placeholder={() => copy().searchPlaceholder}
          value={() => query()}
          onChange={setQuery}
          onEscape={() => setQuery("")}
          onArrowDown={() => moveSelection(1)}
          onArrowUp={() => moveSelection(-1)}
          onSubmit={() => activateSelectedHost()}
        />

        <Column key="ssh-left-actions" style={{ width: "fill", gap: 4 }}>
          <Row style={{ width: "fill", gap: 4, align: "center" }}>
            <SidebarOpsButton
              key="ssh-batch-open-btn"
              icon="terminal"
              label={() => copy().batchRun}
              th={th}
              onClick={() => setBatchOpen(true)}
            />
            <SidebarOpsButton
              key="ssh-import-xlsx-btn"
              icon="file-spreadsheet"
              label={() => copy().importExcel}
              th={th}
              onClick={() => {
                void handlePickImportExcel()
              }}
            />
          </Row>
          <Row style={{ width: "fill", gap: 4, align: "center" }}>
            <SidebarOpsButton
              key="ssh-import-config-btn"
              icon="file-code"
              label={() => copy().importConfig}
              th={th}
              onClick={() => {
                void handleOpenImportConfig()
              }}
            />
            <PlumeIconButton
              key="ssh-export-tpl-btn"
              icon="download"
              label={() => copy().exportTemplate}
              tooltip={() => copy().exportTemplate}
              size={28}
              iconSize={14}
              onClick={() => {
                void handleExportTemplate()
              }}
            />
            <PlumeIconButton
              key="ssh-refresh-hosts-btn"
              icon="refresh-cw"
              label={() => copy().refresh}
              tooltip={() => copy().refresh}
              size={28}
              iconSize={14}
              onClick={() => {
                void loadState()
              }}
            />
          </Row>
        </Column>

        <Show when={() => errMsg() !== ""}>
          <PlumeCallout tone="danger" text={() => errMsg()}>
            <Row style={{ width: "fill", justify: "end" }}>
              <PlumeIconButton icon="x" size={18} iconSize={11} onClick={() => setErrMsg("")} />
            </Row>
          </PlumeCallout>
        </Show>
      </Column>

      {/* 可滚动单列主机树（支持 ↑/↓/Enter 键盘导航与右键上下文菜单） */}
      <PlumeScrollView
        key="ssh-hosts-scroll"
        topInset={4}
        bottomInset={4}
        style={{ width: "fill", grow: 1, minHeight: 0 }}
      >
        <PlumeKeyScope
          key="ssh-hosts-keys"
          keys="ArrowDown,ArrowUp,Enter"
          focusable
          style={{ width: "fill", padding: [6, 10, 8, 10] }}
          onKey={handleListKey}
        >
          <Show when={() => loaded() && filteredHosts().length === 0}>
            <Column style={{ width: "fill", padding: [24, 8, 24, 8], align: "center" }}>
              <Text style={{ fontSize: 13, lineHeight: 1.6, color: () => th().inkFaint }}>
                {() => (query().trim() !== "" ? copy().searchNotFound : copy().emptyHosts)}
              </Text>
            </Column>
          </Show>

          <For each={sections} keyFn={(sec: HostSection) => sec.key}>
            {(sec: HostSection) => {
              const isFirst = () => sections()[0]?.key === sec.key
              const isOpen = () => !sec.collapsible || !collapsed().includes(sec.key)
              const liveCount = () => sec.hosts.filter((h) => isHostConnected(h.id)).length
              return (
                <Column
                  key={`ssh-sec-wrap-${sec.key}`}
                  style={{
                    width: "fill",
                    padding: () => (isFirst() ? 0 : [14, 0, 0, 0]),
                  }}
                >
                  <SectionHeader
                    sec={sec}
                    open={isOpen}
                    liveCount={liveCount}
                    totalCount={() => sec.hosts.length}
                    copy={copy}
                    th={th}
                    onToggle={() => {
                      if (sec.collapsible) void toggleSection(sec.key)
                    }}
                    onAdd={() => openNewHost(sec.groupToAdd)}
                  />
                  <Show when={() => isOpen()}>
                    <Column style={{ width: "fill", gap: 2 }}>
                      <For each={() => sec.hosts} keyFn={(h: SSHHostView) => h.id}>
                        {(h: SSHHostView) => {
                          const liveHost = () => hosts().find((x) => x.id === h.id) || h
                          return (
                            <HostRow
                              host={liveHost}
                              connected={() => isHostConnected(h.id)}
                              connecting={() => isHostConnecting(h.id)}
                              active={() => isHostActive(h.id)}
                              pinned={() => isPinned(h.id)}
                              copy={copy}
                              th={th}
                              onClick={() => {
                                void connectOrFocusHost(h.id, false)
                              }}
                              onNewConn={() => {
                                void connectOrFocusHost(h.id, true)
                              }}
                              onTogglePin={() => {
                                void togglePin(h.id)
                              }}
                              onEdit={() => {
                                const cur = liveHost()
                                setEditing(cur)
                                setFormGroupHint(cur.group || "")
                                setFormOpen(true)
                              }}
                              onDelete={() => setDeleteTarget(liveHost())}
                            />
                          )
                        }}
                      </For>
                    </Column>
                  </Show>
                </Column>
              )
            }}
          </For>
        </PlumeKeyScope>
      </PlumeScrollView>

      {/* 窗口级模态弹窗 */}
      <Show when={() => formOpen()}>
        <HostFormDialog
          open={formOpen}
          editing={editing}
          groupHint={formGroupHint}
          copy={copy}
          onClose={() => setFormOpen(false)}
          onSaved={() => {
            void loadState()
          }}
          onRequestDelete={(h) => setDeleteTarget(h)}
        />
      </Show>

      <TOFUDialog
        challenge={tofu}
        copy={copy}
        onClose={() => setTofu(null)}
        onTrust={(c) => {
          void (async () => {
            await PlumeHost.rpc("ssh.tofu.trust", {
              addr: c.addr,
              keyType: c.keyType,
              fingerprint: c.fingerprint,
            })
            setTofu(null)
            await connectOrFocusHost(c.hostId, true)
          })()
        }}
      />

      <Show when={() => configOpen()}>
        <ImportConfigDialog
          open={configOpen}
          items={configHosts}
          copy={copy}
          onClose={() => setConfigOpen(false)}
          onImport={(aliases) => {
            void handleCommitConfig(aliases)
          }}
        />
      </Show>

      <Show when={() => xlsxPreview() !== null}>
        <ImportExcelDialog
          preview={xlsxPreview}
          copy={copy}
          onRepick={() => {
            void handlePickImportExcel()
          }}
          onClose={() => setXlsxPreview(null)}
          onCommit={(p, rowNums) => {
            void handleCommitExcel(p, rowNums)
          }}
        />
      </Show>

      <Show when={() => batchOpen()}>
        <BatchDialog
          open={batchOpen}
          hosts={hosts}
          sessions={sessions}
          copy={copy}
          onClose={() => setBatchOpen(false)}
        />
      </Show>

      <PlumeConfirmDialog
        key="ssh-delete-host"
        open={() => deleteTarget() !== null}
        title={() => copy().deleteHost}
        detail={() => {
          const t = deleteTarget()
          return t ? copy().deleteHostDetail(t.name, `${t.user}@${formatEndpoint(t.address, t.port)}`) : ""
        }}
        icon="trash-2"
        cancelLabel={() => copy().cancel}
        confirmLabel={() => copy().deleteHost}
        confirmTone="danger"
        onCancel={() => setDeleteTarget(null)}
        onConfirm={() => {
          const t = deleteTarget()
          if (!t) return
          void (async () => {
            await PlumeHost.rpc("ssh.host.remove", { hostId: t.id })
            if (editing()?.id === t.id) setFormOpen(false)
            setDeleteTarget(null)
            void loadState()
          })()
        }}
      />
    </Column>
  )
}
