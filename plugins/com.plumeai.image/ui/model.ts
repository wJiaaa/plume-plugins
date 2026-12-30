import type { ImageCardCopy } from "./i18n"
import type {
  CardContextWire,
  CardDetailsWire,
  CardErrorInfo,
  CardPhase,
  CardProgressPayload,
  CardRunningInfo,
  CardShot,
  CardState,
  FlightState,
  RectBox,
} from "./types"

export const CARD_CANVAS_HEIGHT = 240
export const CARD_ESTIMATE_CEILING = 0.96
export const CARD_THUMB_MAX_SIDE = 800

export const ERROR_HINT_BILLING = "check-billing"
export const ERROR_HINT_KEY = "check-key"
export const ERROR_HINT_BLOCKED = "blocked"

export const IDLE_FLIGHT: FlightState = {
  phase: "",
  flightKey: "",
  mediaRef: "",
  fallbackRef: "",
  from: "",
  to: "",
  fromRadius: 0,
  toRadius: 0,
  zIndex: 75,
}

export function firstNonEmpty(...vals: Array<string | null | undefined>): string {
  for (const v of vals) {
    if (typeof v === "string") {
      const t = v.trim()
      if (t !== "") return t
    }
  }
  return ""
}

export function isSafeMediaRef(raw?: string | null): boolean {
  const s = (raw || "").trim()
  if (!s.startsWith("media://")) return false
  const rest = s.slice("media://".length)
  if (!rest || rest.startsWith("/") || rest.endsWith("/")) return false
  if (rest.includes("\\") || rest.includes(":")) return false
  for (let i = 0; i < rest.length; i++) {
    const code = rest.charCodeAt(i)
    if (code < 0x20 || code === 0x7f) return false
  }
  const segs = rest.split("/")
  if (segs.length < 2) return false
  for (const seg of segs) {
    if (!seg || seg === "." || seg === "..") return false
  }
  return true
}

export function fallbackFilename(mediaRef?: string): string {
  const clean = (mediaRef || "").trim().replace(/^media:\/\//, "").replace(/\\/g, "/")
  const idx = clean.lastIndexOf("/")
  const base = idx >= 0 ? clean.slice(idx + 1) : clean
  if (!base || base === "." || base === "..") return "image.png"
  return base
}

export function shotTitle(shot: CardShot): string {
  const p = (shot.prompt || "").trim()
  if (p) return p
  const base = fallbackFilename(shot.mediaRef)
  return base || shot.id
}

export function isValidRect(r?: RectBox | null): r is RectBox {
  return Boolean(r && r.width > 0 && r.height > 0)
}

export function rectToJSON(r?: RectBox | null): string {
  if (!isValidRect(r)) return ""
  return JSON.stringify({ x: r.x, y: r.y, width: r.width, height: r.height })
}

function asObject(raw: unknown): Record<string, any> | null {
  if (raw && typeof raw === "object" && !Array.isArray(raw)) {
    return raw as Record<string, any>
  }
  if (typeof raw === "string") {
    const trimmed = raw.trim()
    if (trimmed.startsWith("{")) {
      try {
        const parsed = JSON.parse(trimmed)
        if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
          return parsed as Record<string, any>
        }
      } catch {
        return null
      }
    }
  }
  return null
}

function decodeDetails(raw: unknown): CardDetailsWire | null {
  const obj = asObject(raw)
  if (!obj) return null
  return obj as CardDetailsWire
}

function detailsHasContent(det: CardDetailsWire | null): boolean {
  if (!det) return false
  return Boolean(
    (Array.isArray(det.items) && det.items.length > 0) ||
      (Array.isArray(det.mediaRefs) && det.mediaRefs.length > 0) ||
      det.errorInfo ||
      firstNonEmpty(det.error, det.errorText, det.model, det.modelName),
  )
}

function displayModelOf(st: { modelName: string; model: string }): string {
  return firstNonEmpty(st.modelName, st.model)
}

