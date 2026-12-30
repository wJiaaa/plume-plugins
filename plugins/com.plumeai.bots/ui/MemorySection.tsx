import { Box, Column, For, Row, Show, Spacer, Text, createEffect, createSignal } from "mygo/ui"
import {
  PlumeButton,
  PlumeCard,
  PlumeHost,
  PlumeIconButton,
  PlumeInlineConfirm,
  PlumeSectionHeader,
  PlumeSwitch,
  PlumeTextField,
} from "mygo/go"
import { copyOf, fmt } from "./i18n"
import { BotsStore } from "./store"
import { useLocale, useTheme } from "./theme"
import { MAX_MEMORY_RUNES, MemoryState, RPC } from "./types"

const NO_EDIT = -1

export function MemorySection(props: { store: BotsStore; botId: () => string }) {
  const th = useTheme()
  const locale = useLocale()
  const c = () => copyOf(locale())

  const [ready, setReady] = createSignal(false)
  const [enabled, setEnabled] = createSignal(true)
  const [entries, setEntries] = createSignal<string[]>([])
  const [busy, setBusy] = createSignal(false)
  const [errText, setErrText] = createSignal("")
  const [editing, setEditing] = createSignal<number>(NO_EDIT)
  const [adding, setAdding] = createSignal(false)
  const [draft, setDraft] = createSignal("")
  const [forgetting, setForgetting] = createSignal("")

  let loadedFor = ""

  const applyMemory = (res: any) => {
    const m = (res?.memory || res || {}) as Partial<MemoryState>
    setEnabled(m.enabled !== undefined ? Boolean(m.enabled) : true)
    setEntries(Array.isArray(m.entries) ? m.entries.map(String) : [])
    setForgetting("")
    setReady(true)
  }

  const load = (id: string) => {
    if (!id) return
    setReady(false)
    setErrText("")
    setEditing(NO_EDIT)
    setAdding(false)
    setDraft("")
    void PlumeHost.rpc(RPC.memoryGet, { id })
      .then((res: any) => {
        if (props.botId() !== id) return
        applyMemory(res)
      })
      .catch((err: any) => {
        if (props.botId() !== id) return
        setErrText(fmt(c().memoryFailed, { error: String(err?.message || err) }))
      })
  }

  createEffect(() => {
    const id = props.botId()
    if (id && id !== loadedFor) {
      loadedFor = id
      load(id)
    }
  })

  const runOp = (op: string, extra: Record<string, any>) => {
    const id = props.botId()
    if (!id || busy()) return
    setBusy(true)
    setErrText("")
    void PlumeHost.rpc(RPC.memorySet, { id, op, ...extra })
      .then((res: any) => {
        if (props.botId() !== id) return
        applyMemory(res)
      })
      .catch((err: any) => {
        if (props.botId() !== id) return
        setErrText(fmt(c().memoryFailed, { error: String(err?.message || err) }))
      })
      .finally(() => {
        if (props.botId() === id) setBusy(false)
      })
  }

  const toggleEnabled = (on: boolean) => {
    const id = props.botId()
    if (!id || busy()) return
    setEnabled(on)
    setBusy(true)
    setErrText("")
    void props.store
      .patchBot({ id, memoryOff: !on })
      .then(() => {
        cancelEdit()
        return PlumeHost.rpc(RPC.memoryGet, { id })
      })
      .then((res: any) => {
        if (props.botId() === id && res) applyMemory(res)
      })
      .catch((err: any) => {
        if (props.botId() !== id) return
        setEnabled(!on)
        setErrText(fmt(c().memoryFailed, { error: String(err?.message || err) }))
      })
      .finally(() => {
        if (props.botId() === id) setBusy(false)
      })
  }

  const cancelEdit = () => {
    setAdding(false)
    setEditing(NO_EDIT)
    setDraft("")
  }

  const commitEdit = () => {
    if (busy()) return
    const text = draft().replace(/\s+/g, " ").trim()
    const isAdd = adding()
    const idx = editing()
    if (!isAdd && idx === NO_EDIT) return
    cancelEdit()
    if (isAdd) {
      if (text) runOp("add", { text })
      return
    }
    const old = entries()[idx] || ""
    if (!text) {
      runOp("delete", { index: idx, old })
    } else if (text !== old) {
      runOp("edit", { index: idx, old, text })
    }
  }

  const editable = () => ready() && enabled() && !busy()

  const renderInlineEditor = (editorKey: string) => (
    <Box style={{ width: "fill", padding: [4, 8] }}>
      <PlumeTextField
        key={editorKey}
        value={() => draft()}
        label={() => c().memoryTitle}
        placeholder={() => c().memoryPlaceholder}
        maxLength={MAX_MEMORY_RUNES}
        autoFocus={true}
        focusAccent={true}
        onChange={(v: string) => setDraft(v)}
        onSubmit={commitEdit}
        onEscape={cancelEdit}
        onBlur={commitEdit}
      />
    </Box>
  )

  return (
    <Column style={{ width: "fill", gap: 8 }}>
      <PlumeSectionHeader title={() => c().memoryTitle}>
        <Row style={{ gap: 12, align: "center" }}>
          <Show when={() => enabled() && entries().length > 0}>
            <Text style={() => ({ fontSize: 12, color: th().inkFaint, noShrink: true })}>
              {() => fmt(c().memoryCount, { count: entries().length })}
            </Text>
          </Show>
          <PlumeSwitch
            key={`bots-mem-sw-${props.botId()}`}
            label={() => c().memoryToggle}
            checked={() => enabled()}
            disabled={() => !ready() || busy()}
            onChange={toggleEnabled}
          />
        </Row>
      </PlumeSectionHeader>

      <Show when={() => !enabled()}>
        <Text style={() => ({ fontSize: 12, lineHeight: 1.5, color: th().inkFaint, padding: [0, 4] })}>
          {() =>
            entries().length > 0
              ? fmt(c().memoryOffKept, { count: entries().length })
              : c().memoryOff
          }
        </Text>
      </Show>

      <Show when={() => enabled()}>
        <Column style={{ width: "fill", gap: 8 }}>
          <Text style={() => ({ fontSize: 12, lineHeight: 1.5, color: th().inkFaint, padding: [0, 4] })}>
            {() => c().memoryHint}
          </Text>

          <Show when={() => entries().length > 0 || adding()}>
            <PlumeCard key={`bots-mem-card-${props.botId()}`} variant="settings" padX={4} padY={4}>
              <Column style={{ width: "fill", gap: 2 }}>
                <For
                  each={() => entries().map((text, index) => ({ index, text }))}
                  keyFn={(row) => `${row.index}:${row.text}`}
                >
                  {(row) => {
                    const isEditing = () => editing() === row.index
                    const [rowHover, setRowHover] = createSignal(false)
                    // 点文字就地改，不必先找编辑按钮。
                    const startEdit = () => {
                      if (!editable()) return
                      setAdding(false)
                      setForgetting("")
                      setEditing(row.index)
                      setDraft(row.text)
                    }
                    return (
                      <Column style={{ width: "fill" }}>
                        <Show when={isEditing}>
                          {renderInlineEditor(`bots-mem-edit-${props.botId()}-${row.index}`)}
                        </Show>
                        <Show when={() => !isEditing()}>
                          <PlumeInlineConfirm
                            key={`bots-mem-cfm-${row.index}-${row.text}`}
                            open={() => forgetting() === row.text}
                            question={() => c().memoryForgetAsk}
                            confirmLabel={() => c().commonDelete}
                            cancelLabel={() => c().commonCancel}
                            rowExit={true}
                            padX={8}
                            onCancel={() => setForgetting("")}
                            onConfirm={() => runOp("delete", { index: row.index, old: row.text })}
                          >
                            <Row
                              onHover={(h: boolean) => setRowHover(h)}
                              style={() => ({
                                width: "fill",
                                padding: [6, 8],
                                gap: 8,
                                radius: th().rBtn,
                                align: "start",
                                background: rowHover() ? th().cardHover : "transparent",
                              })}
                            >
                              <Box
                                onClick={startEdit}
                                style={() => ({ grow: 1, minWidth: 0, cursor: editable() ? "text" : "default" })}
                              >
                                <Text
                                  style={() => ({
                                    fontSize: 13.5,
                                    lineHeight: 1.5,
                                    padding: [2, 0],
                                    color: th().ink,
                                  })}
                                >
                                  {row.text}
                                </Text>
                              </Box>
                              <Row style={() => ({ noShrink: true, align: "center", opacity: rowHover() ? 1 : 0 })}>
                                <PlumeIconButton
                                  key={`bots-mem-delbtn-${row.index}`}
                                  icon="trash-2"
                                  label={() => c().commonDelete}
                                  tooltip={() => c().commonDelete}
                                  tone="danger-hover"
                                  size={24}
                                  iconSize={13}
                                  disabled={() => !editable()}
                                  onClick={() => setForgetting(row.text)}
                                />
                              </Row>
                            </Row>
                          </PlumeInlineConfirm>
                        </Show>
                      </Column>
                    )
                  }}
                </For>

                <Show when={() => adding()}>
                  {renderInlineEditor(`bots-mem-add-${props.botId()}`)}
                </Show>
              </Column>
            </PlumeCard>
          </Show>

          <Row style={{ width: "fill" }}>
            <PlumeButton
              key={`bots-mem-addbtn-${props.botId()}`}
              text={() => c().memoryAdd}
              icon="plus"
              iconSize={12}
              tone="outline"
              size="sm"
              disabled={() => !editable() || adding()}
              onClick={() => {
                setEditing(NO_EDIT)
                setAdding(true)
                setDraft("")
              }}
            />
            <Spacer />
          </Row>
        </Column>
      </Show>

      <Show when={() => errText() !== ""}>
        <Text style={() => ({ fontSize: 12, color: th().danger, padding: [0, 4] })}>
          {() => errText()}
        </Text>
      </Show>
    </Column>
  )
}
