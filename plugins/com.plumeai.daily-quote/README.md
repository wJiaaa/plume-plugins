# 每日一句 (`com.plumeai.daily-quote`)

纯 Go 原生二进制插件（`runtime: "native-bin"`）+ 原生 TSX 界面（`presentation: "tsx"`），零第三方依赖、零网络权限、零 cgo、零 WebView。保留新对话欢迎页 `welcome_line` 轻槽位，并通过 Plume 原生 `mygo-tsx` 宿主提供右侧灵感面板与原生设置工作台。

## 功能特性

- **新对话欢迎页实时联动（`welcome_line`）**：随 Plume 界面语言自动切换简体中文与英文精选语录，按本机日期确定性轮换，跨零点自动更新；面板切句与设置变更即时同步至欢迎页。
- **右侧原生灵感面板（`panel` · `presentation: "tsx"`）**：
  - 复用 Plume 原生 Satin 卡片、徽章、胶囊按钮与 GPU Painter 柔和装饰画布；
  - 支持 `← / →` 键盘快捷切句、恢复今日、一键复制与持久收藏夹；
  - 支持在「快速记一句」标签页中即写即收，自动并入自定义语录库。
- **原生设置工作台（`settings` · `presentation: "tsx"`）**：
  - 顶部实时预览今日语录卡，随时切换与收藏；
  - 一键开关欢迎页显示、Plume 原生液态滑块分段选择器切换「内置精选 / 仅自定义 / 混合轮换」；
  - 多行自定义语录编辑器附实时条数/字数统计与进度条。
- **最小权限与按需激活**：采用 `activation: onDemand`，仅申请 `settings.read`、`settings.write`、`ui.publish` 与 `ui.host_action`，无网络与子进程权限。

## 模块结构

- `main.go`：极薄插件入口，处理退出信号与 `pluginsdk.Server` 生命周期。
- `internal/quotes/`：纯标准库语录领域层（双语精选库、按日期确定性挑选、自定义语录解析校验与跨零点计算）。
- `internal/plugin/`：Plume v2 服务端装配、`welcome_line` 发布、`ui.rpc` 业务处理器、双语校验词表与跨零点刷新调度。
- `ui/`：声明在 `manifest.json` `uiAssets` 中的不可变原生 TSX 视图（`QuoteCard.tsx`、`QuotePanel.tsx`、`Settings.tsx`）。

## 常用开发命令

```bash
# 运行本插件全部单元测试与 plugintest 端到端竞态测试（在 plugins/com.plumeai.daily-quote 目录执行）
GOWORK=off go test -trimpath=false -race ./...

# 在市场仓库根目录运行全量校验与竞态测试（需 tools/market 升级至含 PresentationTSX 的远端 plume/pkg）
make check

# 临时构建当前平台二进制并原子安装到本地 ~/.plume-mygo/local-plugins/com.plumeai.daily-quote
(cd tools/market && GOWORK=off go run . install com.plumeai.daily-quote)
```
