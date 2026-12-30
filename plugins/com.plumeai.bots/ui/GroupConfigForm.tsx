import { Box, Column, For, Row, Show, Text, createEffect, createSignal } from "mygo/ui"
import {
  PlumeButton,
  PlumeHost,
  PlumeIcon,
  PlumeIconButton,
  PlumeInlineConfirm,
  PlumePopover,
  PlumePopoverSlot,
  PlumeScrollView,
  PlumeSectionBlock,
  PlumeSectionHeader,
  PlumeSectionSlot,
  PlumeSelect,
  PlumeSettingRow,
  PlumeTextField,
} from "mygo/go"
import { BotAvatar } from "./Avatars"
import { copyOf, fmt, permLabel, shortPath } from "./i18n"
import { BotsStore } from "./store"
import {
  effectivePerm,
  heir,
  projectTitle,
  sortedBotIDs,
  useLocale,
  usePermissionMode,
  useTheme,
  withAlpha,
} from "./theme"
import { GroupPatch, GroupProject, MIN_GROUP_MEMBERS, PathPickResult } from "./types"

export function GroupConfigForm(props: { store: BotsStore; groupId: () => string }) {
  const th = useTheme()
  const locale = useLocale()
  const globalPerm = usePermissionMode()
  const c = () => copyOf(locale())

  const [name, setName] = createSignal("")
  const [busy, setBusy] = createSignal(false)
  const [errText, setErrText] = createSignal("")
  const [noticeText, setNoticeText] = createSignal("")
  const [addMemberOpen, setAddMemberOpen] = createSignal(false)
  const [addProjOpen, setAddProjOpen] = createSignal(false)
  const [confirmKey, setConfirmKey] = createSignal("")
  const [removing, setRemoving] = createSignal<string[]>([])

  let loadedFor = ""
  const group = () => props.store.groupById(props.groupId())

  createEffect(() => {
    const g = group()
    if (!g) return
    if (g.id !== loadedFor) {
      loadedFor = g.id
      setName(g.name || "")
      setErrText("")
      setNoticeText("")
      setConfirmKey("")
      setRemoving([])
    }
  })

  const runPatch = (patch: GroupPatch, okNotice = "", removeToken = "") => {
    setBusy(true)
    setErrText("")
    void props.store
      .patchGroup(patch)
      .then(() => {
        if (okNotice) setNoticeText(okNotice)
      })
      .catch((err: any) => {
        setErrText(fmt(c().saveFailedDetail, { error: String(err?.message || err) }))
      })
      .finally(() => {
        setBusy(false)
        if (removeToken) {
          setRemoving((prev) => prev.filter((x) => x !== removeToken))
        }
      })
  }

  const saveName = () => {
    const g = group()
    if (!g) return
    const next = name().trim()
    if (!next || next === g.name) return
    runPatch({ id: g.id, name: next })
  }

  const memberIds = () => (group()?.members || []).map((m) => m.botId)
  const shownMembers = () =>
    memberIds().filter((id) => !removing().includes("m:" + id))

  const candidateBots = () => {
    const inside = new Set(memberIds())
    return sortedBotIDs(props.store.bots(), props.store.metaOf, "").filter((id) => !inside.has(id))
  }

  const addMember = (botId: string) => {
    setAddMemberOpen(false)
    const g = group()
    if (!g) return
    const next = [...memberIds(), botId]
    runPatch({ id: g.id, members: next })
  }

  const removeMember = (botId: string) => {
    const g = group()
    if (!g) return
    setConfirmKey("")
    const tok = "m:" + botId
    const nextRemoving = [...removing(), tok]
    setRemoving(nextRemoving)
    const nextMembers = memberIds().filter(
      (id) => id !== botId && !nextRemoving.includes("m:" + id),
    )
    const nextOwnerId = heir(g, botId)
    const okNote = nextOwnerId
      ? fmt(c().groupOwnerMoved, { name: props.store.botName(nextOwnerId) })
      : ""
    runPatch({ id: g.id, members: nextMembers }, okNote, tok)
  }

  const ownerOptionsJson = () => {
    const opts = memberIds().map((id) => ({
      id,
      label: props.store.botName(id) || id,
    }))
    return JSON.stringify(opts)
  }

  const projects = () => group()?.projects || []
  const shownProjects = () =>
    projects().filter((pj) => !removing().includes("p:" + pj.dir))

  const addableProjects = () => {
    const have = new Set(projects().map((p) => p.dir))
    return props.store.projects().filter((p) => !have.has(p.path))
  }

  const addProject = (pj: GroupProject) => {
    const g = group()
    const dir = String(pj.dir || "").trim()
    if (!g || !dir) return
    if (projects().some((x) => x.dir === dir)) return
    runPatch({ id: g.id, projects: [...projects(), { ...pj, dir }] })
  }

  const removeProject = (dir: string) => {
    const g = group()
    if (!g) return
    setConfirmKey("")
    const tok = "p:" + dir
    const nextRemoving = [...removing(), tok]
    setRemoving(nextRemoving)
    const nextProjects = projects().filter(
      (p) => p.dir !== dir && !nextRemoving.includes("p:" + p.dir),
    )
    runPatch({ id: g.id, projects: nextProjects }, "", tok)
  }

  const pickFolder = () => {
    setAddProjOpen(false)
    void (PlumeHost as any)
      .pickDirectory({ title: c().groupProjectAdd })
      .then((res: PathPickResult) => {
        if (res?.status === "ok" && Array.isArray(res.paths) && res.paths[0]) {
          addProject({ dir: res.paths[0] })
        }
      })
      .catch(() => {})
  }

  const canRemoveMember = () => shownMembers().length > MIN_GROUP_MEMBERS

  return (
    <Column
      style={() => ({
        width: "fill",
        height: "fill",
        backgroundColor: th().settingsBg,
      })}
    >
      <PlumeScrollView key={`bots-gcfg-scroll-${props.groupId()}`} style={{ flexGrow: 1, minHeight: 0 }}>
        <Column
          style={{
            width: "fill",
            padding: [16, 24, 32, 24],
            gap: 24,
          }}
        >
          <PlumeSectionBlock>
            <PlumeSettingRow icon="messages-square" title={() => c().groupNameLabel}>
              <Box style={{ width: 220 }}>
                <PlumeTextField
                  key={`bots-gcfg-name-${props.groupId()}`}
                  value={() => name()}
                  label={() => c().groupNameLabel}
                  placeholder={() => c().groupNamePlaceholder}
                  onChange={(v: string) => setName(v)}
                  onSubmit={saveName}
                  onBlur={saveName}
                />
              </Box>
            </PlumeSettingRow>

            <PlumeSettingRow
              icon="user"
              title={() => c().groupOwner}
              detail={() => c().groupOwnerHint}
            >
              <PlumeSelect
                key={`bots-gcfg-owner-${props.groupId()}`}
                label={() => c().groupOwner}
                value={() => group()?.owner || ""}
                placeholder={() => c().groupOwnerPickFirst}
                options={() => ownerOptionsJson()}
                width={220}
                disabled={() => memberIds().length === 0 || busy()}
                onChange={(nextOwner: string) => {
                  const g = group()
                  if (!g || !nextOwner || nextOwner === g.owner) return
                  runPatch({ id: g.id, owner: nextOwner })
                }}
              />
            </PlumeSettingRow>
          </PlumeSectionBlock>

          <Column style={{ width: "100%", gap: 8 }}>
            <PlumeSectionBlock title={() => c().groupFieldMembers} hasAction={true}>
              <PlumeSectionSlot name="action">
                <PlumePopover
                  key={`bots-gcfg-add-pop-${props.groupId()}`}
                  open={() => addMemberOpen()}
                  label={() => c().groupAddMember}
                  placement="bottom"
                  align="end"
                  width={220}
                  maxHeight={320}
                  customBody={true}
                  onClose={() => setAddMemberOpen(false)}
                >
                  <PlumePopoverSlot name="trigger">
                    <PlumeButton
                      key={`bots-gcfg-add-btn-${props.groupId()}`}
                      text={() => c().groupAddMember}
                      icon="user-plus"
                      iconSize={12}
                      tone="outline"
                      size="sm"
                      disabled={() => busy()}
                      onClick={() => setAddMemberOpen(!addMemberOpen())}
                    />
                  </PlumePopoverSlot>
                  <PlumePopoverSlot name="body">
                    <Column style={{ padding: 6, gap: 2 }}>
                      <Show when={() => candidateBots().length === 0}>
                        <Box style={{ padding: 10 }}>
                          <Text style={() => ({ fontSize: 12.5, color: th().inkMuted })}>
                            {() => c().groupNoMoreBots}
                          </Text>
                        </Box>
                      </Show>
                      <For each={() => candidateBots()} keyFn={(id) => id}>
                        {(botId) => {
                          const b = () => props.store.botById(botId)
                          return (
                            <Row
                              onClick={() => addMember(botId)}
                              style={() => ({
                                width: "100%",
                                paddingTop: 7,
                                paddingBottom: 7,
                                paddingLeft: 10,
                                paddingRight: 10,
                                gap: 10,
                                borderRadius: th().rBtn,
                                alignItems: "center",
                                cursor: "pointer",
                                hover: { background: withAlpha(th().ink, th().dark ? 0.06 : 0.035) },
                              })}
                            >
                              <BotAvatar avatar={() => b()?.avatar || "fox"} size={22} />
                              <Text
                                style={() => ({
                                  flexGrow: 1,
                                  minWidth: 0,
                                  fontSize: 13,
                                  color: th().ink,
                                })}
                              >
                                {() => b()?.name || botId}
                              </Text>
                            </Row>
                          )
                        }}
                      </For>
                    </Column>
                  </PlumePopoverSlot>
                </PlumePopover>
              </PlumeSectionSlot>

              <PlumeSectionSlot name="body">
                <Column style={{ width: "100%" }}>
                  <For each={() => shownMembers()} keyFn={(botId) => botId}>
                    {(botId) => {
                      const b = () => props.store.botById(botId)
                      const isOwner = () => group()?.owner === botId
                      const confirmToken = "m:" + botId
                      const askText = () => {
                        const g = group()
                        if (!g) return ""
                        const nm = b()?.name || botId
                        const nextId = heir(g, botId)
                        if (nextId) {
                          return fmt(c().groupRemoveOwnerAsk, {
                            name: nm,
                            group: g.name,
                            next: props.store.botName(nextId),
                          })
                        }
                        return fmt(c().groupRemoveAsk, { name: nm, group: g.name })
                      }
                      const removeTooltip = () => {
                        const g = group()
                        const nm = b()?.name || botId
                        if (g) {
                          const nextId = heir(g, botId)
                          if (nextId) {
                            return fmt(c().groupRemoveOwner, {
                              name: nm,
                              next: props.store.botName(nextId),
                            })
                          }
                        }
                        return fmt(c().groupRemoveMember, { name: nm })
                      }
                      return (
                        <PlumeInlineConfirm
                          key={`bots-gcfg-rm-cfm-${botId}`}
                          open={() => confirmKey() === confirmToken}
                          question={askText}
                          confirmLabel={() => c().groupRemoveConfirm}
                          cancelLabel={() => c().commonCancel}
                          rowExit={true}
                          onCancel={() => setConfirmKey("")}
                          onConfirm={() => removeMember(botId)}
                        >
                          <Row
                            style={{
                              width: "fill",
                              padding: [12, 16],
                              gap: 12,
                              align: "center",
                            }}
                          >
                            <BotAvatar avatar={() => b()?.avatar || "fox"} size={28} />
                            <Column style={{ grow: 1, minWidth: 0, gap: 2 }}>
                              <Row style={{ gap: 6, align: "center" }}>
                                <Text
                                  style={() => ({
                                    fontSize: 13.5,
                                    fontWeight: 500,
                                    color: th().ink,
                                    singleLine: true,
                                  })}
                                >
                                  {() => b()?.name || c().formerMember}
                                </Text>
                                <Show when={isOwner}>
                                  <Text style={() => ({ fontSize: 12, color: th().inkMuted, singleLine: true })}>
                                    {() => c().groupOwner}
                                  </Text>
                                </Show>
                              </Row>
                              <Text style={() => ({ fontSize: 12, color: th().inkMuted, singleLine: true })}>
                                {() => {
                                  const eff = effectivePerm(b()?.permission || "", globalPerm())
                                  return fmt(c().memberPermission, { mode: permLabel(eff, c()) })
                                }}
                              </Text>
                            </Column>
                            {/* 只剩最少人数时移不掉，就不摆一个点不动的按钮。 */}
                            <Show when={canRemoveMember}>
                              <PlumeIconButton
                                key={`bots-gcfg-rm-${botId}`}
                                icon="x"
                                label={removeTooltip}
                                tooltip={removeTooltip}
                                tone="danger-hover"
                                size={26}
                                iconSize={13}
                                disabled={() => busy()}
                                onClick={() => setConfirmKey(confirmToken)}
                              />
                            </Show>
                          </Row>
                        </PlumeInlineConfirm>
                      )
                    }}
                  </For>
                </Column>
              </PlumeSectionSlot>
            </PlumeSectionBlock>
          </Column>

          <Column style={{ width: "100%", gap: 8 }}>
            <Show when={() => shownProjects().length === 0}>
              <PlumeSectionHeader title={() => c().groupProject}>
                <PlumePopover
                  key={`bots-gcfg-proj-empty-pop-${props.groupId()}`}
                  open={() => addProjOpen()}
                  label={() => c().groupProjectAdd}
                  placement="bottom"
                  align="end"
                  width={260}
                  maxHeight={340}
                  customBody={true}
                  onClose={() => setAddProjOpen(false)}
                >
                  <PlumePopoverSlot name="trigger">
                    <PlumeButton
                      key={`bots-gcfg-proj-add-empty-${props.groupId()}`}
                      text={() => c().groupProjectAdd}
                      icon="folder-plus"
                      iconSize={12}
                      tone="outline"
                      size="sm"
                      disabled={() => busy()}
                      onClick={() => setAddProjOpen(!addProjOpen())}
                    />
                  </PlumePopoverSlot>
                  <PlumePopoverSlot name="body">
                    <Column style={{ padding: 6, gap: 2 }}>
                      <For each={() => addableProjects()} keyFn={(pj) => pj.path}>
                        {(pj) => (
                          <Row
                            onClick={() => {
                              setAddProjOpen(false)
                              addProject({ dir: pj.path, id: pj.id, name: pj.name })
                            }}
                            style={() => ({
                              width: "100%",
                              paddingTop: 7,
                              paddingBottom: 7,
                              paddingLeft: 10,
                              paddingRight: 10,
                              gap: 8,
                              borderRadius: th().rBtn,
                              alignItems: "center",
                              cursor: "pointer",
                            })}
                          >
                            <PlumeIcon name="folder-closed" size={14} tone="muted" />
                            <Column style={{ flexGrow: 1, minWidth: 0, gap: 1 }}>
                              <Text style={() => ({ fontSize: 13, color: th().ink })}>
                                {pj.name}
                              </Text>
                              <Text style={() => ({ fontSize: 11.5, color: th().inkMuted })}>
                                {shortPath(pj.path, 42)}
                              </Text>
                            </Column>
                          </Row>
                        )}
                      </For>
                      <Row
                        onClick={pickFolder}
                        style={() => ({
                          width: "100%",
                          paddingTop: 7,
                          paddingBottom: 7,
                          paddingLeft: 10,
                          paddingRight: 10,
                          gap: 8,
                          borderRadius: th().rBtn,
                          alignItems: "center",
                          cursor: "pointer",
                        })}
                      >
                        <PlumeIcon name="folder-open" size={14} tone="muted" />
                        <Text style={() => ({ fontSize: 13, color: th().ink })}>
                          {() => c().groupProjectPick}
                        </Text>
                      </Row>
                    </Column>
                  </PlumePopoverSlot>
                </PlumePopover>
              </PlumeSectionHeader>
            </Show>

            <Show when={() => shownProjects().length > 0}>
              <PlumeSectionBlock title={() => c().groupProject} hasAction={true}>
                <PlumeSectionSlot name="action">
                  <PlumePopover
                    key={`bots-gcfg-proj-pop-${props.groupId()}`}
                    open={() => addProjOpen()}
                    label={() => c().groupProjectAdd}
                    placement="bottom"
                    align="end"
                    width={260}
                    maxHeight={340}
                    customBody={true}
                    onClose={() => setAddProjOpen(false)}
                  >
                    <PlumePopoverSlot name="trigger">
                      <PlumeButton
                        key={`bots-gcfg-proj-add-${props.groupId()}`}
                        text={() => c().groupProjectAdd}
                        icon="folder-plus"
                        iconSize={12}
                        tone="outline"
                        size="sm"
                        disabled={() => busy()}
                        onClick={() => setAddProjOpen(!addProjOpen())}
                      />
                    </PlumePopoverSlot>
                    <PlumePopoverSlot name="body">
                      <Column style={{ padding: 6, gap: 2 }}>
                        <For each={() => addableProjects()} keyFn={(pj) => pj.path}>
                          {(pj) => (
                            <Row
                              onClick={() => {
                                setAddProjOpen(false)
                                addProject({ dir: pj.path, id: pj.id, name: pj.name })
                              }}
                              style={() => ({
                                width: "100%",
                                paddingTop: 7,
                                paddingBottom: 7,
                                paddingLeft: 10,
                                paddingRight: 10,
                                gap: 8,
                                borderRadius: th().rBtn,
                                alignItems: "center",
                                cursor: "pointer",
                                hover: { background: withAlpha(th().ink, th().dark ? 0.06 : 0.035) },
                              })}
                            >
                              <PlumeIcon name="folder-closed" size={14} tone="muted" />
                              <Column style={{ flexGrow: 1, minWidth: 0, gap: 1 }}>
                                <Text style={() => ({ fontSize: 13, color: th().ink })}>
                                  {pj.name}
                                </Text>
                                <Text style={() => ({ fontSize: 11.5, color: th().inkMuted })}>
                                  {shortPath(pj.path, 42)}
                                </Text>
                              </Column>
                            </Row>
                          )}
                        </For>
                        <Row
                          onClick={pickFolder}
                          style={() => ({
                            width: "100%",
                            paddingTop: 7,
                            paddingBottom: 7,
                            paddingLeft: 10,
                            paddingRight: 10,
                            gap: 8,
                            borderRadius: th().rBtn,
                            alignItems: "center",
                            cursor: "pointer",
                          })}
                        >
                          <PlumeIcon name="folder-open" size={14} tone="muted" />
                          <Text style={() => ({ fontSize: 13, color: th().ink })}>
                            {() => c().groupProjectPick}
                          </Text>
                        </Row>
                      </Column>
                    </PlumePopoverSlot>
                  </PlumePopover>
                </PlumeSectionSlot>

                <PlumeSectionSlot name="body">
                  <Column style={{ width: "100%" }}>
                    <For each={() => shownProjects()} keyFn={(pj) => pj.dir}>
                      {(pj) => {
                        const title = () => projectTitle(pj, props.store.projects())
                        const confirmToken = "p:" + pj.dir
                        return (
                          <PlumeInlineConfirm
                            key={`bots-gcfg-pj-cfm-${pj.dir}`}
                            open={() => confirmKey() === confirmToken}
                            question={() =>
                              fmt(c().groupRemoveAsk, {
                                name: title(),
                                group: group()?.name || "",
                              })
                            }
                            confirmLabel={() => c().groupRemoveConfirm}
                            cancelLabel={() => c().commonCancel}
                            rowExit={true}
                            onCancel={() => setConfirmKey("")}
                            onConfirm={() => removeProject(pj.dir)}
                          >
                            <Row
                              style={{
                                width: "fill",
                                padding: [12, 16],
                                gap: 12,
                                align: "center",
                              }}
                            >
                              <PlumeIcon name="folder-closed" size={16} tone="muted" />
                              <Column style={{ grow: 1, minWidth: 0, gap: 2 }}>
                                <Text
                                  style={() => ({
                                    fontSize: 13.5,
                                    fontWeight: 500,
                                    color: th().ink,
                                    singleLine: true,
                                  })}
                                >
                                  {title}
                                </Text>
                                <Text
                                  tooltip={pj.dir}
                                  style={() => ({ fontSize: 12, color: th().inkMuted, singleLine: true })}
                                >
                                  {shortPath(pj.dir, 72)}
                                </Text>
                              </Column>
                              <PlumeIconButton
                                key={`bots-gcfg-pj-rm-${pj.dir}`}
                                icon="x"
                                label={() => fmt(c().groupProjectRemove, { name: title() })}
                                tooltip={() => fmt(c().groupProjectRemove, { name: title() })}
                                tone="danger-hover"
                                size={26}
                                iconSize={13}
                                disabled={() => busy()}
                                onClick={() => setConfirmKey(confirmToken)}
                              />
                            </Row>
                          </PlumeInlineConfirm>
                        )
                      }}
                    </For>
                  </Column>
                </PlumeSectionSlot>
              </PlumeSectionBlock>
            </Show>

            <Text
              style={() => ({
                fontSize: 12,
                color: withAlpha(th().inkMuted, 0.9),
                paddingLeft: 4,
                paddingRight: 4,
              })}
            >
              {() => c().groupProjectHint}
            </Text>
          </Column>

          <Show when={() => noticeText() !== ""}>
            <Text style={() => ({ fontSize: 12, color: th().inkMuted, paddingLeft: 4 })}>
              {() => noticeText()}
            </Text>
          </Show>

          <Show when={() => errText() !== ""}>
            <Text style={() => ({ fontSize: 12, color: th().danger, paddingLeft: 4 })}>
              {() => errText()}
            </Text>
          </Show>

          <PlumeSectionBlock>
            <PlumeSettingRow
              icon="trash-2"
              title={() => c().groupDelete}
              detail={() => c().groupDeleteHint}
            >
              <PlumeButton
                key={`bots-gcfg-del-${props.groupId()}`}
                text={() => c().commonDelete}
                tone="danger-outline"
                size="md"
                onClick={() => props.store.setDeleteGroupId(props.groupId())}
              />
            </PlumeSettingRow>
          </PlumeSectionBlock>
        </Column>
      </PlumeScrollView>
    </Column>
  )
}
