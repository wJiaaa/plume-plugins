// config.go 管理 com.plumeai.voice 的用户可配置语音参数、云端/本地快速预设、
// 端点协议智能适配与加密密钥持久化（secrets.seal/unseal）。
package voice

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"runtime"
	"strconv"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	settingsConfigKey = "voice.config"

	// DefaultShortcut 是输入框语音转文字的默认应用内快捷键（macOS 显示为 ⌃M）。
	DefaultShortcut = "Ctrl+M"
	// STTModeWebSocket 表示基于 WebSocket 二进制 PCM16 帧的实时边说边出字模式。
	STTModeWebSocket = "ws"
	// STTModeOpenAIHTTP 表示基于 OpenAI 兼容 /v1/audio/transcriptions 的停麦上传识别模式。
	STTModeOpenAIHTTP = "http"

	// TTSFormatAuto 自动按服务端特征选择最稳妥的音频响应格式（OpenAI/本地走 pcm，其他云端走 wav）。
	TTSFormatAuto = "auto"
	// TTSFormatPCM 强制请求原始 16-bit 小端 PCM 字节流以换取最低首包延迟。
	TTSFormatPCM = "pcm"
	// TTSFormatWAV 请求标准 RIFF WAV 音频流并由客户端自动解析精确采样率与声道数。
	TTSFormatWAV = "wav"

	// PresetOpenAI 等常量定义设置页顶部一键「快速配置预设」标识符。
	PresetOpenAI      = "preset_openai"
	PresetSiliconFlow = "preset_siliconflow"
	PresetGroqOpenAI  = "preset_groq_openai"
	PresetLocalGPU    = "preset_local_gpu"

	defaultTTSSampleRate = 48000
	cloudTTSSampleRate   = 24000
	defaultSTTSampleRate = 16000
)

// Config 保存用户可在插件设置页自由配置的全部 TTS 与 STT 连接及交互参数。
// API Key 仅保存经宿主 secrets.seal 加密后的密文，严禁明文落盘。
type Config struct {
	TTSBaseURL          string  `json:"ttsBaseUrl"`
	TTSModel            string  `json:"ttsModel"`
	TTSVoice            string  `json:"ttsVoice"`
	TTSFormat           string  `json:"ttsFormat,omitempty"`
	TTSSampleRate       int     `json:"ttsSampleRate,omitempty"`
	TTSSpeed            float64 `json:"ttsSpeed"`
	TTSAPIKeySealed     string  `json:"ttsApiKeySealed,omitempty"`
	SpeakSummaryEnabled bool    `json:"speakSummaryEnabled"`

	STTMode            string `json:"sttMode"`
	STTBaseURL         string `json:"sttBaseUrl"`
	STTModel           string `json:"sttModel"`
	STTLanguage        string `json:"sttLanguage"`
	STTAPIKeySealed    string `json:"sttApiKeySealed,omitempty"`
	SmartRefineEnabled bool   `json:"smartRefineEnabled"`
	RefineBaseURL      string `json:"refineBaseUrl,omitempty"`
	RefineModel        string `json:"refineModel,omitempty"`
	RefineAPIKeySealed string `json:"refineApiKeySealed,omitempty"`
	Shortcut           string `json:"shortcut"`
}

// DefaultConfig 返回开箱即用且不硬编码任何私有地址的默认语音配置。
func DefaultConfig() Config {
	return Config{
		TTSBaseURL:          "",
		TTSModel:            "voxcpm2",
		TTSVoice:            "plume-male",
		TTSFormat:           TTSFormatAuto,
		TTSSampleRate:       0,
		TTSSpeed:            1.0,
		SpeakSummaryEnabled: true,
		STTMode:             STTModeWebSocket,
		STTBaseURL:          "",
		STTModel:            "qwen3-asr-1.7b",
		STTLanguage:         "",
		SmartRefineEnabled:  true,
		RefineBaseURL:       "",
		RefineModel:         "",
		Shortcut:            DefaultShortcut,
	}
}

