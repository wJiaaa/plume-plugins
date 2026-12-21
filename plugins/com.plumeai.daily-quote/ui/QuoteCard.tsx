import { Column, Row, Text, Canvas, Spacer, Show, createEffect, clipboard } from "mygo/ui"
import { PlumeCard, PlumeBadge, PlumeButton, PlumeHost } from "mygo/go"

export interface QuoteState {
  enabled: boolean
  source: string
  customQuotes: string[]
  customQuotesText: string
  favorites: string[]
  text: string
  dayKey: string
  index: number
  total: number
  offset: number
  usingFallback: boolean
  isFavorite: boolean
  locale: string
}

interface QuoteCardProps {
  state: () => QuoteState
  isDark: () => boolean
  busy: () => boolean
  compact?: boolean
  onPrev?: () => void
  onNext: () => void
  onReset: () => void
  onToggleFav?: () => void
}

// Satin 艺术语录主卡：组合 Plume 真实 display.Card / display.Badge / action.Button 与 GPU Painter 柔和装饰画布。
export function QuoteCard(props: QuoteCardProps) {
  let decorRef: { repaint(): void } | null = null

  createEffect(() => {
    props.isDark()
    props.state()
    decorRef?.repaint()
  })

  const sourceLabel = () => {
    const s = props.state().source
    if (s === "custom") return "仅自定义"
    if (s === "mixed") return "混合轮换"
    return "内置精选"
  }

  const statusBadge = () => {
    const st = props.state()
    if (!st.enabled) return { text: "欢迎页已隐藏", tone: "neutral" }
    if (st.offset !== 0) return { text: "已切换预览", tone: "info" }
    return { text: "今日语录", tone: "success" }
  }

  const copyQuote = () => {
    const text = props.state().text
    if (!text) return
    clipboard.write(text)
    PlumeHost.notify("已复制当前语录", "success")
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
            p.text("“", r.x + 9, r.y + (props.compact ? 0 : 1), {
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
          {props.state().text || "暂无可展示语录"}
        </Text>

        <Show when={props.state().usingFallback}>
          <Text style={{ fontSize: 11, color: "warning" }}>
            当前选择「仅自定义」但列表为空，已自动回退展示内置精选语录。
          </Text>
        </Show>
      </Column>

      {/* 底部 Plume 原生操作栏 */}
      <Row style={{ width: "fill", align: "center", gap: 8, wrap: true }}>
        <Show when={Boolean(props.onPrev)}>
          <PlumeButton
            text="上一句"
            tone="outline"
            size="sm"
            disabled={() => props.busy() || props.state().total <= 1}
            onClick={() => props.onPrev?.()}
          />
        </Show>

        <PlumeButton
          text={() => (props.busy() ? "切换中..." : "换一句")}
          tone="primary"
          size="sm"
          pill
          disabled={() => props.busy() || props.state().total <= 1}
          onClick={props.onNext}
        />

        <PlumeButton
          text="恢复今日"
          tone="ghost"
          size="sm"
          disabled={() => props.busy() || props.state().offset === 0}
          onClick={props.onReset}
        />

        <Spacer />

        <Show when={Boolean(props.onToggleFav)}>
          <PlumeButton
            text={() => (props.state().isFavorite ? "已收藏" : "收藏")}
            tone="soft"
            size="sm"
            disabled={() => props.busy() || !props.state().text}
            onClick={() => props.onToggleFav?.()}
          />
        </Show>

        <PlumeButton
          text="复制"
          tone="outline"
          size="sm"
          disabled={() => !props.state().text}
          onClick={copyQuote}
        />
      </Row>
    </PlumeCard>
  )
}
