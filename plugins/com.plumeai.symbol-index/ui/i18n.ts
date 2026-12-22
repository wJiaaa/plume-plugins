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
  sectionTitle: string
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
  truncatedTitle: string
  truncatedDetail: (cap: number) => string
  searchLabel: string
  searchPlaceholder: string
  searchTooShort: string
  searchNoResults: string
  searchSummary: (shown: number, total: number) => string
}

const zhCopy: SymbolIndexCopy = {
  sectionTitle: "工作区符号索引",
  workspaceLabel: "当前工作区",
  noWorkspaceHint: "请先选择或打开一个项目工作区以查看符号索引状态。",
  rebuild: "重建索引",
  rebuilding: "正在重建…",
  statFiles: "已索引文件",
  statSymbols: "符号定义",
  statCache: "缓存状态",
  cacheReady: "已就绪",
  cacheBuilt: "已构建",
  cacheCold: "尚未构建",
  truncatedTitle: "已达 40,000 符号索引上限（已截断）",
  truncatedDetail: (cap: number) =>
    `工作区定义数量超出单库上限 ${cap.toLocaleString()}，部分文件或符号未纳入索引；查找遗漏符号时请结合 grep 或缩小路径范围。`,
  searchLabel: "符号试搜",
  searchPlaceholder: "试搜符号名（至少 2 个字符，支持前缀、驼峰缩写与模糊匹配）",
  searchTooShort: "请输入至少 2 个字符",
  searchNoResults: "未找到匹配的符号定义。",
  searchSummary: (shown: number, total: number) =>
    shown < total
      ? `显示前 ${shown} 条，共匹配 ${total} 个符号`
      : `共匹配 ${total} 个符号`,
}

const enCopy: SymbolIndexCopy = {
  sectionTitle: "Workspace Symbol Index",
  workspaceLabel: "Workspace",
  noWorkspaceHint: "Select or open a project workspace to view symbol index status.",
  rebuild: "Rebuild Index",
  rebuilding: "Rebuilding…",
  statFiles: "Indexed Files",
  statSymbols: "Symbols",
  statCache: "Cache Status",
  cacheReady: "Ready",
  cacheBuilt: "Built",
  cacheCold: "Not built",
  truncatedTitle: "Reached 40,000 symbol cap (truncated)",
  truncatedDetail: (cap: number) =>
    `Workspace definitions exceeded the ${cap.toLocaleString()} limit; some files or symbols were omitted. Use grep or narrow paths to find missing symbols.`,
  searchLabel: "Try Symbol Search",
  searchPlaceholder: "Search symbols (at least 2 chars; prefix, camelCase & fuzzy)",
  searchTooShort: "Enter at least 2 characters",
  searchNoResults: "No matching symbol definitions found.",
  searchSummary: (shown: number, total: number) =>
    shown < total
      ? `Showing first ${shown} of ${total} symbols`
      : `${total} matching symbols`,
}

export function copyForLocale(locale?: string): SymbolIndexCopy {
  const s = (locale || "").trim().toLowerCase()
  if (s.startsWith("en")) return enCopy
  return zhCopy
}
