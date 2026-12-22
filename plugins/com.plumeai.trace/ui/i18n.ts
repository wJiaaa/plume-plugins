export type TraceSource =
  | "system"
  | "context"
  | "user"
  | "thinking"
  | "assistant"
  | "tool-call"
  | "tool-result"
  | "subagent"
  | "compaction"
  | "request"
  | "retry"
  | "lifecycle"
  | "notice"
  | "approval"
  | "hook"

export type TraceStatus = "running" | "done" | "error" | "cancelled" | "interrupted"

export const ALL_SOURCES: TraceSource[] = [
  "system",
  "context",
  "user",
  "thinking",
  "assistant",
  "tool-call",
  "tool-result",
  "subagent",
  "compaction",
  "request",
  "retry",
  "lifecycle",
  "notice",
  "approval",
  "hook",
]

export const ALL_STATUSES: TraceStatus[] = [
  "running",
  "error",
  "done",
  "cancelled",
  "interrupted",
]

export interface TraceUsage {
  input?: number
  output?: number
  cacheRead?: number
  cacheWrite?: number
  costUsd?: number
}

export interface TraceHookPass {
  plugin: string
  order?: number
  outcome: string
  changedInput?: boolean
  changedOutput?: boolean
}

export interface TraceHookTrace {
  hook: string
  layers?: TraceHookPass[]
  inner?: string
}

export interface TraceRequestMeta {
  messageCount?: number
  toolCount?: number
  toolNames?: string[]
  stopReason?: string
}

export interface TraceEntry {
  id: string
  seq: number
  turn: number
  ts: number
  engineId?: string
  source: TraceSource | string
  status?: TraceStatus | string
  summary: string
  detail?: string
  input?: string
  output?: string
  toolName?: string
  callId?: string
  requestId?: string
  provider?: string
  model?: string
  startedAt?: number
  finishedAt?: number
  durationMs?: number
  usage?: TraceUsage
  hooks?: TraceHookTrace[]
  request?: TraceRequestMeta
}

export interface TraceSnapshot {
  sessionId: string
  sessionTitle?: string
  engineId?: string
  fromHistory: boolean
  droppedCount: number
  version: number
  total: number
  offset: number
  nextOffset: number
  hasMore: boolean
  entries: TraceEntry[]
}

export interface TimeRange {
  from: number
  to: number
}

export interface TraceTotals {
  tools: number
  tokens: number
  cost: number
}

export interface TraceCopy {
  title: string
  searchPlaceholder: string
  clearSearch: string
  filter: string
  filterAll: string
  filterSourcesHeader: string
  filterStatusHeader: string
  clearFilters: string
  refresh: string
  collapseAll: string
  expandAll: string
  followLatest: string
  exportLabel: string
  exportJSON: string
  exportMD: string
  exportFilteredJSON: string
  exportFilteredMD: string
  exportAllJSON: string
  exportAllMD: string
  exportedOK: (format: string, count: number) => string
  timelineLabel: string
  clearRange: string
  loading: string
  empty: string
  noMatch: string
  turnLabel: (turn: number) => string
  toolsLabel: string
  tokensLabel: string
  details: string
  resizeDetail: string
  closeDetail: string
  previous: string
  next: string
  tabContent: string
  tabInfo: string
  tabRaw: string
  input: string
  output: string
  copy: string
  copied: string
  related: string
  statusLabel: string
  engineLabel: string
  providerLabel: string
  modelLabel: string
  toolNameLabel: string
  callIdLabel: string
  requestIdLabel: string
  startedLabel: string
  endedLabel: string
  elapsedLabel: string
  requestMetaTitle: string
  messageCountLabel: string
  toolCountLabel: string
  toolNamesLabel: string
  stopReasonLabel: string
  hooksTitle: string
  hookNext: string
  hookAnswered: string
  hookFailed: string
  hookChgIn: string
  hookChgOut: string
  hookRan: string
  hookStopped: string
  hookUnreached: string
  hookAsked: string
  hookNotAsked: string
  hookSeparator: string
  startedTurn: string
  endedTurn: string
  historyBadge: string
  droppedNotice: (count: number) => string
  dismissError: string
  sources: Record<TraceSource, string>
  statuses: Record<TraceStatus, string>
}

