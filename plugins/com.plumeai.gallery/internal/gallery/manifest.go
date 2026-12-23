// manifest.go 定义 com.plumeai.gallery 的身份、v2.11 协议区间、通用能力集合与清单构造逻辑。
package gallery

import (
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	// PluginID 为外置通用画廊插件的全局唯一标识符。
	PluginID = "com.plumeai.gallery"
	// PluginVersion 为当前发行版本号，必须与 manifest.json 中 version 保持一致。
	PluginVersion = "0.1.0"
	// PageSlotID 为画廊独立页面槽位标识。
	PageSlotID = "gallery"
	// PageEntryPath 为画廊 TSX 页面入口路径。
	PageEntryPath = "ui/GalleryPage.tsx"
	// PageIconName 为画廊在侧栏与市场中使用的标准图标名称。
	PageIconName = "images"
	// PageSlotOrder 为画廊侧栏页面默认排序权重。
	PageSlotOrder = 25
)

// PluginAPIRange 声明插件要求的 Plume v2.11 协议区间。
var PluginAPIRange = pluginapi.VersionRange{Major: 2, MinMinor: 11, MaxMinor: 11}

func normalizeIdentity(id pluginapi.Identity) pluginapi.Identity {
	if strings.TrimSpace(id.ID) == "" {
		id.ID = PluginID
	}
	if strings.TrimSpace(id.Version) == "" {
		id.Version = PluginVersion
	}
	if id.API.Major == 0 {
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
		Icon:            PageIconName,
		API:             norm.API,
		Runtime:         pluginapi.RuntimeNativeBin,
		Activation:      pluginapi.ActivationSpec{Mode: pluginapi.ActivationOnDemand},
		Capabilities: []pluginapi.CapabilityGrant{
			{Name: pluginapi.CapMediaRW, Reason: capReasonMediaRW},
			{Name: pluginapi.CapSessionsRead, Reason: capReasonSessionsRead},
			{Name: pluginapi.CapClipboardWrite, Reason: capReasonClipboard},
			{Name: pluginapi.CapFilesExport, Reason: capReasonFilesExport},
			{Name: pluginapi.CapStoreRead, Reason: capReasonStoreRead},
			{Name: pluginapi.CapStoreWrite, Reason: capReasonStoreWrite},
			{Name: pluginapi.CapUIPublish, Reason: capReasonUIPublish},
			{Name: pluginapi.CapUIHostAction, Reason: capReasonUIHostAction},
		},
		UISlots: []pluginapi.UISlotDecl{
			{
				Kind:         pluginapi.UISlotPage,
				ID:           PageSlotID,
				Presentation: pluginapi.PresentationTSX,
				Entry:        PageEntryPath,
				Title:        manifestSlotTitleZH,
				Description:  manifestSlotDescZH,
				Icon:         PageIconName,
				Order:        PageSlotOrder,
				Locales: map[string]pluginapi.UISlotText{
					"en": {
						Title:       manifestSlotTitleEN,
						Description: manifestSlotDescEN,
					},
				},
			},
		},
	}
}
