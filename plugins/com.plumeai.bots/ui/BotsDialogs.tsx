import { Box, Column, For, Row, Show, Text, createEffect, createMemo, createSignal } from "mygo/ui"
import {
  PlumeButton,
  PlumeConfirmDialog,
  PlumeDialog,
  PlumeHost,
  PlumeIcon,
  PlumeModelSelect,
  PlumeScrollView,
  PlumeTextField,
} from "mygo/go"
import { AvatarPickerButton, BotAvatar } from "./Avatars"
import { BotStarter, copyOf, fmt, startersOf } from "./i18n"
import { BotsStore } from "./store"
import {
  charCount,
  nextAvatar,
  sortedBotIDs,
  textModels,
  uniqueBotName,
  useLocale,
  useTheme,
  withAlpha,
} from "./theme"
import {
  BotRecord,
  MAX_INSTRUCTION_RUNES,
  MIN_GROUP_MEMBERS,
  RPC,
} from "./types"

function NewBotDialog(props: { store: BotsStore }) {
  const th = useTheme()
  const locale = useLocale()
  const c = () => copyOf(locale())

  const [name, setName] = createSignal("")
  const [avatar, setAvatar] = createSignal("fox")
  const [starter, setStarter] = createSignal("")
  const [model, setModel] = createSignal("")
  const [instr, setInstr] = createSignal("")
  const [creating, setCreating] = createSignal(false)
  const [errText, setErrText] = createSignal("")

  let wasOpen = false
  createEffect(() => {
    const isOpen = props.store.newBotOpen()
    if (isOpen && !wasOpen) {
      setName("")
      setAvatar(nextAvatar(props.store.bots()))
      setStarter("")
      setModel(props.store.defaultModel())
      setInstr("")
      setCreating(false)
      setErrText("")
    }
    wasOpen = isOpen
  })

  const close = () => {
    if (creating()) return
    props.store.closeNewBot()
    props.store.resumeGroupDraft("")
  }

  const availModels = () => textModels(props.store.models())
  const instrOver = () => charCount(instr()) > MAX_INSTRUCTION_RUNES

  // 选一个起点就填好名字和要做的事；自己写过的内容不覆盖，再点一次则取消。
  const applyStarter = (s: BotStarter) => {
    if (creating()) return
    const prev = startersOf(locale()).find((x) => x.id === starter())
    const ownName = name().trim() !== "" && name() !== prev?.name
    const ownText = instr().trim() !== "" && instr() !== prev?.instructions
    const off = prev?.id === s.id
    if (!ownName) setName(off ? "" : s.name)
    if (!ownText) setInstr(off ? "" : s.instructions)
    setStarter(off || ownText ? "" : s.id)
  }

  const canCreate = () =>
    !creating() && model().trim() !== "" && availModels().length > 0 && !instrOver()

  const create = () => {
    if (!canCreate()) return
    setCreating(true)
    setErrText("")
    const finalName = name().trim() || uniqueBotName(props.store.bots(), c().defaultName)
    void PlumeHost.rpc(RPC.create, {
      name: finalName,
      avatar: avatar(),
      description: startersOf(locale()).find((s) => s.id === starter())?.summary || "",
      instructions: instr().trim(),
      model: model(),
    })
      .then((res: any) => {
        const rec = res?.bot as BotRecord | undefined
        setCreating(false)
        props.store.closeNewBot()
        if (rec) {
          const hadDraft = Boolean(
            (PlumeHost as any).getLocalState?.("bots.groupDraft"),
          )
          props.store.completeCreateBot(rec, !hadDraft)
          if (hadDraft) {
            props.store.resumeGroupDraft(rec.id)
          }
        }
      })
      .catch((err: any) => {
        setCreating(false)
        setErrText(String(err?.message || err || c().createFailed))
      })
  }

  return (
    <PlumeDialog
      key="bots-newbot-dlg"
      open={() => props.store.newBotOpen()}
      title={() => c().newAgent}
      width={480}
      flush={true}
      cancelDisabled={() => creating()}
      onClose={close}
    >
      <Column style={{ width: "fill" }}>
        <Column style={{ width: "fill", padding: [20, 20, 0, 20], gap: 18 }}>
          <Text style={() => ({ fontSize: 15, fontWeight: 500, color: th().ink })}>
            {() => c().newAgent}
          </Text>

          <Row style={{ width: "fill", gap: 14, align: "center" }}>
            <AvatarPickerButton
              keyPrefix="bots-newbot-av"
              value={avatar}
              usedAvatars={() => props.store.bots().map((b) => b.avatar)}
              size={52}
              disabled={() => creating()}
              onSelect={setAvatar}
            />
            <Column style={{ grow: 1, minWidth: 0 }}>
              <PlumeTextField
                key="bots-newbot-name"
                value={() => name()}
                label={() => c().nameLabel}
                placeholder={() => uniqueBotName(props.store.bots(), c().defaultName)}
                height={36}
                autoFocus={true}
                onChange={(v: string) => setName(v)}
                onSubmit={create}
              />
            </Column>
          </Row>

          <Column style={{ width: "fill", gap: 8 }}>
            <Text style={() => ({ fontSize: 13.5, fontWeight: 500, color: th().ink })}>
              {() => c().purposeTitle}
            </Text>
            <PlumeTextField
              key="bots-newbot-instr"
              value={() => instr()}
              label={() => c().purposeTitle}
              placeholder={() => c().purposePlaceholder}
              multiline={true}
              minHeight={96}
              maxLines={8}
              maxLength={MAX_INSTRUCTION_RUNES}
              focusAccent={true}
              onChange={(v: string) => setInstr(v)}
            />
            <Row style={{ width: "fill", gap: 6, wrap: true }}>
              <For each={() => startersOf(locale())} keyFn={(s) => s.id}>
                {(s) => (
                  <Box
                    onClick={() => applyStarter(s)}
                    style={() => ({
                      height: 28,
                      padding: [0, 11],
                      radius: th().rBtn,
                      align: "center",
                      justify: "center",
                      cursor: "pointer",
                      borderWidth: 1,
                      borderColor: starter() === s.id ? th().accent : th().lineDialog,
                      background: starter() === s.id ? withAlpha(th().accent, 0.08) : "transparent",
                      hover: { background: withAlpha(th().ink, th().dark ? 0.07 : 0.04) },
                    })}
                  >
                    <Text
                      style={() => ({
                        fontSize: 12.5,
                        color: starter() === s.id ? th().ink : th().inkMuted,
                        singleLine: true,
                      })}
                    >
                      {s.name}
                    </Text>
                  </Box>
                )}
              </For>
            </Row>
          </Column>

          <Column style={{ width: "fill", gap: 6 }}>
            <Row style={{ width: "fill", gap: 12, align: "center", justify: "between" }}>
              <Text style={() => ({ fontSize: 13.5, fontWeight: 500, color: th().ink })}>
                {() => c().fieldModel}
              </Text>
              <PlumeModelSelect
                key="bots-newbot-model"
                value={() => model()}
                noEngines={true}
                width={240}
                placeholder={() => c().modelRequired}
                disabled={() => creating() || availModels().length === 0}
                onSelect={setModel}
              />
            </Row>
            <Show when={() => availModels().length === 0}>
              <Text style={() => ({ fontSize: 12, color: th().warning })}>
                {() => c().noTextModel}
              </Text>
            </Show>
          </Column>

          <Show when={() => errText() !== ""}>
            <Text style={() => ({ fontSize: 12, color: th().danger })}>{() => errText()}</Text>
          </Show>
        </Column>

        <Row style={{ width: "fill", justify: "end", padding: 20, gap: 8, align: "center" }}>
          <PlumeButton
            key="bots-newbot-cancel"
            text={() => c().commonCancel}
            tone="outline"
            size="xl"
            disabled={() => creating()}
            onClick={close}
          />
          <PlumeButton
            key="bots-newbot-ok"
            text={() => (creating() ? c().creating : c().commonCreate)}
            tone="primary"
            size="xl"
            disabled={() => !canCreate()}
            onClick={create}
          />
        </Row>
      </Column>
    </PlumeDialog>
  )
}

