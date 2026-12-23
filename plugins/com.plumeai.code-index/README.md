# 索引库（`com.plumeai.code-index`）

Plume v2 官方原生 Go + MyGo TSX 插件，统一提供**工作区 20 语言纯磁盘符号索引**与 **5 大语言本地 LSP 语义服务**。

## 核心能力

- **工作区符号索引（`symbol`）**：支持 20 种编程语言正则符号抽取，单遍流式写入紧凑磁盘索引（零常驻符号堆），支持 6 档相关性排序与 Agent 命中行按需签名回读。
- **LSP 只读语义查询（`lsp`）**：按需懒启动本机 `typescript-language-server`/`vtsls`、`basedpyright`/`pyright`/`pylsp`、`gopls`、`rust-analyzer`、`clangd`，支持 `definition`、`references`、`hover`、`documentSymbol`、`workspaceSymbol`、`implementation`、`callHierarchy`、`diagnostics`（无服务器或冷启动期自动文本降级）。
- **LSP 跨文件语义重命名（`lsp_rename`）**：缺服或冷启动坚决拒绝文本降级；默认输出脱敏预览，`apply=true` 时经宿主 `workspace.file_read_lock` + `workspace.file_commit` 走乐观 CAS 写边界、审批与变更追踪。
- **写后实时错误诊断（`tool.execute/after`）**：在 `write` / `edit` 成功后向已就绪语言服务器推送变更，2 秒内自动附加最多 10 条 Error 级诊断。
- **统一设置页（`索引库` / `Code index`）**：单页共享工作区切换，上部展示符号索引指标、多语言占比与实时试搜点击预览跳转，下部展示 5 大语言 LSP 探测状态、运行 PID、路径复制与终端安装指引。
