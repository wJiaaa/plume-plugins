import {
  Box,
  Column,
  Row,
  Text,
  Spacer,
  Show,
  For,
  createSignal,
  createMemo,
} from "mygo/ui"
import {
  PlumeHost,
  PlumeButton,
  PlumeIconButton,
  PlumeSegmented,
  PlumeCallout,
  PlumeScrollView,
  useSignal,
  onEvent,
} from "mygo/go"
import {
  copyForLocale,
  type StudioSnapshot,
  type StudioSkinCardData,
  type StudioStaticSkinData,
} from "./i18n"
import { SkinCard, StaticSkinCard, SaveCurrentCard } from "./SkinCard"
import { BackdropSection } from "./BackdropSection"
import { PAD_STYLE, SceneSection } from "./SceneSection"
import { SubDialogs, type DeleteTarget, type SubDialogKind } from "./SubDialogs"

const emptySnapshot: StudioSnapshot = {
  locale: "zh-Hans",
  themeSource: "",
  resolvedDark: false,
  source: "none",
  activeId: "",
  hasActiveSkin: false,
  skinHasBackdrop: false,
  grain: false,
  backdrop: null,
  skins: [],
  staticSkins: [],
  scenes: [],
}

type GalleryEntry =
  | { kind: "studio"; key: string; skin: StudioSkinCardData }
  | { kind: "static"; key: string; skin: StudioStaticSkinData }
  | { kind: "save"; key: string }

const themeByIdx = ["system", "light", "dark"] as const
const GRID_COLS = 4

function readPointerCursorSignal(): () => boolean {
  try {
    const [sig] = useSignal<boolean>("pointerCursor")
    return sig
  } catch {
    return () => true
  }
}

