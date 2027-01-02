package voice

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func makeSinePCM16(sampleRate, durationMs int, amp float64) []byte {
	n := sampleRate * durationMs / 1000
	out := make([]byte, n*2)
	for i := 0; i < n; i++ {
		v := math.Sin(2*math.Pi*440*float64(i)/float64(sampleRate)) * amp * 32767.0
		binary.LittleEndian.PutUint16(out[i*2:i*2+2], uint16(int16(v)))
	}
	return out
}

func TestSTTAdaptiveVADAndSoftLetterSpellingDetection(t *testing.T) {
	p, err := New(Options{})
	if err != nil {
		t.Fatalf("voice.New: %v", err)
	}
	c := p.stt
	now := time.Now()
	c.mu.Lock()
	c.phase = sttRecording
	c.seqGen = 1
	c.useWS = false
	c.noiseFloor = sttInitialNoiseFloor
	c.recStartedAt = now.Add(-500 * time.Millisecond)
	c.lastVoiceAt = now.Add(-500 * time.Millisecond)
	c.lastChunkAt = now.Add(-60 * time.Millisecond)
	c.mu.Unlock()

	// 先喂入 4 帧安静房间底噪（RMS ~0.005），不应误判说话。
	quietPCM := makeSinePCM16(16000, 60, 0.007)
	quietB64 := base64.StdEncoding.EncodeToString(quietPCM)
	for range 4 {
		c.handleCaptureEvent(nil, 1, pluginapi.AudioIOEvent{
			Kind:        pluginapi.AudioIOEventCaptureChunk,
			PCM16Base64: quietB64,
			Level:       0.004,
			Peak:        0.008,
		})
		time.Sleep(5 * time.Millisecond)
	}
	c.mu.Lock()
	if c.hasSpoken {
		c.mu.Unlock()
		t.Fatal("安静环境底噪不应误触发 hasSpoken")
	}
	c.mu.Unlock()

	// 模拟轻声单字母拼写（例如 "v"，RMS ~0.025，低于旧固定门限 0.042，且宿主 ev.Level 偏低）：
	// 通过真实 PCM16 能量计算与动态底噪自适应，2 帧（120ms）即可稳稳触发 hasSpoken。
	softPCM := makeSinePCM16(16000, 60, 0.036)
	rms, peak := analyzePCM16Frame(softPCM)
	if rms < 0.020 || rms >= 0.042 {
		t.Fatalf("测试音频 RMS 应在旧门限以下且清晰可听，got rms=%.4f peak=%.4f", rms, peak)
	}
	softB64 := base64.StdEncoding.EncodeToString(softPCM)
	for range 3 {
		c.mu.Lock()
		c.lastChunkAt = time.Now().Add(-60 * time.Millisecond)
		c.mu.Unlock()
		c.handleCaptureEvent(nil, 1, pluginapi.AudioIOEvent{
			Kind:        pluginapi.AudioIOEventCaptureChunk,
			PCM16Base64: softB64,
			Level:       0.010, // 刻意压低宿主瞬时电平，验证客户端直接以 PCM16 真实能量兜底。
			Peak:        0.020,
		})
	}
	c.mu.Lock()
	gotSpoken := c.hasSpoken
	bufBytes := c.pcmBuf.Len()
	c.mu.Unlock()
	if !gotSpoken {
		t.Fatal("轻声拼写单字母音频应通过动态底噪与 PCM16 能量检测触发 hasSpoken")
	}
	if bufBytes == 0 {
		t.Fatal("录音 PCM 缓冲区应保留完整音频数据")
	}
}

func TestSTTAdaptiveSilenceEndpointingForSpellingAndCompleteSentences(t *testing.T) {
	base := sttAutoFinalizeSilence // 2.4s

	// 1. 逐字母拼写与停顿自纠前兆应放宽至 3.6s，避免边想边拼写被拦腰截断。
	for _, partial := range []string{"", "v", "v u", "V-U-E", "我说的是 v", "不是，我拼一下", "u, n, d, e, r"} {
		got := computeAdaptiveSilenceLimit(1500*time.Millisecond, partial, base)
		if got < sttSpellingSilenceMax {
			t.Fatalf("拼写/未完句 %q 应获得宽容静音窗口 >= %v，got=%v", partial, sttSpellingSilenceMax, got)
		}
	}

	// 2. 刚开口短音（< 1.2s）同样给予宽容思考窗口。
	if got := computeAdaptiveSilenceLimit(500*time.Millisecond, "介绍下", base); got < sttSpellingSilenceMax {
		t.Fatalf("刚开口短音应宽容等待，got=%v", got)
	}

	// 3. 完整长句且已有句末标点应利落收尾（2.1s）。
	if got := computeAdaptiveSilenceLimit(2600*time.Millisecond, "请帮我介绍一下 React 和 Vue 的主要区别。", base); got != sttCompleteSentenceSil {
		t.Fatalf("完整句应利落收尾为 %v，got=%v", sttCompleteSentenceSil, got)
	}

	// 4. 极短单测覆写阈值（< 500ms）必须原样尊重。
	if got := computeAdaptiveSilenceLimit(200*time.Millisecond, "v", 120*time.Millisecond); got != 120*time.Millisecond {
		t.Fatalf("单测短阈值应原样保留，got=%v", got)
	}
}

