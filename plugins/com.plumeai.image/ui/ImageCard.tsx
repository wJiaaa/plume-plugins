import {
  Box,
  Canvas,
  Column,
  For,
  Row,
  Show,
  Text,
  createEffect,
  createMemo,
  createSignal,
  onCleanup,
  type Painter,
  type Rect,
} from "mygo/ui"
import {
  PlumeContextMenu,
  PlumeHost,
  PlumeIcon,
  PlumeImageFlight,
  PlumeImageRef,
  PlumeLightbox,
  onEvent,
  useSignal,
} from "mygo/go"
import { createDotMatrixBuffers, drawDotMatrixFrame } from "./dotMatrix"
import { copyForLocale, type ImageCardCopy } from "./i18n"
import {
  CARD_THUMB_MAX_SIDE,
  IDLE_FLIGHT,
  applyCardEvent,
  cardCanvasDims,
  cardPhaseOf,
  cardRowMaxWidth,
  estimateExpectedMs,
  estimateProgressAt,
  firstNonEmpty,
  formatCompletedCaption,
  isSafeMediaRef,
  isValidRect,
  parseInitialCardState,
  parseRunningProgress,
  rectToJSON,
  resolveErrorText,
  shotAspectRatio,
  shotTitle,
  stageLabelForProgress,
} from "./model"
import {
  invokeImageAnnotate,
  invokeImageAttach,
  invokeImageCopy,
  invokeImageOpenTab,
  invokeImageReveal,
  invokeImageSaveAs,
  notifyHost,
} from "./rpc"
import { darkMixOf, defaultTheme, inkTint, withAlpha, type ThemeTokens } from "./theme"
import type { CardShot, CardState, FlightState, RectBox } from "./types"

function GeneratingTile(props: {
  cardKey: string
  index: number
  isLast: () => boolean
  dims: () => [number, number]
  progressPctText: () => string
  theme: () => ThemeTokens
  reducedMotion: () => boolean
  animate: () => boolean
  copy: () => ImageCardCopy
}) {
  const buffers = createDotMatrixBuffers()
  let canvasEl: any = null

  createEffect(() => {
    props.theme()
    props.reducedMotion()
    props.animate()
    props.dims()
    canvasEl?.repaint?.()
  })

  return (
    <Box
      key={`${props.cardKey}-canvas-${props.index}`}
      label={() => props.copy().generating}
      style={{
        position: "relative",
        width: () => props.dims()[0],
        height: () => props.dims()[1],
        noShrink: true,
        overflow: "clip",
        radius: () => props.theme().radiusCard,
      }}
    >
      <Canvas
        key={`${props.cardKey}-dot-${props.index}`}
        ref={(el: any) => {
          canvasEl = el
        }}
        passThrough
        style={{
          position: "absolute",
          top: 0,
          left: 0,
          right: 0,
          bottom: 0,
        }}
        onDraw={(p: Painter, rect: Rect) => {
          drawDotMatrixFrame(p, rect, props.theme(), buffers, props.reducedMotion(), props.animate())
        }}
      />

      <Show when={() => props.isLast()}>
        <Box
          key={`${props.cardKey}-pct`}
          passThrough
          style={{
            position: "absolute",
            right: 10,
            bottom: 10,
            paddingTop: 2,
            paddingBottom: 2,
            paddingLeft: 10,
            paddingRight: 10,
            radius: () => props.theme().radiusBtn,
            background: () => props.theme().elevated,
            shadow: () => ({
              y: 4,
              blur: 14,
              color: `rgba(0,0,0,${(0.12 + 0.2 * darkMixOf(props.theme())).toFixed(3)})`,
            }),
          }}
        >
          <Text
            style={{
              fontSize: 11.5,
              fontWeight: "medium",
              singleLine: true,
              color: () => props.theme().ink,
            }}
          >
            {() => props.progressPctText()}
          </Text>
        </Box>
      </Show>
    </Box>
  )
}

