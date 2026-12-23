import {
  Box,
  Row,
  Show,
  Text,
  createEffect,
  createMemo,
  createSignal,
  onCleanup,
} from "mygo/ui"
import { PlumeImageRef, PlumeKeyScope } from "mygo/go"
import { GlassIconButton } from "./LightboxGlassButton"
import type { GalleryCopy } from "./i18n"
import { GALLERY_TILE_THUMB, aspectOfItem, containStageBox } from "./layout"
import {
  LB_BACKDROP,
  LB_GLASS_BG,
  LB_GLASS_BORDER,
  LB_WHITE,
  type ThemeTokens,
} from "./theme"
import type { GalleryItem, RectBox } from "./types"

const LB_MIN_SCALE = 0.25
const LB_MAX_SCALE = 5.0

// PointerEventKind from mygo/ui: 1=Press, 2=Move, 3=Release, 4=Cancel
const POINTER_PRESS = 1
const POINTER_MOVE = 2
const POINTER_RELEASE = 3
const POINTER_CANCEL = 4

const FALLBACK_ITEM: GalleryItem = {
  id: "",
  objectId: "",
  mediaRef: "",
  kind: "generated",
  familySize: 1,
}

export function GalleryLightbox(props: {
  item: () => GalleryItem
  shownList: () => GalleryItem[]
  availWidth: () => number
  availHeight: () => number
  surfaceOrigin?: () => RectBox
  hideImage: () => boolean
  copy: () => GalleryCopy
  theme: () => ThemeTokens
  onClose: (currentRect: RectBox) => void
  onStep: (delta: number) => void
  onAnnotate: (item: GalleryItem) => void
  onCopy: (item: GalleryItem) => Promise<boolean>
  onSaveAs: (item: GalleryItem) => void
}) {
  const [transformItemId, setTransformItemId] = createSignal("")
  const [rawScale, setRawScale] = createSignal(1.0)
  const [rawOffX, setRawOffX] = createSignal(0)
  const [rawOffY, setRawOffY] = createSignal(0)
  const [rawDragging, setRawDragging] = createSignal(false)
  const [copiedItemId, setCopiedItemId] = createSignal("")
  const [pctHovered, setPctHovered] = createSignal(false)

  let stageEl: any = null
  let imgWrapEl: any = null
  let dragActive = false
  let dragMoved = false
  let pressInImage = false
  let suppressNextClick = false
  let dragStartX = 0
  let dragStartY = 0
  let dragOrigX = 0
  let dragOrigY = 0
  let copyTimer: any = null
  let prevItemId = ""

  onCleanup(() => {
    if (copyTimer) clearTimeout(copyTimer)
  })

  const curItem = () => props.item() || FALLBACK_ITEM

  // Scope transform & copy feedback to curItem().id so switching items resets state
  // instantaneously without synchronous signal writes inside createEffect.
  const sameTransformItem = () => transformItemId() === curItem().id
  const scale = () => (sameTransformItem() ? rawScale() : 1.0)
  const offX = () => (sameTransformItem() ? rawOffX() : 0)
  const offY = () => (sameTransformItem() ? rawOffY() : 0)
  const dragging = () => (sameTransformItem() ? rawDragging() : false)
  const copied = () => copiedItemId() !== "" && copiedItemId() === curItem().id

  const resetTransform = () => {
    setTransformItemId(curItem().id)
    setRawScale(1.0)
    setRawOffX(0)
    setRawOffY(0)
    setRawDragging(false)
    dragActive = false
  }

  createEffect(() => {
    const id = curItem().id
    if (prevItemId && id !== prevItemId) {
      dragActive = false
      dragMoved = false
      if (copyTimer) {
        clearTimeout(copyTimer)
        copyTimer = null
      }
    }
    prevItemId = id
  })

  const stageSize = (): [number, number] => {
    const b: RectBox | null = stageEl?.bounds?.() || null
    if (b && b.width > 0 && b.height > 0) return [b.width, b.height]
    const origin = props.surfaceOrigin?.()
    if (origin && origin.width > 0 && origin.height > 0) return [origin.width, origin.height]
    return [Math.max(320, props.availWidth()), Math.max(240, props.availHeight())]
  }

  const baseBox = createMemo<[number, number]>(() => {
    const it = curItem()
    const spaceW = Math.max(120, props.availWidth() - 48)
    const spaceH = Math.max(120, props.availHeight() - 48)
    const aspect = aspectOfItem(it.width, it.height, it.aspectRatio)
    return containStageBox(spaceW, spaceH, aspect, it.width)
  })

  const fitScale = createMemo(() => {
    const natW = curItem().width || 0
    if (natW <= 0) return 1
    const [bw] = baseBox()
    return bw > 0 ? bw / natW : 1
  })

  const displayDims = createMemo<[number, number]>(() => {
    const [bw, bh] = baseBox()
    const sc = scale()
    return [bw * sc, bh * sc]
  })

  const isTransformed = createMemo(
    () => Math.abs(scale() - 1) > 0.01 || Math.abs(offX()) > 1 || Math.abs(offY()) > 1,
  )

  const localImageRect = (): RectBox => {
    const [sw, sh] = stageSize()
    const [w, h] = displayDims()
    return {
      x: (sw - w) / 2 + offX(),
      y: (sh - h) / 2 + offY(),
      width: w,
      height: h,
    }
  }

  const isPointInImage = (px: number, py: number): boolean => {
    const r = localImageRect()
    return r.width > 0 && r.height > 0 && px >= r.x && px <= r.x + r.width && py >= r.y && py <= r.y + r.height
  }

  // Returns window-absolute coordinates for PlumeImageFlight to match el.bounds() space.
  const currentRect = (): RectBox => {
    const [w, h] = displayDims()
    const stageBounds: RectBox | null = stageEl?.bounds?.() || null
    if (stageBounds && stageBounds.width > 0 && stageBounds.height > 0) {
      return {
        x: stageBounds.x + (stageBounds.width - w) / 2 + offX(),
        y: stageBounds.y + (stageBounds.height - h) / 2 + offY(),
        width: w,
        height: h,
      }
    }
    const wrapBounds: RectBox | null = imgWrapEl?.bounds?.() || null
    if (wrapBounds && wrapBounds.width > 0 && wrapBounds.height > 0) {
      return {
        x: wrapBounds.x + offX(),
        y: wrapBounds.y + offY(),
        width: wrapBounds.width,
        height: wrapBounds.height,
      }
    }
    const origin = props.surfaceOrigin?.()
    const ox = origin && origin.width > 0 ? origin.x : 0
    const oy = origin && origin.height > 0 ? origin.y : 0
    const sw = origin && origin.width > 0 ? origin.width : Math.max(320, props.availWidth())
    const sh = origin && origin.height > 0 ? origin.height : Math.max(240, props.availHeight())
    return {
      x: ox + (sw - w) / 2 + offX(),
      y: oy + (sh - h) / 2 + offY(),
      width: w,
      height: h,
    }
  }

  const applyScale = (next: number) => {
    const clamped = Math.max(LB_MIN_SCALE, Math.min(LB_MAX_SCALE, next))
    setTransformItemId(curItem().id)
    setRawScale(clamped)
    if (clamped <= 1.01) {
      setRawOffX(0)
      setRawOffY(0)
    }
  }

  const zoomIn = () => applyScale(scale() * 1.25)
  const zoomOut = () => applyScale(scale() / 1.25)

  const navPosition = createMemo(() => {
    const curId = curItem().id
    const list = props.shownList()
    const idx = list.findIndex((it) => it.id === curId)
    return { idx, total: list.length }
  })

  const handleCopy = async () => {
    const id = curItem().id
    const ok = await props.onCopy(curItem())
    if (ok) {
      setCopiedItemId(id)
      if (copyTimer) clearTimeout(copyTimer)
      copyTimer = setTimeout(() => {
        if (copiedItemId() === id) setCopiedItemId("")
      }, 1500)
    }
  }

  return (
    <Box
      key="gallery-lightbox"
      style={{
        position: "absolute",
        top: 0,
        left: 0,
        right: 0,
        bottom: 0,
        zIndex: 60,
        background: LB_BACKDROP,
      }}
    >
      <PlumeKeyScope
        key="gallery-lb-keys"
        keys="Escape,ArrowLeft,ArrowRight"
        focusable={true}
        onKey={(k: string) => {
          if (k === "Escape") {
            props.onClose(currentRect())
          } else if (k === "ArrowLeft") {
            props.onStep(-1)
          } else if (k === "ArrowRight") {
            props.onStep(1)
          }
        }}
        style={{ width: "fill", height: "fill" }}
      >
        <Box
          key="gallery-lb-root"
          style={{
            position: "relative",
            width: "fill",
            height: "fill",
            overflow: "clip",
          }}
        >
          <Box
            key="gallery-lb-stage"
            ref={(el: any) => {
              stageEl = el
            }}
            autoFocus
            focusable
            onScroll={(ev: { dy: number }) => {
              if (!ev || !ev.dy) return true
              const factor = Math.exp(-ev.dy * 0.0025)
              applyScale(scale() * factor)
              return true
            }}
            onPointer={(ev: { kind: number; x: number; y: number; button: number; clicks: number }) => {
              if (ev.kind === POINTER_PRESS && ev.button === 0) {
                const inImage = isPointInImage(ev.x, ev.y)
                pressInImage = inImage
                if (ev.clicks >= 2) {
                  // Double-click suppresses the trailing click event so resetting to 1x never closes the lightbox.
                  suppressNextClick = true
                  dragActive = false
                  dragMoved = false
                  setRawDragging(false)
                  if (inImage) {
                    if (isTransformed()) resetTransform()
                    else applyScale(2.0)
                  }
                  return
                }
                suppressNextClick = false
                dragMoved = false
                if (inImage && scale() > 1.01) {
                  dragActive = true
                  dragStartX = ev.x
                  dragStartY = ev.y
                  dragOrigX = offX()
                  dragOrigY = offY()
                  setTransformItemId(curItem().id)
                  setRawDragging(true)
                } else {
                  dragActive = false
                  setRawDragging(false)
                }
              } else if (ev.kind === POINTER_MOVE && dragActive) {
                const dx = ev.x - dragStartX
                const dy = ev.y - dragStartY
                if (Math.abs(dx) > 3 || Math.abs(dy) > 3) {
                  dragMoved = true
                  suppressNextClick = true
                }
                setTransformItemId(curItem().id)
                setRawOffX(dragOrigX + dx)
                setRawOffY(dragOrigY + dy)
              } else if (ev.kind === POINTER_RELEASE || ev.kind === POINTER_CANCEL) {
                if (dragActive) {
                  if (dragMoved) suppressNextClick = true
                  dragActive = false
                  setRawDragging(false)
                }
              }
            }}
            onClick={() => {
              if (suppressNextClick || dragMoved) {
                suppressNextClick = false
                dragMoved = false
                return
              }
              if (pressInImage) {
                pressInImage = false
                return
              }
              props.onClose(currentRect())
            }}
            style={{
              position: "absolute",
              top: 0,
              left: 0,
              right: 0,
              bottom: 0,
              align: "center",
              justify: "center",
              overflow: "clip",
              cursor: () => (scale() > 1.01 ? (dragging() ? "grabbing" : "grab") : "default"),
            }}
          >
            <Show when={() => !props.hideImage() && displayDims()[0] > 0 && displayDims()[1] > 0}>
              <Box
                key="gallery-lb-imgwrap"
                ref={(el: any) => {
                  imgWrapEl = el
                }}
                passThrough
                style={{
                  width: () => displayDims()[0],
                  height: () => displayDims()[1],
                  translate: () => [offX(), offY()],
                  overflow: "clip",
                }}
              >
                <PlumeImageRef
                  key="gallery-lb-img"
                  mediaRef={() => curItem().mediaRef}
                  maxSide={0}
                  fallbackRef={() => curItem().thumbRef || curItem().mediaRef}
                  fallbackMaxSide={GALLERY_TILE_THUMB}
                  width={() => displayDims()[0]}
                  height={() => displayDims()[1]}
                  fit="contain"
                  fallbackIcon="images"
                  fallbackIconSize={32}
                  style={{
                    borderWidth: 0,
                    background: "transparent",
                    radius: 0,
                  }}
                />
              </Box>
            </Show>
          </Box>

          {/* Top-right frosted glass toolbar: sibling above stage so padding/gap clicks never reach backdrop */}
          <Row
            key="gallery-lb-toolbar"
            onPointer={() => {}}
            onClick={() => {}}
            style={{
              position: "absolute",
              top: 16,
              right: 20,
              padding: 4,
              gap: 2,
              radius: 19,
              background: LB_GLASS_BG,
              borderWidth: 1,
              borderColor: LB_GLASS_BORDER,
              align: "center",
            }}
          >
            <GlassIconButton
              id="gallery-lb-annotate"
              icon={() => "pencil"}
              label={() => props.copy().lightboxAnnotate}
              tooltip={() => props.copy().lightboxAnnotate}
              onClick={() => props.onAnnotate(curItem())}
            />
            <GlassIconButton
              id="gallery-lb-copy"
              icon={() => (copied() ? "check" : "copy")}
              color={() => (copied() ? props.theme().ok : LB_WHITE)}
              label={() => (copied() ? props.copy().copied : props.copy().lightboxCopy)}
              tooltip={() => (copied() ? props.copy().copied : props.copy().lightboxCopy)}
              onClick={handleCopy}
            />
            <GlassIconButton
              id="gallery-lb-save"
              icon={() => "download"}
              label={() => props.copy().lightboxSaveAs}
              tooltip={() => props.copy().lightboxSaveAs}
              onClick={() => props.onSaveAs(curItem())}
            />
            <GlassIconButton
              id="gallery-lb-close"
              icon={() => "close"}
              label={() => props.copy().lightboxClose}
              tooltip={() => props.copy().lightboxClose}
              onClick={() => props.onClose(currentRect())}
            />
          </Row>

          {/* Bottom-left frosted glass zoom bar: - / real % / + / Fit */}
          <Row
            key="gallery-lb-zoombar"
            onPointer={() => {}}
            onClick={() => {}}
            style={{
              position: "absolute",
              left: 20,
              bottom: 20,
              paddingTop: 4,
              paddingRight: 6,
              paddingBottom: 4,
              paddingLeft: 6,
              gap: 2,
              radius: 19,
              background: LB_GLASS_BG,
              borderWidth: 1,
              borderColor: LB_GLASS_BORDER,
              align: "center",
            }}
          >
            <GlassIconButton
              id="gallery-lb-zoom-out"
              icon={() => "zoom-out"}
              label={() => props.copy().lightboxZoomOut}
              tooltip={() => props.copy().lightboxZoomOut}
              onClick={zoomOut}
            />
            <Box
              key="gallery-lb-zoom-pct"
              label={() => props.copy().lightboxZoomReset}
              tooltip={() => props.copy().lightboxZoomReset}
              onHover={(inH: boolean) => setPctHovered(inH)}
              onClick={resetTransform}
              style={{
                height: 28,
                paddingLeft: 8,
                paddingRight: 8,
                radius: 14,
                align: "center",
                justify: "center",
                cursor: "pointer",
                background: () => (pctHovered() ? "rgba(255,255,255,0.14)" : "transparent"),
              }}
            >
              <Text style={{ fontSize: 12, color: LB_WHITE, singleLine: true }}>
                {() => `${Math.max(1, Math.round(fitScale() * scale() * 100))}%`}
              </Text>
            </Box>
            <GlassIconButton
              id="gallery-lb-zoom-in"
              icon={() => "zoom-in"}
              label={() => props.copy().lightboxZoomIn}
              tooltip={() => props.copy().lightboxZoomIn}
              onClick={zoomIn}
            />
            <Show when={isTransformed}>
              <GlassIconButton
                id="gallery-lb-zoom-fit"
                icon={() => "maximize"}
                label={() => props.copy().lightboxZoomFit}
                tooltip={() => props.copy().lightboxZoomFit}
                onClick={resetTransform}
              />
            </Show>
          </Row>

          {/* Bottom-center step controls when > 1 item */}
          <Show when={() => navPosition().idx >= 0 && navPosition().total > 1}>
            <Row
              key="gallery-lb-nav-wrap"
              passThrough
              style={{
                position: "absolute",
                left: 0,
                right: 0,
                bottom: 20,
                justify: "center",
                align: "center",
              }}
            >
              <Row
                key="gallery-lb-nav"
                onPointer={() => {}}
                onClick={() => {}}
                style={{
                  paddingTop: 4,
                  paddingRight: 6,
                  paddingBottom: 4,
                  paddingLeft: 6,
                  gap: 4,
                  radius: 19,
                  background: LB_GLASS_BG,
                  borderWidth: 1,
                  borderColor: LB_GLASS_BORDER,
                  align: "center",
                }}
              >
                <GlassIconButton
                  id="gallery-lb-prev"
                  icon={() => "chevron-left"}
                  label={() => props.copy().previous}
                  tooltip={() => props.copy().previous}
                  onClick={() => props.onStep(-1)}
                />
                <Text style={{ fontSize: 12, color: LB_WHITE, paddingLeft: 4, paddingRight: 4, singleLine: true }}>
                  {() => `${navPosition().idx + 1} / ${navPosition().total}`}
                </Text>
                <GlassIconButton
                  id="gallery-lb-next"
                  icon={() => "chevron-right"}
                  label={() => props.copy().next}
                  tooltip={() => props.copy().next}
                  onClick={() => props.onStep(1)}
                />
              </Row>
            </Row>
          </Show>
        </Box>
      </PlumeKeyScope>
    </Box>
  )
}
