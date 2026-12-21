import {
  Column, Row, Text, Tabs, TextInput, ScrollView, Spacer, Show, For,
  createSignal, onShortcut, clipboard,
} from "mygo/ui"
import { PlumeCard, PlumeBadge, PlumeButton, PlumeHost, useSignal } from "mygo/go"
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

// 每日一句右侧面板原生 TSX 视图（presentation: "tsx"）。
export default function QuotePanel() {
  const [isDark] = useSignal<boolean>("darkMode")
  const [state, setState] = createSignal<QuoteState>(emptyState)
  const [busy, setBusy] = createSignal(false)
  const [tabIdx, setTabIdx] = createSignal(0)
  const [quickDraft, setQuickDraft] = createSignal("")
  const [errMsg, setErrMsg] = createSignal("")

  const runRPC = async (method: string, args: Record<string, any> = {}, notice?: string) => {
    if (busy()) return
    setBusy(true)
    setErrMsg("")
    try {
      const next = (await PlumeHost.rpc(method, args)) as QuoteState
      if (next && typeof next.text === "string") {
        setState(next)
      }
      if (notice) {
        PlumeHost.notify(notice, "info")
      }
    } catch (e: any) {
      setErrMsg(String(e?.message ?? e))
    } finally {
      setBusy(false)
    }
  }

  // 在挂载完成后的首帧异步向 Go 子进程拉取最新语录与收藏状态，避免挂载期同步写信号。
  setTimeout(() => {
    void runRPC("quote.state")
  }, 0)

  // 原生键盘快捷切换（声明式 JSON 无法提供）
  onShortcut("Right", () => {
    if (tabIdx() === 0) void runRPC("quote.next")
  })
  onShortcut("Left", () => {
    if (tabIdx() === 0) void runRPC("quote.prev")
  })

  const submitQuickAdd = async () => {
    const val = quickDraft().trim()
    if (!val || busy()) return
    await runRPC("quote.addCustom", { text: val }, "已收录到自定义语录")
    if (!errMsg()) {
      setQuickDraft("")
      setTabIdx(0)
    }
  }

  return (
    <Column style={{ width: "fill", height: "fill", padding: 16, gap: 14, background: "background" }}>
      {/* 顶栏标题 */}
      <Row style={{ width: "fill", align: "center", gap: 8 }}>
        <Column style={{ grow: 1, gap: 2 }}>
          <Text style={{ fontSize: 16, fontWeight: "bold" }}>每日一句</Text>
          <Text style={{ fontSize: 11, color: "textMuted" }}>
            ← / → 键盘切句 · 同步更新新对话欢迎页
          </Text>
        </Column>
        <PlumeBadge
          text={() => `收藏 ${(state().favorites ?? []).length}`}
          tone="info"
          dot
        />
      </Row>

      {/* 核心艺术语录卡 */}
      <QuoteCard
        state={state}
        isDark={isDark}
        busy={busy}
        onPrev={() => { void runRPC("quote.prev") }}
        onNext={() => { void runRPC("quote.next") }}
        onReset={() => { void runRPC("quote.reset", {}, "已恢复今日语录") }}
        onToggleFav={() => {
          const wasFav = state().isFavorite
          void runRPC("quote.toggleFavorite", { text: state().text }, wasFav ? "已移出收藏夹" : "已加入收藏夹")
        }}
      />

      <Show when={errMsg() !== ""}>
        <Text style={{ fontSize: 12, color: "danger" }}>{errMsg()}</Text>
      </Show>

      {/* 下半区：收藏夹与快速新增 */}
      <Tabs
        selected={tabIdx}
        labels={["收藏夹", "快速记一句"]}
        style={{ width: "fill" }}
      />

      <Column style={{ width: "fill", grow: 1, minHeight: 0 }}>
        <Show when={tabIdx() === 0}>
          <PlumeCard variant="surface" padX={12} padY={12} gap={8} style={{ width: "fill", grow: 1 }}>
            <Show
              when={(state().favorites ?? []).length > 0}
              fallback={
                <Column style={{ width: "fill", padding: 18, align: "center", gap: 6 }}>
                  <Text style={{ fontSize: 13, fontWeight: "medium" }}>还没有收藏的语录</Text>
                  <Text style={{ fontSize: 11, color: "textMuted" }}>
                    点击上方「收藏」按钮，把喜欢的句子留在这里随时回看。
                  </Text>
                </Column>
              }
            >
              <ScrollView style={{ width: "fill", grow: 1 }}>
                <Column style={{ width: "fill", gap: 6 }}>
                  <For each={state().favorites ?? []}>
                    {(item) => (
                      <Row
                        style={{
                          width: "fill",
                          align: "center",
                          padding: [8, 10],
                          gap: 8,
                          radius: 8,
                          background: "background",
                          borderWidth: 1,
                          borderColor: "border",
                        }}
                      >
                        <Text style={{ grow: 1, fontSize: 12.5 }}>{item}</Text>
                        <PlumeButton
                          text="复制"
                          tone="ghost"
                          size="xs"
                          onClick={() => {
                            clipboard.write(item)
                            PlumeHost.notify("已复制收藏语录", "success")
                          }}
                        />
                        <PlumeButton
                          text="移除"
                          tone="ghost"
                          size="xs"
                          onClick={() => { void runRPC("quote.toggleFavorite", { text: item }, "已移出收藏夹") }}
                        />
                      </Row>
                    )}
                  </For>
                </Column>
              </ScrollView>
            </Show>
          </PlumeCard>
        </Show>

        <Show when={tabIdx() === 1}>
          <PlumeCard variant="surface" padX={14} padY={14} gap={10} style={{ width: "fill" }}>
            <Text style={{ fontSize: 13, fontWeight: "semibold" }}>收录一句自己的灵感</Text>
            <Text style={{ fontSize: 11, color: "textMuted" }}>
              保存后自动加入自定义语录库；若当前为「内置精选」，将自动切为「混合轮换」。
            </Text>
            <Row style={{ width: "fill", gap: 8, align: "center" }}>
              <TextInput
                value={quickDraft}
                placeholder="写一句想在每天新对话看到的句子，回车收录..."
                label="Quick add quote"
                style={{ grow: 1 }}
                onSubmit={() => { void submitQuickAdd() }}
              />
              <PlumeButton
                text="收录"
                tone="primary"
                size="md"
                pill
                disabled={() => busy() || quickDraft().trim().length === 0}
                onClick={() => { void submitQuickAdd() }}
              />
            </Row>
          </PlumeCard>
        </Show>
      </Column>
    </Column>
  )
}
