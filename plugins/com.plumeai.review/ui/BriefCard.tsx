import {
  Box,
  Column,
  For,
  Row,
  Show,
  Text,
  createMemo,
  createSignal,
  onCleanup,
} from "mygo/ui"
import {
  PlumeBadge,
  PlumeButton,
  PlumeHost,
  PlumeIcon,
  onEvent,
  useSignal,
} from "mygo/go"
import { copyForLocale, formatFileCount } from "./i18n"
import { defaultTheme, radiusCard, radiusSM, radiusXS, type ThemeTokens } from "./theme"

const INTENT_REL_PATH = "review/intent.md"
const MAX_FILES_SHOWN = 4
const MAX_BG_RUNES = 220
const MAX_FOCUS_RUNES = 180

interface BriefCardState {
  callId: string
  sessionId: string
  path: string
  relPath: string
  background: string
  focus: string
  files: string[]
  fileCount: number
  hasApprovedPlan: boolean
  pending: boolean
  done: boolean
  isError: boolean
  errorText: string
}

interface PreviewErrState {
  msg: string
  unavailable: boolean
}

type VisualKind = "ready" | "pending" | "error"

function normalizeSlashPath(raw: unknown): string {
  if (typeof raw !== "string") return ""
  return raw.trim().replace(/\\/g, "/")
}

function firstNonEmpty(...vals: unknown[]): string {
  for (const v of vals) {
    if (typeof v === "string") {
      const t = v.trim()
      if (t !== "") return t
    }
  }
  return ""
}

function fileBaseName(raw: string): string {
  const clean = normalizeSlashPath(raw).replace(/\/+$/, "")
  if (!clean) return ""
  const idx = clean.lastIndexOf("/")
  return idx >= 0 ? clean.slice(idx + 1) : clean
}

function clipRunes(raw: string, maxRunes: number): string {
  const trimmed = raw.trim()
  const chars = [...trimmed]
  if (chars.length <= maxRunes) return trimmed
  return `${chars.slice(0, maxRunes).join("").trim()}…`
}

function normalizeFileList(items: unknown): string[] {
  if (!Array.isArray(items)) return []
  const seen = new Set<string>()
  const out: string[] = []
  for (const raw of items) {
    const clean = normalizeSlashPath(raw)
    if (!clean || seen.has(clean)) continue
    seen.add(clean)
    out.push(clean)
  }
  return out
}

function decodeFlexText(raw: unknown): string {
  if (typeof raw === "string") return raw.trim()
  if (Array.isArray(raw)) {
    const lines: string[] = []
    for (const item of raw) {
      if (typeof item === "string" && item.trim() !== "") {
        lines.push(`- ${item.trim()}`)
      }
    }
    return lines.join("\n")
  }
  return ""
}

function decodeFlexList(raw: unknown): string[] {
  if (Array.isArray(raw)) return normalizeFileList(raw)
  if (typeof raw === "string") {
    return normalizeFileList(raw.split(/[\n,]/))
  }
  return []
}

function asRecord(raw: unknown): Record<string, any> | null {
  if (!raw) return null
  if (typeof raw === "string") {
    const trimmed = raw.trim()
    if (!trimmed || trimmed === "null") return null
    try {
      const parsed = JSON.parse(trimmed)
      return parsed && typeof parsed === "object" && !Array.isArray(parsed)
        ? (parsed as Record<string, any>)
        : null
    } catch {
      return null
    }
  }
  if (typeof raw === "object" && !Array.isArray(raw)) {
    return raw as Record<string, any>
  }
  return null
}

function hasBriefPayloadData(det: Record<string, any>): boolean {
  return (
    normalizeSlashPath(det.path) !== "" ||
    firstNonEmpty(det.background) !== "" ||
    firstNonEmpty(det.focus) !== "" ||
    (Array.isArray(det.files) && det.files.length > 0) ||
    (typeof det.fileCount === "number" && det.fileCount > 0) ||
    Boolean(det.hasApprovedPlan) ||
    firstNonEmpty(det.approvedPlanTitle) !== "" ||
    firstNonEmpty(det.approvedPlanFile) !== ""
  )
}