func TestRefineGuardProtectsSpellingAndRejectsBadTranslation(t *testing.T) {
	// 1. 精修把逐字母拼写误杀成空串时，客户端护栏必须救回原始内容。
	if got := guardRefinedTranscript("", "v u e", "v u", true); got != "v u e" {
		t.Fatalf("精修误清空拼写字母应被护栏救回，got=%q", got)
	}
	if got := guardRefinedTranscript("", "", "u n d e r m i n e", true); got != "u n d e r m i n e" {
		t.Fatalf("无 raw_text 时应回退 partial 保护拼写，got=%q", got)
	}

	// 2. 真正的纯试音数数与笑声在 refined=true 时允许干净清空。
	for _, filler := range []string{"1 2 3 4 5", "喂喂喂 测试一下", "哈哈哈哈哈", "嗯嗯，啊"} {
		if got := guardRefinedTranscript("", filler, filler, true); got != "" {
			t.Fatalf("纯试音/杂音 %q 应允许清空，got=%q", filler, got)
		}
	}

	// 3. 单字母拼写被错误翻译为纯中文时必须拦截回退。
	if !droppedAllEnglishCodeSwitch("我说的是 v u e", "我说的是视图") {
		t.Fatal("单字母拼写被译成纯中文应被 droppedAllEnglishCodeSwitch 拦截")
	}
	if got := guardRefinedTranscript("我说的是视图", "我说的是 v u e", "", true); got != "我说的是 v u e" {
		t.Fatalf("脏翻译应被护栏回退原语种，got=%q", got)
	}
	if got := guardRefinedTranscript("我说的是 Vue", "我说的是 v u e", "", true); got != "我说的是 Vue" {
		t.Fatalf("合法拼写重组 Vue 不应被误拦，got=%q", got)
	}
}