func (c Config) normalized() Config {
	out := c
	out.TTSBaseURL = strings.TrimRight(strings.TrimSpace(out.TTSBaseURL), "/")
	out.TTSModel = strings.TrimSpace(out.TTSModel)
	if out.TTSModel == "" {
		out.TTSModel = "voxcpm2"
	}
	out.TTSVoice = strings.TrimSpace(out.TTSVoice)
	if out.TTSVoice == "" {
		out.TTSVoice = "plume-male"
	}
	out.TTSFormat = strings.ToLower(strings.TrimSpace(out.TTSFormat))
	if out.TTSFormat != TTSFormatAuto && out.TTSFormat != TTSFormatPCM && out.TTSFormat != TTSFormatWAV {
		out.TTSFormat = TTSFormatAuto
	}
	if out.TTSSampleRate != 0 && (out.TTSSampleRate < pluginapi.MinAudioSampleRate || out.TTSSampleRate > pluginapi.MaxAudioSampleRate) {
		out.TTSSampleRate = 0
	}
	if out.TTSSpeed < 0.5 || out.TTSSpeed > 2.0 {
		out.TTSSpeed = 1.0
	}
	out.STTMode = strings.ToLower(strings.TrimSpace(out.STTMode))
	if out.STTMode != STTModeWebSocket && out.STTMode != STTModeOpenAIHTTP {
		out.STTMode = STTModeWebSocket
	}
	out.STTBaseURL = strings.TrimRight(strings.TrimSpace(out.STTBaseURL), "/")
	out.STTModel = strings.TrimSpace(out.STTModel)
	if out.STTModel == "" {
		out.STTModel = "qwen3-asr-1.7b"
	}
	out.STTLanguage = strings.TrimSpace(out.STTLanguage)
	out.RefineBaseURL = strings.TrimRight(strings.TrimSpace(out.RefineBaseURL), "/")
	out.RefineModel = strings.TrimSpace(out.RefineModel)
	out.Shortcut = strings.TrimSpace(out.Shortcut)
	if out.Shortcut == "" {
		out.Shortcut = DefaultShortcut
	} else if parsed, err := pluginapi.ParsePanelShortcut(out.Shortcut); err == nil {
		out.Shortcut = parsed.String()
	} else {
		out.Shortcut = DefaultShortcut
	}
	return out
}

