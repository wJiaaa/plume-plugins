import { Box, Column, Row, Text, Show, For, createMemo, createSignal } from "mygo/ui"
import { PlumeHost, PlumeIcon, PlumeIconButton, PlumeScrollView, PlumeSegmented } from "mygo/go"
import {
  formatDurationMs,
  formatExternalEngineTag,
  formatMillisDateTime,
  relatedEntries,
  sourceLabel,
  statusLabel,
  type TraceCopy,
  type TraceEntry,
  type TraceHookTrace,
} from "./i18n"
import { codeSurfaceBg, codeSurfaceFg, radiusSM, type ThemeTokens } from "./theme"

function hookInnerText(hk: TraceHookTrace, copy: TraceCopy): string {
  if (hk.hook === "tool.approve") {
    return hk.inner === "ran" ? copy.hookAsked : copy.hookNotAsked
  }
  switch (hk.inner) {
    case "ran":
      return copy.hookRan
    case "stopped":
      return copy.hookStopped
    default:
      return copy.hookUnreached
  }
}

function formatHookLayerLine(
  layer: { plugin: string; order?: number; outcome: string; changedInput?: boolean; changedOutput?: boolean },
  copy: TraceCopy,
): string {
  const parts: string[] = []
  if (layer.outcome === "answered") {
    parts.push(copy.hookAnswered)
  } else if (layer.outcome === "failed") {
    parts.push(copy.hookFailed)
  } else {
    parts.push(copy.hookNext)
  }
  if (layer.changedInput) parts.push(copy.hookChgIn)
  if (layer.changedOutput) parts.push(copy.hookChgOut)
  return `${layer.plugin} · ${layer.order ?? 0} · ${parts.join(copy.hookSeparator)}`
}

function DetailCodeBlock(props: {
  blockKey: string
  title: () => string
  text: () => string
  copy: () => TraceCopy
  th: () => ThemeTokens
}) {
  const [copied, setCopied] = createSignal(false)
  let resetTimer: any = null

  const handleCopy = () => {
    const val = props.text()
    if (!val) return
    try {
      void PlumeHost.copyText(val)
      setCopied(true)
      if (resetTimer) clearTimeout(resetTimer)
      resetTimer = setTimeout(() => setCopied(false), 1500)
    } catch {
      // 忽略偶发剪贴板写入错误
    }
  }

  return (
    <Show when={() => props.text().trim() !== ""}>
      <Column key={`trace-blk-${props.blockKey}`} style={{ width: "fill", gap: 4 }}>
        <Row style={{ width: "fill", align: "center", gap: 6 }}>
          <Text
            style={{
              grow: 1,
              minWidth: 0,
              fontSize: 12,
              color: () => props.th().inkFaint,
              singleLine: true,
            }}
          >
            {() => props.title()}
          </Text>
          <PlumeIconButton
            key={`trace-copy-${props.blockKey}`}
            icon={() => (copied() ? "check" : "copy")}
            label={() => (copied() ? props.copy().copied : props.copy().copy)}
            tooltip={() => (copied() ? props.copy().copied : props.copy().copy)}
            tone="ghost"
            size={22}
            iconSize={12}
            onClick={handleCopy}
          />
        </Row>
        <Box
          style={{
            width: "fill",
            padding: 8,
            radius: () => radiusSM(props.th()),
            borderWidth: 1,
            borderColor: () => props.th().lineSoft,
            background: () => codeSurfaceBg(props.th()),
          }}
        >
          <Text
            selectable
            style={{
              font: "monospace",
              fontSize: 11.5,
              lineHeight: 1.45,
              color: () => codeSurfaceFg(props.th()),
            }}
          >
            {() => props.text()}
          </Text>
        </Box>
      </Column>
    </Show>
  )
}

function FactRow(props: { label: () => string; value: () => string; th: () => ThemeTokens }) {
  return (
    <Show when={() => props.value().trim() !== ""}>
      <Row style={{ width: "fill", gap: 12, align: "start" }}>
        <Text
          style={{
            width: 72,
            fontSize: 12,
            color: () => props.th().inkFaint,
            noShrink: true,
          }}
        >
          {() => props.label()}
        </Text>
        <Text
          selectable
          style={{
            grow: 1,
            minWidth: 0,
            fontSize: 12,
            color: () => props.th().ink,
          }}
        >
          {() => props.value()}
        </Text>
      </Row>
    </Show>
  )
}