function hasBriefUpdateSignal(det: Record<string, any>): boolean {
  return (
    hasBriefPayloadData(det) ||
    Boolean(det.isError) ||
    typeof det.pending === "boolean" ||
    typeof det.done === "boolean" ||
    firstNonEmpty(det.errorText) !== "" ||
    firstNonEmpty(det.result) !== ""
  )
}

function applyBriefFields(st: BriefCardState, det: Record<string, any>): BriefCardState {
  const next: BriefCardState = { ...st }
  next.sessionId = firstNonEmpty(det.sessionId, next.sessionId)
  const p = normalizeSlashPath(det.path)
  if (p) next.path = p
  const rp = normalizeSlashPath(det.relPath)
  if (rp) next.relPath = rp
  const bg = firstNonEmpty(det.background)
  if (bg) next.background = bg
  const files = normalizeFileList(det.files)
  if (files.length > 0) {
    next.files = files
    next.fileCount = files.length
  }
  if (typeof det.fileCount === "number" && det.fileCount > next.fileCount) {
    next.fileCount = det.fileCount
  }
  const focus = firstNonEmpty(det.focus)
  if (focus) next.focus = focus
  if (
    Boolean(det.hasApprovedPlan) ||
    firstNonEmpty(det.approvedPlanTitle) !== "" ||
    firstNonEmpty(det.approvedPlanFile) !== ""
  ) {
    next.hasApprovedPlan = true
  }
  if (next.fileCount < next.files.length) {
    next.fileCount = next.files.length
  }
  return next
}

function parseContextState(raw: unknown, fallbackSessionId: string): BriefCardState {
  let st: BriefCardState = {
    callId: "",
    sessionId: fallbackSessionId.trim(),
    path: "",
    relPath: "",
    background: "",
    focus: "",
    files: [],
    fileCount: 0,
    hasApprovedPlan: false,
    pending: false,
    done: false,
    isError: false,
    errorText: "",
  }
  const env = asRecord(raw)
  if (!env) return st

  st.callId = firstNonEmpty(env.callId)
  st.sessionId = firstNonEmpty(env.sessionId, st.sessionId)
  st.pending = Boolean(env.pending)
  st.done = Boolean(env.done)
  st.isError = Boolean(env.isError)
  if (st.isError) {
    st.errorText = firstNonEmpty(env.result, env.summary)
  }
  if (!st.done && !st.isError && String(env.status || "").trim().toLowerCase() === "running") {
    st.pending = true
  }

  const nestedDetails = asRecord(env.details)
  if (nestedDetails) {
    st = applyBriefFields(st, nestedDetails)
  } else if (hasBriefPayloadData(env)) {
    st = applyBriefFields(st, env)
  }

  const inputObj = asRecord(env.input)
  if (inputObj) {
    if (!st.background) {
      st.background = decodeFlexText(inputObj.background)
    }
    if (st.files.length === 0) {
      const files = decodeFlexList(inputObj.files)
      if (files.length > 0) {
        st.files = files
      }
    }
    if (!st.focus) {
      st.focus = decodeFlexText(inputObj.focus)
    }
  }
  if (st.fileCount < st.files.length) {
    st.fileCount = st.files.length
  }
  return st
}

