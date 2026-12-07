# Plume v2 插件市场

Plume（MyGo 原生版）官方插件市场仓库，统一维护三类市场产物并通过 GitHub Pages 发布 `registry-v2.json`：

- 收录清单：[catalog.json](catalog.json)
- 原生/Node v2 插件：[plugins/](plugins)（`manifestVersion: 2`）
- 技能合集：[skills/](skills)（`skills/*/SKILL.md`）
- MCP 连接器：[connectors/](connectors)（`.mcp.json`）
- 市场构建与发布规范：[docs/distribution.md](docs/distribution.md)
- 工程协作约定：[AGENTS.md](AGENTS.md)

线上市场索引地址：<https://wjiaaa.github.io/plume-plugins/registry-v2.json>

## 常用命令

本地只需安装 Go `>= 1.22`（同步上游技能额外需要 Node `>= 22`）：

```bash
make check       # 格式 + 市场校验 + 全模块 -race 单元测试
make validate    # 仅跑 catalog.json 与全部条目静态校验
make install     # 临时构建当前平台产物并安装到 ~/.plume-mygo/local-plugins
make dist        # 6 平台交叉构建并生成 dist/registry-v2.json
```
