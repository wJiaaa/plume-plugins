import { Box, Column, For, Row, Show, Spacer, Text, createEffect, createMemo, createSignal } from "mygo/ui"
import {
  PlumeButton,
  PlumeCard,
  PlumeConfirmDialog,
  PlumeDialog,
  PlumeHost,
  PlumeIcon,
  PlumeIconButton,
  PlumeMarkdown,
  PlumeScrollView,
  PlumeSectionHeader,
  PlumeSwitch,
  PlumeTextField,
} from "mygo/go"
import { copyOf, fmt } from "./i18n"
import { BotsStore } from "./store"
import { charCount, useLocale, useTheme, withAlpha } from "./theme"
import {
  MAX_SKILL_CONTENT_BYTES,
  MAX_SKILL_DESC_RUNES,
  MAX_SKILL_NAME_LEN,
  RPC,
  SkillDraft,
  SkillItem,
  TAB_CONFIG,
} from "./types"

const SKILL_NAME_RE = /^[a-z0-9]+(?:-[a-z0-9]+)*$/
const SKILL_NEW_SENTINEL = "__new__"

function utf8ByteLength(str: string): number {
  let bytes = 0
  for (let i = 0; i < str.length; i++) {
    const code = str.charCodeAt(i)
    if (code < 0x80) bytes += 1
    else if (code < 0x800) bytes += 2
    else if (code >= 0xd800 && code <= 0xdbff) {
      bytes += 4
      i++
    } else bytes += 3
  }
  return bytes
}

function SkillContentPreview(props: { keyPrefix: string; content: string; maxHeight?: number }) {
  const th = useTheme()
  return (
    <Box
      style={() => ({
        width: "fill",
        maxHeight: props.maxHeight || 280,
        radius: th().rBtn,
        background: th().input,
        borderWidth: 1,
        borderColor: th().lineSoft,
        overflow: "clip",
      })}
    >
      <PlumeScrollView key={`${props.keyPrefix}-scroll`} style={{ maxHeight: props.maxHeight || 280 }}>
        <Box style={{ padding: [10, 12] }}>
          <PlumeMarkdown key={`${props.keyPrefix}-md`} source={props.content} />
        </Box>
      </PlumeScrollView>
    </Box>
  )
}

