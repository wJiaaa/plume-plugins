import {
  Column, Row, Text, Tabs, TextInput, ScrollView, Show, For,
  createSignal, createMemo,
} from "mygo/ui"
import { PlumeCard, PlumeBadge, PlumeButton, PlumeHost, PlumeKeyScope, useSignal } from "mygo/go"
import { QuoteCard } from "./QuoteCard"
import { copyForLocale, type QuoteState } from "./i18n"

const emptyState: QuoteState = {
  enabled: true,
  source: "builtin",
  customQuotes: [],
  customQuotesText: "",
  favorites: [],
  text: "",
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
  const [locale] = useSignal<string>("locale")
  const [state, setState] = createSignal<QuoteState>(emptyState)
  const [loaded, setLoaded] = createSignal(false)
  const [busy, setBusy] = createSignal(false)
  const [tabIdx, setTabIdx] = createSignal(0)
  const [quickDraft, setQuickDraft] = createSignal("")
  const [errMsg, setErrMsg] = createSignal("")

  const copy = createMemo(() => copyForLocale(locale() || state().locale))

  const runRPC = async (method: string, args: Record<string, any> = {}, notice?: string) => {
    if (busy()) return
    setBusy(true)
    setErrMsg("")
    try {
      const next = (await PlumeHost.rpc(method, args)) as QuoteState
      if (next && typeof next.text === "string") {
        setState(next)
        setLoaded(true)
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

  const submitQuickAdd = async () => {
    const val = quickDraft().trim()
    if (!val || busy()) return
    await runRPC("quote.addCustom", { text: val }, copy().noticeQuickAdded)
    if (!errMsg()) {
      setQuickDraft("")
      setTabIdx(0)
    }
  }

  const copyFavorite = async (item: string) => {
    try {
      await PlumeHost.copyText(item)
      PlumeHost.notify(copy().copiedFavorite, "success")
    } catch {
      // ignore clipboard errors when permission denied
    }
  }

  return (
    <PlumeKeyScope
      key="daily-quote-panel-keys"
      keys="ArrowLeft,ArrowRight"
      focusable
      style={{ width: "fill", height: "fill", minWidth: 0, minHeight: 0 }}
      onKey={(k: string) => {
        if (tabIdx() !== 0) return
        if (k === "ArrowRight") {
          void runRPC("quote.next")
        } else if (k === "ArrowLeft") {
          void runRPC("quote.prev")
        }
      }}
    >
      <Column style={{ width: "fill", height: "fill", padding: 16, gap: 14, background: "background" }}>
        {/* 顶栏标题 */}
        <Row style={{ width: "fill", align: "center", gap: 8 }}>
          <Column style={{ grow: 1, gap: 2 }}>
            <Text style={{ fontSize: 16, fontWeight: "bold" }}>{() => copy().title}</Text>
            <Text style={{ fontSize: 11, color: "textMuted" }}>
              {() => copy().panelSubtitle}
            </Text>
          </Column>
          <PlumeBadge
            text={() => copy().favoritesCount((state().favorites ?? []).length)}
            tone="info"
            dot
          />
        </Row>

        {/* 核心艺术语录卡 */}
        <QuoteCard
          state={state}
          isDark={isDark}
          busy={busy}
          loaded={loaded}
          onPrev={() => { void runRPC("quote.prev") }}
          onNext={() => { void runRPC("quote.next") }}
          onReset={() => { void runRPC("quote.reset", {}, copy().noticeReset) }}
          onToggleFav={() => {
            const wasFav = state().isFavorite
            void runRPC(
              "quote.toggleFavorite",
              { text: state().text },
              wasFav ? copy().noticeFavRemoved : copy().noticeFavAdded,
            )
          }}
        />

        <Show when={errMsg() !== ""}>
          <Text style={{ fontSize: 12, color: "danger" }}>{errMsg()}</Text>
        </Show>

        {/* 下半区：收藏夹与快速新增 */}
        <Tabs
          selected={tabIdx}
          labels={[copy().tabFavorites, copy().tabQuickAdd]}
          style={{ width: "fill" }}
        />

        <Column style={{ width: "fill", grow: 1, minHeight: 0 }}>
          <Show when={tabIdx() === 0}>
            <PlumeCard variant="surface" padX={12} padY={12} gap={8} style={{ width: "fill", grow: 1 }}>
              <Show
                when={(state().favorites ?? []).length > 0}
                fallback={
                  <Column style={{ width: "fill", padding: 18, align: "center", gap: 6 }}>
                    <Text style={{ fontSize: 13, fontWeight: "medium" }}>{() => copy().favoritesEmptyTitle}</Text>
                    <Text style={{ fontSize: 11, color: "textMuted" }}>
                      {() => copy().favoritesEmptyDesc}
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
                            text={() => copy().copyBtn}
                            tone="ghost"
                            size="xs"
                            onClick={() => { void copyFavorite(item) }}
                          />
                          <PlumeButton
                            text={() => copy().removeBtn}
                            tone="ghost"
                            size="xs"
                            onClick={() => {
                              void runRPC("quote.toggleFavorite", { text: item }, copy().noticeFavRemoved)
                            }}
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
              <Text style={{ fontSize: 13, fontWeight: "semibold" }}>{() => copy().quickAddTitle}</Text>
              <Text style={{ fontSize: 11, color: "textMuted" }}>
                {() => copy().quickAddDesc}
              </Text>
              <Row style={{ width: "fill", gap: 8, align: "center" }}>
                <TextInput
                  value={quickDraft}
                  placeholder={copy().quickAddPlaceholder}
                  label="Quick add quote"
                  style={{ grow: 1 }}
                  onSubmit={() => { void submitQuickAdd() }}
                />
                <PlumeButton
                  text={() => copy().quickAddBtn}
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
    </PlumeKeyScope>
  )
}
