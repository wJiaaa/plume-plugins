# Plume v2 插件市场分发与发布规范

Plume 原生桌面端从本仓库的 GitHub Pages 拉取 v2 市场索引：

```text
https://wjiaaa.github.io/plume-plugins/registry-v2.json
```

推送 `v*` 标签后，`.github/workflows/publish.yml` 会自动执行全量校验、6 平台交叉构建、Ed25519 签名、确定性打包并部署到 GitHub Pages；PR 和推送到 `main` 仅在 `.github/workflows/ci.yml` 中跑全量测试与打包预检，不发布线上站点。

## 1. 源头目录与 `catalog.json`

根目录 `catalog.json` 是市场唯一收录清单（`registryVersion: 2`），三类分组与 `kind` 一一对应：

| 分组目录 | `kind` | 内容与要求 |
| --- | --- | --- |
| `plugins/<id>/` | `plugin` | v2 插件，必须包含严格合规的 `manifest.json`（`manifestVersion: 2`、`id` 与目录名一致）、`README.md`；Go 原生插件（`runtime: "native-bin"`）自带独立 `go.mod` 且禁止本地 `replace`；`icon.png` 为可选正方形 PNG（≤ 256 KiB） |
| `skills/<id>/` | `skill` | 技能合集，必须包含 `skills/<skill>/SKILL.md`、元数据（`market.json` 或 `package.json`）、`README.md` 与正方形 `icon.png`；声明 `plume.upstream` 时必须带上游 `LICENSE` |
| `connectors/<id>/` | `connector` | MCP 连接器，必须包含非空 `mcpServers` 的 `.mcp.json`、元数据（`market.json` 或 `package.json`）、`README.md` 与正方形 `icon.png` |

插件的货架展示元数据（`author`、`category`、`keywords`、`homepage`、`license`、`prompts`）统一写在 `catalog.json` 对应条目上，不混入严格校验的 `manifest.json`。

## 2. 发布产物结构（`dist/`）

执行 `make dist`（底层调用 `tools/market dist`）生成静态站点目录 `dist/`：

```text
dist/
├── registry-v2.json                            # v2 市场索引（registryVersion: 2）
├── .nojekyll                                   # 关闭 GitHub Pages 的 Jekyll 处理
├── assets/<id>/icon.png                        # 市场卡片/详情页图标（若有）
├── assets/<id>/README.md                       # 市场详情页说明与相对图片（images/）
└── packages/<id>/<version>/<target>.tgz        # 各平台或跨平台（any）确定性 tar.gz 包
```

- **原生 Go 插件（`runtime: "native-bin"`）**：交叉构建 6 大 Go 标准目标平台（`darwin-arm64`、`darwin-amd64`、`linux-amd64`、`linux-arm64`、`windows-amd64`、`windows-arm64`）。生成的发版 `manifest.json` 记录全部 6 平台产物哈希并用 Ed25519 私钥统一签发 `manifest.sig`；每个 `<target>.tgz` 仅打包该平台对应的 `bin/<target>/plugin[.exe]`、共享的 `manifest.json`、`manifest.sig`、`dist/build.json` 与静态文档资源，保持单包体积精简。
- **Node 插件（`runtime: "node"`）、技能合集（`skill`）、连接器（`connector`）**：统一输出 `any.tgz`（`builds["any"]`），技能和连接器包内不含旧版 `package.json` 或空 JS 入口。
- **确定性打包**：所有 `.tgz` 均由纯 Go 写入，固定时间戳为 Unix Epoch `0`、按路径排序、剔除 `.DS_Store` 与符号链接并保留可执行位。

## 3. Ed25519 签名与密钥配置

Plume 正式发行版对市场来源插件（`OriginMarket`）强制执行 Ed25519 签名校验（签名域 `plume.plugin.manifest.v2\x00` + `manifest.json` 原始字节）：

1. 离线生成密钥对：
   ```bash
   (cd tools/market && GOWORK=off go run . keygen --out /secure/path/plume-official-v2)
   ```
2. 将公钥配置到 **Plume 本体仓库** 的 `PLUME_RELEASE_PLUGIN_KEYS_JSON` Secret 中（供发版构建注入内置 Keyring）。
3. 将私钥（`.priv` 的 base64 内容）配置到 **本仓库** 的 GitHub Secret `PLUME_SIGN_KEY`，可选配置 `PLUME_SIGN_KEY_ID`（默认 `plume-official-v2`）。
4. 在本仓库 `main` 分支打 `vX.Y.Z` 标签并推送，触发 `.github/workflows/publish.yml` 自动签发并部署 Pages。

## 4. 版本不可变规则与本地联调

- **已发版本不可变**：`registry-v2.json` 中每个 build 记录不含 `manifest.sig` 的确定性内容指纹（`fingerprint`）。PR 预检与发布流水线都会拉取线上 `registry-v2.json` 比对；若版本号未升而内容指纹变化，CI 会直接失败，避免已安装用户无法收到更新。
- **本地联调**：执行 `make install` 即可在临时目录编译当前平台二进制并原子安装到 `~/.plume-mygo/local-plugins/<id>`，Plume 桌面端会自动监听热加载并弹出本地权限审阅（不会修改仓库工作区文件）。
- **升级本体 SDK**：当 Plume 本体发布了新的 `pkg/v*` 标签或更新了 `pkg/` 接口时，在 `tools/market` 与 `plugins/*` 下执行 `GOWORK=off go get github.com/wJiaaa/plume/pkg@<version> && GOWORK=off go mod tidy`，跑通 `make check` 即可。