export function SkillsSection(props: { store: BotsStore; botId: () => string }) {
  const th = useTheme()
  const locale = useLocale()
  const c = () => copyOf(locale())

  const [skills, setSkills] = createSignal<SkillItem[]>([])
  const [drafts, setDrafts] = createSignal<SkillDraft[]>([])
  const [loaded, setLoaded] = createSignal(false)
  const [busy, setBusy] = createSignal(false)
  const [errText, setErrText] = createSignal("")
  const [expandedDraft, setExpandedDraft] = createSignal("")

  // Editor modal state
  const [editingTarget, setEditingTarget] = createSignal("")
  const [editOriginal, setEditOriginal] = createSignal("")
  const [editName, setEditName] = createSignal("")
  const [editDesc, setEditDesc] = createSignal("")
  const [editContent, setEditContent] = createSignal("")
  const [editSaving, setEditSaving] = createSignal(false)
  const [editErr, setEditErr] = createSignal("")

  // Delete confirm modal state
  const [removingName, setRemovingName] = createSignal("")
  const [deleteBusy, setDeleteBusy] = createSignal(false)
  const [deleteErr, setDeleteErr] = createSignal("")

  let loadedFor = ""

  const applyList = (id: string, res: any) => {
    const nextSkills = Array.isArray(res?.skills) ? (res.skills as SkillItem[]) : []
    const nextDrafts = Array.isArray(res?.drafts) ? (res.drafts as SkillDraft[]) : []
    setSkills(nextSkills)
    setDrafts(nextDrafts)
    setLoaded(true)
    props.store.setPendingSkills(id, nextDrafts.length)
  }

  const callSkillRPC = async (method: string, args: Record<string, any>): Promise<void> => {
    const id = props.botId()
    if (!id) return
    if (method !== RPC.skillsList) setBusy(true)
    setErrText("")
    try {
      const res = await PlumeHost.rpc(method, { id, ...args })
      if (props.botId() === id) applyList(id, res)
    } catch (err: any) {
      if (props.botId() === id) {
        setErrText(fmt(c().skillsFailed, { error: String(err?.message || err) }))
      }
      throw err
    } finally {
      if (props.botId() === id) setBusy(false)
    }
  }

  createEffect(() => {
    const id = props.botId()
    if (id && id !== loadedFor) {
      loadedFor = id
      setLoaded(false)
      setExpandedDraft("")
      setEditingTarget("")
      setRemovingName("")
      void callSkillRPC(RPC.skillsList, {}).catch(() => {})
    }
  })

  const openEditor = (targetName: string) => {
    const cur =
      targetName === SKILL_NEW_SENTINEL
        ? { name: "", description: "", content: "", enabled: true }
        : skills().find((s) => s.name === targetName) || {
            name: "",
            description: "",
            content: "",
            enabled: true,
          }
    setEditOriginal(targetName === SKILL_NEW_SENTINEL ? "" : cur.name)
    setEditName(cur.name)
    setEditDesc(cur.description)
    setEditContent(cur.content)
    setEditErr("")
    setEditSaving(false)
    setEditingTarget(targetName)
  }

  const nameTaken = () => {
    const n = editName().trim()
    return n !== "" && n !== editOriginal() && skills().some((s) => s.name === n)
  }

  const nameProblem = () => {
    const n = editName().trim()
    return n !== "" && (n.length > MAX_SKILL_NAME_LEN || !SKILL_NAME_RE.test(n) || nameTaken())
  }

  const editorValid = () => {
    const n = editName().trim()
    const d = editDesc().trim()
    const body = editContent().trim()
    return (
      n !== "" &&
      !nameProblem() &&
      d !== "" &&
      charCount(d) <= MAX_SKILL_DESC_RUNES &&
      body !== "" &&
      utf8ByteLength(editContent()) <= MAX_SKILL_CONTENT_BYTES
    )
  }

  const saveEditor = () => {
    if (editSaving() || !editorValid()) return
    setEditSaving(true)
    setEditErr("")
    void callSkillRPC(RPC.skillsSave, {
      name: editName().trim(),
      description: editDesc(),
      content: editContent(),
      original: editOriginal(),
    })
      .then(() => {
        setEditingTarget("")
      })
      .catch((err: any) => {
        setEditErr(fmt(c().saveFailedDetail, { error: String(err?.message || err) }))
      })
      .finally(() => {
        setEditSaving(false)
      })
  }

  const confirmDelete = () => {
    const target = removingName()
    if (!target || deleteBusy()) return
    setDeleteBusy(true)
    setDeleteErr("")
    void callSkillRPC(RPC.skillsDelete, { name: target })
      .then(() => {
        setRemovingName("")
      })
      .catch((err: any) => {
        setDeleteErr(fmt(c().deleteFailed, { error: String(err?.message || err) }))
      })
      .finally(() => {
        setDeleteBusy(false)
      })
  }

  // Pair skills into 2-column rows matching native RepeatAutoFill(Fr(1).Min(240)).
  const skillRows = createMemo(() => {
    const list = skills()
    const pairs: Array<{ key: string; left: SkillItem; right?: SkillItem }> = []
    for (let i = 0; i < list.length; i += 2) {
      pairs.push({
        key: list[i].name + "|" + (list[i + 1]?.name || ""),
        left: list[i],
        right: list[i + 1],
      })
    }
    return pairs
  })

  const renderSkillCard = (sk: SkillItem) => {
    const [cardHover, setCardHover] = createSignal(false)
    return (
      <Box
        onHover={(h: boolean) => setCardHover(h)}
        style={{ grow: 1, minWidth: 0 }}
      >
        <PlumeCard
          key={`bots-sk-card-${sk.name}`}
          variant="settings"
          padX={12}
          padY={10}
          style={{ width: "fill", height: "fill" }}
        >
          <Row style={{ width: "fill", gap: 10, align: "start" }}>
            <Column style={{ grow: 1, minWidth: 0, gap: 2 }}>
              <Text
                style={() => ({
                  fontSize: 13.5,
                  fontWeight: 500,
                  singleLine: true,
                  color: th().ink,
                })}
              >
                {sk.name}
              </Text>
              <Text
                style={() => ({
                  fontSize: 12,
                  lineHeight: 1.45,
                  maxLines: 2,
                  color: th().inkFaint,
                })}
              >
                {sk.description}
              </Text>
            </Column>
            <Row style={{ gap: 2, noShrink: true, align: "center" }}>
              <Row style={() => ({ gap: 2, align: "center", opacity: cardHover() ? 1 : 0 })}>
                <PlumeIconButton
                  key={`bots-sk-edit-${sk.name}`}
                  icon="pencil"
                  label={() => c().skillEdit}
                  tooltip={() => c().skillEdit}
                  tone="ghost"
                  size={24}
                  iconSize={13}
                  disabled={() => busy()}
                  onClick={() => openEditor(sk.name)}
                />
                <PlumeIconButton
                  key={`bots-sk-del-${sk.name}`}
                  icon="trash-2"
                  label={() => c().commonDelete}
                  tooltip={() => c().commonDelete}
                  tone="danger-hover"
                  size={24}
                  iconSize={13}
                  disabled={() => busy()}
                  onClick={() => {
                    setDeleteErr("")
                    setRemovingName(sk.name)
                  }}
                />
              </Row>
              <PlumeSwitch
                key={`bots-sk-sw-${sk.name}`}
                label={() => fmt(c().skillToggle, { name: sk.name })}
                checked={() => sk.enabled}
                disabled={() => busy()}
                onChange={(on: boolean) => {
                  void callSkillRPC(RPC.skillsSet, { name: sk.name, enabled: on }).catch(
                    () => {},
                  )
                }}
              />
            </Row>
          </Row>
        </PlumeCard>
      </Box>
    )
  }

  return (
    <Column style={{ width: "fill", gap: 8 }}>
      <PlumeSectionHeader title={() => c().skillsTitle} />

      <Text style={() => ({ fontSize: 12, lineHeight: 1.5, color: th().inkFaint, padding: [0, 4] })}>
        {() => c().skillsHint}
      </Text>

      <Show when={() => drafts().length > 0}>
        <Column style={{ width: "fill", gap: 8 }}>
          <Text
            style={() => ({
              fontSize: 12.5,
              fontWeight: 500,
              padding: [4, 0, 0, 0],
              color: th().accent,
            })}
          >
            {() => fmt(c().skillsPending, { count: drafts().length })}
          </Text>

          <For each={() => drafts()} keyFn={(d) => d.name}>
            {(d) => {
              const isOpen = () => expandedDraft() === d.name
              return (
                <Column
                  style={() => ({
                    width: "fill",
                    padding: [10, 12],
                    gap: 6,
                    radius: th().rCard,
                    background: th().settingsCard,
                    borderWidth: 1,
                    borderColor: withAlpha(th().accent, 0.45),
                  })}
                >
                  <Row style={{ width: "fill", gap: 8, align: "center" }}>
                    <Text
                      style={() => ({
                        grow: 1,
                        minWidth: 0,
                        fontSize: 13.5,
                        fontWeight: 500,
                        singleLine: true,
                        color: th().ink,
                      })}
                    >
                      {d.name}
                    </Text>
                    <PlumeButton
                      key={`bots-draft-rej-${d.name}`}
                      text={() => c().skillReject}
                      tone="ghost"
                      size="sm"
                      disabled={() => busy()}
                      onClick={() => {
                        void callSkillRPC(RPC.skillsDraft, {
                          name: d.name,
                          accept: false,
                        }).catch(() => {})
                      }}
                    />
                    <PlumeButton
                      key={`bots-draft-acc-${d.name}`}
                      text={() => c().skillAccept}
                      tone="primary"
                      size="sm"
                      disabled={() => busy()}
                      onClick={() => {
                        void callSkillRPC(RPC.skillsDraft, {
                          name: d.name,
                          accept: true,
                        }).catch(() => {})
                      }}
                    />
                  </Row>

                  <Text style={() => ({ fontSize: 12, lineHeight: 1.5, color: th().inkMuted })}>
                    {d.description}
                  </Text>

                  <Show when={() => Boolean(d.replaces)}>
                    <Text style={() => ({ fontSize: 12, color: th().warning, padding: [0, 4] })}>
                      {() => c().skillReplaces}
                    </Text>
                  </Show>

                  <Row style={{ width: "fill" }}>
                    <PlumeButton
                      key={`bots-draft-tog-${d.name}`}
                      text={() => (isOpen() ? c().skillHideContent : c().skillShowContent)}
                      tone="ghost"
                      size="xs"
                      onClick={() =>
                        setExpandedDraft(expandedDraft() === d.name ? "" : d.name)
                      }
                    />
                    <Spacer />
                  </Row>

                  <Show when={isOpen}>
                    <SkillContentPreview
                      keyPrefix={`bots-draft-prev-${d.name}`}
                      content={d.content}
                    />
                  </Show>
                </Column>
              )
            }}
          </For>
        </Column>
      </Show>

      <Show when={() => loaded() && skills().length === 0}>
        <Text style={() => ({ fontSize: 13.5, lineHeight: 1.5, color: th().inkFaint, padding: [0, 4] })}>
          {() => c().skillsEmpty}
        </Text>
      </Show>

      <Show when={() => skills().length > 0}>
        <Column style={{ width: "fill", gap: 8 }}>
          <For each={() => skillRows()} keyFn={(pair) => pair.key}>
            {(pair) => (
              <Row style={{ width: "fill", gap: 8, align: "stretch" }}>
                {renderSkillCard(pair.left)}
                <Show when={() => Boolean(pair.right)}>
                  {pair.right ? renderSkillCard(pair.right) : <Box style={{ grow: 1, minWidth: 0 }} />}
                </Show>
                <Show when={() => !pair.right}>
                  <Box style={{ grow: 1, minWidth: 0 }} />
                </Show>
              </Row>
            )}
          </For>
        </Column>
      </Show>

      <Row style={{ width: "fill" }}>
        <PlumeButton
          key={`bots-skill-add-${props.botId()}`}
          text={() => c().skillAdd}
          icon="plus"
          iconSize={12}
          tone="outline"
          size="sm"
          disabled={() => !loaded() || busy()}
          onClick={() => openEditor(SKILL_NEW_SENTINEL)}
        />
        <Spacer />
      </Row>

      <Show when={() => errText() !== ""}>
        <Text style={() => ({ fontSize: 12, color: th().danger, padding: [0, 4] })}>
          {() => errText()}
        </Text>
      </Show>

      <PlumeDialog
        key={`bots-skill-editor-${props.botId()}`}
        open={() => editingTarget() !== ""}
        title={() => (editOriginal() ? c().skillEdit : c().skillAdd)}
        width={520}
        flush={true}
        cancelDisabled={() => editSaving()}
        onClose={() => {
          if (!editSaving()) setEditingTarget("")
        }}
      >
        <Column style={{ width: "fill" }}>
          <Column style={{ width: "fill", padding: [20, 20, 0, 20], gap: 16 }}>
            <Text style={() => ({ fontSize: 15, fontWeight: 500, color: th().ink })}>
              {() => (editOriginal() ? c().skillEdit : c().skillAdd)}
            </Text>

            <Column style={{ width: "fill", gap: 6 }}>
              <PlumeTextField
                key="bots-skill-name"
                value={() => editName()}
                label={() => c().skillNameLabel}
                placeholder="weekly-report"
                height={34}
                autoFocus={true}
                invalid={() => nameProblem()}
                onChange={(v: string) => setEditName(v)}
                onSubmit={saveEditor}
              />
              <Text
                style={() => ({
                  fontSize: 12,
                  color: nameProblem() ? th().danger : th().inkFaint,
                })}
              >
                {() =>
                  nameTaken()
                    ? fmt(c().skillNameTaken, { name: editName().trim() })
                    : c().skillNameHint
                }
              </Text>
            </Column>

            <PlumeTextField
              key="bots-skill-desc"
              value={() => editDesc()}
              label={() => c().skillDescLabel}
              placeholder={() => c().skillDescPlaceholder}
              onChange={(v: string) => setEditDesc(v)}
              onSubmit={saveEditor}
            />

            <Column style={{ width: "fill", gap: 8 }}>
              <Text style={() => ({ fontSize: 13.5, fontWeight: 500, color: th().ink })}>
                {() => c().skillContentLabel}
              </Text>
              <PlumeTextField
                key="bots-skill-content"
                value={() => editContent()}
                label={() => c().skillContentLabel}
                placeholder={() => c().skillContentPlaceholder}
                multiline={true}
                minHeight={160}
                maxLines={14}
                focusAccent={true}
                onChange={(v: string) => setEditContent(v)}
              />
            </Column>

            <Show when={() => editErr() !== ""}>
              <Text style={() => ({ fontSize: 12, color: th().danger })}>{() => editErr()}</Text>
            </Show>
          </Column>

          <Row style={{ width: "fill", justify: "end", padding: 20, gap: 8, align: "center" }}>
            <PlumeButton
              key="bots-skill-cancel"
              text={() => c().commonCancel}
              tone="outline"
              size="xl"
              disabled={() => editSaving()}
              onClick={() => {
                if (!editSaving()) setEditingTarget("")
              }}
            />
            <PlumeButton
              key="bots-skill-ok"
              text={() => c().commonSave}
              tone="primary"
              size="xl"
              disabled={() => editSaving() || !editorValid()}
              onClick={saveEditor}
            />
          </Row>
        </Column>
      </PlumeDialog>

      <PlumeConfirmDialog
        key={`bots-skill-del-${props.botId()}`}
        open={() => removingName() !== ""}
        icon="trash-2"
        title={() => fmt(c().skillDeleteTitle, { name: removingName() })}
        detail={() => (deleteErr() ? deleteErr() : c().skillDeleteDetail)}
        cancelLabel={() => c().commonCancel}
        confirmLabel={() => c().commonDelete}
        confirmTone="danger"
        cancelDisabled={() => deleteBusy()}
        confirmDisabled={() => deleteBusy()}
        onCancel={() => {
          if (!deleteBusy()) setRemovingName("")
        }}
        onConfirm={confirmDelete}
      />
    </Column>
  )
}

