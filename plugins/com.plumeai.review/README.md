# 代码审阅（`com.plumeai.review`）

Plume v2 官方市场原生插件，通过 `/review` 斜杠命令编排多路只读审阅子智能体检查本地改动、PR、分支区间或指定文件，沉淀结构化审阅简报并以原生 TSX 工具卡片展示。

## 核心能力

- **三档审阅力度**：支持 `low`（单路快速扫描）、`medium`（3 路并行 + 合并校验驳斥，默认）与 `high`（4 路专项并行 + 逐条独立对抗驳斥），PR 审阅未显式指定力度时默认升级为 `high`。
- **动态派发工具发现**：运行时按 `kind == "delegate"` 自动发现当前会话可用的子智能体派发工具（不硬编码工具名）；未启用子智能体时阻断并引导开启，侧边聊天会话自动降级为单路只读报告模式。
- **审阅简报沉淀与原生 TSX 卡片**：提供 `review_brief` 工具（仅顶层会话可用），自动附加会话用户原话与最近已批准计划摘要并原子写入 `<scratchDir>/review/intent.md`；对话内以原生 `mygo-tsx` 卡片展示状态、背景、关注点与涉及文件，点击「预览 intent.md」或底部路径行即可在右侧预览面板打开简报，同时在右侧开始页同步发布快捷入口。
- **可配置默认档位**：在「设置 › 插件」内直接调整默认审阅力度并持久化至插件私有 KV 存储，中英文双语无缝切换。

## 用法

```text
/review [目标] [--effort low|medium|high] [--comment]
```

- `/review`：审阅当前工作区全部未提交改动
- `/review origin/main...HEAD --effort high`：深度审阅分支区间
- `/review 128 --comment`：审阅 PR #128 并输出可直接张贴的评审评论格式
- `/review internal/auth/a.go internal/auth/b.go --effort low`：快速审阅指定文件
