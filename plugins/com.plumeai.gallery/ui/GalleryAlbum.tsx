import {
  Box,
  Canvas,
  Column,
  For,
  Row,
  Show,
  Text,
  createPath,
  createSignal,
} from "mygo/ui"
import {
  PlumeButton,
  PlumeGradient,
  PlumeIcon,
  PlumeIconButton,
  PlumeImageRef,
  PlumeScrollView,
  PlumeSelect,
  PlumeTextField,
} from "mygo/go"
import type { GalleryCopy } from "./i18n"
import {
  GALLERY_GRID_GAP,
  GALLERY_MAX_CONTENT_WIDTH,
  GALLERY_TILE_THUMB,
  fallbackFilename,
  itemDisplayWords,
  type DaySection,
  type PlacedRow,
  type PlacedTile,
} from "./layout"
import { inkTint, withAlpha, type ThemeTokens } from "./theme"
import type { GalleryCategory, GalleryItem, SessionOption } from "./types"

function drawLayersWhiteIcon(p: any, r: { x: number; y: number; width: number; height: number }) {
  const cx = r.x + r.width / 2
  const w = r.width
  const h = r.height
  const col = "rgba(255,255,255,0.96)"

  const top = createPath().cap("round").join("round")
  top.moveTo(cx, r.y + 1).lineTo(r.x + w - 1, r.y + 3.8).lineTo(cx, r.y + 6.6).lineTo(r.x + 1, r.y + 3.8).close()
  p.strokePath(top, 1.15, col)

  const mid = createPath().cap("round").join("round")
  mid.moveTo(r.x + 1.2, r.y + 6.2).lineTo(cx, r.y + 8.8).lineTo(r.x + w - 1.2, r.y + 6.2)
  p.strokePath(mid, 1.15, col)

  const bot = createPath().cap("round").join("round")
  bot.moveTo(r.x + 1.2, r.y + 8.5).lineTo(cx, r.y + h - 0.8).lineTo(r.x + w - 1.2, r.y + 8.5)
  p.strokePath(bot, 1.15, col)
}

