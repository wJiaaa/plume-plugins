# Antigravity (ACP) 原生插件 (`com.plumeai.acp`)

纯 Go 原生二进制插件（`runtime: "native-bin"`），零 Node、零 TypeScript、零 HTML/CSS/JS、零第三方依赖、零 cgo，通过受控 `process.stdio` 桥接 Google Antigravity CLI（`agy` >= 1.5.5）并向 Plume 提供原生设置页与侧栏配额表盘。

## 模块结构

- `main.go`：极薄进程入口，处理退出信号并在关闭时回收全部共享 `agy` 子进程。
- `internal/acp/`：通用 ACP v1/v2 双向 NDJSON JSON-RPC 2.0 传输（32 MiB 单行封顶、180 KiB 分片写入）、协议状态机、fail-closed 权限策略闸门与共享常驻子进程池。
- `internal/antigravity/`：`agy` 方言（版本门禁 ≥ 1.5.5、模型与斜杠命令探测、`/logout` 屏蔽与拆弹、工具入参与 Diff 归一化、中继子代理聚合、`#3501` Google 验证白名单校验、手动 `/usage` 查询与熔断保护、隔离标题生成）。
- `internal/ui/`：纯 Go 原生 UI 文档构建器（`native_settings` 设置页 4 大区块与 `rail_meter` 同心环配额表盘），全面满足 `pkg/uischema` v2 校验规则。
- `internal/app/`：引擎回合调度、上下文/MCP/多模态图片透传、`/compact` 原生压缩、`SteerTurn`/`CancelTurn`、原生 UI 动作闭环与 `ui.rpc` 兼容层。

## 常用开发命令

在仓库根目录或 `plugins/com.plumeai.acp` 目录下执行：

```bash
# 运行本插件全部单元测试与 plugintest 端到端闭环（在 plugins/com.plumeai.acp 目录执行）
GOWORK=off go test -race ./...

# 在市场仓库根目录运行全量校验与竞态测试
make check

# 临时构建当前平台二进制并原子安装到本地 ~/.plume-mygo/local-plugins/com.plumeai.acp
(cd tools/market && GOWORK=off go run . install com.plumeai.acp)
```

## 登录与配额说明

- 首次使用请在终端执行 `agy acp --login` 完成认证；SSH 远程环境登录凭证与本机桌面隔离，需在对应远程终端登录。
- 账号配额严禁后台自动轮询，仅在用户手动点击原生设置页或侧栏表盘的「查询配额」按钮时执行一次只读隔离 `/usage` 查询，并内置非零回合/会话创建自动熔断保护。
