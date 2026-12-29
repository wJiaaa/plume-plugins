# AI 生图 / Image Generation（`com.plumeai.image`）

Plume v2.15 官方市场外置 AI 生图插件，基于宿主中立图像生成与媒体底座（`model.image`、`media.rw`、`workspace.read`、`approval.request`、`sessions.read`），在对话中提供 `image_generate` 生图/改图工具，以及原生 GPU 渲染的 9×9 双层流动点阵工具卡片、悬停毛玻璃操作条、右键菜单、原地批注回填与多图全屏灯箱。

An external AI image generation plugin for Plume v2.15 built on the host's neutral image and media capabilities (`model.image`, `media.rw`, `workspace.read`, `approval.request`, `sessions.read`). It provides the `image_generate` tool for in-chat generation and iterative editing, paired with a native GPU-rendered TSX tool card featuring a batched 9×9 flowing dot-matrix canvas, hover glass toolbar, context menu, in-place annotation feedback, and a multi-image lightbox.

## 核心特性 / Features

- **对话内生图与多源参考改图**：注册 `image_generate` 工具，支持通过 `#1/#2`（当前会话按更新时间由新到旧确定性排序）、`media://` 受控句柄与工作区图片路径发起改图，并自动写入通用 `media.rw` 资产元数据与 `edit` 衍生血缘。
- **零泄密与越界审批护栏**：纯 Go 标准库魔数与尺寸头校验（PNG/JPEG/GIF/WebP VP8/VP8L/VP8X），拦截非图片与伪造魔数；访问工作区外或敏感凭据路径前强制经 `approval.request` 弹出显式用户审批（敏感路径禁用「总是允许」）。
- **原生 GPU 9×9 流动点阵工具卡**：240px 定高多画布生成态，采用透明度分档合批 `createPath()` + `fillPath()` 保持 120fps 帧预算，并完整支持 `reducedMotion` 静态首帧、指数进度估算与网络重试提示。
- **成图完整交互闭环**：集成 `<PlumeImageRef>` 渐进缩略图、悬停 2 钮毛玻璃条（编辑/下载）、6 项右键菜单（标签页打开 / 添加到聊天 / 复制图片 / 批注 / 文件管理器显示 / 下载副本）、`<PlumeLightbox>` 多图全屏灯箱、批注派生图自动回填草稿，以及 `check-billing` / `check-key` / `blocked` 中性分类错误卡。
- **按需激活与零常驻开销**：采用 `onDemand` 懒启动，未调用生图时零常驻进程。
