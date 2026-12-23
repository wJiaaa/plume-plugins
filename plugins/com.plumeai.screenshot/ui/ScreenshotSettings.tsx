import { Box, Column, Row, Text, Spacer, Show, createSignal, createMemo } from "mygo/ui"
import {
  PlumeHost,
  PlumeButton,
  PlumeBadge,
  PlumeCallout,
  PlumeSwitch,
  PlumeKeyScope,
  useSignal,
  onEvent,
} from "mygo/go"
import {
  copyForLocale,
  formatShortcutLabel,
  type ScreenshotStateSnapshot,
} from "./i18n"
import { defaultTheme, radiusCard, radiusSM, withAlpha, type ThemeTokens } from "./theme"

const VIEW_CACHE_KEY = "com.plumeai.screenshot:settings"
const FUNCTION_KEYS = "F1,F2,F3,F4,F5,F6,F7,F8,F9,F10,F11,F12"

interface KeyEventPayload {
  key?: string
  repeat?: boolean
  shift?: boolean
  ctrl?: boolean
  alt?: boolean
  cmd?: boolean
}

const defaultSnapshot: ScreenshotStateSnapshot = {
  goos: "darwin",
  settings: {
    enabled: true,
    shortcut: "Alt+A",
    shortcutDisabled: false,
    activeShortcut: "Alt+A",
    saveDir: "",
    downloadDir: "",
    autoSave: false,
    openEditor: true,
    insertIntoComposer: false,
    copyToClipboard: true,
    showInComposer: true,
  },
  shortcutStatus: {
    registered: false,
    conflict: false,
    invalid: false,
    message: "",
    accelerator: "Alt+A",
  },
  permission: {
    granted: true,
    platform: "darwin",
    guideText: "",
  },
}

function normalizeRecordedKey(rawKey: string): string {
  const k = (rawKey || "").trim()
  if (!k) return ""
  if (k.length === 1) {
    const ch = k.toUpperCase()
    if ((ch >= "A" && ch <= "Z") || (ch >= "0" && ch <= "9")) {
      return ch
    }
    return ""
  }
  switch (k) {
    case "Space":
    case "Enter":
    case "Tab":
    case "Home":
    case "End":
    case "PageUp":
    case "PageDown":
    case "ArrowUp":
    case "ArrowDown":
    case "ArrowLeft":
    case "ArrowRight":
      return k
    default:
      if (/^F([1-9]|1[0-2])$/i.test(k)) {
        return k.toUpperCase()
      }
      return ""
  }
}

function buildAcceleratorFromKeyEvent(ev: KeyEventPayload): string {
  const mainKey = normalizeRecordedKey(ev.key || "")
  if (!mainKey) return ""
  const isFnKey = /^F([1-9]|1[0-2])$/.test(mainKey)
  const mods: string[] = []
  if (ev.cmd) mods.push("Cmd")
  if (ev.ctrl) mods.push("Ctrl")
  if (ev.alt) mods.push("Alt")
  if (ev.shift) mods.push("Shift")
  if (!isFnKey && mods.length === 0) {
    return ""
  }
  return [...mods, mainKey].join("+")
}