function CompletedShotTile(props: {
  cardKey: string
  index: () => number
  shot: CardShot
  fallbackRatio: () => number
  maxWidth: () => number
  copy: () => ImageCardCopy
  theme: () => ThemeTokens
  onRegisterTile: (shotId: string, el: any) => void
  onOpenLightbox: (index: number, el: any) => void
  onEdit: (shot: CardShot) => void
  onDownload: (shot: CardShot) => void
  onMenuAction: (actionId: string, index: number, shot: CardShot, el: any) => void
}) {
  const [hovered, setHovered] = createSignal(false)
  const [focused, setFocused] = createSignal(false)
  const [editHovered, setEditHovered] = createSignal(false)
  const [dlHovered, setDlHovered] = createSignal(false)
  let tileEl: any = null

  const dims = createMemo<[number, number]>(() =>
    cardCanvasDims(shotAspectRatio(props.shot, props.fallbackRatio()), props.maxWidth()),
  )

  const menuItemsJSON = createMemo(() => {
    const cp = props.copy()
    return JSON.stringify([
      { id: "open-tab", title: cp.menuOpenInTab, icon: "external-link" },
      { id: "add-chat", title: cp.menuAddToChat, icon: "message-square-plus" },
      { id: "copy", title: cp.menuCopy, icon: "copy" },
      { id: "annotate", title: cp.menuAnnotate, icon: "pen-line" },
      { id: "sep-1", title: "", separator: true },
      { id: "reveal", title: cp.menuReveal, icon: "folder-open" },
      { id: "download", title: cp.menuDownload, icon: "download" },
    ])
  })

  const showHoverBar = () => props.shot.validMedia && (hovered() || focused() || editHovered() || dlHovered())

  return (
    <PlumeContextMenu
      key={`${props.cardKey}-ctx-${props.shot.id}`}
      label={shotTitle(props.shot)}
      items={menuItemsJSON}
      width={200}
      disabled={!props.shot.validMedia}
      onSelect={(actionId: string) => props.onMenuAction(actionId, props.index(), props.shot, tileEl)}
      style={{
        width: () => dims()[0],
        height: () => dims()[1],
        noShrink: true,
      }}
    >
      <Box
        key={`${props.cardKey}-shot-${props.shot.id}`}
        ref={(el: any) => {
          tileEl = el
          props.onRegisterTile(props.shot.id, el)
        }}
        onHover={(inH: boolean) => setHovered(inH)}
        style={{
          position: "relative",
          width: () => dims()[0],
          height: () => dims()[1],
          noShrink: true,
          overflow: "clip",
          radius: () => props.theme().radiusCard,
          background: () => withAlpha(props.theme().ink, 0.05),
        }}
      >
        <Show
          when={props.shot.validMedia}
          fallback={
            <Row
              key={`imggen-load-err-${props.shot.id}`}
              style={{
                position: "absolute",
                top: 0,
                left: 0,
                right: 0,
                bottom: 0,
                align: "center",
                justify: "center",
                gap: 8,
                paddingLeft: 16,
                paddingRight: 16,
              }}
            >
              <PlumeIcon name="image" size={14} tone="muted" />
              <Text
                style={{
                  fontSize: 12.5,
                  singleLine: true,
                  color: () => props.theme().inkMuted,
                }}
              >
                {() => props.copy().loadFailed}
              </Text>
            </Row>
          }
        >
          <Box
            key={`imggen-open-${props.shot.id}`}
            focusable
            label={() => props.copy().menuView}
            onFocus={(inF: boolean) => setFocused(inF)}
            onClick={() => props.onOpenLightbox(props.index(), tileEl)}
            style={{
              position: "absolute",
              top: 0,
              left: 0,
              right: 0,
              bottom: 0,
              cursor: "pointer",
            }}
          >
            <PlumeImageRef
              key={`imggen-ref-${props.shot.id}`}
              mediaRef={props.shot.thumbRef || props.shot.mediaRef}
              maxSide={CARD_THUMB_MAX_SIDE}
              width={() => dims()[0]}
              height={() => dims()[1]}
              fit="cover"
              fallbackIcon="image"
              fallbackIconSize={18}
              style={{
                borderWidth: 0,
                background: "transparent",
                radius: 0,
              }}
            />
          </Box>

          <Box
            key={`imggen-border-${props.shot.id}`}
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

          <Show when={() => showHoverBar()}>
            <Row
              key={`imggen-hover-acts-${props.shot.id}`}
              passThrough
              style={{
                position: "absolute",
                left: 10,
                right: 10,
                bottom: 10,
                align: "end",
                justify: "between",
              }}
            >
              <Row
                key={`imggen-h-edit-${props.shot.id}`}
                focusable
                label={() => props.copy().editBtn}
                onHover={(inH: boolean) => setEditHovered(inH)}
                onFocus={(inF: boolean) => setFocused(inF)}
                onClick={() => props.onEdit(props.shot)}
                style={{
                  height: 32,
                  paddingLeft: 12,
                  paddingRight: 12,
                  gap: 6,
                  align: "center",
                  cursor: "pointer",
                  radius: () => props.theme().radiusBtn,
                  background: () => (editHovered() ? "rgba(0,0,0,0.58)" : "rgba(0,0,0,0.42)"),
                }}
              >
                <PlumeIcon name="pencil" size={14} color="rgba(255,255,255,0.96)" />
                <Text
                  style={{
                    fontSize: 12.5,
                    fontWeight: "medium",
                    singleLine: true,
                    color: "rgba(255,255,255,0.96)",
                  }}
                >
                  {() => props.copy().editBtn}
                </Text>
              </Row>

              <Box
                key={`imggen-h-dl-${props.shot.id}`}
                focusable
                label={() => props.copy().downloadBtn}
                tooltip={() => props.copy().downloadBtn}
                onHover={(inH: boolean) => setDlHovered(inH)}
                onFocus={(inF: boolean) => setFocused(inF)}
                onClick={() => props.onDownload(props.shot)}
                style={{
                  width: 32,
                  height: 32,
                  align: "center",
                  justify: "center",
                  cursor: "pointer",
                  radius: () => props.theme().radiusBtn,
                  background: () => (dlHovered() ? "rgba(0,0,0,0.58)" : "rgba(0,0,0,0.42)"),
                }}
              >
                <PlumeIcon name="download" size={15} color="rgba(255,255,255,0.96)" />
              </Box>
            </Row>
          </Show>
        </Show>
      </Box>
    </PlumeContextMenu>
  )
}

