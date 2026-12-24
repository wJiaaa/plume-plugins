import { Box, Show, createEffect, createMemo, createSignal, onCleanup } from "mygo/ui"
import { PlumeConfirmDialog, PlumeHost, PlumeImageFlight, PlumeLightbox, onEvent, useSignal } from "mygo/go"
import { GalleryAlbum } from "./GalleryAlbum"
import { GalleryDetail } from "./GalleryDetail"
import { copyForLocale } from "./i18n"
import {
  GALLERY_GRID_GAP,
  GALLERY_MAX_CONTENT_WIDTH,
  GALLERY_NARROW_BREAKPOINT,
  GALLERY_PANEL_DEFAULT_W,
  GALLERY_TARGET_NARROW,
  GALLERY_TARGET_WIDE,
  GALLERY_TILE_THUMB,
  IDLE_FLIGHT,
  aspectOfItem,
  buildFilterChips,
  buildSessionOptionsJSON,
  clampPanelWidth,
  estimateStageRectFor,
  groupByLocalDay,
  isValidRect,
  justifyRows,
  lookupGalleryItem,
  matchesGalleryFilter,
  rectToJSON,
  type DaySection,
  type FlightState,
} from "./layout"
import {
  computeDetailCloseFlight,
  computeDetailOpenFlight,
  createGalleryMediaActions,
  fetchGalleryDetail,
  fetchGalleryList,
  fetchGalleryPanelWidth,
  invokeGalleryAnnotate,
  invokeGalleryDelete,
  invokeGalleryEditSend,
  loadGalleryCache,
  saveGalleryCache,
  saveGalleryPanelWidth,
} from "./rpc"
import { defaultTheme, type ThemeTokens } from "./theme"
import type {
  GalleryCategory,
  GalleryDetailResponse,
  GalleryItem,
  GalleryViewCache,
  RectBox,
  SessionOption,
} from "./types"

