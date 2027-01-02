import { Box, Column, Row, Show, Spacer, Text, createEffect, createSignal } from "mygo/ui"
import {
  PlumeButton,
  PlumeHost,
  PlumeModelSelect,
  PlumeScrollView,
  PlumeSectionBlock,
  PlumeSectionHeader,
  PlumeSectionSlot,
  PlumeSegmented,
  PlumeSettingRow,
  PlumeSwitch,
  PlumeTextField,
} from "mygo/go"
import { AvatarPickerButton } from "./Avatars"
import { copyOf, fmt, permLabel } from "./i18n"
import { MemorySection } from "./MemorySection"
import { SkillsSection } from "./SkillsSection"
import { BotsStore } from "./store"
import {
  charCount,
  effectivePerm,
  findTextModel,
  permAllowed,
  permIndex,
  permValue,
  textModels,
  useLocale,
  usePermissionMode,
  useTheme,
} from "./theme"
import {
  BotPatch,
  BotRecord,
  MAX_INSTRUCTION_RUNES,
  PERM_ASK,
  RPC,
} from "./types"

interface FormVals {
  name: string
  avatar: string
  description: string
  instructions: string
  permission: string
  allowPeerContact: boolean
}

function normVals(v: FormVals): FormVals {
  return {
    name: v.name.trim(),
    avatar: v.avatar,
    description: v.description.trim(),
    instructions: v.instructions.trim(),
    permission: v.permission,
    allowPeerContact: v.allowPeerContact,
  }
}

function valsEqual(a: FormVals, b: FormVals): boolean {
  return (
    a.name === b.name &&
    a.avatar === b.avatar &&
    a.description === b.description &&
    a.instructions === b.instructions &&
    a.permission === b.permission &&
    a.allowPeerContact === b.allowPeerContact
  )
}

