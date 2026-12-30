# 拍档 / Partners（`com.plumeai.bots`）

Plume v2.15 官方市场个人 AI 拍档与多成员群聊协作插件，提供带小动物头像的独立拍档管理、按拍档隔离的私人记忆与技能、基于 `@` 提及或群主智能路由的多拍档群聊协作，以及工作项目与独立 git worktree 并行调度。

A personal AI partners and multi-partner group collaboration plugin for Plume v2.15. Create partners with animal avatars, per-partner instructions, models, permissions, isolated long-term memory, and reusable skills, then chat 1-on-1 or collaborate together in group chats with `@mention` routing, owner triage, work projects, and automatic git worktree isolation.

## 核心特性 / Features

- **个人拍档与专属工作区**：每位拍档拥有独立的隔离目录、模型配置、权限上限（跟随全局 / 帮我批准 / 请求批准）与可选跨会话联络开关；角色职责、长期记忆与技能均通过声明式 `roles` 与 `model.context` 注入，不污染项目 `PLUME.md`。
- **私人长期记忆与专属技能**：通过仅限拍档自有会话可见的 `remember` 与 `propose_skill` 工具沉淀长期偏好与可复用技能草稿，支持在配置页随时查看、编辑、启停或一键启用。
- **多拍档群聊与智能路由**：支持 `@成员`、`@所有人`、成员间接力与未提及时的群主路由判断；内置安排日志与启动自动恢复（`reconcile`）、末条消息原地编辑与失败重试。
- **工作项目与并发工作树隔离**：自动识别消息中的路径、拖入目录或项目名；多名拍档同时操作同一 git 仓库时自动分配独立 worktree 并在完成后由群主合回，同步联动宿主右侧工作区面板作用域。