export default function ImageCard() {
  const [hostLocale] = useSignal<string>("locale")
  const [themeSig] = useSignal<ThemeTokens>("theme")
  const [reducedMotionSig] = useSignal<boolean>("reducedMotion")
  const [hostSessionId] = useSignal<string>("sessionId")
  const [surfaceVisibleSig] = useSignal<boolean>("surfaceVisible")
  const [windowHiddenSig] = useSignal<boolean>("windowHidden")
  const [surfaceWidthSig] = useSignal<number>("surfaceWidth")

  const th = () => themeSig() || defaultTheme
  const copy = createMemo(() => copyForLocale(hostLocale()))
  const reducedMotion = () => Boolean(reducedMotionSig())
  const surfaceActive = () => surfaceVisibleSig() !== false && !windowHiddenSig()
  const maxWidth = createMemo(() => cardRowMaxWidth(surfaceWidthSig()))

  const info = (PlumeHost as any).info?.() || {}
  const surfaceId = (info?.surfaceId || "").trim()
  const fallbackSessionId = firstNonEmpty(info?.sessionId, hostSessionId())
  const mountedAtMs = Date.now()

  const initialRaw = (PlumeHost as any).context?.() ?? info?.context
  const initialState = parseInitialCardState(initialRaw, fallbackSessionId, "", "", mountedAtMs)

  const [state, setState] = createSignal<CardState>(initialState)
  const [nowMs, setNowMs] = createSignal<number>(mountedAtMs)
  const [actionError, setActionError] = createSignal<string>("")
  const [lightboxOpen, setLightboxOpen] = createSignal<boolean>(false)
  const [lightboxIndex, setLightboxIndex] = createSignal<number>(0)
  const [lightboxOriginRect, setLightboxOriginRect] = createSignal<string>("")
  const [lightboxImmediateClose, setLightboxImmediateClose] = createSignal<boolean>(false)
  const [lightboxCopiedShotId, setLightboxCopiedShotId] = createSignal<string>("")
  const [flight, setFlight] = createSignal<FlightState>(IDLE_FLIGHT)

  let disposed = false
  let progressTimer: any = null
  let copyTimer: any = null
  let flightSeq = 0
  const tileEls = new Map<string, any>()

  const closeLightboxImmediate = () => {
    setLightboxImmediateClose(true)
    setLightboxOpen(false)
    setLightboxCopiedShotId("")
    setFlight(IDLE_FLIGHT)
  }

  const applyIncomingEvent = (topic: string, payload: unknown) => {
    if (disposed) return
    const cur = state()
    const res = applyCardEvent(cur, surfaceId, topic, payload, Date.now())
    if (!res.changed) return
    setState(res.state)
    if (res.state.sessionDeleted && lightboxOpen()) {
      closeLightboxImmediate()
    }
  }

  const unsubs: Array<(() => void) | undefined> = [
    onEvent("host.tool_card.updated", (ev: unknown) => applyIncomingEvent("host.tool_card.updated", ev)),
    onEvent("host.session.deleted", (ev: unknown) => applyIncomingEvent("host.session.deleted", ev)),
  ]

  const stopProgressTimer = () => {
    if (progressTimer !== null) {
      clearInterval(progressTimer)
      progressTimer = null
    }
  }

  onCleanup(() => {
    disposed = true
    stopProgressTimer()
    if (copyTimer !== null) {
      clearTimeout(copyTimer)
      copyTimer = null
    }
    tileEls.clear()
    for (const u of unsubs) {
      if (typeof u === "function") u()
    }
  })

  const phase = createMemo(() => cardPhaseOf(state()))
  const runningInfo = createMemo(() => parseRunningProgress(state()))

  // 400ms readout tick only while generating in active motion mode; zero timer work when reducedMotion or done.
  createEffect(() => {
    const shouldTick = phase() === "generating" && !reducedMotion() && surfaceActive()
    stopProgressTimer()
    if (!shouldTick) return
    progressTimer = setInterval(() => {
      if (!disposed) {
        setNowMs((prev) => Math.max(Date.now(), prev + 400))
      }
    }, 400)
  })

  const progressRatio = createMemo(() => {
    const rInfo = runningInfo()
    const expected = estimateExpectedMs(rInfo.model, rInfo.quality, rInfo.count, rInfo.edit)
    const elapsed = Math.max(0, nowMs() - rInfo.startedAtMs)
    return estimateProgressAt(elapsed, expected)
  })

  const progressPctText = createMemo(() => `${Math.round(progressRatio() * 100)}%`)

  const generatingCaption = createMemo(() => {
    const cp = copy()
    if (runningInfo().retrying) return cp.retrying
    return stageLabelForProgress(cp, progressRatio())
  })

  const generatingDims = createMemo<[number, number]>(() =>
    cardCanvasDims(runningInfo().ratio, maxWidth()),
  )

  const generatingIndices = createMemo<number[]>(() => {
    const n = runningInfo().count
    const arr: number[] = []
    for (let i = 0; i < n; i++) arr.push(i)
    return arr
  })

  const completedCaption = createMemo(() => formatCompletedCaption(copy(), state()))
  const errorDisplay = createMemo(() => resolveErrorText(copy(), state()))

  const cardKey = (() => {
    const panePfx = initialState.paneId ? `${initialState.paneId}-` : ""
    const idSeg = firstNonEmpty(initialState.callId, surfaceId, initialState.sessionId, "image")
    return `imggen-card-${panePfx}${idSeg}`
  })()

  const activeSessionId = () => firstNonEmpty(state().sessionId, hostSessionId(), fallbackSessionId)

  const requireActiveShot = (shot: CardShot | undefined): shot is CardShot => {
    if (disposed || !shot) return false
    const st = state()
    if (st.sessionDeleted || !shot.validMedia || !isSafeMediaRef(shot.mediaRef)) {
      setActionError(copy().loadFailed)
      return false
    }
    return true
  }

  const readShotBounds = (shotId: string, fallbackEl?: any): RectBox | null => {
    const el = fallbackEl || (shotId ? tileEls.get(shotId) : null)
    const b: RectBox | null = el?.bounds?.() || null
    return isValidRect(b) ? b : null
  }

  const readTileBounds = (index: number, fallbackEl?: any): RectBox | null => {
    const sh = state().shots[index]
    return readShotBounds(sh ? sh.id : "", fallbackEl)
  }

  const openLightboxAt = (index: number, el?: any) => {
    const st = state()
    if (disposed || st.sessionDeleted || st.shots.length === 0) return
    const safeIdx = index >= 0 && index < st.shots.length ? index : 0
    const target = st.shots[safeIdx]
    if (!requireActiveShot(target)) return
    setActionError("")
    setLightboxCopiedShotId("")
    setLightboxImmediateClose(false)
    setLightboxIndex(safeIdx)
    setLightboxOriginRect(rectToJSON(readTileBounds(safeIdx, el)))
    setLightboxOpen(true)
  }

  const closeLightboxAnimated = () => {
    const idx = lightboxIndex()
    setLightboxOriginRect(rectToJSON(readTileBounds(idx)))
    setLightboxImmediateClose(false)
    setLightboxOpen(false)
  }

  const runCopy = async (shot: CardShot, markLightboxCheck: boolean): Promise<boolean> => {
    if (!requireActiveShot(shot)) return false
    try {
      const res = await invokeImageCopy(shot, activeSessionId())
      if (disposed) return false
      setActionError("")
      if (markLightboxCheck) {
        setLightboxCopiedShotId(shot.id)
        if (copyTimer !== null) clearTimeout(copyTimer)
        copyTimer = setTimeout(() => {
          if (!disposed && lightboxCopiedShotId() === shot.id) {
            setLightboxCopiedShotId("")
          }
        }, 1500)
      } else {
        notifyHost(res?.message || copy().toastCopied, "success")
      }
      return true
    } catch (err: any) {
      if (!disposed) setActionError(String(err?.message || err || copy().loadFailed))
      return false
    }
  }

  const runAttachRef = async (mediaRef: string, preferredSessionId: string) => {
    if (disposed) return
    if (!isSafeMediaRef(mediaRef)) {
      setActionError(copy().loadFailed)
      return
    }
    try {
      const res = await invokeImageAttach(mediaRef, firstNonEmpty(preferredSessionId, activeSessionId()))
      if (disposed) return
      setActionError("")
      notifyHost(res?.message || copy().toastAttached, "info")
    } catch (err: any) {
      if (!disposed) setActionError(String(err?.message || err || copy().loadFailed))
    }
  }

  const runSaveAs = async (shot: CardShot) => {
    if (!requireActiveShot(shot)) return
    try {
      const res = await invokeImageSaveAs(shot, activeSessionId())
      if (disposed) return
      setActionError("")
      if (res?.status === "saved") {
        notifyHost(res.message || copy().toastSaved, "success")
      }
    } catch (err: any) {
      if (!disposed) setActionError(String(err?.message || err || copy().loadFailed))
    }
  }

  const runReveal = async (shot: CardShot) => {
    if (!requireActiveShot(shot)) return
    try {
      await invokeImageReveal(shot, activeSessionId())
      if (!disposed) setActionError("")
    } catch (err: any) {
      if (!disposed) setActionError(String(err?.message || err || copy().loadFailed))
    }
  }

  const runOpenTab = async (index: number, shot: CardShot, el?: any) => {
    if (!requireActiveShot(shot)) return
    const origin = readTileBounds(index, el)
    try {
      await invokeImageOpenTab(shot, activeSessionId())
      if (disposed) return
      setActionError("")
      if (!reducedMotion() && origin) {
        setFlight({
          phase: "open",
          flightKey: `${cardKey}-tab-${shot.id}-${++flightSeq}`,
          mediaRef: shot.mediaRef,
          fallbackRef: shot.thumbRef || shot.mediaRef,
          from: rectToJSON(origin),
          to: rectToJSON({
            x: origin.x + Math.round(origin.width * 0.35),
            y: origin.y,
            width: origin.width,
            height: origin.height,
          }),
          fromRadius: th().radiusCard,
          toRadius: th().radiusCard,
          zIndex: 75,
        })
      }
    } catch {
      if (!disposed) {
        openLightboxAt(index, el)
      }
    }
  }

  const runAnnotate = async (shot: CardShot) => {
    if (!requireActiveShot(shot)) return
    try {
      const res = await invokeImageAnnotate(shot.mediaRef)
      if (disposed) return
      if (res?.status === "saved" && res.mediaRef) {
        if (!isSafeMediaRef(res.mediaRef)) {
          setActionError(copy().loadFailed)
          return
        }
        await runAttachRef(res.mediaRef, shot.sessionId)
        return
      }
      if (res?.status === "canceled") {
        setActionError("")
        return
      }
      const errMsg = (res?.error || "").trim()
      if (errMsg.toLowerCase().includes("unavailable")) {
        await runAttachRef(shot.mediaRef, shot.sessionId)
        return
      }
      if (errMsg) {
        setActionError(errMsg)
      }
    } catch (err: any) {
      if (disposed) return
      const msg = String(err?.message || err || "")
      if (msg.toLowerCase().includes("unavailable")) {
        await runAttachRef(shot.mediaRef, shot.sessionId)
        return
      }
      setActionError(msg || copy().loadFailed)
    }
  }

  const handleMenuAction = (actionId: string, index: number, shot: CardShot, el: any) => {
    switch (actionId) {
      case "open-tab":
        void runOpenTab(index, shot, el)
        break
      case "add-chat":
        void runAttachRef(shot.mediaRef, shot.sessionId)
        break
      case "copy":
        void runCopy(shot, false)
        break
      case "annotate":
        void runAnnotate(shot)
        break
      case "reveal":
        void runReveal(shot)
        break
      case "download":
        void runSaveAs(shot)
        break
    }
  }

  const lightboxItemsJSON = createMemo(() => {
    const shots = state().shots
    if (shots.length === 0) return "[]"
    const radius = th().radiusCard
    return JSON.stringify(
      shots.map((sh) => ({
        mediaRef: sh.mediaRef,
        fallbackRef: sh.thumbRef || sh.mediaRef,
        title: shotTitle(sh),
        originRect: rectToJSON(readShotBounds(sh.id)),
        originRadius: radius,
      })),
    )
  })

  const currentLightboxShot = () => {
    const shots = state().shots
    const idx = lightboxIndex()
    if (idx >= 0 && idx < shots.length) return shots[idx]
    return shots[0]
  }

  return (
    <Column
      key={cardKey}
      style={{
        width: "fill",
        paddingTop: 2,
        paddingBottom: 2,
        gap: 8,
        align: "start",
      }}
    >
      <Show when={() => phase() === "generating"}>
        <Column key={`${cardKey}-gen`} style={{ width: "fill", gap: 8, align: "start" }}>
          <Text
            key={`${cardKey}-gen-cap`}
            style={{
              fontSize: 12.5,
              singleLine: true,
              color: () => th().inkMuted,
            }}
          >
            {() => generatingCaption()}
          </Text>

          <Row
            key={`${cardKey}-row-gen`}
            style={{
              width: "fill",
              wrap: true,
              gap: 8,
              align: "start",
            }}
          >
            <For each={() => generatingIndices()}>
              {(idx: number) => (
                <GeneratingTile
                  cardKey={cardKey}
                  index={idx}
                  isLast={() => idx === runningInfo().count - 1}
                  dims={generatingDims}
                  progressPctText={progressPctText}
                  theme={th}
                  reducedMotion={reducedMotion}
                  animate={() => phase() === "generating" && surfaceActive()}
                  copy={copy}
                />
              )}
            </For>
          </Row>
        </Column>
      </Show>

      <Show when={() => phase() === "completed"}>
        <Column key={`${cardKey}-done`} style={{ width: "fill", gap: 8, align: "start" }}>
          <Show when={() => completedCaption() !== ""}>
            <Text
              key={`${cardKey}-done-cap`}
              style={{
                fontSize: 12.5,
                singleLine: true,
                color: () => th().inkMuted,
              }}
            >
              {() => completedCaption()}
            </Text>
          </Show>

          <Row
            key={`${cardKey}-row`}
            style={{
              width: "fill",
              wrap: true,
              gap: 8,
              align: "start",
            }}
          >
            <For each={() => state().shots} key={(sh: CardShot) => sh.id}>
              {(shot: CardShot, idxAccessor: () => number) => (
                <CompletedShotTile
                  cardKey={cardKey}
                  index={idxAccessor}
                  shot={shot}
                  fallbackRatio={() => runningInfo().ratio}
                  maxWidth={maxWidth}
                  copy={copy}
                  theme={th}
                  onRegisterTile={(shotId, el) => {
                    if (el) tileEls.set(shotId, el)
                  }}
                  onOpenLightbox={openLightboxAt}
                  onEdit={(sh) => void runAnnotate(sh)}
                  onDownload={(sh) => void runSaveAs(sh)}
                  onMenuAction={handleMenuAction}
                />
              )}
            </For>
          </Row>
        </Column>
      </Show>

      <Show when={() => phase() === "error"}>
        <Row
          key={`${cardKey}-err`}
          style={{
            maxWidth: 420,
            paddingTop: 10,
            paddingBottom: 10,
            paddingLeft: 12,
            paddingRight: 12,
            gap: 10,
            borderWidth: 1,
            align: "start",
            radius: () => th().radiusCard,
            background: () => withAlpha(th().card, 0.3),
            borderColor: () => th().line,
          }}
        >
          <Box style={{ paddingTop: 2, noShrink: true }}>
            <PlumeIcon name="image" size={16} color={() => th().inkFaint} />
          </Box>
          <Column style={{ minWidth: 0, gap: 2 }}>
            <Text
              style={{
                fontSize: 13.5,
                color: () => th().ink,
              }}
            >
              {() => errorDisplay().title}
            </Text>
            <Show when={() => errorDisplay().note !== ""}>
              <Text
                tooltip={() => errorDisplay().detail || errorDisplay().note}
                style={{
                  fontSize: 12,
                  lineHeight: 1.45,
                  color: () => th().inkFaint,
                }}
              >
                {() => errorDisplay().note}
              </Text>
            </Show>
          </Column>
        </Row>
      </Show>

      <Show when={() => actionError() !== ""}>
        <Row
          key={`${cardKey}-act-err`}
          style={{
            maxWidth: 420,
            paddingTop: 6,
            paddingBottom: 6,
            paddingLeft: 10,
            paddingRight: 10,
            gap: 6,
            align: "center",
            borderWidth: 1,
            radius: () => th().radiusSM,
            background: () => withAlpha(th().danger, 0.1),
            borderColor: () => withAlpha(th().danger, 0.35),
          }}
        >
          <PlumeIcon name="circle-alert" size={13} color={() => th().danger} />
          <Text
            style={{
              fontSize: 12,
              lineHeight: 1.4,
              grow: 1,
              minWidth: 0,
              color: () => th().danger,
            }}
          >
            {() => actionError()}
          </Text>
        </Row>
      </Show>

      <PlumeLightbox
        key={`${cardKey}-lb`}
        open={() => lightboxOpen() && phase() === "completed" && state().shots.length > 0}
        index={lightboxIndex}
        items={lightboxItemsJSON}
        originRect={lightboxOriginRect}
        originRadius={() => th().radiusCard}
        fallbackMaxSide={CARD_THUMB_MAX_SIDE}
        immediateClose={lightboxImmediateClose}
        copied={() => {
          const cur = currentLightboxShot()
          return Boolean(cur && lightboxCopiedShotId() !== "" && lightboxCopiedShotId() === cur.id)
        }}
        onClose={closeLightboxAnimated}
        onIndexChange={(nextIdx: number) => {
          setLightboxCopiedShotId("")
          setLightboxIndex(nextIdx)
          setLightboxOriginRect(rectToJSON(readTileBounds(nextIdx)))
        }}
        onAnnotate={(idx: number) => {
          const target = state().shots[idx] || currentLightboxShot()
          closeLightboxImmediate()
          if (target) void runAnnotate(target)
        }}
        onCopy={(idx: number) => {
          const target = state().shots[idx] || currentLightboxShot()
          if (target) void runCopy(target, true)
        }}
        onSaveAs={(idx: number) => {
          const target = state().shots[idx] || currentLightboxShot()
          if (target) void runSaveAs(target)
        }}
      />

      <PlumeImageFlight
        key={`${cardKey}-flight`}
        phase={() => flight().phase}
        flightKey={() => flight().flightKey}
        mediaRef={() => flight().mediaRef}
        fallbackRef={() => flight().fallbackRef}
        fallbackMaxSide={CARD_THUMB_MAX_SIDE}
        from={() => flight().from}
        to={() => flight().to}
        fromRadius={() => flight().fromRadius}
        toRadius={() => flight().toRadius}
        overlay={true}
        zIndex={75}
        onSettled={() => setFlight(IDLE_FLIGHT)}
      />
    </Column>
  )
}