function applyCardUpdated(
  cur: BriefCardState,
  surfaceId: string,
  payload: unknown,
): BriefCardState | null {
  const outer = asRecord(payload)
  if (!outer) return null
  const inner = asRecord(outer.details)
  const det: Record<string, any> = inner
    ? {
        ...outer,
        ...inner,
        surfaceId: firstNonEmpty(inner.surfaceId, outer.surfaceId),
        callId: firstNonEmpty(inner.callId, outer.callId),
        sessionId: firstNonEmpty(inner.sessionId, outer.sessionId),
        errorText: firstNonEmpty(inner.errorText, outer.errorText),
        result: firstNonEmpty(inner.result, outer.result),
        summary: firstNonEmpty(inner.summary, outer.summary),
        isError: Boolean(inner.isError || outer.isError),
        pending: typeof inner.pending === "boolean" ? inner.pending : outer.pending,
        done: typeof inner.done === "boolean" ? inner.done : outer.done,
      }
    : outer

  const incSurf = firstNonEmpty(det.surfaceId)
  const wantSurf = surfaceId.trim()
  if (incSurf && wantSurf && incSurf !== wantSurf) return null
  const incCall = firstNonEmpty(det.callId)
  if (incCall && cur.callId && incCall !== cur.callId) return null
  const incSid = firstNonEmpty(det.sessionId)
  if (incSid && cur.sessionId && incSid !== cur.sessionId) return null
  if (!hasBriefUpdateSignal(det)) return null

  let next = applyBriefFields(
    {
      ...cur,
      callId: cur.callId || incCall,
      sessionId: cur.sessionId || incSid,
    },
    det,
  )

  if (det.isError) {
    next.isError = true
    next.pending = false
    next.done = true
    next.errorText = firstNonEmpty(det.errorText, det.result, det.summary, next.errorText)
  } else {
    if (typeof det.pending === "boolean") next.pending = det.pending
    if (typeof det.done === "boolean") next.done = det.done
    if (normalizeSlashPath(det.path) !== "" && det.pending !== true) {
      next.pending = false
      next.done = true
      next.isError = false
      next.errorText = ""
    }
  }
  if (next.fileCount < next.files.length) {
    next.fileCount = next.files.length
  }
  return next
}

function visualKindOf(st: BriefCardState): VisualKind {
  if (st.isError) return "error"
  if (!st.isError && st.pending && !st.done) return "pending"
  return "ready"
}

function canPreviewIntent(st: BriefCardState): boolean {
  return visualKindOf(st) === "ready" && st.path.trim() !== ""
}

function effectiveRelPath(st: BriefCardState): string {
  return normalizeSlashPath(st.relPath) || INTENT_REL_PATH
}

function hasCardBody(st: BriefCardState): boolean {
  return (
    st.background !== "" ||
    st.focus !== "" ||
    st.files.length > 0 ||
    canPreviewIntent(st)
  )
}

function viewCacheKey(surfaceId: string, callId: string): string {
  const id = (callId || surfaceId || "default").trim()
  return `brief:${id}`.slice(0, 120)
}

function loadCachedBrief(key: string): BriefCardState | null {
  try {
    if (typeof (PlumeHost as any).loadViewCache !== "function") return null
    const raw = (PlumeHost as any).loadViewCache(key)
    const rec = asRecord(raw)
    if (!rec) return null
    return applyBriefFields(
      {
        callId: firstNonEmpty(rec.callId),
        sessionId: firstNonEmpty(rec.sessionId),
        path: "",
        relPath: "",
        background: "",
        focus: "",
        files: [],
        fileCount: 0,
        hasApprovedPlan: false,
        pending: Boolean(rec.pending),
        done: Boolean(rec.done),
        isError: Boolean(rec.isError),
        errorText: firstNonEmpty(rec.errorText),
      },
      rec,
    )
  } catch {
    return null
  }
}

function saveCachedBrief(key: string, st: BriefCardState): void {
  try {
    if (typeof (PlumeHost as any).saveViewCache === "function") {
      (PlumeHost as any).saveViewCache(key, st)
    }
  } catch {}
}

function mergeContextIntoState(prev: BriefCardState | null, parsed: BriefCardState): BriefCardState {
  if (!prev) return parsed
  if (prev.callId && parsed.callId && prev.callId !== parsed.callId) return parsed
  if (prev.sessionId && parsed.sessionId && prev.sessionId !== parsed.sessionId) return parsed
  if (parsed.isError) return parsed
  const path = parsed.path || prev.path
  const files = parsed.files.length > 0 ? parsed.files : prev.files
  return {
    ...parsed,
    callId: parsed.callId || prev.callId,
    sessionId: parsed.sessionId || prev.sessionId,
    path,
    relPath: parsed.relPath || prev.relPath,
    background: parsed.background || prev.background,
    focus: parsed.focus || prev.focus,
    files,
    fileCount: Math.max(parsed.fileCount, prev.fileCount, files.length),
    hasApprovedPlan: parsed.hasApprovedPlan || prev.hasApprovedPlan,
    pending: path !== "" ? false : parsed.pending,
    done: parsed.done || prev.done || path !== "",
  }
}

