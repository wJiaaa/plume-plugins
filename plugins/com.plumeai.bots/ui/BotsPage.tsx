import { Box, Column, Row, Show, Text, createEffect, createMemo } from "mygo/ui"
import {
  PlumeButton,
  PlumeChatPane,
  PlumeChatSlot,
  PlumeDialog,
  PlumeHost,
  PlumeRequests,
  onEvent,
  useSignal,
} from "mygo/go"
import { AvatarPile, BotAvatar } from "./Avatars"
import { BotConfigForm } from "./BotConfigForm"
import { BotsDialogs } from "./BotsDialogs"
import { BotsHeaderBar } from "./BotsHeader"
import { GroupComposer } from "./GroupComposer"
import { GroupConfigForm } from "./GroupConfigForm"
import { GroupTimeline } from "./GroupTimeline"
import { copyOf, fmt } from "./i18n"
import { SkillDraftCard } from "./SkillsSection"
import { createBotsStore } from "./store"
import { projectTitle, useLocale, useTheme } from "./theme"
import { TAB_CHAT, TAB_CONFIG, isGroupID } from "./types"

// 空页面上打招呼的三张脸。
const EMPTY_FACES = ["rabbit", "fox", "panda"]

export default function BotsPage() {
  const th = useTheme()
  const locale = useLocale()
  const c = () => copyOf(locale())

  const store = createBotsStore()

  // Handle initial deep-link focusSessionId and live context updates.
  const applyContext = (ctx: any) => {
    const sid = String(ctx?.focusSessionId || "").trim()
    if (sid) store.focusSession(sid)
  }
  try {
    applyContext((PlumeHost as any).context?.())
  } catch {
    // ignore outside full host
  }
  onEvent("context", (ctx: any) => applyContext(ctx))
  onEvent("host.focus_session", (ctx: any) => applyContext(ctx))

  if (!store.loaded()) store.requestLoad()
  if (!store.groupsLoaded()) store.requestGroups()

  const hostedHeader = () => {
    try {
      return Boolean((PlumeHost as any).context?.()?.hostedHeader)
    } catch {
      return false
    }
  }

  const selId = () => store.selected()
  const activeBot = () => (!isGroupID(selId()) ? store.botById(selId()) : undefined)
  const activeGroup = () => (isGroupID(selId()) ? store.groupById(selId()) : undefined)

  // Refresh group conversation whenever a group becomes selected.
  let refreshedGroup = ""
  createEffect(() => {
    const g = activeGroup()
    if (g && g.id !== refreshedGroup) {
      refreshedGroup = g.id
      store.conv(g.id).refresh()
      store.markSeen(g.id, Math.max(g.lastAt || 0, g.createdAt || 0))
    } else if (!g) {
      refreshedGroup = ""
    }
  })

  // Sync right-hand panel scope with the active group's project directories and member sessions.
  const [surfaceVisible] = useSignal<boolean>("surfaceVisible")
  let lastPanelScopeSig = "null"
  const emitPanelScope = (payload: any) => {
    try {
      const fn = (PlumeHost as any).setPanelScope
      if (typeof fn === "function") fn(payload)
    } catch {
      // ignore outside full host
    }
  }
  createEffect(() => {
    if (!surfaceVisible()) {
      lastPanelScopeSig = "null"
      return
    }
    const g = activeGroup()
    const rawProjects = g?.projects || []
    const known = store.projects()
    const projects = rawProjects
      .filter((pj) => Boolean(pj.dir))
      .map((pj) => ({
        id: pj.id || "",
        name: projectTitle(pj, known),
        dir: pj.dir,
      }))
    if (!g || projects.length === 0) {
      if (lastPanelScopeSig !== "null") {
        lastPanelScopeSig = "null"
        emitPanelScope(null)
      }
      return
    }
    const activeDir = String((g as any).activeProject || "")
    const defaultProject = projects.some((p) => p.dir === activeDir) ? activeDir : projects[0].dir
    const sessions: { id: string; label?: string; member?: string; dir?: string }[] = []
    for (const m of g.members || []) {
      const memberName = store.botName(m.botId) || m.botId
      if (m.sessionId) {
        sessions.push({ id: m.sessionId, label: memberName, member: memberName })
      }
      for (const ms of m.sessions || []) {
        if (ms.sessionId) {
          const pj = rawProjects.find((p) => p.dir === ms.dir)
          const pjName = pj ? projectTitle(pj, known) : ""
          sessions.push({
            id: ms.sessionId,
            label: pjName ? `${memberName} · ${pjName}` : memberName,
            member: memberName,
            dir: ms.dir,
          })
        }
      }
    }
    const payload = { key: g.id, projects, defaultProject, sessions }
    const sig = JSON.stringify(payload)
    if (sig === lastPanelScopeSig) return
    lastPanelScopeSig = sig
    emitPanelScope(payload)
  })

  // Collect all OTHER bot/group sessions so DM view can surface cross-partner approvals.
  const otherRequestScope = createMemo(() => {
    const curBot = activeBot()
    const curSid = curBot?.sessionId || ""
    const ids: string[] = []
    const map: Record<string, string> = {}
    for (const b of store.bots()) {
      if (b.sessionId && b.sessionId !== curSid) {
        ids.push(b.sessionId)
        map[b.sessionId] = b.name
      }
    }
    for (const g of store.groups()) {
      for (const m of g.members || []) {
        const label = `${g.name} · ${store.botName(m.botId) || m.botId}`
        if (m.sessionId && !map[m.sessionId]) {
          ids.push(m.sessionId)
          map[m.sessionId] = label
        }
        for (const ms of m.sessions || []) {
          if (ms.sessionId && !map[ms.sessionId]) {
            ids.push(ms.sessionId)
            map[ms.sessionId] = label
          }
        }
      }
    }
    return {
      idsJson: JSON.stringify(ids),
      mapJson: JSON.stringify(map),
    }
  })

  const isEmpty = () =>
    store.loaded() &&
    store.bots().length === 0 &&
    store.groups().length === 0 &&
    store.loadErr() === ""

  return (
    <Column
      style={() => ({
        width: "fill",
        height: "fill",
        backgroundColor: th().bg,
      })}
    >
      <Show when={() => !hostedHeader()}>
        <BotsHeaderBar store={store} />
      </Show>

      <Show when={() => store.loadErr() !== ""}>
        <Row
          style={() => ({
            width: "100%",
            paddingTop: 10,
            paddingBottom: 10,
            paddingLeft: 16,
            paddingRight: 16,
            gap: 12,
            alignItems: "center",
            borderWidth: [0, 0, 1, 0],
            borderColor: th().lineSoft,
            backgroundColor: th().bgSoft,
          })}
        >
          <Text style={() => ({ flexGrow: 1, minWidth: 0, fontSize: 13, color: th().danger })}>
            {() => fmt(c().loadFailed, { error: store.loadErr() })}
          </Text>
          <PlumeButton
            key="bots-page-retry"
            text={() => c().commonRetry}
            tone="outline"
            size="sm"
            onClick={() => {
              store.requestLoad()
              store.requestGroups()
            }}
          />
        </Row>
      </Show>

      <Show when={isEmpty}>
        <Box
          style={{
            flexGrow: 1,
            width: "100%",
            alignItems: "center",
            justifyContent: "center",
          }}
        >
          <Column style={{ align: "center", gap: 18, padding: 24 }}>
            <AvatarPile avatars={() => EMPTY_FACES} size={56} ringWidth={3} ringColor={() => th().bg} />
            <Text style={() => ({ fontSize: 15, fontWeight: 500, color: th().ink, textAlign: "center" })}>
              {() => c().emptyTitle}
            </Text>
            <PlumeButton
              key="bots-empty-new"
              text={() => c().newAgent}
              icon="plus"
              tone="primary"
              size="xl"
              onClick={() => store.openNewBot()}
            />
          </Column>
        </Box>
      </Show>

      <Show when={() => Boolean(activeBot())}>
        <Column style={{ flexGrow: 1, minHeight: 0, width: "100%" }}>
          <Show when={() => Boolean(activeBot()?.sessionId)}>
            <PlumeChatPane
              key={`bots-dm-${activeBot()?.id || ""}`}
              paneId={() => `bots-dm-${activeBot()?.id || ""}`}
              sessionId={() => activeBot()?.sessionId || ""}
              title={() => activeBot()?.name || ""}
              placeholder={() => fmt(c().chatPlaceholder, { name: activeBot()?.name || "" })}
              model={() => activeBot()?.model || ""}
              modelTip={() => c().modelTip}
              hidePermission={true}
              claimApprovals={true}
              emptySlot={true}
              aboveComposer={true}
              style={{ flexGrow: 1, minHeight: 0, width: "100%" }}
            >
              <PlumeChatSlot name="empty">
                <Column
                  style={{
                    width: "100%",
                    height: "100%",
                    alignItems: "center",
                    justifyContent: "center",
                    gap: 10,
                    padding: 24,
                  }}
                >
                  <BotAvatar
                    avatar={() => activeBot()?.avatar || "fox"}
                    size={64}
                    keyPrefix="bots-dm-empty-av"
                  />
                  <Text style={() => ({ fontSize: 16, fontWeight: 600, color: th().ink })}>
                    {() => activeBot()?.name || ""}
                  </Text>
                  <Text style={() => ({ fontSize: 13, color: th().inkMuted, maxWidth: 420, textAlign: "center" })}>
                    {() => activeBot()?.description || c().chatEmpty}
                  </Text>
                </Column>
              </PlumeChatSlot>
              <PlumeChatSlot name="aboveComposer">
                <Column style={{ width: "100%", gap: 6 }}>
                  <SkillDraftCard store={store} botId={() => activeBot()?.id || ""} />
                  <Row style={{ width: "100%", justifyContent: "center", paddingLeft: 16, paddingRight: 16 }}>
                    <Box style={{ flexGrow: 1, minWidth: 0, maxWidth: 760 }}>
                      <PlumeRequests
                        key={`bots-dm-other-req-${activeBot()?.id || ""}`}
                        sessionIds={() => otherRequestScope().idsJson}
                        sourceMap={() => otherRequestScope().mapJson}
                        others={true}
                      />
                    </Box>
                  </Row>
                </Column>
              </PlumeChatSlot>
            </PlumeChatPane>
          </Show>

          <Show when={() => !activeBot()?.sessionId}>
            <Box
              style={{
                flexGrow: 1,
                width: "100%",
                alignItems: "center",
                justifyContent: "center",
              }}
            >
              <Text style={() => ({ fontSize: 13.5, color: th().inkMuted })}>
                {() => c().chatUnavailable}
              </Text>
            </Box>
          </Show>
        </Column>
      </Show>

      <Show when={() => Boolean(activeGroup())}>
        <Column style={{ flexGrow: 1, minHeight: 0, width: "100%" }}>
          <GroupTimeline
            store={store}
            groupId={() => activeGroup()?.id || ""}
            conv={() => store.conv(activeGroup()?.id || "")}
          />
          <GroupComposer
            store={store}
            groupId={() => activeGroup()?.id || ""}
            conv={() => store.conv(activeGroup()?.id || "")}
          />
        </Column>
      </Show>

      <PlumeDialog
        key="bots-cfg-modal"
        open={() => store.tab() === TAB_CONFIG && Boolean(activeBot() || activeGroup())}
        title={() => c().tabConfig}
        width={640}
        estHeight={() => (activeBot() ? 660 : 600)}
        flush={true}
        onClose={() => store.setTab(TAB_CHAT)}
      >
        <Column
          style={() => ({
            width: "fill",
            height: activeBot() ? 640 : 580,
            background: th().settingsBg,
          })}
        >
          <Row
            style={{
              width: "fill",
              gap: 8,
              align: "center",
              padding: [20, 20, 8, 20],
              noShrink: true,
            }}
          >
            <Text style={() => ({ fontSize: 15, fontWeight: 500, color: th().ink, noShrink: true })}>
              {() => c().tabConfig}
            </Text>
            <Text
              style={() => ({
                fontSize: 13,
                color: th().inkMuted,
                singleLine: true,
                shrink: 1,
                minWidth: 0,
              })}
            >
              {() => {
                const b = activeBot()
                if (b) return b.name
                const g = activeGroup()
                return g ? g.name : ""
              }}
            </Text>
          </Row>
          <Box style={{ width: "fill", grow: 1, minHeight: 0 }}>
            <Show when={() => Boolean(activeBot())}>
              <BotConfigForm store={store} botId={() => activeBot()?.id || ""} />
            </Show>
            <Show when={() => Boolean(activeGroup())}>
              <GroupConfigForm store={store} groupId={() => activeGroup()?.id || ""} />
            </Show>
          </Box>
          <Row
            style={() => ({
              width: "fill",
              justify: "end",
              padding: [12, 20, 16, 20],
              borderWidth: [1, 0, 0, 0],
              borderColor: th().lineSoft,
              noShrink: true,
            })}
          >
            <PlumeButton
              key="bots-cfg-done"
              text={() => c().commonDone}
              tone="primary"
              onClick={() => store.setTab(TAB_CHAT)}
            />
          </Row>
        </Column>
      </PlumeDialog>

      <BotsDialogs store={store} />
    </Column>
  )
}