function extractShots(st: CardState, det: CardDetailsWire): CardShot[] | null {
  if (Array.isArray(det.items) && det.items.length > 0) {
    const out: CardShot[] = []
    for (let i = 0; i < det.items.length; i++) {
      const item = det.items[i] || {}
      const mediaRef = firstNonEmpty(item.mediaRef, item.thumbRef)
      const thumbRef = firstNonEmpty(item.thumbRef, mediaRef)
      out.push({
        id: firstNonEmpty(item.id, `${firstNonEmpty(st.callId, "img")}-${i}`),
        sessionId: firstNonEmpty(item.sessionId, st.sessionId),
        toolCallId: firstNonEmpty(item.toolCallId, st.callId),
        prompt: firstNonEmpty(item.prompt, item.title, st.prompt),
        model: firstNonEmpty(item.modelName, item.model, displayModelOf(st)),
        aspectRatio: firstNonEmpty(item.aspectRatio, st.aspectRatio),
        mediaRef,
        thumbRef,
        mime: (item.mime || "").trim(),
        width: Math.max(0, Number(item.width) || 0),
        height: Math.max(0, Number(item.height) || 0),
        validMedia: isSafeMediaRef(mediaRef),
      })
    }
    return out
  }
  if (Array.isArray(det.mediaRefs) && det.mediaRefs.length > 0) {
    const out: CardShot[] = []
    for (let i = 0; i < det.mediaRefs.length; i++) {
      const mediaRef = (det.mediaRefs[i] || "").trim()
      out.push({
        id: `${firstNonEmpty(st.callId, "img")}-${i}`,
        sessionId: st.sessionId,
        toolCallId: st.callId,
        prompt: st.prompt,
        model: displayModelOf(st),
        aspectRatio: st.aspectRatio,
        mediaRef,
        thumbRef: mediaRef,
        mime: "",
        width: 0,
        height: 0,
        validMedia: isSafeMediaRef(mediaRef),
      })
    }
    return out
  }
  return null
}

function applyDetails(st: CardState, det: CardDetailsWire): void {
  st.model = firstNonEmpty(det.model, st.model)
  st.modelName = firstNonEmpty(det.modelName, st.modelName)
  st.prompt = firstNonEmpty(det.prompt, st.prompt)
  st.aspectRatio = firstNonEmpty(det.aspectRatio, st.aspectRatio)
  st.quality = firstNonEmpty(det.quality, st.quality)
  if (typeof det.requestedCount === "number" && det.requestedCount > 0) {
    st.requestedCount = det.requestedCount
  }
  const errMsg = firstNonEmpty(det.error, det.errorText)
  if (errMsg) {
    st.errorText = errMsg
  }
  if (det.errorInfo && typeof det.errorInfo === "object") {
    st.errorInfo = {
      hint: (det.errorInfo.hint || "").trim() || undefined,
      summary: (det.errorInfo.summary || "").trim(),
      detail: (det.errorInfo.detail || "").trim() || undefined,
      retryAfterMs: Number(det.errorInfo.retryAfterMs) || 0,
    }
  }
  const shots = extractShots(st, det)
  if (shots && shots.length > 0) {
    st.shots = shots
  }
}

export function parseInitialCardState(
  raw: unknown,
  fallbackSID: string,
  fallbackPane: string,
  fallbackCallId: string,
  mountedAtMs: number,
): CardState {
  const st: CardState = {
    rev: 0,
    callId: (fallbackCallId || "").trim(),
    sessionId: (fallbackSID || "").trim(),
    paneId: (fallbackPane || "").trim(),
    status: "",
    summary: "",
    result: "",
    partial: "",
    liveOutput: "",
    inputObj: null,
    done: false,
    isError: false,
    sessionDeleted: false,
    mountedAtMs,
    startedAtMs: 0,
    model: "",
    modelName: "",
    prompt: "",
    aspectRatio: "",
    quality: "",
    requestedCount: 0,
    errorText: "",
    errorInfo: null,
    liveOverride: null,
    shots: [],
  }

  const obj = asObject(raw) as CardContextWire | null
  if (!obj) return st

  st.callId = firstNonEmpty(obj.callId, st.callId)
  st.sessionId = firstNonEmpty(obj.sessionId, st.sessionId)
  st.paneId = firstNonEmpty(obj.paneId, st.paneId)
  st.status = (obj.status || "").trim()
  st.summary = (obj.summary || "").trim()
  st.result = (obj.result || "").trim()
  st.partial = typeof obj.partial === "string" ? obj.partial : ""
  st.liveOutput = typeof obj.liveOutput === "string" ? obj.liveOutput : ""

  const parsedInput = asObject(obj.input)
  if (parsedInput) st.inputObj = parsedInput

  if (typeof obj.startedAt === "number" && obj.startedAt > 0) {
    st.startedAtMs = obj.startedAt
  }
  if (typeof obj.done === "boolean") {
    st.done = obj.done
  }
  if (typeof obj.isError === "boolean") {
    st.isError = obj.isError
  }

  const lowStatus = st.status.toLowerCase()
  if (!st.done && lowStatus === "completed") {
    st.done = true
  }
  if (lowStatus === "error" || lowStatus === "denied") {
    st.isError = true
    st.done = true
  }

  const det = decodeDetails(obj.details)
  if (det) {
    applyDetails(st, det)
  } else {
    const flatDet = decodeDetails(obj)
    if (detailsHasContent(flatDet)) {
      applyDetails(st, flatDet!)
    }
  }

  if (st.shots.length > 0 && obj.done === undefined && obj.pending !== true) {
    st.done = true
  }
  if (st.errorInfo && obj.isError === undefined) {
    st.isError = true
    if (obj.done === undefined) st.done = true
  }
  return st
}

