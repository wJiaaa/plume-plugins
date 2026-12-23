import {
  Column, Row, Text, Switch, TextInput, Spacer, Show,
  createSignal, createMemo,
} from "mygo/ui"
import {
  PlumeCard, PlumeBadge, PlumeButton, PlumeSegmented, PlumeSegmentedBar,
  PlumeHost, useSignal,
} from "mygo/go"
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

const sourceByIdx = ["builtin", "custom", "mixed"] as const

// 每日一句原生 TSX 设置页（presentation: "tsx"，直接嵌入 Plume「设置 › 扩展」）。
export default function Settings() {
  const [isDark] = useSignal<boolean>("darkMode")
  const [locale] = useSignal<string>("locale")
  const [state, setState] = createSignal<QuoteState>(emptyState)
  const [loaded, setLoaded] = createSignal(false)
  const [busy, setBusy] = createSignal(false)
  const [enabledDraft, setEnabledDraft] = createSignal(true)
  const [sourceDraft, setSourceDraft] = createSignal("builtin")
  const [sourceIdx, setSourceIdx] = createSignal(0)
  const [customDraft, setCustomDraft] = createSignal("")
  const [errMsg, setErrMsg] = createSignal("")
  const [savedTip, setSavedTip] = createSignal("")

  const copy = createMemo(() => copyForLocale(locale() || state().locale))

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
        setLoaded(true)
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
    const c = copy()
    if (s === "custom") return c.sourceDescCustom
    if (s === "mixed") return c.sourceDescMixed
    return c.sourceDescBuiltin
  }

  const sourceBadge = () => {
    const s = sourceDraft()
    const c = copy()
    if (s === "custom") return c.sourceCustom
    if (s === "mixed") return c.sourceMixed
    return c.sourceBuiltin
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
      copy().noticeSaved,
    )
  }

  return (
    <Column style={{ width: "fill", gap: 14 }}>
      {/* 实时预览今日卡片 */}
      <QuoteCard
        state={state}
        isDark={isDark}
        busy={busy}
        loaded={loaded}
        compact
        onNext={() => { void runRPC("quote.next") }}
        onReset={() => { void runRPC("quote.reset", {}, false, copy().noticeReset) }}
        onToggleFav={() => {
          const wasFav = state().isFavorite
          void runRPC(
            "quote.toggleFavorite",
            { text: state().text },
            false,
            wasFav ? copy().noticeFavRemoved : copy().noticeFavAdded,
          )
        }}
      />

      {/* 偏好配置卡片 */}
      <PlumeCard variant="elevated" padX={16} padY={16} gap={14} style={{ width: "fill" }}>
        <Row style={{ width: "fill", align: "center", gap: 10 }}>
          <Column style={{ grow: 1, gap: 2 }}>
            <Text style={{ fontSize: 13.5, fontWeight: "semibold" }}>{() => copy().welcomeToggleTitle}</Text>
            <Text style={{ fontSize: 11.5, color: "textMuted" }}>
              {() => copy().welcomeToggleDesc}
            </Text>
          </Column>
          <Switch checked={enabledDraft} onChange={(v) => setEnabledDraft(v)} />
        </Row>

        <Column style={{ width: "fill", gap: 8 }}>
          <Row style={{ width: "fill", align: "center", gap: 8 }}>
            <Text style={{ fontSize: 13.5, fontWeight: "semibold" }}>{() => copy().sourceTitle}</Text>
            <Spacer />
            <PlumeBadge
              text={sourceBadge}
              tone="info"
              dot
            />
          </Row>
          <PlumeSegmented
            labels={() => copy().sourceLabels}
            selected={sourceIdx}
            fillWidth
            onChange={(idx: number) => {
              const chosen = sourceByIdx[idx] ?? "builtin"
              setSourceDraft(chosen)
            }}
          />
          <Text style={{ fontSize: 11.5, color: "textMuted" }}>{() => sourceDesc()}</Text>
        </Column>

        <Column style={{ width: "fill", gap: 8 }}>
          <Row style={{ width: "fill", align: "center", gap: 8 }}>
            <Text style={{ fontSize: 13.5, fontWeight: "semibold" }}>{() => copy().customTitle}</Text>
            <Spacer />
            <Text style={{ fontSize: 11, color: "textMuted" }}>
              {() => copy().customStats(lineCount(), charCount())}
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
            placeholder={copy().customPlaceholder}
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
            {() => copy().nativeHint}
          </Text>
          <Spacer />
          <PlumeButton
            text={() => (busy() ? copy().savingBtn : copy().saveBtn)}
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