export function SkillDraftCard(props: { store: BotsStore; botId: () => string }) {
  const th = useTheme()
  const locale = useLocale()
  const c = () => copyOf(locale())

  const [drafts, setDrafts] = createSignal<SkillDraft[]>([])
  const [busy, setBusy] = createSignal(false)
  const [errText, setErrText] = createSignal("")
  const [expanded, setExpanded] = createSignal("")

  let lastKey = ""

  const reloadDrafts = (id: string) => {
    void PlumeHost.rpc(RPC.skillsList, { id })
      .then((res: any) => {
        if (props.botId() !== id) return
        const next = Array.isArray(res?.drafts) ? (res.drafts as SkillDraft[]) : []
        setDrafts(next)
        props.store.setPendingSkills(id, next.length)
      })
      .catch(() => {})
  }

  createEffect(() => {
    const id = props.botId()
    const b = props.store.botById(id)
    const pendingCount = b?.pendingSkills || 0
    if (!id || pendingCount === 0) {
      lastKey = ""
      setDrafts([])
      return
    }
    const sigKey = `${id}:${pendingCount}`
    if (sigKey !== lastKey) {
      lastKey = sigKey
      reloadDrafts(id)
    }
  })

  const actDraft = (name: string, accept: boolean) => {
    const id = props.botId()
    if (!id || busy()) return
    setBusy(true)
    setErrText("")
    void PlumeHost.rpc(RPC.skillsDraft, { id, name, accept })
      .then((res: any) => {
        if (props.botId() !== id) return
        const next = Array.isArray(res?.drafts) ? (res.drafts as SkillDraft[]) : []
        setDrafts(next)
        props.store.setPendingSkills(id, next.length)
      })
      .catch((err: any) => {
        if (props.botId() === id) {
          setErrText(fmt(c().skillsFailed, { error: String(err?.message || err) }))
        }
      })
      .finally(() => {
        if (props.botId() === id) setBusy(false)
      })
  }

  const first = () => drafts()[0]
  const isOpen = () => Boolean(first() && expanded() === first()!.name)

  return (
    <Show when={() => drafts().length > 0}>
      <Row style={{ width: "fill", justify: "center", padding: [0, 16, 8, 16] }}>
        <Column
          style={() => ({
            grow: 1,
            minWidth: 0,
            maxWidth: 760,
            padding: [10, 12],
            gap: 6,
            radius: th().rCard,
            background: th().card,
            borderWidth: 1,
            borderColor: withAlpha(th().accent, 0.45),
          })}
        >
          <Row style={{ width: "fill", gap: 8, align: "center" }}>
            <PlumeIcon name="sparkles" size={14} tone="accent" />
            <Text
              style={() => ({
                grow: 1,
                minWidth: 0,
                fontSize: 13.5,
                fontWeight: 500,
                singleLine: true,
                color: th().ink,
              })}
            >
              {() =>
                fmt(c().skillDraftCard, {
                  name: props.store.botName(props.botId()),
                  skill: first()?.name || "",
                })
              }
            </Text>
            <PlumeButton
              key={`bots-draftcard-rej-${props.botId()}`}
              text={() => c().skillReject}
              tone="ghost"
              size="sm"
              disabled={() => busy()}
              onClick={() => {
                const f = first()
                if (f) actDraft(f.name, false)
              }}
            />
            <PlumeButton
              key={`bots-draftcard-acc-${props.botId()}`}
              text={() => c().skillAccept}
              tone="primary"
              size="sm"
              disabled={() => busy()}
              onClick={() => {
                const f = first()
                if (f) actDraft(f.name, true)
              }}
            />
          </Row>

          <Text style={() => ({ fontSize: 12, lineHeight: 1.5, maxLines: 2, color: th().inkMuted })}>
            {() => first()?.description || ""}
          </Text>

          <Show when={() => Boolean(first()?.replaces)}>
            <Text style={() => ({ fontSize: 12, color: th().warning })}>
              {() => c().skillReplaces}
            </Text>
          </Show>

          <Row style={{ width: "fill", gap: 8, align: "center" }}>
            <PlumeButton
              key={`bots-draftcard-tog-${props.botId()}`}
              text={() => (isOpen() ? c().skillHideContent : c().skillShowContent)}
              tone="ghost"
              size="xs"
              onClick={() => {
                const f = first()
                if (!f) return
                setExpanded(isOpen() ? "" : f.name)
              }}
            />
            <Spacer />
            <Show when={() => drafts().length > 1}>
              <PlumeButton
                key={`bots-draftcard-more-${props.botId()}`}
                text={() => fmt(c().skillDraftMore, { count: drafts().length - 1 })}
                tone="ghost"
                size="xs"
                onClick={() => props.store.setTab(TAB_CONFIG)}
              />
            </Show>
          </Row>

          <Show when={isOpen}>
            <SkillContentPreview
              keyPrefix={`bots-draftcard-prev-${props.botId()}`}
              content={first()?.content || ""}
            />
          </Show>

          <Show when={() => errText() !== ""}>
            <Text style={() => ({ fontSize: 12, color: th().danger })}>{() => errText()}</Text>
          </Show>
        </Column>
      </Row>
    </Show>
  )
}
