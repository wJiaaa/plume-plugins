export interface ProjectChoice {
  id: string
  name: string
  rootPath: string
}

export interface IndexStats {
  workspaceRoot: string
  fileCount: number
  skippedLarge: number
  skippedBinary: number
  symbolCount: number
  indexBytes: number
  truncated: boolean
  builtAt: string
  buildDuration: number
  byLanguage?: Record<string, number>
  cacheHit: boolean
}

export interface SymbolItem {
  name: string
  kind: string
  language: string
  file: string
  line: number
  container?: string
  signature?: string
}

export interface SearchHit {
  symbol: SymbolItem
  rank: number
}

export interface BootstrapResult {
  projects?: ProjectChoice[]
  workspaceRoot?: string
  workspaceName?: string
  stats?: IndexStats | null
  maxSymbols?: number
  supportedLanguages?: number
}

export interface SearchResponse {
  tooShort?: boolean
  message?: string
  query?: string
  hits?: SearchHit[]
  totalMatches?: number
  truncated?: boolean
  stats?: IndexStats
}

export interface SymbolIndexCopy {
  title: string
  subtitle: string
  workspaceLabel: string
  noWorkspaceHint: string
  rebuild: string
  rebuilding: string
  statFiles: string
  statSymbols: string
  statCache: string
  cacheReady: string
  cacheBuilt: string
  cacheCold: string
  cacheColdHint: string
  languagesTitle: string
  languagesSummary: (active: number, total: number) => string
  truncatedTitle: string
  truncatedDetail: (cap: number) => string
  searchLabel: string
  searchPlaceholder: string
  searchTooShort: string
  searching: string
  searchNoResults: (query: string) => string
  searchSummary: (shown: number, total: number) => string
  durationLabel: (ms: number) => string
  skippedSummary: (large: number, binary: number) => string
}

const zhCopy: SymbolIndexCopy = {
  title: "符号索引",
  subtitle: "纯正则 20 语言工作区符号索引，提供 Agent symbol 工具与设置页快速试搜跳转（与语言服务 LSP 互补）。",
  workspaceLabel: "当前工作区",
  noWorkspaceHint: "请先选择或打开一个项目工作区以构建和检索符号索引。",
  rebuild: "重建索引",
  rebuilding: "构建中…",
  statFiles: "已索引文件",
  statSymbols: "提取符号",
  statCache: "缓存状态",
  cacheReady: "缓存命中",
  cacheBuilt: "刚构建",
  cacheCold: "未构建",
  cacheColdHint: "首次检索或点击重建时构建（10 分钟有效）",
  languagesTitle: "语言覆盖",
  languagesSummary: (active: number, total: number) => `已命中 ${active} / ${total} 种语言`,
  truncatedTitle: "符号索引已达上限（已截断）",
  truncatedDetail: (cap: number) =>
    `当前工作区已达 ${cap.toLocaleString()} 条符号上限，部分文件未完整收录；检索漏项时可配合 grep 兜底。`,
  searchLabel: "试搜符号",
  searchPlaceholder: "试搜符号名（函数、类型或驼峰首字母，至少 2 个字符）…",
  searchTooShort: "请输入至少 2 个字符",
  searching: "检索中…",
  searchNoResults: (query: string) => `未找到匹配「${query}」的符号定义。`,
  searchSummary: (shown: number, total: number) =>
    shown < total
      ? `显示前 ${shown} / 共 ${total} 条命中 · 点击跳转到预览`
      : `共 ${total} 条命中 · 点击跳转到预览`,
  durationLabel: (ms: number) => (ms < 1 ? "耗时 <1 ms" : `耗时 ${ms} ms`),
  skippedSummary: (large: number, binary: number) => {
    const parts: string[] = []
    if (large > 0) parts.push(`跳过大文件 ${large}`)
    if (binary > 0) parts.push(`跳过二进制 ${binary}`)
    return parts.join(" · ")
  },
}

const enCopy: SymbolIndexCopy = {
  title: "Symbol Index",
  subtitle:
    "Pure-regex 20-language workspace symbol index powering the Agent symbol tool and quick jump-to-definition preview (complementary to LSP).",
  workspaceLabel: "Workspace",
  noWorkspaceHint: "Select or open a project workspace to build and search the symbol index.",
  rebuild: "Rebuild",
  rebuilding: "Building…",
  statFiles: "Indexed files",
  statSymbols: "Symbols",
  statCache: "Cache status",
  cacheReady: "Cached",
  cacheBuilt: "Built",
  cacheCold: "Not built",
  cacheColdHint: "Builds on first search or Rebuild (10-min TTL)",
  languagesTitle: "Language coverage",
  languagesSummary: (active: number, total: number) => `${active} of ${total} languages`,
  truncatedTitle: "Symbol index reached capacity",
  truncatedDetail: (cap: number) =>
    `Reached the ${cap.toLocaleString()}-symbol cap; some files were skipped. Fall back to grep if a target is missing.`,
  searchLabel: "Search symbols",
  searchPlaceholder: "Search symbol name, prefix, or initials (at least 2 chars)…",
  searchTooShort: "Enter at least 2 characters",
  searching: "Searching…",
  searchNoResults: (query: string) => `No symbol definitions matching "${query}".`,
  searchSummary: (shown: number, total: number) =>
    shown < total
      ? `Showing ${shown} of ${total} matches · Click to open preview`
      : `${total} matches · Click to open preview`,
  durationLabel: (ms: number) => (ms < 1 ? "<1 ms" : `${ms} ms`),
  skippedSummary: (large: number, binary: number) => {
    const parts: string[] = []
    if (large > 0) parts.push(`${large} large skipped`)
    if (binary > 0) parts.push(`${binary} binary skipped`)
    return parts.join(" · ")
  },
}

export function copyForLocale(locale?: string): SymbolIndexCopy {
  const s = (locale || "").trim().toLowerCase()
  if (s.startsWith("en")) return enCopy
  return zhCopy
}
