import { Box, Column, For, Row, Show, Spacer, Text, createMemo, createSignal } from "mygo/ui"
import {
  PlumeButton,
  PlumeContextMenu,
  PlumeDialog,
  PlumeIcon,
  PlumeIconButton,
  PlumeListRow,
  PlumeScrollView,
  PlumeTextField,
} from "mygo/go"
import { AvatarPile, BotAvatar } from "./Avatars"
import { copyOf, fmt } from "./i18n"
import { createBotsStore } from "./store"
import {
  archivedGroupIDs,
  botStatus,
  plainLine,
  sortedBotIDs,
  sortedGroupIDs,
  toListRowStatus,
  useLocale,
  useTheme,
  withAlpha,
} from "./theme"
import { BotRecord, GroupRecord, TAB_CHAT, TAB_CONFIG, isGroupID } from "./types"

interface RowMenuState {
  targetId: string
  x: number
  y: number
  seq: number
}

export default function BotsSidebar() {
  const th = useTheme()
  const locale = useLocale()
  const c = () => copyOf(locale())

  const store = createBotsStore()
  if (!store.loaded()) store.requestLoad()
  if (!store.groupsLoaded()) store.requestGroups()

  const [query, setQuery] = createSignal("")
  const [archivedOpen, setArchivedOpen] = createSignal(false)
  const [menu, setMenu] = createSignal<RowMenuState>({ targetId: "", x: 0, y: 0, seq: 0 })
  const [renamingId, setRenamingId] = createSignal("")
  const [renameDraft, setRenameDraft] = createSignal("")

  const botIds = createMemo(() => sortedBotIDs(store.bots(), store.metaOf, query()))
  const groupIds = createMemo(() => sortedGroupIDs(store.groups(), query()))
  const archivedIds = createMemo(() => archivedGroupIDs(store.groups(), query()))

  const botSecondLine = (b: BotRecord): string => {
    const m = store.metaOf(b.sessionId)
    const st = botStatus(b, m)
    if (st === "waiting") return c().statusAwaiting
    if (st === "running") return c().statusReplying
    if (st === "failed") return c().statusFailed
    if (m.preview) return plainLine(m.preview)
    return b.description || ""
  }

  const groupSecondLine = (g: GroupRecord): string => {
    if (g.lastText) {
      const txt = plainLine(g.lastText)
      if (!g.lastAuthor || g.lastAuthor === "user") {
        return fmt(c().groupPreview, { name: c().you, text: txt })
      }
      const authorName = store.botName(g.lastAuthor) || c().formerMember
      return fmt(c().groupPreview, { name: authorName, text: txt })
    }
    return fmt(c().groupMembers, { count: (g.members || []).length })
  }

  const openMenu = (targetId: string, pt: any) => {
    const x = Number(pt?.x || 0)
    const y = Number(pt?.y || 0)
    setMenu((prev) => ({ targetId, x, y, seq: prev.seq + 1 }))
  }

  const menuItemsJson = () => {
    const tid = menu().targetId
    if (!tid) return "[]"
    const copy = c()
    if (isGroupID(tid)) {
      const g = store.groupById(tid)
      if (!g) return "[]"
      return JSON.stringify([
        { id: "pin", title: g.pinned ? copy.menuUnpin : copy.menuPin, icon: "pin" },
        { id: "mute", title: g.muted ? copy.menuUnmute : copy.menuMute, icon: "bell-off" },
        {
          id: "archive",
          title: g.archived ? copy.sidebarRowUnarchive : copy.sessionMenuArchive,
          icon: g.archived ? "archive-restore" : "archive",
        },
        { id: "config", title: copy.tabConfig, icon: "settings" },
        { id: "rename", title: copy.sessionMenuRename, icon: "pen-line" },
        { id: "sep-1", title: "", separator: true },
        { id: "delete", title: copy.commonDelete, icon: "trash-2", danger: true },
      ])
    }
    const b = store.botById(tid)
    if (!b) return "[]"
    return JSON.stringify([
      { id: "pin", title: b.pinned ? copy.menuUnpin : copy.menuPin, icon: "pin" },
      { id: "mute", title: b.muted ? copy.menuUnmute : copy.menuMute, icon: "bell-off" },
      { id: "config", title: copy.tabConfig, icon: "settings" },
      { id: "rename", title: copy.sessionMenuRename, icon: "pen-line" },
      { id: "sep-1", title: "", separator: true },
      { id: "delete", title: copy.commonDelete, icon: "trash-2", danger: true },
    ])
  }

  const handleMenuSelect = (actionId: string) => {
    const tid = menu().targetId
    if (!tid) return
    if (isGroupID(tid)) {
      const g = store.groupById(tid)
      if (!g) return
      switch (actionId) {
        case "pin":
          void store.patchGroup({ id: g.id, pinned: !g.pinned })
          break
        case "mute":
          void store.patchGroup({ id: g.id, muted: !g.muted })
          break
        case "archive":
          void store.patchGroup({ id: g.id, archived: !g.archived })
          break
        case "config":
          store.selectItem(g.id, TAB_CONFIG)
          break
        case "rename":
          setRenameDraft(g.name)
          setRenamingId(g.id)
          break
        case "delete":
          store.setDeleteGroupId(g.id)
          break
      }
      return
    }
    const b = store.botById(tid)
    if (!b) return
    switch (actionId) {
      case "pin":
        void store.patchBot({ id: b.id, pinned: !b.pinned })
        break
      case "mute":
        void store.patchBot({ id: b.id, muted: !b.muted })
        break
      case "config":
        store.selectItem(b.id, TAB_CONFIG)
        break
      case "rename":
        setRenameDraft(b.name)
        setRenamingId(b.id)
        break
      case "delete":
        store.setDeleteBotId(b.id)
        break
    }
  }

  const submitRename = () => {
    const id = renamingId()
    const name = renameDraft().trim()
    if (!id || !name) return
    if (isGroupID(id)) {
      void store.patchGroup({ id, name })
    } else {
      void store.patchBot({ id, name })
    }
    setRenamingId("")
  }

  const hasAny = () => store.bots().length > 0 || store.groups().length > 0
  const hasMatches = () =>
    botIds().length > 0 || groupIds().length > 0 || archivedIds().length > 0

  return (
    <Column
      style={() => ({
        width: "fill",
        height: "fill",
        backgroundColor: th().bgRail,
      })}
    >
      <Column style={{ width: "fill", padding: [0, 10, 4, 10], gap: 6, noShrink: true }}>
        <Row
          onClick={() => store.openNewBot()}
          style={() => ({
            width: "fill",
            height: 32,
            padding: [0, 10],
            gap: 8,
            align: "center",
            radius: th().rBtn,
            background: withAlpha(th().ink, th().dark ? 0.06 : 0.045),
            cursor: "pointer",
          })}
        >
          <PlumeIcon name="plus" size={15} />
          <Text style={() => ({ fontSize: 13.5, fontWeight: 500, color: th().ink, singleLine: true })}>
            {() => c().newAgent}
          </Text>
        </Row>
        <Row
          style={() => ({
            width: "fill",
            height: 30,
            padding: [0, 8],
            gap: 6,
            align: "center",
            radius: th().rBtn,
            background: withAlpha(th().ink, th().dark ? 0.08 : 0.035),
          })}
        >
          <PlumeTextField
            key="bots-sb-search"
            value={() => query()}
            label={() => c().searchPlaceholder}
            placeholder={() => c().searchPlaceholder}
            prefixIcon="search"
            fontSize={12.5}
            inline={true}
            clearable={true}
            onChange={(v: string) => setQuery(v)}
            onClear={() => setQuery("")}
            onEscape={() => setQuery("")}
          />
        </Row>
      </Column>

      <PlumeScrollView key="bots-sb-scroll" edgeFade={true} topInset={4} bottomInset={4} style={{ flexGrow: 1, minHeight: 0 }}>
        <Column style={{ width: "fill", padding: [6, 10, 8, 10], gap: 2 }}>
          <Show when={() => store.loaded() && !hasAny()}>
            <Box style={{ padding: 16, alignItems: "center" }}>
              <Text style={() => ({ fontSize: 12.5, color: th().inkFaint })}>
                {() => c().sidebarEmpty}
              </Text>
            </Box>
          </Show>

          <Show when={() => hasAny() && query().trim() !== "" && !hasMatches()}>
            <Box style={{ padding: 16, alignItems: "center" }}>
              <Text style={() => ({ fontSize: 12.5, color: th().inkFaint })}>
                {() => c().noMatch}
              </Text>
            </Box>
          </Show>

          <Show when={() => botIds().length > 0}>
            <Column style={{ width: "fill", gap: 2 }}>
              <Row style={{ width: "fill", padding: [4, 8, 6, 8], align: "center" }}>
                <Text style={() => ({ fontSize: 12, fontWeight: 500, color: th().inkFaint, singleLine: true })}>
                  {() => c().sectionAgents}
                </Text>
              </Row>
              <For each={() => botIds()} keyFn={(id) => id}>
                {(id) => {
                  const rec = () => store.botById(id)
                  const meta = () => {
                    const b = rec()
                    return b ? store.metaOf(b.sessionId) : { updatedAt: 0 }
                  }
                  const status = () => {
                    const b = rec()
                    if (!b) return "idle"
                    return toListRowStatus(botStatus(b, meta()), store.unreadBot(b))
                  }
                  const cardJson = () => {
                    const b = rec()
                    if (!b) return ""
                    return JSON.stringify({
                      title: b.name,
                      updatedAt: Math.max(meta().updatedAt || 0, b.createdAt || 0),
                      summary: botSecondLine(b),
                    })
                  }
                  return (
                    <PlumeListRow
                      key={`bots-sb-bot-${id}`}
                      title={() => {
                        const b = rec()
                        if (!b) return ""
                        return b.muted ? `${b.name} (${c().muted})` : b.name
                      }}
                      tooltip={() => {
                        const b = rec()
                        return b ? botSecondLine(b) : ""
                      }}
                      status={() => status()}
                      updatedAt={() => {
                        const b = rec()
                        return b ? Math.max(meta().updatedAt || 0, b.createdAt || 0) : 0
                      }}
                      selected={() => store.selected() === id}
                      pinned={() => Boolean(rec()?.pinned)}
                      card={() => cardJson()}
                      dragGroup="bots-agents"
                      dragId={id}
                      dragIds={() => JSON.stringify(botIds())}
                      onClick={() => {
                        const b = rec()
                        if (!b) return
                        store.markSeen(b.id, Math.max(meta().updatedAt || 0, b.createdAt || 0))
                        store.selectItem(b.id, TAB_CHAT)
                      }}
                      onMenu={(pt: any) => openMenu(id, pt)}
                      onPin={(nextPinned: boolean) => {
                        void store.patchBot({ id, pinned: nextPinned })
                      }}
                      onReorder={(nextOrder: string[]) => {
                        if (Array.isArray(nextOrder) && nextOrder.length > 0) {
                          void store.reorderBots(nextOrder)
                        }
                      }}
                    >
                      <BotAvatar
                        avatar={() => rec()?.avatar || "fox"}
                        size={22}
                        keyPrefix={`bots-sb-av-${id}`}
                      />
                    </PlumeListRow>
                  )
                }}
              </For>
            </Column>
          </Show>

          <Show when={() => store.bots().length >= 1 || groupIds().length > 0 || archivedIds().length > 0}>
            <Column style={{ width: "fill", gap: 2 }}>
              <Row style={{ width: "fill", padding: [14, 2, 4, 8], align: "center", gap: 4 }}>
                <Text style={() => ({ fontSize: 12, fontWeight: 500, color: th().inkFaint, singleLine: true })}>
                  {() => c().sectionGroups}
                </Text>
                <Spacer />
                <PlumeIconButton
                  key="bots-sb-newgroup"
                  icon="plus"
                  label={() => c().newGroup}
                  tooltip={() => c().newGroup}
                  tone="ghost"
                  size={22}
                  iconSize={13}
                  onClick={() => store.openNewGroup()}
                />
              </Row>

              <For each={() => groupIds()} keyFn={(gid) => gid}>
                {(gid) => {
                  const rec = () => store.groupById(gid)
                  const cardJson = () => {
                    const g = rec()
                    if (!g) return ""
                    return JSON.stringify({
                      title: g.name,
                      updatedAt: Math.max(g.lastAt || 0, g.createdAt || 0),
                      summary: groupSecondLine(g),
                    })
                  }
                  return (
                    <PlumeListRow
                      key={`bots-sb-grp-${gid}`}
                      title={() => {
                        const g = rec()
                        if (!g) return ""
                        return g.muted ? `${g.name} (${c().muted})` : g.name
                      }}
                      tooltip={() => {
                        const g = rec()
                        return g ? groupSecondLine(g) : ""
                      }}
                      status={() => {
                        const g = rec()
                        return g && store.unreadGroup(g) ? "unread" : "idle"
                      }}
                      updatedAt={() => {
                        const g = rec()
                        return g ? Math.max(g.lastAt || 0, g.createdAt || 0) : 0
                      }}
                      selected={() => store.selected() === gid}
                      pinned={() => Boolean(rec()?.pinned)}
                      archived={false}
                      card={() => cardJson()}
                      dragGroup="bots-groups"
                      dragId={gid}
                      dragIds={() => JSON.stringify(groupIds())}
                      onClick={() => {
                        const g = rec()
                        if (!g) return
                        store.markSeen(g.id, Math.max(g.lastAt || 0, g.createdAt || 0))
                        store.selectItem(g.id, TAB_CHAT)
                      }}
                      onMenu={(pt: any) => openMenu(gid, pt)}
                      onPin={(nextPinned: boolean) => {
                        void store.patchGroup({ id: gid, pinned: nextPinned })
                      }}
                      onArchive={(nextArch: boolean) => {
                        void store.patchGroup({ id: gid, archived: nextArch })
                      }}
                      onReorder={(nextOrder: string[]) => {
                        if (Array.isArray(nextOrder) && nextOrder.length > 0) {
                          void store.reorderGroups(nextOrder)
                        }
                      }}
                    >
                      <AvatarPile
                        avatars={() => {
                          const g = rec()
                          return g ? store.groupBots(g).map((b) => b.avatar) : []
                        }}
                        size={16}
                        ringColor={() => th().bgRail}
                      />
                    </PlumeListRow>
                  )
                }}
              </For>

              <Show when={() => archivedIds().length > 0}>
                <Column style={{ width: "fill", gap: 2, marginTop: 4 }}>
                  <Row style={{ width: "fill", justify: "center" }}>
                    <PlumeButton
                      key="bots-groups-archived"
                      text={() => fmt(c().archivedGroups, { count: archivedIds().length })}
                      icon="archive"
                      iconSize={12}
                      tone="ghost"
                      size="xs"
                      onClick={() => setArchivedOpen(!archivedOpen())}
                    />
                  </Row>
                  <Show when={() => archivedOpen() || query().trim() !== ""}>
                    <For each={() => archivedIds()} keyFn={(gid) => gid}>
                      {(gid) => {
                        const rec = () => store.groupById(gid)
                        return (
                          <PlumeListRow
                            key={`bots-sb-arch-${gid}`}
                            title={() => rec()?.name || ""}
                            status="idle"
                            updatedAt={() => {
                              const g = rec()
                              return g ? Math.max(g.lastAt || 0, g.createdAt || 0) : 0
                            }}
                            selected={() => store.selected() === gid}
                            archived={true}
                            onClick={() => {
                              const g = rec()
                              if (!g) return
                              store.selectItem(g.id, TAB_CHAT)
                            }}
                            onMenu={(pt: any) => openMenu(gid, pt)}
                            onArchive={(nextArch: boolean) => {
                              void store.patchGroup({ id: gid, archived: nextArch })
                            }}
                          >
                            <AvatarPile
                              avatars={() => {
                                const g = rec()
                                return g ? store.groupBots(g).map((b) => b.avatar) : []
                              }}
                              size={20}
                              ringColor={() => th().bgRail}
                            />
                          </PlumeListRow>
                        )
                      }}
                    </For>
                  </Show>
                </Column>
              </Show>
            </Column>
          </Show>
        </Column>
      </PlumeScrollView>

      <PlumeContextMenu
        key="bots-sb-ctx-menu"
        label={() => {
          const tid = menu().targetId
          return isGroupID(tid) ? store.groupById(tid)?.name || "" : store.botName(tid)
        }}
        items={() => menuItemsJson()}
        openAtX={() => menu().x}
        openAtY={() => menu().y}
        openSeq={() => menu().seq}
        onSelect={handleMenuSelect}
        onClose={() => setMenu((prev) => ({ ...prev, targetId: "" }))}
      />

      <PlumeDialog
        key="bots-sb-rename-dlg"
        open={() => renamingId() !== ""}
        title={() => c().sessionMenuRename}
        width={400}
        cancelLabel={() => c().commonCancel}
        confirmLabel={() => c().commonSave}
        confirmDisabled={() => renameDraft().trim() === ""}
        onClose={() => setRenamingId("")}
        onConfirm={submitRename}
      >
        <Box style={{ paddingTop: 4, paddingBottom: 4 }}>
          <PlumeTextField
            key="bots-sb-rename-input"
            value={() => renameDraft()}
            label={() => c().sessionMenuRename}
            autoFocus={true}
            onChange={(v: string) => setRenameDraft(v)}
            onSubmit={submitRename}
          />
        </Box>
      </PlumeDialog>
    </Column>
  )
}
