# 换肤工坊 (`com.plumeai.skin-studio`)

给 Plume 换装：配色、背景图和首页布景，装好就能用，也能自己做、让 AI 做。

## 能做什么

- **首页布景**：像素画的小场景，雪花、枫叶、气泡会动，小狐狸也会戴上配套的帽子。自带冬日、新年、春节、秋日、海底、露营、太空 7 套，默认跟着节日自动换。
- **配色皮肤**：自带 12 套，点一下整个应用一起变。可以保存当前外观、复制和导入 JSON，导入时会检查文字看不看得清。
- **背景图**：换成自己的图片，可调浓度、铺法、滤镜和显示位置。
- **让 AI 做主题**：说一句「做一套星空主题」，AI 会按插件自带的 `plume-theme` 技能画图、预览、保存。
- **快捷入口**：侧栏底部的调色板图标，或者输入 `/skin`。

## 自己做一套布景

画法和文件格式写在 [`skills/plume-theme`](skills/plume-theme)：`scripts/art.py` 是画像素图的小工具，只要有 Python 3；`examples/` 里的秋日和太空是两份完整的例子。做好的 JSON 可以在工坊里导入，也可以发给别人。

## 模块结构

- `main.go`：极薄插件入口，处理退出信号与 `pluginsdk.Server` 生命周期。
- `internal/skin/`：纯标准库领域层（12 套预设、CSS/OKLCH 颜色求值器、WCAG 对比度与白名单校验、`AppearanceResolvedSkin` 与 `SwatchPreview` 映射）。
- `internal/scene/`：布景的读取校验、节日日历、自带布景、卡片缩略图和首页预览图。
- `skills/plume-theme/`：教 AI 和人做主题的技能，随插件一起安装。
- `internal/plugin/`：Plume v2.5 服务端装配、KV 自定义库管理、双语词表、`sidebar_footer_item` 与 `modal` 声明式文档构建、工具与 `/skin` 命令处理。