// ApplyQuickPreset 将指定快速配置预设应用到现有 Config，完整保留已保存加密 API Key 与个人交互偏好。
func ApplyQuickPreset(cur Config, presetID string) (Config, bool) {
	next := cur.normalized()
	switch strings.TrimSpace(presetID) {
	case PresetOpenAI:
		next.TTSBaseURL = "https://api.openai.com/v1"
		next.TTSModel = "gpt-4o-mini-tts"
		next.TTSVoice = "alloy"
		next.TTSFormat = TTSFormatPCM
		next.TTSSampleRate = cloudTTSSampleRate
		next.STTMode = STTModeOpenAIHTTP
		next.STTBaseURL = "https://api.openai.com/v1"
		next.STTModel = "gpt-4o-mini-transcribe"
		next.SmartRefineEnabled = true
		next.RefineBaseURL = "https://api.openai.com/v1"
		next.RefineModel = "gpt-4o-mini"
	case PresetSiliconFlow:
		next.TTSBaseURL = "https://api.siliconflow.cn/v1"
		next.TTSModel = "FunAudioLLM/CosyVoice2-0.5B"
		next.TTSVoice = "FunAudioLLM/CosyVoice2-0.5B:alex"
		next.TTSFormat = TTSFormatWAV
		next.TTSSampleRate = 0
		next.STTMode = STTModeOpenAIHTTP
		next.STTBaseURL = "https://api.siliconflow.cn/v1"
		next.STTModel = "FunAudioLLM/SenseVoiceSmall"
		next.SmartRefineEnabled = true
		next.RefineBaseURL = "https://api.siliconflow.cn/v1"
		next.RefineModel = "Qwen/Qwen2.5-7B-Instruct"
	case PresetGroqOpenAI:
		next.TTSBaseURL = "https://api.openai.com/v1"
		next.TTSModel = "gpt-4o-mini-tts"
		next.TTSVoice = "alloy"
		next.TTSFormat = TTSFormatPCM
		next.TTSSampleRate = cloudTTSSampleRate
		next.STTMode = STTModeOpenAIHTTP
		next.STTBaseURL = "https://api.groq.com/openai/v1"
		next.STTModel = "whisper-large-v3-turbo"
		next.SmartRefineEnabled = true
		next.RefineBaseURL = "https://api.groq.com/openai/v1"
		next.RefineModel = "llama-3.3-70b-versatile"
	case PresetLocalGPU:
		next.TTSBaseURL = "http://127.0.0.1:8091"
		next.TTSModel = "voxcpm2"
		next.TTSVoice = "plume-male"
		next.TTSFormat = TTSFormatPCM
		next.TTSSampleRate = 0
		next.STTMode = STTModeWebSocket
		next.STTBaseURL = "http://127.0.0.1:8092"
		next.STTModel = "qwen3-asr-1.7b"
		next.SmartRefineEnabled = true
		next.RefineBaseURL = ""
		next.RefineModel = ""
	default:
		return cur, false
	}
	return next.normalized(), true
}

func inferQuickPreset(cfg Config) string {
	ttsLow := strings.ToLower(cfg.TTSBaseURL)
	sttLow := strings.ToLower(cfg.STTBaseURL)
	switch {
	case strings.Contains(sttLow, "api.groq.com"):
		return PresetGroqOpenAI
	case strings.Contains(ttsLow, "siliconflow") || strings.Contains(sttLow, "siliconflow"):
		return PresetSiliconFlow
	case strings.Contains(ttsLow, "api.openai.com") || strings.Contains(sttLow, "api.openai.com"):
		return PresetOpenAI
	case strings.Contains(ttsLow, "127.0.0.1") || strings.Contains(ttsLow, "localhost") ||
		strings.Contains(sttLow, "127.0.0.1") || strings.Contains(sttLow, "localhost"):
		return PresetLocalGPU
	default:
		return PresetOpenAI
	}
}

func loadConfig(ctx context.Context, host *pluginsdk.Host) Config {
	cfg := DefaultConfig()
	if host == nil {
		return cfg
	}
	raw, found, err := host.Settings().Get(ctx, settingsConfigKey)
	if err != nil || !found || len(raw) == 0 {
		return cfg
	}
	saved := DefaultConfig()
	if err := json.Unmarshal(raw, &saved); err != nil {
		return cfg
	}
	return saved.normalized()
}

func saveConfig(ctx context.Context, host *pluginsdk.Host, cfg Config) error {
	if host == nil {
		return nil
	}
	return host.Settings().Set(ctx, settingsConfigKey, cfg.normalized())
}

func unsealSecret(ctx context.Context, host *pluginsdk.Host, sealed string) string {
	sealed = strings.TrimSpace(sealed)
	if sealed == "" || host == nil {
		return ""
	}
	plain, err := host.Secrets().Unseal(ctx, sealed)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(plain)
}

func hostFromURL(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(u.Hostname()))
}