func TestSTTPreRollHintsWSConfigAndHTTPFallbackOnWSDrop(t *testing.T) {
	// 同时提供 WS /v1/audio/stream 与 HTTP /v1/audio/transcriptions：
	// WS 收到 config + pre-roll 音频 + commit 后故意立刻断连，验证客户端无缝降级 HTTP 补全终稿且带 hotwords/context！
	var mu sync.Mutex
	var gotWSConfig string
	var gotWSCommit string
	var gotWSQuery string
	var gotWSBinaryBytes int
	var gotHTTPHotwords string
	var gotHTTPContext string
	var gotHTTPWavBytes int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			wav, _ := io.ReadAll(f)
			_ = f.Close()
			mu.Lock()
			gotHTTPHotwords = r.FormValue("hotwords")
			gotHTTPContext = r.FormValue("context")
			gotHTTPWavBytes = len(wav)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"text":     "我说的是尤雨溪写的 Vue，不是 view。",
				"raw_text": "我说的是游戏写的 v u e 不是 view",
				"refined":  true,
			})
			return
		}

		// WS 端点
		mu.Lock()
		gotWSQuery = r.URL.RawQuery
		mu.Unlock()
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
		for {
			op, payload, err := sc.ReadMessage()
			if err != nil {
				return
			}
			if op == wsOpBinary {
				mu.Lock()
				gotWSBinaryBytes += len(payload)
				mu.Unlock()
			}
			if op == wsOpText {
				s := string(payload)
				if strings.Contains(s, `"type":"config"`) {
					mu.Lock()
					gotWSConfig = s
					mu.Unlock()
				}
				if strings.Contains(s, `"type":"commit"`) {
					mu.Lock()
					gotWSCommit = s
					mu.Unlock()
					// 故意模拟 WS 异常断开，迫使客户端用本地保留的完整 PCM 自动降级 HTTP 补全终稿。
					return
				}
			}
		}
	}))
	defer srv.Close()

	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/audio/stream"

	var capMu sync.Mutex
	var capStreamID string
	var committedText string

	p, err := New(Options{})
	if err != nil {
		t.Fatalf("voice.New: %v", err)
	}
	h := plugintest.New(t, p.Server(),
		plugintest.WithAllCapabilities(),
		plugintest.WithSettings(map[string]any{
			settingsConfigKey: Config{
				STTMode:            STTModeWebSocket,
				STTBaseURL:         wsBase,
				STTModel:           "qwen3-asr-1.7b",
				SmartRefineEnabled: true,
				Shortcut:           DefaultShortcut,
			},
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsRead, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			if req.Action == "messages" {
				raw, _ := json.Marshal(map[string]any{
					"sessionId": "s-ctx",
					"messages": []any{
						map[string]any{
							"seq":  1,
							"role": "user",
							"content": []any{
								map[string]any{"type": "text", "text": "对比一下 `React` 和 `Vue`，顺便介绍下**尤雨溪**和单词 `undermine`。"},
							},
						},
					},
					"total": 1, "limit": 6, "offset": 0, "hasMore": false,
				})
				return pluginapi.CapabilityResult{Data: raw}, nil
			}
			return pluginapi.CapabilityResult{Data: json.RawMessage(`{"sessionId":"s-ctx"}`)}, nil
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapAudioIO, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			if req.Action == "capture_start" {
				var in pluginapi.AudioCaptureStartRequest
				_ = json.Unmarshal(req.Payload, &in)
				capMu.Lock()
				capStreamID = in.StreamID
				capMu.Unlock()
			}
			return pluginapi.CapabilityResult{Data: json.RawMessage(`{"ok":true}`)}, nil
		}),
		plugintest.WithHostActionHandler(func(_ context.Context, act uischema.HostAction) (json.RawMessage, error) {
			if act.Kind == uischema.HostActionDraftInSession {
				mode, _ := act.Payload["mode"].(string)
				if mode == "preview_begin" {
					return json.RawMessage(`{"sessionId":"s-ctx","streamToken":"ds_fb_1"}`), nil
				}
				if mode == "preview_commit" {
					capMu.Lock()
					committedText, _ = act.Payload["text"].(string)
					capMu.Unlock()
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
		GestureToken: "g-stt-fb",
	})
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: slotIDComposerItem,
		SlotID:    slotIDComposerItem,
		ActionID:  slotIDComposerItem,
		SessionID: "s-ctx",
		Payload:   evMic,
	}); err != nil {
		t.Fatalf("start recording: %v", err)
	}

	waitUntil(t, 2*time.Second, func() bool {
		capMu.Lock()
		defer capMu.Unlock()
		return capStreamID != ""
	}, "等待 capture_start")

	capMu.Lock()
	sid := capStreamID
	capMu.Unlock()

	// 发送 180ms 真实波形 PCM（3 帧 60ms = 5760B > 100ms 降级阈值）
	chunk := makeSinePCM16(16000, 60, 0.25)
	b64 := base64.StdEncoding.EncodeToString(chunk)
	for range 3 {
		if err := h.EmitAudioIOEvent(pluginapi.AudioIOEvent{
			StreamID:    sid,
			Kind:        pluginapi.AudioIOEventCaptureChunk,
			PCM16Base64: b64,
			SampleRate:  16000,
			Channels:    1,
			Level:       0.20,
			Peak:        0.30,
		}); err != nil {
			t.Fatalf("EmitAudioIOEvent: %v", err)
		}
	}

	waitUntil(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return gotWSBinaryBytes >= len(chunk)*3
	}, "等待 WS 收到全部预缓冲与实时 PCM 帧")

	// 停止录音触发 commit -> WS 断连 -> 自动降级 HTTP 整段补全终稿。
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: slotIDComposerItem,
		SlotID:    slotIDComposerItem,
		ActionID:  slotIDComposerItem,
		SessionID: "s-ctx",
		Payload:   evMic,
	}); err != nil {
		t.Fatalf("stop recording: %v", err)
	}

	waitUntil(t, 4*time.Second, func() bool {
		capMu.Lock()
		defer capMu.Unlock()
		return committedText == "我说的是尤雨溪写的 Vue，不是 view。"
	}, "等待 WS 断连降级 HTTP 补全终稿并 preview_commit")

	mu.Lock()
	wsQ := gotWSQuery
	wsCfg := gotWSConfig
	wsCom := gotWSCommit
	httpHW := gotHTTPHotwords
	httpCtx := gotHTTPContext
	httpWav := gotHTTPWavBytes
	mu.Unlock()

	if !strings.Contains(wsQ, "sample_rate=16000") {
		t.Fatalf("WS query 应包含 sample_rate=16000，got=%q", wsQ)
	}
	if !strings.Contains(wsCfg, "Vue") || !strings.Contains(wsCfg, "尤雨溪") {
		t.Fatalf("WS config 帧应携带会话提取热词（React/Vue/尤雨溪），got=%q", wsCfg)
	}
	if !strings.Contains(wsCom, "undermine") {
		t.Fatalf("WS commit 帧应携带会话热词，got=%q", wsCom)
	}
	if !strings.Contains(httpHW, "Vue") || !strings.Contains(httpHW, "尤雨溪") || httpCtx == "" || httpWav <= 44+len(chunk)*2 {
		t.Fatalf("HTTP 降级请求应携带完整 WAV 与热词/上下文: hw=%q ctx=%q wav=%d", httpHW, httpCtx, httpWav)
	}
}

