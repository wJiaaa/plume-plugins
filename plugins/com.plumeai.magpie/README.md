# Magpie

将 [Magpie](https://usemagpie.ai) 的模型网关、默认模型、全局指令、技能目录与 MCP 服务同步到 Plume。

## 功能说明

插件启用时会在自身数据目录 `~/.plume-mygo/plugin-data/com.plumeai.magpie/` 下自动写出供 Magpie 加载的 Agent 插件文件夹 `plume/`，并持续监听目录变化：

- **模型网关**：在 Magpie 的 Agent 页为 Plume 选择模型后，Magpie 会把网关地址、密钥、模型目录和选中的默认模型写入 `credentials.json`。网关在「设置 › 模型」中作为「Magpie」供应商出现，可重命名、启停、编辑或删减模型，连接地址与密钥保持只读（统一在 Magpie 中修改）；令牌仅在发起模型请求时按需读取，不写入 Plume 主配置。
- **默认模型同步**：Magpie 选定模型时自动切为 Plume 全局默认模型并记录原默认值（`default-model.json`）；Magpie 断开或清空默认模型时，若 Plume 当前默认模型仍指向该 Magpie 模型，则自动恢复原默认模型（若用户已在 Plume 内改选其他模型则不覆盖）。
- **全局指令**：Magpie 写入 `AGENTS.md` 后，每轮对话前实时读取（上限 100 KiB）并通过 `model.context` 钩子插入到项目约定之前，使项目规则仍优先于全局指令。
- **技能目录**：Magpie 将技能分发至 `<dataDir>/skills/`，Plume 宿主自动只读扫描启用中外部插件的数据目录技能，停用或卸载插件后立即失效，不污染用户个人 `~/.plume-mygo/skills/`。
- **MCP 服务**：Magpie 写入 Claude 格式的 `mcp.json` 后，在插件详情页手动开启「托管外部 MCP」授权即可同步至连接器页，并标记为「由 Magpie 管理」只读锁定；撤销授权、停用或卸载插件后即时清理，源文件损坏时保留上次有效快照与 OAuth 令牌。

## 用法

1. 在 Plume 插件市场安装并启用 **Magpie** 插件。
2. 打开插件详情页复制 Agent 插件路径（默认 `~/.plume-mygo/plugin-data/com.plumeai.magpie/plume`），在 Magpie 的「设置 → 插件」中添加该文件夹。
3. 在 Magpie 的 Agent 页为 Plume 选择模型；如需分发全局指令、技能或 MCP 服务，在 Magpie 资源库勾选 Plume。
4. 如需同步 Magpie 分发的 MCP 服务，在 Plume 插件市场 **Magpie** 详情页开启「托管外部 MCP」授权。