const zhCopy: TraceCopy = {
  title: "调用轨迹",
  searchPlaceholder: "搜索轨迹…",
  clearSearch: "清除搜索",
  filter: "筛选",
  filterAll: "全部",
  filterSourcesHeader: "来源",
  filterStatusHeader: "状态",
  clearFilters: "清除全部筛选",
  refresh: "刷新",
  collapseAll: "收起所有轮次",
  expandAll: "展开所有轮次",
  followLatest: "跟随最新",
  exportLabel: "导出",
  exportJSON: "导出 JSON",
  exportMD: "导出 Markdown",
  exportFilteredJSON: "导出当前筛选 JSON",
  exportFilteredMD: "导出当前筛选 Markdown",
  exportAllJSON: "导出全部 JSON",
  exportAllMD: "导出全部 Markdown",
  exportedOK: (format, count) => `已导出 ${format}（${count} 条）`,
  timelineLabel: "调用时间线",
  clearRange: "清除时间筛选",
  loading: "正在读取…",
  empty: "还没有运行记录",
  noMatch: "没有匹配的记录",
  turnLabel: (turn) => `第 ${turn} 轮`,
  toolsLabel: "工具调用",
  tokensLabel: "Token",
  details: "详情",
  resizeDetail: "调整记录详情宽度",
  closeDetail: "返回",
  previous: "上一条",
  next: "下一条",
  tabContent: "内容",
  tabInfo: "信息",
  tabRaw: "原始记录",
  input: "输入",
  output: "输出",
  copy: "复制",
  copied: "已复制",
  related: "关联记录",
  statusLabel: "状态",
  engineLabel: "引擎",
  providerLabel: "供应商",
  modelLabel: "模型",
  toolNameLabel: "工具",
  callIdLabel: "调用 ID",
  requestIdLabel: "请求 ID",
  startedLabel: "开始",
  endedLabel: "结束",
  elapsedLabel: "耗时",
  requestMetaTitle: "模型请求摘要",
  messageCountLabel: "消息数",
  toolCountLabel: "工具数",
  toolNamesLabel: "工具列表",
  stopReasonLabel: "结束原因",
  hooksTitle: "经过的钩子",
  hookNext: "往里交",
  hookAnswered: "自己给了结果，没往里交",
  hookFailed: "出错",
  hookChgIn: "改了参数",
  hookChgOut: "改了结果",
  hookRan: "本体执行",
  hookStopped: "本体按外层的设定停下，没有执行",
  hookUnreached: "没走到本体",
  hookAsked: "弹卡问人",
  hookNotAsked: "没问人",
  hookSeparator: "，",
  startedTurn: "开始运行",
  endedTurn: "运行结束",
  historyBadge: "历史只读",
  droppedNotice: (count) => `遥测事件流存在序号跳号，可能遗漏 ${count} 条记录。`,
  dismissError: "关闭提示",
  sources: {
    system: "系统提示词",
    context: "上下文注入",
    user: "用户消息",
    thinking: "思维链",
    assistant: "模型回复",
    "tool-call": "工具调用",
    "tool-result": "工具结果",
    subagent: "后台送达",
    compaction: "上下文压缩",
    request: "模型请求",
    retry: "失败重试",
    lifecycle: "执行状态",
    notice: "诊断提示",
    approval: "审批",
    hook: "钩子",
  },
  statuses: {
    running: "进行中",
    done: "完成",
    error: "失败",
    cancelled: "已取消",
    interrupted: "未记录完成",
  },
}

