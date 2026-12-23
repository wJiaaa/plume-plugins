# Plume 钩子（`com.plumeai.hooks`）

`com.plumeai.hooks` 是 Plume 官方**纯 Go 标准库原生二进制（`runtime: "native-bin"`）**与**原生 `mygo-tsx` 界面（`presentation: "tsx"`）**市场插件，用于在会话与工具调用的 9 个生命周期节点自动执行自定义命令。

## 核心能力

- **9 大 Claude Code 兼容生命周期事件**：完整支持 `SessionStart`、`UserPromptSubmit`、`PreToolUse`、`PermissionRequest`、`PostToolUse`、`PostToolUseFailure`、`Stop`、`StopFailure` 与 `SessionEnd`，stdin/stdout 协议同时兼容 `camelCase` 与 `snake_case`。
- **双作用域与工作树独立授信**：
  - 用户级全局钩子存于插件私有数据目录 `hooks.json`（`0600` 原子写盘），跨工作区生效；
  - 项目级钩子直接识别 `<workspace>/.plume/config.json` 中的 `hooks` 字段，防软链逃逸，按单次快照计算 SHA-256 指纹并在当前工作树独立授信（不跨 git worktree 自动共享）；编辑保存项目钩子时仅自动授信本次新建/编辑的那一条指纹。
- **双执行模式与可靠进程树回收**：支持 `process`（独立 argv，杜绝命令注入）与 `shell`（通过受控环境变量传参）两种模式；单条脚本超时上限 60 秒并预留协议余量，超时、取消与退出时完整清理子孙进程树。
- **原生界面与内存运行记录**：
  - 挂载于「设置 › 智能体与工具 › 钩子」，支持全局/项目切换、按 9 大事件分组展示、单条启停、信任/拒绝/撤回及可视化编辑弹窗；
  - 工作区存在待审项目钩子时，在输入框上方展示单行待审横幅，点击可原地弹出批量审查弹窗（逐条展示完整 SHA-256 指纹与批量批准/拒绝，亦支持直达「设置 › 钩子」管理全部规则）；
  - 当前会话有运行记录时，在回复底栏展示「钩子」入口，点击弹出脱敏内存运行历史（单会话最近 500 条，不写磁盘）。

## 权限最小化

本插件仅申请四项受控能力：
- `sessions.read`：读取已登记项目工作区列表、活跃会话与会话工作目录，供项目级钩子定位与审核。
- `ui.publish`：发布会话级输入框待审横幅、回复底栏入口，并向原生 TSX 视图实时推送增量更新。
- `ui.host_action`：响应横幅点击直达「设置 › 钩子」，响应底栏按钮打开当前会话的运行记录弹窗。
- `clipboard.write`：在运行记录详情中一键复制脱敏后的命令文本。

## 本地验证

```bash
cd plugins/com.plumeai.hooks
GOWORK=off go vet ./...
GOWORK=off go test -race ./...
```
