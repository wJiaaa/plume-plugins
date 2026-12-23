import { PlumeHost } from "mygo/go"
import {
  IDLE_FLIGHT,
  estimateLightboxRectFor,
  estimateStageRectFor,
  fallbackFilename,
  isRectVisibleInViewport,
  isValidRect,
  rectToJSON,
  type FlightState,
} from "./layout"
import type { GalleryCopy } from "./i18n"
import type { ThemeTokens } from "./theme"
import {
  GALLERY_VIEW_CACHE_KEY,
  type GalleryActionResponse,
  type GalleryCategory,
  type GalleryDetailResponse,
  type GalleryItem,
  type GalleryListResponse,
  type GalleryViewCache,
  type MediaAnnotateResult,
  type PanelWidthResponse,
  type RectBox,
} from "./types"

export function loadGalleryCache(): GalleryViewCache | null {
  try {
    const raw = (PlumeHost as any).loadViewCache?.(GALLERY_VIEW_CACHE_KEY)
    return raw && typeof raw === "object" ? (raw as GalleryViewCache) : null
  } catch {
    return null
  }
}

export function saveGalleryCache(snapshot: GalleryViewCache): void {
  try {
    ;(PlumeHost as any).saveViewCache?.(GALLERY_VIEW_CACHE_KEY, snapshot)
  } catch {
    // non-fatal SWR cache
  }
}

export async function fetchGalleryPanelWidth(): Promise<number | null> {
  const res = (await PlumeHost.rpc("gallery.panel_width", { op: "get" })) as PanelWidthResponse
  if (res && typeof res.width === "number" && res.width >= 280) {
    return res.width
  }
  return null
}

export async function saveGalleryPanelWidth(width: number): Promise<number | null> {
  const res = (await PlumeHost.rpc("gallery.panel_width", {
    op: "set",
    width,
  })) as PanelWidthResponse
  if (res && typeof res.width === "number" && res.width >= 280) {
    return res.width
  }
  return null
}

export async function fetchGalleryDetail(item: GalleryItem): Promise<GalleryDetailResponse> {
  return (await PlumeHost.rpc("gallery.detail", {
    itemId: item.id,
    mediaRef: item.mediaRef,
  })) as GalleryDetailResponse
}

export async function fetchGalleryList(opts?: {
  kind?: GalleryCategory
  sessionId?: string
  query?: string
}): Promise<GalleryListResponse> {
  if (!opts) {
    return (await PlumeHost.rpc("gallery.list", {})) as GalleryListResponse
  }
  return (await PlumeHost.rpc("gallery.list", {
    kind: !opts.kind || opts.kind === "all" ? "" : opts.kind,
    sessionId: opts.sessionId || "",
    query: (opts.query || "").trim(),
  })) as GalleryListResponse
}

export async function invokeGalleryCopy(item: GalleryItem): Promise<GalleryActionResponse> {
  return (await PlumeHost.rpc("gallery.action", {
    action: "copy",
    itemId: item.id,
    mediaRef: item.mediaRef,
  })) as GalleryActionResponse
}

export async function invokeGallerySaveAs(item: GalleryItem): Promise<GalleryActionResponse> {
  return (await (PlumeHost as any).rpcWithGesture("gallery.action", {
    action: "save_as",
    itemId: item.id,
    mediaRef: item.mediaRef,
    filename: fallbackFilename(item.mediaRef),
  })) as GalleryActionResponse
}

export async function invokeGalleryReveal(item: GalleryItem): Promise<GalleryActionResponse> {
  return (await (PlumeHost as any).rpcWithGesture("gallery.action", {
    action: "reveal",
    itemId: item.id,
    mediaRef: item.mediaRef,
  })) as GalleryActionResponse
}

export async function invokeGalleryAttach(item: GalleryItem): Promise<GalleryActionResponse> {
  return (await (PlumeHost as any).rpcWithGesture("gallery.action", {
    action: "attach",
    itemId: item.id,
    mediaRef: item.mediaRef,
    sessionId: item.sessionId || "",
    openSession: true,
  })) as GalleryActionResponse
}