const enCopy: TraceCopy = {
  title: "Call Trace",
  searchPlaceholder: "Search trace…",
  clearSearch: "Clear search",
  filter: "Filter",
  filterAll: "All",
  filterSourcesHeader: "Source",
  filterStatusHeader: "Status",
  clearFilters: "Clear all filters",
  refresh: "Refresh",
  collapseAll: "Collapse all turns",
  expandAll: "Expand all turns",
  followLatest: "Follow latest",
  exportLabel: "Export",
  exportJSON: "Export JSON",
  exportMD: "Export Markdown",
  exportFilteredJSON: "Export filtered JSON",
  exportFilteredMD: "Export filtered Markdown",
  exportAllJSON: "Export all JSON",
  exportAllMD: "Export all Markdown",
  exportedOK: (format, count) => `Exported ${format} (${count} entries)`,
  timelineLabel: "Timeline",
  clearRange: "Clear range",
  loading: "Loading…",
  empty: "No trace entries yet",
  noMatch: "No matching entries",
  turnLabel: (turn) => `Turn ${turn}`,
  toolsLabel: "Tool calls",
  tokensLabel: "Tokens",
  details: "Details",
  resizeDetail: "Resize detail drawer",
  closeDetail: "Back",
  previous: "Previous",
  next: "Next",
  tabContent: "Content",
  tabInfo: "Info",
  tabRaw: "Raw",
  input: "Input",
  output: "Output",
  copy: "Copy",
  copied: "Copied",
  related: "Related",
  statusLabel: "Status",
  engineLabel: "Engine",
  providerLabel: "Provider",
  modelLabel: "Model",
  toolNameLabel: "Tool",
  callIdLabel: "Call ID",
  requestIdLabel: "Request ID",
  startedLabel: "Started",
  endedLabel: "Ended",
  elapsedLabel: "Elapsed",
  requestMetaTitle: "Model Request Summary",
  messageCountLabel: "Messages",
  toolCountLabel: "Tools",
  toolNamesLabel: "Tool names",
  stopReasonLabel: "Stop reason",
  hooksTitle: "Hooks Passed",
  hookNext: "Passed through",
  hookAnswered: "Answered directly",
  hookFailed: "Failed",
  hookChgIn: "Modified input",
  hookChgOut: "Modified output",
  hookRan: "Inner ran",
  hookStopped: "Blocked by outer layer",
  hookUnreached: "Inner not reached",
  hookAsked: "Prompted user",
  hookNotAsked: "No user prompt",
  hookSeparator: ", ",
  startedTurn: "Turn started",
  endedTurn: "Turn ended",
  historyBadge: "History",
  droppedNotice: (count) => `Telemetry sequence gap detected (${count} events may have been dropped).`,
  dismissError: "Dismiss",
  sources: {
    system: "System Prompt",
    context: "Context",
    user: "User",
    thinking: "Thinking",
    assistant: "Assistant",
    "tool-call": "Tool Call",
    "tool-result": "Tool Result",
    subagent: "Subagent",
    compaction: "Compaction",
    request: "Model Request",
    retry: "Retry",
    lifecycle: "Lifecycle",
    notice: "Notice",
    approval: "Approval",
    hook: "Hook",
  },
  statuses: {
    running: "Running",
    done: "Done",
    error: "Error",
    cancelled: "Cancelled",
    interrupted: "Interrupted",
  },
}

export function copyForLocale(locale?: string): TraceCopy {
  const norm = (locale || "").trim().toLowerCase()
  return norm.startsWith("en") ? enCopy : zhCopy
}

export function sourceLabel(copy: TraceCopy, src: string): string {
  return (copy.sources as Record<string, string>)[src] || src
}

export function statusLabel(copy: TraceCopy, st?: string): string {
  if (!st) return ""
  return (copy.statuses as Record<string, string>)[st] || st
}

export function entrySummaryText(copy: TraceCopy, ent: TraceEntry): string {
  if (ent.summary && ent.summary.trim() !== "") return ent.summary
  if (ent.source === "lifecycle") {
    return ent.status === "done" ? copy.endedTurn : copy.startedTurn
  }
  return sourceLabel(copy, ent.source)
}

export function formatDurationMs(ms?: number): string {
  if (!ms || ms < 0) return "0 ms"
  if (ms < 1000) return `${Math.round(ms)} ms`
  const sec = Math.round(ms / 1000)
  if (sec < 60) return `${sec}s`
  const m = Math.floor(sec / 60)
  const s = sec % 60
  return `${m}m${s < 10 ? "0" : ""}${s}s`
}

function pad2(n: number): string {
  return n < 10 ? `0${n}` : `${n}`
}

export function formatMillisClock(ms?: number): string {
  if (!ms || ms <= 0) return ""
  const d = new Date(ms)
  return `${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}`
}

