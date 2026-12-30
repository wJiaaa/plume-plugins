// manifest.go 定义 com.plumeai.image 的身份、v2.15 按需激活清单、image_generate 工具 Schema
// 以及单行/多行/不透明标识符文本清洗辅助。
package image

import (
	"encoding/json"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	// PluginID 为外置 AI 生图插件的全局唯一标识符。
	PluginID = "com.plumeai.image"
	// PluginVersion 为当前发行版本号，必须与 manifest.json 中 version 保持一致。
	PluginVersion = "0.1.0"
	// ToolName 是注册给 Agent 的生图/改图工具名。
	ToolName = "image_generate"

	// ToolCardSlotID 是生图工具卡槽位标识。
	ToolCardSlotID = "image-card"
	// ToolCardEntryPath 是生图工具卡 TSX 入口路径。
	ToolCardEntryPath = "ui/ImageCard.tsx"
	// ToolLineSlotID 是生图工具折叠摘要行槽位标识。
	ToolLineSlotID = "image-tool-line"
	// PluginIconName 是生图插件在市场与槽位中使用的标准图标名称。
	PluginIconName = "images"

	pluginSlotOrder = 40
)

// PluginAPIRange 声明插件要求的 Plume v2.15 协议区间。
var PluginAPIRange = pluginapi.V2_15Range

var imageGenerateInputSchema = json.RawMessage(`{
	"type": "object",
	"properties": {
		"prompt": {
			"type": "string",
			"description": "Detailed visual prompt or edit instruction."
		},
		"images": {
			"type": "array",
			"items": {"type": "string"},
			"description": "Optional reference/source images for editing: use #1, #2 for images from this conversation (newest first), media:// refs, or workspace file paths."
		},
		"references": {
			"type": "array",
			"items": {"type": "string"},
			"description": "Alias for images: reference/source images for editing."
		},
		"count": {
			"type": "integer",
			"minimum": 1,
			"maximum": 4,
			"description": "Number of images to generate (1-4, default 1)."
		},
		"aspect_ratio": {
			"type": "string",
			"description": "Aspect ratio such as 1:1, 16:9, 9:16, 4:3, 3:4, 3:2, 2:3."
		},
		"quality": {
			"type": "string",
			"enum": ["low", "medium", "high", "max"]
		},
		"background": {
			"type": "string",
			"enum": ["opaque", "transparent"]
		},
		"model": {
			"type": "string",
			"description": "Optional override image model ID."
		}
	},
	"required": ["prompt"]
}`)

func normalizeIdentity(id pluginapi.Identity) pluginapi.Identity {
	id.ID = strings.TrimSpace(id.ID)
	if id.ID == "" {
		id.ID = PluginID
	}
	id.Version = strings.TrimSpace(id.Version)
	if id.Version == "" {
		id.Version = PluginVersion
	}
	if id.API == (pluginapi.VersionRange{}) {
		id.API = PluginAPIRange
	}
	return id
}

// BuildManifest 构造与 manifest.json 一致的插件契约清单（不含运行时打包产物与 uiAssets 摘要）。
func BuildManifest(id pluginapi.Identity) pluginapi.Manifest {
	norm := normalizeIdentity(id)
	return pluginapi.Manifest{
		ManifestVersion: pluginapi.ManifestVersion,
		ID:              norm.ID,
		Version:         norm.Version,
		DisplayName:     manifestDisplayNameZH,
		Description:     manifestDescriptionZH,
		Category:        pluginapi.CategoryWorkspace,
		Icon:            PluginIconName,
		API:             norm.API,
		Runtime:         pluginapi.RuntimeNativeBin,
		Activation: pluginapi.ActivationSpec{
			Mode:   pluginapi.ActivationOnDemand,
			Reason: "Activate on demand when image_generate is invoked in conversation",
		},
		Capabilities: []pluginapi.CapabilityGrant{
			{Name: pluginapi.CapModelImage, Reason: capReasonModelImage},
			{Name: pluginapi.CapMediaRW, Reason: capReasonMediaRW},
			{Name: pluginapi.CapWorkspaceRead, Reason: capReasonWorkspaceRead},
			{Name: pluginapi.CapApprovalRequest, Reason: capReasonApproval},
			{Name: pluginapi.CapSessionsRead, Reason: capReasonSessionsRead},
			{Name: pluginapi.CapClipboardWrite, Reason: capReasonClipboard},
			{Name: pluginapi.CapFilesExport, Reason: capReasonFilesExport},
			{Name: pluginapi.CapUIHostAction, Reason: capReasonUIHostAction},
		},
		Tools: []pluginapi.ToolDef{
			{
				Name:        ToolName,
				Title:       "Generate Image",
				Description: "Generate or edit images via the configured image model. Results render directly in an interactive card with preview, edit, and download buttons—do not upscale, save workspace copies, or emit download links unless explicitly requested. Reference earlier images with #1, #2 (newest first), media:// refs, or workspace paths; media:// refs are managed handles for image_generate or Markdown links (never ls/read/glob/grep).",
				ReadOnly:    false,
				InputSchema: append(json.RawMessage(nil), imageGenerateInputSchema...),
			},
		},
		UISlots: []pluginapi.UISlotDecl{
			{
				Kind:         pluginapi.UISlotToolCard,
				ID:           ToolCardSlotID,
				Presentation: pluginapi.PresentationTSX,
				Entry:        ToolCardEntryPath,
				Title:        manifestCardTitleZH,
				Icon:         PluginIconName,
				Locales: map[string]pluginapi.UISlotText{
					pluginapi.LocaleEn: {Title: manifestCardTitleEN},
				},
				Tools: []string{ToolName},
				Order: pluginSlotOrder,
			},
			{
				Kind:  pluginapi.UISlotToolLine,
				ID:    ToolLineSlotID,
				Title: manifestLineTitleZH,
				Locales: map[string]pluginapi.UISlotText{
					pluginapi.LocaleEn: {Title: manifestLineTitleEN},
				},
				Tools:    []string{ToolName},
				ToolLine: append(json.RawMessage(nil), imageGenerateToolLineJSON...),
			},
		},
	}
}

func sanitizeSingleLine(s string, maxRunes int) string {
	var b strings.Builder
	prevSpace := true
	for _, r := range s {
		if r == 0x7f || (r >= 0x80 && r <= 0x9f) || r < 0x20 || r == ' ' || r == '\t' {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	clean := strings.TrimSpace(b.String())
	if clean == "" {
		return ""
	}
	return truncateRunes(clean, maxRunes)
}

func sanitizeMultiLine(s string, maxBytes int) string {
	var b strings.Builder
	for _, r := range s {
		if r == 0x7f || (r >= 0x80 && r <= 0x9f) || (r < 0x20 && r != '\n' && r != '\r' && r != '\t') {
			continue
		}
		if b.Len()+len(string(r)) > maxBytes {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

func sanitizeOpaqueRef(raw string) string {
	s := sanitizeSingleLine(raw, 128)
	if s == "" || len(s) > 128 {
		return ""
	}
	return s
}
