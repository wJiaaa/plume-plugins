# Plume 截屏插件 (`com.plumeai.screenshot`)

`com.plumeai.screenshot` 是 Plume 官方**纯 Go 原生二进制（`runtime: "native-bin"`）**与**零 WebView 原生 TSX 设置页（`settings` / `presentation: "tsx"` + 轻量 `composer_item` 入口）**全局截屏插件，零 Node.js、零 HTML/CSS、零第三方 Go 依赖、零 cgo。

基于 Plume v2.10 宿主通用桌面交互与原生 TSX 契约实现：

- **全局快捷键（`global.shortcut`）**：支持在原生 TSX 设置页内实时按键录制（含 `F1–F12` 功能键）、`Backspace`/`Delete` 清空与 `Esc` 取消，默认 `Alt+A`（macOS 展示 `⌥ A`），首次冲突自动提示去重；在欢迎引导页期间自动挂起并在停用或退出时由宿主全量注销。
- **原生 GPU 全屏定格与标注（`screen.capture`）**：调用宿主无状态原生覆盖层（底层单轨接入 MyGo `plugins/screencapture`）完成窗口识别选区、17×17 取色放大镜、`Cmd/Ctrl+C` 一键取色以及 8 工具原地标注。
- **桌面置顶贴图（`screen.pin`）**：一键将选区以无边框置顶窗固定在桌面原位，插件停用/退出时宿主自动回收。
- **剪贴板与授权目录导出（`clipboard.write` / `files.export`）**：支持自动复制剪贴板、通过 `PlumeHost.pickDirectory` 授权并留存到自定义保存目录、工具栏一键下载到桌面或自定义下载目录，以及自动插入当前对话输入框并唤醒主窗。
- **原生 TSX 设置页与输入框入口（`settings` + `composer_item`）**：安装并启用后自动注册到「设置 › 智能体与能力 › 截屏」和 Cmd+K 设置直达列表，并在输入框左下角提供 28×28 圆形相机按钮；停用或卸载后自动移除。

## 模块结构

```text
plugins/com.plumeai.screenshot/
├── go.mod                      # 独立 Go 模块（纯标准库 + github.com/wJiaaa/plume/pkg）
├── main.go                     # 薄入口（信号监听 + pluginsdk.Server 启动）
├── manifest.json               # v2.10 native-bin 清单（settings TSX + composer_item + uiAssets）
├── ui/
│   ├── ScreenshotSettings.tsx  # 原生 TSX 设置页（响应式开关、快捷键录制、目录选择与权限管理）
│   ├── i18n.ts                 # TSX 中英双语词表与快照 DTO
│   └── theme.ts                # Satin 主题 Token 辅助函数
└── internal/screenshot/
    ├── messages.go             # Go 侧中英双语运行时词表（Toast、钉图标题、输入框提示）
    ├── settings.go             # 截屏偏好模型、热键规范化、平台展示标签与文件名生成
    ├── ui.go                   # 纯图标 composer_item 轻槽位文档构建
    ├── plugin.go               # pluginsdk.Server 装配、热键管理、TSX ui.rpc 与实时事件推送
    ├── capture.go              # 交互式全屏采集触发与截后动作分发
    └── plugin_test.go          # plugintest 端到端闭环、TSX RPC 与清单校验测试
```

## 构建与测试

在 `plugins/com.plumeai.screenshot` 或市场仓库根目录执行，且显式设置 `GOWORK=off`：

```bash
# 运行全部单元测试与 plugintest 端到端闭环（开启竞态检测）
GOWORK=off go test -race ./...

# 在市场仓库根目录运行全量校验与竞态测试
make check

# 临时构建当前平台二进制并安装到本地 ~/.plume-mygo/local-plugins/com.plumeai.screenshot
(cd tools/market && GOWORK=off go run . install com.plumeai.screenshot)
```
