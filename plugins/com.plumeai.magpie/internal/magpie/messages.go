// messages.go 提供 com.plumeai.magpie 插件的中英双语（zh-Hans / en）界面与用户可读错误词表。
package magpie

import (
	"fmt"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

type messages struct {
	isEn                   bool
	docTitle               string
	docSubtitle            string
	statusLabel            string
	statusConnected        string
	statusPaused           string
	statusDisconnected     string
	modelsCountLabel       string
	mcpStatusLabel         string
	mcpStatusNotConfigured string
	mcpStatusNeedAuth      string
	mcpStatusError         string
	copyPathBtn            string
	reloadBtn              string
	sectionSetup           string
	sectionResources       string
	agentDirLabel          string
	credentialsLabel       string
	defaultModelLabel      string
	defaultModelNone       string
	instructionsLabel      string
	instructionsLoaded     string
	instructionsEmpty      string
	skillsLabel            string
	mcpServersLabel        string
	setupHintTitle         string
	setupHintDetail        string
	mcpAuthTitle           string
	mcpAuthDetail          string
	credErrTitle           string
	mcpErrTitle            string
	readOnlyHint           string
	toastCopied            string
	toastCopyFailed        string
	toastReloaded          string
	toastReloadFailed      string
}

func messagesFor(locale string) messages {
	if pluginapi.NormalizeLocale(locale) == pluginapi.LocaleEn {
		return messages{
			isEn:                   true,
			docTitle:               "Magpie",
			docSubtitle:            "Sync Magpie's model gateway, default model, global instructions, skills and MCP servers into Plume",
			statusLabel:            "Gateway",
			statusConnected:        "Connected",
			statusPaused:           "Paused",
			statusDisconnected:     "Not connected",
			modelsCountLabel:       "Models",
			mcpStatusLabel:         "MCP Sync",
			mcpStatusNotConfigured: "None",
			mcpStatusNeedAuth:      "Auth required",
			mcpStatusError:         "Error",
			copyPathBtn:            "Copy Agent Path",
			reloadBtn:              "Resync Now",
			sectionSetup:           "Magpie Integration",
			sectionResources:       "Synced Resources",
			agentDirLabel:          "Agent plugin folder",
			credentialsLabel:       "Gateway config",
			defaultModelLabel:      "Default model",
			defaultModelNone:       "Not set",
			instructionsLabel:      "Global instructions",
			instructionsLoaded:     "Loaded",
			instructionsEmpty:      "Not configured",
			skillsLabel:            "Plugin skills",
			mcpServersLabel:        "MCP servers",
			setupHintTitle:         "Add this folder in Magpie",
			setupHintDetail:        "Open Magpie -> Settings -> Plugins and add the Agent plugin folder below, then select a model for Plume on Magpie's Agents page.",
			mcpAuthTitle:           "External MCP authorization required",
			mcpAuthDetail:          "Magpie wrote MCP servers to mcp.json, but Plume blocks external MCP sync until you enable \"External MCP management\" on this plugin's detail page.",
			credErrTitle:           "Unable to read credentials.json",
			mcpErrTitle:            "Unable to read mcp.json",
			readOnlyHint:           "Gateway URL and API key are read-only in Plume; update connection or keys directly in Magpie.",
			toastCopied:            "Magpie agent folder path copied",
			toastCopyFailed:        "Failed to copy path",
			toastReloaded:          "Magpie state resynced",
			toastReloadFailed:      "Magpie resync failed",
		}
	}
	return messages{
		isEn:                   false,
		docTitle:               "Magpie",
		docSubtitle:            "将 Magpie 的模型网关、默认模型、全局指令、技能与 MCP 服务同步到 Plume",
		statusLabel:            "模型网关",
		statusConnected:        "已连接",
		statusPaused:           "已暂停",
		statusDisconnected:     "未连接",
		modelsCountLabel:       "模型数量",
		mcpStatusLabel:         "MCP 同步",
		mcpStatusNotConfigured: "未配置",
		mcpStatusNeedAuth:      "待授权",
		mcpStatusError:         "同步异常",
		copyPathBtn:            "复制 Agent 插件路径",
		reloadBtn:              "立即重新同步",
		sectionSetup:           "Magpie 接入路径",
		sectionResources:       "资源同步概览",
		agentDirLabel:          "Agent 插件文件夹",
		credentialsLabel:       "网关配置文件",
		defaultModelLabel:      "默认模型",
		defaultModelNone:       "未指定",
		instructionsLabel:      "全局指令（AGENTS.md）",
		instructionsLoaded:     "已加载",
		instructionsEmpty:      "未配置",
		skillsLabel:            "插件技能目录",
		mcpServersLabel:        "MCP 服务",
		setupHintTitle:         "在 Magpie 中添加下方文件夹",
		setupHintDetail:        "打开 Magpie「设置 → 插件」添加下方 Agent 插件文件夹，随后在 Magpie 的 Agent 页为 Plume 选择模型，或在资源库勾选 Plume 分发指令、技能与 MCP。",
		mcpAuthTitle:           "需开启「托管外部 MCP」授权",
		mcpAuthDetail:          "已检测到 Magpie 分发的 mcp.json，但在你在本插件详情页显式开启「托管外部 MCP」授权前，Plume 不会将其同步到连接器页。",
		credErrTitle:           "无法读取 credentials.json",
		mcpErrTitle:            "无法读取 mcp.json",
		readOnlyHint:           "网关地址与密钥在 Plume 中为只读状态，如需更改请直接在 Magpie 中操作。",
		toastCopied:            "已复制 Magpie Agent 插件文件夹路径",
		toastCopyFailed:        "复制路径失败",
		toastReloaded:          "已重新同步 Magpie 状态",
		toastReloadFailed:      "重新同步 Magpie 失败",
	}
}

func (m messages) countText(n int) string {
	if m.isEn {
		return fmt.Sprintf("%d", n)
	}
	return fmt.Sprintf("%d 项", n)
}

func (m messages) mcpSyncedText(n int) string {
	if n <= 0 {
		return m.mcpStatusNotConfigured
	}
	if m.isEn {
		return fmt.Sprintf("Synced (%d)", n)
	}
	return fmt.Sprintf("已同步（%d）", n)
}

func (m messages) unreadableCredentials(path string) string {
	if m.isEn {
		return fmt.Sprintf("Couldn't read %s, so this change wasn't saved", path)
	}
	return fmt.Sprintf("无法读取 %s，本次修改未保存", path)
}
