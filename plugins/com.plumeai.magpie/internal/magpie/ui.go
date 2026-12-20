// ui.go 构建 com.plumeai.magpie 的 native_settings 原生状态页声明式文档。
package magpie

import (
	"fmt"
	"strings"

	"github.com/wJiaaa/plume/pkg/uischema"
)

type mcpSyncStatus int

const (
	mcpSyncIdle mcpSyncStatus = iota
	mcpSyncOK
	mcpSyncAuthDenied
	mcpSyncError
)

// ViewState 汇总原生插件状态页所需的实时快照。
type ViewState struct {
	AgentDir            string
	CredentialsPath     string
	Gateway             GatewaySnapshot
	CredentialsErr      string
	InstructionsPresent bool
	InstructionsBytes   int
	SkillsCount         int
	MCPCount            int
	MCPStatus           mcpSyncStatus
	MCPErr              string
}

// BuildSettingsDocument 按当前语言与运行态快照生成 native_settings 声明式 UI 文档。
func BuildSettingsDocument(locale string, state ViewState) uischema.Document {
	m := messagesFor(locale)

	gwVal := m.statusDisconnected
	gwTone := uischema.ToneNeutral
	if state.Gateway.Connected {
		if state.Gateway.Enabled {
			gwVal = m.statusConnected
			gwTone = uischema.ToneSuccess
		} else {
			gwVal = m.statusPaused
			gwTone = uischema.ToneWarning
		}
	}

	mcpVal := m.mcpStatusNotConfigured
	mcpTone := uischema.ToneNeutral
	switch state.MCPStatus {
	case mcpSyncAuthDenied:
		mcpVal = m.mcpStatusNeedAuth
		mcpTone = uischema.ToneWarning
	case mcpSyncError:
		mcpVal = m.mcpStatusError
		mcpTone = uischema.ToneDanger
	case mcpSyncOK:
		mcpVal = m.mcpSyncedText(state.MCPCount)
		if state.MCPCount > 0 {
			mcpTone = uischema.ToneSuccess
		}
	}

	nodes := []uischema.Node{
		{
			Kind:  uischema.NodeKV,
			Key:   m.statusLabel,
			Value: gwVal,
			Tone:  gwTone,
		},
		{
			Kind:  uischema.NodeKV,
			Key:   m.modelsCountLabel,
			Value: fmt.Sprintf("%d", state.Gateway.ModelCount),
			Mono:  true,
		},
		{
			Kind:  uischema.NodeKV,
			Key:   m.mcpStatusLabel,
			Value: mcpVal,
			Tone:  mcpTone,
		},
	}

	if strings.TrimSpace(state.CredentialsErr) != "" {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Tone:  uischema.ToneDanger,
			Title: m.credErrTitle,
			Text:  state.CredentialsErr,
		})
	} else if !state.Gateway.Connected {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Tone:  uischema.ToneInfo,
			Title: m.setupHintTitle,
			Text:  m.setupHintDetail,
		})
	}

	if state.MCPStatus == mcpSyncAuthDenied && state.MCPCount > 0 {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Tone:  uischema.ToneWarning,
			Title: m.mcpAuthTitle,
			Text:  m.mcpAuthDetail,
		})
	} else if strings.TrimSpace(state.MCPErr) != "" {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeCallout,
			Tone:  uischema.ToneDanger,
			Title: m.mcpErrTitle,
			Text:  state.MCPErr,
		})
	}

	nodes = append(nodes,
		uischema.Node{
			Kind:  uischema.NodeRow,
			Align: "start",
			Children: []uischema.Node{
				{
					Kind:  uischema.NodeButton,
					ID:    "copy_agent_dir",
					Label: m.copyPathBtn,
					Style: uischema.StylePrimary,
				},
				{
					Kind:  uischema.NodeButton,
					ID:    "reload",
					Label: m.reloadBtn,
					Style: uischema.StyleSecondary,
				},
			},
		},
		uischema.Node{
			Kind:  uischema.NodeDivider,
			Label: m.sectionSetup,
		},
		uischema.Node{
			Kind:  uischema.NodeKV,
			Key:   m.agentDirLabel,
			Value: state.AgentDir,
			Mono:  true,
		},
		uischema.Node{
			Kind:  uischema.NodeKV,
			Key:   m.credentialsLabel,
			Value: state.CredentialsPath,
			Mono:  true,
		},
		uischema.Node{
			Kind:  uischema.NodeText,
			Text:  m.readOnlyHint,
			Muted: true,
		},
		uischema.Node{
			Kind:  uischema.NodeDivider,
			Label: m.sectionResources,
		},
		uischema.Node{
			Kind:  uischema.NodeKV,
			Key:   m.defaultModelLabel,
			Value: defaultModelDisplay(state.Gateway.DefaultModel, m.defaultModelNone),
			Mono:  state.Gateway.DefaultModel != "",
		},
		uischema.Node{
			Kind:  uischema.NodeKV,
			Key:   m.instructionsLabel,
			Value: instructionsDisplay(state.InstructionsPresent, m),
		},
		uischema.Node{
			Kind:  uischema.NodeKV,
			Key:   m.skillsLabel,
			Value: m.countText(state.SkillsCount),
			Mono:  true,
		},
		uischema.Node{
			Kind:  uischema.NodeKV,
			Key:   m.mcpServersLabel,
			Value: m.countText(state.MCPCount),
			Mono:  true,
		},
	)

	return uischema.Document{
		SchemaVersion: uischema.SchemaVersion,
		Slot:          uischema.SlotNativeSettings,
		ID:            SettingsSurfaceID,
		Title:         m.docTitle,
		Subtitle:      m.docSubtitle,
		Nodes:         nodes,
	}
}

func defaultModelDisplay(modelID, fallback string) string {
	if strings.TrimSpace(modelID) == "" {
		return fallback
	}
	return modelID
}

func instructionsDisplay(loaded bool, m messages) string {
	if loaded {
		return m.instructionsLoaded
	}
	return m.instructionsEmpty
}
