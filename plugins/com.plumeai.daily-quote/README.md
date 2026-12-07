# 每日一句 (`com.plumeai.daily-quote`)

纯 Go 原生二进制插件（`runtime: "native-bin"`），零第三方依赖、零网络权限、零 cgo，通过 Plume v2 `welcome_line` 与 `native_settings` 原生轻槽位在新对话欢迎页问候下方展示温和的每日灵感语录。

## 功能特性

- **开箱即用的双语精选语录库**：随 Plume 界面语言自动切换简体中文与英文精选语录，按本机日期确定性轮换，跨零点自动更新。
- **简洁原生设置页**：
  - 实时预览当前欢迎页展示的语录，支持「换一句」与「恢复今日」快捷操作；
  - 支持一键开关欢迎页显示（关闭时干净隐藏，不占用额外占位）；
  - 支持在「内置精选 / 自定义 / 混合轮换」三种来源间切换，并可维护多行自定义语录列表。
- **最小权限与按需激活**：采用 `activation: onDemand`，仅申请 `settings.read`、`settings.write`、`ui.publish` 与 `ui.host_action`，无网络与子进程权限。

## 模块结构

- `main.go`：极薄插件入口，处理退出信号与 `pluginsdk.Server` 生命周期。
- `internal/quotes/`：纯标准库语录领域层（双语精选库、按日期确定性挑选、自定义语录解析校验与跨零点计算）。
- `internal/plugin/`：Plume v2 服务端装配、`welcome_line` / `native_settings` 声明式文档构建、双语词表与跨零点刷新调度。

## 常用开发命令

```bash
# 运行本插件全部单元测试与 plugintest 端到端竞态测试（在 plugins/com.plumeai.daily-quote 目录执行）
GOWORK=off go test -race ./...

# 在市场仓库根目录运行全量校验与竞态测试
make check

# 临时构建当前平台二进制并原子安装到本地 ~/.plume-mygo/local-plugins/com.plumeai.daily-quote
(cd tools/market && GOWORK=off go run . install com.plumeai.daily-quote)
```
