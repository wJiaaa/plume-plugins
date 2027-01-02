// ui.go 构建 com.plumeai.voice 的三个原生轻槽位文档：
// 1. reply_action（喇叭/暂停原位按消息切换）；
// 2. composer_item（输入框右下角麦克风 / 红圆 3 柱声波 / 转圈「正在完成...」胶囊）；
// 3. native_settings（顶部一键云端/本地快速预设 + 全用户可自定义 TTS/STT 参数、加密密钥与试听按钮）。
package voice

import (
	"strings"

	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	slotIDSettings     = "voice-settings"
	slotIDReplyAction  = "voice-tts"
	slotIDComposerItem = "voice-input"
)

// BuildReplyActionDocument 构建回复底栏朗读/暂停/继续切换图标文档（含可选实时跟读高亮与可拖拽锚点）。
func BuildReplyActionDocument(locale, activeTarget string, phase ttsPhase, highlight *uischema.ReplyHighlightSpec) uischema.Document {
	m := messagesFor(locale)
	ra := &uischema.ReplyActionSpec{
		ActiveIcon:            "pause-outline",
		ActiveTooltip:         m.pauseReadTip,
		KeepVisibleWhenActive: true,
	}
	target := strings.TrimSpace(activeTarget)
	switch {
	case phase == ttsPlaying && target != "":
		ra.ActiveTarget = target
		ra.Highlight = highlight.Clone()
	case phase == ttsPaused && target != "":
		// 暂停态恢复为默认喇叭图标且底栏不强制常驻，悬停该条消息喇叭时显示「继续朗读 / Resume」，点击从精确断点无缝续播；
		// 同时保留柔和暂停态高亮与可拖拽跳转能力。
		ra.ActiveTarget = target
		ra.ActiveIcon = "volume-2"
		ra.ActiveTooltip = m.resumeReadTip
		ra.KeepVisibleWhenActive = false
		ra.Highlight = highlight.Clone()
	}
	return uischema.Document{
		SchemaVersion: uischema.SchemaVersion,
		Slot:          uischema.SlotReplyAction,
		ID:            slotIDReplyAction,
		Icon:          "volume-2",
		Tooltip:       m.readAloudTip,
		ReplyAction:   ra,
	}
}

// BuildComposerItemDocument 构建输入框右下角发送键左侧的语音输入控件文档。
func BuildComposerItemDocument(locale string, cfg Config, phase sttPhase, level float64) uischema.Document {
	m := messagesFor(locale)
	hint := formatShortcutDisplay(cfg.Shortcut)
	tip := m.voiceInputTip
	if hint != "" {
		tip = tip + " " + hint
	}
	ctl := &uischema.ComposerControlSpec{
		Placement: uischema.ComposerPlacementTrailing,
		Mode:      uischema.ComposerModeIcon,
		Shortcut:  cfg.Shortcut,
	}
	disabled := false
	switch phase {
	case sttStarting:
		ctl.Mode = uischema.ComposerModeSpinner
		tip = m.voiceInputTip
		disabled = true
	case sttRecording:
		ctl.Mode = uischema.ComposerModeMeterCircle
		ctl.Tone = uischema.ToneDanger
		ctl.Level = level
		tip = m.stopVoiceTip
		if hint != "" {
			tip = tip + " " + hint
		}
	case sttFinalizing:
		ctl.Mode = uischema.ComposerModeSpinner
		ctl.StatusHint = m.finalizingHint
		tip = m.finalizingTip
		disabled = true
	}
	return uischema.Document{
		SchemaVersion:   uischema.SchemaVersion,
		Slot:            uischema.SlotComposerItem,
		ID:              slotIDComposerItem,
		Icon:            "mic",
		Tooltip:         tip,
		Disabled:        disabled,
		ComposerControl: ctl,
	}
}

type settingsBanner struct {
	text string
	tone uischema.Tone
}

