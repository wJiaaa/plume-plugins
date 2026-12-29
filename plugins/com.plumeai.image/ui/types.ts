export type CardPhase = "generating" | "completed" | "error"

export interface CardRetryInfo {
  attempt: number
  delayMs: number
  reason?: string
}

export interface CardErrorInfo {
  hint?: string
  summary: string
  detail?: string
  retryAfterMs?: number
}

export interface CardProgressPayload {
  stage?: string
  model?: string
  modelName?: string
  aspectRatio?: string
  quality?: string
  count?: number
  edit?: boolean
  startedAt?: number
  shapeHint?: number
  retry?: CardRetryInfo | null
  prompt?: string
}

export interface CardShotWire {
  id?: string
  kind?: string
  sessionId?: string
  toolCallId?: string
  prompt?: string
  title?: string
  model?: string
  modelName?: string
  aspectRatio?: string
  mediaRef?: string
  thumbRef?: string
  mime?: string
  width?: number
  height?: number
}

export interface CardDetailsWire {
  title?: string
  prompt?: string
  model?: string
  modelName?: string
  aspectRatio?: string
  quality?: string
  count?: number
  requestedCount?: number
  edit?: boolean
  shapeHint?: number
  mediaRefs?: string[]
  items?: CardShotWire[]
  status?: string
  error?: string
  errorText?: string
  errorInfo?: CardErrorInfo | null
}

export interface CardContextWire {
  surfaceId?: string
  paneId?: string
  sessionId?: string
  callId?: string
  toolName?: string
  status?: string
  summary?: string
  result?: string
  partial?: string
  liveOutput?: string
  pending?: boolean
  done?: boolean
  isError?: boolean
  durationMs?: number
  startedAt?: number
  input?: unknown
  details?: unknown
  stage?: string
  retry?: CardRetryInfo | null
  progress?: CardProgressPayload | null
  model?: string
  modelName?: string
  aspectRatio?: string
  quality?: string
  count?: number
  edit?: boolean
  shapeHint?: number
  sessionDeleted?: boolean
  deletedSessionId?: string
  invalidated?: boolean
}

export interface CardShot {
  id: string
  sessionId: string
  toolCallId: string
  prompt: string
  model: string
  aspectRatio: string
  mediaRef: string
  thumbRef: string
  mime: string
  width: number
  height: number
  validMedia: boolean
}

export interface CardRunningInfo {
  ratio: number
  count: number
  model: string
  quality: string
  edit: boolean
  retrying: boolean
  startedAtMs: number
}

export interface CardState {
  rev: number
  callId: string
  sessionId: string
  paneId: string
  status: string
  summary: string
  result: string
  partial: string
  liveOutput: string
  inputObj: Record<string, any> | null
  done: boolean
  isError: boolean
  sessionDeleted: boolean
  mountedAtMs: number
  startedAtMs: number
  model: string
  modelName: string
  prompt: string
  aspectRatio: string
  quality: string
  requestedCount: number
  errorText: string
  errorInfo: CardErrorInfo | null
  liveOverride: CardProgressPayload | null
  shots: CardShot[]
}

export interface ImageActionResponse {
  ok: boolean
  action: string
  status: string
  message?: string
  path?: string
  sessionId?: string
}

export interface MediaAnnotateResult {
  status: "saved" | "canceled" | "error"
  mediaRef?: string
  error?: string
}

export interface RectBox {
  x: number
  y: number
  width: number
  height: number
}

export interface FlightState {
  phase: "" | "open" | "close"
  flightKey: string
  mediaRef: string
  fallbackRef: string
  from: string
  to: string
  fromRadius: number
  toRadius: number
  zIndex: number
}
