# ACP 确定性 JSONL 回放样本（`testdata/replay`）

本目录存放人工审阅的静态确定性 ACP v1/v2 协议回放夹具，严格对齐 `@agentclientprotocol/sdk@1.4.0`（v1 `schema.json` 与 v2 `schema/v2/schema.unstable.json`）及 `agy 1.5.31` 实测握手，与运行期脱敏诊断环 `WireLog` 完全解耦，不含任何真实密钥、个人路径或私有会话数据。

## 行格式

每行一条独立 UTF-8 JSON 对象：

```json
{"dir":"c2a","msg":{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}}
```

- `dir`：`c2a` 表示客户端发往 Agent（Client → Agent），`a2c` 表示 Agent 发往客户端（Agent → Client）。
- `msg`：完整的线层 JSON-RPC 2.0 请求、响应、错误或通知。

## 样本清单

| 文件 | 覆盖协议与核心场景 |
| :--- | :--- |
| `v1_agy_resume_and_turn.jsonl` | `agy 1.5.31` v1 握手（`resume`/`list`/`close`/`fork`/`additionalDirectories` + `mcpCapabilities.http`）、能力驱动 `session/resume`、流式回合与 `agy.security.warning` 权限请求（单次 `allow_once` 回传） |
| `v2_state_machine_turn.jsonl` | 标准 v2 draft（`protocolVersion: 2`、`info`、`capabilities.session` 对象型 MCP、`boolean` 配置项、`resource_link`）→ `session/prompt` 仅返回 ACK → `state_update`（`running` → `requires_action` + v2 `command` 权限请求 → `running` → `idle` 携带 `stopReason` / `usage` 与 `usage_update.cost`） |
| `v2_auth_and_pre_session_elicitation.jsonl` | `-32000` 认证要求、`authMethods`（含 `terminal` 排斥校验与 `agent` 选中）、认证期无 `sessionId` 的请求作用域 `elicitation/create`（`url` 模式 + `elicitation/complete`）与 `auth/login` |
| `v1_load_replay_guard.jsonl` | `session/load` 恢复期涌入的历史文本与工具 Diff（`replaying` 阶段过滤不污染当轮状态）+ 有效 `config_option_update` 保留 + `load` 返回后进入 `live` 回合 |
| `v2_mcp_over_acp.jsonl` | `session.mcp.acp` 能力协商与 `mcp/connect` → `mcp/message`（请求与单向通知）→ `mcp/disconnect` 完整生命周期 |
| `v2_elicitation_form_and_url.jsonl` | 会话内 `elicitation/create` 表单模式（string/integer/boolean/enum）与 URL 模式 + `elicitation/complete` 通知协作 |
| `v2_child_session_routing_and_cascade.jsonl` | 子会话 `childSessionId` 的 `session/update` 与 `session/request_permission` 归属父会话路由，以及父回合 `session/cancel` 级联 `session/close` 子会话清理 |
