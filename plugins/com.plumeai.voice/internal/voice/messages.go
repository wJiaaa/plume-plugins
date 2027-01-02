// messages.go 维护 com.plumeai.voice 的中英双语界面词表，集中承载设置页、快速预设、
// 朗读高亮徽章与错误提示文案，确保生产代码零硬编码界面中文。
package voice

import (
	"fmt"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

type uiMessages struct {
	settingsTitle      string
	settingsSubtitle   string
	presetSection      string
	presetLabel        string
	presetHint         string
	presetApplyButton  string
	presetOpenAI       string
	presetSiliconFlow  string
	presetGroqOpenAI   string
	presetLocalGPU     string
	presetAppliedCloud string
	presetAppliedLocal string
	ttsSection         string
	ttsURL             string
	ttsURLHint         string
	ttsKey             string
	ttsKeyPlaceholder  string
	ttsModel           string
	ttsVoice           string
	ttsFormat          string
	ttsFormatAuto      string
	ttsFormatPCM       string
	ttsFormatWAV       string
	ttsSampleRate      string
	ttsSampleRateAuto  string
	ttsSpeed           string
	speakSummaryLabel  string
	speakSummaryDesc   string
	testTTSButton      string
	sttSection         string
	sttMode            string
	sttModeWS          string
	sttModeHTTP        string
	sttURL             string
	sttURLHint         string
	sttKey             string
	sttKeyPlaceholder  string
	sttModel           string
	sttLang            string
	sttLangAuto        string
	smartRefineLabel   string
	smartRefineDesc    string
	refineURL          string
	refineURLHint      string
	refineModel        string
	refineKey          string
	refineKeyPH        string
	shortcutLabel      string
	saveButton         string
	resetButton        string
	savedNotice        string
	resetNotice        string
	sampleText         string
	readAloudTip       string
	pauseReadTip       string
	resumeReadTip      string
	dragHighlightTip   string
	summaryTableBadge  string
	summaryCodeBadge   string
	summaryChartBadge  string
	summaryCardBadge   string
	summaryImageBadge  string
	summaryMathBadge   string
	pausedTableBadge   string
	pausedCodeBadge    string
	pausedChartBadge   string
	pausedCardBadge    string
	pausedImageBadge   string
	pausedMathBadge    string
	voiceInputTip      string
	stopVoiceTip       string
	finalizingHint     string
	finalizingTip      string
	errNeedTTSURL      string
	errNeedSTTURL      string
	errInvalidShortcut string
	errNoReplyText     string
	errTTSFailed       string
	errSTTFailed       string
	errMicFailed       string
	keySavedMask       string
}

func (m uiMessages) presetLabelByID(id string) string {
	switch id {
	case PresetOpenAI:
		return m.presetOpenAI
	case PresetSiliconFlow:
		return m.presetSiliconFlow
	case PresetGroqOpenAI:
		return m.presetGroqOpenAI
	case PresetLocalGPU:
		return m.presetLocalGPU
	default:
		return id
	}
}

func (m uiMessages) presetAppliedNotice(presetID string) string {
	label := m.presetLabelByID(presetID)
	if presetID == PresetLocalGPU {
		return fmt.Sprintf(m.presetAppliedLocal, label)
	}
	return fmt.Sprintf(m.presetAppliedCloud, label)
}

func messagesFor(locale string) uiMessages {
	if pluginapi.NormalizeLocale(locale) == pluginapi.LocaleEn {
		return uiMessages{
			settingsTitle:      "Voice",
			settingsSubtitle:   "Streaming read-aloud, flashcard pronunciation, and live speech-to-text for cloud APIs or self-hosted GPU servers.",
			presetSection:      "Quick Preset",
			presetLabel:        "Provider Preset",
			presetHint:         "Auto-fills recommended URLs, models, audio format, and refine settings without overwriting your saved API keys.",
			presetApplyButton:  "Apply Preset",
			presetOpenAI:       "Cloud · OpenAI",
			presetSiliconFlow:  "Cloud · SiliconFlow (China Direct)",
			presetGroqOpenAI:   "Cloud · Groq Fast STT + OpenAI TTS",
			presetLocalGPU:     "Local / Self-Hosted GPU Server",
			presetAppliedCloud: "Applied preset \"%s\". Enter your API key(s) and click Save or Preview Voice to start.",
			presetAppliedLocal: "Applied preset \"%s\". Start your local GPU voice server and click Preview Voice to test.",
			ttsSection:         "Read Aloud & Flashcards (TTS)",
			ttsURL:             "TTS Server URL",
			ttsURLHint:         "OpenAI-compatible /v1/audio/speech URL, e.g. https://api.openai.com/v1 or http://127.0.0.1:8091",
			ttsKey:             "TTS API Key (Optional for local)",
			ttsKeyPlaceholder:  "Leave blank to keep existing key",
			ttsModel:           "TTS Model",
			ttsVoice:           "Voice",
			ttsFormat:          "Audio Response Format",
			ttsFormatAuto:      "Auto (Recommended — PCM for OpenAI/local, WAV for other cloud APIs)",
			ttsFormatPCM:       "Raw PCM (Lowest latency streaming)",
			ttsFormatWAV:       "Standard WAV (Auto-detect exact sample rate)",
			ttsSampleRate:      "PCM Sample Rate",
			ttsSampleRateAuto:  "Auto detect (WAV header / response header / 24 kHz cloud default)",
			ttsSpeed:           "Playback Speed",
			speakSummaryLabel:  "Auto-summarize code, tables & images for speech",
			speakSummaryDesc:   "Instruct the model to attach hidden spoken summaries for non-prose blocks; hidden in chat, spoken aloud on playback.",
			testTTSButton:      "Preview Voice",
			sttSection:         "Voice to Text (STT)",
			sttMode:            "Recognition Mode",
			sttModeWS:          "Streaming WebSocket (Live draft, auto-falls back to HTTP on cloud APIs)",
			sttModeHTTP:        "OpenAI-compatible HTTP Upload (Recommended for Cloud APIs)",
			sttURL:             "STT Server URL",
			sttURLHint:         "Cloud /v1 base URL (e.g. https://api.openai.com/v1) or self-hosted WebSocket URL",
			sttKey:             "STT API Key (Optional for local)",
			sttKeyPlaceholder:  "Leave blank to keep existing key",
			sttModel:           "STT Model",
			sttLang:            "Language / Dialect",
			sttLangAuto:        "Auto detect (Multilingual & Dialects)",
			smartRefineLabel:   "Smart cleanup & context-aware correction on stop",
			smartRefineDesc:    "Automatically removes counting tests, fillers, laughter, self-corrections, and fixes homophone technical terms.",
			refineURL:          "Optional Refine LLM URL",
			refineURLHint:      "Leave blank for built-in self-hosted refine, or set any OpenAI-compatible /v1/chat/completions URL",
			refineModel:        "Refine Model (Optional)",
			refineKey:          "Refine API Key (Optional)",
			refineKeyPH:        "Leave blank to keep existing key",
			shortcutLabel:      "Voice Input Shortcut",
			saveButton:         "Save Settings",
			resetButton:        "Reset Defaults",
			savedNotice:        "Voice settings saved",
			resetNotice:        "Reset to default voice settings",
			sampleText:         "Hello, this is Plume Voice. I can read replies aloud naturally and pronounce English words like undermine clearly.",
			readAloudTip:       "Read aloud",
			pauseReadTip:       "Pause reading",
			resumeReadTip:      "Resume",
			dragHighlightTip:   "Drag to jump playback",
			summaryTableBadge:  "Summarizing table",
			summaryCodeBadge:   "Summarizing code",
			summaryChartBadge:  "Summarizing chart",
			summaryCardBadge:   "Summarizing card",
			summaryImageBadge:  "Summarizing image",
			summaryMathBadge:   "Summarizing formula",
			pausedTableBadge:   "Paused · Table summary",
			pausedCodeBadge:    "Paused · Code summary",
			pausedChartBadge:   "Paused · Chart summary",
			pausedCardBadge:    "Paused · Card summary",
			pausedImageBadge:   "Paused · Image summary",
			pausedMathBadge:    "Paused · Formula summary",
			voiceInputTip:      "Record audio",
			stopVoiceTip:       "Stop recording",
			finalizingHint:     "Finalizing...",
			finalizingTip:      "Finalizing...",
			errNeedTTSURL:      "Please configure TTS Server URL in Settings › Plugins › Voice first",
			errNeedSTTURL:      "Please configure STT Server URL in Settings › Plugins › Voice first",
			errInvalidShortcut: "Invalid or reserved shortcut (use e.g. Ctrl+M or Alt+M)",
			errNoReplyText:     "No readable text found in this reply",
			errTTSFailed:       "Read aloud failed",
			errSTTFailed:       "Voice recognition failed",
			errMicFailed:       "Unable to access microphone",
			keySavedMask:       "Saved (encrypted) — leave blank to keep",
		}
	}
	return uiMessages{
		settingsTitle:      "语音",
		settingsSubtitle:   "AI 回复流式自然朗读、单词卡单词/例句极速发音与实时语音转文字，开箱支持云端 API 与本地 GPU 自部署。",
		presetSection:      "快速配置预设",
		presetLabel:        "选择服务方案",
		presetHint:         "一键填入推荐地址、模型、音频格式与精修配置；绝不覆盖您已保存的加密 API Key。",
		presetApplyButton:  "应用预设",
		presetOpenAI:       "云端 · OpenAI",
		presetSiliconFlow:  "云端 · 硅基流动（国内直连）",
		presetGroqOpenAI:   "云端 · Groq 极速识别 + OpenAI 朗读",
		presetLocalGPU:     "本地 / 私有 GPU 服务器",
		presetAppliedCloud: "已应用「%s」预设，填写对应 API Key 后点「保存配置」或「试听音色」即可使用。",
		presetAppliedLocal: "已应用「%s」预设，启动本地语音服务后可直接点「试听音色」体验。",
		ttsSection:         "朗读与单词卡发音（TTS）",
		ttsURL:             "TTS 服务地址",
		ttsURLHint:         "OpenAI 兼容 /v1/audio/speech 地址，如 https://api.openai.com/v1 或 http://127.0.0.1:8091",
		ttsKey:             "TTS API Key（本地服务可留空）",
		ttsKeyPlaceholder:  "留空表示不修改或无需密钥",
		ttsModel:           "TTS 模型",
		ttsVoice:           "朗读音色",
		ttsFormat:          "音频响应格式",
		ttsFormatAuto:      "自动推荐（OpenAI/本地走低延迟 PCM，其余云端自动走 WAV 防变声）",
		ttsFormatPCM:       "原始 PCM（超低首包延迟）",
		ttsFormatWAV:       "标准 WAV（自动解析精确采样率，兼容性最佳）",
		ttsSampleRate:      "PCM 采样率",
		ttsSampleRateAuto:  "自动识别（WAV 头 / 响应头 / 云端默认 24 kHz）",
		ttsSpeed:           "朗读语速",
		speakSummaryLabel:  "自动为图片、图表、表格与代码生成隐藏口播概括",
		speakSummaryDesc:   "启用后模型会为不可读的图表、表格、代码与卡片附带口语概括；聊天界面全程隐藏，仅在点击朗读时自然念出。",
		testTTSButton:      "试听音色",
		sttSection:         "语音转文字设置（STT）",
		sttMode:            "识别模式",
		sttModeWS:          "实时流式 WebSocket（本地推荐；云端不支持时自动降级 HTTP）",
		sttModeHTTP:        "OpenAI 兼容 HTTP 上传（云端 API 推荐）",
		sttURL:             "STT 服务地址",
		sttURLHint:         "云端兼容地址（如 https://api.openai.com/v1）或自建流式服务地址",
		sttKey:             "STT API Key（本地服务可留空）",
		sttKeyPlaceholder:  "留空表示不修改或无需密钥",
		sttModel:           "STT 模型",
		sttLang:            "识别语言 / 方言",
		sttLangAuto:        "自动检测（多语言与各地方言）",
		smartRefineLabel:   "停录时智能整理与上下文纠错",
		smartRefineDesc:    "停录后自动过滤试音数数、口癖、笑声与中途自纠，并结合当前会话热词纠正技术术语与字母拼写。",
		refineURL:          "外置语义精修服务地址（可选）",
		refineURLHint:      "本地自建可留空走内置精修；云端识别可填 OpenAI / 硅基流动 / DeepSeek / 百炼兼容地址",
		refineModel:        "精修模型名（可选）",
		refineKey:          "精修服务 API Key（可选）",
		refineKeyPH:        "留空表示不修改或无需密钥",
		shortcutLabel:      "录制音频快捷键",
		saveButton:         "保存配置",
		resetButton:        "恢复默认",
		savedNotice:        "语音配置已保存",
		resetNotice:        "已恢复默认语音配置",
		sampleText:         "你好，我是你的 Plume 语音助手。点击回复下方的喇叭就能流畅收听，代码、表格和图片也会自然概括给你听。",
		readAloudTip:       "朗读回复",
		pauseReadTip:       "暂停朗读",
		resumeReadTip:      "继续朗读",
		dragHighlightTip:   "拖动可跳转到任意位置朗读",
		summaryTableBadge:  "正在概括表格",
		summaryCodeBadge:   "正在概括代码",
		summaryChartBadge:  "正在概括图表",
		summaryCardBadge:   "正在概括卡片",
		summaryImageBadge:  "正在概括图片",
		summaryMathBadge:   "正在概括公式",
		pausedTableBadge:   "已暂停 · 表格概括",
		pausedCodeBadge:    "已暂停 · 代码概括",
		pausedChartBadge:   "已暂停 · 图表概括",
		pausedCardBadge:    "已暂停 · 卡片概括",
		pausedImageBadge:   "已暂停 · 图片概括",
		pausedMathBadge:    "已暂停 · 公式概括",
		voiceInputTip:      "录制音频",
		stopVoiceTip:       "停止录音",
		finalizingHint:     "正在完成...",
		finalizingTip:      "正在完成...",
		errNeedTTSURL:      "请先在「设置 › 插件 › 语音」中填写 TTS 服务地址",
		errNeedSTTURL:      "请先在「设置 › 插件 › 语音」中填写 STT 服务地址",
		errInvalidShortcut: "快捷键格式无效或与系统快捷键冲突（例如 Ctrl+M、Alt+M）",
		errNoReplyText:     "该条回复没有可朗读的文字内容",
		errTTSFailed:       "朗读失败",
		errSTTFailed:       "语音识别失败",
		errMicFailed:       "无法打开麦克风",
		keySavedMask:       "已加密保存，留空保持不变",
	}
}
