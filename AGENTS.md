# AGENTS.md

本仓库是 **Plume（MyGo 原生版）v2 官方插件市场**，与 Plume 本体仓库彻底解耦，只通过远端 Go 契约子模块 `github.com/wJiaaa/plume/pkg` 对接协议与 SDK。

## 仓库布局

- `catalog.json`：市场唯一收录清单（`registryVersion: 2`），登记所有 `plugins/`、`skills/`、`connectors/` 目录及展示元数据。
- `plugins/<plugin-id>/`：v2 外部插件（独立 `go.mod` + `manifest.json`，支持 `runtime: "native-bin"` 与 `runtime: "node"`）。
- `skills/<id>/`：技能合集（`skills/<skill>/SKILL.md` + 元数据 + `icon.png` + `README.md` + 上游 `LICENSE`）。
- `connectors/<id>/`：MCP 连接器（`.mcp.json` + 元数据 + `icon.png` + `README.md`）。
- `tools/market/`：纯 Go 市场管理 CLI（直连 `github.com/wJiaaa/plume/pkg/pluginapi`，零第三方依赖、零 cgo），负责校验、并发测试、6 平台交叉编译、Ed25519 签名、确定性 `.tgz` 打包与 `dist/registry-v2.json` 生成。
- `scripts/sync-skills.mjs`：零外部依赖 Node 脚本，按 `skills/*/package.json` 中的 `plume.upstream` 同步上游技能。

## 硬约束

1. **禁止本地路径 `replace`**：`plugins/*/go.mod` 与 `tools/market/go.mod` 必须直接引用远端 `github.com/wJiaaa/plume/pkg` 版本（正式 `pkg/v*` tag 或已推送 commit 伪版本），禁止提交 `replace => ../...` 或 `go.work`。
2. **显式 `GOWORK=off`**：所有 Go 命令均带 `GOWORK=off`；交叉编译强制 `CGO_ENABLED=0 -trimpath -buildvcs=false -ldflags="-s -w -buildid="` 确保产物确定性。
3. **发出去的版本不可变**：修改已发布的插件/技能/连接器内容后必须递增版本号（插件改 `manifest.json` 的 `version`，技能/连接器改元数据 `version`），CI 会对比线上 `registry-v2.json` 的内容指纹，未升版本将直接失败。
4. **目录与清单严格对齐**：`plugins/`、`skills/`、`connectors/` 下每个目录都必须在 `catalog.json` 中登记，且插件目录名必须与 `manifest.json` 中的 `id` 完全一致。
5. **不提交构建产物与私钥**：`dist/`、`plugins/*/bin/`、`plugins/*/dist/`、`plugins/*/manifest.sig` 均由工具链按需生成，严禁提交到仓库。

## 常用命令

| 命令 | 作用 |
| --- | --- |
| `make check` | `gofmt` 检查 + `validate` 市场校验 + `tools/market` 与全部 Go 插件并发 `-race` 测试（提交前必跑） |
| `make validate` | 校验 `catalog.json`、`manifest.json`、无本地 `replace`、i18n 扫描、技能/连接器与正方形 PNG 图标 |
| `make test` / `make race` | 并发执行全部模块 `go vet` 与单元测试 / 竞态测试 |
| `make install` | 临时编译当前平台二进制并原子安装到 `~/.plume-mygo/local-plugins/<id>`（不污染工作区） |
| `make dist` | 6 平台交叉构建并打包输出 `dist/registry-v2.json`（配 `PLUME_SIGN_KEY` 时自动 Ed25519 签名） |
| `make dist-check` | 同 `make dist`，额外拉取线上 `registry-v2.json` 校验版本不可变性 |
| `make sync-skills` | 按 `plume.upstream` 从 GitHub 同步技能合集（可传 `SKILLS="xxx"` 指定单个） |

## 文档与提交约定

- 文档、注释使用简体中文；代码标识符、命令、路径保持英文原样。
- 提交信息格式：`<type>(<scope>): <中文主题>`（如 `feat(com.plumeai.antigravity): 支持新模型探测`），规则见 `scripts/check-commit-msg.mjs`。
