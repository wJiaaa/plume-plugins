# Plume 截屏插件 (`com.plumeai.screenshot`)

`com.plumeai.screenshot` 是 Plume 官方**纯 Go 原生二进制（`runtime: "native-bin"`）**与**零 WebView 原生声明式 UI（`native_settings` + `composer_item`）**全局截屏插件，零 Node.js、零 HTML/CSS/JS、零第三方 Go 依赖、零 cgo。

基于 Plume v2.2 宿主通用桌面交互原语实现：

- **全局快捷键（`global.shortcut`）**：支持实时按键录制与清空，默认 `Alt+A`（macOS 展示 `⌥ A`），首次冲突自动提示去重；在欢迎引导页期间自动挂起并在停用或退出时由宿主全量注销。
- **原生 GPU 全屏定格与标注（`screen.capture`）**：调用宿主无状态原生覆盖层完成窗口识别选区、17×17 取色放大镜、`Cmd/Ctrl+C` 一键取色以及 8 工具原地标注。
- **桌面置顶贴图（`screen.pin`）**：一键将选区以无边框置顶窗固定在桌面原位，插件停用/退出时宿主自动回收。
- **剪贴板与授权目录导出（`clipboard.write` / `files.export`）**：支持自动复制剪贴板、自动留存到用户通过系统目录选择器授权的保存目录、工具栏一键下载到桌面或自定义下载目录，以及自动插入当前对话输入框并唤醒主窗。
- **动态设置导航与输入框入口（`native_settings` + `composer_item`）**：安装并启用后自动注册到「设置 › 智能体与能力 › 截屏」和 Cmd+K 设置直达列表，并在输入框左下角提供 28×28 圆形相机按钮；停用或卸载后自动移除。

## 模块结构

```text
plugins/com.plumeai.screenshot/
├── go.mod                      # 独立 Go 模块（纯标准库 + github.com/wJiaaa/plume/pkg）
├── main.go                     # 薄入口（信号监听 + pluginsdk.Server 启动）
├── manifest.json               # v2.2 native-bin 清单（onStartup + settingsNavGroup）
└── internal/screenshot/
    ├── messages.go             # 中英双语词表（zh-Hans / en）
    ├── settings.go             # 截屏偏好模型、热键规范化、平台展示标签与文件名生成
    ├── ui.go                   # native_settings 与纯图标 composer_item 文档构建
    ├── plugin.go               # pluginsdk.Server 装配、热键管理与设置动作处理
    ├── capture.go              # 交互式全屏采集触发、目录选择与截后动作分发
    └── plugin_test.go          # plugintest 端到端闭环与双语回归测试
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