function NewGroupDialog(props: { store: BotsStore }) {
  const th = useTheme()
  const locale = useLocale()
  const c = () => copyOf(locale())

  const [name, setName] = createSignal("")
  const [picked, setPicked] = createSignal<string[]>([])
  const [creating, setCreating] = createSignal(false)
  const [errText, setErrText] = createSignal("")

  let wasOpen = false
  createEffect(() => {
    const isOpen = props.store.newGroupOpen()
    if (isOpen && !wasOpen) {
      const draft = props.store.takeGroupDraft()
      setName(draft?.name || "")
      setPicked(draft?.picked ? [...draft.picked] : [])
      setCreating(false)
      setErrText("")
    }
    wasOpen = isOpen
  })

  const botIds = createMemo(() =>
    sortedBotIDs(props.store.bots(), props.store.metaOf, ""),
  )

  // 不填名称时群名就是成员的名字，边选边在输入框里看到。
  const autoName = () => picked().map((id) => props.store.botName(id)).join(c().nameSeparator)

  const togglePick = (id: string) => {
    const cur = picked()
    if (cur.includes(id)) {
      setPicked(cur.filter((x) => x !== id))
    } else {
      setPicked([...cur, id])
    }
  }

  const startNewAgentFromGroup = () => {
    if (creating()) return
    props.store.saveGroupDraft({
      name: name(),
      picked: [...picked()],
      owner: "",
    })
    props.store.closeNewGroup()
    props.store.openNewBot()
  }

  const close = () => {
    if (!creating()) props.store.closeNewGroup()
  }

  const create = () => {
    if (creating() || picked().length < MIN_GROUP_MEMBERS) return
    setCreating(true)
    setErrText("")
    void props.store
      .createGroup(name().trim(), picked(), picked()[0])
      .then(() => {
        setCreating(false)
        props.store.closeNewGroup()
      })
      .catch((err: any) => {
        setCreating(false)
        setErrText(fmt(c().groupCreateFailed, { error: String(err?.message || err) }))
      })
  }

  return (
    <PlumeDialog
      key="bots-newgroup-dlg"
      open={() => props.store.newGroupOpen()}
      title={() => c().newGroup}
      width={480}
      flush={true}
      cancelDisabled={() => creating()}
      onClose={close}
    >
      <Column style={{ width: "fill" }}>
        <Column style={{ width: "fill", padding: [20, 20, 0, 20], gap: 18 }}>
          <Text style={() => ({ fontSize: 15, fontWeight: 500, color: th().ink })}>
            {() => c().newGroup}
          </Text>

          <PlumeTextField
            key="bots-newgroup-name"
            value={() => name()}
            label={() => c().groupNameLabel}
            placeholder={() => autoName() || c().groupNamePlaceholder}
            height={36}
            autoFocus={true}
            onChange={(v: string) => setName(v)}
            onSubmit={create}
          />

          <Column style={{ width: "fill", gap: 8 }}>
            <Text style={() => ({ fontSize: 13.5, fontWeight: 500, color: th().ink })}>
              {() => c().groupPickMembers}
            </Text>
            <Column
              style={() => ({
                width: "fill",
                padding: 4,
                gap: 2,
                radius: th().rCard,
                borderWidth: 1,
                borderColor: th().lineDialog,
              })}
            >
              <PlumeScrollView key="bots-newgroup-list" style={{ maxHeight: 240 }}>
                <Column style={{ width: "fill", gap: 2 }}>
                  <For each={() => botIds()} keyFn={(id) => id}>
                    {(id) => {
                      const b = () => props.store.botById(id)
                      const isPicked = () => picked().includes(id)
                      return (
                        <Row
                          onClick={() => togglePick(id)}
                          style={() => ({
                            width: "fill",
                            padding: [6, 10],
                            gap: 10,
                            radius: th().rBtn,
                            align: "center",
                            cursor: "pointer",
                            hover: { background: withAlpha(th().ink, th().dark ? 0.06 : 0.035) },
                          })}
                        >
                          <BotAvatar avatar={() => b()?.avatar || "fox"} size={24} />
                          <Row style={{ grow: 1, minWidth: 0, gap: 6, align: "center" }}>
                            <Text style={() => ({ fontSize: 13.5, color: th().ink })}>
                              {() => b()?.name || id}
                            </Text>
                          </Row>
                          <Box
                            style={() => ({
                              width: 18,
                              height: 18,
                              radius: 9,
                              borderWidth: 1.5,
                              borderColor: isPicked() ? th().accent : th().ringEmpty,
                              background: isPicked() ? th().accent : "transparent",
                              align: "center",
                              justify: "center",
                              noShrink: true,
                            })}
                          >
                            <Show when={isPicked}>
                              <PlumeIcon name="check" size={11} color="#ffffff" />
                            </Show>
                          </Box>
                        </Row>
                      )
                    }}
                  </For>
                </Column>
              </PlumeScrollView>

              <Row
                onClick={startNewAgentFromGroup}
                style={() => ({
                  width: "fill",
                  padding: [6, 10],
                  gap: 10,
                  radius: th().rBtn,
                  align: "center",
                  cursor: "pointer",
                  hover: { background: withAlpha(th().ink, th().dark ? 0.06 : 0.035) },
                })}
              >
                <Box
                  style={() => ({
                    width: 24,
                    height: 24,
                    radius: 12,
                    borderWidth: 1,
                    borderColor: th().lineDialog,
                    align: "center",
                    justify: "center",
                  })}
                >
                  <PlumeIcon name="plus" size={13} tone="muted" />
                </Box>
                <Text style={() => ({ fontSize: 13, color: th().inkMuted })}>
                  {() => c().newAgent}
                </Text>
              </Row>
            </Column>
          </Column>

          <Show when={() => errText() !== ""}>
            <Text style={() => ({ fontSize: 12, color: th().danger, padding: [0, 4] })}>
              {() => errText()}
            </Text>
          </Show>
        </Column>

        <Row style={{ width: "fill", justify: "end", padding: 20, gap: 8, align: "center" }}>
          <PlumeButton
            key="bots-newgroup-cancel"
            text={() => c().commonCancel}
            tone="outline"
            size="xl"
            disabled={() => creating()}
            onClick={close}
          />
          <PlumeButton
            key="bots-newgroup-ok"
            text={() => c().commonCreate}
            tone="primary"
            size="xl"
            disabled={() => creating() || picked().length < MIN_GROUP_MEMBERS}
            onClick={create}
          />
        </Row>
      </Column>
    </PlumeDialog>
  )
}

