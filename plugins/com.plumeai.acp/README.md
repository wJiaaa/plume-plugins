# com.plumeai.acp — Antigravity (ACP) 原生 Go 插件

独立外部 ACP（Agent Client Protocol）v1/v2 执行引擎原生二进制插件（`runtime: "native-bin"`，Plume API v2.2，版本 `0.2.0`），基于共享底座 `github.com/wJiaaa/plume-plugins/pkg/{acpkit,enginekit}` 安全接入本机 Google Antigravity (`agy`) CLI。

## 目录结构

- `main.go`：极薄入口，装配 `pluginsdk.Server`、监听退出信号并回收子进程池。
- `manifest.json`：Plume v2.2 插件清单（`version: "0.2.0"`、跨平台 `process.stdio` `searchHints`、全显式 `engines[0]` 13 项能力与 8 组 `nativeTools`）。
- `internal/antigravity/`：Antigravity (`agy`) 薄方言扩展（嵌入 `acpkit.BaseDialect`、版本门禁 `>= 1.5.22`、隔离模型探测与 `oneshot`/自动标题、工具入参与 5 态 Diff 归一化、#3501 验证链接白名单，零第三方 CLI 磁盘爬取）。
- `internal/quota/`：纯手动按需触发的 `agy usage --json` 配额查询、结构化解析与熔断保护（零后台自动轮询、零回合末自动刷配额）。
- `internal/ui/`：委托 `enginekit.BuildNativeSettingsDocument` / `enginekit.BuildRailMeterDocument` 的双语原生设置页与手动刷新侧栏配额环。
- `internal/app/`：基于 `enginekit.ActionRouter`、`enginekit.ModelCatalogCache`、`enginekit.SessionBindingStore` 与 `acpkit.SharedServerPool` 的回合编排（`default`/`oneshot`/`title`/`compact`/`fork`）、`Force` 模型强刷与错误冒泡、标准 5 态 `file_will_write`/`file_changed` 事件与流式审批/征询桥接。

## 关键行为约束

- **零本地磁盘爬取**：所有隔离探针、标题与 `oneshot` 临时目录均声明为宿主 `process.stdio/spawn` 的 `TempDirSeedFiles`，子代理进度完全由协议通知与中继事件驱动。
- **纯手动配额刷新**：侧栏 `rail_meter` 与设置页配额仅在用户主动点击刷新按钮或调用 `ui.rpc queryUsage` 时执行探测，回合结束与界面挂载绝不触发后台自动轮询。
- **真实用量不伪造**：`EngineTurnResult.InputTokens` 仅取 `session/prompt` 回传的真实 `Usage`，绝不拿 `context_estimate` 估算值冒充计费用量。
- **模型强刷透传与错误冒泡**：`EngineModelsRequest{Force: true}` 穿透版本与模型缓存重新探测，失败时原样向上返回错误且绝不向正缓存写入错误或空列表。
