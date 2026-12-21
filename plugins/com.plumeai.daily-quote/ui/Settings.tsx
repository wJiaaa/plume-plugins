import {
  Column, Row, Text, Switch, TextInput, Spacer, Show,
  createSignal, createMemo,
} from "mygo/ui"
import {
  PlumeCard, PlumeBadge, PlumeButton, PlumeSegmented, PlumeSegmentedBar,
  PlumeHost, useSignal,
} from "mygo/go"
import { QuoteCard, type QuoteState } from "./QuoteCard"

const emptyState: QuoteState = {
  enabled: true,
  source: "builtin",
  customQuotes: [],
  customQuotesText: "",
  favorites: [],
  text: "正在加载今日语录...",
  dayKey: "",
  index: 0,
  total: 0,
  offset: 0,
  usingFallback: false,
  isFavorite: false,
  locale: "zh-Hans",
}

const sourceByIdx = ["builtin", "custom", "mixed"] as const

// 每日一句原生 TSX 设置页（presentation: "tsx"，直接嵌入 Plume「设置 › 扩展」）。
export default function Settings() {
  const [isDark] = useSignal<boolean>("darkMode")
  const [state, setState] = createSignal<QuoteState>(emptyState)
  const [busy, setBusy] = createSignal(false)
  const [enabledDraft, setEnabledDraft] = createSignal(true)
  const [sourceDraft, setSourceDraft] = createSignal("builtin")
  const [sourceIdx, setSourceIdx] = createSignal(0)
  const [customDraft, setCustomDraft] = createSignal("")
  const [errMsg, setErrMsg] = createSignal("")
  const [savedTip, setSavedTip] = createSignal("")

  const syncDraft = (next: QuoteState) => {
    const src = next.source || "builtin"
    setEnabledDraft(next.enabled)
    setSourceDraft(src)
    const idx = sourceByIdx.indexOf(src as (typeof sourceByIdx)[number])
    setSourceIdx(idx >= 0 ? idx : 0)
    setCustomDraft(next.customQuotesText || "")
  }

  const runRPC = async (method: string, args: Record<string, any> = {}, updateDraft = false, notice?: string) => {
    if (busy()) return
    setBusy(true)
    setErrMsg("")
    setSavedTip("")
    try {
      const next = (await PlumeHost.rpc(method, args)) as QuoteState
      if (next && typeof next.text === "string") {
        setState(next)
        if (updateDraft) {
          syncDraft(next)
        }
      }
      if (notice) {
        setSavedTip(notice)
        PlumeHost.notify(notice, "success")
      }
    } catch (e: any) {
      setErrMsg(String(e?.message ?? e))
    } finally {
      setBusy(false)
    }
  }

  // 在挂载完成后的首帧异步向 Go 子进程拉取配置快照，避免挂载期同步写信号。
  setTimeout(() => {
    void runRPC("quote.state", {}, true)
  }, 0)

  const lineCount = createMemo(() => {
    const raw = customDraft()
    if (!raw.trim()) return 0
    return raw.split("\n").filter((l) => l.trim().length > 0).length
  })

  const charCount = createMemo(() => customDraft().length)

  const sourceDesc = () => {
    const s = sourceDraft()
    if (s === "custom") return "优先展示下方自定义语录（为空时自动回退内置）"
    if (s === "mixed") return "合并自定义语录与内置精选语录共同轮换"
    return "仅展示插件内置双语精选语录"
  }

  const saveSettings = () => {
    void runRPC(
      "quote.saveSettings",
      {
        enabled: enabledDraft(),
        source: sourceDraft(),
        customQuotesText: customDraft(),
      },
      true,
      "每日一句设置已保存",
    )
  }

  return (
    <Column style={{ width: "fill", gap: 14 }}>
      {/* 实时预览今日卡片 */}
      <QuoteCard
        state={state}
        isDark={isDark}
        busy={busy}
        compact
        onNext={() => { void runRPC("quote.next") }}
        onReset={() => { void runRPC("quote.reset", {}, false, "已恢复今日语录") }}
        onToggleFav={() => {
          const wasFav = state().isFavorite
          void runRPC("quote.toggleFavorite", { text: state().text }, false, wasFav ? "已移出收藏夹" : "已加入收藏夹")
        }}
      />

      {/* 偏好配置卡片 */}
      <PlumeCard variant="elevated" padX={16} padY={16} gap={14} style={{ width: "fill" }}>
        <Row style={{ width: "fill", align: "center", gap: 10 }}>
          <Column style={{ grow: 1, gap: 2 }}>
            <Text style={{ fontSize: 13.5, fontWeight: "semibold" }}>在新对话欢迎页展示每日一句</Text>
            <Text style={{ fontSize: 11.5, color: "textMuted" }}>
              关闭后欢迎页问候下方保持空白，右侧面板仍可随时打开查看
            </Text>
          </Column>
          <Switch checked={enabledDraft} onChange={(v) => setEnabledDraft(v)} />
        </Row>

        <Column style={{ width: "fill", gap: 8 }}>
          <Row style={{ width: "fill", align: "center", gap: 8 }}>
            <Text style={{ fontSize: 13.5, fontWeight: "semibold" }}>语录来源</Text>
            <Spacer />
            <PlumeBadge
              text={() => (sourceDraft() === "custom" ? "仅自定义" : sourceDraft() === "mixed" ? "混合轮换" : "内置精选")}
              tone="info"
              dot
            />
          </Row>
          <PlumeSegmented
            labels="内置精选,仅自定义,混合轮换"
            selected={sourceIdx}
            fillWidth
            onChange={(idx: number) => {
              const chosen = sourceByIdx[idx] ?? "builtin"
              setSourceDraft(chosen)
            }}
          />
          <Text style={{ fontSize: 11.5, color: "textMuted" }}>{sourceDesc()}</Text>
        </Column>

        <Column style={{ width: "fill", gap: 8 }}>
          <Row style={{ width: "fill", align: "center", gap: 8 }}>
            <Text style={{ fontSize: 13.5, fontWeight: "semibold" }}>自定义语录（每行一条）</Text>
            <Spacer />
            <Text style={{ fontSize: 11, color: "textMuted" }}>
              {lineCount()} / 100 条 · {charCount()} / 2048 字
            </Text>
          </Row>

          <PlumeSegmentedBar
            value={() => lineCount()}
            total={100}
            tone={() => (lineCount() > 90 ? "warning" : "accent")}
            style={{ width: "fill" }}
          />

          <TextInput
            value={customDraft}
            multiline
            placeholder="每行输入一条你喜欢的句子，例如：&#10;写好每一行克制而清晰的代码。&#10;慢慢来，反而比较快。"
            label="Custom quotes editor"
            style={{ width: "fill", height: 112 }}
          />
        </Column>

        <Show when={errMsg() !== ""}>
          <Text style={{ fontSize: 12, color: "danger" }}>{errMsg()}</Text>
        </Show>

        <Show when={savedTip() !== ""}>
          <Text style={{ fontSize: 12, color: "success" }}>{savedTip()}</Text>
        </Show>

        <Row style={{ width: "fill", align: "center", gap: 8 }}>
          <Text style={{ fontSize: 11, color: "textMuted" }}>
            原生 TSX 渲染（presentation: tsx · 零 WebView）
          </Text>
          <Spacer />
          <PlumeButton
            text={() => (busy() ? "保存中..." : "保存设置")}
            tone="primary"
            size="md"
            pill
            disabled={() => busy()}
            onClick={saveSettings}
          />
        </Row>
      </PlumeCard>
    </Column>
  )
}
