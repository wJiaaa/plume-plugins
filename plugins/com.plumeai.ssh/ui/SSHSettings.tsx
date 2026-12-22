import { Column, Row, Text, Spacer, Show, createSignal, createMemo } from "mygo/ui"
import {
  PlumeHost,
  PlumeCard,
  PlumeButton,
  PlumeSwitch,
  PlumeNumberField,
  PlumeSelect,
  PlumeCallout,
  useSignal,
} from "mygo/go"
import { copyForLocale, type SSHSettings } from "./i18n"
import {
  DEFAULT_TERMINAL_THEME_ID,
  defaultTheme,
  normalizeTerminalThemeId,
  terminalThemeSelectOptions,
  type ThemeTokens,
} from "./theme"

const FONT_OPTIONS = ["11", "12", "13", "14", "15", "16", "18", "20"].join(",")

export default function SSHSettingsView() {
  const [hostLocale] = useSignal<string>("locale")
  const [themeSig] = useSignal<ThemeTokens>("theme")
  const th = () => themeSig() || defaultTheme
  const copy = createMemo(() => copyForLocale(hostLocale()))

  const [timeoutSec, setTimeoutSec] = createSignal(60)
  const [autoPause, setAutoPause] = createSignal(true)
  const [fontSize, setFontSize] = createSignal("13")
  const [termTheme, setTermTheme] = createSignal(DEFAULT_TERMINAL_THEME_ID)
  const [termHighlight, setTermHighlight] = createSignal(true)
  const [status, setStatus] = createSignal("")
  const [statusTone, setStatusTone] = createSignal<"success" | "danger">("success")
  const [busy, setBusy] = createSignal(false)

  const applyCfg = (cfg: SSHSettings) => {
    if (!cfg) return
    setTimeoutSec(cfg.defaultTimeoutSec || 60)
    setAutoPause(Boolean(cfg.autoPauseMetricsOnBlur))
    setFontSize(String(cfg.terminalFontSize || 13))
    setTermTheme(normalizeTerminalThemeId(cfg.terminalTheme))
    setTermHighlight(cfg.terminalHighlight !== false)
  }

  setTimeout(() => {
    void (async () => {
      try {
        const res = await PlumeHost.rpc("ssh.settings.get", {})
        applyCfg(res as SSHSettings)
      } catch (e: any) {
        setStatusTone("danger")
        setStatus(String(e?.message ?? e))
      }
    })()
  }, 0)

  const saveWith = async (
    nextTimeout: number,
    nextAutoPause: boolean,
    nextFont: number,
    nextTheme: string,
    nextHighlight: boolean,
  ) => {
    if (busy()) return
    setBusy(true)
    setStatus("")
    try {
      const res = await PlumeHost.rpc("ssh.settings.save", {
        defaultTimeoutSec: Math.round(nextTimeout),
        autoPauseMetricsOnBlur: nextAutoPause,
        terminalFontSize: nextFont || 13,
        terminalTheme: normalizeTerminalThemeId(nextTheme),
        terminalHighlight: nextHighlight,
      })
      if (res && res.settings) applyCfg(res.settings as SSHSettings)
      setStatusTone("success")
      setStatus(String(res?.message || copy().settingsSaved))
    } catch (e: any) {
      setStatusTone("danger")
      setStatus(String(e?.message ?? e))
    } finally {
      setBusy(false)
    }
  }

  const handleSave = () => {
    void saveWith(timeoutSec(), autoPause(), Number(fontSize()) || 13, termTheme(), termHighlight())
  }

  const handleReset = async () => {
    if (busy()) return
    setBusy(true)
    setStatus("")
    try {
      const res = await PlumeHost.rpc("ssh.settings.reset", {})
      if (res && res.settings) applyCfg(res.settings as SSHSettings)
      setStatusTone("success")
      setStatus(String(res?.message || copy().settingsSaved))
    } catch (e: any) {
      setStatusTone("danger")
      setStatus(String(e?.message ?? e))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Column style={{ width: "fill", gap: 12 }}>
      <Column style={{ gap: 4 }}>
        <Text style={{ fontSize: 15, fontWeight: "semibold", color: () => th().ink }}>
          {() => copy().settingsTitle}
        </Text>
        <Text style={{ fontSize: 12.5, color: () => th().inkMuted }}>
          {() => copy().settingsDesc}
        </Text>
      </Column>

      <Show when={() => status() !== ""}>
        <PlumeCallout tone={() => statusTone()} text={() => status()} />
      </Show>

      <PlumeCard variant="settings" flush dividers style={{ width: "fill" }}>
        <Row style={{ width: "fill", padding: [12, 16, 12, 16], align: "center", gap: 12 }}>
          <Column style={{ grow: 1, minWidth: 0, gap: 2 }}>
            <Text style={{ fontSize: 13, fontWeight: "medium", color: () => th().ink }}>
              {() => copy().settingsTimeout}
            </Text>
            <Text style={{ fontSize: 11.5, color: () => th().inkMuted }}>
              {() => copy().settingsTimeoutDesc}
            </Text>
          </Column>
          <PlumeNumberField
            key="ssh-set-timeout"
            value={() => timeoutSec()}
            min={5}
            max={1800}
            step={5}
            width={106}
            unit="s"
            onChange={(v: number) => setTimeoutSec(v)}
          />
        </Row>

        <Row style={{ width: "fill", padding: [12, 16, 12, 16], align: "center", gap: 12 }}>
          <Column style={{ grow: 1, minWidth: 0, gap: 2 }}>
            <Text style={{ fontSize: 13, fontWeight: "medium", color: () => th().ink }}>
              {() => copy().settingsAutoPause}
            </Text>
            <Text style={{ fontSize: 11.5, color: () => th().inkMuted }}>
              {() => copy().settingsAutoPauseDesc}
            </Text>
          </Column>
          <PlumeSwitch
            key="ssh-set-autopause"
            checked={() => autoPause()}
            onChange={(v: boolean) => {
              setAutoPause(v)
              void saveWith(timeoutSec(), v, Number(fontSize()) || 13, termTheme(), termHighlight())
            }}
          />
        </Row>

        <Row style={{ width: "fill", padding: [12, 16, 12, 16], align: "center", gap: 12 }}>
          <Column style={{ grow: 1, minWidth: 0, gap: 2 }}>
            <Text style={{ fontSize: 13, fontWeight: "medium", color: () => th().ink }}>
              {() => copy().settingsFontSize}
            </Text>
            <Text style={{ fontSize: 11.5, color: () => th().inkMuted }}>
              {() => copy().settingsFontSizeDesc}
            </Text>
          </Column>
          <PlumeSelect
            key="ssh-set-fontsize"
            value={() => fontSize()}
            options={FONT_OPTIONS}
            width={88}
            monospace
            onChange={(v: string) => {
              setFontSize(v)
              void saveWith(timeoutSec(), autoPause(), Number(v) || 13, termTheme(), termHighlight())
            }}
          />
        </Row>

        <Row style={{ width: "fill", padding: [12, 16, 12, 16], align: "center", gap: 12 }}>
          <Column style={{ grow: 1, minWidth: 0, gap: 2 }}>
            <Text style={{ fontSize: 13, fontWeight: "medium", color: () => th().ink }}>
              {() => copy().settingsTermTheme}
            </Text>
            <Text style={{ fontSize: 11.5, color: () => th().inkMuted }}>
              {() => copy().settingsTermThemeDesc}
            </Text>
          </Column>
          <PlumeSelect
            key="ssh-set-termtheme"
            value={() => termTheme()}
            options={() => terminalThemeSelectOptions(hostLocale())}
            width={136}
            menuWidth={160}
            onChange={(v: string) => {
              setTermTheme(v)
              void saveWith(timeoutSec(), autoPause(), Number(fontSize()) || 13, v, termHighlight())
            }}
          />
        </Row>

        <Row style={{ width: "fill", padding: [12, 16, 12, 16], align: "center", gap: 12 }}>
          <Column style={{ grow: 1, minWidth: 0, gap: 2 }}>
            <Text style={{ fontSize: 13, fontWeight: "medium", color: () => th().ink }}>
              {() => copy().settingsTermHighlight}
            </Text>
            <Text style={{ fontSize: 11.5, color: () => th().inkMuted }}>
              {() => copy().settingsTermHighlightDesc}
            </Text>
          </Column>
          <PlumeSwitch
            key="ssh-set-termhighlight"
            checked={() => termHighlight()}
            onChange={(v: boolean) => {
              setTermHighlight(v)
              void saveWith(timeoutSec(), autoPause(), Number(fontSize()) || 13, termTheme(), v)
            }}
          />
        </Row>
      </PlumeCard>

      <Row style={{ width: "fill", gap: 8, align: "center" }}>
        <Spacer />
        <PlumeButton
          key="ssh-set-reset"
          text={() => copy().settingsReset}
          tone="ghost"
          size="sm"
          disabled={() => busy()}
          onClick={() => {
            void handleReset()
          }}
        />
        <PlumeButton
          key="ssh-set-save"
          text={() => copy().save}
          tone="primary"
          size="sm"
          disabled={() => busy()}
          onClick={handleSave}
        />
      </Row>
    </Column>
  )
}