// 换肤工坊原生 TSX 居中模态窗入口：对齐旧版极简层级（顶栏仅标题+关闭、首页背景卡 → 首页布景 → 配色皮肤操作栏 → 系统外观 → 4 列预览画廊）。
export default function StudioModal() {
  PlumeHost.setModalStyle({ maxWidth: 660, maxHeight: 760, backdropStyle: "translucent" })

  const [hostLocale] = useSignal<string>("locale")
  const pointerCursor = readPointerCursorSignal()
  const cursor = () => (pointerCursor() ? "pointer" : "default")
  const [snap, setSnap] = createSignal<StudioSnapshot>(emptySnapshot)
  const [loaded, setLoaded] = createSignal(false)
  const [busy, setBusy] = createSignal(false)
  const [errMsg, setErrMsg] = createSignal("")

  const [dialogKind, setDialogKind] = createSignal<SubDialogKind>("none")
  const [dialogErr, setDialogErr] = createSignal("")
  const [saveName, setSaveName] = createSignal("")
  const [importText, setImportText] = createSignal("")
  const [deleteTarget, setDeleteTarget] = createSignal<DeleteTarget | null>(null)

  const copy = createMemo(() => copyForLocale(hostLocale() || snap().locale))

  const applySnapshot = (raw: any) => {
    if (raw && typeof raw === "object" && Array.isArray(raw.skins)) {
      setSnap(raw as StudioSnapshot)
      setLoaded(true)
    }
  }

  onEvent("studio.updated", (payload: any) => {
    applySnapshot(payload)
  })

  const loadState = async () => {
    try {
      const next = await PlumeHost.rpc("studio.state", {})
      applySnapshot(next)
      setErrMsg("")
    } catch (e: any) {
      setErrMsg(String(e?.message ?? e))
      setLoaded(true)
    }
  }

  setTimeout(() => {
    void loadState()
  }, 0)

  const runGestureAction = async (method: string, args: Record<string, any> = {}) => {
    if (busy()) return
    setBusy(true)
    setErrMsg("")
    try {
      const next = await PlumeHost.rpcWithGesture(method, args)
      applySnapshot(next)
    } catch (e: any) {
      setErrMsg(String(e?.message ?? e))
    } finally {
      setBusy(false)
    }
  }

  const runCopy = async (method: string, id: string) => {
    try {
      await PlumeHost.rpc(method, { id })
    } catch (e: any) {
      setErrMsg(String(e?.message ?? e))
    }
  }

  const handleConfirmSave = async () => {
    const name = saveName().trim()
    if (!name || busy()) return
    setBusy(true)
    setDialogErr("")
    try {
      const next = await PlumeHost.rpc("studio.saveCurrent", { name })
      applySnapshot(next)
      setDialogKind("none")
      setSaveName("")
    } catch (e: any) {
      setDialogErr(String(e?.message ?? e))
    } finally {
      setBusy(false)
    }
  }

  const handleConfirmImport = async () => {
    const rawJson = importText().trim()
    if (!rawJson || busy()) return
    setBusy(true)
    setDialogErr("")
    try {
      const next = await PlumeHost.rpcWithGesture("studio.importJson", { rawJson })
      applySnapshot(next)
      setDialogKind("none")
      setImportText("")
    } catch (e: any) {
      setDialogErr(String(e?.message ?? e))
    } finally {
      setBusy(false)
    }
  }

  const askDelete = (kind: DeleteTarget["kind"], it: { id: string; name: string }) => {
    setDialogErr("")
    setDeleteTarget({ id: it.id, name: it.name, kind })
    setDialogKind("delete")
  }

  const handleConfirmDelete = async () => {
    const target = deleteTarget()
    if (!target || busy()) return
    setBusy(true)
    setDialogErr("")
    try {
      const next = await PlumeHost.rpcWithGesture(target.kind === "scene" ? "studio.deleteScene" : "studio.deleteSkin", { id: target.id })
      applySnapshot(next)
      setDialogKind("none")
      setDeleteTarget(null)
    } catch (e: any) {
      setDialogErr(String(e?.message ?? e))
    } finally {
      setBusy(false)
    }
  }

  const systemThemeIdx = createMemo(() => {
    if (!loaded()) return -1
    const cur = snap()
    if (cur.hasActiveSkin) return -1
    const idx = themeByIdx.indexOf(cur.themeSource as (typeof themeByIdx)[number])
    return idx >= 0 ? idx : -1
  })

  const galleryRows = createMemo<GalleryEntry[][]>(() => {
    const cur = snap()
    const list: GalleryEntry[] = []
    for (const s of cur.skins || []) {
      list.push({ kind: "studio", key: `st-${s.id}`, skin: s })
    }
    for (const ext of cur.staticSkins || []) {
      list.push({ kind: "static", key: `ext-${ext.id}`, skin: ext })
    }
    if (cur.hasActiveSkin) {
      list.push({ kind: "save", key: "save-current-card" })
    }
    const rows: GalleryEntry[][] = []
    for (let i = 0; i < list.length; i += GRID_COLS) {
      rows.push(list.slice(i, i + GRID_COLS))
    }
    return rows
  })

  return (
    <Box style={{ width: "fill", height: "fill", background: "background", overflow: "clip" }}>
      <Column style={{ width: "fill", height: "fill" }}>
        {/* 顶栏：极简标题 + 关闭按钮，与旧版原生模态窗完全对齐 */}
        <Row
          style={{
            width: "fill",
            height: 48,
            padding: [0, 10, 0, 16],
            gap: 8,
            align: "center",
            borderWidth: [0, 0, 1, 0],
            borderColor: "border",
          }}
        >
          <Text style={{ fontSize: 15, fontWeight: "semibold" }}>
            {() => copy().title}
          </Text>
          <Spacer />
          <PlumeIconButton
            icon="close"
            label={() => copy().close}
            tooltip={() => copy().close}
            tone="muted"
            size={28}
            iconSize={14}
            onClick={() => PlumeHost.closeModal()}
          />
        </Row>

        {/* 主体可滚动区：严格沿用旧版顺序（首页背景与质感 → 首页布景 → 配色皮肤操作栏 → 系统外观 → 4 列预览画廊） */}
        <PlumeScrollView key="studio-modal-scroll" topInset={6} bottomInset={12}>
          <Column style={{ width: "fill", padding: [14, 16, 18, 16], gap: 12 }}>
            <Show when={errMsg() !== ""}>
              <PlumeCallout tone="danger" icon="alert-circle" text={errMsg} />
            </Show>

            <BackdropSection
              copy={copy}
              cursor={cursor}
              backdrop={() => snap().backdrop}
              skinHasBackdrop={() => snap().skinHasBackdrop}
              grain={() => snap().grain}
              busy={busy}
              onPickResult={(res: any) => {
                if (!res || res.status === "canceled") return
                if (res.status !== "ok" || !res.imageRef) {
                  setErrMsg(String(res.error || "backdrop import failed"))
                  return
                }
                void runGestureAction("studio.setBackdrop", { imageRef: String(res.imageRef) })
              }}
              onClear={() => { void runGestureAction("studio.setBackdrop", { clear: true }) }}
              onUpdateBackdrop={(patch) => { void runGestureAction("studio.setBackdrop", patch) }}
              onToggleGrain={(enabled) => { void runGestureAction("studio.setGrain", { enabled }) }}
            />

            <Show when={(snap().scenes || []).length > 0}>
              <SceneSection
                copy={copy}
                cursor={cursor}
                scenes={() => snap().scenes || []}
                busy={busy}
                dark={() => snap().resolvedDark}
                onChoose={(id) => { void runGestureAction("studio.setScene", { id }) }}
                onCopy={(id) => { void runCopy("studio.copyScene", id) }}
                onAskDelete={(sc) => askDelete("scene", sc)}
              />
            </Show>

            {/* 配色皮肤分节标题 + 操作按钮 */}
            <Row style={{ width: "fill", align: "center", gap: 8 }}>
              <Text style={{ fontSize: 13, fontWeight: "semibold" }}>
                {() => copy().skinsSection}
              </Text>
              <Spacer />
              <PlumeButton
                text={() => copy().aiDesign}
                icon="paintbrush"
                tone="ghost"
                size="sm"
                disabled={() => busy()}
                onClick={() => { void runGestureAction("studio.aiDesign") }}
              />
              <PlumeButton
                text={() => copy().importJson}
                icon="clipboard-paste"
                tone="ghost"
                size="sm"
                disabled={() => busy()}
                onClick={() => {
                  setDialogErr("")
                  setImportText("")
                  setDialogKind("import")
                }}
              />
              <PlumeButton
                text={() => copy().resetSkin}
                icon="rotate-ccw"
                tone="ghost"
                size="sm"
                disabled={() => busy() || !snap().hasActiveSkin}
                onClick={() => { void runGestureAction("studio.resetSkin") }}
              />
            </Row>

            {/* 系统外观三态分段器 */}
            <Row style={{ width: "fill", align: "center", gap: 12, wrap: true }}>
              <Text style={{ fontSize: 12, color: "textMuted" }}>
                {() => copy().systemThemeLabel}
              </Text>
              <PlumeSegmented
                key="studio-sys-theme"
                labels={() => copy().systemThemeLabels}
                selected={systemThemeIdx}
                fillWidth={false}
                onChange={(idx: number) => {
                  const chosen = themeByIdx[idx]
                  if (chosen) void runGestureAction("studio.setSystemTheme", { themeSource: chosen })
                }}
              />
            </Row>

            {/* 4 列 GPU Canvas 皮肤预览画廊 + 末尾虚线「保存当前外观」卡 */}
            <Show
              when={loaded()}
              fallback={
                <Column style={{ width: "fill", padding: 32, align: "center" }}>
                  <Text style={{ fontSize: 12.5, color: "textMuted" }}>{() => copy().loading}</Text>
                </Column>
              }
            >
              <Column style={{ width: "fill", gap: 10 }}>
                <For each={galleryRows()}>
                  {(row) => (
                    <Row style={{ width: "fill", gap: 10, align: "stretch" }}>
                      {row.map((entry) => {
                        if (entry.kind === "save") {
                          return (
                            <SaveCurrentCard
                              copy={copy}
                              cursor={cursor}
                              busy={busy}
                              onOpenSave={() => {
                                setDialogErr("")
                                setSaveName("")
                                setDialogKind("save")
                              }}
                            />
                          )
                        }
                        if (entry.kind === "studio") {
                          return (
                            <SkinCard
                              skin={entry.skin}
                              copy={copy}
                              cursor={cursor}
                              busy={busy}
                              onApply={(id) => { void runGestureAction("studio.applySkin", { id }) }}
                              onCopy={(id) => { void runCopy("studio.copySkin", id) }}
                              onAskDelete={(sk) => askDelete("skin", sk)}
                            />
                          )
                        }
                        return (
                          <StaticSkinCard
                            skin={entry.skin}
                            copy={copy}
                            cursor={cursor}
                            busy={busy}
                            onSelect={(id) => { void runGestureAction("studio.selectStaticSkin", { id }) }}
                          />
                        )
                      })}
                      {Array.from({ length: Math.max(0, GRID_COLS - row.length) }).map((_, padIdx) => (
                        <Box key={`pad-${padIdx}`} style={PAD_STYLE} />
                      ))}
                    </Row>
                  )}
                </For>
              </Column>
            </Show>
          </Column>
        </PlumeScrollView>
      </Column>

      <SubDialogs
        kind={dialogKind}
        copy={copy}
        busy={busy}
        errMsg={dialogErr}
        saveName={saveName}
        setSaveName={setSaveName}
        importText={importText}
        setImportText={setImportText}
        deleteTarget={deleteTarget}
        onClose={() => {
          setDialogKind("none")
          setDialogErr("")
        }}
        onConfirmSave={() => { void handleConfirmSave() }}
        onConfirmImport={() => { void handleConfirmImport() }}
        onConfirmDelete={() => { void handleConfirmDelete() }}
      />
    </Box>
  )
}
