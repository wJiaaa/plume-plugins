import type { GalleryCopy } from "./i18n"
import type { GalleryCategory, GalleryItem, RectBox, SessionOption } from "./types"

export const GALLERY_NARROW_BREAKPOINT = 760
export const GALLERY_MAX_CONTENT_WIDTH = 1320
export const GALLERY_GRID_GAP = 8
export const GALLERY_TARGET_WIDE = 220
export const GALLERY_TARGET_NARROW = 150
export const GALLERY_TILE_THUMB = 800
export const GALLERY_PANEL_DEFAULT_W = 340
export const GALLERY_PANEL_MIN_W = 280
export const GALLERY_PANEL_MAX_W = 520

export const LINEAGE_ROW_H = 64
export const LINEAGE_THUMB = 44
export const LINEAGE_THUMB_PX = 128
export const LINEAGE_TOP = (LINEAGE_ROW_H - LINEAGE_THUMB) / 2
export const LINEAGE_CLEAR = 4
export const LINEAGE_RADIUS = 5
export const LINEAGE_LANE = 9
export const LINEAGE_FIRST = 11
export const LINEAGE_INSET = 6

const MIN_TILE_ASPECT = 0.25
const MAX_TILE_ASPECT = 4.0

export interface PlacedTile {
  index: number
  width: number
  height: number
}

export interface PlacedRow {
  tiles: PlacedTile[]
  height: number
}

export interface DaySection {
  key: string
  day: Date
  items: GalleryItem[]
}

export function parseAspectRatioText(raw?: string): number | null {
  const s = (raw || "").trim()
  const parts = s.split(":")
  if (parts.length !== 2) return null
  const w = parseFloat(parts[0].trim())
  const h = parseFloat(parts[1].trim())
  if (!Number.isFinite(w) || !Number.isFinite(h) || w <= 0 || h <= 0) return null
  return w / h
}

export function aspectOfItem(width?: number, height?: number, aspectRatio?: string): number {
  let ratio = 1.0
  if (width && width > 0 && height && height > 0) {
    ratio = width / height
  } else {
    const parsed = parseAspectRatioText(aspectRatio)
    if (parsed !== null) {
      ratio = parsed
    }
  }
  if (ratio < MIN_TILE_ASPECT) return MIN_TILE_ASPECT
  if (ratio > MAX_TILE_ASPECT) return MAX_TILE_ASPECT
  return ratio
}

// justifyRows matches legacy gallery_grid.go 1:1: non-last rows fill column width
// cleanly; last row stops at min(target, fit) and stays left-aligned without stretching.
export function justifyRows(aspects: number[], width: number, target: number, gap: number): PlacedRow[] {
  if (width <= 0 || target <= 0 || aspects.length === 0) return []
  const safeAspect = (i: number): number => {
    const a = aspects[i]
    if (!Number.isFinite(a) || a <= 0) return 1.0
    return a
  }
  const fit = (from: number, to: number): number => {
    let sum = 0
    for (let i = from; i < to; i++) {
      sum += safeAspect(i)
    }
    if (sum <= 0) return target
    return Math.max(24, (width - gap * (to - from - 1)) / sum)
  }

  const rows: PlacedRow[] = []
  const closeRow = (from: number, to: number, height: number) => {
    const tiles: PlacedTile[] = []
    for (let i = from; i < to; i++) {
      tiles.push({
        index: i,
        width: safeAspect(i) * height,
        height,
      })
    }
    rows.push({ tiles, height })
  }

  let start = 0
  while (start < aspects.length) {
    let end = start + 1
    while (end < aspects.length && fit(start, end + 1) >= target) {
      end++
    }
    if (end === aspects.length) {
      const h = Math.min(target, fit(start, end))
      closeRow(start, end, h)
      break
    }
    const without = fit(start, end)
    const withNext = fit(start, end + 1)
    if (Math.abs(withNext - target) < Math.abs(without - target)) {
      end++
    }
    closeRow(start, end, fit(start, end))
    start = end
  }
  return rows
}