func TestFlashcardShortSpeakCacheToggleStopPrefixAndMutexWithReplyTTSAndSTT(t *testing.T) {
	var ttsMu sync.Mutex
	var ttsRequests []string
	var ttsCount atomic.Int32

	ttsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		ttsCount.Add(1)
		ttsMu.Lock()
		ttsRequests = append(ttsRequests, body.Input)
		ttsMu.Unlock()

		w.Header().Set("Content-Type", "audio/pcm")
		w.Header().Set("X-Sample-Rate", "48000")
		_, _ = w.Write(makeSinePCM16(48000, 120, 0.25))
	}))
	defer ttsSrv.Close()

	var audioMu sync.Mutex
	var playOpenStreams []string
	var playStopStreams []string
	var playPauseCalls int
	var playEOFCount int
	var lastPlayStream string
	var captureStarts int

	p, err := New(Options{})
	if err != nil {
		t.Fatalf("voice.New: %v", err)
	}
	h := plugintest.New(t, p.Server(),
		plugintest.WithAllCapabilities(),
		plugintest.WithSettings(map[string]any{
			settingsConfigKey: Config{
				TTSBaseURL: ttsSrv.URL,
				TTSModel:   "voxcpm2",
				TTSVoice:   "plume-male",
				TTSSpeed:   1.0,
				STTMode:    STTModeOpenAIHTTP,
				STTBaseURL: ttsSrv.URL,
				Shortcut:   DefaultShortcut,
			},
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsRead, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			if req.Action == "messages" {
				raw, _ := json.Marshal(map[string]any{
					"sessionId": "s-fc",
					"messages": []any{
						map[string]any{
							"seq":  2,
							"role": "assistant",
							"content": []any{
								map[string]any{"type": "text", "text": "这是一段用于测试互斥的长文回复正文。"},
							},
						},
					},
					"total": 1, "limit": 10, "offset": 0, "hasMore": false,
				})
				return pluginapi.CapabilityResult{Data: raw}, nil
			}
			return pluginapi.CapabilityResult{Data: json.RawMessage(`{"sessionId":"s-fc"}`)}, nil
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapAudioIO, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			audioMu.Lock()
			switch req.Action {
			case "play_open":
				var in pluginapi.AudioPlayOpenRequest
				_ = json.Unmarshal(req.Payload, &in)
				playOpenStreams = append(playOpenStreams, in.StreamID)
				lastPlayStream = in.StreamID
			case "play_stop":
				var in pluginapi.AudioStreamIDRequest
				_ = json.Unmarshal(req.Payload, &in)
				playStopStreams = append(playStopStreams, in.StreamID)
			case "play_pause":
				playPauseCalls++
			case "play_eof":
				playEOFCount++
			case "capture_start":
				captureStarts++
			}
			audioMu.Unlock()
			return pluginapi.CapabilityResult{Data: json.RawMessage(`{"ok":true}`)}, nil
		}),
		plugintest.WithHostActionHandler(func(_ context.Context, act uischema.HostAction) (json.RawMessage, error) {
			if act.Kind == uischema.HostActionDraftInSession && act.Payload["mode"] == "preview_begin" {
				return json.RawMessage(`{"sessionId":"s-fc","streamToken":"ds_fc_1"}`), nil
			}
			return json.RawMessage(`{"ok":true}`), nil
		}),
	)
	defer h.Close()

	invokeSlot := func(actionID string, payload map[string]any) {
		t.Helper()
		rawArgs, _ := json.Marshal(map[string]any{
			"slotId":       slotIDReplyAction,
			"slotKind":     string(pluginapi.UISlotReplyAction),
			"actionId":     actionID,
			"sessionId":    "s-fc",
			"gestureToken": "g-fc",
			"payload":      payload,
		})
		if _, err := h.CallUIRPC(pluginapi.UIRPCRequest{
			SurfaceID: slotIDReplyAction,
			Method:    "slot.invoke",
			SessionID: "s-fc",
			Args:      rawArgs,
		}); err != nil {
			t.Fatalf("slot.invoke(%s) failed: %v", actionID, err)
		}
	}

	latestReplyDoc := func() uischema.Document {
		pubs := h.PublishedUIs()
		for i := len(pubs) - 1; i >= 0; i-- {
			var doc uischema.Document
			if json.Unmarshal(pubs[i].Document, &doc) == nil && doc.Slot == uischema.SlotReplyAction {
				return doc
			}
		}
		return uischema.Document{}
	}

	// 1. 点播单词卡单词 "undermine"：干净透传（无中文句号）、ActiveTarget=fc:deadbeef:0:w、Highlight=nil。
	invokeSlot("speak_text", map[string]any{
		"target": "fc:deadbeef:0:w",
		"text":   "undermine",
		"kind":   "word",
	})
	waitUntil(t, 2*time.Second, func() bool {
		audioMu.Lock()
		defer audioMu.Unlock()
		return playEOFCount >= 1
	}, "等待首次单词卡发音写入并 PlayEOF")

	doc1 := latestReplyDoc()
	if doc1.ReplyAction == nil || doc1.ReplyAction.ActiveTarget != "fc:deadbeef:0:w" || doc1.ReplyAction.Highlight != nil {
		t.Fatalf("单词卡播放态 ActiveTarget/Highlight 不符合契约: %+v", doc1.ReplyAction)
	}
	ttsMu.Lock()
	firstInput := ttsRequests[0]
	ttsMu.Unlock()
	if firstInput != "undermine" {
		t.Fatalf("纯英文单词不得追加多余中文句号或符号，got=%q", firstInput)
	}

	// 播完上报 AudioIOEventEnded -> ActiveTarget 立即置空。
	audioMu.Lock()
	sid1 := lastPlayStream
	audioMu.Unlock()
	_ = h.EmitAudioIOEvent(pluginapi.AudioIOEvent{StreamID: sid1, Kind: pluginapi.AudioIOEventEnded})
	waitUntil(t, 2*time.Second, func() bool {
		d := latestReplyDoc()
		return d.ReplyAction != nil && d.ReplyAction.ActiveTarget == ""
	}, "等待单词播完清空 ActiveTarget")

	// 2. 再次点播同一单词 "undermine"：命中短文本 LRU 缓存，TTS 请求计数不增加！
	beforeCount := ttsCount.Load()
	invokeSlot("speak_text", map[string]any{
		"target": "fc:deadbeef:0:w",
		"text":   "undermine",
		"kind":   "word",
	})
	waitUntil(t, 2*time.Second, func() bool {
		audioMu.Lock()
		defer audioMu.Unlock()
		return playEOFCount >= 2
	}, "等待缓存命中二次播放完成 PlayEOF")
	if got := ttsCount.Load(); got != beforeCount {
		t.Fatalf("同一单词二次点播应命中 LRU 缓存零网络请求，before=%d after=%d", beforeCount, got)
	}

	// 3. 播放中再次点击同一条 fc:deadbeef:0:w：直接停止（不暂停）并清 ActiveTarget。
	invokeSlot("speak_text", map[string]any{
		"target": "fc:deadbeef:0:w",
		"text":   "undermine",
		"kind":   "word",
	})
	waitUntil(t, 2*time.Second, func() bool {
		d := latestReplyDoc()
		return d.ReplyAction != nil && d.ReplyAction.ActiveTarget == ""
	}, "等待同条目再次点击立即停止")
	audioMu.Lock()
	pauses := playPauseCalls
	audioMu.Unlock()
	if pauses != 0 {
		t.Fatalf("短文本再点应直接停止而非暂停，play_pause=%d", pauses)
	}

	// 4. 点播英文例句 -> 切卡 stop_speak 前缀止播。
	exampleSentence := "Overreliance on machines may undermine children's creativity."
	invokeSlot("speak_text", map[string]any{
		"target": "fc:deadbeef:0:e",
		"text":   exampleSentence,
		"kind":   "example",
	})
	waitUntil(t, 2*time.Second, func() bool {
		audioMu.Lock()
		defer audioMu.Unlock()
		return playEOFCount >= 3
	}, "等待例句播放")
	ttsMu.Lock()
	gotExample := ttsRequests[len(ttsRequests)-1]
	ttsMu.Unlock()
	if gotExample != exampleSentence {
		t.Fatalf("英文例句应完整不拆句发送给 TTS，got=%q", gotExample)
	}

	invokeSlot("stop_speak", map[string]any{
		"targetPrefix": "fc:deadbeef:",
	})
	waitUntil(t, 2*time.Second, func() bool {
		_, tgt, phase := p.tts.activeReplyState()
		return phase == ttsIdle && tgt == ""
	}, "等待 stop_speak targetPrefix 精准止播")

	// 5. 与长文回复朗读互斥，且 stop_speak(fc:...) 绝不误停正在播的长文回复 seq:2！
	invokeSlot("", map[string]any{"target": "seq:2"})
	waitUntil(t, 2*time.Second, func() bool {
		audioMu.Lock()
		defer audioMu.Unlock()
		_, tgt, phase := p.tts.activeReplyState()
		return phase == ttsPlaying && tgt == "seq:2" && playEOFCount >= 4
	}, "等待长文回复 seq:2 真实开播并写出音频")

	// 对未命中的单词卡前缀发 stop_speak，不得打断 seq:2。
	invokeSlot("stop_speak", map[string]any{"targetPrefix": "fc:deadbeef:"})
	_, tgtAfter, phaseAfter := p.tts.activeReplyState()
	if phaseAfter != ttsPlaying || tgtAfter != "seq:2" {
		t.Fatalf("不匹配的 stop_speak 不应误停长文回复: phase=%d tgt=%q", phaseAfter, tgtAfter)
	}

	// 长文朗读中点击单词卡：自动停长文并切至单词卡。
	invokeSlot("speak_text", map[string]any{
		"target": "fc:deadbeef:1:w",
		"text":   "consensus",
		"kind":   "word",
	})
	waitUntil(t, 2*time.Second, func() bool {
		audioMu.Lock()
		defer audioMu.Unlock()
		d := latestReplyDoc()
		return d.ReplyAction != nil && d.ReplyAction.ActiveTarget == "fc:deadbeef:1:w" && d.ReplyAction.Highlight == nil && playEOFCount >= 5
	}, "等待从长文无缝切至单词卡发音并写出音频")

	// 单词卡播放中开启语音输入（STT）：自动停止单词卡发音并启动录音。
	evMic, _ := json.Marshal(uischema.ActionEvent{
		DocumentID:   slotIDComposerItem,
		Slot:         uischema.SlotComposerItem,
		Revision:     1,
		ActionID:     slotIDComposerItem,
		Values:       map[string]json.RawMessage{},
		GestureToken: "g-stt-mutex",
	})
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: slotIDComposerItem,
		SlotID:    slotIDComposerItem,
		ActionID:  slotIDComposerItem,
		SessionID: "s-fc",
		Payload:   evMic,
	}); err != nil {
		t.Fatalf("start STT during flashcard playback: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		_, tgt, phase := p.tts.activeReplyState()
		audioMu.Lock()
		caps := captureStarts
		audioMu.Unlock()
		return phase == ttsIdle && tgt == "" && caps >= 1
	}, "等待开启 STT 自动停止单词卡发音")

	audioMu.Lock()
	stops := len(playStopStreams)
	opens := len(playOpenStreams)
	audioMu.Unlock()
	if opens < 5 || stops < 4 {
		t.Fatalf("音频流起停次数异常: opens=%d stops=%d", opens, stops)
	}

	// 6. 修改 TTS 音色设置后短文本缓存应立即失效，再次点播同一单词须重新请求新音色。
	voiceJSON, _ := json.Marshal("plume-female")
	evSave, _ := json.Marshal(uischema.ActionEvent{
		DocumentID: slotIDSettings,
		Slot:       uischema.SlotNativeSettings,
		Revision:   1,
		ActionID:   "save_settings",
		Values: map[string]json.RawMessage{
			"tts_voice": voiceJSON,
		},
	})
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: slotIDSettings,
		SlotID:    slotIDSettings,
		ActionID:  "save_settings",
		Payload:   evSave,
	}); err != nil {
		t.Fatalf("save_settings failed: %v", err)
	}
	beforeAfterVoiceChange := ttsCount.Load()
	invokeSlot("speak_text", map[string]any{
		"target": "fc:deadbeef:0:w",
		"text":   "undermine",
		"kind":   "word",
	})
	waitUntil(t, 2*time.Second, func() bool {
		return ttsCount.Load() > beforeAfterVoiceChange
	}, "修改 TTS 音色后应绕过旧缓存重新请求合成")
}

