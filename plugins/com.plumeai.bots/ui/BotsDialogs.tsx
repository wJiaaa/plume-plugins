import { Box, Column, For, Row, Show, Text, createEffect, createMemo, createSignal } from "mygo/ui"
import {
  PlumeButton,
  PlumeConfirmDialog,
  PlumeDialog,
  PlumeHost,
  PlumeIcon,
  PlumeModelSelect,
  PlumeScrollView,
  PlumeSectionBlock,
  PlumeSelect,
  PlumeSettingRow,
  PlumeTextField,
} from "mygo/go"
import { AvatarPickerButton, BotAvatar } from "./Avatars"
import { copyOf, fmt } from "./i18n"
import { BotsStore } from "./store"
import {
  charCount,
  nextAvatar,
  sortedBotIDs,
  textModels,
  uniqueBotName,
  useLocale,
  useTheme,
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
  const [desc, setDesc] = createSignal("")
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
      setDesc("")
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
  const instrCount = () => charCount(instr())
  const instrOver = () => instrCount() > MAX_INSTRUCTION_RUNES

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
      description: desc().trim(),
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
        <Column style={{ width: "fill", padding: [20, 20, 0, 20], gap: 16 }}>
          <Column style={{ width: "fill", gap: 4 }}>
            <Text style={() => ({ fontSize: 15, fontWeight: 500, color: th().ink })}>
              {() => c().newAgent}
            </Text>
            <Text style={() => ({ fontSize: 12.5, color: th().inkMuted })}>
              {() => c().draftHint}
            </Text>
          </Column>

          <Row style={{ width: "fill", gap: 14, align: "center" }}>
            <AvatarPickerButton
              keyPrefix="bots-newbot-av"
              value={avatar}
              usedAvatars={() => props.store.bots().map((b) => b.avatar)}
              size={56}
              disabled={() => creating()}
              onSelect={setAvatar}
            />
            <Column style={{ grow: 1, minWidth: 0, gap: 8 }}>
              <PlumeTextField
                key="bots-newbot-name"
                value={() => name()}
                label={() => c().nameLabel}
                placeholder={() => c().defaultName}
                height={34}
                autoFocus={true}
                onChange={(v: string) => setName(v)}
                onSubmit={create}
              />
              <PlumeTextField
                key="bots-newbot-desc"
                value={() => desc()}
                label={() => c().descriptionPlaceholder}
                placeholder={() => c().descriptionPlaceholder}
                onChange={(v: string) => setDesc(v)}
                onSubmit={create}
              />
            </Column>
          </Row>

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

          <Column style={{ width: "fill", gap: 8 }}>
            <Row style={{ width: "fill", justify: "between", align: "center" }}>
              <Text style={() => ({ fontSize: 13.5, fontWeight: 500, color: th().ink })}>
                {() => c().fieldInstructions}
              </Text>
              <Text
                style={() => ({
                  fontSize: 12,
                  color: instrOver() ? th().danger : th().inkFaint,
                })}
              >
                {() => fmt(c().charCount, { count: instrCount() })}
              </Text>
            </Row>
            <PlumeTextField
              key="bots-newbot-instr"
              value={() => instr()}
              label={() => c().fieldInstructions}
              placeholder={() => c().instructionsPlaceholder}
              multiline={true}
              minHeight={130}
              maxLines={10}
              maxLength={MAX_INSTRUCTION_RUNES}
              focusAccent={true}
              onChange={(v: string) => setInstr(v)}
            />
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
  const [owner, setOwner] = createSignal("")
  const [creating, setCreating] = createSignal(false)
  const [errText, setErrText] = createSignal("")

  let wasOpen = false
  createEffect(() => {
    const isOpen = props.store.newGroupOpen()
    if (isOpen && !wasOpen) {
      const draft = props.store.takeGroupDraft()
      setName(draft?.name || "")
      setPicked(draft?.picked ? [...draft.picked] : [])
      setOwner(draft?.owner || "")
      setCreating(false)
      setErrText("")
    }
    wasOpen = isOpen
  })

  const botIds = createMemo(() =>
    sortedBotIDs(props.store.bots(), props.store.metaOf, ""),
  )

  const effectiveOwner = () => {
    const list = picked()
    if (owner() && list.includes(owner())) return owner()
    return list.length > 0 ? list[0] : ""
  }

  const togglePick = (id: string) => {
    const cur = picked()
    if (cur.includes(id)) {
      const next = cur.filter((x) => x !== id)
      setPicked(next)
      if (owner() === id) setOwner("")
    } else {
      setPicked([...cur, id])
    }
  }

  const startNewAgentFromGroup = () => {
    if (creating()) return
    props.store.saveGroupDraft({
      name: name(),
      picked: [...picked()],
      owner: owner(),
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
      .createGroup(name().trim(), picked(), effectiveOwner())
      .then(() => {
        setCreating(false)
        props.store.closeNewGroup()
      })
      .catch((err: any) => {
        setCreating(false)
        setErrText(fmt(c().groupCreateFailed, { error: String(err?.message || err) }))
      })
  }

  const ownerOptionsJson = () =>
    JSON.stringify(
      picked().map((id) => ({
        id,
        label: props.store.botName(id) || id,
      })),
    )

  return (
    <PlumeDialog
      key="bots-newgroup-dlg"
      open={() => props.store.newGroupOpen()}
      title={() => c().newGroup}
      width={500}
      flush={true}
      cancelDisabled={() => creating()}
      onClose={close}
    >
      <Column style={() => ({ width: "fill", background: th().settingsBg })}>
        <Column style={{ width: "fill", padding: [20, 20, 0, 20], gap: 16 }}>
          <Text style={() => ({ fontSize: 15, fontWeight: 500, color: th().ink })}>
            {() => c().newGroup}
          </Text>

          <PlumeSectionBlock>
            <PlumeSettingRow icon="messages-square" title={() => c().groupNameLabel}>
              <Box style={{ width: 220 }}>
                <PlumeTextField
                  key="bots-newgroup-name"
                  value={() => name()}
                  label={() => c().groupNameLabel}
                  placeholder={() => c().groupNamePlaceholder}
                  autoFocus={true}
                  onChange={(v: string) => setName(v)}
                  onSubmit={create}
                />
              </Box>
            </PlumeSettingRow>
          </PlumeSectionBlock>

          <PlumeSectionBlock title={() => c().groupPickMembers}>
            <Column style={{ width: "fill", padding: [4, 4], gap: 2 }}>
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
                            padding: [6, 12],
                            gap: 10,
                            radius: th().rBtn,
                            align: "center",
                            cursor: "pointer",
                          })}
                        >
                          <BotAvatar avatar={() => b()?.avatar || "fox"} size={24} />
                          <Row style={{ grow: 1, minWidth: 0, gap: 6, align: "center" }}>
                            <Text style={() => ({ fontSize: 13.5, color: th().ink })}>
                              {() => b()?.name || id}
                            </Text>
                            <Show when={() => effectiveOwner() === id}>
                              <Text style={() => ({ fontSize: 12, color: th().inkMuted })}>
                                {() => c().groupOwner}
                              </Text>
                            </Show>
                          </Row>
                          <Box
                            style={() => ({
                              width: 18,
                              height: 18,
                              radius: 9,
                              borderWidth: 1.5,
                              borderColor: isPicked() ? th().accent : th().line,
                              background: isPicked() ? th().accent : "transparent",
                              align: "center",
                              justify: "center",
                              noShrink: true,
                            })}
                          >
                            <Show when={isPicked}>
                              <PlumeIcon name="check" size={11} color={() => th().accentText} />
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
                  padding: [6, 12],
                  gap: 10,
                  radius: th().rBtn,
                  align: "center",
                  cursor: "pointer",
                })}
              >
                <Box
                  style={() => ({
                    width: 24,
                    height: 24,
                    radius: 12,
                    borderWidth: 1,
                    borderColor: th().line,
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
          </PlumeSectionBlock>

          <PlumeSectionBlock>
            <PlumeSettingRow
              icon="user"
              title={() => c().groupOwner}
              detail={() => c().groupOwnerHint}
            >
              <PlumeSelect
                key="bots-newgroup-owner"
                label={() => c().groupOwner}
                value={effectiveOwner}
                placeholder={() => c().groupOwnerPickFirst}
                options={() => ownerOptionsJson()}
                width={160}
                disabled={() => picked().length === 0 || creating()}
                dimDisabled={false}
                onChange={(v: string) => setOwner(v)}
              />
            </PlumeSettingRow>
          </PlumeSectionBlock>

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
