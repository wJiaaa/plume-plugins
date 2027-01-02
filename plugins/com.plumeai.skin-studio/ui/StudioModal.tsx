import {
  Box,
  Column,
  Row,
  Text,
  Spacer,
  Show,
  createSignal,
  createMemo,
} from "mygo/ui"
import {
  PlumeHost,
  PlumeIconButton,
  PlumePopover,
  PlumeSegmented,
  PlumeCallout,
  PlumeScrollView,
  useSignal,
  onEvent,
} from "mygo/go"
import {
  copyForLocale,
  type StudioSnapshot,
} from "./i18n"
import { BackdropSection } from "./BackdropSection"
import { SceneSection } from "./SceneSection"
import { SkinSection } from "./SkinSection"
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

function readPointerCursorSignal(): () => boolean {
  try {
    const [sig] = useSignal<boolean>("pointerCursor")
    return sig
  } catch {
    return () => true
  }
}

// 换肤工坊弹窗：布景、配色、背景图三页，一次只看一类；低频操作收进右上角「更多」。
export default function StudioModal() {
  PlumeHost.setModalStyle({ maxWidth: 632, maxHeight: 556, backdropStyle: "translucent" })

  const [hostLocale] = useSignal<string>("locale")
  const pointerCursor = readPointerCursorSignal()
  const cursor = () => (pointerCursor() ? "pointer" : "default")
  const [snap, setSnap] = createSignal<StudioSnapshot>(emptySnapshot)
  const [loaded, setLoaded] = createSignal(false)
  const [busy, setBusy] = createSignal(false)
  const [tab, setTab] = createSignal(0)
  const [moreOpen, setMoreOpen] = createSignal(false)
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

  const moreItems = () => {
    const items = [
      { id: "ai", title: copy().aiDesign, icon: "sparkles" },
      { id: "import", title: copy().importJson, icon: "clipboard-paste" },
    ]
    if (snap().hasActiveSkin) items.push({ id: "save", title: copy().saveCurrent, icon: "plus" })
    return JSON.stringify(items)
  }

  const handleMore = (id: string) => {
    setMoreOpen(false)
    if (id === "ai") {
      void runGestureAction("studio.aiDesign")
      return
    }
    setDialogErr("")
    setImportText("")
    setSaveName("")
    setDialogKind(id === "save" ? "save" : "import")
  }

  const handlePicked = (res: any) => {
    if (!res || res.status === "canceled") return
    if (res.status !== "ok" || !res.imageRef) {
      setErrMsg(String(res.error || "backdrop import failed"))
      return
    }
    void runGestureAction("studio.setBackdrop", { imageRef: String(res.imageRef) })
  }

  return (
    <Box style={{ width: "fill", height: "fill", background: "background", overflow: "clip" }}>
      <Column style={{ width: "fill", height: "fill" }}>
        <Row style={{ width: "fill", padding: [16, 16, 0, 24], gap: 4, align: "center" }}>
          <Text style={{ fontSize: 16, fontWeight: "semibold" }}>{() => copy().title}</Text>
          <Spacer />
          <PlumePopover
            key="studio-more"
            open={moreOpen}
            label={() => copy().more}
            placement="bottom"
            align="end"
            width={208}
            items={moreItems}
            style={{ noShrink: true }}
            onClose={() => setMoreOpen(false)}
            onSelect={handleMore}
          >
            <PlumeIconButton
              key="studio-more-btn"
              icon="more-horizontal"
              label={() => copy().more}
              tone="muted"
              size={28}
              iconSize={16}
              onClick={() => setMoreOpen(!moreOpen())}
            />
          </PlumePopover>
          <PlumeIconButton
            icon="close"
            label={() => copy().close}
            tone="muted"
            size={28}
            iconSize={16}
            onClick={() => PlumeHost.closeModal()}
          />
        </Row>
        <Row style={{ width: "fill", padding: [16, 24, 0, 24] }}>
          <PlumeSegmented
            key="studio-tabs"
            labels={() => copy().tabs}
            selected={tab}
            fillWidth={false}
            onChange={(idx: number) => setTab(idx)}
          />
        </Row>

        <PlumeScrollView key={() => `studio-page-${tab()}`} topInset={4} bottomInset={8} edgeFade>
          <Column style={{ width: "fill", padding: [16, 20, 24, 20], gap: 16 }}>
            <Show when={errMsg() !== ""}>
              <PlumeCallout tone="danger" icon="alert-circle" text={errMsg} />
            </Show>
            <Show when={loaded() && tab() === 0}>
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
            <Show when={loaded() && tab() === 1}>
              <SkinSection
                copy={copy}
                cursor={cursor}
                busy={busy}
                hasActiveSkin={() => snap().hasActiveSkin}
                skins={() => snap().skins || []}
                staticSkins={() => snap().staticSkins || []}
                onReset={() => { void runGestureAction("studio.resetSkin") }}
                onApply={(id) => { void runGestureAction("studio.applySkin", { id }) }}
                onSelectStatic={(id) => { void runGestureAction("studio.selectStaticSkin", { id }) }}
                onCopy={(id) => { void runCopy("studio.copySkin", id) }}
                onAskDelete={(sk) => askDelete("skin", sk)}
              />
            </Show>
            <Show when={loaded() && tab() === 2}>
              <Column style={{ width: "fill", padding: [0, 4] }}>
                <BackdropSection
                  copy={copy}
                  cursor={cursor}
                  backdrop={() => snap().backdrop}
                  skinHasBackdrop={() => snap().skinHasBackdrop}
                  grain={() => snap().grain}
                  busy={busy}
                  onPickResult={handlePicked}
                  onClear={() => { void runGestureAction("studio.setBackdrop", { clear: true }) }}
                  onUpdateBackdrop={(patch) => { void runGestureAction("studio.setBackdrop", patch) }}
                  onToggleGrain={(enabled) => { void runGestureAction("studio.setGrain", { enabled }) }}
                />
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