func TestSTTPreRollBufferedDuringStartingPhaseIsNotDropped(t *testing.T) {
	p, err := New(Options{})
	if err != nil {
		t.Fatalf("voice.New: %v", err)
	}
	c := p.stt
	c.mu.Lock()
	c.phase = sttStarting
	c.seqGen = 7
	c.useWS = true
	c.audioCh = make(chan []byte, sttAudioChanCapacity)
	c.audioClosed = false
	c.lastChunkAt = time.Now().Add(-60 * time.Millisecond)
	c.mu.Unlock()

	// 在 WS 握手未完成（sttStarting）期间即推送轻声首字母音频帧，必须完整保留在 pre-roll 队列与 pcmBuf。
	preRollPCM := makeSinePCM16(16000, 60, 0.08)
	c.handleCaptureEvent(nil, 7, pluginapi.AudioIOEvent{
		Kind:        pluginapi.AudioIOEventCaptureChunk,
		PCM16Base64: base64.StdEncoding.EncodeToString(preRollPCM),
		Level:       0.06,
		Peak:        0.09,
	})

	c.mu.Lock()
	bufLen := c.pcmBuf.Len()
	chLen := len(c.audioCh)
	spoken := c.spokenDur
	c.mu.Unlock()

	if bufLen != len(preRollPCM) || chLen != 1 || spoken != 60*time.Millisecond {
		t.Fatalf("sttStarting 期间的 pre-roll 音频不应被丢弃且帧时长应精确等于 60ms: bufLen=%d chLen=%d spoken=%v", bufLen, chLen, spoken)
	}
}

