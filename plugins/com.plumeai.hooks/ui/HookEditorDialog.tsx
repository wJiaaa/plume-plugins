import { Box, Column, Row, Text, Show, For, createSignal, createEffect } from "mygo/ui"
import {
  PlumeDialog,
  PlumeTextField,
  PlumeSegmented,
  PlumeSwitch,
  PlumeCallout,
  PlumeScrollView,
} from "mygo/go"
import {
  ALL_EVENTS,
  isReasonEvent,
  isToolEvent,
  type HookDefinition,
  type HookEventName,
  type HookMode,
  type HookScope,
  type HooksCopy,
  type ResolvedHook,
} from "./i18n"
import {
  formatArgs,
  formatEnvText,
  parseArgs,
  parseEnvText,
  radiusCard,
  radiusSM,
  type ThemeTokens,
} from "./theme"

export interface HookEditorRequest {
  open: boolean
  editing: boolean
  initialEvent: HookEventName
  entry: ResolvedHook | null
}

export interface HookSavePayload {
  editing: boolean
  origEvent?: HookEventName
  origGroupIndex?: number
  origHookIndex?: number
  origFingerprint?: string
  event: HookEventName
  matcher: string
  hook: HookDefinition
}

export function HookEditorDialog(props: {
  request: () => HookEditorRequest
  scope: () => HookScope
  copy: () => HooksCopy
  theme: () => ThemeTokens
  saving: () => boolean
  serverError: () => string
  onClose: () => void
  onSave: (payload: HookSavePayload) => void
}) {
  const [eventName, setEventName] = createSignal<HookEventName>("PreToolUse")
  const [matcher, setMatcher] = createSignal<string>("")
  const [name, setName] = createSignal<string>("")
  const [modeIdx, setModeIdx] = createSignal<number>(0) // 0=shell, 1=process
  const [command, setCommand] = createSignal<string>("")
  const [argsText, setArgsText] = createSignal<string>("")
  const [envText, setEnvText] = createSignal<string>("")
  const [timeoutText, setTimeoutText] = createSignal<string>("60")
  const [isAsync, setIsAsync] = createSignal<boolean>(false)
  const [enabled, setEnabled] = createSignal<boolean>(true)
  const [localError, setLocalError] = createSignal<string>("")

  let lastOpen = false
  createEffect(() => {
    const req = props.request()
    if (req.open && !lastOpen) {
      setLocalError("")
      if (req.editing && req.entry) {
        const def = req.entry.definition
        const effectiveMode: HookMode =
          def.mode === "process" || (!def.mode && (def.args?.length || 0) > 0) ? "process" : "shell"
        setEventName(req.entry.event)
        setMatcher(req.entry.matcher || "")
        setName(def.name || "")
        setModeIdx(effectiveMode === "process" ? 1 : 0)
        setCommand(def.command || "")
        setArgsText(formatArgs(def.args))
        setEnvText(formatEnvText(def.env))
        const secs = def.timeoutSeconds || def.timeout || 60
        setTimeoutText(String(secs > 0 ? secs : 60))
        setIsAsync(Boolean(def.async || def.background))
        setEnabled(def.enabled !== false)
      } else {
        setEventName(req.initialEvent || "PreToolUse")
        setMatcher("")
        setName("")
        setModeIdx(0)
        setCommand("")
        setArgsText("")
        setEnvText("")
        setTimeoutText("60")
        setIsAsync(false)
        setEnabled(true)
      }
    }
    lastOpen = req.open
  })

  const matcherPlaceholder = () => {
    const c = props.copy()
    const ev = eventName()
    if (isToolEvent(ev)) return c.matcherHintTool
    if (isReasonEvent(ev)) return c.matcherHintReason
    return c.matcherHintGeneral
  }

  const effectiveError = () => localError() || props.serverError()

  const handleConfirm = () => {
    const c = props.copy()
    const cmd = command().trim()
    if (!cmd) {
      setLocalError(c.errCommandRequired)
      return
    }
    const tStr = timeoutText().trim()
    let timeoutSec = 60
    if (tStr !== "") {
      if (!/^\d+$/.test(tStr)) {
        setLocalError(c.errTimeoutRange)
        return
      }
      timeoutSec = parseInt(tStr, 10)
      if (Number.isNaN(timeoutSec) || timeoutSec < 1 || timeoutSec > 3600) {
        setLocalError(c.errTimeoutRange)
        return
      }
    }
    let parsedArgs: string[] = []
    const mode: HookMode = modeIdx() === 1 ? "process" : "shell"
    if (mode === "process") {
      const res = parseArgs(argsText())
      if (res.error) {
        setLocalError(c.errUnclosedQuote)
        return
      }
      parsedArgs = res.args
    }
    const envParsed = parseEnvText(envText())
    if (envParsed.error) {
      setLocalError(c.errEnvLine(envParsed.error))
      return
    }

    setLocalError("")
    const req = props.request()
    props.onSave({
      editing: req.editing,
      origEvent: req.entry?.event,
      origGroupIndex: req.entry?.groupIndex,
      origHookIndex: req.entry?.hookIndex,
      origFingerprint: req.entry?.fingerprint,
      event: eventName(),
      matcher: matcher().trim(),
      hook: {
        id: req.entry?.definition.id,
        name: name().trim(),
        type: "command",
        mode,
        command: cmd,
        args: mode === "process" && parsedArgs.length > 0 ? parsedArgs : undefined,
        env: Object.keys(envParsed.env).length > 0 ? envParsed.env : undefined,
        timeoutSeconds: timeoutSec,
        async: isAsync(),
        enabled: enabled(),
      },
    })
  }

  return (
    <PlumeDialog
      key="hooks-editor-dialog"
      open={() => props.request().open}
      title={() => (props.request().editing ? props.copy().editHook : props.copy().addHook)}
      width={540}
      closeLabel={() => props.copy().close}
      cancelLabel={() => props.copy().cancel}
      confirmLabel={() => props.copy().save}
      confirmTone="primary"
      cancelDisabled={() => props.saving()}
      confirmDisabled={() => props.saving() || command().trim().length === 0}
      onClose={() => props.onClose()}
      onConfirm={handleConfirm}
    >
      <Box style={{ width: "100%", maxHeight: 460 }}>
        <PlumeScrollView key="hooks-editor-scroll" topInset={2} bottomInset={6}>
          <Column style={{ width: "100%", gap: 12, paddingRight: 4 }}>
            {/* 1. 9 大生命周期事件选择网格 */}
            <Column style={{ width: "100%", gap: 6 }}>
              <Text style={{ fontSize: 13, fontWeight: 500, color: () => props.theme().ink }}>
                {() => props.copy().eventFieldLabel}
              </Text>
              <Row style={{ width: "100%", flexWrap: "wrap", gap: 6 }}>
                <For each={ALL_EVENTS} key={(ev) => ev}>
                  {(ev) => {
                    const active = () => eventName() === ev
                    return (
                      <Box
                        key={`hooks-ed-ev-${ev}`}
                        onClick={() => {
                          setEventName(ev)
                          setLocalError("")
                        }}
                        style={{
                          height: 26,
                          paddingLeft: 8,
                          paddingRight: 8,
                          borderRadius: () => radiusSM(props.theme()),
                          borderWidth: 1,
                          borderColor: () => (active() ? props.theme().accent : props.theme().line),
                          background: () => (active() ? props.theme().accentDim : props.theme().settingsCard),
                          alignItems: "center",
                          justifyContent: "center",
                        }}
                      >
                        <Text
                          style={{
                            fontFamily: "monospace",
                            fontSize: 11.5,
                            fontWeight: 500,
                            color: () => (active() ? props.theme().accent : props.theme().inkMuted),
                          }}
                        >
                          {ev}
                        </Text>
                      </Box>
                    )
                  }}
                </For>
              </Row>
              <Text style={{ fontSize: 11.5, color: () => props.theme().inkFaint, lineHeight: 1.4 }}>
                {() => props.copy().eventDesc[eventName()] || ""}
              </Text>
            </Column>

            {/* 2. Matcher */}
            <Column style={{ width: "100%", gap: 6 }}>
              <Text style={{ fontSize: 13, fontWeight: 500, color: () => props.theme().ink }}>
                {() => props.copy().matcherFieldLabel}
              </Text>
              <PlumeTextField
                key="hooks-ed-matcher"
                value={() => matcher()}
                onChange={(v: string) => {
                  setMatcher(v)
                  setLocalError("")
                }}
                placeholder={matcherPlaceholder}
                label={() => props.copy().matcherFieldLabel}
                monospace
                focusAccent
                disabled={() => props.saving()}
              />
            </Column>

            {/* 3. Name */}
            <Column style={{ width: "100%", gap: 6 }}>
              <Text style={{ fontSize: 13, fontWeight: 500, color: () => props.theme().ink }}>
                {() => props.copy().nameFieldLabel}
              </Text>
              <PlumeTextField
                key="hooks-ed-name"
                value={() => name()}
                onChange={(v: string) => {
                  setName(v)
                  setLocalError("")
                }}
                placeholder={() => props.copy().namePlaceholder}
                label={() => props.copy().nameFieldLabel}
                focusAccent
                disabled={() => props.saving()}
              />
            </Column>

            {/* 4. Execution Mode (Shell / Process) */}
            <Column style={{ width: "100%", gap: 6 }}>
              <Text style={{ fontSize: 13, fontWeight: 500, color: () => props.theme().ink }}>
                {() => props.copy().modeFieldLabel}
              </Text>
              <PlumeSegmented
                key="hooks-ed-mode"
                labels={() => JSON.stringify([props.copy().modeShell, props.copy().modeProcess])}
                selected={() => modeIdx()}
                fillWidth={false}
                onChange={(idx: number) => {
                  setModeIdx(idx === 1 ? 1 : 0)
                  setLocalError("")
                }}
              />
            </Column>

            {/* 5. Command */}
            <Column style={{ width: "100%", gap: 6 }}>
              <Text style={{ fontSize: 13, fontWeight: 500, color: () => props.theme().ink }}>
                {() => props.copy().commandFieldLabel}
              </Text>
              <PlumeTextField
                key="hooks-ed-cmd"
                value={() => command()}
                onChange={(v: string) => {
                  setCommand(v)
                  setLocalError("")
                }}
                placeholder={() =>
                  modeIdx() === 1 ? props.copy().commandPlaceholderBin : props.copy().commandPlaceholderSh
                }
                label={() => props.copy().commandFieldLabel}
                monospace
                focusAccent
                disabled={() => props.saving()}
              />
            </Column>

            {/* 5b. Args (only in Process mode) */}
            <Show when={modeIdx() === 1}>
              <Column style={{ width: "100%", gap: 6 }}>
                <Text style={{ fontSize: 13, fontWeight: 500, color: () => props.theme().ink }}>
                  {() => props.copy().argsFieldLabel}
                </Text>
                <PlumeTextField
                  key="hooks-ed-args"
                  value={() => argsText()}
                  onChange={(v: string) => {
                    setArgsText(v)
                    setLocalError("")
                  }}
                  placeholder={() => props.copy().argsPlaceholder}
                  label={() => props.copy().argsFieldLabel}
                  monospace
                  focusAccent
                  disabled={() => props.saving()}
                />
                <Text style={{ fontSize: 11.5, color: () => props.theme().inkFaint, lineHeight: 1.4 }}>
                  {() => props.copy().argsHint}
                </Text>
              </Column>
            </Show>

            {/* 6. Extra Env */}
            <Column style={{ width: "100%", gap: 6 }}>
              <Text style={{ fontSize: 13, fontWeight: 500, color: () => props.theme().ink }}>
                {() => props.copy().envFieldLabel}
              </Text>
              <PlumeTextField
                key="hooks-ed-env"
                value={() => envText()}
                onChange={(v: string) => {
                  setEnvText(v)
                  setLocalError("")
                }}
                placeholder={() => props.copy().envPlaceholder}
                label={() => props.copy().envFieldLabel}
                multiline
                minLines={2}
                maxLines={4}
                height={62}
                monospace
                focusAccent
                disabled={() => props.saving()}
              />
              <Text style={{ fontSize: 11.5, color: () => props.theme().inkFaint, lineHeight: 1.4 }}>
                {() => props.copy().envHint}
              </Text>
            </Column>

            {/* 7. Timeout (1..60s) */}
            <Column style={{ width: "100%", gap: 6 }}>
              <Text style={{ fontSize: 13, fontWeight: 500, color: () => props.theme().ink }}>
                {() => props.copy().timeoutFieldLabel}
              </Text>
              <PlumeTextField
                key="hooks-ed-timeout"
                value={() => timeoutText()}
                onChange={(v: string) => {
                  setTimeoutText(v)
                  setLocalError("")
                }}
                placeholder={() => props.copy().timeoutPlaceholder}
                label={() => props.copy().timeoutFieldLabel}
                monospace
                focusAccent
                disabled={() => props.saving()}
              />
            </Column>

            {/* 8. Bordered Dual-Switch Card */}
            <Column
              style={{
                width: "100%",
                borderWidth: 1,
                borderColor: () => props.theme().line,
                borderRadius: () => radiusCard(props.theme()),
                background: () => props.theme().settingsCard,
                overflow: "hidden",
              }}
            >
              <Row
                style={{
                  width: "100%",
                  paddingTop: 10,
                  paddingBottom: 10,
                  paddingLeft: 12,
                  paddingRight: 12,
                  alignItems: "center",
                  gap: 12,
                }}
              >
                <Column style={{ flexGrow: 1, minWidth: 0, gap: 2 }}>
                  <Text style={{ fontSize: 12.5, fontWeight: 500, color: () => props.theme().ink }}>
                    {() => props.copy().asyncFieldLabel}
                  </Text>
                  <Text style={{ fontSize: 11.5, color: () => props.theme().inkFaint, lineHeight: 1.4 }}>
                    {() => props.copy().asyncFieldDetail}
                  </Text>
                </Column>
                <PlumeSwitch
                  key="hooks-ed-async"
                  label={() => props.copy().asyncFieldLabel}
                  checked={() => isAsync()}
                  disabled={() => props.saving()}
                  onChange={(on: boolean) => setIsAsync(on)}
                />
              </Row>

              <Row
                style={{
                  width: "100%",
                  paddingTop: 10,
                  paddingBottom: 10,
                  paddingLeft: 12,
                  paddingRight: 12,
                  alignItems: "center",
                  gap: 12,
                  borderTopWidth: 1,
                  borderColor: () => props.theme().lineSoft,
                }}
              >
                <Column style={{ flexGrow: 1, minWidth: 0, gap: 2 }}>
                  <Text style={{ fontSize: 12.5, fontWeight: 500, color: () => props.theme().ink }}>
                    {() => props.copy().enabledFieldLabel}
                  </Text>
                  <Text style={{ fontSize: 11.5, color: () => props.theme().inkFaint, lineHeight: 1.4 }}>
                    {() => props.copy().enabledFieldDetail}
                  </Text>
                </Column>
                <PlumeSwitch
                  key="hooks-ed-enabled"
                  label={() => props.copy().enabledFieldLabel}
                  checked={() => enabled()}
                  disabled={() => props.saving()}
                  onChange={(on: boolean) => setEnabled(on)}
                />
              </Row>
            </Column>

            <Show when={props.scope() === "project"}>
              <PlumeCallout tone="info" icon="shield-check" text={() => props.copy().autoTrustNotice} />
            </Show>

            <Show when={effectiveError() !== ""}>
              <Text style={{ fontSize: 12, lineHeight: 1.45, color: () => props.theme().danger }}>
                {() => effectiveError()}
              </Text>
            </Show>
          </Column>
        </PlumeScrollView>
      </Box>
    </PlumeDialog>
  )
}