export default function BriefCard() {
  const [hostLocale] = useSignal<string>("locale")
  const [hostSessionId] = useSignal<string>("sessionId")
  const [themeSig] = useSignal<ThemeTokens>("theme")
  const th = () => themeSig() || defaultTheme
  const copy = createMemo(() => copyForLocale(hostLocale()))

  const info = PlumeHost.info()
  const surfaceId = (info?.surfaceId || "").trim()
  const fallbackSessionId = firstNonEmpty(info?.sessionId, hostSessionId())

  let alive = true
  onCleanup(() => {
    alive = false
  })

  const parsedInitial = parseContextState(PlumeHost.context() ?? info?.context, fallbackSessionId)
  const cacheKey = viewCacheKey(surfaceId, parsedInitial.callId)
  const initial = mergeContextIntoState(loadCachedBrief(cacheKey), parsedInitial)
  saveCachedBrief(cacheKey, initial)

  const [state, setState] = createSignal<BriefCardState>(initial)
  const [previewErr, setPreviewErr] = createSignal<PreviewErrState>({
    msg: "",
    unavailable: false,
  })
  const [pathFocused, setPathFocused] = createSignal(false)

  const commitState = (next: BriefCardState) => {
    saveCachedBrief(cacheKey, next)
    if (alive) {
      setState(next)
    }
  }

  onEvent("context", (nextCtx: unknown) => {
    if (!alive) return
    const cur = state()
    const parsed = parseContextState(nextCtx, firstNonEmpty(cur.sessionId, hostSessionId(), fallbackSessionId))
    commitState(mergeContextIntoState(cur, parsed))
  })

  onEvent("card.updated", (payload: unknown) => {
    if (!alive) return
    const next = applyCardUpdated(state(), surfaceId, payload)
    if (next) {
      commitState(next)
    }
  })

  // 若首次挂载上下文尚未带落盘路径且非错误态，按需向插件后端同步一次缓存简报快照，避免冷重挂丢路径。
  if (!initial.isError && initial.path === "" && (initial.callId !== "" || initial.sessionId !== "")) {
    void PlumeHost.rpc("brief.state", {
      sessionId: initial.sessionId,
      callId: initial.callId,
    })
      .then((res: any) => {
        if (!alive || !res || !res.found || !res.details) return
        const next = applyCardUpdated(state(), surfaceId, {
          ...res.details,
          surfaceId,
          done: true,
        })
        if (next) commitState(next)
      })
      .catch(() => {})
  }

  const visual = createMemo<VisualKind>(() => visualKindOf(state()))

  const statusTone = createMemo(() => {
    const kind = visual()
    if (kind === "error") return "danger"
    if (kind === "pending") return "info"
    return "success"
  })

  const statusLabel = createMemo(() => {
    const kind = visual()
    const c = copy()
    if (kind === "error") return c.statusFailed
    if (kind === "pending") return c.statusWriting
    return c.statusReady
  })

  const leadIconName = createMemo(() => (visual() === "error" ? "circle-alert" : "file-search"))
  const leadIconTone = createMemo(() => {
    const kind = visual()
    if (kind === "error") return "danger"
    if (kind === "pending") return "accent"
    return "muted"
  })

  const shownFiles = createMemo(() => state().files.slice(0, MAX_FILES_SHOWN))
  const overflowCount = createMemo(() => Math.max(0, state().files.length - MAX_FILES_SHOWN))

  const triggerPreview = async () => {
    const cur = state()
    const target = effectiveRelPath(cur)
    if (!target) return
    const sid = firstNonEmpty(cur.sessionId, hostSessionId(), fallbackSessionId)
    try {
      await PlumeHost.rpcWithGesture("open_preview", {
        path: target,
        sessionId: sid,
      })
      setPreviewErr({ msg: "", unavailable: false })
    } catch (e: any) {
      const msg = String(e?.message ?? e ?? "").trim()
      if (!msg) {
        setPreviewErr({ msg: "", unavailable: true })
      } else {
        setPreviewErr({ msg, unavailable: false })
      }
    }
  }

  const previewErrText = createMemo(() => {
    const err = previewErr()
    if (err.unavailable) return copy().previewUnavailable
    return err.msg
  })

  return (
    <Column
      style={{
        width: "fill",
        borderWidth: 1,
        overflow: "clip",
        radius: () => radiusCard(th()),
        background: () => th().card,
        borderColor: () => th().lineSoft,
      }}
    >
      {/* 卡片顶栏：状态图标、标题、状态/文件数/计划徽标与预览按钮 */}
      <Row
        style={{
          width: "fill",
          padding: [8, 12, 8, 12],
          align: "center",
          gap: 8,
        }}
      >
        <Box
          style={{
            width: 24,
            height: 24,
            borderWidth: 1,
            align: "center",
            justify: "center",
            noShrink: true,
            radius: () => radiusSM(th()),
            background: () => th().elevated,
            borderColor: () => th().lineSoft,
          }}
        >
          <PlumeIcon name={leadIconName} size={13.5} tone={leadIconTone} />
        </Box>

        <Row
          style={{
            grow: 1,
            minWidth: 0,
            align: "center",
            gap: 6,
            wrap: true,
          }}
        >
          <Text
            style={{
              fontSize: 13,
              fontWeight: 500,
              color: () => th().ink,
              singleLine: true,
            }}
          >
            {() => copy().title}
          </Text>

          <PlumeBadge text={statusLabel} tone={statusTone} dot />

          <Show when={() => state().fileCount > 0}>
            <PlumeBadge
              text={() => formatFileCount(copy(), state().fileCount)}
              tone="neutral"
              dot={false}
            />
          </Show>

          <Show when={() => state().hasApprovedPlan}>
            <PlumeBadge text={() => copy().approvedPlan} tone="info" dot={false} />
          </Show>
        </Row>

        <Show when={() => canPreviewIntent(state())}>
          <PlumeButton
            key="review-brief-preview-btn"
            text={() => copy().previewBtn}
            tooltip={() => copy().previewTooltip}
            icon="eye"
            tone="outline"
            size="sm"
            onClick={() => {
              void triggerPreview()
            }}
          />
        </Show>
      </Row>

      {/* 工具执行错误态 */}
      <Show when={() => state().isError && state().errorText !== ""}>
        <Column
          style={{
            width: "fill",
            padding: [8, 12, 8, 12],
            borderWidth: [1, 0, 0, 0],
            borderColor: () => th().lineSoft,
          }}
        >
          <Text
            style={{
              fontSize: 12,
              lineHeight: 1.45,
              color: () => th().danger,
            }}
          >
            {() => state().errorText}
          </Text>
        </Column>
      </Show>

      {/* 正常/进行中主体：背景、关注点、涉及文件胶囊与底部路径预览入口 */}
      <Show when={() => !state().isError && hasCardBody(state())}>
        <Column
          style={{
            width: "fill",
            padding: [8, 12, 8, 12],
            gap: 8,
            borderWidth: [1, 0, 0, 0],
            borderColor: () => th().lineSoft,
          }}
        >
          <Show when={() => state().background !== ""}>
            <Column style={{ width: "fill", gap: 2 }}>
              <Text
                style={{
                  fontSize: 11.5,
                  fontWeight: 500,
                  color: () => th().inkFaint,
                }}
              >
                {() => copy().backgroundLabel}
              </Text>
              <Text
                style={{
                  fontSize: 12,
                  lineHeight: 1.45,
                  color: () => th().ink,
                }}
              >
                {() => clipRunes(state().background, MAX_BG_RUNES)}
              </Text>
            </Column>
          </Show>

          <Show when={() => state().focus !== ""}>
            <Column style={{ width: "fill", gap: 2 }}>
              <Text
                style={{
                  fontSize: 11.5,
                  fontWeight: 500,
                  color: () => th().inkFaint,
                }}
              >
                {() => copy().focusLabel}
              </Text>
              <Text
                style={{
                  fontSize: 12,
                  lineHeight: 1.45,
                  color: () => th().ink,
                }}
              >
                {() => clipRunes(state().focus, MAX_FOCUS_RUNES)}
              </Text>
            </Column>
          </Show>

          <Show when={() => state().files.length > 0}>
            <Column style={{ width: "fill", gap: 4 }}>
              <Text
                style={{
                  fontSize: 11.5,
                  fontWeight: 500,
                  color: () => th().inkFaint,
                }}
              >
                {() => copy().filesLabel}
              </Text>
              <Row style={{ width: "fill", align: "center", gap: 4, wrap: true }}>
                <For each={shownFiles()}>
                  {(rawFile: string) => (
                    <Box
                      key={`brief-file-${rawFile}`}
                      style={{
                        padding: [2, 6, 2, 6],
                        borderWidth: 1,
                        noShrink: true,
                        radius: () => radiusXS(th()),
                        background: () => th().elevated,
                        borderColor: () => th().lineSoft,
                      }}
                    >
                      <Text
                        style={{
                          font: "monospace",
                          fontSize: 11,
                          color: () => th().inkMuted,
                          singleLine: true,
                        }}
                      >
                        {fileBaseName(rawFile)}
                      </Text>
                    </Box>
                  )}
                </For>

                <Show when={() => overflowCount() > 0}>
                  <Box
                    style={{
                      padding: [2, 6, 2, 6],
                      noShrink: true,
                      radius: () => radiusXS(th()),
                      background: () => th().elevated,
                    }}
                  >
                    <Text
                      style={{
                        font: "monospace",
                        fontSize: 11,
                        color: () => th().inkFaint,
                        singleLine: true,
                      }}
                    >
                      {() => `+${overflowCount()}`}
                    </Text>
                  </Box>
                </Show>
              </Row>
            </Column>
          </Show>

          <Show when={() => canPreviewIntent(state())}>
            <Row
              key="review-brief-path-link"
              focusable
              label={() => effectiveRelPath(state())}
              onFocus={(focused: boolean) => setPathFocused(Boolean(focused))}
              onKey={(ev: any) => {
                if (ev?.repeat) return false
                const k = String(ev?.key ?? "")
                if (k === "Enter" || k === "Return" || k === " " || k === "Space") {
                  void triggerPreview()
                  return true
                }
                return false
              }}
              onClick={() => {
                void triggerPreview()
              }}
              style={{
                width: "fill",
                align: "center",
                gap: 6,
                padding: [4, 6, 4, 6],
                cursor: "pointer",
                radius: () => radiusSM(th()),
                background: () => (pathFocused() ? th().cardHover : "transparent"),
                hover: () => ({
                  background: th().cardHover,
                }),
                pressed: () => ({
                  background: th().elevated,
                }),
              }}
            >
              <PlumeIcon name="file-text" size={12} tone="faint" />
              <Text
                style={{
                  font: "monospace",
                  fontSize: 11.5,
                  color: () => th().inkMuted,
                  singleLine: true,
                  grow: 1,
                  minWidth: 0,
                }}
              >
                {() => effectiveRelPath(state())}
              </Text>
              <PlumeIcon name="arrow-up-right" size={12} tone="faint" />
            </Row>
          </Show>
        </Column>
      </Show>

      {/* 局部预览错误提示：不覆盖卡片主体，下次成功预览后自动清除 */}
      <Show when={() => previewErr().unavailable || previewErr().msg !== ""}>
        <Row
          style={{
            width: "fill",
            padding: [6, 12, 6, 12],
            align: "center",
            gap: 6,
            borderWidth: [1, 0, 0, 0],
            borderColor: () => th().lineSoft,
          }}
        >
          <PlumeIcon name="circle-alert" size={12} tone="danger" />
          <Text
            style={{
              fontSize: 12,
              lineHeight: 1.4,
              grow: 1,
              minWidth: 0,
              color: () => th().danger,
            }}
          >
            {previewErrText}
          </Text>
        </Row>
      </Show>
    </Column>
  )
}
