import {
  Box,
  Column,
  Row,
  Show,
  Spacer,
  Text,
  createEffect,
  createMemo,
  createSignal,
  onCleanup,
} from "mygo/ui"
import {
  PlumeHost,
  PlumeIconButton,
  PlumeImageRef,
  PlumeKeyScope,
  PlumeResizer,
  PlumeScrollView,
} from "mygo/go"
import { GalleryEditBar } from "./GalleryEditBar"
import { GalleryDetailSessionHeader, GalleryFactsSection } from "./GalleryFactsSection"
import { GalleryLineage } from "./GalleryLineage"
import type { GalleryCopy } from "./i18n"
import {
  GALLERY_PANEL_DEFAULT_W,
  GALLERY_PANEL_MIN_W,
  GALLERY_TILE_THUMB,
  aspectOfItem,
  containStageBox,
  maxPanelWidthFor,
} from "./layout"
import { inkTint, type ThemeTokens } from "./theme"
import type { GalleryDetailResponse, GalleryItem } from "./types"

const FALLBACK_ITEM: GalleryItem = {
  id: "",
  objectId: "",
  mediaRef: "",
  kind: "generated",
  familySize: 1,
}

export function GalleryDetail(props: {
  item: () => GalleryItem
  visitSeq: () => number
  detail: () => GalleryDetailResponse | null
  shownList: () => GalleryItem[]
  narrow: () => boolean
  availWidth: () => number
  availHeight: () => number
  panelWidth: () => number
  hideStage: () => boolean
  lightboxOpen: () => boolean
  confirmDeleteOpen: () => boolean
  editDraft: () => string
  markedMediaRef: () => string
  editSubmitting: () => boolean
  copy: () => GalleryCopy
  theme: () => ThemeTokens
  onStageRef: (el: any) => void
  onClose: () => void
  onStep: (delta: number) => void
  onSelectLineageItem: (item: GalleryItem) => void
  onOpenLightbox: () => void
  onPanelWidthPreview: (w: number) => void
  onPanelWidthCommit: (w: number) => void
  onOpenSession: (sessionId: string, item: GalleryItem) => void
  onCopyImage: (item: GalleryItem) => Promise<boolean>
  onSaveAs: (item: GalleryItem) => void
  onReveal: (item: GalleryItem) => void
  onAttach: (item: GalleryItem) => void
  onAskDelete: (item: GalleryItem) => void
  onDraftChange: (next: string) => void
  onAnnotate: (item: GalleryItem) => void
  onClearMarked: () => void
  onSubmitEdit: (item: GalleryItem, text: string) => void
}) {
  const [editFocused, setEditFocused] = createSignal(false)
  const [copiedPromptKey, setCopiedPromptKey] = createSignal("")
  const [copiedImageKey, setCopiedImageKey] = createSignal("")

  let promptTimer: any = null
  let imageTimer: any = null
  let keyScopeRefEl: any = null

  onCleanup(() => {
    if (promptTimer) clearTimeout(promptTimer)
    if (imageTimer) clearTimeout(imageTimer)
  })

  const activeItem = createMemo(() => {
    const base = props.item() || FALLBACK_ITEM
    const det = props.detail()
    if (det && det.item && base.id && det.item.id === base.id) return det.item
    return base
  })

  // Key transient copy checkmarks by active item + visit sequence so stepping resets them
  // immediately without synchronous signal writes inside createEffect.
  const activeVisitKey = () => `${activeItem().id}#${props.visitSeq()}`
  const copiedPrompt = () => copiedPromptKey() !== "" && copiedPromptKey() === activeVisitKey()
  const copiedImage = () => copiedImageKey() !== "" && copiedImageKey() === activeVisitKey()

  // Clear pending checkmark timers when switching items (no signal writes inside effect).
  let prevVisitKey = ""
  createEffect(() => {
    const key = activeVisitKey()
    if (prevVisitKey && key !== prevVisitKey) {
      if (promptTimer) {
        clearTimeout(promptTimer)
        promptTimer = null
      }
      if (imageTimer) {
        clearTimeout(imageTimer)
        imageTimer = null
      }
    }
    prevVisitKey = key
  })

  // Restore keyboard focus to detail key scope whenever lightbox or delete confirmation closes.
  let prevModalOpen = false
  createEffect(() => {
    const modalOpen = Boolean(props.lightboxOpen() || props.confirmDeleteOpen())
    if (prevModalOpen && !modalOpen && !editFocused()) {
      keyScopeRefEl?.focus?.()
    }
    prevModalOpen = modalOpen
  })

  const navPosition = createMemo(() => {
    const curId = activeItem().id
    const list = props.shownList()
    const idx = list.findIndex((it) => it.id === curId)
    return { idx, total: list.length }
  })

  const stageDims = createMemo<[number, number]>(() => {
    const it = activeItem()
    const availW = Math.max(320, props.availWidth())
    const availH = Math.max(240, props.availHeight())
    const isNarrow = props.narrow()
    const padX = isNarrow ? 16 : 40
    const estW = isNarrow ? availW : Math.max(0, availW - props.panelWidth())
    const estH = isNarrow
      ? Math.max(120, availH - Math.max(180, availH * 0.46) - 44 - 68)
      : Math.max(120, availH - 44 - 84)
    const aspect = aspectOfItem(it.width, it.height, it.aspectRatio)
    return containStageBox(Math.max(0, estW - 2 * padX), Math.max(0, estH - 24), aspect, it.width)
  })

  const lineageFamily = createMemo<GalleryItem[]>(() => {
    const det = props.detail()
    if (det && det.item.id === activeItem().id && det.family && det.family.length > 0) {
      return det.family
    }
    return [activeItem()]
  })

  const lineageNodes = createMemo(() => {
    const det = props.detail()
    if (det && det.item.id === activeItem().id && det.nodes) return det.nodes
    return [{ id: activeItem().id, row: 0 }]
  })

  const lineageLinks = createMemo(() => {
    const det = props.detail()
    if (det && det.item.id === activeItem().id && det.links) return det.links
    return []
  })

  const lineageLanes = createMemo(() => {
    const det = props.detail()
    if (det && det.item.id === activeItem().id) return det.lanes || 0
    return 0
  })

  const openSessionId = createMemo(() => {
    const det = props.detail()
    if (det && det.item.id === activeItem().id && det.openSessionId) return det.openSessionId
    return (activeItem().sessionId || "").trim()
  })

  const hasSession = createMemo(() => openSessionId().length > 0)

  const sessionTitleText = createMemo(() => {
    const direct = (activeItem().sessionTitle || "").trim()
    if (direct) return direct
    const det = props.detail()
    if (det && det.family) {
      for (const m of det.family) {
        if ((m.sessionTitle || "").trim()) return (m.sessionTitle || "").trim()
      }
    }
    return props.copy().untitled
  })

  const whenAndProjectText = createMemo(() => {
    const it = activeItem()
    const when = props.copy().formatWhen(it.createdAtUnix || 0)
    const proj = (it.projectName || "").trim()
    if (when && proj) return `${when} · ${proj}`
    return when || proj
  })

  const promptText = createMemo(() => (activeItem().prompt || "").trim())
  const revisedText = createMemo(() => {
    const rev = (activeItem().revisedPrompt || "").trim()
    if (!rev || rev === promptText()) return ""
    return rev
  })

  const handleCopyPrompt = async () => {
    const text = promptText() || revisedText()
    if (!text) return
    const key = activeVisitKey()
    try {
      await (PlumeHost as any).copyText(text)
      setCopiedPromptKey(key)
      if (promptTimer) clearTimeout(promptTimer)
      promptTimer = setTimeout(() => {
        if (copiedPromptKey() === key) setCopiedPromptKey("")
      }, 1500)
    } catch {
      // ignore
    }
  }

  const handleCopyImageClick = async () => {
    const key = activeVisitKey()
    const ok = await props.onCopyImage(activeItem())
    if (ok) {
      setCopiedImageKey(key)
      if (imageTimer) clearTimeout(imageTimer)
      imageTimer = setTimeout(() => {
        if (copiedImageKey() === key) setCopiedImageKey("")
      }, 1500)
    }
  }

  const handleKeyScope = (keyName: string) => {
    if (editFocused() || props.lightboxOpen() || props.confirmDeleteOpen()) return
    if (keyName === "Escape") {
      props.onClose()
    } else if (keyName === "ArrowLeft") {
      props.onStep(-1)
    } else if (keyName === "ArrowRight") {
      props.onStep(1)
    }
  }

  const renderMainPane = (isNarrow: boolean) => (
    <Column
      key="gallery-detail-main"
      style={
        isNarrow
          ? { grow: 1, minWidth: 0, minHeight: 0, width: "fill" }
          : { grow: 1, minWidth: 0, minHeight: 0, height: "fill" }
      }
    >
      <Row
        key="gallery-detail-bar"
        style={{
          width: "fill",
          height: 44,
          noShrink: true,
          paddingLeft: 14,
          paddingRight: 14,
          align: "center",
          gap: 4,
        }}
      >
        <PlumeIconButton
          key="gallery-detail-back"
          icon="arrow-left"
          size={28}
          iconSize={16}
          tone="muted"
          label={() => props.copy().closeDetail}
          onClick={props.onClose}
        />

        <Spacer />

        <Show when={() => navPosition().idx >= 0 && navPosition().total > 1}>
          <Row key="gallery-detail-steps" style={{ align: "center", gap: 4 }}>
            <Text
              style={{
                marginRight: 4,
                fontSize: 11.5,
                singleLine: true,
                color: () => props.theme().inkFaint,
              }}
            >
              {() => `${navPosition().idx + 1} / ${navPosition().total}`}
            </Text>
            <PlumeIconButton
              key="gallery-detail-prev"
              icon="chevron-left"
              size={28}
              iconSize={16}
              tone="muted"
              label={() => props.copy().previous}
              tooltip={() => props.copy().previous}
              onClick={() => props.onStep(-1)}
            />
            <PlumeIconButton
              key="gallery-detail-next"
              icon="chevron-right"
              size={28}
              iconSize={16}
              tone="muted"
              label={() => props.copy().next}
              tooltip={() => props.copy().next}
              onClick={() => props.onStep(1)}
            />
          </Row>
        </Show>
      </Row>

      <Box
        key="gallery-detail-stage"
        style={{
          grow: 1,
          width: "fill",
          minHeight: 0,
          align: "center",
          justify: "center",
        }}
      >
        <Show when={() => stageDims()[0] > 0 && stageDims()[1] > 0}>
          <Box
            key="gallery-stage-frame"
            ref={(el: any) => props.onStageRef(el)}
            label={() => props.copy().zoom}
            tooltip={() => props.copy().zoom}
            onClick={props.onOpenLightbox}
            style={{
              position: "relative",
              width: () => stageDims()[0],
              height: () => stageDims()[1],
              radius: () => props.theme().radiusCard,
              overflow: "clip",
              cursor: "pointer",
              background: () => (props.hideStage() ? "transparent" : props.theme().card),
              opacity: () => (props.hideStage() ? 0 : 1),
            }}
          >
            <PlumeImageRef
              key="gallery-stage-img"
              mediaRef={() => activeItem().mediaRef}
              maxSide={0}
              fallbackRef={() => activeItem().thumbRef || activeItem().mediaRef}
              fallbackMaxSide={GALLERY_TILE_THUMB}
              width={() => stageDims()[0]}
              height={() => stageDims()[1]}
              fit="contain"
              fallbackIcon="images"
              fallbackIconSize={28}
              style={() => ({
                borderWidth: 0,
                background: "transparent",
                radius: props.theme().radiusCard,
              })}
            />
            <Box
              key="gallery-stage-border"
              passThrough
              style={{
                position: "absolute",
                top: 0,
                left: 0,
                right: 0,
                bottom: 0,
                radius: () => props.theme().radiusCard,
                borderWidth: 1,
                borderColor: () => inkTint(props.theme(), 0.08, 0.12),
              }}
            />
          </Box>
        </Show>
      </Box>

      <Column
        key="gallery-edit-row"
        style={{
          width: "fill",
          align: "center",
          noShrink: true,
          paddingTop: () => (props.narrow() ? 10 : 16),
          paddingRight: () => (props.narrow() ? 12 : 32),
          paddingBottom: () => (props.narrow() ? 12 : 24),
          paddingLeft: () => (props.narrow() ? 12 : 32),
        }}
      >
        <GalleryEditBar
          draft={props.editDraft}
          markedMediaRef={props.markedMediaRef}
          submitting={props.editSubmitting}
          copy={props.copy}
          theme={props.theme}
          onDraftChange={props.onDraftChange}
          onFocusChange={setEditFocused}
          onAnnotate={() => props.onAnnotate(activeItem())}
          onClearMarked={props.onClearMarked}
          onSubmit={(words) => props.onSubmitEdit(activeItem(), words)}
          onEscape={() => {
            setEditFocused(false)
            keyScopeRefEl?.focus?.()
          }}
        />
      </Column>
    </Column>
  )

  const renderInfoPanel = (isNarrow: boolean) => (
    <Column
      key="gallery-detail-panel"
      style={
        isNarrow
          ? {
              position: "relative",
              noShrink: true,
              width: "fill",
              maxHeight: () => Math.max(180, Math.round(props.availHeight() * 0.46)),
              background: () => props.theme().shell,
              borderColor: () => props.theme().lineSoft,
              borderWidth: [1, 0, 0, 0],
            }
          : {
              position: "relative",
              noShrink: true,
              width: () => props.panelWidth(),
              height: "fill",
              background: () => props.theme().shell,
              borderColor: () => props.theme().lineSoft,
              borderWidth: [0, 0, 0, 1],
            }
      }
    >
      <Show when={!isNarrow}>
        <PlumeResizer
          key="gallery-panel-resizer"
          axis="horizontal"
          edge="left"
          invert={true}
          value={props.panelWidth()}
          min={GALLERY_PANEL_MIN_W}
          max={() => maxPanelWidthFor(props.availWidth())}
          defaultSize={GALLERY_PANEL_DEFAULT_W}
          label={() => props.copy().resizePanel}
          onChange={props.onPanelWidthPreview}
          onCommit={props.onPanelWidthCommit}
        />
      </Show>

      <PlumeScrollView
        key="gallery-detail-scroll"
        topInset={4}
        bottomInset={4}
        style={{ width: "fill", height: "fill" }}
      >
        <Column
          key="gallery-detail-panel-content"
          style={{
            width: "fill",
            paddingTop: 16,
            paddingRight: 20,
            paddingBottom: 32,
            paddingLeft: 20,
            gap: 28,
          }}
        >
          {/* Section 1: Session & Actions */}
          <GalleryDetailSessionHeader
            sessionTitle={sessionTitleText}
            whenAndProject={whenAndProjectText}
            hasSession={hasSession}
            copiedImage={copiedImage}
            copy={props.copy}
            theme={props.theme}
            onOpenSession={() => {
              if (hasSession()) props.onOpenSession(openSessionId(), activeItem())
            }}
            onCopyImage={() => void handleCopyImageClick()}
            onSaveAs={() => props.onSaveAs(activeItem())}
            onReveal={() => props.onReveal(activeItem())}
            onAttach={() => props.onAttach(activeItem())}
            onAskDelete={() => props.onAskDelete(activeItem())}
          />

          {/* Section 2: Derivative Lineage */}
          <GalleryLineage
            currentId={() => activeItem().id}
            family={lineageFamily}
            nodes={lineageNodes}
            links={lineageLinks}
            lanes={lineageLanes}
            copy={props.copy}
            theme={props.theme}
            onSelect={props.onSelectLineageItem}
          />

          {/* Section 3 & 4: Prompt & Parameters Fact Table */}
          <GalleryFactsSection
            item={activeItem}
            copiedPrompt={copiedPrompt}
            copy={props.copy}
            theme={props.theme}
            onCopyPrompt={() => void handleCopyPrompt()}
          />
        </Column>
      </PlumeScrollView>
    </Column>
  )

  return (
    <Box
      key="gallery-detail"
      onClick={() => {}}
      onScroll={() => true}
      style={{
        position: "absolute",
        top: 0,
        left: 0,
        right: 0,
        bottom: 0,
        zIndex: 30,
        background: () => props.theme().shell,
      }}
    >
      <PlumeKeyScope
        key="gallery-detail-keys"
        keys="Escape,ArrowLeft,ArrowRight"
        focusable={true}
        disabled={() => editFocused() || props.lightboxOpen() || props.confirmDeleteOpen()}
        onKey={handleKeyScope}
        style={{ width: "fill", height: "fill" }}
      >
        <Box
          ref={(el: any) => {
            keyScopeRefEl = el
          }}
          autoFocus
          focusable
          style={{ width: "fill", height: "fill" }}
        >
          <Show
            when={props.narrow()}
            fallback={
              <Row
                key="gallery-detail-layout-wide"
                style={{ width: "fill", height: "fill", align: "stretch" }}
              >
                {renderMainPane(false)}
                {renderInfoPanel(false)}
              </Row>
            }
          >
            <Column
              key="gallery-detail-layout-narrow"
              style={{ width: "fill", height: "fill", align: "stretch" }}
            >
              {renderMainPane(true)}
              {renderInfoPanel(true)}
            </Column>
          </Show>
        </Box>
      </PlumeKeyScope>
    </Box>
  )
}