function GalleryTile(props: {
  item: GalleryItem
  width: number
  height: number
  hideForFlight: () => boolean
  copy: () => GalleryCopy
  theme: () => ThemeTokens
  onRegisterRef: (id: string, el: any) => void
  onOpen: (item: GalleryItem, el: any) => void
}) {
  const [hovered, setHovered] = createSignal(false)
  const [focused, setFocused] = createSignal(false)
  let tileEl: any = null

  const active = () => !props.hideForFlight() && (hovered() || focused())
  const words = itemDisplayWords(props.item)
  const sessTitle = (props.item.sessionTitle || "").trim()
  const hasCaption = words.length > 0 || sessTitle.length > 0
  const thumbRef = props.item.thumbRef || props.item.mediaRef

  return (
    <Box
      key={`gtile-${props.item.id}`}
      ref={(el: any) => {
        tileEl = el
        props.onRegisterRef(props.item.id, el)
      }}
      focusable
      label={words || fallbackFilename(props.item.mediaRef)}
      onHover={(inH: boolean) => setHovered(inH)}
      onFocus={(inF: boolean) => setFocused(inF)}
      onClick={() => props.onOpen(props.item, tileEl)}
      style={{
        position: "relative",
        width: props.width,
        height: props.height,
        noShrink: true,
        overflow: "clip",
        cursor: "pointer",
        radius: () => props.theme().radiusBtn,
        background: () => (props.hideForFlight() ? "transparent" : props.theme().card),
      }}
    >
      <Show when={() => !props.hideForFlight()}>
        <Box
          key={`gtile-img-${props.item.id}`}
          passThrough
          style={{
            position: "absolute",
            top: 0,
            left: 0,
            right: 0,
            bottom: 0,
            scale: () => (active() ? 1.03 : 1.0),
            origin: [0.5, 0.5],
          }}
        >
          <PlumeImageRef
            key={`gtile-ref-${props.item.id}`}
            mediaRef={thumbRef}
            maxSide={GALLERY_TILE_THUMB}
            width={props.width}
            height={props.height}
            fit="cover"
            fallbackIcon="none"
            style={{
              borderWidth: 0,
              background: "transparent",
              radius: 0,
            }}
          />
        </Box>

        <Show when={props.item.familySize > 1}>
          <Row
            key={`gtile-chip-${props.item.id}`}
            label={() => props.copy().chainTip(props.item.familySize)}
            tooltip={() => props.copy().chainTip(props.item.familySize)}
            style={{
              position: "absolute",
              top: 8,
              left: 8,
              height: 20,
              paddingLeft: 7,
              paddingRight: 7,
              align: "center",
              gap: 3,
              background: "rgba(0,0,0,0.42)",
              radius: () => props.theme().radiusCard,
            }}
          >
            <Canvas
              passThrough
              style={{ width: 11, height: 11, noShrink: true }}
              onDraw={drawLayersWhiteIcon}
            />
            <Text
              style={{
                fontSize: 11.5,
                fontWeight: "semibold",
                singleLine: true,
                color: "rgba(255,255,255,0.96)",
              }}
            >
              {String(props.item.familySize)}
            </Text>
          </Row>
        </Show>

        <Show when={() => hasCaption && active()}>
          <Box
            key={`gtile-cap-${props.item.id}`}
            passThrough
            style={{
              position: "absolute",
              left: 0,
              right: 0,
              bottom: 0,
            }}
          >
            <PlumeGradient
              from="rgba(0,0,0,0)"
              to="rgba(0,0,0,0.62)"
              angle={180}
              style={{
                position: "absolute",
                top: 0,
                left: 0,
                right: 0,
                bottom: 0,
              }}
            />
            <Column
              passThrough
              style={{
                width: "fill",
                paddingTop: 28,
                paddingRight: 10,
                paddingBottom: 9,
                paddingLeft: 10,
              }}
            >
              <Show when={words.length > 0}>
                <Text
                  style={{
                    fontSize: 12,
                    maxLines: 2,
                    color: "rgba(255,255,255,0.96)",
                  }}
                >
                  {words}
                </Text>
              </Show>
              <Show when={sessTitle.length > 0}>
                <Text
                  style={{
                    marginTop: 2,
                    fontSize: 11,
                    singleLine: true,
                    color: "rgba(255,255,255,0.70)",
                  }}
                >
                  {sessTitle}
                </Text>
              </Show>
            </Column>
          </Box>
        </Show>

        <Box
          key={`gtile-border-${props.item.id}`}
          passThrough
          style={{
            position: "absolute",
            top: 0,
            left: 0,
            right: 0,
            bottom: 0,
            radius: () => props.theme().radiusBtn,
            borderWidth: 1,
            borderColor: () => inkTint(props.theme(), 0.08, 0.12),
          }}
        />
      </Show>
    </Box>
  )
}