export default function ScreenshotSettings() {
  const [hostLocale] = useSignal<string>("locale")
  const [themeSig] = useSignal<ThemeTokens>("theme")
  const th = () => themeSig() || defaultTheme
  const copy = createMemo(() => copyForLocale(hostLocale()))

  const cached = PlumeHost.loadViewCache(VIEW_CACHE_KEY) as ScreenshotStateSnapshot | null
  const [snap, setSnap] = createSignal<ScreenshotStateSnapshot>(cached || defaultSnapshot)
  const [busy, setBusy] = createSignal<boolean>(false)
  const [recording, setRecording] = createSignal<boolean>(false)
  const [loadError, setLoadError] = createSignal<string>("")
  const [actionError, setActionError] = createSignal<string>("")

  let recorderRef: { focus?: () => void } | null = null
  let reqSeq = 0

  const applySnapshot = (next: ScreenshotStateSnapshot | null | undefined) => {
    if (!next || !next.settings) return
    setSnap(next)
    PlumeHost.saveViewCache(VIEW_CACHE_KEY, next)
  }

  const reload = async () => {
    const seq = ++reqSeq
    try {
      const res = (await PlumeHost.rpc("screenshot.state", {})) as ScreenshotStateSnapshot
      if (seq !== reqSeq) return
      setLoadError("")
      applySnapshot(res)
    } catch (err: any) {
      if (seq !== reqSeq) return
      setLoadError(String(err?.message || err || "Failed to load screenshot state"))
    }
  }

  // 组件函数按 SolidJS 细粒度响应式模型仅在挂载时执行一次，直接触发异步拉取避免无依赖静态 Effect。
  void reload()

  onEvent("screenshot.updated", (payload: any) => {
    if (payload && payload.settings) {
      applySnapshot(payload as ScreenshotStateSnapshot)
    } else {
      void reload()
    }
  })

  const updateSettings = async (patch: Record<string, any>) => {
    setBusy(true)
    setActionError("")
    try {
      const res = (await PlumeHost.rpc("screenshot.update", patch)) as ScreenshotStateSnapshot
      applySnapshot(res)
    } catch (err: any) {
      setActionError(String(err?.message || err || copy().actionFailedPrefix))
    } finally {
      setBusy(false)
    }
  }

  const handleTriggerCapture = async () => {
    setActionError("")
    try {
      await PlumeHost.rpcWithGesture("screenshot.trigger", {})
    } catch (err: any) {
      setActionError(String(err?.message || err || copy().actionFailedPrefix))
    }
  }

  const handlePickDir = async (forDownload: boolean) => {
    setActionError("")
    try {
      const title = forDownload ? copy().chooseDirTitleDL : copy().chooseDirTitleSave
      const res = (await PlumeHost.pickDirectory({ title })) as { status?: string; paths?: string[]; error?: string }
      if (!res || res.status !== "ok" || !res.paths || res.paths.length === 0) {
        return
      }
      const chosen = (res.paths[0] || "").trim()
      if (!chosen) return
      if (forDownload) {
        await updateSettings({ downloadDir: chosen })
      } else {
        await updateSettings({ saveDir: chosen })
      }
    } catch (err: any) {
      setActionError(String(err?.message || err || copy().actionFailedPrefix))
    }
  }

  const handlePermissionCheck = async () => {
    setBusy(true)
    setActionError("")
    try {
      const res = (await PlumeHost.rpc("screenshot.permission.check", {})) as ScreenshotStateSnapshot
      applySnapshot(res)
    } catch (err: any) {
      setActionError(String(err?.message || err || copy().actionFailedPrefix))
    } finally {
      setBusy(false)
    }
  }

  const handlePermissionGuide = async () => {
    setActionError("")
    try {
      const res = (await PlumeHost.rpc("screenshot.permission.guide", {})) as ScreenshotStateSnapshot
      applySnapshot(res)
    } catch (err: any) {
      setActionError(String(err?.message || err || copy().actionFailedPrefix))
    }
  }

  const handleReset = async () => {
    setBusy(true)
    setActionError("")
    try {
      const res = (await PlumeHost.rpc("screenshot.reset", {})) as ScreenshotStateSnapshot
      applySnapshot(res)
    } catch (err: any) {
      setActionError(String(err?.message || err || copy().actionFailedPrefix))
    } finally {
      setBusy(false)
    }
  }

  const enabled = () => snap().settings.enabled
  const activeShortcut = () => snap().settings.activeShortcut || ""
  const hasShortcutProblem = () =>
    enabled() && activeShortcut() !== "" && (snap().shortcutStatus.conflict || snap().shortcutStatus.invalid)
  const shortcutDisplay = () => {
    if (recording()) return copy().shortcutRecording
    const formatted = formatShortcutLabel(activeShortcut(), snap().goos)
    return formatted || copy().shortcutPlaceholder
  }
  const showPermissionRow = () => snap().goos === "darwin" || snap().permission.platform === "darwin"

  const divider = (key: string) => (
    <Box key={key} style={{ width: "100%", height: 1, background: () => th().lineSoft }} />
  )

  const sectionHeader = (key: string, label: () => string) => (
    <Text
      key={key}
      style={{
        fontSize: 12,
        fontWeight: 600,
        color: () => th().inkMuted,
        paddingLeft: 2,
      }}
    >
      {label}
    </Text>
  )

  const rowStyle = {
    width: "100%",
    paddingTop: 12,
    paddingBottom: 12,
    paddingLeft: 16,
    paddingRight: 16,
    alignItems: "center" as const,
    gap: 12,
  }

  const cardStyle = {
    width: "100%",
    borderWidth: 1,
    borderColor: () => th().line,
    borderRadius: () => radiusCard(th()),
    background: () => th().settingsCard,
    overflow: "hidden" as const,
  }

  return (
    <Column key="screenshot-settings-root" style={{ width: "100%", gap: 16 }}>
      {/* 顶部状态栏与立即截屏入口（宿主 SettingsPageHeader 已渲染顶层标题与说明） */}
      <Row key="screenshot-top-bar" style={{ width: "100%", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
        <PlumeBadge
          text={() => (enabled() ? copy().statusEnabled : copy().statusDisabled)}
          tone={() => (enabled() ? "success" : "neutral")}
          dot={true}
        />
        <Show when={enabled() && activeShortcut() !== ""}>
          <PlumeBadge
            text={() => formatShortcutLabel(activeShortcut(), snap().goos)}
            tone={() => (hasShortcutProblem() ? "danger" : "neutral")}
            dot={false}
            outlined={true}
          />
        </Show>
        <Spacer />
        <PlumeButton
          key="screenshot-trigger-btn"
          text={() => copy().triggerNow}
          icon="camera"
          tone="primary"
          size="sm"
          disabled={() => !enabled() || busy()}
          onClick={() => void handleTriggerCapture()}
        />
      </Row>

      <Show when={hasShortcutProblem()}>
        <PlumeCallout
          tone="danger"
          icon="circle-alert"
          title={() => copy().shortcutConflictTitle}
          text={() =>
            snap().shortcutStatus.invalid
              ? copy().shortcutInvalid
              : copy().shortcutConflictNotice(snap().shortcutStatus.message)
          }
        />
      </Show>

      <Show when={loadError() !== ""}>
        <PlumeCallout tone="danger" icon="circle-alert" title={() => copy().loadErrorTitle} text={() => loadError()} />
      </Show>

      <Show when={actionError() !== ""}>
        <PlumeCallout tone="danger" icon="circle-alert" text={() => actionError()} />
      </Show>

      {/* 分组一：快捷键与入口 */}
      <Column key="screenshot-sec-shortcut" style={{ width: "100%", gap: 8 }}>
        {sectionHeader("sec-shortcut-title", () => copy().sectionShortcut)}
        <Column key="screenshot-card-shortcut" style={cardStyle}>
          {/* 启用开关 */}
          <Row key="row-enabled" style={rowStyle}>
            <Column style={{ flexGrow: 1, minWidth: 0, gap: 2 }}>
              <Text style={{ fontSize: 13.5, fontWeight: 500, color: () => th().ink }}>{() => copy().enableTitle}</Text>
              <Text style={{ fontSize: 12, color: () => th().inkMuted }}>{() => copy().enableDetail}</Text>
            </Column>
            <PlumeSwitch
              key="sw-enabled"
              label={() => copy().enableTitle}
              checked={() => enabled()}
              disabled={() => busy()}
              onChange={(v: boolean) => void updateSettings({ enabled: v })}
            />
          </Row>

          {divider("div-shortcut")}

          {/* 全局快捷键录制 */}
          <Row key="row-shortcut" style={rowStyle}>
            <Column style={{ flexGrow: 1, minWidth: 0, gap: 2 }}>
              <Text style={{ fontSize: 13.5, fontWeight: 500, color: () => th().ink }}>{() => copy().shortcutTitle}</Text>
              <Text
                style={{
                  fontSize: 12,
                  color: () => (hasShortcutProblem() ? th().danger : th().inkMuted),
                }}
              >
                {() => {
                  if (!hasShortcutProblem()) return copy().shortcutDetail
                  return snap().shortcutStatus.invalid ? copy().shortcutInvalid : copy().shortcutTaken
                }}
              </Text>
            </Column>
            <Row style={{ alignItems: "center", gap: 6, flexShrink: 0 }}>
              <Show when={enabled() && activeShortcut() !== "" && !recording()}>
                <PlumeButton
                  key="btn-clear-shortcut"
                  text={() => copy().shortcutClear}
                  tone="ghost"
                  size="sm"
                  disabled={() => busy()}
                  onClick={() => void updateSettings({ shortcut: "" })}
                />
              </Show>
              <PlumeKeyScope
                key="shortcut-fn-scope"
                keys={FUNCTION_KEYS}
                disabled={() => !enabled() || !recording()}
                style={{ width: "auto" }}
                onKey={(fnName: string) => {
                  if (!recording() || !enabled()) return
                  setRecording(false)
                  void updateSettings({ shortcut: fnName })
                }}
              >
                <Box
                  key="shortcut-recorder"
                  ref={(el: any) => {
                    recorderRef = el
                  }}
                  focusable={true}
                  label={() => copy().shortcutTitle}
                  disabled={() => !enabled() || busy()}
                  style={{
                    minWidth: 144,
                    height: 30,
                    paddingLeft: 10,
                    paddingRight: 10,
                    alignItems: "center",
                    justifyContent: "center",
                    borderWidth: 1,
                    borderRadius: () => radiusSM(th()),
                    borderColor: () => {
                      if (recording()) return th().accent
                      if (hasShortcutProblem()) return th().danger
                      return th().line
                    },
                    background: () => {
                      if (recording()) return withAlpha(th().accent, 0.08)
                      return th().input
                    },
                  }}
                  onClick={() => {
                    if (!enabled() || busy()) return
                    setRecording(true)
                    recorderRef?.focus?.()
                  }}
                  onFocus={(focused: boolean) => {
                    if (!focused && recording()) {
                      setRecording(false)
                    }
                  }}
                  onKey={(ev: KeyEventPayload) => {
                    if (!recording() || !enabled()) return false
                    if (ev.repeat) return true
                    const k = (ev.key || "").trim()
                    // mygo-tsx 的 onKey 不映射 F1–F12（会传空键名），返回 false 让外层 PlumeKeyScope 接管功能键录制。
                    if (!k) return false
                    if (k === "Escape") {
                      setRecording(false)
                      return true
                    }
                    if (k === "Backspace" || k === "Delete") {
                      setRecording(false)
                      void updateSettings({ shortcut: "" })
                      return true
                    }
                    const acc = buildAcceleratorFromKeyEvent(ev)
                    if (!acc) return true
                    setRecording(false)
                    void updateSettings({ shortcut: acc })
                    return true
                  }}
                >
                  <Show
                    when={activeShortcut() !== "" && !recording()}
                    fallback={
                      <Text
                        style={{
                          fontSize: 12.5,
                          fontWeight: 500,
                          color: () => (recording() ? th().accent : th().inkFaint),
                        }}
                      >
                        {shortcutDisplay}
                      </Text>
                    }
                  >
                    <Text
                      style={{
                        fontFamily: "monospace",
                        fontSize: 12.5,
                        fontWeight: 500,
                        color: () => th().ink,
                      }}
                    >
                      {shortcutDisplay}
                    </Text>
                  </Show>
                </Box>
              </PlumeKeyScope>
            </Row>
          </Row>

          {divider("div-composer-btn")}

          {/* 输入框快捷按钮开关 */}
          <Row key="row-show-composer" style={rowStyle}>
            <Column style={{ flexGrow: 1, minWidth: 0, gap: 2 }}>
              <Text style={{ fontSize: 13.5, fontWeight: 500, color: () => th().ink }}>{() => copy().composerBtnTitle}</Text>
              <Text style={{ fontSize: 12, color: () => th().inkMuted }}>{() => copy().composerBtnDetail}</Text>
            </Column>
            <PlumeSwitch
              key="sw-show-composer"
              label={() => copy().composerBtnTitle}
              checked={() => snap().settings.showInComposer}
              disabled={() => !enabled() || busy()}
              onChange={(v: boolean) => void updateSettings({ showInComposer: v })}
            />
          </Row>

          {/* macOS 屏幕录制权限 */}
          <Show when={showPermissionRow()}>
            {divider("div-perm")}
            <Row key="row-perm" style={rowStyle}>
              <Column style={{ flexGrow: 1, minWidth: 0, gap: 4 }}>
                <Row style={{ alignItems: "center", gap: 8 }}>
                  <Text style={{ fontSize: 13.5, fontWeight: 500, color: () => th().ink }}>{() => copy().permTitle}</Text>
                  <PlumeBadge
                    text={() => (snap().permission.granted ? copy().permGrantedBadge : copy().permDeniedBadge)}
                    tone={() => (snap().permission.granted ? "success" : "warning")}
                    dot={true}
                  />
                </Row>
                <Text style={{ fontSize: 12, color: () => th().inkMuted }}>
                  {() => (snap().permission.granted ? copy().permGrantedDetail : copy().permDeniedDetail)}
                </Text>
              </Column>
              <Row style={{ alignItems: "center", gap: 6, flexShrink: 0 }}>
                <PlumeButton
                  key="btn-check-perm"
                  text={() => copy().permCheck}
                  tone="ghost"
                  size="sm"
                  disabled={() => busy()}
                  onClick={() => void handlePermissionCheck()}
                />
                <PlumeButton
                  key="btn-open-perm"
                  text={() => copy().permGuide}
                  tone="secondary"
                  size="sm"
                  disabled={() => busy()}
                  onClick={() => void handlePermissionGuide()}
                />
              </Row>
            </Row>
          </Show>
        </Column>
      </Column>

      {/* 分组二：保存与动作 */}
      <Column key="screenshot-sec-save" style={{ width: "100%", gap: 8 }}>
        {sectionHeader("sec-save-title", () => copy().sectionSave)}
        <Column key="screenshot-card-save" style={cardStyle}>
          {/* 自动保存位置 */}
          <Row key="row-save-dir" style={rowStyle}>
            <Column style={{ flexGrow: 1, minWidth: 0, gap: 2 }}>
              <Text style={{ fontSize: 13.5, fontWeight: 500, color: () => th().ink }}>{() => copy().saveDirTitle}</Text>
              <Show
                when={snap().settings.saveDir !== ""}
                fallback={<Text style={{ fontSize: 12, color: () => th().inkMuted }}>{() => copy().saveDirEmpty}</Text>}
              >
                <Text style={{ fontFamily: "monospace", fontSize: 12, color: () => th().inkMuted }}>
                  {() => snap().settings.saveDir}
                </Text>
              </Show>
            </Column>
            <Row style={{ alignItems: "center", gap: 6, flexShrink: 0 }}>
              <Show when={snap().settings.saveDir !== ""}>
                <PlumeButton
                  key="btn-clear-save-dir"
                  text={() => copy().saveDirClear}
                  tone="ghost"
                  size="sm"
                  disabled={() => busy()}
                  onClick={() => void updateSettings({ saveDir: "" })}
                />
              </Show>
              <PlumeButton
                key="btn-pick-save-dir"
                text={() => (snap().settings.saveDir ? copy().saveDirChange : copy().saveDirPick)}
                tone="secondary"
                size="sm"
                disabled={() => busy()}
                onClick={() => void handlePickDir(false)}
              />
            </Row>
          </Row>

          {divider("div-dl-dir")}

          {/* 下载保存位置 */}
          <Row key="row-dl-dir" style={rowStyle}>
            <Column style={{ flexGrow: 1, minWidth: 0, gap: 2 }}>
              <Text style={{ fontSize: 13.5, fontWeight: 500, color: () => th().ink }}>{() => copy().downloadDirTitle}</Text>
              <Show
                when={snap().settings.downloadDir !== ""}
                fallback={
                  <Text style={{ fontSize: 12, color: () => th().inkMuted }}>{() => copy().downloadDirDesktop}</Text>
                }
              >
                <Text style={{ fontFamily: "monospace", fontSize: 12, color: () => th().inkMuted }}>
                  {() => snap().settings.downloadDir}
                </Text>
              </Show>
            </Column>
            <Row style={{ alignItems: "center", gap: 6, flexShrink: 0 }}>
              <Show when={snap().settings.downloadDir !== ""}>
                <PlumeButton
                  key="btn-clear-dl-dir"
                  text={() => copy().downloadDirReset}
                  tone="ghost"
                  size="sm"
                  disabled={() => busy()}
                  onClick={() => void updateSettings({ downloadDir: "" })}
                />
              </Show>
              <PlumeButton
                key="btn-pick-dl-dir"
                text={() => (snap().settings.downloadDir ? copy().saveDirChange : copy().downloadDirPick)}
                tone="secondary"
                size="sm"
                disabled={() => busy()}
                onClick={() => void handlePickDir(true)}
              />
            </Row>
          </Row>

          {divider("div-open-editor")}

          {/* 截屏后打开标注工具栏 */}
          <Row key="row-open-editor" style={rowStyle}>
            <Column style={{ flexGrow: 1, minWidth: 0, gap: 2 }}>
              <Text style={{ fontSize: 13.5, fontWeight: 500, color: () => th().ink }}>{() => copy().openEditorTitle}</Text>
              <Text style={{ fontSize: 12, color: () => th().inkMuted }}>{() => copy().openEditorDetail}</Text>
            </Column>
            <PlumeSwitch
              key="sw-open-editor"
              label={() => copy().openEditorTitle}
              checked={() => snap().settings.openEditor}
              disabled={() => busy()}
              onChange={(v: boolean) => void updateSettings({ openEditor: v })}
            />
          </Row>

          {divider("div-auto-insert")}

          {/* 自动插入到对话框 */}
          <Row key="row-auto-insert" style={rowStyle}>
            <Column style={{ flexGrow: 1, minWidth: 0, gap: 2 }}>
              <Text style={{ fontSize: 13.5, fontWeight: 500, color: () => th().ink }}>{() => copy().autoInsertTitle}</Text>
              <Text style={{ fontSize: 12, color: () => th().inkMuted }}>{() => copy().autoInsertDetail}</Text>
            </Column>
            <PlumeSwitch
              key="sw-auto-insert"
              label={() => copy().autoInsertTitle}
              checked={() => snap().settings.insertIntoComposer}
              disabled={() => busy()}
              onChange={(v: boolean) => void updateSettings({ insertIntoComposer: v })}
            />
          </Row>

          {divider("div-copy-done")}

          {/* 完成编辑后复制到剪贴板 */}
          <Row key="row-copy-done" style={rowStyle}>
            <Column style={{ flexGrow: 1, minWidth: 0, gap: 2 }}>
              <Text style={{ fontSize: 13.5, fontWeight: 500, color: () => th().ink }}>{() => copy().copyOnDoneTitle}</Text>
              <Text style={{ fontSize: 12, color: () => th().inkMuted }}>{() => copy().copyOnDoneDetail}</Text>
            </Column>
            <PlumeSwitch
              key="sw-copy-done"
              label={() => copy().copyOnDoneTitle}
              checked={() => snap().settings.copyToClipboard}
              disabled={() => busy()}
              onChange={(v: boolean) => void updateSettings({ copyToClipboard: v })}
            />
          </Row>
        </Column>
      </Column>

      {/* 分组三：恢复默认 */}
      <Column key="screenshot-sec-reset" style={{ width: "100%", gap: 8 }}>
        {sectionHeader("sec-reset-title", () => copy().sectionReset)}
        <Column key="screenshot-card-reset" style={cardStyle}>
          <Row key="row-reset" style={rowStyle}>
            <Column style={{ flexGrow: 1, minWidth: 0, gap: 2 }}>
              <Text style={{ fontSize: 13.5, fontWeight: 500, color: () => th().ink }}>{() => copy().resetTitle}</Text>
              <Text style={{ fontSize: 12, color: () => th().inkMuted }}>{() => copy().resetDetail}</Text>
            </Column>
            <PlumeButton
              key="btn-reset"
              text={() => copy().resetButton}
              tone="danger"
              size="sm"
              disabled={() => busy()}
              onClick={() => void handleReset()}
            />
          </Row>
        </Column>
      </Column>
    </Column>
  )
}
