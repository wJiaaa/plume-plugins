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

export interface LSPProbeStatus {
  language: string
  displayName: string
  found: boolean
  serverName?: string
  binaryPath?: string
  runningPid?: number
  installHint?: string
}

export interface LSPProbeResponse {
  workspaceRoot?: string
  platform?: string
  servers?: LSPProbeStatus[]
}

export interface LSPInstallCmd {
  tag: string
  command: string
}

export interface LSPDisplayMeta {
  abbr: string
  expected: string
  commands: LSPInstallCmd[]
}

export function lspMetaFor(lang: string, platform: string, isEn: boolean): LSPDisplayMeta {
  const recTag = isEn ? "Recommended" : "推荐"
  const altTag = isEn ? "Alternative" : "备选"
  const offTag = isEn ? "Official" : "官方"

  switch (lang) {
    case "typescript":
      return {
        abbr: "TS",
        expected: "typescript-language-server / vtsls",
        commands: [
          { tag: recTag, command: "npm install -g typescript-language-server typescript" },
          { tag: altTag, command: "npm install -g @vtsls/language-server typescript" },
        ],
      }
    case "python":
      return {
        abbr: "Py",
        expected: "basedpyright / pyright / pylsp",
        commands: [
          { tag: recTag, command: "pip install basedpyright" },
          { tag: "npm", command: "npm install -g pyright" },
          { tag: altTag, command: "pip install python-lsp-server" },
        ],
      }
    case "go":
      return {
        abbr: "Go",
        expected: "gopls",
        commands: [{ tag: offTag, command: "go install golang.org/x/tools/gopls@latest" }],
      }
    case "rust":
      return {
        abbr: "Rs",
        expected: "rust-analyzer",
        commands: [{ tag: offTag, command: "rustup component add rust-analyzer" }],
      }
    case "cpp": {
      const cmds: LSPInstallCmd[] = [
        { tag: "macOS", command: "brew install llvm" },
        { tag: "Linux", command: "sudo apt install clangd" },
        { tag: "Windows", command: "winget install LLVM.LLVM" },
      ]
      if (platform === "linux") {
        const tmp = cmds[0]
        cmds[0] = cmds[1]
        cmds[1] = tmp
      } else if (platform === "windows") {
        const tmp = cmds[0]
        cmds[0] = cmds[2]
        cmds[2] = tmp
      }
      return {
        abbr: "C++",
        expected: "clangd",
        commands: cmds,
      }
    }
    default:
      return { abbr: "LSP", expected: "", commands: [] }
  }
}

export interface SymbolIndexCopy {
  isEn: boolean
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
  lspSectionTitle: string
  lspRefresh: string
  lspProbing: string
  lspReadySummary: (ready: number, total: number) => string
  lspFoundBadge: string
  lspMissingBadge: string
  lspRunningBadge: (pid: number) => string
  lspNeedsPrefix: string
  lspInstallGuide: string
  lspCollapseGuide: string
  lspInstallGuideHint: string
  copyPath: string
  copyAction: string
  copiedStatus: string
  copyPathToast: string
  copyCmdToast: string
}

const zhCopy: SymbolIndexCopy = {
  isEn: false,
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
  lspSectionTitle: "语言服务（LSP）",
  lspRefresh: "重新探测",
  lspProbing: "探测中…",
  lspReadySummary: (ready: number, total: number) => `${ready} / ${total} 已就绪`,
  lspFoundBadge: "已就绪",
  lspMissingBadge: "未安装",
  lspRunningBadge: (pid: number) => `PID ${pid}`,
  lspNeedsPrefix: "需要 ",
  lspInstallGuide: "安装指引",
  lspCollapseGuide: "收起",
  lspInstallGuideHint: "在终端安装以下任一服务器后，点击「重新探测」即可生效：",
  copyPath: "复制路径",
  copyAction: "复制",
  copiedStatus: "已复制",
  copyPathToast: "已复制语言服务器路径",
  copyCmdToast: "已复制安装命令",
}

const enCopy: SymbolIndexCopy = {
  isEn: true,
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
  lspSectionTitle: "Language Servers (LSP)",
  lspRefresh: "Re-probe",
  lspProbing: "Probing…",
  lspReadySummary: (ready: number, total: number) => `${ready} / ${total} ready`,
  lspFoundBadge: "Ready",
  lspMissingBadge: "Not installed",
  lspRunningBadge: (pid: number) => `PID ${pid}`,
  lspNeedsPrefix: "Requires ",
  lspInstallGuide: "Install guide",
  lspCollapseGuide: "Hide",
  lspInstallGuideHint: "Install any of the servers below in a terminal, then click Re-probe:",
  copyPath: "Copy path",
  copyAction: "Copy",
  copiedStatus: "Copied",
  copyPathToast: "Language server path copied",
  copyCmdToast: "Install command copied",
}

export function copyForLocale(locale?: string): SymbolIndexCopy {
  const s = (locale || "").trim().toLowerCase()
  if (s.startsWith("en")) return enCopy
  return zhCopy
}
