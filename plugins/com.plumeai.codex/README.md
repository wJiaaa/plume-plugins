# Plume Codex CLI 插件 (`com.plumeai.codex`)

`com.plumeai.codex` 是 Plume 官方**纯 Go 原生二进制（`runtime: "native-bin"`）**与**纯 Go 原生声明式 UI（`native_settings` + `rail_meter` + `tool_line`）**外部智能体引擎插件，零 Node.js、零 TypeScript、零 WebView/HTML/CSS/JS，零第三方 Go 依赖与零 cgo。

通过本机已安装的 `codex app-server` 共享子进程（单进程多会话池）将 OpenAI Codex CLI 接入 Plume，提供：

- **容错 JSON-RPC 2.0 传输层（`internal/protocol`）**：字节级 `0x0A` 切帧、超长行流式 O(1) 首尾 4 KiB 窥探防 OOM、双向服务端请求与取消。
- **单进程共享宿主池（`internal/host`）**：基于 `enginekit.DirectProcess` 原生管道与 `enginekit.ProcessPool`（空隔离临时工作目录、单飞启动、sqlite 状态初始化异常最多 3 次退避重试、空闲超时优雅回收、子线程血缘隔离与 ServerRequest 回流主线程）。
- **权限与统一审批路由（`internal/policy`）**：Plume 四档权限逐回合精确映射 Codex 原生沙箱策略（`readOnly` / `workspaceWrite` / `dangerFullAccess`），统一保持 `on-request` 审批回调；命令执行、文件修改、扩展权限、多题问答与 MCP 外链/表单/工具调用审批全部按 v2.3 结构化契约转发至 Plume `approval.request` / `human.request`，Plume 独占永久授权（`AlwaysAllow`）。
- **流式翻译器与会话编排（`internal/translator`、`internal/engine`）**：会话级线程持久绑定与自动恢复（热复用/解档/关闭等待/多写入者保护/`ResetSession` 强制重建）、`SystemPromptAppend`（`developerInstructions`）/ 首轮 `Briefing` / HTTP `MCPServers`（`config.mcp_servers` + 旧版降级）与 `media.rw` 沙箱读图透传、原生 `thread/compact/start` 压缩、`ephemeral` 隔离标题生成、`skills/list` 斜杠命令发现、401 `token_expired` 单次刷新令牌重试、思考/正文/工具卡/计划/压缩/协作代理/图片工具流式翻译、`defaultEffort` 与 `fastMode` 切换。
- **纯 Go 原生 UI（`internal/plugin`）**：
  - `native_settings`（`codex-settings`）：运行环境与 CLI/`app-server` 状态、按需手动配额查询（零后台轮询）、可用模型目录摘要、偏好配置表单与内联校验反馈。
  - `rail_meter`（`codex-quota`）：侧栏双环剩余配额指示器与刷新按钮。
  - `tool_line`：命令行、文件编辑/新建、计划更新与上下文压缩的原生紧凑工具行模板。

## 模块结构

```text
plugins/com.plumeai.codex/
├── go.mod                      # 独立 Go 模块（纯标准库 + github.com/wJiaaa/plume/pkg）
├── main.go                     # 薄入口（信号监听 + pluginsdk.Server 启动）
├── manifest.json               # v2.3 direct native-bin 清单（native_settings / rail_meter / tool_line）
└── internal/
    ├── protocol/               # 容错 JSON-RPC 2.0、超限窥探、错误分类与原生管道传输
    ├── host/                   # 单进程共享 codex app-server 宿主池与线程事件路由
    ├── policy/                 # 权限模式映射与反向统一审批/问答路由器
    ├── translator/             # Codex 通知流翻译器、token 去重与 256 KiB 载荷预算
    ├── engine/                 # 配置校验、CLI/模型/配额发现与多回合会话协调器
    └── plugin/                 # pluginsdk.Server 装配、native_settings/rail_meter 构建与 ui.action/ui.rpc
```

## 构建、测试与校验

在仓库根目录或 `plugins/com.plumeai.codex` 目录下执行，且显式设置 `GOWORK=off`：

```bash
# 运行全量单元测试与 plugintest 端到端闭环（开启竞态检测，在 plugins/com.plumeai.codex 目录执行）
GOWORK=off go test -race ./...

# 在市场仓库根目录运行全量校验与竞态测试
make check

# 临时构建当前平台二进制并原子安装到本地 ~/.plume-mygo/local-plugins/com.plumeai.codex
(cd tools/market && GOWORK=off go run . install com.plumeai.codex)
```

## 前置条件与排查

1. 本机已安装官方 OpenAI Codex CLI，并可通过 `codex --version` 验证（或于设置页配置 `codex` 可执行文件绝对路径）。
2. 如遇 `401` / 登录失效提示，请在终端运行 `codex login` 重新认证后点击「查询配额」或「刷新模型」。
3. 附加启动参数严禁覆盖 `-s`/`--sandbox`、`-a`/`--ask-for-approval`、`--yolo` 或 `--dangerously-bypass-approvals-and-sandbox`，会在配置保存与进程启动两处同时拦截。
