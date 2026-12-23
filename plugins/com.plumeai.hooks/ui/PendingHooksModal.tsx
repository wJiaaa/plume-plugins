import { Box, Column, Row, Text, Spacer, Show, For, createSignal, createMemo, createEffect } from "mygo/ui"
import {
  PlumeHost,
  PlumeButton,
  PlumeIconButton,
  PlumeBadge,
  PlumeCallout,
  PlumeIcon,
  PlumeEmptyState,
  PlumeScrollView,
  useSignal,
  onEvent,
} from "mygo/go"
import {
  copyForLocale,
  type PendingHooksResponse,
  type ResolvedHook,
} from "./i18n"
import { codeBg, codeFg, defaultTheme, formatArgs, radiusCard, radiusSM, type ThemeTokens } from "./theme"

function entryCmdPreview(entry: ResolvedHook): string {
  const cmd = (entry.definition.command || "").trim()
  const isProc =
    entry.definition.mode === "process" ||
    (!entry.definition.mode && (entry.definition.args?.length || 0) > 0)
  if (isProc && entry.definition.args && entry.definition.args.length > 0) {
    return `${cmd} ${formatArgs(entry.definition.args)}`
  }
  return cmd
}

function entryTimeoutSec(entry: ResolvedHook): number {
  const s = entry.definition.timeoutSeconds || entry.definition.timeout || 60
  return s > 0 ? s : 60
}

