import { Box, Canvas, Row, Show, createEffect } from "mygo/ui"
import { PlumeIconButton, PlumeImageRef, PlumeTextField } from "mygo/go"
import type { GalleryCopy } from "./i18n"
import { LINEAGE_THUMB_PX } from "./layout"
import type { ThemeTokens } from "./theme"

export function GalleryEditBar(props: {
  draft: () => string
  markedMediaRef: () => string
  submitting: () => boolean
  copy: () => GalleryCopy
  theme: () => ThemeTokens
  onDraftChange: (next: string) => void
  onFocusChange: (focused: boolean) => void
  onAnnotate: () => void
  onClearMarked: () => void
  onSubmit: (words: string) => void
  onEscape: () => void
}) {
  // Align with #19: allow empty text submission when an annotated markedMediaRef is attached.
  const canSend = () =>
    !props.submitting() && (props.draft().trim().length > 0 || props.markedMediaRef().trim().length > 0)

  let unmarkCanvasEl: any = null
  createEffect(() => {
    props.theme()
    props.markedMediaRef()
    unmarkCanvasEl?.repaint?.()
  })

  return (
    <Row
      key="gallery-editbar"
      style={{
        width: "fill",
        maxWidth: 600,
        paddingTop: 6,
        paddingRight: 6,
        paddingBottom: 6,
        paddingLeft: 8,
        gap: 6,
        align: "center",
        borderWidth: 1,
        radius: () => props.theme().radiusCard,
        background: () => props.theme().card,
        borderColor: () => props.theme().line,
      }}
    >
      <PlumeIconButton
        key="gallery-annotate"
        icon="pen-line"
        size={28}
        iconSize={16}
        tone="muted"
        disabled={props.submitting()}
        label={() => props.copy().annotate}
        tooltip={() => props.copy().annotate}
        onClick={props.onAnnotate}
      />

      <Show when={() => props.markedMediaRef().trim().length > 0}>
        <Box
          key="gallery-marked-wrap"
          style={{
            position: "relative",
            width: 32,
            height: 32,
            noShrink: true,
          }}
        >
          <Box
            key="gallery-marked-img"
            style={{
              width: 32,
              height: 32,
              borderWidth: 1,
              overflow: "clip",
              radius: () => props.theme().radiusBtn,
              borderColor: () => props.theme().line,
              background: () => props.theme().elevated,
            }}
          >
            <PlumeImageRef
              key="gallery-marked-ref"
              mediaRef={props.markedMediaRef()}
              maxSide={LINEAGE_THUMB_PX}
              width={32}
              height={32}
              fit="cover"
              fallbackIcon="images"
              fallbackIconSize={14}
              tooltip={() => props.copy().markedAlt}
              style={() => ({
                borderWidth: 0,
                background: props.theme().elevated,
                radius: props.theme().radiusBtn,
              })}
            />
          </Box>

          <Box
            key="gallery-unmark"
            label={() => props.copy().unmark}
            tooltip={() => props.copy().unmark}
            onClick={props.onClearMarked}
            style={{
              position: "absolute",
              top: -6,
              right: -6,
              width: 16,
              height: 16,
              radius: 8,
              align: "center",
              justify: "center",
              cursor: "pointer",
              background: () => props.theme().ink,
            }}
          >
            <Canvas
              ref={(el: any) => {
                unmarkCanvasEl = el
              }}
              passThrough
              style={{ width: 10, height: 10 }}
              onDraw={(p: any, r: { x: number; y: number; width: number; height: number }) => {
                const col = props.theme().shell
                p.line(r.x + 2, r.y + 2, r.x + r.width - 2, r.y + r.height - 2, 1.5, col)
                p.line(r.x + r.width - 2, r.y + 2, r.x + 2, r.y + r.height - 2, 1.5, col)
              }}
            />
          </Box>
        </Box>
      </Show>

      <Box
        style={{ grow: 1, minWidth: 0 }}
        onPress={(down: boolean) => {
          if (down) props.onFocusChange(true)
        }}
      >
        <PlumeTextField
          key="gallery-edit-words"
          inline
          value={props.draft()}
          fontSize={13.5}
          disabled={props.submitting()}
          placeholder={() =>
            props.markedMediaRef().trim().length > 0
              ? props.copy().editMarkedPlaceholder
              : props.copy().editPlaceholder
          }
          onChange={(next: string) => {
            props.onFocusChange(true)
            props.onDraftChange(next)
          }}
          onSubmit={(text: string) => {
            props.onDraftChange(text)
            if (text.trim().length > 0 || props.markedMediaRef().trim().length > 0) {
              props.onSubmit(text)
            }
          }}
          onEscape={() => {
            props.onFocusChange(false)
            props.onEscape()
          }}
          onBlur={() => props.onFocusChange(false)}
        />
      </Box>

      <PlumeIconButton
        key="gallery-edit-action"
        icon="send"
        size={28}
        iconSize={15}
        tone={() => (canSend() ? "accent" : "muted")}
        disabled={() => !canSend()}
        label={() => props.copy().editSend}
        tooltip={() => props.copy().editSend}
        onClick={() => props.onSubmit(props.draft())}
      />
    </Row>
  )
}