// isLocalOrPrivateEndpoint 报告目标 URL 是否指向本机回环或局域网私有地址（自部署 GPU 服务）。
func isLocalOrPrivateEndpoint(rawURL string) bool {
	host := hostFromURL(rawURL)
	if host == "" {
		return false
	}
	if host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

// isCloudHTTPOnlySTTHost 报告域名是否为已知仅提供 OpenAI 兼容 HTTP 转写接口的云端语音厂商。
func isCloudHTTPOnlySTTHost(rawURL string) bool {
	host := hostFromURL(rawURL)
	if host == "" {
		return false
	}
	switch {
	case host == "api.openai.com" || strings.HasSuffix(host, ".openai.com"):
		return true
	case host == "api.siliconflow.cn" || host == "api.siliconflow.com" || strings.HasSuffix(host, ".siliconflow.cn") || strings.HasSuffix(host, ".siliconflow.com"):
		return true
	case host == "api.groq.com" || strings.HasSuffix(host, ".groq.com"):
		return true
	case host == "dashscope.aliyuncs.com" || host == "dashscope-intl.aliyuncs.com":
		return true
	case host == "api.deepinfra.com" || host == "api.together.xyz" || host == "api.fireworks.ai" || host == "open.bigmodel.cn":
		return true
	default:
		return false
	}
}

// isStrictOpenAICloudTTSHost 报告域名是否为标准 OpenAI 兼容云端 TTS（原生 HTTP 流式响应，无需传非标准 "stream":true 字段）。
func isStrictOpenAICloudTTSHost(rawURL string) bool {
	if isCloudHTTPOnlySTTHost(rawURL) {
		return true
	}
	host := hostFromURL(rawURL)
	return host == "api.fish.audio" || strings.HasSuffix(host, ".fish.audio")
}

// resolveEffectiveTTSFormat 按配置与端点特征决策请求 response_format：
// OpenAI 官方走低延迟 pcm@24kHz，本地/自部署走低延迟 pcm，其他云端厂商（如硅基流动/百炼/Fish）自动走 wav 以读取精确采样率防变声。
func resolveEffectiveTTSFormat(endpoint string, cfg Config) string {
	switch strings.ToLower(strings.TrimSpace(cfg.TTSFormat)) {
	case TTSFormatPCM:
		return TTSFormatPCM
	case TTSFormatWAV:
		return TTSFormatWAV
	}
	host := hostFromURL(endpoint)
	if host == "api.openai.com" || strings.HasSuffix(host, ".openai.com") {
		return TTSFormatPCM
	}
	if isLocalOrPrivateEndpoint(endpoint) {
		return TTSFormatPCM
	}
	return TTSFormatWAV
}

// inferDefaultTTSSampleRate 在无 WAV 头、无显式配置且无 HTTP 采样率响应头时推断安全默认采样率：
// 仅本地/私有 VoxCPM 服务默认 48kHz，所有云端 OpenAI/SiliconFlow/通用模型一律默认 24kHz 防止 2 倍速尖细声。
func inferDefaultTTSSampleRate(endpoint, model string) int {
	low := strings.ToLower(strings.TrimSpace(model))
	if strings.Contains(low, "voxcpm") && (endpoint == "" || !isStrictOpenAICloudTTSHost(endpoint)) {
		return defaultTTSSampleRate
	}
	return cloudTTSSampleRate
}

func resolveTTSEndpoint(base string) (string, error) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return "", fmt.Errorf("TTS endpoint not configured")
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("invalid TTS URL %q", base)
	}
	lowPath := strings.ToLower(u.Path)
	switch {
	case strings.HasSuffix(lowPath, "/audio/speech"):
		return base, nil
	case strings.HasSuffix(lowPath, "/v1"):
		return base + "/audio/speech", nil
	case lowPath == "" || lowPath == "/":
		return base + "/v1/audio/speech", nil
	default:
		return base, nil
	}
}