export function groupByLocalDay(items: GalleryItem[]): DaySection[] {
  if (items.length === 0) return []
  const sections: DaySection[] = []
  const index = new Map<string, number>()

  for (const item of items) {
    const ms = item.createdAtUnix && item.createdAtUnix > 0 ? item.createdAtUnix * 1000 : 0
    const d = new Date(ms)
    const y = d.getFullYear()
    const m = d.getMonth()
    const day = d.getDate()
    const key = `${y}-${m + 1 < 10 ? "0" : ""}${m + 1}-${day < 10 ? "0" : ""}${day}`
    let pos = index.get(key)
    if (pos === undefined) {
      pos = sections.length
      index.set(key, pos)
      sections.push({
        key,
        day: new Date(y, m, day),
        items: [],
      })
    }
    sections[pos].items.push(item)
  }

  sections.sort((a, b) => b.day.getTime() - a.day.getTime())
  return sections
}

export function containStageBox(
  spaceW: number,
  spaceH: number,
  aspect: number,
  naturalW?: number,
): [number, number] {
  if (spaceW <= 0 || spaceH <= 0) return [0, 0]
  const safeAspect = aspect > 0 && Number.isFinite(aspect) ? aspect : 1
  let w = Math.min(spaceW, spaceH * safeAspect)
  if (naturalW && naturalW > 0) {
    w = Math.min(w, naturalW)
  }
  w = Math.max(0, w)
  return [w, w / safeAspect]
}

export function maxPanelWidthFor(availW: number): number {
  if (availW <= 0) return GALLERY_PANEL_MAX_W
  return Math.min(GALLERY_PANEL_MAX_W, Math.max(GALLERY_PANEL_MIN_W, Math.round(availW * 0.48)))
}

export function clampPanelWidth(w: number, availW: number): number {
  const maxW = maxPanelWidthFor(availW)
  if (!Number.isFinite(w) || w <= 0) return Math.min(GALLERY_PANEL_DEFAULT_W, maxW)
  return Math.round(Math.min(maxW, Math.max(GALLERY_PANEL_MIN_W, w)))
}

export function itemDisplayWords(item: GalleryItem): string {
  const t = (item.title || "").trim()
  if (t) return t
  return (item.prompt || "").trim()
}

