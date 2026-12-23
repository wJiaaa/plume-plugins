import { Box, Column, Row, Text, Spacer, Show, createSignal } from "mygo/ui"
import {
  PlumeCard,
  PlumeButton,
  PlumeCallout,
  PlumeSwitch,
  PlumeSegmented,
  PlumeSlider,
  PlumeImageRef,
  PlumeFileDrop,
  PlumeLightbox,
} from "mygo/go"
import type { StudioBackdropState, StudioCopy } from "./i18n"

const EFFECT_IDS = ["none", "dither", "ascii", "halftone", "scanlines", "grid", "haze"] as const

export function BackdropSection(props: {
  copy: () => StudioCopy
  cursor: () => string
  backdrop: () => StudioBackdropState | null
  skinHasBackdrop: () => boolean
  grain: () => boolean
  busy: () => boolean
  onPickResult: (res: any) => void
  onClear: () => void
  onUpdateBackdrop: (patch: Record<string, any>) => void
  onToggleGrain: (enabled: boolean) => void
}) {
  const [sliderDraft, setSliderDraft] = createSignal<number | null>(null)
  const [previewOpen, setPreviewOpen] = createSignal(false)
  const [previewOwning, setPreviewOwning] = createSignal(false)
  const [previewOrigin, setPreviewOrigin] = createSignal("")
  let thumbEl: any = null

  const readThumbOrigin = () => {
    const b = thumbEl?.bounds?.()
    return b && b.width > 0 && b.height > 0 ? JSON.stringify(b) : ""
  }

  const previewItemsJSON = () => {
    const ref = (props.backdrop()?.imageRef || "").trim()
    if (!ref) return "[]"
    return JSON.stringify([{ imageRef: ref, title: props.copy().backdropSection }])
  }

  const openPreview = () => {
    const ref = (props.backdrop()?.imageRef || "").trim()
    if (!ref) return
    setPreviewOrigin(readThumbOrigin())
    setPreviewOwning(true)
    setPreviewOpen(true)
  }

  const closePreview = () => {
    setPreviewOrigin(readThumbOrigin())
    setPreviewOpen(false)
  }

  const effectiveOpacityPct = () => {
    const draft = sliderDraft()
    if (draft !== null) return draft
    const bg = props.backdrop()
    return bg ? Math.round(bg.opacity * 100) : 24
  }

  const fitIdx = () => (props.backdrop()?.fit === "tile" ? 1 : 0)

  const handleOpacityPreview = (val: number) => {
    setSliderDraft(Math.max(5, Math.min(65, Math.round(val))))
  }

  const handleOpacityCommit = (val: number) => {
    const clamped = Math.max(5, Math.min(65, Math.round(val)))
    setSliderDraft(null)
    props.onUpdateBackdrop({ opacity: clamped / 100 })
  }

  return (
    <PlumeCard variant="surface" padX={12} padY={10} gap={10} style={{ width: "fill" }}>
      <Row style={{ width: "fill", align: "center", gap: 8, wrap: true }}>
        <Text style={{ fontSize: 12.5, fontWeight: "semibold" }}>
          {() => props.copy().backdropSection}
        </Text>

        <Show when={Boolean(props.backdrop()?.imageRef)}>
          <Box
            key="studio-bg-thumb-wrap"
            ref={(el: any) => {
              thumbEl = el
            }}
            label={() => props.copy().backdropPreview}
            tooltip={() => props.copy().backdropPreview}
            onClick={openPreview}
            style={{
              cursor: () => props.cursor(),
              radius: 6,
              overflow: "clip",
              opacity: () => (previewOwning() ? 0 : 1),
            }}
          >
            <PlumeImageRef
              key="studio-bg-thumb"
              imageRef={() => props.backdrop()?.imageRef || ""}
              width={40}
              height={26}
              fit="cover"
              fallbackIcon="file-image"
            />
          </Box>
        </Show>

        <PlumeFileDrop
          key="studio-bg-drop"
          compact
          uploadLabel={() => props.copy().backdropUpload}
          dropHint={() => props.copy().backdropDropHint}
          disabled={() => props.busy()}
          onResult={(res: any) => props.onPickResult(res)}
        />

        <Show when={Boolean(props.backdrop()?.imageRef)}>
          <PlumeButton
            text={() => props.copy().backdropClear}
            tone="ghost"
            size="sm"
            disabled={() => props.busy()}
            onClick={() => props.onClear()}
          />
        </Show>

        <Spacer />

        <Row style={{ align: "center", gap: 6 }}>
          <Text style={{ fontSize: 11.5, color: "textMuted" }}>
            {() => props.copy().backdropGrain}
          </Text>
          <PlumeSwitch
            key="studio-grain-sw"
            label={() => props.copy().backdropGrain}
            checked={() => props.grain()}
            disabled={() => props.busy()}
            onChange={(on: boolean) => props.onToggleGrain(on)}
          />
        </Row>
      </Row>

      <Show when={props.skinHasBackdrop()}>
        <PlumeCallout
          tone="info"
          icon="info"
          text={() => props.copy().backdropSkinOverrides}
        />
      </Show>

      <Show when={Boolean(props.backdrop()?.imageRef)}>
        <Column style={{ width: "fill", gap: 8 }}>
          <Row style={{ width: "fill", align: "center", gap: 12, wrap: true }}>
            <Row style={{ align: "center", gap: 6 }}>
              <Text style={{ fontSize: 11.5, color: "textMuted" }}>
                {() => props.copy().backdropFit}
              </Text>
              <PlumeSegmented
                key="studio-bg-fit"
                labels={() => props.copy().backdropFitLabels}
                selected={fitIdx}
                fillWidth={false}
                onChange={(idx: number) => props.onUpdateBackdrop({ fit: idx === 1 ? "tile" : "cover" })}
              />
            </Row>

            <Row style={{ grow: 1, minWidth: 180, align: "center", gap: 8 }}>
              <Text style={{ fontSize: 11.5, color: "textMuted" }}>
                {() => props.copy().backdropOpacity}
              </Text>
              <PlumeSlider
                key="studio-bg-opacity"
                label={() => props.copy().backdropOpacity}
                value={effectiveOpacityPct}
                min={5}
                max={65}
                step={1}
                disabled={() => props.busy()}
                style={{ grow: 1, minWidth: 96 }}
                onPreview={handleOpacityPreview}
                onCommit={handleOpacityCommit}
              />
              <Text style={{ fontSize: 11.5, fontWeight: "medium", width: 34 }}>
                {() => `${effectiveOpacityPct()}%`}
              </Text>
            </Row>
          </Row>

          <Row style={{ width: "fill", align: "center", gap: 6, wrap: true }}>
            <Text style={{ fontSize: 11.5, color: "textMuted" }}>
              {() => props.copy().backdropEffect}
            </Text>
            {EFFECT_IDS.map((effId) => (
              <PlumeButton
                key={`studio-eff-${effId}`}
                text={() => props.copy().backdropEffects.find((it) => it.id === effId)?.label || effId}
                tone={() => ((props.backdrop()?.filter || "none") === effId ? "accent" : "outline")}
                size="xs"
                pill
                disabled={() => props.busy()}
                onClick={() => props.onUpdateBackdrop({ filter: effId })}
              />
            ))}
          </Row>

          <Row style={{ width: "fill", align: "center", gap: 12, wrap: true }}>
            <Text style={{ fontSize: 11.5, color: "textMuted" }}>
              {() => props.copy().backdropPlacement}
            </Text>
            <Row style={{ align: "center", gap: 6 }}>
              <Text style={{ fontSize: 11.5 }}>{() => props.copy().backdropOnNewChat}</Text>
              <PlumeSwitch
                key="studio-bg-onnew"
                label={() => props.copy().backdropOnNewChat}
                checked={() => Boolean(props.backdrop()?.onNewChat)}
                disabled={() => props.busy()}
                onChange={(v: boolean) => props.onUpdateBackdrop({ onNewChat: v })}
              />
            </Row>
            <Row style={{ align: "center", gap: 6 }}>
              <Text style={{ fontSize: 11.5 }}>{() => props.copy().backdropInChat}</Text>
              <PlumeSwitch
                key="studio-bg-inchat"
                label={() => props.copy().backdropInChat}
                checked={() => Boolean(props.backdrop()?.inChat)}
                disabled={() => props.busy()}
                onChange={(v: boolean) => props.onUpdateBackdrop({ inChat: v })}
              />
            </Row>
          </Row>
        </Column>
      </Show>

      <PlumeLightbox
        key="studio-bg-lightbox"
        open={() => previewOpen() && Boolean(props.backdrop()?.imageRef)}
        index={0}
        items={previewItemsJSON}
        originRect={previewOrigin}
        originRadius={6}
        onClose={closePreview}
        onCloseComplete={() => setPreviewOwning(false)}
      />
    </PlumeCard>
  )
}