export function GalleryAlbum(props: {
  narrow: () => boolean
  availWidth: () => number
  allItems: () => GalleryItem[]
  visibleItems: () => GalleryItem[]
  daySections: () => Array<{ sec: DaySection; rows: PlacedRow[] }>
  counts: () => Record<string, number>
  sessions: () => SessionOption[]
  sessionOptionsJSON: () => string
  filterChips: () => Array<{ id: GalleryCategory; label: string; count: number }>
  category: () => GalleryCategory
  selectedSession: () => string
  searchQuery: () => string
  hasActiveFilter: () => boolean
  emptyLibrary: () => boolean
  loadingList: () => boolean
  errorText: () => string
  openItemId: () => string
  hiddenTileId: () => string
  copy: () => GalleryCopy
  theme: () => ThemeTokens
  onAlbumRef: (el: any) => void
  onRegisterTileRef: (id: string, el: any) => void
  onOpenTile: (item: GalleryItem, el: any) => void
  onUpdateCategory: (next: GalleryCategory) => void
  onUpdateSession: (next: string) => void
  onUpdateSearch: (next: string) => void
  onClearAllFilters: () => void
  onRetryLoad: () => void
  onDismissError: () => void
}) {
  return (
    <Column
      key="gallery-album"
      ref={(el: any) => props.onAlbumRef(el)}
      style={{
        position: "absolute",
        top: 0,
        left: 0,
        right: 0,
        bottom: 0,
      }}
    >
      <PlumeScrollView
        key="gallery-scroll"
        topInset={6}
        bottomInset={6}
        style={{ width: "fill", height: "fill" }}
      >
        <Column key="gallery-center" style={{ width: "fill", align: "center" }}>
          <Column
            key="gallery-content"
            style={{
              width: "fill",
              maxWidth: GALLERY_MAX_CONTENT_WIDTH,
              paddingTop: 24,
              paddingBottom: 40,
              paddingLeft: () => (props.narrow() ? 16 : 32),
              paddingRight: () => (props.narrow() ? 16 : 32),
            }}
          >
            <Row
              key="gallery-header"
              style={{
                width: "fill",
                wrap: true,
                align: "end",
                justify: "between",
                gap: 12,
                paddingBottom: 8,
              }}
            >
              <Column key="gallery-heading" style={{ minWidth: 0 }}>
                <Text
                  style={{
                    fontSize: 22,
                    fontWeight: "semibold",
                    color: () => props.theme().ink,
                  }}
                >
                  {() => props.copy().pageTitle}
                </Text>
                <Text
                  style={{
                    marginTop: 6,
                    fontSize: 13,
                    color: () => props.theme().inkMuted,
                  }}
                >
                  {() =>
                    props.copy().countLabel(
                      props.hasActiveFilter()
                        ? props.visibleItems().length
                        : props.counts().all || props.allItems().length,
                    )
                  }
                </Text>
              </Column>

              <Show
                when={() =>
                  !props.emptyLibrary() && (props.allItems().length > 0 || (props.counts().all || 0) > 0)
                }
              >
                <Box
                  key="gallery-search-wrap"
                  style={{
                    noShrink: true,
                    width: () => {
                      const padX = props.narrow() ? 16 : 32
                      return Math.min(240, Math.max(140, props.availWidth() - 2 * padX))
                    },
                  }}
                >
                  <PlumeTextField
                    key="gallery-search-input"
                    value={() => props.searchQuery()}
                    prefixIcon="search"
                    clearable
                    height={30}
                    placeholder={() => props.copy().searchPlaceholder}
                    onChange={props.onUpdateSearch}
                    onClear={() => props.onUpdateSearch("")}
                    onEscape={() => {
                      if (!props.openItemId() && props.searchQuery()) {
                        props.onUpdateSearch("")
                      }
                    }}
                  />
                </Box>
              </Show>
            </Row>

            <Show
              when={() =>
                !props.emptyLibrary() && (props.allItems().length > 0 || (props.counts().all || 0) > 0)
              }
            >
              <Row
                key="gallery-filters"
                style={{
                  width: "fill",
                  wrap: true,
                  align: "center",
                  justify: "between",
                  gap: 8,
                  paddingTop: 6,
                  paddingBottom: 4,
                }}
              >
                <Row style={{ wrap: true, align: "center", gap: 6 }}>
                  <For each={() => props.filterChips()}>
                    {(chip: { id: GalleryCategory; label: string; count: number }) => {
                      const isSelected = () => props.category() === chip.id
                      return (
                        <PlumeButton
                          key={`gallery-cat-${chip.id}`}
                          text={() => `${chip.label} ${chip.count}`}
                          size="xs"
                          pill
                          tone={() => (isSelected() ? "accent" : "soft")}
                          onClick={() => props.onUpdateCategory(chip.id)}
                        />
                      )
                    }}
                  </For>
                </Row>

                <Show when={() => props.sessions().length > 0}>
                  <PlumeSelect
                    key="gallery-session-filter"
                    label={() => props.copy().sessionFilterLabel}
                    value={() => props.selectedSession()}
                    placeholder={() => props.copy().allSessions}
                    options={() => props.sessionOptionsJSON()}
                    width={200}
                    height={28}
                    onChange={props.onUpdateSession}
                  />
                </Show>
              </Row>
            </Show>

            <Show when={() => props.errorText().length > 0}>
              <Row
                key="gallery-error-banner"
                style={{
                  width: "fill",
                  marginTop: 8,
                  marginBottom: 4,
                  paddingTop: 8,
                  paddingRight: 12,
                  paddingBottom: 8,
                  paddingLeft: 12,
                  gap: 8,
                  align: "center",
                  borderWidth: 1,
                  radius: () => props.theme().radiusBtn,
                  background: () => withAlpha(props.theme().danger, 0.1),
                  borderColor: () => withAlpha(props.theme().danger, 0.32),
                }}
              >
                <Text
                  style={{
                    grow: 1,
                    minWidth: 0,
                    fontSize: 12,
                    color: () => props.theme().danger,
                  }}
                >
                  {() => props.errorText()}
                </Text>
                <PlumeButton
                  key="gallery-error-retry"
                  text={() => props.copy().retry}
                  size="xs"
                  tone="ghost"
                  onClick={props.onRetryLoad}
                />
                <PlumeIconButton
                  key="gallery-error-dismiss"
                  icon="close"
                  size={24}
                  iconSize={12}
                  tone="muted"
                  label={() => props.copy().dismiss}
                  onClick={props.onDismissError}
                />
              </Row>
            </Show>

            <Show when={() => !props.loadingList() && props.emptyLibrary()}>
              <Column
                key="gallery-empty"
                style={{
                  width: "fill",
                  paddingTop: 112,
                  paddingBottom: 112,
                  align: "center",
                  gap: 8,
                }}
              >
                <Box style={{ marginBottom: 8 }}>
                  <PlumeIcon name="images" size={28} tone="faint" />
                </Box>
                <Text
                  style={{
                    fontSize: 14,
                    textAlign: "center",
                    color: () => props.theme().ink,
                  }}
                >
                  {() => props.copy().emptyTitle}
                </Text>
                <Text
                  style={{
                    maxWidth: 360,
                    fontSize: 13,
                    lineHeight: 1.5,
                    textAlign: "center",
                    color: () => props.theme().inkMuted,
                  }}
                >
                  {() => props.copy().emptyBody}
                </Text>
              </Column>
            </Show>

            <Show
              when={() =>
                !props.loadingList() && !props.emptyLibrary() && props.visibleItems().length === 0
              }
            >
              <Column
                key="gallery-no-match"
                style={{
                  width: "fill",
                  paddingTop: 96,
                  paddingBottom: 96,
                  align: "center",
                  gap: 12,
                }}
              >
                <Text
                  style={{
                    fontSize: 13,
                    textAlign: "center",
                    color: () => props.theme().inkMuted,
                  }}
                >
                  {() => props.copy().noMatch}
                </Text>
                <Show when={() => props.hasActiveFilter()}>
                  <PlumeButton
                    key="gallery-clear-filters"
                    text={() => props.copy().clearFilters}
                    size="sm"
                    tone="soft"
                    onClick={props.onClearAllFilters}
                  />
                </Show>
              </Column>
            </Show>

            <Show when={() => props.visibleItems().length > 0}>
              <Column key="gallery-grid" style={{ width: "fill" }}>
                <For each={() => props.daySections()}>
                  {(group: { sec: DaySection; rows: PlacedRow[] }) => (
                    <Column
                      key={`gallery-day-${group.sec.key}`}
                      style={{ width: "fill", paddingTop: 20 }}
                    >
                      <Row
                        key={`gallery-day-head-${group.sec.key}`}
                        style={{ align: "end", gap: 8, marginBottom: 10 }}
                      >
                        <Text
                          style={{
                            fontSize: 15,
                            fontWeight: "medium",
                            color: () => props.theme().ink,
                          }}
                        >
                          {() => props.copy().formatDayHeading(group.sec.day, new Date())}
                        </Text>
                        <Text
                          style={{
                            fontSize: 11.5,
                            color: () => props.theme().inkFaint,
                          }}
                        >
                          {String(group.sec.items.length)}
                        </Text>
                      </Row>

                      <Column
                        key={`gallery-rows-${group.sec.key}`}
                        style={{ width: "fill", gap: GALLERY_GRID_GAP }}
                      >
                        <For each={() => group.rows}>
                          {(row: PlacedRow) => (
                            <Row style={{ width: "fill", gap: GALLERY_GRID_GAP }}>
                              <For each={() => row.tiles}>
                                {(placed: PlacedTile) => {
                                  const item = group.sec.items[placed.index]
                                  if (!item) return null
                                  return (
                                    <GalleryTile
                                      item={item}
                                      width={placed.width}
                                      height={placed.height}
                                      hideForFlight={() => props.hiddenTileId() === item.id}
                                      copy={props.copy}
                                      theme={props.theme}
                                      onRegisterRef={props.onRegisterTileRef}
                                      onOpen={props.onOpenTile}
                                    />
                                  )
                                }}
                              </For>
                            </Row>
                          )}
                        </For>
                      </Column>
                    </Column>
                  )}
                </For>
              </Column>
            </Show>
          </Column>
        </Column>
      </PlumeScrollView>
    </Column>
  )
}
