# 换肤工坊 (`com.plumeai.skin-studio`)

纯 Go 原生二进制插件（`runtime: "native-bin"`），零 WebView、零网络权限、零第三方依赖、零 cgo，基于 Plume v2.5 运行期外观协议（`appearance.read` / `appearance.write`）与原生原子声明式 UI（`sidebar_footer_item` + `modal`）提供完整的配色与壁纸工坊体验。

## 功能特性

- **120ms 悬停双色快捷浮层**：停靠于侧栏底栏右侧，启动零进程唤醒，悬停 120ms 即弹出三态明暗切换器与 18×18 双色预览网格，一键直达完整工坊弹窗。
- **12 套精选预设 + 自定义皮肤库**：内置 T3 Code、Clawd 深浅、薄荷清晨、蜜桃奶油、石墨、午夜莓果、深海青及 3 套 OKLCH 色调皮肤，支持保存当前外观、JSON 配色导入导出（内置严格 WCAG 2.1 文字对比度校验与 CSS Token 安全过滤）及自由管理自定义作品。
- **首页壁纸与无偏色磨砂**：通过宿主受控选图/拖放流导入背景图（仅回传不透明 `ImageRef`，零本机路径泄露），支持铺满/平铺、5 档浓度、7 种滤镜、新对话/对话中位置与磨砂质感切换。
- **第三方静态皮肤兼容**：自动聚合宿主注册表中的第三方只读静态皮肤（`uiSlots[kind="skin"]`），与工坊自定义皮肤无缝同台切换。
- **AI 协同与斜杠命令**：暴露 `skin_studio_theme` 工具供 AI 浏览/设计/切换皮肤，并提供 `/skin` 命令一键拉起工坊弹窗或按 ID 快速切肤。

## 模块结构

- `main.go`：极薄插件入口，处理退出信号与 `pluginsdk.Server` 生命周期。
- `internal/skin/`：纯标准库领域层（12 套预设、CSS/OKLCH 颜色求值器、WCAG 对比度与白名单校验、`AppearanceResolvedSkin` 与 `SwatchPreview` 映射）。
- `internal/plugin/`：Plume v2.5 服务端装配、KV 自定义库管理、双语词表、`sidebar_footer_item` 与 `modal` 声明式文档构建、工具与 `/skin` 命令处理。
