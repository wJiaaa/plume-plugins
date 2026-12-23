import { Column, Row, Text, Canvas, Spacer, Show, createEffect, createMemo } from "mygo/ui"
import { PlumeCard, PlumeBadge, PlumeButton, PlumeHost, useSignal } from "mygo/go"
import { copyForLocale, type QuoteState } from "./i18n"

export type { QuoteState }

interface QuoteCardProps {
  state: () => QuoteState
  isDark: () => boolean
  busy: () => boolean
  loaded?: () => boolean
  compact?: boolean
  onPrev?: () => void
  onNext: () => void
  onReset: () => void
  onToggleFav?: () => void
}

// Satin 艺术语录主卡：组合 Plume 真实 display.Card / display.Badge / action.Button 与 GPU Painter 柔和装饰画布。
export function QuoteCard(props: QuoteCardProps) {
  const [locale] = useSignal<string>("locale")
  const copy = createMemo(() => copyForLocale(locale() || props.state().locale))
  let decorRef: { repaint(): void } | null = null

  createEffect(() => {
    props.isDark()
    props.state()
    decorRef?.repaint()
  })

  const sourceLabel = () => {
    const s = props.state().source
    const c = copy()
    if (s === "custom") return c.sourceCustom
    if (s === "mixed") return c.sourceMixed
    return c.sourceBuiltin
  }

  const statusBadge = () => {
    const st = props.state()
    const c = copy()
    if (!st.enabled) return { text: c.statusHidden, tone: "neutral" }
    if (st.offset !== 0) return { text: c.statusPreview, tone: "info" }
    return { text: c.statusToday, tone: "success" }
  }

  const displayText = () => {
    const text = props.state().text
    if (text) return text
    const isLoaded = props.loaded ? props.loaded() : true
    return isLoaded ? copy().emptyQuote : copy().loadingQuote
  }

  const copyQuote = async () => {
    const text = props.state().text
    if (!text) return
    try {
      await PlumeHost.copyText(text)
      PlumeHost.notify(copy().copiedCurrent, "success")
    } catch {
      // ignore clipboard errors when permission denied
    }
  }

  return (
    <PlumeCard variant="elevated" padX={18} padY={16} gap={14} style={{ width: "fill" }}>
      {/* 顶部元信息行 */}
      <Row style={{ width: "fill", align: "center", gap: 8 }}>
        <PlumeBadge
          text={() => statusBadge().text}
          tone={() => statusBadge().tone}
          dot
        />
        <PlumeBadge
          text={sourceLabel}
          tone="neutral"
          dot={false}
        />
        <Spacer />
        <Text style={{ fontSize: 11, color: "textMuted", noShrink: true }}>
          {props.state().dayKey} · {props.state().total > 0 ? `${props.state().index + 1}/${props.state().total}` : "0/0"}
        </Text>
      </Row>

      {/* GPU Painter 柔和背景装饰与排版语录区 */}
      <Column style={{ width: "fill", gap: 10 }}>
        <Canvas
          ref={(el) => { decorRef = el }}
          style={{ width: "fill", height: props.compact ? 26 : 32 }}
          onDraw={(p, r) => {
            const dark = props.isDark()
            const accent = dark ? "#60A5FA" : "#2563EB"
            const lineCol = dark ? "#2C2C34" : "#E5E7EB"
            const glowCol = dark ? "#3B82F626" : "#3B82F618"

            p.fillCircle(r.x + 16, r.y + r.height / 2, 13, glowCol)
            p.text("\u201C", r.x + 9, r.y + (props.compact ? 0 : 1), {
              color: accent,
              fontSize: props.compact ? 26 : 32,
              fontWeight: "bold",
            })
            p.line(r.x + 38, r.y + r.height / 2, r.x + r.width, r.y + r.height / 2, 1, lineCol)
          }}
        />

        <Text
          selectable
          style={{
            width: "fill",
            fontSize: props.compact ? 16 : 19,
            fontWeight: "semibold",
            lineHeight: 1.55,
          }}
        >
          {() => displayText()}
        </Text>

        <Show when={props.state().usingFallback}>
          <Text style={{ fontSize: 11, color: "warning" }}>
            {() => copy().fallbackWarning}
          </Text>
        </Show>
      </Column>

      {/* 底部 Plume 原生操作栏 */}
      <Row style={{ width: "fill", align: "center", gap: 8, wrap: true }}>
        <Show when={Boolean(props.onPrev)}>
          <PlumeButton
            text={() => copy().prevBtn}
            tone="outline"
            size="sm"
            disabled={() => props.busy() || props.state().total <= 1}
            onClick={() => props.onPrev?.()}
          />
        </Show>

        <PlumeButton
          text={() => (props.busy() ? copy().switchingBtn : copy().nextBtn)}
          tone="primary"
          size="sm"
          pill
          disabled={() => props.busy() || props.state().total <= 1}
          onClick={props.onNext}
        />

        <PlumeButton
          text={() => copy().resetBtn}
          tone="ghost"
          size="sm"
          disabled={() => props.busy() || props.state().offset === 0}
          onClick={props.onReset}
        />

        <Spacer />

        <Show when={Boolean(props.onToggleFav)}>
          <PlumeButton
            text={() => (props.state().isFavorite ? copy().favoritedBtn : copy().favoriteBtn)}
            tone="soft"
            size="sm"
            disabled={() => props.busy() || !props.state().text}
            onClick={() => props.onToggleFav?.()}
          />
        </Show>

        <PlumeButton
          text={() => copy().copyBtn}
          tone="outline"
          size="sm"
          disabled={() => !props.state().text}
          onClick={() => { void copyQuote() }}
        />
      </Row>
    </PlumeCard>
  )
}
