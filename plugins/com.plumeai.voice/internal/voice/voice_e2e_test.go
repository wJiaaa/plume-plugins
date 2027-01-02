package voice

import (
	"bufio"
	"context"
	"encoding/base64"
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

func TestPluginEndToEndTTSPlaybackPauseResumeAndSTTLiveFlow(t *testing.T) {
	// 1. 启动 Mock 真流式 TTS HTTP 服务（返回 48kHz PCM16 + X-Sample-Rate）
	var ttsMu sync.Mutex
	var ttsInputs []string
	ttsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		ttsMu.Lock()
		ttsInputs = append(ttsInputs, body.Input)
		ttsMu.Unlock()
		w.Header().Set("Content-Type", "audio/pcm")
		w.Header().Set("X-Sample-Rate", "48000")
		flusher, _ := w.(http.Flusher)
		for range 3 {
			_, _ = w.Write(make([]byte, 1920))
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer ttsSrv.Close()

	// 2. 启动 Mock 流式 STT WebSocket 服务（接收 PCM16 推 partial，收到 commit 推 final）
	sttSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Sec-WebSocket-Key")
		hj, ok := w.(http.Hijacker)
		if !ok {
			return
		}
		conn, rw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		accept := computeWSAccept(key)
		_, _ = io.WriteString(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: "+accept+"\r\n\r\n")
		_ = rw.Flush()
		sc := &wsConn{conn: conn, br: bufio.NewReader(rw)}
		sendText := func(txt string) {
			b := []byte(txt)
			_, _ = conn.Write(append([]byte{0x81, byte(len(b))}, b...))
		}
		sentPartial := false
		for {
			op, payload, err := sc.ReadMessage()
			if err != nil {
				return
			}
			if op == wsOpBinary && !sentPartial {
				sentPartial = true
				sendText(`{"type":"partial","text":"1 2 3 4 5 帮我看看这段代码"}`)
			}
			if op == wsOpText && strings.Contains(string(payload), "commit") {
				sendText(`{"type":"final","text":"帮我看看这段代码有没有问题。","refined":true}`)
				return
			}
		}
	}))
	defer sttSrv.Close()
	wsBase := "ws" + strings.TrimPrefix(sttSrv.URL, "http") + "/v1/audio/stream"

	// 3. 记录宿主收到的 audio.io 调用与流式草稿调用
	var mu sync.Mutex
	var audioActions []string
	var activePlayStreamID string
	var activeCapStreamID string
	var pcmWrittenBytes int
	type draftStep struct {
		mode string
		text string
	}
	var draftSteps []draftStep

	p, err := New(Options{})
	if err != nil {
		t.Fatalf("voice.New: %v", err)
	}
	h := plugintest.New(t, p.Server(),
		plugintest.WithAllCapabilities(),
		plugintest.WithSettings(map[string]any{
			settingsConfigKey: Config{
				TTSBaseURL:          ttsSrv.URL,
				TTSModel:            "voxcpm2",
				TTSVoice:            "plume-male",
				TTSSpeed:            1.0,
				SpeakSummaryEnabled: true,
				STTMode:             STTModeWebSocket,
				STTBaseURL:          wsBase,
				STTModel:            "qwen3-asr-1.7b",
				SmartRefineEnabled:  true,
				Shortcut:            DefaultShortcut,
			},
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsRead, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			if req.Action == "messages" {
				raw, _ := json.Marshal(map[string]any{
					"sessionId": "s1",
					"messages": []any{
						map[string]any{
							"seq":  1,
							"role": "user",
							"content": []any{
								map[string]any{"type": "text", "text": "用户自己的提问绝不能被朗读"},
							},
						},
						map[string]any{
							"seq":  2,
							"role": "assistant",
							"content": []any{
								map[string]any{
									"type": "text",
									"text": "结论很明确。\n```go\nfunc f(){}\n```\n<plume-speak>这里定义了一个示例函数。</plume-speak>\n\n:followup[继续深入吗]",
								},
							},
						},
					},
					"total":      2,
					"limit":      10,
					"offset":     0,
					"nextOffset": 1,
					"hasMore":    false,
				})
				return pluginapi.CapabilityResult{Data: raw}, nil
			}
			return pluginapi.CapabilityResult{Data: json.RawMessage(`{"sessionId":"s1"}`)}, nil
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapAudioIO, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			mu.Lock()
			audioActions = append(audioActions, req.Action)
			switch req.Action {
			case "play_open":
				var in pluginapi.AudioPlayOpenRequest
				_ = json.Unmarshal(req.Payload, &in)
				activePlayStreamID = in.StreamID
			case "play_write":
				var in pluginapi.AudioPlayWriteRequest
				_ = json.Unmarshal(req.Payload, &in)
				if b, err := base64.StdEncoding.DecodeString(in.PCM16Base64); err == nil {
					pcmWrittenBytes += len(b)
				}
			case "capture_start":
				var in pluginapi.AudioCaptureStartRequest
				_ = json.Unmarshal(req.Payload, &in)
				activeCapStreamID = in.StreamID
			}
			mu.Unlock()
			return pluginapi.CapabilityResult{Data: json.RawMessage(`{"ok":true}`)}, nil
		}),
		plugintest.WithHostActionHandler(func(_ context.Context, act uischema.HostAction) (json.RawMessage, error) {
			if act.Kind == uischema.HostActionDraftInSession {
				mode, _ := act.Payload["mode"].(string)
				txt, _ := act.Payload["text"].(string)
				mu.Lock()
				draftSteps = append(draftSteps, draftStep{mode: mode, text: txt})
				mu.Unlock()
				if mode == "preview_begin" {
					return json.RawMessage(`{"sessionId":"s1","streamToken":"ds_e2e_1"}`), nil
				}
			}
			return json.RawMessage(`{"ok":true}`), nil
		}),
	)
	defer h.Close()

	// 验证 model.context 拦截器自动注入隐藏口播概括指令
	icResp, err := h.Intercept(pluginapi.HookInterceptRequest{
		Hook:    pluginapi.InterceptModelContext,
		Phase:   pluginapi.PhaseBefore,
		Payload: json.RawMessage(`{"ownSections":[]}`),
	})
	if err != nil || len(icResp.Patch) == 0 {
		t.Fatalf("model.context 应注入隐藏口播概括指令: resp=%+v err=%v", icResp, err)
	}

	// --- 场景 A：点击 seq:2 朗读 -> 流式写入 PCM -> 暂停 -> 续播 -> 播放完毕自动复位 ---
	evRead, _ := json.Marshal(uischema.ActionEvent{
		DocumentID:   slotIDReplyAction,
		Slot:         uischema.SlotReplyAction,
		Revision:     1,
		ActionID:     slotIDReplyAction,
		Target:       "seq:2",
		Values:       map[string]json.RawMessage{},
		GestureToken: "g-tts-1",
	})
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: slotIDReplyAction,
		SlotID:    slotIDReplyAction,
		ActionID:  slotIDReplyAction,
		SessionID: "s1",
		Payload:   evRead,
	}); err != nil {
		t.Fatalf("TriggerUIAction read aloud failed: %v", err)
	}

	waitUntil(t, 3*time.Second, func() bool {
		mu.Lock()
		written := pcmWrittenBytes
		sid := activePlayStreamID
		mu.Unlock()
		ttsMu.Lock()
		nInputs := len(ttsInputs)
		ttsMu.Unlock()
		return nInputs >= 2 && written >= 1920*6 && sid != ""
	}, "等待全部朗读段落完成流式 TTS 请求与 PCM16 帧写入")

	// 验证传给 TTS 的文本使用了隐藏 <plume-speak> 概括而不是原始 Go 代码、用户发言或追问标签
	ttsMu.Lock()
	joinedTTS := strings.Join(ttsInputs, " ")
	ttsMu.Unlock()
	if strings.Contains(joinedTTS, "用户自己的提问") || strings.Contains(joinedTTS, ":followup") {
		t.Fatalf("TTS 绝不可朗读用户发言或追问标签: %q", joinedTTS)
	}
	if strings.Contains(joinedTTS, "func f") || !strings.Contains(joinedTTS, "这里定义了一个示例函数") {
		t.Fatalf("TTS 朗读稿应念出隐藏口播概括而非代码源码: %q", joinedTTS)
	}

	// 再点同一条 seq:2：暂停播放
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: slotIDReplyAction,
		SlotID:    slotIDReplyAction,
		ActionID:  slotIDReplyAction,
		SessionID: "s1",
		Payload:   evRead,
	}); err != nil {
		t.Fatalf("pause action failed: %v", err)
	}
	// 再点同一条 seq:2：恢复续播
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: slotIDReplyAction,
		SlotID:    slotIDReplyAction,
		ActionID:  slotIDReplyAction,
		SessionID: "s1",
		Payload:   evRead,
	}); err != nil {
		t.Fatalf("resume action failed: %v", err)
	}

	// 宿主上报播放自然结束：reply_action 应自动清空 ActiveTarget 复位为喇叭
	mu.Lock()
	playSID := activePlayStreamID
	mu.Unlock()
	if err := h.EmitAudioIOEvent(pluginapi.AudioIOEvent{StreamID: playSID, Kind: pluginapi.AudioIOEventEnded}); err != nil {
		t.Fatalf("EmitAudioIOEvent ended failed: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		_, _, phase := p.tts.activeReplyState()
		return phase == ttsIdle
	}, "等待播放结束自动复位")

	// --- 场景 B：点击麦克风开始实时录音 -> 推音频帧更新电平+浅灰草稿 -> 再点停止转圈 -> 深色定稿 ---
	evMic, _ := json.Marshal(uischema.ActionEvent{
		DocumentID:   slotIDComposerItem,
		Slot:         uischema.SlotComposerItem,
		Revision:     1,
		ActionID:     slotIDComposerItem,
		Values:       map[string]json.RawMessage{},
		GestureToken: "g-stt-1",
	})
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: slotIDComposerItem,
		SlotID:    slotIDComposerItem,
		ActionID:  slotIDComposerItem,
		SessionID: "s1",
		Payload:   evMic,
	}); err != nil {
		t.Fatalf("start recording action failed: %v", err)
	}

	waitUntil(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return activeCapStreamID != ""
	}, "等待麦克风 capture_start")

	mu.Lock()
	capSID := activeCapStreamID
	mu.Unlock()
	if err := h.EmitAudioIOEvent(pluginapi.AudioIOEvent{
		StreamID:    capSID,
		Kind:        pluginapi.AudioIOEventCaptureChunk,
		PCM16Base64: base64.StdEncoding.EncodeToString(make([]byte, 1920)),
		SampleRate:  16000,
		Channels:    1,
		Level:       0.62,
		Peak:        0.85,
	}); err != nil {
		t.Fatalf("EmitAudioIOEvent capture_chunk failed: %v", err)
	}

	// 验证输入框收到浅灰流式草稿 preview_update
	waitUntil(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, s := range draftSteps {
			if s.mode == "preview_update" && s.text == "1 2 3 4 5 帮我看看这段代码" {
				return true
			}
		}
		return false
	}, "等待 WS partial 实时更新浅灰草稿")

	// 再次点击红圆按钮停止录音：触发 spinner + 「正在完成...」，随后收 final 转深色定稿并复位麦克风
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: slotIDComposerItem,
		SlotID:    slotIDComposerItem,
		ActionID:  slotIDComposerItem,
		SessionID: "s1",
		Payload:   evMic,
	}); err != nil {
		t.Fatalf("stop recording action failed: %v", err)
	}

	waitUntil(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, s := range draftSteps {
			if s.mode == "preview_commit" && s.text == "帮我看看这段代码有没有问题。" {
				return true
			}
		}
		return false
	}, "等待 WS commit 返回 final 并执行 preview_commit 深色定稿")

	waitUntil(t, 2*time.Second, func() bool {
		phase, _ := p.stt.viewSnapshot()
		return phase == sttIdle
	}, "等待语音输入定稿后恢复静息态")

	// 检查曾发布过 meter_circle 与 spinner(正在完成...) 与回落 icon 三种形态
	var sawMeter, sawSpinnerHint, sawPauseReply bool
	for _, pub := range h.PublishedUIs() {
		if len(pub.Document) == 0 {
			continue
		}
		var doc uischema.Document
		if json.Unmarshal(pub.Document, &doc) != nil {
			continue
		}
		if doc.Slot == uischema.SlotComposerItem && doc.ComposerControl != nil {
			if doc.ComposerControl.Mode == uischema.ComposerModeMeterCircle {
				sawMeter = true
			}
			if doc.ComposerControl.Mode == uischema.ComposerModeSpinner && doc.ComposerControl.StatusHint == "正在完成..." {
				sawSpinnerHint = true
			}
		}
		if doc.Slot == uischema.SlotReplyAction && doc.ReplyAction != nil && doc.ReplyAction.ActiveTarget == "seq:2" && doc.ReplyAction.ActiveIcon == "pause-outline" {
			sawPauseReply = true
		}
	}
	if !sawPauseReply || !sawMeter || !sawSpinnerHint {
		t.Fatalf("UI 形态发布不完整: sawPauseReply=%v sawMeter=%v sawSpinnerHint=%v", sawPauseReply, sawMeter, sawSpinnerHint)
	}
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("超时未达成条件: %s", desc)
}