export async function invokeGalleryOpenSession(sessionId: string, item: GalleryItem): Promise<void> {
  await (PlumeHost as any).rpcWithGesture("gallery.action", {
    action: "open_session",
    itemId: item.id,
    mediaRef: item.mediaRef,
    sessionId,
  })
}

export async function invokeGalleryAnnotate(mediaRef: string): Promise<MediaAnnotateResult> {
  return (await (PlumeHost as any).annotateMedia(mediaRef)) as MediaAnnotateResult
}

export async function invokeGalleryEditSend(opts: {
  item: GalleryItem
  markedMediaRef: string
  sessionId: string
  text: string
}): Promise<GalleryActionResponse> {
  return (await (PlumeHost as any).rpcWithGesture("gallery.action", {
    action: "edit_send",
    itemId: opts.item.id,
    mediaRef: opts.item.mediaRef,
    extraMediaRef: opts.markedMediaRef,
    sessionId: opts.sessionId,
    text: opts.text,
    openSession: true,
  })) as GalleryActionResponse
}

export async function invokeGalleryDelete(item: GalleryItem): Promise<GalleryActionResponse> {
  return (await PlumeHost.rpc("gallery.action", {
    action: "delete",
    itemId: item.id,
    mediaRef: item.mediaRef,
  })) as GalleryActionResponse
}

export function buildFlightState(opts: {
  phase: "open" | "close"
  flightKey: string
  item: GalleryItem
  from: RectBox
  to: RectBox
  clip: RectBox | null
  fromRadius: number
  toRadius: number
  zIndex: number
  hiddenTileId: string
  hideDetailStage: boolean
  hideLightboxImg: boolean
  closeMode: "" | "detail" | "lightbox"
}): FlightState {
  return {
    phase: opts.phase,
    flightKey: opts.flightKey,
    mediaRef: opts.item.mediaRef,
    fallbackRef: opts.item.thumbRef || opts.item.mediaRef,
    from: rectToJSON(opts.from),
    to: rectToJSON(opts.to),
    clipViewport: rectToJSON(opts.clip),
    fromRadius: opts.fromRadius,
    toRadius: opts.toRadius,
    zIndex: opts.zIndex,
    hiddenTileId: opts.hiddenTileId,
    hideDetailStage: opts.hideDetailStage,
    hideLightboxImg: opts.hideLightboxImg,
    closeMode: opts.closeMode,
  }
}

export function computeDetailOpenFlight(opts: {
  item: GalleryItem
  tileEl: any
  albumEl: any
  origin: RectBox
  panelWidth: number
  theme: ThemeTokens
  reducedMotion: boolean
  seq: number
}): FlightState {
  if (opts.reducedMotion) return IDLE_FLIGHT
  const fromRect: RectBox | null = opts.tileEl?.bounds?.() || null
  const toRect = estimateStageRectFor(opts.item, opts.origin, opts.panelWidth)
  if (!isValidRect(fromRect) || !isValidRect(toRect)) return IDLE_FLIGHT
  return buildFlightState({
    phase: "open",
    flightKey: `detail-open-${opts.item.id}-${opts.seq}`,
    item: opts.item,
    from: fromRect,
    to: toRect,
    clip: opts.albumEl?.bounds?.() || null,
    fromRadius: opts.theme.radiusBtn,
    toRadius: opts.theme.radiusCard,
    zIndex: 55,
    hiddenTileId: opts.item.id,
    hideDetailStage: true,
    hideLightboxImg: false,
    closeMode: "",
  })
}

