# Pi Coding Agent（`com.plumeai.pi`）

Plume v2.2 原生外部引擎插件，直接通过本机 **Pi Coding Agent**（`@earendil-works/pi-coding-agent`）的 `--mode rpc` 协议和内嵌桥接扩展接入 Plume 对话主流程。

## 核心能力

- **多供应商模型与自由切换**：直接读取本机 Pi 配置的全部可用模型（Anthropic / OpenAI / Google / OpenRouter / 本地兼容端点等），支持会话内无缝切换模型与思考强度（`off`–`max`），不锁会话。
- **全功能原生对话主流程**：流式思考与正文输出、图片附件多模态输入、实时插话（`steer`）、主动中止（`abort`）、手动上下文压缩（`compact`）、按工作目录发现斜杠命令（`get_commands`）、会话分叉（`fork`/`clone`）、原地树回退（`revert`）与自动标题生成。
- **第三方 Pi 扩展一等兼容**：
  - 默认保留 `~/.pi/agent` 下的用户全局扩展、自定义模型 Provider（含 `registerProvider` / `registerVirtualModel` 与带斜杠的模型 ID）、扩展命令/技能及自定义工具流式事件透传，仅在设置页关闭「加载用户 Pi 扩展」时传 `-ne -e builtin:mcp` 做冲突排查；
  - 支持三态「项目本地资源策略」：`--no-approve`（默认跳过未授权项目脚本）、沿用 Pi 已保存的信任记录（`~/.pi/agent/trust.json`）与 `--approve`；
  - 完整路由第三方扩展的 `extension_ui_request`（`confirm` → 审批卡、`select`/`input`/`editor` → 提问卡、`setTitle` → `session_title`、`notify` → 警告/信息通知、`setStatus` → 按会话隔离的输入框状态芯片 `composer_chip`、`setWidget` → 输入框上方轻槽位 `composer_above`），且任何取消/超时/异常均回传 `cancelled: true` 避免阻塞；
  - 设置页内置「Pi 第三方包管理」面板，可直接通过 `pi list` / `pi install` / `pi remove` / `pi update --extensions` 查看、安装、卸载与批量更新第三方 Pi 扩展包（含二次确认、单飞互斥与变更后自动回收会话进程与模型缓存）。
- **内置 Plume 桥接扩展**：启动 `pi --mode rpc` 时自动加载轻量内嵌扩展，零磁盘令牌落盘地补齐四项深度整合：
  1. 逐工具调用审批拦截与只读模式强守卫（经 Plume 原生审批卡确认）；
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
