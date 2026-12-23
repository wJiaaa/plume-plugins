import { Column, Row, Text, Spacer, Show, For, createSignal, createMemo, createEffect } from "mygo/ui"
import {
  PlumeHost,
  PlumeButton,
  PlumeIconButton,
  PlumeBadge,
  PlumeCallout,
  PlumeSegmented,
  PlumeSelect,
  PlumeConfirmDialog,
  useSignal,
  onEvent,
} from "mygo/go"
import {
  ALL_EVENTS,
  copyForLocale,
  type HookEventName,
  type HookScope,
  type HooksListResponse,
  type ProjectChoice,
  type ResolvedHook,
  type WorkspaceInspection,
} from "./i18n"
import { defaultTheme, formatArgs, radiusCard, withAlpha, type ThemeTokens } from "./theme"
import { HookEditorDialog, type HookEditorRequest, type HookSavePayload } from "./HookEditorDialog"

const VIEW_CACHE_KEY = "com.plumeai.hooks:settings"

interface CachedSettingsState {
  scope: HookScope
  workspaceDir: string
  projects: ProjectChoice[]
  entries: ResolvedHook[]
  inspection: WorkspaceInspection | null
}

function entryDisplayName(entry: ResolvedHook): string {
  const name = (entry.definition.name || "").trim()
  if (name) return name
  const id = (entry.definition.id || "").trim()
  if (id) return id
  return (entry.definition.command || "").trim()
}

function entryCmdPreview(entry: ResolvedHook): string {
  const cmd = (entry.definition.command || "").trim()
  const isProc = entry.definition.mode === "process" || (!entry.definition.mode && (entry.definition.args?.length || 0) > 0)
  if (isProc && entry.definition.args && entry.definition.args.length > 0) {
    return `${cmd} ${formatArgs(entry.definition.args)}`
  }
  return cmd
}

function entryTimeoutSec(entry: ResolvedHook): number {
  const s = entry.definition.timeoutSeconds || entry.definition.timeout || 60
  return s > 0 ? s : 60
}

