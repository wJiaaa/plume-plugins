import { Box, Column, For, Row, Show, Text, createMemo, createSignal } from "mygo/ui"
import { PlumeButton, PlumeIconButton } from "mygo/go"
import type { GalleryCopy } from "./i18n"
import { extractUnknownExtraEntries, formatDurationMs } from "./layout"
import type { ThemeTokens } from "./theme"
import type { GalleryItem } from "./types"

function kindLabelFor(copy: GalleryCopy, kind?: string): string {
  switch ((kind || "").trim().toLowerCase()) {
    case "annotated":
      return copy.kindAnnotated
    case "screenshot":
      return copy.kindScreenshot
    case "reference":
      return copy.kindReference
    default:
      return copy.kindGenerated
  }
}

export function GalleryDetailSessionHeader(props: {
  sessionTitle: () => string
  whenAndProject: () => string
  hasSession: () => boolean
  copiedImage: () => boolean
  copy: () => GalleryCopy
  theme: () => ThemeTokens
  onOpenSession: () => void
  onCopyImage: () => void
  onSaveAs: () => void
  onReveal: () => void
  onAttach: () => void
  onAskDelete: () => void
}) {
  const [sessionHovered, setSessionHovered] = createSignal(false)

  return (
    <Column key="gallery-detail-session-sec" style={{ width: "fill" }}>
      <Box
        key="gallery-detail-session"
        label={() => props.sessionTitle()}
        onHover={(inH: boolean) => setSessionHovered(inH)}
        onClick={() => {
          if (props.hasSession()) props.onOpenSession()
        }}
        style={{
          width: "fill",
          cursor: () => (props.hasSession() ? "pointer" : "default"),
        }}
      >
        <Text
          style={{
            fontSize: 15,
            fontWeight: "semibold",
            singleLine: true,
            underline: () => props.hasSession() && sessionHovered(),
            color: () => props.theme().ink,
          }}
        >
          {() => props.sessionTitle()}
        </Text>
      </Box>

      <Show when={() => props.whenAndProject().length > 0}>
        <Text
          style={{
            marginTop: 4,
            fontSize: 11.5,
            singleLine: true,
            color: () => props.theme().inkFaint,
          }}
        >
          {() => props.whenAndProject()}
        </Text>
      </Show>

      <Row
        key="gallery-detail-actions"
        style={{
          marginTop: 12,
          gap: 6,
          align: "center",
          wrap: true,
        }}
      >
        <Show when={() => props.hasSession()}>
          <PlumeButton
            key="gallery-detail-locate"
            text={() => props.copy().locateChat}
            icon="arrow-up-right"
            iconSize={14}
            size="md"
            tone="soft"
            onClick={() => {
              if (props.hasSession()) props.onOpenSession()
            }}
          />
        </Show>
        <PlumeIconButton
          key="gallery-detail-copy"
          icon={() => (props.copiedImage() ? "check" : "copy")}
          size={28}
          iconSize={15}
          tone={() => (props.copiedImage() ? "active" : "muted")}
          label={() => (props.copiedImage() ? props.copy().copied : props.copy().copyImage)}
          tooltip={() => (props.copiedImage() ? props.copy().copied : props.copy().copyImage)}
          onClick={props.onCopyImage}
        />
        <PlumeIconButton
          key="gallery-detail-save"
          icon="download"
          size={28}
          iconSize={15}
          tone="muted"
          label={() => props.copy().saveAs}
          tooltip={() => props.copy().saveAs}
          onClick={props.onSaveAs}
        />
        <PlumeIconButton
          key="gallery-detail-reveal"
          icon="folder-open"
          size={28}
          iconSize={15}
          tone="muted"
          label={() => props.copy().revealInFinder}
          tooltip={() => props.copy().revealInFinder}
          onClick={props.onReveal}
        />
        <PlumeIconButton
          key="gallery-detail-attach"
          icon="paperclip"
          size={28}
          iconSize={15}
          tone="muted"
          label={() => props.copy().attachToChat}
          tooltip={() => props.copy().attachToChat}
          onClick={props.onAttach}
        />
        <PlumeIconButton
          key="gallery-detail-delete"
          icon="trash"
          size={28}
          iconSize={15}
          tone="danger"
          label={() => props.copy().deleteImage}
          tooltip={() => props.copy().deleteImage}
          onClick={props.onAskDelete}
        />
      </Row>
    </Column>
  )
}