export default function PendingHooksModal() {
  PlumeHost.setModalStyle({ maxWidth: 580, maxHeight: 620, backdropStyle: "standard" })

  const [hostLocale] = useSignal<string>("locale")
  const [hostSessionId] = useSignal<string>("sessionId")
  const [themeSig] = useSignal<ThemeTokens>("theme")
  const th = () => themeSig() || defaultTheme
  const copy = createMemo(() => copyForLocale(hostLocale()))

  const [workspaceDir, setWorkspaceDir] = createSignal<string>("")
  const [configPath, setConfigPath] = createSignal<string>("")
  const [pending, setPending] = createSignal<ResolvedHook[]>([])
  const [selected, setSelected] = createSignal<Record<string, boolean>>({})
  const [errorText, setErrorText] = createSignal<string>("")
  const [busy, setBusy] = createSignal<boolean>(false)

  const normalizedHostSessionId = () => {
    const sid = (hostSessionId() || "").trim()
    return sid === "hooks-pending-modal" ? "" : sid
  }

  let reqSeq = 0

  const reload = async () => {
    const seq = ++reqSeq
    try {
      const res = (await PlumeHost.rpc("hooks.pending", {
        sessionId: normalizedHostSessionId(),
        workspaceDir: workspaceDir(),
      })) as PendingHooksResponse
      if (seq !== reqSeq) return
      const nextList = Array.isArray(res.pending) ? res.pending : []
      setWorkspaceDir(res.workspaceDir || "")
      setConfigPath(res.configPath || "")
      setPending(nextList)
      setErrorText(res.loadError || "")
      // 保留仍存在于待审列表中的勾选状态。
      const valid = new Set(nextList.map((it) => it.fingerprint))
      setSelected((cur) => {
        const next: Record<string, boolean> = {}
        for (const k of Object.keys(cur)) {
          if (cur[k] && valid.has(k)) next[k] = true
        }
        return next
      })
    } catch (err: any) {
      if (seq !== reqSeq) return
      setErrorText(String(err?.message || err || "Failed to load pending hooks"))
    }
  }

  createEffect(() => {
    void hostSessionId()
    void reload()
  })

  onEvent("hooks.updated", (p: any) => {
    const evWS = String(p?.workspaceDir || "").trim()
    const curWS = workspaceDir().trim()
    if (!evWS || !curWS || evWS === curWS) {
      void reload()
    }
  })

  const selectedFingerprints = createMemo(() => {
    const map = selected()
    return pending()
      .map((it) => it.fingerprint)
      .filter((fp) => Boolean(map[fp]))
  })

  const allSelected = createMemo(
    () => pending().length > 0 && selectedFingerprints().length === pending().length,
  )

  const toggleSelect = (fp: string) => {
    setSelected((cur) => ({ ...cur, [fp]: !cur[fp] }))
  }

  const selectAllItems = () => {
    const next: Record<string, boolean> = {}
    for (const it of pending()) {
      next[it.fingerprint] = true
    }
    setSelected(next)
  }

  const clearSelection = () => {
    setSelected({})
  }

  const runTrust = async (fps: string[], action: "approve" | "reject") => {
    if (fps.length === 0 || !workspaceDir()) return
    setBusy(true)
    setErrorText("")
    try {
      const res = (await PlumeHost.rpc("hooks.trust", {
        workspaceDir: workspaceDir(),
        fingerprints: fps,
        action,
      })) as { pendingCount?: number }
      await reload()
      if ((res?.pendingCount ?? pending().length) === 0) {
        PlumeHost.closeModal()
      }
    } catch (err: any) {
      setErrorText(String(err?.message || err || "Trust update failed"))
    } finally {
      setBusy(false)
    }
  }

  const handleManageInSettings = async () => {
    setBusy(true)
    setErrorText("")
    try {
      await PlumeHost.rpcWithGesture("hooks.openSettings", {
        workspaceDir: workspaceDir(),
      })
      PlumeHost.closeModal()
    } catch (err: any) {
      setErrorText(String(err?.message || err || "Failed to open settings"))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Column
      key="hooks-pending-modal-shell"
      style={{ width: "100%", height: "100%", padding: 20, gap: 12 }}
    >
      {/* 顶栏 */}
      <Row style={{ width: "100%", alignItems: "center", gap: 8 }}>
        <PlumeIcon name="shield-alert" size={16} tone="warning" />
        <Text style={{ fontSize: 16, fontWeight: 600, color: () => th().ink }}>
          {() => copy().pendingModalTitle}
        </Text>
        <Show when={pending().length > 0}>
          <PlumeBadge text={() => copy().pendingCountBadge(pending().length)} tone="warning" dot />
        </Show>
        <Spacer />
        <PlumeIconButton
          key="hooks-pending-refresh"
          icon="refresh-cw"
          label={() => copy().refresh}
          tooltip={() => copy().refresh}
          tone="muted"
          size={28}
          iconSize={13}
          disabled={() => busy()}
          onClick={() => void reload()}
        />
        <PlumeIconButton
          key="hooks-pending-x"
          icon="x"
          label={() => copy().close}
          tone="muted"
          size={28}
          iconSize={14}
          onClick={() => PlumeHost.closeModal()}
        />
      </Row>

      {/* 工作树与配置文件路径信息框 */}
      <Column
        style={{
          width: "100%",
          paddingTop: 8,
          paddingBottom: 8,
          paddingLeft: 10,
          paddingRight: 10,
          borderWidth: 1,
          borderColor: () => th().line,
          borderRadius: () => radiusSM(th()),
          background: () => th().input,
          gap: 3,
        }}
      >
        <Text style={{ fontSize: 11.5, color: () => th().inkMuted }}>
          {() => copy().pendingWorktreeNote}
        </Text>
        <Show when={workspaceDir() !== ""}>
          <Text style={{ fontFamily: "monospace", fontSize: 11.5, color: () => th().inkFaint, maxLines: 1 }}>
            {() => copy().pendingWorktreePath(workspaceDir())}
          </Text>
        </Show>
        <Show when={configPath() !== ""}>
          <Text style={{ fontFamily: "monospace", fontSize: 11.5, color: () => th().inkFaint, maxLines: 1 }}>
            {() => copy().pendingConfigPath(configPath())}
          </Text>
        </Show>
      </Column>

      <Show when={errorText() !== ""}>
        <PlumeCallout tone="danger" icon="circle-alert" text={() => errorText()} />
      </Show>

      {/* 批量选择工具栏 */}
      <Show when={pending().length > 0}>
        <Row style={{ width: "100%", alignItems: "center", gap: 6 }}>
          <Text style={{ fontSize: 12, color: () => th().inkMuted }}>
            {() => copy().pendingSelectedCount(selectedFingerprints().length, pending().length)}
          </Text>
          <Spacer />
          <PlumeButton
            key="hooks-pending-sel-all"
            text={() => copy().selectAll}
            tone="ghost"
            size="xs"
            disabled={() => busy() || allSelected()}
            onClick={selectAllItems}
          />
          <PlumeButton
            key="hooks-pending-sel-clear"
            text={() => copy().clearSelection}
            tone="ghost"
            size="xs"
            disabled={() => busy() || selectedFingerprints().length === 0}
            onClick={clearSelection}
          />
        </Row>
      </Show>

      {/* 待审项目钩子列表 / 空态 */}
      <Box style={{ width: "100%", flexGrow: 1, minHeight: 160 }}>
        <Show when={pending().length === 0}>
          <PlumeEmptyState
            key="hooks-pending-empty"
            icon="shield-check"
            title={() => copy().pendingEmptyTitle}
          />
        </Show>
        <Show when={pending().length > 0}>
          <PlumeScrollView key="hooks-pending-scroll" topInset={2} bottomInset={4}>
            <Column style={{ width: "100%", gap: 8, paddingRight: 4 }}>
              <For each={pending()} key={(it) => it.fingerprint}>
                {(item) => {
                  const checked = () => Boolean(selected()[item.fingerprint])
                  const isProc =
                    item.definition.mode === "process" ||
                    (!item.definition.mode && (item.definition.args?.length || 0) > 0)
                  const matcherLabel = (item.matcher || "").trim() || copy().matcherAll
                  return (
                    <Column
                      key={`hooks-pend-card-${item.fingerprint}`}
                      style={{
                        width: "100%",
                        paddingTop: 10,
                        paddingBottom: 10,
                        paddingLeft: 12,
                        paddingRight: 12,
                        borderWidth: 1,
                        borderColor: () => (checked() ? th().accent : th().line),
                        borderRadius: () => radiusCard(th()),
                        background: () => th().settingsCard,
                        gap: 6,
                      }}
                    >
                      <Row style={{ width: "100%", alignItems: "center", gap: 8 }}>
                        <PlumeIconButton
                          key={`hooks-pend-chk-${item.fingerprint}`}
                          icon={() => (checked() ? "check-square" : "square")}
                          label={() => item.event}
                          tone="muted"
                          active={() => checked()}
                          size={24}
                          iconSize={14}
                          disabled={() => busy()}
                          onClick={() => toggleSelect(item.fingerprint)}
                        />
                        <PlumeBadge text={item.event} tone="info" />
                        <PlumeBadge text={copy().pendingMatcherPrefix(matcherLabel)} tone="neutral" />
                        <PlumeBadge text={isProc ? copy().modeProcess : copy().modeShell} tone="neutral" />
                        <PlumeBadge text={copy().pendingTimeoutLabel(entryTimeoutSec(item))} tone="neutral" />
                        <Show when={Boolean(item.definition.async || item.definition.background)}>
                          <PlumeBadge text={() => copy().asyncBadge} tone="info" />
                        </Show>
                        <Spacer />
                        <PlumeButton
                          key={`hooks-pend-no-${item.fingerprint}`}
                          text={() => copy().pendingRejectBtn}
                          tone="danger-outline"
                          size="xs"
                          disabled={() => busy()}
                          onClick={() => void runTrust([item.fingerprint], "reject")}
                        />
                        <PlumeButton
                          key={`hooks-pend-ok-${item.fingerprint}`}
                          text={() => copy().pendingApproveBtn}
                          tone="primary"
                          size="xs"
                          disabled={() => busy()}
                          onClick={() => void runTrust([item.fingerprint], "approve")}
                        />
                      </Row>

                      <Show when={Boolean((item.definition.name || "").trim())}>
                        <Text style={{ fontSize: 12.5, fontWeight: 500, color: () => th().ink }}>
                          {(item.definition.name || "").trim()}
                        </Text>
                      </Show>

                      <Box
                        style={{
                          width: "100%",
                          paddingTop: 6,
                          paddingBottom: 6,
                          paddingLeft: 8,
                          paddingRight: 8,
                          borderWidth: 1,
                          borderColor: () => th().lineSoft,
                          borderRadius: () => radiusSM(th()),
                          background: () => codeBg(th()),
                        }}
                      >
                        <Text style={{ fontFamily: "monospace", fontSize: 12, color: () => codeFg(th()) }}>
                          {entryCmdPreview(item)}
                        </Text>
                      </Box>

                      <Text style={{ fontFamily: "monospace", fontSize: 11, color: () => th().inkFaint }}>
                        {() => copy().pendingFingerprintLabel(item.fingerprint)}
                      </Text>
                    </Column>
                  )
                }}
              </For>
            </Column>
          </PlumeScrollView>
        </Show>
      </Box>

      {/* 底栏：左侧关闭与在设置中管理；右侧常驻拒绝所选与批准所选（未勾选置灰禁用防跳动） */}
      <Row style={{ width: "100%", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
        <PlumeButton
          key="hooks-pending-close"
          text={() => copy().close}
          tone="secondary"
          size="sm"
          onClick={() => PlumeHost.closeModal()}
        />
        <PlumeButton
          key="hooks-pending-manage"
          text={() => copy().pendingManageAll}
          icon="settings"
          tone="ghost"
          size="sm"
          disabled={() => busy()}
          onClick={() => void handleManageInSettings()}
        />
        <Spacer />
        <PlumeButton
          key="hooks-pending-reject-sel"
          text={() => copy().pendingRejectSelected}
          tone="danger"
          size="sm"
          disabled={() => busy() || selectedFingerprints().length === 0}
          onClick={() => void runTrust(selectedFingerprints(), "reject")}
        />
        <PlumeButton
          key="hooks-pending-approve-sel"
          text={() => copy().pendingApproveSelected}
          tone="primary"
          size="sm"
          disabled={() => busy() || selectedFingerprints().length === 0}
          onClick={() => void runTrust(selectedFingerprints(), "approve")}
        />
      </Row>
    </Column>
  )
}
