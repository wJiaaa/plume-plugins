export type GalleryCategory = "all" | "generated" | "annotated" | "screenshot"

export interface GalleryItem {
  id: string
  objectId: string
  mediaRef: string
  thumbRef?: string
  scope?: string
  kind: string
  source?: string
  mime?: string
  title?: string
  prompt?: string
  model?: string
  modelName?: string
  aspectRatio?: string
  sessionId?: string
  sessionTitle?: string
  projectName?: string
  callId?: string
  width?: number
  height?: number
  size?: number
  batchIndex?: number
  batchCount?: number
  revisedPrompt?: string
  quality?: string
  durationMs?: number
  familySize: number
  createdAtUnix?: number
  updatedAtUnix?: number
  parentIds?: string[]
  childIds?: string[]
  extra?: Record<string, unknown> | null
}

export interface SessionOption {
  id: string
  title: string
  projectName?: string
  count: number
}

export interface GalleryListResponse {
  items: GalleryItem[]
  total: number
  libraryTotal: number
  emptyLibrary: boolean
  offset: number
  limit: number
  hasMore: boolean
  counts?: Record<string, number>
  sessions?: SessionOption[]
}

export interface LineageNodeLayout {
  id: string
  row: number
  parents?: string[]
  isAnnotation?: boolean
  isReference?: boolean
}

export interface LineageLinkLayout {
  from: number
  to: number
  lane: number
  onPath: boolean
}

export interface LineageEdge {
  parentId: string
  childId: string
  relation?: string
  createdAtUnix?: number
}

export interface GalleryDetailResponse {
  item: GalleryItem
  family: GalleryItem[]
  nodes: LineageNodeLayout[]
  links: LineageLinkLayout[]
  lanes: number
  edges: LineageEdge[]
  hasSession: boolean
  openSessionId?: string
}

export interface GalleryActionResponse {
  ok: boolean
  action: string
  status: string
  message?: string
  sessionId?: string
  path?: string
  refresh?: boolean
}

export interface PanelWidthResponse {
  width: number
}

export interface MediaAnnotateResult {
  status: string
  mediaRef?: string
  error?: string
}

export interface RectBox {
  x: number
  y: number
  width: number
  height: number
}

export interface GalleryViewCache {
  items?: GalleryItem[]
  counts?: Record<string, number>
  sessions?: SessionOption[]
  emptyLibrary?: boolean
  hasMore?: boolean
  panelWidth?: number
}

export const GALLERY_VIEW_CACHE_KEY = "gallery:main:v1"