export function formatMillisDateTime(ms?: number): string {
  if (!ms || ms <= 0) return ""
  const d = new Date(ms)
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}`
}

export function entryStartMs(e: TraceEntry): number {
  if (e.startedAt && e.startedAt > 0) return e.startedAt
  return e.ts || 0
}

export function entryEndMs(e: TraceEntry): number {
  if (e.finishedAt && e.finishedAt > 0) return e.finishedAt
  const st = entryStartMs(e)
  if (e.durationMs && e.durationMs > 0) return st + e.durationMs
  return st + 1
}

export function timeRangeContains(r: TimeRange, e: TraceEntry): boolean {
  const start = entryStartMs(e)
  let end = e.finishedAt || 0
  if (end <= 0) {
    end = e.durationMs && e.durationMs > 0 && start > 0 ? start + e.durationMs : start
  }
  return end >= r.from && start <= r.to
}

export function entryMatchesQuery(e: TraceEntry, needle: string): boolean {
  const fields = [
    e.id,
    e.source,
    e.status || "",
    e.engineId || "",
    e.summary,
    e.detail || "",
    e.input || "",
    e.output || "",
    e.toolName || "",
    e.callId || "",
    e.requestId || "",
    e.provider || "",
    e.model || "",
    `#${e.seq}`,
    e.request?.stopReason || "",
  ]
  for (let i = 0; i < fields.length; i++) {
    const f = fields[i]
    if (f && f.toLowerCase().includes(needle)) return true
  }
  if (e.request?.toolNames) {
    for (let i = 0; i < e.request.toolNames.length; i++) {
      if (e.request.toolNames[i].toLowerCase().includes(needle)) return true
    }
  }
  if (e.hooks) {
    for (let i = 0; i < e.hooks.length; i++) {
      const hk = e.hooks[i]
      if (hk.hook.toLowerCase().includes(needle)) return true
      if (hk.layers) {
        for (let j = 0; j < hk.layers.length; j++) {
          if (hk.layers[j].plugin.toLowerCase().includes(needle)) return true
        }
      }
    }
  }
  return false
}

export function filterTraceEntries(
  entries: TraceEntry[],
  query: string,
  selectedSources: Record<string, boolean>,
  selectedStatus: string,
  timeRange: TimeRange | null,
): TraceEntry[] {
  if (entries.length === 0) return []
  const needle = query.trim().toLowerCase()
  const hasSources = Object.keys(selectedSources).some((k) => selectedSources[k])
  const out: TraceEntry[] = []
  for (let i = 0; i < entries.length; i++) {
    const e = entries[i]
    if (hasSources && !selectedSources[e.source]) continue
    if (selectedStatus && e.status !== selectedStatus) continue
    if (timeRange && !timeRangeContains(timeRange, e)) continue
    if (needle && !entryMatchesQuery(e, needle)) continue
    out.push(e)
  }
  return out
}

export function countBySource(entries: TraceEntry[]): Record<string, number> {
  const counts: Record<string, number> = {}
  for (let i = 0; i < entries.length; i++) {
    const src = entries[i].source
    counts[src] = (counts[src] || 0) + 1
  }
  return counts
}

export function summarizeTotals(entries: TraceEntry[]): TraceTotals {
  let tools = 0
  let reqTokens = 0
  let reqCost = 0
  let hasRequestUsage = false
  let asstTokens = 0
  let asstCost = 0

  for (let i = 0; i < entries.length; i++) {
    const e = entries[i]
    if (e.source === "tool-call") tools++
    if (e.source === "request" && e.usage) {
      hasRequestUsage = true
      reqTokens += (e.usage.input || 0) + (e.usage.output || 0)
      reqCost += e.usage.costUsd || 0
    } else if (e.source === "assistant" && e.usage) {
      asstTokens += (e.usage.input || 0) + (e.usage.output || 0)
      asstCost += e.usage.costUsd || 0
    }
  }
  return {
    tools,
    tokens: hasRequestUsage ? reqTokens : asstTokens,
    cost: hasRequestUsage ? reqCost : asstCost,
  }
}

export function relatedEntries(all: TraceEntry[], target: TraceEntry): TraceEntry[] {
  if (!target.callId && !target.requestId) return []
  const out: TraceEntry[] = []
  for (let i = 0; i < all.length; i++) {
    const other = all[i]
    if (other.id === target.id) continue
    if (target.callId && other.callId === target.callId) {
      out.push(other)
      continue
    }
    if (target.requestId && other.requestId === target.requestId) {
      out.push(other)
    }
  }
  return out
}

export function formatExternalEngineTag(engineId?: string): string {
  const id = (engineId || "").trim()
  if (!id || id === "plume.default-harness" || id === "default") return ""
  const parts = id.split(".")
  return parts[parts.length - 1] || id
}