export function fallbackFilename(mediaRef?: string): string {
  const clean = (mediaRef || "").trim().replace(/^media:\/\//, "").replace(/\\/g, "/")
  const idx = clean.lastIndexOf("/")
  const base = idx >= 0 ? clean.slice(idx + 1) : clean
  if (!base || base === "." || base === "..") return "image.png"
  return base
}

export function formatDurationMs(ms?: number): string {
  if (!ms || ms <= 0) return ""
  return `${(ms / 1000).toFixed(1)}s`
}

export function matchesGalleryFilter(
  item: GalleryItem,
  category: GalleryCategory,
  sessionId: string,
  query: string,
): boolean {
  const kind = (item.kind || "generated").trim().toLowerCase()
  if (kind === "reference") return false
  if (category !== "all" && kind !== category) return false
  if (sessionId && (item.sessionId || "").trim() !== sessionId) return false
  const needle = (query || "").trim().toLowerCase()
  if (!needle) return true
  const haystack = [
    item.title || "",
    item.prompt || "",
    item.revisedPrompt || "",
    item.model || "",
    item.modelName || "",
    item.sessionTitle || "",
    item.projectName || "",
    item.source || "",
  ]
    .join("\n")
    .toLowerCase()
  const words = needle.split(/\s+/).filter(Boolean)
  for (const w of words) {
    if (!haystack.includes(w)) return false
  }
  return true
}

const KNOWN_EXTRA_KEYS = new Set([
  "revisedPrompt",
  "quality",
  "durationMs",
  "batchCount",
  "modelName",
  "projectName",
])

export interface ExtraEntry {
  key: string
  value: string
}

export function extractUnknownExtraEntries(item: GalleryItem): ExtraEntry[] {
  const raw = item.extra
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return []
  const keys = Object.keys(raw).filter((k) => !KNOWN_EXTRA_KEYS.has(k)).sort()
  const out: ExtraEntry[] = []
  for (const k of keys) {
    const v = (raw as Record<string, unknown>)[k]
    if (v === null || v === undefined || v === "") continue
    let text = ""
    if (typeof v === "string" || typeof v === "number" || typeof v === "boolean") {
      text = String(v)
    } else {
      try {
        text = JSON.stringify(v)
      } catch {
        continue
      }
    }
    if (text.length > 80) {
      text = text.slice(0, 79) + "…"
    }
    out.push({ key: k, value: text })
  }
  return out
}

export function isValidRect(r?: RectBox | null): r is RectBox {
  return Boolean(r && r.width > 0 && r.height > 0)
}

export function isRectVisibleInViewport(rect: RectBox | null | undefined, viewport: RectBox | null | undefined): boolean {
  if (!isValidRect(rect)) return false
  if (!isValidRect(viewport)) return true
  if (rect.x + rect.width <= viewport.x) return false
  if (rect.x >= viewport.x + viewport.width) return false
  if (rect.y + rect.height <= viewport.y) return false
  if (rect.y >= viewport.y + viewport.height) return false
  return true
}

export function rectToJSON(r: RectBox | null | undefined): string {
  if (!isValidRect(r)) return ""
  return JSON.stringify({ x: r.x, y: r.y, width: r.width, height: r.height })
}

export interface FlightState {
  phase: "" | "open" | "close"
  flightKey: string
  mediaRef: string
  fallbackRef: string
  from: string
  to: string
  clipViewport: string
  fromRadius: number
  toRadius: number
  zIndex: number
  hiddenTileId: string
  hideDetailStage: boolean
  hideLightboxImg: boolean
  closeMode: "" | "detail" | "lightbox"
}

export const IDLE_FLIGHT: FlightState = {
  phase: "",
  flightKey: "",
  mediaRef: "",
  fallbackRef: "",
  from: "",
  to: "",
  clipViewport: "",
  fromRadius: 0,
  toRadius: 0,
  zIndex: 50,
  hiddenTileId: "",
  hideDetailStage: false,
  hideLightboxImg: false,
  closeMode: "",
}

export function estimateStageRectFor(
  item: GalleryItem,
  origin: RectBox,
  panelW: number,
): RectBox {
  const avW = origin.width
  const avH = origin.height
  const isNarrow = avW < GALLERY_NARROW_BREAKPOINT
  const padX = isNarrow ? 16 : 40
  const curPanelW = clampPanelWidth(panelW, avW)
  const mainW = isNarrow ? avW : Math.max(0, avW - curPanelW)
  const stageH = isNarrow
    ? Math.max(120, avH - Math.max(180, avH * 0.46) - 44 - 68)
    : Math.max(120, avH - 44 - 84)
  const [bw, bh] = containStageBox(
    Math.max(0, mainW - 2 * padX),
    Math.max(0, stageH - 24),
    aspectOfItem(item.width, item.height, item.aspectRatio),
    item.width,
  )
  return {
    x: origin.x + (mainW - bw) / 2,
    y: origin.y + 44 + (stageH - bh) / 2,
    width: bw,
    height: bh,
  }
}

export function estimateLightboxRectFor(item: GalleryItem, origin: RectBox): RectBox {
  const avW = origin.width
  const avH = origin.height
  const [bw, bh] = containStageBox(
    Math.max(120, avW - 48),
    Math.max(120, avH - 48),
    aspectOfItem(item.width, item.height, item.aspectRatio),
    item.width,
  )
  return {
    x: origin.x + (avW - bw) / 2,
    y: origin.y + (avH - bh) / 2,
    width: bw,
    height: bh,
  }
}

export function buildFilterChips(
  cp: GalleryCopy,
  c: Record<string, number>,
): Array<{ id: GalleryCategory; label: string; count: number }> {
  return [
    { id: "all", label: cp.filterAll, count: c.all || 0 },
    { id: "generated", label: cp.filterGenerated, count: c.generated || 0 },
    { id: "annotated", label: cp.filterAnnotated, count: c.annotated || 0 },
    { id: "screenshot", label: cp.filterScreenshot, count: c.screenshot || 0 },
  ]
}

export function buildSessionOptionsJSON(sessions: SessionOption[], cp: GalleryCopy): string {
  const opts = [{ id: "", label: cp.allSessions }]
  for (const s of sessions) {
    const title = (s.title || "").trim() || cp.untitled
    opts.push({ id: s.id, label: `${title} (${s.count})` })
  }
  return JSON.stringify(opts)
}

export function lookupGalleryItem(
  id: string,
  detailItem: GalleryItem | null | undefined,
  family: GalleryItem[] | undefined,
  allItems: GalleryItem[],
  serverFiltered: GalleryItem[] | null,
): GalleryItem | null {
  const target = (id || "").trim()
  if (!target) return null
  if (detailItem && (detailItem.id === target || detailItem.mediaRef === target)) return detailItem
  for (const m of family || []) {
    if (m.id === target || m.mediaRef === target) return m
  }
  for (const it of allItems) {
    if (it.id === target || it.mediaRef === target) return it
  }
  for (const it of serverFiltered || []) {
    if (it.id === target || it.mediaRef === target) return it
  }
  return null
}
