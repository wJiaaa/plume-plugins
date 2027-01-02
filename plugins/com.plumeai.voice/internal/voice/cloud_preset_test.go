package voice

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func buildWAVWithExtraChunk(pcm []byte, sampleRate, channels int, streamingUnknownSize bool) []byte {
	junkPayload := []byte("plume-extra") // 11 字节奇数长度，验证偶数边界填充对齐。
	fmtChunk := make([]byte, 24)
	copy(fmtChunk[0:4], "fmt ")
	binary.LittleEndian.PutUint32(fmtChunk[4:8], 16)
	binary.LittleEndian.PutUint16(fmtChunk[8:10], 1)
	binary.LittleEndian.PutUint16(fmtChunk[10:12], uint16(channels))
	binary.LittleEndian.PutUint32(fmtChunk[12:16], uint32(sampleRate))
	binary.LittleEndian.PutUint32(fmtChunk[16:20], uint32(sampleRate*channels*2))
	binary.LittleEndian.PutUint16(fmtChunk[20:22], uint16(channels*2))
	binary.LittleEndian.PutUint16(fmtChunk[22:24], 16)

	junkChunk := make([]byte, 8+len(junkPayload)+1)
	copy(junkChunk[0:4], "JUNK")
	binary.LittleEndian.PutUint32(junkChunk[4:8], uint32(len(junkPayload)))
	copy(junkChunk[8:], junkPayload)

	dataHdr := make([]byte, 8)
	copy(dataHdr[0:4], "data")
	if streamingUnknownSize {
		binary.LittleEndian.PutUint32(dataHdr[4:8], 0xFFFFFFFF)
	} else {
		binary.LittleEndian.PutUint32(dataHdr[4:8], uint32(len(pcm)))
	}

	riffHdr := make([]byte, 12)
	copy(riffHdr[0:4], "RIFF")
	if streamingUnknownSize {
		binary.LittleEndian.PutUint32(riffHdr[4:8], 0xFFFFFFFF)
	} else {
		binary.LittleEndian.PutUint32(riffHdr[4:8], uint32(4+len(fmtChunk)+len(junkChunk)+len(dataHdr)+len(pcm)))
	}
	copy(riffHdr[8:12], "WAVE")

	var out []byte
	out = append(out, riffHdr...)
	out = append(out, fmtChunk...)
	out = append(out, junkChunk...)
	out = append(out, dataHdr...)
	out = append(out, pcm...)
	return out
}

func TestWAVStreamParserChunkedWithExtraChunksAndStreamingSize(t *testing.T) {
	pcm := makeSinePCM16(44100, 80, 0.3)
	wav := buildWAVWithExtraChunk(pcm, 44100, 2, true)

	// 模拟极小 7 字节碎片化网络分包喂入流式 WAV 解析器。
	p := newWAVStreamParser(24000, 1)
	var collected []byte
	var gotSR, gotCh int
	for off := 0; off < len(wav); off += 7 {
		end := min(len(wav), off+7)
		ready, sr, ch, payload := p.feed(wav[off:end])
		if ready {
			if gotSR == 0 {
				gotSR, gotCh = sr, ch
			}
			collected = append(collected, payload...)
		}
	}
	if gotSR != 44100 || gotCh != 2 {
		t.Fatalf("跨分包带 JUNK 扩展块的流式 WAV 应精准识别 44100Hz/2ch，got sr=%d ch=%d", gotSR, gotCh)
	}
	if len(collected) != len(pcm) || string(collected) != string(pcm) {
		t.Fatalf("流式 WAV 解出的 PCM 负载与原始不一致: got=%d want=%d", len(collected), len(pcm))
	}

	// 非 RIFF 原始 PCM 收到首 4 字节应立即就绪透传并采用 24kHz 云端安全默认采样率。
	rawP := newWAVStreamParser(24000, 1)
	rawBytes := []byte{0x12, 0x34, 0x56, 0x78, 0x9a, 0xbc}
	ready, sr, ch, out := rawP.feed(rawBytes)
	if !ready || sr != 24000 || ch != 1 || len(out) != len(rawBytes) {
		t.Fatalf("raw PCM 应零等待直通: ready=%v sr=%d ch=%d len=%d", ready, sr, ch, len(out))
	}
}