export function computeDetailCloseFlight(opts: {
  item: GalleryItem
  fromRect: RectBox
  tileEl: any
  albumEl: any
  theme: ThemeTokens
  reducedMotion: boolean
  seq: number
}): FlightState {
  if (opts.reducedMotion) return IDLE_FLIGHT
  const tileRect: RectBox | null = opts.tileEl?.bounds?.() || null
  const albumRect: RectBox | null = opts.albumEl?.bounds?.() || null
  if (!isValidRect(opts.fromRect) || !isRectVisibleInViewport(tileRect, albumRect) || !isValidRect(tileRect)) {
    return IDLE_FLIGHT
  }
  return buildFlightState({
    phase: "close",
    flightKey: `detail-close-${opts.item.id}-${opts.seq}`,
    item: opts.item,
    from: opts.fromRect,
    to: tileRect,
    clip: albumRect,
    fromRadius: opts.theme.radiusCard,
    toRadius: opts.theme.radiusBtn,
    zIndex: 55,
    hiddenTileId: opts.item.id,
    hideDetailStage: false,
    hideLightboxImg: false,
    closeMode: "detail",
  })
}

export function computeLightboxFlight(opts: {
  mode: "open" | "close"
  item: GalleryItem
  fromRect: RectBox
  toRect?: RectBox
  origin: RectBox
  albumEl: any
  theme: ThemeTokens
  reducedMotion: boolean
  seq: number
}): FlightState {
  if (opts.reducedMotion) return IDLE_FLIGHT
  const toRect = opts.toRect || estimateLightboxRectFor(opts.item, opts.origin)
  if (!isValidRect(opts.fromRect) || !isValidRect(toRect)) return IDLE_FLIGHT
  const isOpen = opts.mode === "open"
  return buildFlightState({
    phase: opts.mode,
    flightKey: `lb-${opts.mode}-${opts.item.id}-${opts.seq}`,
    item: opts.item,
    from: opts.fromRect,
    to: toRect,
    clip: opts.albumEl?.bounds?.() || null,
    fromRadius: isOpen ? opts.theme.radiusCard : 0,
    toRadius: isOpen ? 0 : opts.theme.radiusCard,
    zIndex: 75,
    hiddenTileId: "",
    hideDetailStage: true,
    hideLightboxImg: isOpen,
    closeMode: isOpen ? "" : "lightbox",
  })
}

export function createGalleryMediaActions(deps: {
  copy: () => GalleryCopy
  showNotice: (msg: string) => void
  setErrorText: (msg: string) => void
}) {
  return {
    copyImage: async (item: GalleryItem): Promise<boolean> => {
      deps.setErrorText("")
      try {
        const res = await invokeGalleryCopy(item)
        if (res?.ok) {
          deps.showNotice(res.message || deps.copy().statusCopied)
          return true
        }
        return false
      } catch (err: any) {
        deps.setErrorText(String(err?.message || err || "Copy failed"))
        return false
      }
    },
    saveAs: async (item: GalleryItem): Promise<void> => {
      deps.setErrorText("")
      try {
        const res = await invokeGallerySaveAs(item)
        if (res?.ok && res.status === "saved") {
          deps.showNotice(res.message || deps.copy().statusSaved)
        }
      } catch (err: any) {
        deps.setErrorText(String(err?.message || err || "Save failed"))
      }
    },
    reveal: async (item: GalleryItem): Promise<void> => {
      deps.setErrorText("")
      try {
        const res = await invokeGalleryReveal(item)
        if (res?.ok) deps.showNotice(res.message || deps.copy().statusRevealed)
      } catch (err: any) {
        deps.setErrorText(String(err?.message || err || "Reveal failed"))
      }
    },
    attach: async (item: GalleryItem): Promise<void> => {
      deps.setErrorText("")
      try {
        const res = await invokeGalleryAttach(item)
        if (res?.ok) deps.showNotice(res.message || deps.copy().statusAttached)
      } catch (err: any) {
        deps.setErrorText(String(err?.message || err || "Attach failed"))
      }
    },
    openSession: async (sessionId: string, item: GalleryItem): Promise<void> => {
      deps.setErrorText("")
      try {
        await invokeGalleryOpenSession(sessionId, item)
      } catch (err: any) {
        deps.setErrorText(String(err?.message || err || "Failed to open conversation"))
      }
    },
  }
}