function cardMatchesSession(st: CardState, targetSID: string): boolean {
  if (!targetSID) return true
  if (st.sessionId === targetSID) return true
  for (const sh of st.shots) {
    if (sh.sessionId === targetSID) return true
  }
  return false
}

export function applyCardEvent(
  cur: CardState,
  surfaceId: string,
  topic: string,
  payload: unknown,
  nowMs: number,
): { state: CardState; changed: boolean } {
  const ev = asObject(payload) as CardContextWire | null
  if (!ev) return { state: cur, changed: false }

  const normTopic = (topic || "").trim().toLowerCase()
  if (
    normTopic === "host.session.deleted" ||
    ev.sessionDeleted === true ||
    ev.invalidated === true
  ) {
    const targetSID = firstNonEmpty(ev.deletedSessionId, ev.sessionId)
    if (cardMatchesSession(cur, targetSID)) {
      return {
        state: {
          ...cur,
          rev: cur.rev + 1,
          sessionDeleted: true,
          done: true,
          isError: true,
          shots: [],
        },
        changed: true,
      }
    }
    return { state: cur, changed: false }
  }

  if (normTopic !== "host.tool_card.updated") {
    return { state: cur, changed: false }
  }

  const incSurf = (ev.surfaceId || "").trim()
  if (incSurf && surfaceId && incSurf !== surfaceId.trim()) {
    return { state: cur, changed: false }
  }
  const incCall = (ev.callId || "").trim()
  if (incCall && cur.callId && incCall !== cur.callId) {
    return { state: cur, changed: false }
  }
  const incSID = (ev.sessionId || "").trim()
  if (incSID && cur.sessionId && incSID !== cur.sessionId) {
    return { state: cur, changed: false }
  }

  const next: CardState = {
    ...cur,
    rev: cur.rev + 1,
    callId: firstNonEmpty(ev.callId, cur.callId),
    sessionId: firstNonEmpty(ev.sessionId, cur.sessionId),
    paneId: firstNonEmpty(ev.paneId, cur.paneId),
    shots: cur.shots.slice(),
  }

  if (typeof ev.status === "string" && ev.status.trim() !== "") {
    next.status = ev.status.trim()
  }
  if (typeof ev.summary === "string" && ev.summary.trim() !== "") {
    next.summary = ev.summary.trim()
  }
  if (typeof ev.result === "string" && ev.result.trim() !== "") {
    next.result = ev.result.trim()
  }
  if (typeof ev.partial === "string" && ev.partial !== "") {
    next.partial = ev.partial
  }
  if (typeof ev.liveOutput === "string" && ev.liveOutput !== "") {
    next.liveOutput = ev.liveOutput
  }
  const parsedInput = asObject(ev.input)
  if (parsedInput) {
    next.inputObj = parsedInput
  }
  if (typeof ev.startedAt === "number" && ev.startedAt > 0) {
    next.startedAtMs = ev.startedAt
  }
  if (typeof ev.done === "boolean") {
    next.done = ev.done
  }
  if (typeof ev.isError === "boolean") {
    next.isError = ev.isError
    if (!ev.isError) {
      next.errorText = ""
      next.errorInfo = null
    }
  }

  if (ev.progress && typeof ev.progress === "object") {
    next.liveOverride = { ...ev.progress }
  } else if (ev.stage || ev.retry) {
    next.liveOverride = {
      stage: ev.stage,
      model: ev.model,
      modelName: ev.modelName,
      aspectRatio: ev.aspectRatio,
      quality: ev.quality,
      count: ev.count,
      edit: ev.edit,
      startedAt: ev.startedAt,
      shapeHint: ev.shapeHint,
      retry: ev.retry ?? null,
    }
  }

  const det = decodeDetails(ev.details)
  if (det) {
    applyDetails(next, det)
  } else {
    const flatDet = decodeDetails(ev)
    if (detailsHasContent(flatDet)) {
      applyDetails(next, flatDet!)
    }
  }

  const lowStatus = next.status.toLowerCase()
  if (lowStatus === "completed" || next.shots.length > 0) {
    if (ev.done === undefined && ev.pending !== true) {
      next.done = true
    }
  }
  if (lowStatus === "error" || lowStatus === "denied" || next.errorInfo !== null) {
    if (ev.isError === undefined) {
      next.isError = true
    }
    if (ev.done === undefined) {
      next.done = true
    }
  }
  if (next.mountedAtMs <= 0) {
    next.mountedAtMs = nowMs
  }
  return { state: next, changed: true }
}