function DeleteBotDialog(props: { store: BotsStore }) {
  const locale = useLocale()
  const c = () => copyOf(locale())
  const [busy, setBusy] = createSignal(false)
  const [errText, setErrText] = createSignal("")

  const targetId = () => props.store.deleteBotId()
  const targetBot = () => props.store.botById(targetId())

  const detailText = () => {
    if (errText()) return errText()
    const base = c().deleteDetail
    const owned = props.store.ownedGroupNames(targetId(), c().nameSeparator)
    if (!owned) return base
    return `${base}\n${fmt(c().deleteOwnerNote, { groups: owned })}`
  }

  return (
    <PlumeConfirmDialog
      key="bots-del-bot-dlg"
      open={() => targetId() !== ""}
      icon="trash-2"
      title={() => fmt(c().deleteTitle, { name: targetBot()?.name || "" })}
      detail={detailText}
      cancelLabel={() => c().commonCancel}
      confirmLabel={() => c().commonDelete}
      confirmTone="danger"
      cancelDisabled={() => busy()}
      confirmDisabled={() => busy()}
      onCancel={() => {
        if (!busy()) {
          setErrText("")
          props.store.setDeleteBotId("")
        }
      }}
      onConfirm={() => {
        const id = targetId()
        if (!id || busy()) return
        setBusy(true)
        setErrText("")
        void props.store
          .deleteBot(id)
          .then(() => {
            setBusy(false)
            props.store.setDeleteBotId("")
          })
          .catch((err: any) => {
            setBusy(false)
            setErrText(fmt(c().deleteFailed, { error: String(err?.message || err) }))
          })
      }}
    />
  )
}

