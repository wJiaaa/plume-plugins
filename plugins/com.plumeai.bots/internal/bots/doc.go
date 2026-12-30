// Package bots 实现 com.plumeai.bots 拍档纯契约外部插件：管理拍档记录、受控数据目录下的独立拍档目录与私聊/群聊会话。
// 本包零 plume/internal/ 与零第三方依赖，仅使用 Go 标准库与 github.com/wJiaaa/plume/pkg/{pluginapi,pluginsdk}。
// 记录与私人记忆存插件 KV，权限写入 .plume/config.json，角色职责与记忆通过声明式 RoleDecl 与 model.context 注入（不污染 PLUME.md）。
package bots