export function cardPhaseOf(st: CardState): CardPhase {
  if (st.sessionDeleted) return "error"
  if (!st.done) return "generating"
  if (st.isError || st.shots.length === 0) return "error"
  return "completed"
}

export function lastProgressPayload(raw?: string): CardProgressPayload | null {
  if (!raw || !raw.trim()) return null
  const lines = raw.split("\n")
  for (let i = lines.length - 1; i >= 0; i--) {
    const line = lines[i].trim()
    if (!line || !line.startsWith("{")) continue
    try {
      const p = JSON.parse(line) as CardProgressPayload
      if (
        p &&
        typeof p === "object" &&
        (p.stage || (p.count && p.count > 0) || p.model || (p.startedAt && p.startedAt > 0) || p.retry)
      ) {
        return p
      }
    } catch {
      // ignore non-json lines
    }
  }
  return null
}

export function clampRatio(r: number): number {
  if (!Number.isFinite(r) || r <= 0) return 1.0
  return Math.min(3.0, Math.max(0.35, r))
}

export function parseAspectRatioText(raw?: string): number | null {
  const parts = (raw || "").trim().split(":")
  if (parts.length !== 2) return null
  const a = parseFloat(parts[0].trim())
  const b = parseFloat(parts[1].trim())
  if (!Number.isFinite(a) || !Number.isFinite(b) || a <= 0 || b <= 0) return null
  return a / b
}

export function parseRunningProgress(st: CardState): CardRunningInfo {
  const info: CardRunningInfo = {
    ratio: 1.0,
    count: 1,
    model: "",
    quality: "",
    edit: false,
    retrying: false,
    startedAtMs: st.startedAtMs > 0 ? st.startedAtMs : st.mountedAtMs,
  }
  let ratioStr = st.aspectRatio

  const prog =
    st.liveOverride ||
    lastProgressPayload(st.liveOutput) ||
    lastProgressPayload(st.partial)

  if (prog) {
    if (prog.aspectRatio) ratioStr = prog.aspectRatio
    if (typeof prog.count === "number" && prog.count > 0) {
      info.count = Math.min(4, Math.max(1, Math.round(prog.count)))
    }
    info.model = firstNonEmpty(prog.model, prog.modelName)
    info.quality = (prog.quality || "").trim()
    info.edit = Boolean(prog.edit)
    info.retrying = Boolean(prog.retry)
    if (typeof prog.startedAt === "number" && prog.startedAt > 0) {
      info.startedAtMs = prog.startedAt
    }
    if (typeof prog.shapeHint === "number" && prog.shapeHint > 0 && !ratioStr) {
      info.ratio = clampRatio(prog.shapeHint)
    }
  }

  const args = st.inputObj
  if (args) {
    if (!ratioStr && typeof args.aspect_ratio === "string") {
      ratioStr = args.aspect_ratio
    }
    if (info.count === 1 && typeof args.count === "number" && args.count > 0) {
      info.count = Math.min(4, Math.max(1, Math.round(args.count)))
    }
    if (!info.quality && typeof args.quality === "string") {
      info.quality = args.quality
    }
    if (!info.model && typeof args.model === "string") {
      info.model = args.model
    }
    if (
      !info.edit &&
      ((Array.isArray(args.images) && args.images.length > 0) ||
        (Array.isArray(args.references) && args.references.length > 0))
    ) {
      info.edit = true
    }
  }

  const parsedRatio = parseAspectRatioText(ratioStr)
  if (parsedRatio !== null) {
    info.ratio = clampRatio(parsedRatio)
  }
  return info
}