function DeleteGroupDialog(props: { store: BotsStore }) {
  const locale = useLocale()
  const c = () => copyOf(locale())
  const [busy, setBusy] = createSignal(false)
  const [errText, setErrText] = createSignal("")

  const targetId = () => props.store.deleteGroupId()
  const targetGroup = () => props.store.groupById(targetId())

  return (
    <PlumeConfirmDialog
      key="bots-del-grp-dlg"
      open={() => targetId() !== ""}
      icon="trash-2"
      title={() => fmt(c().groupDeleteTitle, { name: targetGroup()?.name || "" })}
      detail={() => (errText() ? errText() : c().groupDeleteDetail)}
      cancelLabel={() => c().commonCancel}
      confirmLabel={() => c().commonDelete}
      confirmTone="danger"
      cancelDisabled={() => busy()}
      confirmDisabled={() => busy()}
      onCancel={() => {
        if (!busy()) {
          setErrText("")
          props.store.setDeleteGroupId("")
        }
      }}
      onConfirm={() => {
        const id = targetId()
        if (!id || busy()) return
        setBusy(true)
        setErrText("")
        void props.store
          .deleteGroup(id)
          .then(() => {
            setBusy(false)
            props.store.setDeleteGroupId("")
          })
          .catch((err: any) => {
            setBusy(false)
            setErrText(fmt(c().deleteFailed, { error: String(err?.message || err) }))
          })
      }}
    />
  )
}

export function BotsDialogs(props: { store: BotsStore }) {
  return (
    <Box>
      <NewBotDialog store={props.store} />
      <NewGroupDialog store={props.store} />
      <DeleteBotDialog store={props.store} />
      <DeleteGroupDialog store={props.store} />
    </Box>
  )
}
