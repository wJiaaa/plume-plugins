# Pi Coding Agent（`com.plumeai.pi`）

Plume v2.3 原生可信直跑外部引擎插件（`execution: "direct"`），直接通过本机 **Pi Coding Agent**（`@earendil-works/pi-coding-agent`）的 `--mode rpc` 协议和强制加载的内嵌桥接扩展接入 Plume 对话主流程与宿主统一权限裁决。

## 核心能力

- **多供应商模型与自由切换**：直接读取本机 Pi 配置的全部可用模型（Anthropic / OpenAI / Google / OpenRouter / 本地兼容端点等），支持会话内无缝切换模型与思考强度（`off`–`max`），不锁会话。
- **全功能原生对话主流程**：流式思考与正文输出、图片附件多模态输入、实时插话（`steer`）、主动中止（`abort`）、手动上下文压缩（`compact`）、按工作目录发现斜杠命令（`get_commands`）、会话分叉（`fork`/`clone`）、原地树回退（`revert`）与自动标题生成。
- **第三方 Pi 扩展一等兼容**：
  - 默认保留 `~/.pi/agent` 下的用户全局扩展、自定义模型 Provider（含 `registerProvider` / `registerVirtualModel` 与带斜杠的模型 ID）、扩展命令/技能及自定义工具流式事件透传（开启「加载用户 Pi 扩展」即允许任意本机用户扩展脚本在 Pi 进程内执行）；关闭该选项时仅加载强制桥接与内置 MCP 以收窄权限并排查冲突；
  - 支持三态「项目本地资源策略」：`--no-approve`（默认跳过未授权项目脚本）、沿用 Pi 已保存的信任记录（`~/.pi/agent/trust.json`）与 `--approve`；
  - 完整路由第三方扩展的 `extension_ui_request`（`confirm` → 审批卡、`select`/`input`/`editor` → 提问卡、`setTitle` → `session_title`、`notify` → 警告/信息通知、`setStatus` → 按会话隔离的输入框状态芯片 `composer_chip`、`setWidget` → 输入框上方轻槽位 `composer_above`），且任何取消/超时/异常均回传 `cancelled: true` 避免阻塞；
  - 设置页内置「Pi 第三方包管理」面板，可直接通过 `pi list` / `pi install` / `pi remove` / `pi update --extensions` 查看、安装、卸载与批量更新第三方 Pi 扩展包（含二次确认、单飞互斥与变更后自动回收会话进程与模型缓存）。
- **强制内置 Plume 桥接扩展**：启动常规会话 `pi --mode rpc` 时强制加载内嵌桥接扩展并在每回合执行前校验桥接同步回执（落盘失败或 ACK 失败/超时即阻断本轮回合，不静默降级），零磁盘令牌落盘地补齐四项深度整合：
  1. 全量工具调用经 `ctx.ui.confirm` 上报插件并统一交由 Plume 宿主权限裁决引擎裁决与展示原生审批卡；
  2. 动态挂载 Plume 回环 HTTP MCP 工具桥（无需修改 `~/.pi/agent/mcp.json`）；
  3. 捕获 `edit` / `write` 写入前后文件快照并推送 `file_will_write` / `file_changed` Diff；
  4. 通过 `ctx.navigateTree` 实现零拷贝原地回退。

## 前置要求

1. 安装本机 Pi CLI（要求 Node.js >= 22.19）：
   ```bash
   npm install -g @earendil-works/pi-coding-agent
   ```
2. 登录或配置至少一个模型供应商凭据：
   ```bash
   pi auth login anthropic
   # 或使用环境变量（如 ANTHROPIC_API_KEY / OPENAI_API_KEY / GEMINI_API_KEY）
   ```
3. 在 Plume 设置页确认 `pi` 状态就绪即可直接在模型选择器中选用 Pi 引擎模型。