export function GalleryFactsSection(props: {
  item: () => GalleryItem
  copiedPrompt: () => boolean
  copy: () => GalleryCopy
  theme: () => ThemeTokens
  onCopyPrompt: () => void
}) {
  const promptText = createMemo(() => (props.item().prompt || "").trim())
  const revisedText = createMemo(() => {
    const rev = (props.item().revisedPrompt || "").trim()
    if (!rev || rev === promptText()) return ""
    return rev
  })

  const extraEntries = createMemo(() => extractUnknownExtraEntries(props.item()))

  const coreFacts = createMemo(() => {
    const it = props.item()
    const cp = props.copy()
    const isGen = (it.kind || "generated").toLowerCase() === "generated"
    const modelVal = (it.modelName || it.model || "").trim()
    const sizeVal = it.width && it.height && it.width > 0 && it.height > 0 ? `${it.width} × ${it.height}` : ""
    const ratioVal = (it.aspectRatio || "").trim()
    const qualityVal = (it.quality || "").trim()
    const durVal = formatDurationMs(it.durationMs)
    const rows: Array<{ label: string; value: string }> = []

    if (modelVal) rows.push({ label: cp.detailModel, value: modelVal })
    if (sizeVal) rows.push({ label: cp.factSize, value: sizeVal })
    if (isGen || ratioVal) rows.push({ label: cp.factRatio, value: ratioVal || cp.factAuto })
    if (isGen || qualityVal) rows.push({ label: cp.factQuality, value: qualityVal || cp.factAuto })
    if (durVal) rows.push({ label: cp.factDuration, value: durVal })
    if (!isGen) rows.push({ label: cp.factKind, value: kindLabelFor(cp, it.kind) })
    if ((it.source || "").trim()) rows.push({ label: cp.factSource, value: (it.source || "").trim() })
    return rows
  })

  return (
    <Column style={{ width: "fill", gap: 28 }}>
      <Show when={() => promptText().length > 0 || revisedText().length > 0}>
        <Column key="gallery-prompt-sec" style={{ width: "fill" }}>
          <Row
            key="gallery-prompt-head"
            style={{
              width: "fill",
              justify: "between",
              align: "center",
              marginBottom: 8,
            }}
          >
            <Text
              style={{
                fontSize: 12,
                fontWeight: "medium",
                color: () => props.theme().inkMuted,
              }}
            >
              {() => props.copy().detailPrompt}
            </Text>
            <PlumeIconButton
              key="gallery-copy-prompt"
              icon={() => (props.copiedPrompt() ? "check" : "copy")}
              size={24}
              iconSize={13}
              tone={() => (props.copiedPrompt() ? "active" : "muted")}
              label={() => (props.copiedPrompt() ? props.copy().copied : props.copy().copyPrompt)}
              tooltip={() => (props.copiedPrompt() ? props.copy().copied : props.copy().copyPrompt)}
              onClick={props.onCopyPrompt}
            />
          </Row>

          <Show when={() => promptText().length > 0}>
            <Text
              selectable
              style={{
                fontSize: 13,
                lineHeight: 1.5,
                color: () => props.theme().ink,
              }}
            >
              {promptText}
            </Text>
          </Show>

          <Show when={() => revisedText().length > 0}>
            <Text
              selectable
              style={{
                marginTop: 8,
                fontSize: 12,
                lineHeight: 1.45,
                color: () => props.theme().inkMuted,
              }}
            >
              {() => `${props.copy().revisedPrefix}${revisedText()}`}
            </Text>
          </Show>
        </Column>
      </Show>

      <Show when={() => coreFacts().length > 0 || extraEntries().length > 0}>
        <Column key="gallery-facts-sec" style={{ width: "fill" }}>
          <Text
            style={{
              fontSize: 12,
              fontWeight: "medium",
              marginBottom: 8,
              color: () => props.theme().inkMuted,
            }}
          >
            {() => props.copy().detailParams}
          </Text>

          <Column key="gallery-detail-facts" style={{ width: "fill", gap: 6 }}>
            <For each={coreFacts}>
              {(entry: { label: string; value: string }) => (
                <Row style={{ width: "fill", gap: 16, align: "start" }}>
                  <Text
                    style={{
                      width: 56,
                      noShrink: true,
                      fontSize: 12,
                      singleLine: true,
                      color: () => props.theme().inkFaint,
                    }}
                  >
                    {entry.label}
                  </Text>
                  <Text
                    style={{
                      grow: 1,
                      minWidth: 0,
                      fontSize: 12,
                      singleLine: true,
                      color: () => props.theme().ink,
                    }}
                  >
                    {entry.value}
                  </Text>
                </Row>
              )}
            </For>
          </Column>

          <Show when={() => extraEntries().length > 0}>
            <Column style={{ width: "fill", marginTop: 12, gap: 6 }}>
              <Text
                style={{
                  fontSize: 11.5,
                  color: () => props.theme().inkFaint,
                }}
              >
                {() => props.copy().detailExtra}
              </Text>
              <Row style={{ width: "fill", wrap: true, gap: 6 }}>
                <For each={extraEntries}>
                  {(kv: { key: string; value: string }) => (
                    <Row
                      style={{
                        paddingTop: 3,
                        paddingRight: 7,
                        paddingBottom: 3,
                        paddingLeft: 7,
                        gap: 4,
                        borderWidth: 1,
                        radius: () => props.theme().radiusSM,
                        background: () => props.theme().card,
                        borderColor: () => props.theme().lineSoft,
                      }}
                    >
                      <Text style={{ fontSize: 11, color: () => props.theme().inkFaint, singleLine: true }}>
                        {kv.key}
                      </Text>
                      <Text style={{ fontSize: 11, color: () => props.theme().ink, singleLine: true }}>
                        {kv.value}
                      </Text>
                    </Row>
                  )}
                </For>
              </Row>
            </Column>
          </Show>
        </Column>
      </Show>
    </Column>
  )
}