// BuildSettingsDocument 构建「设置 › 插件 › 语音」原生声明式配置表单，支持一键云端/本地快速预设与全量自定义参数。
func BuildSettingsDocument(locale string, cfg Config, banner settingsBanner, selectedPreset ...string) uischema.Document {
	m := messagesFor(locale)
	ttsKeyPH := m.ttsKeyPlaceholder
	if cfg.TTSAPIKeySealed != "" {
		ttsKeyPH = m.keySavedMask
	}
	sttKeyPH := m.sttKeyPlaceholder
	if cfg.STTAPIKeySealed != "" {
		sttKeyPH = m.keySavedMask
	}
	refineKeyPH := m.refineKeyPH
	if cfg.RefineAPIKeySealed != "" {
		refineKeyPH = m.keySavedMask
	}

	presetVal := ""
	if len(selectedPreset) > 0 {
		presetVal = strings.TrimSpace(selectedPreset[0])
	}
	if presetVal == "" {
		presetVal = inferQuickPreset(cfg)
	}
	presetOpts := []uischema.Option{
		{ID: PresetOpenAI, Label: m.presetOpenAI},
		{ID: PresetSiliconFlow, Label: m.presetSiliconFlow},
		{ID: PresetGroqOpenAI, Label: m.presetGroqOpenAI},
		{ID: PresetLocalGPU, Label: m.presetLocalGPU},
	}

	formatVal := cfg.TTSFormat
	if formatVal == "" {
		formatVal = TTSFormatAuto
	}
	formatOpts := []uischema.Option{
		{ID: TTSFormatAuto, Label: m.ttsFormatAuto},
		{ID: TTSFormatPCM, Label: m.ttsFormatPCM},
		{ID: TTSFormatWAV, Label: m.ttsFormatWAV},
	}

	sampleRateVal := sampleRateToOptionID(cfg.TTSSampleRate)
	sampleRateOpts := []uischema.Option{
		{ID: "sr_auto", Label: m.ttsSampleRateAuto},
		{ID: "sr_24000", Label: "24 kHz (OpenAI / Cloud)"},
		{ID: "sr_48000", Label: "48 kHz (VoxCPM2 HD)"},
		{ID: "sr_44100", Label: "44.1 kHz"},
		{ID: "sr_32000", Label: "32 kHz"},
		{ID: "sr_16000", Label: "16 kHz"},
	}

	speedStr := speedToOptionID(cfg.TTSSpeed)
	speedOpts := []uischema.Option{
		{ID: "speed_075", Label: "0.75x"},
		{ID: "speed_090", Label: "0.9x"},
		{ID: "speed_100", Label: "1.0x"},
		{ID: "speed_115", Label: "1.15x"},
		{ID: "speed_125", Label: "1.25x"},
		{ID: "speed_150", Label: "1.5x"},
	}

	nodes := make([]uischema.Node, 0, 12)
	if strings.TrimSpace(banner.text) != "" {
		nodes = append(nodes, uischema.Node{
			Kind: uischema.NodeCallout,
			Text: strings.TrimSpace(banner.text),
			Tone: banner.tone,
		})
	}

	nodes = append(nodes,
		uischema.Node{
			Kind: uischema.NodeStack,
			Children: []uischema.Node{
				{Kind: uischema.NodeText, Text: m.presetSection},
				{
					Kind:    uischema.NodeSelect,
					ID:      "quick_preset",
					Label:   m.presetLabel,
					Value:   presetVal,
					Options: presetOpts,
				},
				{
					Kind:  uischema.NodeText,
					Text:  m.presetHint,
					Muted: true,
				},
				{
					Kind: uischema.NodeRow,
					Children: []uischema.Node{
						{
							Kind:  uischema.NodeButton,
							ID:    "apply_preset",
							Label: m.presetApplyButton,
							Icon:  "sparkles",
							Style: uischema.StyleSecondary,
						},
					},
				},
			},
		},
		uischema.Node{Kind: uischema.NodeDivider},
		uischema.Node{
			Kind: uischema.NodeStack,
			Children: []uischema.Node{
				{Kind: uischema.NodeText, Text: m.ttsSection},
				{
					Kind:        uischema.NodeInput,
					ID:          "tts_base_url",
					Label:       m.ttsURL,
					Placeholder: m.ttsURLHint,
					Value:       cfg.TTSBaseURL,
				},
				{
					Kind:        uischema.NodeInput,
					ID:          "tts_api_key",
					Label:       m.ttsKey,
					Placeholder: ttsKeyPH,
					Secret:      true,
				},
				{
					Kind:        uischema.NodeInput,
					ID:          "tts_model",
					Label:       m.ttsModel,
					Placeholder: "gpt-4o-mini-tts / voxcpm2",
					Value:       cfg.TTSModel,
				},
				{
					Kind:        uischema.NodeInput,
					ID:          "tts_voice",
					Label:       m.ttsVoice,
					Placeholder: "alloy / plume-male",
					Value:       cfg.TTSVoice,
				},
				{
					Kind:    uischema.NodeSelect,
					ID:      "tts_format",
					Label:   m.ttsFormat,
					Value:   formatVal,
					Options: formatOpts,
				},
				{
					Kind:    uischema.NodeSelect,
					ID:      "tts_sample_rate",
					Label:   m.ttsSampleRate,
					Value:   sampleRateVal,
					Options: sampleRateOpts,
				},
				{
					Kind:    uischema.NodeSelect,
					ID:      "tts_speed",
					Label:   m.ttsSpeed,
					Value:   speedStr,
					Options: speedOpts,
				},
				{
					Kind:    uischema.NodeToggle,
					ID:      "speak_summary",
					Label:   m.speakSummaryLabel,
					Tooltip: m.speakSummaryDesc,
					Value:   cfg.SpeakSummaryEnabled,
				},
				{
					Kind:  uischema.NodeText,
					Text:  m.speakSummaryDesc,
					Muted: true,
				},
			},
		},
		uischema.Node{Kind: uischema.NodeDivider},
		uischema.Node{
			Kind: uischema.NodeStack,
			Children: []uischema.Node{
				{Kind: uischema.NodeText, Text: m.sttSection},
				{
					Kind:  uischema.NodeSelect,
					ID:    "stt_mode",
					Label: m.sttMode,
					Value: cfg.STTMode,
					Options: []uischema.Option{
						{ID: STTModeWebSocket, Label: m.sttModeWS},
						{ID: STTModeOpenAIHTTP, Label: m.sttModeHTTP},
					},
				},
				{
					Kind:        uischema.NodeInput,
					ID:          "stt_base_url",
					Label:       m.sttURL,
					Placeholder: m.sttURLHint,
					Value:       cfg.STTBaseURL,
				},
				{
					Kind:        uischema.NodeInput,
					ID:          "stt_api_key",
					Label:       m.sttKey,
					Placeholder: sttKeyPH,
					Secret:      true,
				},
				{
					Kind:        uischema.NodeInput,
					ID:          "stt_model",
					Label:       m.sttModel,
					Placeholder: "gpt-4o-mini-transcribe / qwen3-asr-1.7b",
					Value:       cfg.STTModel,
				},
				{
					Kind:        uischema.NodeInput,
					ID:          "stt_language",
					Label:       m.sttLang,
					Placeholder: m.sttLangAuto,
					Value:       cfg.STTLanguage,
				},
				{
					Kind:    uischema.NodeToggle,
					ID:      "smart_refine",
					Label:   m.smartRefineLabel,
					Tooltip: m.smartRefineDesc,
					Value:   cfg.SmartRefineEnabled,
				},
				{
					Kind:  uischema.NodeText,
					Text:  m.smartRefineDesc,
					Muted: true,
				},
				{
					Kind:        uischema.NodeInput,
					ID:          "refine_base_url",
					Label:       m.refineURL,
					Placeholder: m.refineURLHint,
					Value:       cfg.RefineBaseURL,
				},
				{
					Kind:        uischema.NodeInput,
					ID:          "refine_model",
					Label:       m.refineModel,
					Placeholder: "gpt-4o-mini / Qwen/Qwen2.5-7B-Instruct",
					Value:       cfg.RefineModel,
				},
				{
					Kind:        uischema.NodeInput,
					ID:          "refine_api_key",
					Label:       m.refineKey,
					Placeholder: refineKeyPH,
					Secret:      true,
				},
				{
					Kind:        uischema.NodeInput,
					ID:          "shortcut",
					Label:       m.shortcutLabel,
					Placeholder: DefaultShortcut,
					Value:       cfg.Shortcut,
				},
			},
		},
		uischema.Node{
			Kind: uischema.NodeRow,
			Children: []uischema.Node{
				{
					Kind:  uischema.NodeButton,
					ID:    "save_settings",
					Label: m.saveButton,
					Icon:  "check",
					Style: uischema.StylePrimary,
				},
				{
					Kind:  uischema.NodeButton,
					ID:    "preview_tts",
					Label: m.testTTSButton,
					Icon:  "volume-2",
					Style: uischema.StyleSecondary,
				},
				{
					Kind:  uischema.NodeButton,
					ID:    "reset_settings",
					Label: m.resetButton,
					Icon:  "rotate-ccw",
					Style: uischema.StyleGhost,
				},
			},
		},
	)

	return uischema.Document{
		SchemaVersion: uischema.SchemaVersion,
		Slot:          uischema.SlotNativeSettings,
		ID:            slotIDSettings,
		Title:         m.settingsTitle,
		Subtitle:      m.settingsSubtitle,
		Icon:          "volume-2",
		Nodes:         nodes,
	}
}