export function BotConfigForm(props: { store: BotsStore; botId: () => string }) {
  const th = useTheme()
  const locale = useLocale()
  const globalPerm = usePermissionMode()
  const c = () => copyOf(locale())

  const [ready, setReady] = createSignal(false)
  const [busy, setBusy] = createSignal(false)
  const [saveErr, setSaveErr] = createSignal("")

  const [name, setName] = createSignal("")
  const [avatar, setAvatar] = createSignal("fox")
  const [desc, setDesc] = createSignal("")
  const [instr, setInstr] = createSignal("")
  const [model, setModel] = createSignal("")
  const [permIdx, setPermIdx] = createSignal(0)
  const [peerContact, setPeerContact] = createSignal(false)

  let lastPerm = 0
  let saved: FormVals = {
    name: "",
    avatar: "fox",
    description: "",
    instructions: "",
    permission: "",
    allowPeerContact: false,
  }
  let loadedFor = ""
  let timerId: any = null

  const peekVals = (): FormVals => ({
    name: name(),
    avatar: avatar(),
    description: desc(),
    instructions: instr(),
    permission: permValue(permIdx()),
    allowPeerContact: peerContact(),
  })

  const applyRecord = (b: BotRecord, forceInit = false) => {
    const next: FormVals = {
      name: b.name || "",
      avatar: b.avatar || "fox",
      description: b.description || "",
      instructions: b.instructions || "",
      permission: b.permission || "",
      allowPeerContact: Boolean(b.allowPeerContact),
    }
    if (forceInit || name() === saved.name) setName(next.name)
    if (forceInit || avatar() === saved.avatar) setAvatar(next.avatar)
    if (forceInit || desc() === saved.description) setDesc(next.description)
    if (forceInit || instr() === saved.instructions) setInstr(next.instructions)
    if (forceInit || permValue(permIdx()) === saved.permission) {
      const pi = permIndex(next.permission)
      setPermIdx(pi)
      lastPerm = pi
    }
    if (forceInit || peerContact() === saved.allowPeerContact) {
      setPeerContact(next.allowPeerContact)
    }
    setModel(b.model || "")
    saved = normVals(next)
    setReady(true)
  }

  const doSave = () => {
    if (timerId !== null && typeof clearTimeout === "function") {
      clearTimeout(timerId)
      timerId = null
    }
    const id = props.botId()
    if (!id || !ready() || busy()) return
    const cur = normVals(peekVals())
    if (valsEqual(cur, saved) || !cur.name) {
      setSaveErr("")
      return
    }
    const patch: BotPatch = { id }
    if (cur.name !== saved.name) patch.name = cur.name
    if (cur.avatar !== saved.avatar) patch.avatar = cur.avatar
    if (cur.description !== saved.description) patch.description = cur.description
    if (cur.instructions !== saved.instructions) patch.instructions = cur.instructions
    if (cur.permission !== saved.permission) patch.permission = cur.permission
    if (cur.allowPeerContact !== saved.allowPeerContact) {
      patch.allowPeerContact = cur.allowPeerContact
    }
    setBusy(true)
    void props.store
      .patchBot(patch)
      .then((updated) => {
        setBusy(false)
        setSaveErr("")
        if (updated && props.botId() === id) {
          saved = { ...saved, ...cur }
        }
      })
      .catch((err: any) => {
        setBusy(false)
        setSaveErr(String(err?.message || err))
      })
  }

  const scheduleSave = () => {
    if (!ready()) return
    if (timerId !== null && typeof clearTimeout === "function") {
      clearTimeout(timerId)
      timerId = null
    }
    if (typeof setTimeout === "function") {
      timerId = setTimeout(() => {
        timerId = null
        doSave()
      }, 600)
    } else {
      doSave()
    }
  }

  createEffect(() => {
    const id = props.botId()
    if (!id || id === loadedFor) return
    loadedFor = id
    setReady(false)
    setSaveErr("")
    const cached = props.store.botById(id)
    if (cached) applyRecord(cached, true)
    void PlumeHost.rpc(RPC.get, { id })
      .then((res: any) => {
        if (props.botId() !== id) return
        if (res?.bot) applyRecord(res.bot as BotRecord, true)
      })
      .catch(() => {})
  })

  const usedAvatars = () =>
    props.store
      .bots()
      .filter((b) => b.id !== props.botId())
      .map((b) => b.avatar)

  const availModels = () => textModels(props.store.models())
  const modelGone = () => {
    const m = model()
    return m !== "" && availModels().length > 0 && findTextModel(availModels(), m) === ""
  }

  const instrCount = () => charCount(instr())
  const instrOver = () => instrCount() > MAX_INSTRUCTION_RUNES
  // 字数平时用不上，快到上限才显示。
  const instrNearLimit = () => instrCount() > MAX_INSTRUCTION_RUNES * 0.9

  return (
    <Column
      style={() => ({
        width: "fill",
        height: "fill",
        backgroundColor: th().settingsBg,
      })}
    >
      <PlumeScrollView key={`bots-cfg-scroll-${props.botId()}`} style={{ flexGrow: 1, minHeight: 0 }}>
        <Column
          style={{
            width: "fill",
            padding: [16, 24, 32, 24],
            gap: 24,
          }}
        >
          <Row style={{ width: "fill", gap: 16, align: "center" }}>
            <AvatarPickerButton
              keyPrefix={`bots-cfg-av-${props.botId()}`}
              value={avatar}
              usedAvatars={usedAvatars}
              size={64}
              disabled={() => busy()}
              onSelect={(k) => {
                setAvatar(k)
                doSave()
              }}
            />
            <Column style={{ grow: 1, minWidth: 0, gap: 2 }}>
              <Row style={{ width: "fill", height: 36, padding: [0, 8], align: "center" }}>
                <PlumeTextField
                  key={`bots-cfg-name-${props.botId()}`}
                  value={() => name()}
                  label={() => c().nameLabel}
                  placeholder={() => c().defaultName}
                  inline={true}
                  fontSize={18}
                  fontWeight="semibold"
                  onChange={(v: string) => {
                    setName(v)
                    scheduleSave()
                  }}
                  onSubmit={doSave}
                  onBlur={doSave}
                />
              </Row>
              <Row style={{ width: "fill", height: 30, padding: [0, 8], align: "center" }}>
                <PlumeTextField
                  key={`bots-cfg-desc-${props.botId()}`}
                  value={() => desc()}
                  label={() => c().descriptionPlaceholder}
                  placeholder={() => c().descriptionPlaceholder}
                  inline={true}
                  fontSize={13}
                  muted={true}
                  onChange={(v: string) => {
                    setDesc(v)
                    scheduleSave()
                  }}
                  onSubmit={doSave}
                  onBlur={doSave}
                />
              </Row>
            </Column>
          </Row>

          <PlumeSectionBlock>
            <PlumeSettingRow
              icon="brain"
              title={() => c().fieldModel}
              detail={() => {
                if (availModels().length === 0) return c().noTextModel
                if (modelGone()) return c().modelGone
                return ""
              }}
            >
              <PlumeModelSelect
                key={`bots-cfg-model-${props.botId()}`}
                value={() => model()}
                noEngines={true}
                width={240}
                placeholder={() => c().modelRequired}
                disabled={() => busy() || availModels().length === 0}
                onSelect={(nextModel: string) => {
                  if (!nextModel || nextModel === model()) return
                  setModel(nextModel)
                  void props.store
                    .patchBot({ id: props.botId(), model: nextModel })
                    .catch((err: any) => setSaveErr(String(err?.message || err)))
                }}
              />
            </PlumeSettingRow>

            <PlumeSettingRow
              icon="shield-check"
              title={() => c().fieldPermission}
              detail={() => {
                const gp = globalPerm()
                if (gp === PERM_ASK) return c().permissionNoLooser
                const eff = effectivePerm(permValue(permIdx()), gp)
                return fmt(c().permissionEffective, { mode: permLabel(eff, c()) })
              }}
            >
              <PlumeSegmented
                key={`bots-cfg-perm-${props.botId()}`}
                labels={() =>
                  JSON.stringify([
                    c().permissionFollow,
                    c().settingsPermissionAuto,
                    c().settingsPermissionAsk,
                  ])
                }
                selected={() => permIdx()}
                compact={true}
                fillWidth={false}
                onChange={(idx: number) => {
                  if (!permAllowed(permValue(idx), globalPerm())) {
                    setPermIdx(lastPerm)
                    return
                  }
                  lastPerm = idx
                  setPermIdx(idx)
                  doSave()
                }}
              />
            </PlumeSettingRow>

            <PlumeSettingRow
              icon="mail"
              title={() => c().fieldPeerContact}
              detail={() => c().peerContactDetail}
            >
              <PlumeSwitch
                key={`bots-cfg-peer-${props.botId()}`}
                label={() => c().fieldPeerContact}
                checked={() => peerContact()}
                disabled={() => busy() || !ready()}
                onChange={(on: boolean) => {
                  setPeerContact(on)
                  doSave()
                }}
              />
            </PlumeSettingRow>
          </PlumeSectionBlock>

          <Column style={{ width: "100%", gap: 8 }}>
            <PlumeSectionHeader title={() => c().purposeTitle}>
              <Text
                style={() => ({
                  fontSize: 12,
                  color: instrOver() ? th().danger : th().inkFaint,
                })}
              >
                {() => (instrNearLimit() ? `${instrCount()} / ${MAX_INSTRUCTION_RUNES}` : "")}
              </Text>
            </PlumeSectionHeader>
            <PlumeTextField
              key={`bots-cfg-instr-${props.botId()}`}
              value={() => instr()}
              label={() => c().purposeTitle}
              placeholder={() => c().instructionsPlaceholder}
              multiline={true}
              minHeight={104}
              maxLines={18}
              maxLength={MAX_INSTRUCTION_RUNES}
              cardBg={true}
              focusAccent={true}
              onChange={(v: string) => {
                setInstr(v)
                scheduleSave()
              }}
              onBlur={doSave}
            />
          </Column>

          <MemorySection store={props.store} botId={props.botId} />

          <SkillsSection store={props.store} botId={props.botId} />

          <PlumeSectionBlock>
            <PlumeSettingRow
              icon="trash-2"
              title={() => c().deleteAgent}
              detail={() => c().deleteAgentHint}
            >
              <PlumeButton
                key={`bots-cfg-del-${props.botId()}`}
                text={() => c().commonDelete}
                tone="danger-outline"
                size="md"
                onClick={() => props.store.setDeleteBotId(props.botId())}
              />
            </PlumeSettingRow>
          </PlumeSectionBlock>
        </Column>
      </PlumeScrollView>

      <Show when={() => saveErr() !== ""}>
        <Row
          style={() => ({
            width: "100%",
            height: 48,
            paddingLeft: 20,
            paddingRight: 20,
            gap: 12,
            alignItems: "center",
            borderWidth: [1, 0, 0, 0],
            borderColor: th().lineSoft,
            backgroundColor: th().card,
          })}
        >
          <Text style={() => ({ flexGrow: 1, minWidth: 0, fontSize: 12.5, color: th().danger })}>
            {() => fmt(c().saveFailedDetail, { error: saveErr() })}
          </Text>
          <PlumeButton
            key={`bots-cfg-retry-${props.botId()}`}
            text={() => c().commonRetry}
            tone="outline"
            size="sm"
            disabled={() => busy()}
            onClick={doSave}
          />
        </Row>
      </Show>
    </Column>
  )
}
