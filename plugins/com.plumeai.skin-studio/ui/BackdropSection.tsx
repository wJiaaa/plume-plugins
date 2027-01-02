import { Box, Column, Row, Text, Spacer, Show, createSignal } from "mygo/ui"
import {
  PlumeButton,
  PlumeSwitch,
  PlumeSegmented,
  PlumeSelect,
  PlumeSlider,
  PlumeImageRef,
  PlumeFileDrop,
  PlumeLightbox,
} from "mygo/go"
import type { StudioBackdropState, StudioCopy } from "./i18n"

const PREVIEW_H = 128

// 一行设置：左边名字，右边控件，行与行只靠留白分开。
function Line(props: { label: () => string; children: any }) {
  return (
    <Row style={{ width: "fill", minHeight: 32, align: "center", gap: 16 }}>
      <Text style={{ fontSize: 13, noShrink: true }}>{() => props.label()}</Text>
      <Spacer />
      {props.children}
    </Row>
  )
}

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
  const [draft, setDraft] = createSignal<number | null>(null)
  const [previewOpen, setPreviewOpen] = createSignal(false)
  const [previewOwning, setPreviewOwning] = createSignal(false)
  const [previewOrigin, setPreviewOrigin] = createSignal("")
  let imageEl: any = null

  const imageRef = () => (props.backdrop()?.imageRef || "").trim()
  const hasImage = () => imageRef() !== ""
  const clampPct = (v: number) => Math.max(5, Math.min(65, Math.round(v)))
  const opacityPct = () => draft() ?? Math.round((props.backdrop()?.opacity ?? 0.24) * 100)
  const readOrigin = () => {
    const b = imageEl?.bounds?.()
    return b && b.width > 0 && b.height > 0 ? JSON.stringify(b) : ""
  }

  const drop = (key: string, compact: boolean, label: () => string) => (
    <PlumeFileDrop
      key={key}
      compact={compact}
      uploadLabel={label}
      dropHint={() => props.copy().backdropDropHint}
      disabled={() => props.busy()}
      onResult={(res: any) => props.onPickResult(res)}
    />
  )

  return (
    <Column style={{ width: "fill", gap: 16 }}>
      <Show when={hasImage()} fallback={drop("studio-bg-drop", false, () => props.copy().backdropUpload)}>
        <Box
          key="studio-bg-preview"
          ref={(el: any) => {
            imageEl = el
          }}
          label={() => props.copy().backdropPreview}
          onClick={() => {
            setPreviewOrigin(readOrigin())
            setPreviewOwning(true)
            setPreviewOpen(true)
          }}
          style={{ width: "fill", height: PREVIEW_H, radius: 12, overflow: "clip", cursor: () => props.cursor(), opacity: () => (previewOwning() ? 0 : 1) }}
        >
          <PlumeImageRef key="studio-bg-image" imageRef={imageRef} width={584} height={PREVIEW_H} fit="cover" fallbackIcon="file-image" />
        </Box>
      </Show>

      <Show when={props.skinHasBackdrop()}>
        <Text style={{ fontSize: 12.5, lineHeight: 1.5, color: "textMuted" }}>{() => props.copy().backdropSkinOverrides}</Text>
      </Show>

      <Column style={{ width: "fill", gap: 8 }}>
        <Show when={hasImage()}>
          <Column style={{ width: "fill", gap: 8 }}>
            <Line label={() => props.copy().backdropOpacity}>
              <PlumeSlider
                key="studio-bg-opacity"
                label={() => props.copy().backdropOpacity}
                value={opacityPct}
                min={5}
                max={65}
                step={1}
                width={180}
                disabled={() => props.busy()}
                onPreview={(v: number) => setDraft(clampPct(v))}
                onCommit={(v: number) => {
                  setDraft(null)
                  props.onUpdateBackdrop({ opacity: clampPct(v) / 100 })
                }}
              />
            </Line>
            <Line label={() => props.copy().backdropEffect}>
              <PlumeSelect
                key="studio-bg-effect"
                label={() => props.copy().backdropEffect}
                value={() => props.backdrop()?.filter || "none"}
                options={() => JSON.stringify(props.copy().backdropEffects.map((it) => ({ id: it.id, label: it.label })))}
                width={120}
                disabled={() => props.busy()}
                onChange={(id: string) => props.onUpdateBackdrop({ filter: id })}
              />
            </Line>
            <Line label={() => props.copy().backdropFit}>
              <PlumeSegmented
                key="studio-bg-fit"
                labels={() => props.copy().backdropFitLabels}
                selected={() => (props.backdrop()?.fit === "tile" ? 1 : 0)}
                fillWidth={false}
                onChange={(idx: number) => props.onUpdateBackdrop({ fit: idx === 1 ? "tile" : "cover" })}
              />
            </Line>
            <Line label={() => props.copy().backdropOnNewChat}>
              <PlumeSwitch
                key="studio-bg-onnew"
                label={() => props.copy().backdropOnNewChat}
                checked={() => Boolean(props.backdrop()?.onNewChat)}
                disabled={() => props.busy()}
                onChange={(v: boolean) => props.onUpdateBackdrop({ onNewChat: v })}
              />
            </Line>
            <Line label={() => props.copy().backdropInChat}>
              <PlumeSwitch
                key="studio-bg-inchat"
                label={() => props.copy().backdropInChat}
                checked={() => Boolean(props.backdrop()?.inChat)}
                disabled={() => props.busy()}
                onChange={(v: boolean) => props.onUpdateBackdrop({ inChat: v })}
              />
            </Line>
          </Column>
        </Show>
        <Line label={() => props.copy().backdropGrain}>
          <PlumeSwitch
            key="studio-grain-sw"
            label={() => props.copy().backdropGrain}
            checked={() => props.grain()}
            disabled={() => props.busy()}
            onChange={(on: boolean) => props.onToggleGrain(on)}
          />
        </Line>
      </Column>

      <Show when={hasImage()}>
        <Row style={{ width: "fill", align: "center", gap: 8 }}>
          {drop("studio-bg-replace", true, () => props.copy().backdropReplace)}
          <PlumeButton
            text={() => props.copy().backdropClear}
            tone="ghost"
            size="sm"
            disabled={() => props.busy()}
            onClick={() => props.onClear()}
          />
        </Row>
      </Show>

      <PlumeLightbox
        key="studio-bg-lightbox"
        open={() => previewOpen() && hasImage()}
        index={0}
        items={() => (hasImage() ? JSON.stringify([{ imageRef: imageRef(), title: props.copy().backdropPreview }]) : "[]")}
        originRect={previewOrigin}
        originRadius={12}
        onClose={() => {
          setPreviewOrigin(readOrigin())
          setPreviewOpen(false)
        }}
        onCloseComplete={() => setPreviewOwning(false)}
      />
    </Column>
  )
}