func TestCloudTTSFormatNegotiationSampleRateAndAutoFallback(t *testing.T) {
	// 1. 格式与采样率自动决策矩阵
	autoCfg := DefaultConfig()
	if got := resolveEffectiveTTSFormat("https://api.openai.com/v1/audio/speech", autoCfg); got != TTSFormatPCM {
		t.Fatalf("OpenAI 官方默认应选低延迟 pcm，got=%q", got)
	}
	if got := resolveEffectiveTTSFormat("https://api.siliconflow.cn/v1/audio/speech", autoCfg); got != TTSFormatWAV {
		t.Fatalf("硅基流动等云端接口默认应选 wav 自动识采样率，got=%q", got)
	}
	if got := resolveEffectiveTTSFormat("https://dashscope.aliyuncs.com/compatible-mode/v1/audio/speech", autoCfg); got != TTSFormatWAV {
		t.Fatalf("百炼云端接口默认应选 wav，got=%q", got)
	}
	if got := resolveEffectiveTTSFormat("http://127.0.0.1:8091/v1/audio/speech", autoCfg); got != TTSFormatPCM {
		t.Fatalf("本地自建服务默认应选 pcm 流式，got=%q", got)
	}
	if sr := inferDefaultTTSSampleRate("https://api.openai.com/v1/audio/speech", "gpt-4o-mini-tts"); sr != 24000 {
		t.Fatalf("OpenAI 云端 PCM 默认采样率应为 24000Hz，got=%d", sr)
	}
	if sr := inferDefaultTTSSampleRate("http://127.0.0.1:8091/v1/audio/speech", "voxcpm2"); sr != 48000 {
		t.Fatalf("本地 VoxCPM2 默认采样率应为 48000Hz，got=%d", sr)
	}
	if sr := parseContentTypeSampleRate("audio/pcm; rate=24000; channels=1"); sr != 24000 {
		t.Fatalf("Content-Type rate=24000 应被精准解析，got=%d", sr)
	}

	// 2. 端到端验证 auto 格式回落重试：本地 mock 服务端拒绝 pcm 返回 400，随后接受 wav 并返回 32000Hz WAV 头。
	var mu sync.Mutex
	var seenFormats []string
	var openedSR, openedCh int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ResponseFormat string `json:"response_format"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		seenFormats = append(seenFormats, body.ResponseFormat)
		mu.Unlock()
		if body.ResponseFormat == "pcm" {
			http.Error(w, "unsupported response_format pcm", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write(buildWAVWithExtraChunk(makeSinePCM16(32000, 100, 0.2), 32000, 1, false))
	}))
	defer srv.Close()

	p, err := New(Options{})
	if err != nil {
		t.Fatalf("voice.New: %v", err)
	}
	h := plugintest.New(t, p.Server(),
		plugintest.WithAllCapabilities(),
		plugintest.WithSettings(map[string]any{
			settingsConfigKey: Config{
				TTSBaseURL: srv.URL,
				TTSModel:   "FunAudioLLM/CosyVoice2-0.5B",
				TTSVoice:   "alex",
				TTSFormat:  TTSFormatAuto,
				TTSSpeed:   1.0,
				Shortcut:   DefaultShortcut,
			},
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapAudioIO, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			if req.Action == "play_open" {
				var in pluginapi.AudioPlayOpenRequest
				_ = json.Unmarshal(req.Payload, &in)
				mu.Lock()
				openedSR = in.SampleRate
				openedCh = in.Channels
				mu.Unlock()
			}
			return pluginapi.CapabilityResult{Data: json.RawMessage(`{"ok":true}`)}, nil
		}),
	)
	defer h.Close()

	rawArgs, _ := json.Marshal(map[string]any{
		"slotId":       slotIDReplyAction,
		"slotKind":     string(pluginapi.UISlotReplyAction),
		"actionId":     "speak_text",
		"sessionId":    "s-wav",
		"gestureToken": "g-wav",
		"payload": map[string]any{
			"target": "fc:cafebabe:0:w",
			"text":   "undermine",
			"kind":   "word",
		},
	})
	if _, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: slotIDReplyAction,
		Method:    "slot.invoke",
		SessionID: "s-wav",
		Args:      rawArgs,
	}); err != nil {
		t.Fatalf("slot.invoke speak_text failed: %v", err)
	}

	waitUntil(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return openedSR == 32000 && openedCh == 1
	}, "等待 auto 格式从 400 pcm 回落到 wav 并按 WAV 头 32000Hz 开播")

	mu.Lock()
	fmts := append([]string(nil), seenFormats...)
	mu.Unlock()
	if len(fmts) != 2 || fmts[0] != "pcm" || fmts[1] != "wav" {
		t.Fatalf("期望先试 pcm 被 400 拒后自动切 wav 重试，got=%v", fmts)
	}
}

func TestCloudSTTDomainAutoHTTPAndWSRejectSeamlessFallback(t *testing.T) {
	// 1. 已知纯 HTTP 云端 STT 域名即使用户误选 WS 模式也直接走 HTTP /v1/audio/transcriptions。
	for _, base := range []string{
		"https://api.openai.com/v1",
		"https://api.siliconflow.cn/v1",
		"https://api.groq.com/openai/v1",
		"https://dashscope.aliyuncs.com/compatible-mode/v1",
	} {
		ep, useWS, err := resolveSTTEndpoint(base, STTModeWebSocket)
		if err != nil || useWS || !strings.HasSuffix(ep, "/audio/transcriptions") {
			t.Fatalf("云端域名 %q 应自动无感走 HTTP 转写，got ep=%q useWS=%v err=%v", base, ep, useWS, err)
		}
	}

	// 2. 自定义中转域名误设 WS 模式且对端 WS 握手返回 404 时：
	// 客户端绝不报错中断，直接无感切换为同源 HTTP 录音模式并正常完成转写与定稿。
	var mu sync.Mutex
	var wsAttempts int
	var httpAttempts int
	var capStreamID string
	var committedText string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/audio/stream") {
			mu.Lock()
			wsAttempts++
			mu.Unlock()
			http.NotFound(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/audio/transcriptions") {
			if err := r.ParseMultipartForm(4 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			f, _, err := r.FormFile("file")
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			_, _ = io.ReadAll(f)
			_ = f.Close()
			mu.Lock()
			httpAttempts++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"text":    "Cloud HTTP fallback transcription works.",
				"refined": true,
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	p, err := New(Options{})
	if err != nil {
		t.Fatalf("voice.New: %v", err)
	}
	h := plugintest.New(t, p.Server(),
		plugintest.WithAllCapabilities(),
		plugintest.WithSettings(map[string]any{
			settingsConfigKey: Config{
				STTMode:            STTModeWebSocket,
				STTBaseURL:         srv.URL + "/v1",
				STTModel:           "whisper-1",
				SmartRefineEnabled: true,
				Shortcut:           DefaultShortcut,
			},
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapAudioIO, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			if req.Action == "capture_start" {
				var in pluginapi.AudioCaptureStartRequest
				_ = json.Unmarshal(req.Payload, &in)
				mu.Lock()
				capStreamID = in.StreamID
				mu.Unlock()
			}
			return pluginapi.CapabilityResult{Data: json.RawMessage(`{"ok":true}`)}, nil
		}),
		plugintest.WithHostActionHandler(func(_ context.Context, act uischema.HostAction) (json.RawMessage, error) {
			if act.Kind == uischema.HostActionDraftInSession {
				mode, _ := act.Payload["mode"].(string)
				if mode == "preview_begin" {
					return json.RawMessage(`{"sessionId":"s-ws404","streamToken":"ds_ws404"}`), nil
				}
				if mode == "preview_commit" {
					mu.Lock()
					committedText, _ = act.Payload["text"].(string)
					mu.Unlock()
				}
			}
			return json.RawMessage(`{"ok":true}`), nil
		}),
	)
	defer h.Close()

	evMic, _ := json.Marshal(uischema.ActionEvent{
		DocumentID:   slotIDComposerItem,
		Slot:         uischema.SlotComposerItem,
		Revision:     1,
		ActionID:     slotIDComposerItem,
		Values:       map[string]json.RawMessage{},
		GestureToken: "g-ws404",
	})
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: slotIDComposerItem,
		SlotID:    slotIDComposerItem,
		ActionID:  slotIDComposerItem,
		SessionID: "s-ws404",
		Payload:   evMic,
	}); err != nil {
		t.Fatalf("start recording failed: %v", err)
	}

	waitUntil(t, 2*time.Second, func() bool {
		phase, _ := p.stt.viewSnapshot()
		mu.Lock()
		defer mu.Unlock()
		return phase == sttRecording && capStreamID != "" && wsAttempts == 1
	}, "等待 WS 404 无感切换至 HTTP 录音态")

	mu.Lock()
	sid := capStreamID
	mu.Unlock()
	chunk := makeSinePCM16(16000, 60, 0.25)
	for range 3 {
		_ = h.EmitAudioIOEvent(pluginapi.AudioIOEvent{
			StreamID:    sid,
			Kind:        pluginapi.AudioIOEventCaptureChunk,
			PCM16Base64: base64.StdEncoding.EncodeToString(chunk),
			SampleRate:  16000,
			Channels:    1,
			Level:       0.20,
			Peak:        0.30,
		})
	}

	// 停止录音，验证自动走 HTTP /v1/audio/transcriptions 上传完整音频并成功定稿。
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: slotIDComposerItem,
		SlotID:    slotIDComposerItem,
		ActionID:  slotIDComposerItem,
		SessionID: "s-ws404",
		Payload:   evMic,
	}); err != nil {
		t.Fatalf("stop recording failed: %v", err)
	}

	waitUntil(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return committedText == "Cloud HTTP fallback transcription works." && httpAttempts == 1
	}, "等待 HTTP 降级上传完成定稿")
}

func TestExternalRefineHandlesThinkBlockMarkdownFenceAndJSONModeFallback(t *testing.T) {
	var mu sync.Mutex
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		calls++
		mu.Unlock()
		if _, hasRespFmt := body["response_format"]; hasRespFmt {
			http.Error(w, "response_format json_object unsupported", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{
				map[string]any{
					"message": map[string]any{
						"content": "<think>analyze homophone</think>\n```json\n{\"text\":\"介绍下 React 和 Vue 的区别。\"}\n```",
					},
				},
			},
		})
	}))
	defer srv.Close()

	ctrl := newSTTController(nil)
	cleaned, ok := ctrl.callExternalRefineLLM(
		context.Background(),
		srv.URL+"/v1/chat/completions",
		"k-test",
		"deepseek-chat",
		"介绍下 react 和 view 的区别",
		sttVoiceHints{Hotwords: []string{"React", "Vue"}},
	)
	if !ok || cleaned != "介绍下 React 和 Vue 的区别。" {
		t.Fatalf("外置精修降级与围栏解析失败: ok=%v cleaned=%q", ok, cleaned)
	}
	mu.Lock()
	gotCalls := calls
	mu.Unlock()
	if gotCalls != 2 {
		t.Fatalf("期望首次 400 后自动无 response_format 重试共 2 次，got=%d", gotCalls)
	}
}