func resolveSTTEndpoint(base, mode string) (endpoint string, useWS bool, err error) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return "", false, fmt.Errorf("STT endpoint not configured")
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return "", false, fmt.Errorf("invalid STT URL %q", base)
	}
	wantWS := mode != STTModeOpenAIHTTP
	if u.Scheme == "ws" || u.Scheme == "wss" {
		wantWS = true
	} else if (u.Scheme == "http" || u.Scheme == "https") && isCloudHTTPOnlySTTHost(base) {
		// 已知纯 HTTP 云端 STT 厂商（OpenAI / 硅基流动 / Groq / 百炼等）自动无感切到 HTTP 上传，免踩 WS 报错坑。
		wantWS = false
	}
	if wantWS {
		switch u.Scheme {
		case "http":
			u.Scheme = "ws"
		case "https":
			u.Scheme = "wss"
		case "ws", "wss":
		default:
			return "", false, fmt.Errorf("unsupported STT scheme %q", u.Scheme)
		}
		low := strings.ToLower(u.Path)
		switch {
		case low == "" || low == "/":
			u.Path = "/v1/audio/stream"
		case strings.HasSuffix(low, "/v1"):
			u.Path += "/audio/stream"
		}
		return u.String(), true, nil
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", false, fmt.Errorf("unsupported HTTP STT scheme %q", u.Scheme)
	}
	low := strings.ToLower(u.Path)
	switch {
	case strings.HasSuffix(low, "/audio/transcriptions"):
		return base, false, nil
	case strings.HasSuffix(low, "/v1"):
		return base + "/audio/transcriptions", false, nil
	case low == "" || low == "/":
		return base + "/v1/audio/transcriptions", false, nil
	default:
		return base, false, nil
	}
}

func formatShortcutDisplay(raw string) string {
	p, err := pluginapi.ParsePanelShortcut(strings.TrimSpace(raw))
	if err != nil {
		return raw
	}
	var parts []string
	sep := "+"
	if runtime.GOOS == "darwin" {
		sep = ""
		if p.Ctrl {
			parts = append(parts, "⌃")
		}
		if p.Alt {
			parts = append(parts, "⌥")
		}
		if p.Mod {
			parts = append(parts, "⌘")
		}
		if p.Shift {
			parts = append(parts, "⇧")
		}
	} else {
		if p.Mod || p.Ctrl {
			parts = append(parts, "Ctrl")
		}
		if p.Alt {
			parts = append(parts, "Alt")
		}
		if p.Shift {
			parts = append(parts, "Shift")
		}
	}
	key := p.Key
	if key == "Backquote" {
		key = "`"
	}
	parts = append(parts, key)
	return strings.Join(parts, sep)
}

func speedToOptionID(speed float64) string {
	switch {
	case speed <= 0.82:
		return "speed_075"
	case speed <= 0.95:
		return "speed_090"
	case speed <= 1.07:
		return "speed_100"
	case speed <= 1.20:
		return "speed_115"
	case speed <= 1.37:
		return "speed_125"
	default:
		return "speed_150"
	}
}

func parseSpeedOption(raw string, fallback float64) float64 {
	switch strings.TrimSpace(raw) {
	case "speed_075":
		return 0.75
	case "speed_090":
		return 0.9
	case "speed_100":
		return 1.0
	case "speed_115":
		return 1.15
	case "speed_125":
		return 1.25
	case "speed_150":
		return 1.5
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || v < 0.5 || v > 2.0 {
		return fallback
	}
	return v
}

func sampleRateToOptionID(rate int) string {
	switch rate {
	case 16000:
		return "sr_16000"
	case 24000:
		return "sr_24000"
	case 32000:
		return "sr_32000"
	case 44100:
		return "sr_44100"
	case 48000:
		return "sr_48000"
	default:
		return "sr_auto"
	}
}

func parseSampleRateOption(raw string, fallback int) int {
	switch strings.TrimSpace(raw) {
	case "sr_auto", "", "0":
		return 0
	case "sr_16000":
		return 16000
	case "sr_24000":
		return 24000
	case "sr_32000":
		return 32000
	case "sr_44100":
		return 44100
	case "sr_48000":
		return 48000
	}
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || v < pluginapi.MinAudioSampleRate || v > pluginapi.MaxAudioSampleRate {
		return fallback
	}
	return v
}