// TraceDetail 渲染调用轨迹详情抽屉（顶栏导航 + 内容/信息/原始三标签 + 请求摘要/钩子层级/关联跳转/等宽代码块复制）。
export function TraceDetail(props: {
  entry: () => TraceEntry | null
  allEntries: () => TraceEntry[]
  filteredEntries: () => TraceEntry[]
  tab: () => number
  scrollSeq: () => number
  narrow: () => boolean
  width: () => number
  copy: () => TraceCopy
  th: () => ThemeTokens
  onChangeTab: (tab: number) => void
  onClose: () => void
  onSelectEntry: (e: TraceEntry) => void
}) {
  const neighbor = (step: number): TraceEntry | null => {
    const cur = props.entry()
    if (!cur) return null
    const list = props.filteredEntries()
    for (let i = 0; i < list.length; i++) {
      if (list[i].id === cur.id) {
        const j = i + step
        return j >= 0 && j < list.length ? list[j] : null
      }
    }
    return null
  }

  const prevEntry = createMemo(() => neighbor(-1))
  const nextEntry = createMemo(() => neighbor(1))

  const related = createMemo(() => {
    const cur = props.entry()
    if (!cur) return []
    return relatedEntries(props.allEntries(), cur)
  })
  const relatedIds = createMemo(() => related().map((r) => r.id))
  const relatedMap = createMemo(() => {
    const m: Record<string, TraceEntry> = {}
    const list = related()
    for (let i = 0; i < list.length; i++) m[list[i].id] = list[i]
    return m
  })

  const tabLabelsJSON = createMemo(() => {
    const c = props.copy()
    return JSON.stringify([c.tabContent, c.tabInfo, c.tabRaw])
  })

  const usageJSON = createMemo(() => {
    const u = props.entry()?.usage
    if (!u) return ""
    try {
      return JSON.stringify(u, null, 2)
    } catch {
      return ""
    }
  })

  const rawJSON = createMemo(() => {
    const ent = props.entry()
    if (!ent) return ""
    try {
      return JSON.stringify([ent], null, 2)
    } catch {
      return ""
    }
  })

  const toolNamesText = createMemo(() => {
    const names = props.entry()?.request?.toolNames
    if (!names || names.length === 0) return ""
    return names.join(", ")
  })

  const hookIndices = createMemo(() => {
    const hooks = props.entry()?.hooks
    if (!hooks || hooks.length === 0) return []
    return hooks.map((_, i) => String(i))
  })

  return (
    <Column
      key="trace-detail-drawer"
      label={() => props.copy().details}
      style={{
        height: "fill",
        minHeight: 0,
        minWidth: 0,
        grow: () => (props.narrow() ? 1 : 0),
        width: () => (props.narrow() ? "fill" : props.width()),
        noShrink: () => !props.narrow(),
      }}
    >
      {/* 详情抽屉顶栏 */}
      <Row
        key="trace-detail-head"
        style={{
          width: "fill",
          height: 36,
          noShrink: true,
          padding: [0, 8, 0, 8],
          gap: 6,
          align: "center",
        }}
      >
        <PlumeIconButton
          key="trace-detail-close"
          icon="arrow-left"
          label={() => props.copy().closeDetail}
          tooltip={() => props.copy().closeDetail}
          tone="ghost"
          size={24}
          iconSize={14}
          onClick={props.onClose}
        />
        <Text
          style={{
            grow: 1,
            minWidth: 0,
            fontSize: 12,
            fontWeight: "medium",
            color: () => props.th().inkMuted,
            singleLine: true,
            ellipsis: true,
          }}
        >
          {() => {
            const ent = props.entry()
            if (!ent) return ""
            return `#${ent.seq} · ${sourceLabel(props.copy(), ent.source)}`
          }}
        </Text>
        <PlumeIconButton
          key="trace-detail-prev"
          icon="chevron-left"
          label={() => props.copy().previous}
          tooltip={() => props.copy().previous}
          tone="ghost"
          size={24}
          iconSize={14}
          disabled={() => prevEntry() === null}
          onClick={() => {
            const target = prevEntry()
            if (target) props.onSelectEntry(target)
          }}
        />
        <PlumeIconButton
          key="trace-detail-next"
          icon="chevron-right"
          label={() => props.copy().next}
          tooltip={() => props.copy().next}
          tone="ghost"
          size={24}
          iconSize={14}
          disabled={() => nextEntry() === null}
          onClick={() => {
            const target = nextEntry()
            if (target) props.onSelectEntry(target)
          }}
        />
      </Row>

      {/* 内容 / 信息 / 原始 三段切换栏 */}
      <Row
        key="trace-detail-tabs"
        style={{
          width: "fill",
          noShrink: true,
          padding: [0, 8, 6, 8],
          borderWidth: [0, 0, 1, 0],
          borderColor: () => props.th().lineSoft,
        }}
      >
        <PlumeSegmented
          key="trace-detail-seg"
          labels={() => tabLabelsJSON()}
          selected={props.tab}
          compact
          fillWidth={false}
          onChange={props.onChangeTab}
        />
      </Row>

      {/* 详情内容滚动体 */}
      <PlumeScrollView
        key="trace-detail-scroll"
        topInset={4}
        bottomInset={4}
        scrollToY={0}
        scrollSeq={() => props.scrollSeq()}
        style={{ width: "fill", grow: 1, minHeight: 0 }}
      >
        <Column
          key="trace-detail-body"
          style={{
            width: "fill",
            padding: 12,
            gap: 10,
          }}
        >
          {/* Tab 0: 内容 */}
          <Show when={() => props.tab() === 0 && props.entry() !== null}>
            <Column style={{ width: "fill", gap: 10 }}>
              <Show when={() => (props.entry()?.summary || "").trim() !== ""}>
                <Text
                  selectable
                  style={{
                    fontSize: 13,
                    fontWeight: "medium",
                    color: () => props.th().ink,
                  }}
                >
                  {() => props.entry()?.summary || ""}
                </Text>
              </Show>

              <DetailCodeBlock
                blockKey="input"
                title={() => props.copy().input}
                text={() => props.entry()?.input || ""}
                copy={props.copy}
                th={props.th}
              />
              <DetailCodeBlock
                blockKey="output"
                title={() => props.copy().output}
                text={() => props.entry()?.output || ""}
                copy={props.copy}
                th={props.th}
              />
              <DetailCodeBlock
                blockKey="detail"
                title={() => props.copy().details}
                text={() => props.entry()?.detail || ""}
                copy={props.copy}
                th={props.th}
              />

              {/* 经过的钩子洋葱拦截层级 */}
              <Show when={() => hookIndices().length > 0}>
                <Column key="trace-detail-hooks" style={{ width: "fill", gap: 6 }}>
                  <Text style={{ fontSize: 12, color: () => props.th().inkFaint }}>
                    {() => props.copy().hooksTitle}
                  </Text>
                  <For each={hookIndices()}>
                    {(idxStr: string) => {
                      const hk = () => props.entry()?.hooks?.[Number(idxStr)]
                      const layerIndices = createMemo(() => {
                        const layers = hk()?.layers
                        return layers ? layers.map((_, j) => String(j)) : []
                      })
                      return (
                        <Show when={() => hk() != null}>
                          <Column key={`trace-hk-${idxStr}`} style={{ width: "fill", gap: 2 }}>
                            <Text
                              style={{
                                font: "monospace",
                                fontSize: 12,
                                color: () => props.th().inkMuted,
                              }}
                            >
                              {() => hk()?.hook || ""}
                            </Text>
                            <Column
                              style={{
                                width: "fill",
                                padding: [2, 0, 2, 10],
                                gap: 2,
                                borderWidth: [0, 0, 0, 1],
                                borderColor: () => props.th().lineSoft,
                              }}
                            >
                              <For each={layerIndices()}>
                                {(jStr: string) => {
                                  const layer = () => hk()?.layers?.[Number(jStr)]
                                  return (
                                    <Show when={() => layer() != null}>
                                      <Text
                                        style={{
                                          fontSize: 12,
                                          color: () =>
                                            layer()?.outcome === "failed"
                                              ? props.th().danger
                                              : props.th().inkMuted,
                                        }}
                                      >
                                        {() => {
                                          const l = layer()
                                          return l ? formatHookLayerLine(l, props.copy()) : ""
                                        }}
                                      </Text>
                                    </Show>
                                  )
                                }}
                              </For>
                              <Text style={{ fontSize: 12, color: () => props.th().inkFaint }}>
                                {() => {
                                  const cur = hk()
                                  return cur ? hookInnerText(cur, props.copy()) : ""
                                }}
                              </Text>
                            </Column>
                          </Column>
                        </Show>
                      )
                    }}
                  </For>
                </Column>
              </Show>

              {/* 同 callId / requestId 关联条目跳转 */}
              <Show when={() => relatedIds().length > 0}>
                <Column key="trace-detail-related" style={{ width: "fill", gap: 4 }}>
                  <Text style={{ fontSize: 12, color: () => props.th().inkFaint }}>
                    {() => props.copy().related}
                  </Text>
                  <For each={relatedIds()}>
                    {(relId: string) => {
                      const other = () => relatedMap()[relId]
                      const relText = () => {
                        const o = other()
                        return o ? `#${o.seq} · ${sourceLabel(props.copy(), o.source)}` : ""
                      }
                      return (
                        <Row
                          key={`trace-rel-${relId}`}
                          focusable
                          label={() => relText()}
                          style={{
                            width: "fill",
                            height: 28,
                            padding: [0, 8, 0, 8],
                            gap: 6,
                            align: "center",
                            radius: () => radiusSM(props.th()),
                            cursor: "pointer",
                            hover: () => ({ background: props.th().cardHover }),
                            pressed: () => ({ background: props.th().elevated }),
                          }}
                          onClick={() => {
                            const o = other()
                            if (o) props.onSelectEntry(o)
                          }}
                        >
                          <Text
                            style={{
                              grow: 1,
                              minWidth: 0,
                              fontSize: 12.5,
                              color: () => props.th().ink,
                              singleLine: true,
                              ellipsis: true,
                            }}
                          >
                            {() => relText()}
                          </Text>
                          <PlumeIcon name="arrow-up-right" size={12} tone="faint" />
                        </Row>
                      )
                    }}
                  </For>
                </Column>
              </Show>
            </Column>
          </Show>

          {/* Tab 1: 信息 */}
          <Show when={() => props.tab() === 1 && props.entry() !== null}>
            <Column style={{ width: "fill", gap: 10 }}>
              <Column key="trace-detail-facts" style={{ width: "fill", gap: 4 }}>
                <FactRow
                  label={() => props.copy().statusLabel}
                  value={() => statusLabel(props.copy(), props.entry()?.status)}
                  th={props.th}
                />
                <FactRow
                  label={() => props.copy().engineLabel}
                  value={() => formatExternalEngineTag(props.entry()?.engineId) || props.entry()?.engineId || ""}
                  th={props.th}
                />
                <FactRow
                  label={() => props.copy().providerLabel}
                  value={() => props.entry()?.provider || ""}
                  th={props.th}
                />
                <FactRow
                  label={() => props.copy().modelLabel}
                  value={() => props.entry()?.model || ""}
                  th={props.th}
                />
                <FactRow
                  label={() => props.copy().toolNameLabel}
                  value={() => props.entry()?.toolName || ""}
                  th={props.th}
                />
                <FactRow
                  label={() => props.copy().callIdLabel}
                  value={() => props.entry()?.callId || ""}
                  th={props.th}
                />
                <FactRow
                  label={() => props.copy().requestIdLabel}
                  value={() => props.entry()?.requestId || ""}
                  th={props.th}
                />
                <FactRow
                  label={() => props.copy().startedLabel}
                  value={() => formatMillisDateTime(props.entry()?.startedAt)}
                  th={props.th}
                />
                <FactRow
                  label={() => props.copy().endedLabel}
                  value={() => formatMillisDateTime(props.entry()?.finishedAt)}
                  th={props.th}
                />
                <FactRow
                  label={() => props.copy().elapsedLabel}
                  value={() => {
                    const ms = props.entry()?.durationMs || 0
                    return ms > 0 ? formatDurationMs(ms) : ""
                  }}
                  th={props.th}
                />
                <FactRow
                  label={() => props.copy().messageCountLabel}
                  value={() => {
                    const n = props.entry()?.request?.messageCount
                    return typeof n === "number" && n > 0 ? String(n) : ""
                  }}
                  th={props.th}
                />
                <FactRow
                  label={() => props.copy().toolCountLabel}
                  value={() => {
                    const n = props.entry()?.request?.toolCount
                    return typeof n === "number" && n > 0 ? String(n) : ""
                  }}
                  th={props.th}
                />
                <FactRow
                  label={() => props.copy().stopReasonLabel}
                  value={() => props.entry()?.request?.stopReason || ""}
                  th={props.th}
                />
              </Column>
              <DetailCodeBlock
                blockKey="usage"
                title={() => props.copy().tokensLabel}
                text={usageJSON}
                copy={props.copy}
                th={props.th}
              />
              <DetailCodeBlock
                blockKey="info-tools"
                title={() => props.copy().toolNamesLabel}
                text={toolNamesText}
                copy={props.copy}
                th={props.th}
              />
            </Column>
          </Show>

          {/* Tab 2: 原始记录 */}
          <Show when={() => props.tab() === 2 && props.entry() !== null}>
            <DetailCodeBlock
              blockKey="raw"
              title={() => props.copy().tabRaw}
              text={rawJSON}
              copy={props.copy}
              th={props.th}
            />
          </Show>
        </Column>
      </PlumeScrollView>
    </Column>
  )
}