function baseEstimateMs(modelId: string): number {
  const id = (modelId || "").trim().toLowerCase()
  if (id.includes("gpt-image") || id.includes("chatgpt-image") || id.includes("dall-e")) {
    return 45_000
  }
  if (id.includes("pro-image") || id.includes("imagen-4.0-ultra") || id.includes("seedream")) {
    return 35_000
  }
  return 22_000
}

export function estimateExpectedMs(modelId: string, quality: string, count: number, edit: boolean): number {
  let detail = 1.0
  switch ((quality || "").trim().toLowerCase()) {
    case "max":
      detail = 2.6
      break
    case "high":
      detail = 1.5
      break
    case "low":
      detail = 0.8
      break
  }
  const n = Math.max(1, count)
  const editFactor = edit ? 1.15 : 1.0
  return baseEstimateMs(modelId) * detail * (1 + 0.12 * (n - 1)) * editFactor
}

export function estimateProgressAt(elapsedMs: number, expectedMs: number): number {
  if (elapsedMs <= 0 || expectedMs <= 0) return 0
  return CARD_ESTIMATE_CEILING * (1 - Math.exp((-elapsedMs * 2) / expectedMs))
}

export function stageLabelForProgress(copy: ImageCardCopy, progress: number): string {
  if (progress < 0.12) return copy.stageBrief
  if (progress < 0.38) return copy.stageDraft
  if (progress < 0.66) return copy.stageScene
  if (progress < 0.88) return copy.stageDetail
  return copy.stageFinish
}

export function formatRetrySpan(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) return ""
  if (ms < 60_000) {
    const secs = Math.max(1, Math.round(ms / 1000))
    return `${secs}s`
  }
  const minutes = Math.round(ms / 60_000)
  if (minutes < 60) {
    return `${minutes}m`
  }
  return `${Math.floor(minutes / 60)}h ${minutes % 60}m`
}

export function formatCompletedCaption(copy: ImageCardCopy, st: CardState): string {
  const missing = st.requestedCount - st.shots.length
  if (missing > 0) {
    return copy.partial(missing)
  }
  return ""
}

export function resolveErrorText(
  copy: ImageCardCopy,
  st: CardState,
): { title: string; note: string; detail: string } {
  if (st.sessionDeleted) {
    return { title: copy.loadFailed, note: "", detail: "" }
  }
  let title = copy.failedTitle
  let note = firstNonEmpty(st.errorText, st.result, st.summary)
  let detail = ""
  const model = displayModelOf(st)
  const info: CardErrorInfo | null = st.errorInfo
  if (info) {
    note = (info.summary || "").trim()
    detail = (info.detail || "").trim()
    switch (info.hint) {
      case ERROR_HINT_BILLING:
        title = copy.quotaSpent(model)
        note = info.retryAfterMs && info.retryAfterMs > 0 ? copy.resetsIn(formatRetrySpan(info.retryAfterMs)) : ""
        break
      case ERROR_HINT_KEY:
        title = copy.notAllowed(model)
        note = copy.notAllowedHint
        break
      case ERROR_HINT_BLOCKED:
        title = copy.refused
        note = copy.refusedHint
        break
    }
  }
  return { title, note, detail }
}

export function cardRowMaxWidth(reqWidth: number): number {
  if (Number.isFinite(reqWidth) && reqWidth > 0) {
    return Math.max(160, reqWidth)
  }
  return 560
}

export function cardCanvasDims(ratio: number, maxW: number): [number, number] {
  const r = ratio > 0 && Number.isFinite(ratio) ? ratio : 1.0
  const idealW = CARD_CANVAS_HEIGHT * r
  const w = Math.min(maxW, idealW)
  let h = CARD_CANVAS_HEIGHT
  if (w < idealW) {
    h = Math.max(120, w / r)
  }
  return [Math.round(w), Math.round(h)]
}

export function shotAspectRatio(shot: CardShot, fallback: number): number {
  if (shot.width > 0 && shot.height > 0) {
    return clampRatio(shot.width / shot.height)
  }
  const parsed = parseAspectRatioText(shot.aspectRatio)
  if (parsed !== null) {
    return clampRatio(parsed)
  }
  if (fallback > 0) {
    return clampRatio(fallback)
  }
  return 1.0
}
