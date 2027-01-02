// manifest.go 定义 com.plumeai.bots 导出契约常量、运行参数与 v2.15 清单构造逻辑。
package bots

import (
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

// 导出契约常量：外置插件标识、槽位 ID、会话归属、RPC 方法名与 UI 事件主题。
const (
	// PluginID 为拍档官方市场插件唯一标识。
	PluginID = "com.plumeai.bots"
	// RailPageID 为快捷列表里「拍档」独立页的槽位标识。
	RailPageID = "bots"
	// HeaderSlotID 为「拍档」独立页配套顶栏页头槽位标识。
	HeaderSlotID = "bots-header"
	// SidebarSlotID 为「拍档」独立页专属左栏的槽位标识。
	SidebarSlotID = "bots-sidebar"
	// SessionOwnerID 为拍档私聊与群组成员会话的默认归属标识。
	SessionOwnerID = PluginID
	// DefaultVersion 为当前发行版本号，必须与 manifest.json 中 version 保持一致。
	DefaultVersion = "0.2.1"

	// PageEntryPath 为拍档独立页 TSX 入口路径。
	PageEntryPath = "ui/BotsPage.tsx"
	// HeaderEntryPath 为拍档页头 TSX 入口路径。
	HeaderEntryPath = "ui/BotsHeader.tsx"
	// SidebarEntryPath 为拍档侧栏 TSX 入口路径。
	SidebarEntryPath = "ui/BotsSidebar.tsx"

	// RPCList 列出全部拍档（不含指令正文）与会话摘要。
	RPCList = "bots.list"
	// RPCGet 读取单个拍档的完整记录。
	RPCGet = "bots.get"
	// RPCCreate 新建拍档：建目录、写配置、建私聊会话并保存记录。
	RPCCreate = "bots.create"
	// RPCUpdate 按字段修改拍档、同步入网策略并重写目录内的 .plume/config.json。
	RPCUpdate = "bots.update"
	// RPCDelete 删除拍档记录并归档其私聊会话，目录保留在磁盘上。
	RPCDelete = "bots.delete"
	// RPCReorder 按左栏拖拽后的顺序重排拍档或群组。
	RPCReorder = "bots.reorder"

	// EventChanged 在拍档或群组记录变化后推送给其余已挂载界面，提示重新拉取列表。
	EventChanged = "bots.changed"
	// EventGroupActivity 在群消息或回复调度变化后推送，载荷带 groupId。
	EventGroupActivity = "bots.group.activity"
	// EventSessionLive 在归属会话实时运行态或流式增量更新后推送，载荷带 sessionId、meta 与 live。
	EventSessionLive = "bots.session.live"

	// RPCGroupList 列出全部群组。
	RPCGroupList = "bots.groups.list"
	// RPCGroupCreate 新建群组：为每个成员建好群内会话并保存记录。
	RPCGroupCreate = "bots.groups.create"
	// RPCGroupUpdate 修改群组名称、成员、群主、并发、置顶静音与工作项目。
	RPCGroupUpdate = "bots.groups.update"
	// RPCGroupDelete 删除群组与消息文件，并归档成员会话。
	RPCGroupDelete = "bots.groups.delete"
	// RPCGroupMessages 读取群消息。
	RPCGroupMessages = "bots.group.messages"
	// RPCGroupSend 在群里发一条消息并按 @ 安排回复。
	RPCGroupSend = "bots.group.send"
	// RPCGroupStop 停止整个群或某个成员的回复。
	RPCGroupStop = "bots.group.stop"
	// RPCGroupRetry 让没回复成功的成员针对同一条消息再回复一次。
	RPCGroupRetry = "bots.group.retry"
	// RPCGroupState 读取最近若干轮的回复调度与实时运行态。
	RPCGroupState = "bots.group.state"
	// RPCGroupRoute 预览一条草稿会由谁回复。
	RPCGroupRoute = "bots.group.route"
	// RPCGroupProjectConfirm 回应待确认的工作项目提示。
	RPCGroupProjectConfirm = "bots.group.project.confirm"

	// RPCSkills 列出拍档自己的技能与待确认的技能草稿。
	RPCSkills = "bots.skills.list"
	// RPCSkillSet 启用或停用拍档自己的一个技能。
	RPCSkillSet = "bots.skills.set"
	// RPCSkillDraft 确认或丢弃一份技能草稿。
	RPCSkillDraft = "bots.skills.draft"
	// RPCSkillSave 新增或修改拍档自己的一个技能。
	RPCSkillSave = "bots.skills.save"
	// RPCSkillDelete 删掉拍档自己的一个技能。
	RPCSkillDelete = "bots.skills.delete"
	// ToolProposeSkill 是拍档在自有会话里提出技能草稿的工具。
	ToolProposeSkill = "propose_skill"
	// RPCMemory 读取拍档自己的记忆与开关状态。
	RPCMemory = "bots.memory.get"
	// RPCMemorySet 在配置页新增、修改或删除拍档的一条记忆。
	RPCMemorySet = "bots.memory.set"
	// ToolRemember 是拍档在自有会话里记下、改掉或忘掉一条记忆的工具。
	ToolRemember = "remember"
	// learnToolName 是核心的项目记忆工具；拍档会话禁用它，记忆只经 remember 存在插件里。
	learnToolName = "learn"

	// RoleDMID 是拍档私聊会话的声明式角色标识。
	RoleDMID = "dm"
	// RoleGroupMemberID 是拍档群聊成员会话的声明式角色标识。
	RoleGroupMemberID = "group-member"

	// ContextKeyRoleDuty 是拍档身份、描述与自定义指令的 model.context 贡献键。
	ContextKeyRoleDuty = "bots.role-duty"
	// ContextKeyMemory 是拍档私人长期记忆的 model.context 贡献键。
	ContextKeyMemory = "bots.memory"
	// ContextKeySkills 是拍档技能与使用指引的 model.context 贡献键。
	ContextKeySkills = "bots.skills"

	botsSlotOrder      = 45
	botsInterceptOrder = 30
	botsIconName       = "orbit"
)

// Options 描述装配 com.plumeai.bots 时的可选运行参数。
type Options struct {
	// HomeRoot 仅用于测试覆盖插件数据根目录；生产运行留空，统一使用宿主握手透出的 host.DataDir()。
	HomeRoot string
}

func normalizeIdentity(id pluginapi.Identity) pluginapi.Identity {
	id.ID = strings.TrimSpace(id.ID)
	if id.ID == "" {
		id.ID = PluginID
	}
	id.Version = strings.TrimSpace(id.Version)
	if id.Version == "" {
		id.Version = DefaultVersion
	}
	if id.API == (pluginapi.VersionRange{}) {
		id.API = pluginapi.V2_15Range
	}
	return id
}

// BuildManifest 构造与 manifest.json 一致的 v2.15 契约清单（不含平台打包产物与 uiAssets 摘要）。
func BuildManifest(id pluginapi.Identity) pluginapi.Manifest {
	return buildManifest(normalizeIdentity(id))
}

func buildManifest(id pluginapi.Identity) pluginapi.Manifest {
	return pluginapi.Manifest{
		ManifestVersion: pluginapi.ManifestVersion,
		ID:              id.ID,
		Version:         id.Version,
		DisplayName:     botsTitleZH,
		Description:     botsDescriptionZH,
		Category:        pluginapi.CategoryCollaboration,
		Icon:            botsIconName,
		API:             id.API,
		Runtime:         pluginapi.RuntimeNativeBin,
		Activation: pluginapi.ActivationSpec{
			Mode:   pluginapi.ActivationOnStartup,
			Reason: "Serve the Partners page, header and sidebar and observe owned partner sessions without network calls on startup",
		},
		Capabilities: []pluginapi.CapabilityGrant{
			{
				Name:   pluginapi.CapStoreRead,
				Reason: capReasonStoreRead,
			},
			{
				Name:   pluginapi.CapStoreWrite,
				Reason: capReasonStoreWrite,
			},
			{
				Name:   pluginapi.CapSessionsSubsession,
				Reason: capReasonSubsessions,
			},
			{
				Name:   pluginapi.CapSessionsRead,
				Scope:  "owned",
				Reason: capReasonSessionsRead,
			},
			{
				Name:   pluginapi.CapSessionObserve,
				Scope:  "owned-drafts",
				Reason: capReasonSessionObserve,
			},
			{
				Name:   pluginapi.CapSessionsWrite,
				Scope:  "owned-lifecycle",
				Reason: capReasonSessionsWrite,
			},
			{
				Name:   pluginapi.CapUIPublish,
				Reason: capReasonUIPublish,
			},
			{
				Name:   pluginapi.CapModelComplete,
				Reason: capReasonModelComplete,
			},
			{
				Name:   pluginapi.CapToolsSync,
				Reason: capReasonToolsSync,
			},
		},
		Roles: []pluginapi.RoleDecl{
			{
				ID:            RoleDMID,
				Duty:          "You are a partner created by the user in Plume private chat. Follow your bound partner identity, custom instructions, and private memory; use propose_skill for reusable workflows and remember (never learn) for your own long-term memory.",
				PersonaPolicy: pluginapi.RolePersonaPolicyReplace,
				DenyTools:     []string{learnToolName},
				MemoryAccess:  pluginapi.RoleMemoryAccessNone,
				Interactions:  []string{"ask_user"},
			},
			{
				ID:            RoleGroupMemberID,
				Duty:          "You are a partner collaborating inside a Plume group chat. Speak directly as yourself without prefixing your own name, coordinate via @mentions, follow your bound partner identity and private memory, and never use the core learn tool.",
				PersonaPolicy: pluginapi.RolePersonaPolicyReplace,
				DenyTools:     []string{learnToolName},
				MemoryAccess:  pluginapi.RoleMemoryAccessNone,
				Interactions:  []string{"ask_user"},
			},
		},
		Interceptors: []pluginapi.InterceptorDecl{
			{
				Hook:  pluginapi.InterceptModelContext,
				Phase: pluginapi.PhaseBefore,
				Order: botsInterceptOrder,
			},
		},
		UISlots: []pluginapi.UISlotDecl{
			{
				Kind:                     pluginapi.UISlotPage,
				ID:                       RailPageID,
				Presentation:             pluginapi.PresentationTSX,
				Entry:                    PageEntryPath,
				Title:                    botsTitleZH,
				Description:              botsPageDescZH,
				Icon:                     botsIconName,
				HandlesOwnedSessionLinks: true,
				DefaultNavSlot:           pluginapi.NavSlotShortcutList,
				Order:                    botsSlotOrder,
				Locales: map[string]pluginapi.UISlotText{
					pluginapi.LocaleEn: {
						Title:       botsTitleEN,
						Description: botsPageDescEN,
					},
				},
			},
			{
				Kind:         pluginapi.UISlotPageHeader,
				ID:           HeaderSlotID,
				PageID:       RailPageID,
				Presentation: pluginapi.PresentationTSX,
				Entry:        HeaderEntryPath,
				Title:        botsTitleZH,
				Icon:         botsIconName,
				Locales: map[string]pluginapi.UISlotText{
					pluginapi.LocaleEn: {Title: botsTitleEN},
				},
			},
			{
				Kind:         pluginapi.UISlotPageSidebar,
				ID:           SidebarSlotID,
				PageID:       RailPageID,
				Presentation: pluginapi.PresentationTSX,
				Entry:        SidebarEntryPath,
				Title:        botsTitleZH,
				Icon:         botsIconName,
				Locales: map[string]pluginapi.UISlotText{
					pluginapi.LocaleEn: {Title: botsTitleEN},
				},
			},
		},
	}
}
