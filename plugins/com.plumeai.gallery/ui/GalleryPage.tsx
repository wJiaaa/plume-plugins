import { Box, Show, createMemo, createSignal, onCleanup } from "mygo/ui"
import { PlumeConfirmDialog, PlumeImageFlight, onEvent, useSignal } from "mygo/go"
import { GalleryAlbum } from "./GalleryAlbum"
import { GalleryDetail } from "./GalleryDetail"
import { GalleryLightbox } from "./GalleryLightbox"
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
  type DaySection,
  type FlightState,
} from "./layout"
import {
  computeDetailCloseFlight,
  computeDetailOpenFlight,
  computeLightboxFlight,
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
  const [actionNotice, setActionNotice] = createSignal<string>("")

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
  let noticeTimer: any = null
  let albumEl: any = null
  let detailStageEl: any = null
  const tileEls = new Map<string, any>()

  onCleanup(() => {
    disposed = true
    if (noticeTimer) clearTimeout(noticeTimer)
    tileEls.clear()
  })

  const showNotice = (msg: string) => {
    const clean = (msg || "").trim()
    if (!clean) return
    setActionNotice(clean)
    if (noticeTimer) clearTimeout(noticeTimer)
    noticeTimer = setTimeout(() => {
      if (!disposed) setActionNotice("")
    }, 2400)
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
          setLightboxOpen(false)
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
    setLightboxOpen(false)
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

  const openLightboxFromStage = () => {
    const cur = openItem()
    if (!cur) return
    setLightboxOpen(true)
    setFlight(
      computeLightboxFlight({
        mode: "open",
        item: cur,
        fromRect: readDetailStageRect(cur),
        origin: surfaceOriginRect(),
        albumEl,
        theme: th(),
        reducedMotion: reducedMotion(),
        seq: ++flightSeq,
      }),
    )
  }

  const closeLightboxAnimated = (fromRect: RectBox) => {
    const cur = openItem()
    setLightboxOpen(false)
    setFlight(
      cur
        ? computeLightboxFlight({
            mode: "close",
            item: cur,
            fromRect,
            toRect: readDetailStageRect(cur),
            origin: surfaceOriginRect(),
            albumEl,
            theme: th(),
            reducedMotion: reducedMotion(),
            seq: ++flightSeq,
          })
        : IDLE_FLIGHT,
    )
  }

  const stepItem = (delta: number) => {
    const cur = openItem()
    const list = visibleItems()
    if (!cur || list.length <= 1) return
    const idx = list.findIndex((it) => it.id === cur.id)
    if (idx >= 0) openDetailSettled(list[(idx + delta + list.length) % list.length])
  }

  const mediaActions = createGalleryMediaActions({ copy, showNotice, setErrorText })

  const runAnnotate = async (item: GalleryItem) => {
    if (!item?.mediaRef) return
    setErrorText("")
    try {
      const res = await invokeGalleryAnnotate(item.mediaRef)
      if (disposed) return
      if (res?.status === "saved" && res.mediaRef) {
        setMarkedMediaRef(res.mediaRef)
        void loadList(true)
        const cur = openItem()
        if (cur) void loadDetail(cur)
      } else if (res?.status === "error" && res.error) {
        setErrorText(res.error)
      }
    } catch (err: any) {
      if (!disposed) setErrorText(String(err?.message || err || "Annotate failed"))
    }
  }

  const runSubmitEdit = async (item: GalleryItem, rawText: string) => {
    if (editSubmitting()) return
    const text = (rawText || "").trim()
    const marked = markedMediaRef().trim()
    if (!text && !marked) return
    setEditSubmitting(true)
    setErrorText("")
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
        showNotice(res.message || (res.status === "drafted" ? copy().statusDrafted : copy().statusSent))
      }
    } catch (err: any) {
      if (!disposed) setErrorText(String(err?.message || err || "Edit submission failed"))
    } finally {
      if (!disposed) setEditSubmitting(false)
    }
  }

  const confirmDelete = async () => {
    const target = pendingDelete()
    if (!target || deleting()) return
    setDeleting(true)
    setErrorText("")
    try {
      const res = await invokeGalleryDelete(target)
      if (disposed) return
      setPendingDelete(null)
      if (res?.ok) {
        if (openItemId() === target.id) {
          setLightboxOpen(false)
          setOpenItemId("")
          setDetailData(null)
          setEditDraft("")
          setMarkedMediaRef("")
        }
        showNotice(res.message || copy().statusDeleted)
        void loadList(true)
      }
    } catch (err: any) {
      if (!disposed) setErrorText(String(err?.message || err || "Delete failed"))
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
          hideStage={() => flight().hideDetailStage || lightboxOpen()}
          lightboxOpen={lightboxOpen}
          confirmDeleteOpen={() => Boolean(pendingDelete())}
          editDraft={editDraft}
          markedMediaRef={markedMediaRef}
          editSubmitting={editSubmitting}
          actionNotice={actionNotice}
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

      <Show when={() => lightboxOpen() && Boolean(openItem())}>
        <GalleryLightbox
          item={() => openItem()!}
          shownList={visibleItems}
          availWidth={availWidth}
          availHeight={availHeight}
          surfaceOrigin={surfaceOriginRect}
          hideImage={() => flight().hideLightboxImg}
          copy={copy}
          theme={th}
          onClose={closeLightboxAnimated}
          onStep={stepItem}
          onAnnotate={(it) => {
            setLightboxOpen(false)
            setFlight(IDLE_FLIGHT)
            void runAnnotate(it)
          }}
          onCopy={mediaActions.copyImage}
          onSaveAs={(it) => void mediaActions.saveAs(it)}
        />
      </Show>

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