func TestShortSpeakSwitchNoFlashBlankAndReverseMutexCancelsActiveSTT(t *testing.T) {
	ttsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "audio/pcm")
		w.Header().Set("X-Sample-Rate", "48000")
		_, _ = w.Write(makeSinePCM16(48000, 120, 0.25))
	}))
	defer ttsSrv.Close()

	var mu sync.Mutex
	var gotFrameMs int
	var captureStops int
	var previewCancels int
	var playEOFCount int

	p, err := New(Options{})
	if err != nil {
		t.Fatalf("voice.New: %v", err)
	}
	h := plugintest.New(t, p.Server(),
		plugintest.WithAllCapabilities(),
		plugintest.WithSettings(map[string]any{
			settingsConfigKey: Config{
				TTSBaseURL: ttsSrv.URL,
				TTSModel:   "voxcpm2",
				TTSVoice:   "plume-male",
				TTSSpeed:   1.0,
				STTMode:    STTModeOpenAIHTTP,
				STTBaseURL: ttsSrv.URL,
				Shortcut:   DefaultShortcut,
			},
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsRead, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			if req.Action == "messages" {
				raw, _ := json.Marshal(map[string]any{
					"sessionId": "s-rev",
					"messages": []any{
						map[string]any{
							"seq":  2,
							"role": "assistant",
							"content": []any{
								map[string]any{"type": "text", "text": "用于反向互斥测试的助手长文回复。"},
							},
						},
					},
					"total": 1, "limit": 10, "offset": 0, "hasMore": false,
				})
				return pluginapi.CapabilityResult{Data: raw}, nil
			}
			return pluginapi.CapabilityResult{Data: json.RawMessage(`{"sessionId":"s-rev"}`)}, nil
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapAudioIO, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			mu.Lock()
			switch req.Action {
			case "capture_start":
				var in pluginapi.AudioCaptureStartRequest
				_ = json.Unmarshal(req.Payload, &in)
				gotFrameMs = in.FrameMs
			case "capture_stop":
				captureStops++
			case "play_eof":
				playEOFCount++
			}
			mu.Unlock()
			return pluginapi.CapabilityResult{Data: json.RawMessage(`{"ok":true}`)}, nil
		}),
		plugintest.WithHostActionHandler(func(_ context.Context, act uischema.HostAction) (json.RawMessage, error) {
			if act.Kind == uischema.HostActionDraftInSession {
				mode, _ := act.Payload["mode"].(string)
				if mode == "preview_begin" {
					return json.RawMessage(`{"sessionId":"s-rev","streamToken":"ds_rev_1"}`), nil
				}
				if mode == "preview_cancel" {
					mu.Lock()
					previewCancels++
					mu.Unlock()
				}
			}
			return json.RawMessage(`{"ok":true}`), nil
		}),
	)
	defer h.Close()

	invokeSlot := func(actionID string, payload map[string]any) {
		t.Helper()
		rawArgs, _ := json.Marshal(map[string]any{
			"slotId":       slotIDReplyAction,
			"slotKind":     string(pluginapi.UISlotReplyAction),
			"actionId":     actionID,
			"sessionId":    "s-rev",
			"gestureToken": "g-rev",
			"payload":      payload,
		})
		if _, err := h.CallUIRPC(pluginapi.UIRPCRequest{
			SurfaceID: slotIDReplyAction,
			Method:    "slot.invoke",
			SessionID: "s-rev",
			Args:      rawArgs,
		}); err != nil {
			t.Fatalf("slot.invoke(%s) failed: %v", actionID, err)
		}
	}

	// 1. 切播零闪灭：先播单词 fc:11223344:0:w，再直接切播例句 fc:11223344:0:e，
	// 两次发布之间绝不应出现 ActiveTarget == "" 的闪灭帧。
	invokeSlot("speak_text", map[string]any{
		"target": "fc:11223344:0:w",
		"text":   "undermine",
		"kind":   "word",
	})
	waitUntil(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return playEOFCount >= 1
	}, "等待首条单词开播")

	pubCountBeforeSwitch := len(h.PublishedUIs())
	invokeSlot("speak_text", map[string]any{
		"target": "fc:11223344:0:e",
		"text":   "Overreliance on machines may undermine children's creativity.",
		"kind":   "example",
	})
	waitUntil(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return playEOFCount >= 2
	}, "等待切播例句开播")

	pubsAfter := h.PublishedUIs()[pubCountBeforeSwitch:]
	var switchTargets []string
	for _, pub := range pubsAfter {
		var doc uischema.Document
		if json.Unmarshal(pub.Document, &doc) == nil && doc.Slot == uischema.SlotReplyAction && doc.ReplyAction != nil {
			switchTargets = append(switchTargets, doc.ReplyAction.ActiveTarget)
		}
	}
	if len(switchTargets) == 0 || switchTargets[len(switchTargets)-1] != "fc:11223344:0:e" {
		t.Fatalf("切播后未发布新目标 ActiveTarget: %v", switchTargets)
	}
	for _, tgt := range switchTargets {
		if tgt == "" {
			t.Fatalf("切播短文本期间不应发布空 ActiveTarget 闪灭帧，got sequence=%v", switchTargets)
		}
	}

	// 2. 反向互斥 A：STT 正在录音 -> 点播单词卡发音 -> STT 自动停麦并撤回草稿、单词卡正常起播，且 FrameMs == 60。
	evMic, _ := json.Marshal(uischema.ActionEvent{
		DocumentID:   slotIDComposerItem,
		Slot:         uischema.SlotComposerItem,
		Revision:     1,
		ActionID:     slotIDComposerItem,
		Values:       map[string]json.RawMessage{},
		GestureToken: "g-stt-rev-1",
	})
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: slotIDComposerItem,
		SlotID:    slotIDComposerItem,
		ActionID:  slotIDComposerItem,
		SessionID: "s-rev",
		Payload:   evMic,
	}); err != nil {
		t.Fatalf("start STT #1 failed: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		phase, _ := p.stt.viewSnapshot()
		return phase == sttRecording
	}, "等待 STT #1 进入录音态")

	mu.Lock()
	fm := gotFrameMs
	mu.Unlock()
	if fm != 60 {
		t.Fatalf("CaptureStart FrameMs 应与服务端推荐对齐为 60ms，got=%d", fm)
	}

	invokeSlot("speak_text", map[string]any{
		"target": "fc:11223344:1:w",
		"text":   "inevitable",
		"kind":   "word",
	})
	waitUntil(t, 2*time.Second, func() bool {
		phase, _ := p.stt.viewSnapshot()
		_, tgt, ttsPh := p.tts.activeReplyState()
		mu.Lock()
		cs, pc, eof := captureStops, previewCancels, playEOFCount
		mu.Unlock()
		return phase == sttIdle && ttsPh == ttsPlaying && tgt == "fc:11223344:1:w" && cs >= 1 && pc >= 1 && eof >= 3
	}, "等待点播单词卡自动中止 STT 并顺利起播")

	// 3. 反向互斥 B：再次开启 STT 录音 -> 点播回复长文 seq:2 -> STT 自动停麦并撤回草稿、长文顺利起播。
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: slotIDComposerItem,
		SlotID:    slotIDComposerItem,
		ActionID:  slotIDComposerItem,
		SessionID: "s-rev",
		Payload:   evMic,
	}); err != nil {
		t.Fatalf("start STT #2 failed: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		phase, _ := p.stt.viewSnapshot()
		return phase == sttRecording
	}, "等待 STT #2 进入录音态")

	invokeSlot("", map[string]any{"target": "seq:2"})
	waitUntil(t, 2*time.Second, func() bool {
		phase, _ := p.stt.viewSnapshot()
		_, tgt, ttsPh := p.tts.activeReplyState()
		mu.Lock()
		cs, pc, eof := captureStops, previewCancels, playEOFCount
		mu.Unlock()
		return phase == sttIdle && ttsPh == ttsPlaying && tgt == "seq:2" && cs >= 2 && pc >= 2 && eof >= 4
	}, "等待点播回复长文自动中止 STT 并顺利起播")
}