export default function GalleryPage() {
  const [hostLocale] = useSignal<string>("locale")
  const [themeSig] = useSignal<ThemeTokens>("theme")
  const [reducedMotionSig] = useSignal<boolean>("reducedMotion")
  const [surfaceVisible] = useSignal<boolean>("surfaceVisible")
  const [surfaceWidthSig] = useSignal<number>("surfaceWidth")
  const [surfaceHeightSig] = useSignal<number>("surfaceHeight")

  const th = () => themeSig() || defaultTheme
  const copy = createMemo(() => copyForLocale(hostLocale()))
  const reducedMotion = () => Boolean(reducedMotionSig())
  const availWidth = () => {
    const w = surfaceWidthSig()
    return w && w > 0 ? w : 1080
  }
  const availHeight = () => {
    const h = surfaceHeightSig()
    return h && h > 0 ? h : 720
  }
  const narrow = createMemo(() => availWidth() < GALLERY_NARROW_BREAKPOINT)

  const cached = loadGalleryCache()
  const [allItems, setAllItems] = createSignal<GalleryItem[]>(
    Array.isArray(cached?.items) ? cached!.items! : [],
  )
  const [serverFilteredItems, setServerFilteredItems] = createSignal<GalleryItem[] | null>(null)
  const [counts, setCounts] = createSignal<Record<string, number>>(
    cached?.counts || { all: 0, generated: 0, annotated: 0, screenshot: 0 },
  )
  const [sessions, setSessions] = createSignal<SessionOption[]>(
    Array.isArray(cached?.sessions) ? cached!.sessions! : [],
  )
  const [emptyLibrary, setEmptyLibrary] = createSignal<boolean>(
    cached?.emptyLibrary !== undefined ? Boolean(cached.emptyLibrary) : false,
  )
  const [hasMore, setHasMore] = createSignal<boolean>(Boolean(cached?.hasMore))
  const [loadingList, setLoadingList] = createSignal<boolean>(!cached)
  const [errorText, setErrorText] = createSignal<string>("")

  const [category, setCategory] = createSignal<GalleryCategory>("all")
  const [selectedSession, setSelectedSession] = createSignal<string>("")
  const [searchQuery, setSearchQuery] = createSignal<string>("")

  const [panelWidth, setPanelWidth] = createSignal<number>(
    cached?.panelWidth && cached.panelWidth >= 280 ? cached.panelWidth : GALLERY_PANEL_DEFAULT_W,
  )
  const [openItemId, setOpenItemId] = createSignal<string>("")
  const [detailVisitSeq, setDetailVisitSeq] = createSignal<number>(0)
  const [detailData, setDetailData] = createSignal<GalleryDetailResponse | null>(null)
  const [lightboxOpen, setLightboxOpen] = createSignal<boolean>(false)
  const [lightboxOwningStage, setLightboxOwningStage] = createSignal<boolean>(false)
  const [lightboxOriginRect, setLightboxOriginRect] = createSignal<string>("")
  const [lightboxImmediateClose, setLightboxImmediateClose] = createSignal<boolean>(false)
  const [lightboxCopiedItemId, setLightboxCopiedItemId] = createSignal<string>("")
  const [editDraft, setEditDraft] = createSignal<string>("")
  const [markedMediaRef, setMarkedMediaRef] = createSignal<string>("")
  const [editSubmitting, setEditSubmitting] = createSignal<boolean>(false)
  const [pendingDelete, setPendingDelete] = createSignal<GalleryItem | null>(null)
  const [deleting, setDeleting] = createSignal<boolean>(false)
  const [flight, setFlight] = createSignal<FlightState>(IDLE_FLIGHT)

  let disposed = false
  let listGen = 0
  let filterGen = 0
  let detailGen = 0
  let flightSeq = 0
  let lbCopyTimer: any = null
  let albumEl: any = null
  let detailStageEl: any = null
  const tileEls = new Map<string, any>()

  onCleanup(() => {
    disposed = true
    if (lbCopyTimer) clearTimeout(lbCopyTimer)
    tileEls.clear()
  })

  const notifyHost = (msg: string, tone: "info" | "success" | "warning" | "error" = "info") => {
    const clean = (msg || "").trim()
    if (!clean) return
    ;(PlumeHost as any).notify?.(clean, tone)
  }

  const closeLightboxImmediate = () => {
    setLightboxImmediateClose(true)
    setLightboxOpen(false)
    setLightboxOwningStage(false)
    setLightboxCopiedItemId("")
  }

  const persistCache = (patch?: Partial<GalleryViewCache>) => {
    saveGalleryCache({
      items: allItems().slice(0, 200),
      counts: counts(),
      sessions: sessions(),
      emptyLibrary: emptyLibrary(),
      hasMore: hasMore(),
      panelWidth: panelWidth(),
      ...(patch || {}),
    })
  }

  const findItemById = (id: string): GalleryItem | null =>
    lookupGalleryItem(id, detailData()?.item, detailData()?.family, allItems(), serverFilteredItems())

  const openItem = createMemo<GalleryItem | null>(() => {
    const id = openItemId()
    return id ? findItemById(id) : null
  })

  const visibleItems = createMemo<GalleryItem[]>(() => {
    const cat = category()
    const sid = selectedSession()
    const q = searchQuery()
    const srv = serverFilteredItems()
    if (hasMore() && srv !== null && (cat !== "all" || sid !== "" || q.trim() !== "")) {
      return srv
    }
    return allItems().filter((it) => matchesGalleryFilter(it, cat, sid, q))
  })

  const gridWidth = createMemo(() => {
    const padX = narrow() ? 16 : 32
    const inner = Math.min(GALLERY_MAX_CONTENT_WIDTH, availWidth()) - 2 * padX
    return Math.max(200, Math.floor(inner / 4) * 4)
  })

  const daySections = createMemo(() => {
    const gw = gridWidth()
    const targetH = narrow() ? GALLERY_TARGET_NARROW : GALLERY_TARGET_WIDE
    return groupByLocalDay(visibleItems()).map((sec: DaySection) => ({
      sec,
      rows: justifyRows(
        sec.items.map((it) => aspectOfItem(it.width, it.height, it.aspectRatio)),
        gw,
        targetH,
        GALLERY_GRID_GAP,
      ),
    }))
  })

  const sessionOptionsJSON = createMemo(() => buildSessionOptionsJSON(sessions(), copy()))

  const loadPanelWidth = async () => {
    try {
      const w = await fetchGalleryPanelWidth()
      if (!disposed && w !== null) setPanelWidth(clampPanelWidth(w, availWidth()))
    } catch {
      // keep default panel width
    }
  }

  const commitPanelWidth = async (w: number) => {
    const clamped = clampPanelWidth(w, availWidth())
    setPanelWidth(clamped)
    persistCache({ panelWidth: clamped })
    try {
      const saved = await saveGalleryPanelWidth(clamped)
      if (!disposed && saved !== null) setPanelWidth(clampPanelWidth(saved, availWidth()))
    } catch (err: any) {
      if (!disposed) setErrorText(String(err?.message || err || "Failed to save panel width"))
    }
  }

  const loadDetail = async (item: GalleryItem) => {
    if (!item || !item.mediaRef) return
    const gen = ++detailGen
    try {
      const res = await fetchGalleryDetail(item)
      if (!disposed && gen === detailGen && res?.item?.id) setDetailData(res)
    } catch (err: any) {
      if (!disposed && gen === detailGen) {
        setErrorText(String(err?.message || err || "Failed to load image details"))
      }
    }
  }

  const runServerFilterIfNeeded = async () => {
    if (!hasMore()) {
      setServerFilteredItems(null)
      return
    }
    const cat = category()
    const sid = selectedSession()
    const q = searchQuery().trim()
    if (cat === "all" && !sid && !q) {
      setServerFilteredItems(null)
      return
    }
    const gen = ++filterGen
    try {
      const res = await fetchGalleryList({ kind: cat, sessionId: sid, query: q })
      if (disposed || gen !== filterGen) return
      setServerFilteredItems(Array.isArray(res?.items) ? res.items : [])
      if (res?.counts) setCounts(res.counts)
      if (Array.isArray(res?.sessions)) setSessions(res.sessions)
    } catch (err: any) {
      if (!disposed && gen === filterGen) {
        setErrorText(String(err?.message || err || "Search failed"))
      }
    }
  }

  const loadList = async (silent = false, initial = false) => {
    const gen = ++listGen
    if (!initial) {
      if (!silent) setLoadingList(true)
      setErrorText("")
    }
    try {
      const res = await fetchGalleryList()
      if (disposed || gen !== listGen) return
      const items = Array.isArray(res?.items) ? res.items : []
      setAllItems(items)
      setHasMore(Boolean(res?.hasMore))
      setEmptyLibrary(Boolean(res?.emptyLibrary))
      if (res?.counts) setCounts(res.counts)
      setSessions(Array.isArray(res?.sessions) ? res.sessions : [])
      setLoadingList(false)
      persistCache({
        items: items.slice(0, 200),
        counts: res?.counts,
        sessions: res?.sessions,
        emptyLibrary: Boolean(res?.emptyLibrary),
        hasMore: Boolean(res?.hasMore),
      })

      const curOpen = openItemId()
      if (curOpen) {
        const refreshed = items.find((it) => it.id === curOpen) || findItemById(curOpen)
        if (!refreshed) {
          closeLightboxImmediate()
          setOpenItemId("")
          setDetailData(null)
        } else {
          void loadDetail(refreshed)
        }
      }
      if (Boolean(res?.hasMore) && (category() !== "all" || selectedSession() !== "" || searchQuery().trim() !== "")) {
        void runServerFilterIfNeeded()
      }
    } catch (err: any) {
      if (disposed || gen !== listGen) return
      setLoadingList(false)
      setErrorText(String(err?.message || err || "Failed to load gallery"))
    }
  }

  void loadPanelWidth()
  void loadList(Boolean(cached), true)

  const unsubUpdated = onEvent("gallery.updated", () => {
    if (!disposed) void loadList(true)
  })
  onCleanup(() => unsubUpdated?.())

  // 保活页从隐藏切回可见时静默增量刷新，及时同步离页期间主对话生图或截屏写入的新资产。
  let prevVisible = surfaceVisible()
  createEffect(() => {
    const vis = surfaceVisible()
    const was = prevVisible
    prevVisible = vis
    if (vis && !was && !disposed) {
      void loadList(true)
    }
  })

  const surfaceOriginRect = (): RectBox => {
    const b: RectBox | null = albumEl?.bounds?.() || null
    if (isValidRect(b)) return { x: b.x, y: b.y, width: b.width, height: b.height }
    return { x: 0, y: 0, width: availWidth(), height: availHeight() }
  }

  const readDetailStageRect = (item: GalleryItem): RectBox => {
    const b: RectBox | null = detailStageEl?.bounds?.() || null
    return isValidRect(b) ? b : estimateStageRectFor(item, surfaceOriginRect(), panelWidth())
  }

  const openDetailFromTile = (item: GalleryItem, tileEl: any) => {
    setEditDraft("")
    setMarkedMediaRef("")
    setDetailVisitSeq((n) => n + 1)
    setOpenItemId(item.id)
    void loadDetail(item)
    setFlight(
      computeDetailOpenFlight({
        item,
        tileEl,
        albumEl,
        origin: surfaceOriginRect(),
        panelWidth: panelWidth(),
        theme: th(),
        reducedMotion: reducedMotion(),
        seq: ++flightSeq,
      }),
    )
  }

  const openDetailSettled = (item: GalleryItem) => {
    setMarkedMediaRef("")
    setDetailVisitSeq((n) => n + 1)
    setOpenItemId(item.id)
    setFlight(IDLE_FLIGHT)
    void loadDetail(item)
  }

  const closeDetailAnimated = () => {
    const cur = openItem()
    closeLightboxImmediate()
    const fromRect = cur ? readDetailStageRect(cur) : { x: 0, y: 0, width: 0, height: 0 }
    setOpenItemId("")
    setDetailData(null)
    setEditDraft("")
    setMarkedMediaRef("")
    setFlight(
      cur
        ? computeDetailCloseFlight({
            item: cur,
            fromRect,
            tileEl: tileEls.get(cur.id),
            albumEl,
            theme: th(),
            reducedMotion: reducedMotion(),
            seq: ++flightSeq,
          })
        : IDLE_FLIGHT,
    )
  }

  const lightboxItems = createMemo<GalleryItem[]>(() => {
    const cur = openItem()
    if (!cur) return []
    const list = visibleItems()
    if (list.some((it) => it.id === cur.id)) return list
    return [cur]
  })

  const lightboxIndex = createMemo(() => {
    const cur = openItem()
    if (!cur) return 0
    const idx = lightboxItems().findIndex((it) => it.id === cur.id)
    return idx >= 0 ? idx : 0
  })

  const lightboxItemsJSON = createMemo(() => {
    const list = lightboxItems()
    if (list.length === 0) return "[]"
    return JSON.stringify(
      list.map((it) => ({
        mediaRef: it.mediaRef,
        fallbackRef: it.thumbRef || it.mediaRef,
        title: (it.userPrompt || it.prompt || it.id || "").trim(),
      })),
    )
  })

  const openLightboxFromStage = () => {
    const cur = openItem()
    if (!cur) return
    setLightboxOriginRect(rectToJSON(readDetailStageRect(cur)))
    setLightboxImmediateClose(false)
    setLightboxOwningStage(true)
    setLightboxOpen(true)
  }

  const closeLightboxAnimated = () => {
    const cur = openItem()
    if (cur) setLightboxOriginRect(rectToJSON(readDetailStageRect(cur)))
    setLightboxImmediateClose(false)
    setLightboxOpen(false)
  }

  const handleLightboxIndexChange = (nextIdx: number) => {
    const list = lightboxItems()
    if (nextIdx < 0 || nextIdx >= list.length) return
    const next = list[nextIdx]
    if (!next || next.id === openItemId()) return
    setLightboxCopiedItemId("")
    openDetailSettled(next)
  }

  const handleLightboxCopy = async (idx: number) => {
    const target = lightboxItems()[idx] || openItem()
    if (!target) return
    const ok = await mediaActions.copyImage(target)
    if (!disposed && ok) {
      setLightboxCopiedItemId(target.id)
      if (lbCopyTimer) clearTimeout(lbCopyTimer)
      lbCopyTimer = setTimeout(() => {
        if (lightboxCopiedItemId() === target.id) setLightboxCopiedItemId("")
      }, 1500)
    }
  }

  const handleLightboxSaveAs = (idx: number) => {
    const target = lightboxItems()[idx] || openItem()
    if (target) void mediaActions.saveAs(target)
  }

  const handleLightboxAnnotate = (idx: number) => {
    const target = lightboxItems()[idx] || openItem()
    closeLightboxImmediate()
    if (target) void runAnnotate(target)
  }

  const stepItem = (delta: number) => {
    const cur = openItem()
    const list = visibleItems()
    if (!cur || list.length <= 1) return
    const idx = list.findIndex((it) => it.id === cur.id)
    if (idx >= 0) openDetailSettled(list[(idx + delta + list.length) % list.length])
  }

  const mediaActions = createGalleryMediaActions({ copy, notifyHost })

  const runAnnotate = async (item: GalleryItem) => {
    if (!item?.mediaRef) return
    try {
      const res = await invokeGalleryAnnotate(item.mediaRef)
      if (disposed) return
      if (res?.status === "saved" && res.mediaRef) {
        setMarkedMediaRef(res.mediaRef)
        void loadList(true)
        const cur = openItem()
        if (cur) void loadDetail(cur)
      } else if (res?.status === "error" && res.error) {
        notifyHost(res.error, "error")
      }
    } catch (err: any) {
      if (!disposed) notifyHost(String(err?.message || err || "Annotate failed"), "error")
    }
  }

  const runSubmitEdit = async (item: GalleryItem, rawText: string) => {
    if (editSubmitting()) return
    const text = (rawText || "").trim()
    const marked = markedMediaRef().trim()
    if (!text && !marked) return
    setEditSubmitting(true)
    try {
      const res = await invokeGalleryEditSend({
        item,
        markedMediaRef: marked,
        sessionId: detailData()?.openSessionId || item.sessionId || "",
        text,
      })
      if (disposed) return
      if (res?.ok) {
        setEditDraft("")
        setMarkedMediaRef("")
        notifyHost(res.message || (res.status === "drafted" ? copy().statusDrafted : copy().statusSent), "info")
      }
    } catch (err: any) {
      if (!disposed) notifyHost(String(err?.message || err || "Edit submission failed"), "error")
    } finally {
      if (!disposed) setEditSubmitting(false)
    }
  }

  const confirmDelete = async () => {
    const target = pendingDelete()
    if (!target || deleting()) return
    setDeleting(true)
    try {
      const res = await invokeGalleryDelete(target)
      if (disposed) return
      setPendingDelete(null)
      if (res?.ok) {
        if (openItemId() === target.id) {
          closeLightboxImmediate()
          setOpenItemId("")
          setDetailData(null)
          setEditDraft("")
          setMarkedMediaRef("")
        }
        notifyHost(res.message || copy().statusDeleted, "success")
        void loadList(true)
      }
    } catch (err: any) {
      if (!disposed) notifyHost(String(err?.message || err || "Delete failed"), "error")
    } finally {
      if (!disposed) setDeleting(false)
    }
  }

  const filterChips = createMemo(() => buildFilterChips(copy(), counts()))
  const hasActiveFilter = createMemo(
    () => category() !== "all" || selectedSession() !== "" || searchQuery().trim() !== "",
  )

  return (
    <Box
      key="gallery-page"
      style={{
        position: "relative",
        width: "fill",
        height: "fill",
        background: () => th().shell,
      }}
    >
      <GalleryAlbum
        narrow={narrow}
        availWidth={availWidth}
        inactive={() => Boolean(openItem())}
        allItems={allItems}
        visibleItems={visibleItems}
        daySections={daySections}
        counts={counts}
        sessions={sessions}
        sessionOptionsJSON={sessionOptionsJSON}
        filterChips={filterChips}
        category={category}
        selectedSession={selectedSession}
        searchQuery={searchQuery}
        hasActiveFilter={hasActiveFilter}
        emptyLibrary={emptyLibrary}
        loadingList={loadingList}
        errorText={errorText}
        openItemId={openItemId}
        hiddenTileId={() => flight().hiddenTileId}
        copy={copy}
        theme={th}
        onAlbumRef={(el) => {
          albumEl = el
        }}
        onRegisterTileRef={(id, el) => {
          if (el) tileEls.set(id, el)
        }}
        onOpenTile={openDetailFromTile}
        onUpdateCategory={(next) => {
          setCategory(next)
          void runServerFilterIfNeeded()
        }}
        onUpdateSession={(next) => {
          setSelectedSession(next)
          void runServerFilterIfNeeded()
        }}
        onUpdateSearch={(next) => {
          setSearchQuery(next)
          void runServerFilterIfNeeded()
        }}
        onClearAllFilters={() => {
          setCategory("all")
          setSelectedSession("")
          setSearchQuery("")
          setServerFilteredItems(null)
        }}
        onRetryLoad={() => void loadList(false)}
        onDismissError={() => setErrorText("")}
      />

      <Show when={() => Boolean(openItem())}>
        <GalleryDetail
          item={() => openItem()!}
          visitSeq={detailVisitSeq}
          detail={detailData}
          shownList={visibleItems}
          narrow={narrow}
          availWidth={availWidth}
          availHeight={availHeight}
          panelWidth={() => clampPanelWidth(panelWidth(), availWidth())}
          hideStage={() => flight().hideDetailStage || lightboxOwningStage()}
          lightboxOpen={lightboxOpen}
          confirmDeleteOpen={() => Boolean(pendingDelete())}
          editDraft={editDraft}
          markedMediaRef={markedMediaRef}
          editSubmitting={editSubmitting}
          copy={copy}
          theme={th}
          onStageRef={(el) => {
            detailStageEl = el
          }}
          onClose={closeDetailAnimated}
          onStep={stepItem}
          onSelectLineageItem={openDetailSettled}
          onOpenLightbox={openLightboxFromStage}
          onPanelWidthPreview={(w) => setPanelWidth(clampPanelWidth(w, availWidth()))}
          onPanelWidthCommit={(w) => void commitPanelWidth(w)}
          onOpenSession={(sid, it) => void mediaActions.openSession(sid, it)}
          onCopyImage={mediaActions.copyImage}
          onSaveAs={(it) => void mediaActions.saveAs(it)}
          onReveal={(it) => void mediaActions.reveal(it)}
          onAttach={(it) => void mediaActions.attach(it)}
          onAskDelete={(it) => setPendingDelete(it)}
          onDraftChange={setEditDraft}
          onAnnotate={(it) => void runAnnotate(it)}
          onClearMarked={() => setMarkedMediaRef("")}
          onSubmitEdit={(it, text) => void runSubmitEdit(it, text)}
        />
      </Show>

      <PlumeLightbox
        key="gallery-lightbox"
        open={() => lightboxOpen() && Boolean(openItem())}
        index={lightboxIndex}
        items={lightboxItemsJSON}
        originRect={lightboxOriginRect}
        originRadius={() => th().radiusCard}
        fallbackMaxSide={GALLERY_TILE_THUMB}
        immediateClose={lightboxImmediateClose}
        copied={() => lightboxCopiedItemId() !== "" && lightboxCopiedItemId() === (openItem()?.id || "")}
        onClose={closeLightboxAnimated}
        onCloseComplete={() => setLightboxOwningStage(false)}
        onIndexChange={handleLightboxIndexChange}
        onAnnotate={handleLightboxAnnotate}
        onCopy={(idx: number) => void handleLightboxCopy(idx)}
        onSaveAs={handleLightboxSaveAs}
      />

      <PlumeImageFlight
        key="gallery-shared-flight"
        phase={() => flight().phase}
        flightKey={() => flight().flightKey}
        mediaRef={() => flight().mediaRef}
        fallbackRef={() => flight().fallbackRef}
        fallbackMaxSide={GALLERY_TILE_THUMB}
        from={() => flight().from}
        to={() => flight().to}
        clipViewport={() => flight().clipViewport}
        fromRadius={() => flight().fromRadius}
        toRadius={() => flight().toRadius}
        overlay={true}
        zIndex={75}
        onSettled={() => setFlight(IDLE_FLIGHT)}
      />
      <PlumeConfirmDialog
        key="gallery-delete-confirm"
        open={() => Boolean(pendingDelete())}
        title={() => copy().deleteTitle}
        detail={() => copy().deleteDetail}
        icon="trash"
        cancelLabel={() => copy().cancel}
        confirmLabel={() => copy().deleteConfirm}
        confirmTone="danger"
        cancelDisabled={deleting}
        confirmDisabled={deleting}
        onCancel={() => setPendingDelete(null)}
        onConfirm={() => void confirmDelete()}
      />
    </Box>
  )
}