func TestQuickPresetsApplyPreserveSealedKeysAndValidateUI(t *testing.T) {
	p, err := New(Options{})
	if err != nil {
		t.Fatalf("voice.New: %v", err)
	}
	h := plugintest.New(t, p.Server(),
		plugintest.WithAllCapabilities(),
		plugintest.WithSettings(map[string]any{
			settingsConfigKey: Config{
				TTSBaseURL:          "https://old.example.com/v1",
				TTSAPIKeySealed:     "sealed-tts-existing",
				STTAPIKeySealed:     "sealed-stt-existing",
				RefineAPIKeySealed:  "sealed-refine-existing",
				TTSSpeed:            1.25,
				STTLanguage:         "zh",
				SpeakSummaryEnabled: false,
				Shortcut:            "Alt+K",
			},
		}),
	)
	defer h.Close()

	cases := []struct {
		presetID    string
		wantTTSURL  string
		wantSTTMode string
		wantSTTURL  string
		wantFmt     string
		wantSR      int
	}{
		{
			presetID:    PresetOpenAI,
			wantTTSURL:  "https://api.openai.com/v1",
			wantSTTMode: STTModeOpenAIHTTP,
			wantSTTURL:  "https://api.openai.com/v1",
			wantFmt:     TTSFormatPCM,
			wantSR:      24000,
		},
		{
			presetID:    PresetSiliconFlow,
			wantTTSURL:  "https://api.siliconflow.cn/v1",
			wantSTTMode: STTModeOpenAIHTTP,
			wantSTTURL:  "https://api.siliconflow.cn/v1",
			wantFmt:     TTSFormatWAV,
			wantSR:      0,
		},
		{
			presetID:    PresetGroqOpenAI,
			wantTTSURL:  "https://api.openai.com/v1",
			wantSTTMode: STTModeOpenAIHTTP,
			wantSTTURL:  "https://api.groq.com/openai/v1",
			wantFmt:     TTSFormatPCM,
			wantSR:      24000,
		},
		{
			presetID:    PresetLocalGPU,
			wantTTSURL:  "http://127.0.0.1:8091",
			wantSTTMode: STTModeWebSocket,
			wantSTTURL:  "http://127.0.0.1:8092",
			wantFmt:     TTSFormatPCM,
			wantSR:      0,
		},
	}

	for _, tc := range cases {
		rawPreset, _ := json.Marshal(tc.presetID)
		ev, _ := json.Marshal(uischema.ActionEvent{
			DocumentID: slotIDSettings,
			Slot:       uischema.SlotNativeSettings,
			Revision:   1,
			ActionID:   "apply_preset",
			Values: map[string]json.RawMessage{
				"quick_preset": rawPreset,
			},
		})
		if err := h.TriggerUIAction(pluginapi.UIActionRequest{
			SurfaceID: slotIDSettings,
			SlotID:    slotIDSettings,
			ActionID:  "apply_preset",
			Payload:   ev,
		}); err != nil {
			t.Fatalf("apply_preset(%s) failed: %v", tc.presetID, err)
		}
		cfg := p.config()
		if cfg.TTSBaseURL != tc.wantTTSURL || cfg.STTMode != tc.wantSTTMode || cfg.STTBaseURL != tc.wantSTTURL || cfg.TTSFormat != tc.wantFmt || cfg.TTSSampleRate != tc.wantSR {
			t.Fatalf("preset %s 配置不符: got=%+v", tc.presetID, cfg)
		}
		// 严禁覆盖用户既有加密 API Key 与快捷键/语速/语言偏好。
		if cfg.TTSAPIKeySealed != "sealed-tts-existing" || cfg.STTAPIKeySealed != "sealed-stt-existing" || cfg.RefineAPIKeySealed != "sealed-refine-existing" {
			t.Fatalf("preset %s 不得覆盖既有加密密钥: %+v", tc.presetID, cfg)
		}
		if cfg.Shortcut != "Alt+K" || cfg.TTSSpeed != 1.25 || cfg.STTLanguage != "zh" || cfg.SpeakSummaryEnabled {
			t.Fatalf("preset %s 不得洗掉用户个人偏好: %+v", tc.presetID, cfg)
		}

		for _, loc := range []string{"zh-Hans", "en"} {
			doc := BuildSettingsDocument(loc, cfg, settingsBanner{text: messagesFor(loc).presetAppliedNotice(tc.presetID), tone: uischema.ToneInfo}, tc.presetID)
			if err := doc.Validate(); err != nil {
				t.Fatalf("preset %s locale %s 设置页文档校验失败: %v", tc.presetID, loc, err)
			}
		}
	}
}