export default function HooksSettings() {
  const [hostLocale] = useSignal<string>("locale")
  const [themeSig] = useSignal<ThemeTokens>("theme")
  const th = () => themeSig() || defaultTheme
  const copy = createMemo(() => copyForLocale(hostLocale()))

  const cached = PlumeHost.loadViewCache(VIEW_CACHE_KEY) as CachedSettingsState | null

  const [scope, setScope] = createSignal<HookScope>(cached?.scope || "user")
  const [workspaceDir, setWorkspaceDir] = createSignal<string>(cached?.workspaceDir || "")
  const [projects, setProjects] = createSignal<ProjectChoice[]>(cached?.projects || [])
  const [entries, setEntries] = createSignal<ResolvedHook[]>(cached?.entries || [])
  const [inspection, setInspection] = createSignal<WorkspaceInspection | null>(cached?.inspection || null)
  const [loadError, setLoadError] = createSignal<string>("")
  const [actionError, setActionError] = createSignal<string>("")
  const [busy, setBusy] = createSignal<boolean>(false)

  const [editorReq, setEditorReq] = createSignal<HookEditorRequest>({
    open: false,
    editing: false,
    initialEvent: "PreToolUse",
    entry: null,
  })
  const [editorError, setEditorError] = createSignal<string>("")
  const [deleteTarget, setDeleteTarget] = createSignal<ResolvedHook | null>(null)
  let lastDeleteName = ""
  const deleteTargetName = () => {
    const t = deleteTarget()
    if (t) {
      lastDeleteName = entryDisplayName(t)
    }
    return lastDeleteName
  }

  let loadSeq = 0

  const persistCache = (next: CachedSettingsState) => {
    PlumeHost.saveViewCache(VIEW_CACHE_KEY, next)
  }

  const reload = async (opts?: { scope?: HookScope; workspaceDir?: string; consumeFocus?: boolean }) => {
    const seq = ++loadSeq
    const reqScope = opts?.scope ?? scope()
    const reqWS = opts?.workspaceDir ?? workspaceDir()
    try {
      const res = (await PlumeHost.rpc("hooks.list", {
        scope: reqScope,
        workspaceDir: reqWS,
        consumeFocus: Boolean(opts?.consumeFocus),
      })) as HooksListResponse
      if (seq !== loadSeq) return
      const nextScope: HookScope = res.scope === "project" ? "project" : "user"
      const nextProjects = Array.isArray(res.projects) ? res.projects : []
      let resolvedScope = nextScope
      let resolvedWS = (res.workspaceDir || "").trim()
      if (resolvedScope === "project" && nextProjects.length === 0 && !resolvedWS) {
        resolvedScope = "user"
        setActionError(copy().noProjectsHint)
      }
      setScope(resolvedScope)
      setWorkspaceDir(resolvedWS)
      setProjects(nextProjects)
      setEntries(Array.isArray(res.entries) ? res.entries : [])
      setInspection(res.inspection || null)
      setLoadError(res.loadError || "")
      persistCache({
        scope: resolvedScope,
        workspaceDir: resolvedWS,
        projects: nextProjects,
        entries: Array.isArray(res.entries) ? res.entries : [],
        inspection: res.inspection || null,
      })
    } catch (err: any) {
      if (seq !== loadSeq) return
      setLoadError(String(err?.message || err || "Failed to load hooks"))
    }
  }

  // 首次加载（消费可能由横幅/弹窗「在设置中管理」带入的待聚焦项目目录）。
  let initialized = false
  createEffect(() => {
    if (!initialized) {
      initialized = true
      void reload({ consumeFocus: true })
    }
  })

  // 后端修改信任/规则或从输入框待审横幅跳转时实时同步设置页并消费待聚焦工作区。
  onEvent("hooks.updated", (p: any) => {
    const hasFocus = Boolean(p && typeof p.focusWorkspace === "string" && p.focusWorkspace.trim() !== "")
    void reload({ consumeFocus: hasFocus })
  })

  const projectOptionsJSON = createMemo(() =>
    JSON.stringify(
      projects().map((p) => ({
        id: p.rootPath,
        label: p.name,
      })),
    ),
  )

  const groupedEvents = createMemo(() => {
    const map = new Map<HookEventName, ResolvedHook[]>()
    for (const item of entries()) {
      const list = map.get(item.event) || []
      list.push(item)
      map.set(item.event, list)
    }
    const out: { event: HookEventName; items: ResolvedHook[] }[] = []
    for (const ev of ALL_EVENTS) {
      const items = map.get(ev)
      if (items && items.length > 0) {
        out.push({ event: ev, items })
      }
    }
    return out
  })

  const pendingCount = () => inspection()?.pending?.length || 0

  const handleScopeChange = (idx: number) => {
    setActionError("")
    if (idx === 1) {
      if (projects().length === 0 && !workspaceDir()) {
        setScope("user")
        setActionError(copy().noProjectsHint)
        return
      }
      const nextWS = workspaceDir() || projects()[0]?.rootPath || ""
      setScope("project")
      setWorkspaceDir(nextWS)
      void reload({ scope: "project", workspaceDir: nextWS })
      return
    }
    setScope("user")
    void reload({ scope: "user" })
  }

  const openCreate = (ev: HookEventName) => {
    setEditorError("")
    setEditorReq({ open: true, editing: false, initialEvent: ev, entry: null })
  }

  const openEdit = (entry: ResolvedHook) => {
    setEditorError("")
    setEditorReq({ open: true, editing: true, initialEvent: entry.event, entry })
  }

  const handleSave = async (payload: HookSavePayload) => {
    setBusy(true)
    setEditorError("")
    setActionError("")
    try {
      await PlumeHost.rpc("hooks.save", {
        scope: scope(),
        workspaceDir: workspaceDir(),
        ...payload,
      })
      setEditorReq({ open: false, editing: false, initialEvent: "PreToolUse", entry: null })
      await reload()
    } catch (err: any) {
      setEditorError(String(err?.message || err || "Save failed"))
    } finally {
      setBusy(false)
    }
  }

  const handleTrust = async (entry: ResolvedHook, action: "approve" | "reject" | "revoke") => {
    setBusy(true)
    setActionError("")
    try {
      await PlumeHost.rpc("hooks.trust", {
        workspaceDir: workspaceDir(),
        fingerprint: entry.fingerprint,
        action,
      })
      await reload()
    } catch (err: any) {
      setActionError(String(err?.message || err || "Trust update failed"))
    } finally {
      setBusy(false)
    }
  }

  const handleToggle = async (entry: ResolvedHook) => {
    setBusy(true)
    setActionError("")
    try {
      await PlumeHost.rpc("hooks.toggle", {
        scope: entry.scope,
        workspaceDir: workspaceDir(),
        event: entry.event,
        groupIndex: entry.groupIndex,
        hookIndex: entry.hookIndex,
        origFingerprint: entry.fingerprint,
        enabled: entry.definition.enabled === false,
      })
      await reload()
    } catch (err: any) {
      setActionError(String(err?.message || err || "Toggle failed"))
    } finally {
      setBusy(false)
    }
  }

  const handleConfirmDelete = async () => {
    const target = deleteTarget()
    if (!target) return
    setBusy(true)
    setActionError("")
    try {
      await PlumeHost.rpc("hooks.delete", {
        scope: target.scope,
        workspaceDir: workspaceDir(),
        event: target.event,
        groupIndex: target.groupIndex,
        hookIndex: target.hookIndex,
        origFingerprint: target.fingerprint,
      })
      setDeleteTarget(null)
      await reload()
    } catch (err: any) {
      setActionError(String(err?.message || err || "Delete failed"))
      setDeleteTarget(null)
    } finally {
      setBusy(false)
    }
  }

  // 注意：宿主 SettingsPageHeader 已通过 manifest.json 渲染顶层页头，此处直接从作用域工具栏开始（避免双页头）。
  return (
    <Column key="hooks-settings-root" style={{ width: "100%", gap: 16 }}>
      {/* 顶部作用域工具栏 */}
      <Row key="hooks-scope-bar" style={{ width: "100%", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
        <PlumeSegmented
          key="hooks-scope-seg"
          labels={() => JSON.stringify([copy().scopeGlobal, copy().scopeProject])}
          selected={() => (scope() === "project" ? 1 : 0)}
          fillWidth={false}
          onChange={handleScopeChange}
        />

        <Show when={scope() === "project" && projects().length > 0}>
          <PlumeSelect
            key="hooks-project-select"
            label={() => copy().projectsLabel}
            value={() => workspaceDir()}
            options={projectOptionsJSON}
            width={220}
            menuWidth={260}
            onChange={(nextWS: string) => {
              setWorkspaceDir(nextWS)
              setActionError("")
              void reload({ scope: "project", workspaceDir: nextWS })
            }}
          />
        </Show>

        <Spacer />

        <PlumeIconButton
          key="hooks-refresh-btn"
          icon="refresh-cw"
          label={() => copy().refresh}
          tooltip={() => copy().refresh}
          tone="muted"
          size={30}
          iconSize={13.5}
          disabled={() => busy()}
          onClick={() => {
            setActionError("")
            void reload()
          }}
        />
        <PlumeButton
          key="hooks-add-btn"
          text={() => copy().addHook}
          icon="plus"
          tone="primary"
          size="sm"
          disabled={() => busy()}
          onClick={() => openCreate("PreToolUse")}
        />
      </Row>

      {/* 项目作用域待审核警示条 */}
      <Show when={scope() === "project" && pendingCount() > 0}>
        <PlumeCallout
          tone="warning"
          icon="shield-alert"
          title={() => copy().pendingBannerTitle(pendingCount())}
          text={() => copy().pendingBannerDetail}
        />
      </Show>

      <Show when={loadError() !== ""}>
        <PlumeCallout tone="danger" icon="circle-alert" title={() => copy().loadErrorTitle} text={() => loadError()} />
      </Show>

      <Show when={actionError() !== ""}>
        <PlumeCallout tone="danger" icon="circle-alert" text={() => actionError()} />
      </Show>

      {/* 空态卡片 */}
      <Show when={groupedEvents().length === 0}>
        <Column
          key="hooks-empty-card"
          style={{
            width: "100%",
            paddingTop: 20,
            paddingBottom: 20,
            paddingLeft: 16,
            paddingRight: 16,
            borderWidth: 1,
            borderColor: () => th().line,
            borderRadius: () => radiusCard(th()),
            background: () => th().settingsCard,
            alignItems: "center",
            gap: 8,
          }}
        >
          <Text style={{ fontSize: 13.5, fontWeight: 500, color: () => th().ink }}>
            {() => (scope() === "project" ? copy().emptyProjectTitle : copy().emptyGlobalTitle)}
          </Text>
          <Text style={{ fontSize: 12, lineHeight: 1.45, color: () => th().inkFaint, textAlign: "center" }}>
            {() => (scope() === "project" ? copy().emptyProjectDetail : copy().emptyGlobalDetail)}
          </Text>
          <PlumeButton
            key="hooks-empty-add-btn"
            text={() => copy().addHook}
            icon="plus"
            tone="primary"
            size="md"
            disabled={() => busy()}
            onClick={() => openCreate("PreToolUse")}
          />
        </Column>
      </Show>

      {/* 9 事件分组卡片列表 */}
      <Show when={groupedEvents().length > 0}>
        <Column key="hooks-event-groups" style={{ width: "100%", gap: 12 }}>
          <For each={groupedEvents()} key={(grp) => grp.event}>
            {(grp) => (
              <Column
                key={`hooks-grp-${grp.event}`}
                style={{
                  width: "100%",
                  borderWidth: 1,
                  borderColor: () => th().line,
                  borderRadius: () => radiusCard(th()),
                  background: () => th().settingsCard,
                  overflow: "hidden",
                }}
              >
                {/* 分组头 */}
                <Row
                  style={{
                    width: "100%",
                    paddingTop: 10,
                    paddingBottom: 10,
                    paddingLeft: 16,
                    paddingRight: 16,
                    alignItems: "center",
                    gap: 8,
                    background: () => (th().dark ? withAlpha(th().ink, 0.03) : withAlpha(th().bg, 0.7)),
                  }}
                >
                  <Column style={{ flexGrow: 1, minWidth: 0, gap: 2 }}>
                    <Row style={{ alignItems: "center", gap: 6 }}>
                      <Text style={{ fontFamily: "monospace", fontSize: 13, fontWeight: 600, color: () => th().ink }}>
                        {grp.event}
                      </Text>
                      <Text style={{ fontFamily: "monospace", fontSize: 12, color: () => th().inkFaint }}>
                        {String(grp.items.length)}
                      </Text>
                    </Row>
                    <Text
                      style={{
                        fontSize: 11.5,
                        color: () => th().inkFaint,
                        maxLines: 1,
                      }}
                    >
                      {() => copy().eventDesc[grp.event] || ""}
                    </Text>
                  </Column>
                  <PlumeIconButton
                    key={`hooks-grp-add-${grp.event}`}
                    icon="plus"
                    label={() => copy().addForEvent(grp.event)}
                    tooltip={() => copy().addForEvent(grp.event)}
                    tone="muted"
                    size={26}
                    iconSize={13}
                    disabled={() => busy()}
                    onClick={() => openCreate(grp.event)}
                  />
                </Row>

                {/* 单条钩子行 */}
                <For
                  each={grp.items}
                  key={(e) => `${e.event}:${e.groupIndex}:${e.hookIndex}:${e.fingerprint}`}
                >
                  {(entry) => {
                    const rowKey = `hooks-row-${entry.event}-${entry.groupIndex}-${entry.hookIndex}`
                    const isProc =
                      entry.definition.mode === "process" ||
                      (!entry.definition.mode && (entry.definition.args?.length || 0) > 0)
                    const isAsync = Boolean(entry.definition.async || entry.definition.background)
                    const isDisabled = entry.definition.enabled === false
                    const matcherLabel = (entry.matcher || "").trim() || copy().matcherAll
                    const trustTone =
                      entry.trust === "approved" ? "success" : entry.trust === "rejected" ? "danger" : "warning"
                    const trustLabel =
                      entry.trust === "approved"
                        ? copy().trustApproved
                        : entry.trust === "rejected"
                          ? copy().trustRejected
                          : copy().trustPending

                    return (
                      <Row
                        key={rowKey}
                        style={{
                          width: "100%",
                          flexWrap: "wrap",
                          paddingTop: 12,
                          paddingBottom: 12,
                          paddingLeft: 16,
                          paddingRight: 16,
                          alignItems: "center",
                          gap: 12,
                          borderTopWidth: 1,
                          borderColor: () => th().lineSoft,
                        }}
                      >
                        <Column style={{ flexGrow: 1, minWidth: 200, gap: 4 }}>
                          <Row style={{ alignItems: "center", gap: 6, flexWrap: "wrap" }}>
                            <Text style={{ fontSize: 13, fontWeight: 500, color: () => th().ink }}>
                              {entryDisplayName(entry)}
                            </Text>
                            <PlumeBadge text={matcherLabel} tone="neutral" />
                            <PlumeBadge text={isProc ? copy().modeProcess : copy().modeShell} tone="info" />
                            <PlumeBadge text={copy().timeoutSec(entryTimeoutSec(entry))} tone="neutral" />
                            <Show when={isAsync}>
                              <PlumeBadge text={() => copy().asyncBadge} tone="info" />
                            </Show>
                            <Show when={isDisabled}>
                              <PlumeBadge text={() => copy().disabledBadge} tone="neutral" />
                            </Show>
                            <Show when={entry.scope === "project"}>
                              <PlumeBadge text={trustLabel} tone={trustTone} dot />
                            </Show>
                          </Row>
                          <Text
                            style={{
                              fontFamily: "monospace",
                              fontSize: 12,
                              color: () => th().inkMuted,
                              maxLines: 1,
                            }}
                          >
                            {entryCmdPreview(entry)}
                          </Text>
                        </Column>

                        <Row style={{ alignItems: "center", gap: 4, flexWrap: "wrap" }}>
                          <Show when={entry.scope === "project" && entry.trust !== "approved"}>
                            <PlumeButton
                              key={`${rowKey}-approve`}
                              text={() => copy().approveAction}
                              icon="shield-check"
                              tone="outline"
                              size="sm"
                              disabled={() => busy()}
                              onClick={() => void handleTrust(entry, "approve")}
                            />
                          </Show>
                          <Show when={entry.scope === "project" && entry.trust !== "rejected"}>
                            <PlumeButton
                              key={`${rowKey}-reject`}
                              text={() => copy().rejectAction}
                              icon="x"
                              tone="danger-outline"
                              size="sm"
                              disabled={() => busy()}
                              onClick={() => void handleTrust(entry, "reject")}
                            />
                          </Show>
                          <Show when={entry.scope === "project" && entry.trust !== "pending"}>
                            <PlumeButton
                              key={`${rowKey}-revoke`}
                              text={() => copy().revokeAction}
                              tone="secondary"
                              size="sm"
                              disabled={() => busy()}
                              onClick={() => void handleTrust(entry, "revoke")}
                            />
                          </Show>
                          <PlumeIconButton
                            key={`${rowKey}-toggle`}
                            icon={isDisabled ? "play" : "pause"}
                            label={() => (isDisabled ? copy().enableAction : copy().disableAction)}
                            tooltip={() => (isDisabled ? copy().enableAction : copy().disableAction)}
                            tone="muted"
                            size={26}
                            iconSize={13}
                            disabled={() => busy()}
                            onClick={() => void handleToggle(entry)}
                          />
                          <PlumeIconButton
                            key={`${rowKey}-edit`}
                            icon="pencil"
                            label={() => copy().editAction}
                            tooltip={() => copy().editAction}
                            tone="muted"
                            size={26}
                            iconSize={13}
                            disabled={() => busy()}
                            onClick={() => openEdit(entry)}
                          />
                          <PlumeIconButton
                            key={`${rowKey}-del`}
                            icon="trash-2"
                            label={() => copy().deleteAction}
                            tooltip={() => copy().deleteAction}
                            tone="danger-hover"
                            size={26}
                            iconSize={13}
                            disabled={() => busy()}
                            onClick={() => setDeleteTarget(entry)}
                          />
                        </Row>
                      </Row>
                    )
                  }}
                </For>
              </Column>
            )}
          </For>
        </Column>
      </Show>

      {/* 新建 / 编辑钩子弹窗 */}
      <HookEditorDialog
        request={editorReq}
        scope={scope}
        copy={copy}
        theme={th}
        saving={busy}
        serverError={editorError}
        onClose={() => {
          if (!busy()) {
            setEditorReq({ open: false, editing: false, initialEvent: "PreToolUse", entry: null })
          }
        }}
        onSave={(payload) => void handleSave(payload)}
      />

      {/* 删除确认弹窗 */}
      <PlumeConfirmDialog
        key="hooks-delete-confirm"
        open={() => deleteTarget() !== null}
        title={() => copy().deleteConfirmTitle(deleteTargetName())}
        detail={() => copy().deleteConfirmDetail}
        width={420}
        cancelLabel={() => copy().cancel}
        confirmLabel={() => copy().confirmDelete}
        confirmTone="danger"
        cancelDisabled={() => busy()}
        confirmDisabled={() => busy()}
        onCancel={() => {
          if (!busy()) setDeleteTarget(null)
        }}
        onConfirm={() => void handleConfirmDelete()}
      />
    </Column>
  )
}
