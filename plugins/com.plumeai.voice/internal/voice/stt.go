// stt.go 实现输入框实时流式语音转文字 4 态机（Idle -> Recording 红圆声波+浅灰流式草稿 -> Finalizing 转圈+「正在完成...」-> Committed 深色定稿），
// 支持低延迟 WebSocket 真流式（含 pre-roll 零切头、动态底噪自适应、拼写宽容静音停录、上下文热词与 WS 断连 HTTP 整段降级）
// 以及 OpenAI 兼容 HTTP /v1/audio/transcriptions 上传模式。
package voice

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	sttLevelPublishInterval = 55 * time.Millisecond
	sttFinalTimeout         = 18 * time.Second
	sttRefineTimeout        = 6 * time.Second
	sttHTTPFallbackTimeout  = 15 * time.Second
	sttMaxHTTPBufferBytes   = 32 * 1024 * 1024
	sttAudioChanCapacity    = 512
	sttMinFallbackPCMBytes  = defaultSTTSampleRate * 2 / 10 // 100ms 16kHz PCM16

	// 动态底噪自适应门限参数：兼顾轻声单字母拼写触发与嘈杂环境抗噪。
	sttInitialNoiseFloor   = 0.006
	sttMinNoiseFloor       = 0.003
	sttMaxNoiseFloor       = 0.032
	sttMinActiveRMS        = 0.015
	sttMinActivePeak       = 0.042
	sttMinSpokenDuration   = 100 * time.Millisecond
	sttAutoFinalizeSilence = 2400 * time.Millisecond
	sttSpellingSilenceMax  = 3600 * time.Millisecond
	sttCompleteSentenceSil = 2100 * time.Millisecond
	sttNoSpeechAutoTimeout = 15 * time.Second
	sttMaxRecentTerms      = 20
)

type sttPhase uint8

const (
	sttIdle sttPhase = iota
	sttStarting
	sttRecording
	sttFinalizing
)

type sttFinalResult struct {
	text    string
	rawText string
	refined bool
}

type sttController struct {
	plugin *Plugin
	client *http.Client

	mu            sync.Mutex
	phase         sttPhase
	level         float64
	lastLevelPush time.Time
	seqGen        uint64
	streamID      string
	draftToken    string
	sessionID     string
	useWS         bool
	endpoint      string
	apiKey        string
	cfg           Config
	ws            *wsConn
	audioCh       chan []byte
	audioClosed   bool
	finalCh       chan sttFinalResult
	wsErrCh       chan error
	hintsCh       chan sttVoiceHints
	sessionHints  sttVoiceHints
	hintsReady    bool
	lastPartial   string
	pcmBuf        bytes.Buffer
	unsubEvent    func()
	cancel        context.CancelFunc
	writerDone    chan struct{}
	readerDone    chan struct{}

	// 动态底噪与静音自动停录状态：确认已有效开口后，按说话长度与拼写形态自适应等待静音定稿。
	noiseFloor      float64
	noiseFrames     int
	recStartedAt    time.Time
	lastVoiceAt     time.Time
	lastChunkAt     time.Time
	spokenDur       time.Duration
	hasSpoken       bool
	silenceAutoStop time.Duration
	noSpeechTimeout time.Duration

	// 同会话近期定稿术语记忆，提升连续多轮纠错与专业词识别准确度。
	recentTerms []string
}

func newSTTController(p *Plugin) *sttController {
	return &sttController{
		plugin:          p,
		client:          &http.Client{Timeout: 30 * time.Second},
		noiseFloor:      sttInitialNoiseFloor,
		silenceAutoStop: sttAutoFinalizeSilence,
		noSpeechTimeout: sttNoSpeechAutoTimeout,
	}
}

func (c *sttController) viewSnapshot() (phase sttPhase, level float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.phase, c.level
}

func (c *sttController) toggle(ctx context.Context, host *pluginsdk.Host, sessionID, gestureToken string) {
	if host == nil {
		return
	}
	c.mu.Lock()
	phase := c.phase
	c.mu.Unlock()

	switch phase {
	case sttIdle:
		c.startRecording(ctx, host, sessionID, gestureToken)
	case sttRecording:
		c.stopAndFinalize(ctx, host)
	case sttStarting, sttFinalizing:
		// 启动建连或收尾精修中忽略重复点击，等待状态切换完成。
	}
}

func (c *sttController) startRecording(ctx context.Context, host *pluginsdk.Host, sessionID, gestureToken string) {
	m := messagesFor(host.Locale())
	cfg := c.plugin.config()
	endpoint, useWS, err := resolveSTTEndpoint(cfg.STTBaseURL, cfg.STTMode)
	if err != nil {
		c.plugin.notify(ctx, host, m.errNeedSTTURL, "", "warning")
		return
	}
	if strings.TrimSpace(gestureToken) == "" {
		c.plugin.notify(ctx, host, m.errSTTFailed, "missing gestureToken", "error")
		return
	}

	// 若正在朗读回复或单词卡，开启语音输入前自动停止播放，防止回声污染麦克风识别。
	c.plugin.tts.stopAll(ctx, host)

	// 立即切换为轻量透明转圈启动态并递增世代号防止并发重入。
	c.mu.Lock()
	if c.phase != sttIdle {
		c.mu.Unlock()
		return
	}
	c.seqGen++
	gen := c.seqGen
	c.phase = sttStarting
	c.level = 0
	c.mu.Unlock()
	c.plugin.publishComposerItem(ctx, host)

	resetStarting := func(title, detail string) {
		c.mu.Lock()
		if c.seqGen == gen && c.phase == sttStarting {
			c.phase = sttIdle
			c.level = 0
		}
		c.mu.Unlock()
		c.plugin.publishComposerItem(context.Background(), host)
		if strings.TrimSpace(title) != "" {
			c.plugin.notify(context.Background(), host, title, detail, "error")
		}
	}

	apiKey := unsealSecret(ctx, host, cfg.STTAPIKeySealed)

	// 1. 凭真实点击/快捷键手势在输入框当前光标处开启浅灰流式草稿会话，获取 streamToken。
	rawBegin, err := host.HostActionWithResult(ctx, uischema.HostAction{
		Kind:         uischema.HostActionDraftInSession,
		Target:       strings.TrimSpace(sessionID),
		GestureToken: strings.TrimSpace(gestureToken),
		Payload:      map[string]any{"mode": "preview_begin"},
	})
	if err != nil {
		resetStarting(m.errSTTFailed, err.Error())
		return
	}
	var beginRes struct {
		SessionID   string `json:"sessionId"`
		StreamToken string `json:"streamToken"`
	}
	if err := json.Unmarshal(rawBegin, &beginRes); err != nil || strings.TrimSpace(beginRes.StreamToken) == "" {
		resetStarting(m.errSTTFailed, "host did not return draft streamToken")
		return
	}

	recCtx, cancel := context.WithCancel(context.Background())
	streamID := fmt.Sprintf("stt-%d", gen)
	now := time.Now()
	hintsCh := make(chan sttVoiceHints, 1)

	c.mu.Lock()
	if c.seqGen != gen || c.phase != sttStarting {
		c.mu.Unlock()
		cancel()
		return
	}
	recentCopy := append([]string(nil), c.recentTerms...)
	c.lastLevelPush = time.Time{}
	c.noiseFloor = sttInitialNoiseFloor
	c.noiseFrames = 0
	c.recStartedAt = now
	c.lastVoiceAt = now
	c.lastChunkAt = now
	c.spokenDur = 0
	c.hasSpoken = false
	c.streamID = streamID
	c.draftToken = beginRes.StreamToken
	c.sessionID = beginRes.SessionID
	c.useWS = useWS
	c.endpoint = endpoint
	c.apiKey = apiKey
	c.cfg = cfg
	c.ws = nil
	c.lastPartial = ""
	c.pcmBuf.Reset()
	c.audioCh = make(chan []byte, sttAudioChanCapacity)
	c.audioClosed = false
	c.finalCh = make(chan sttFinalResult, 1)
	c.wsErrCh = make(chan error, 1)
	c.hintsCh = hintsCh
	c.sessionHints = sttVoiceHints{}
	c.hintsReady = false
	c.writerDone = make(chan struct{})
	c.readerDone = make(chan struct{})
	c.cancel = cancel
	c.mu.Unlock()

	// 异步提取当前会话近期术语热词与轻量上下文（带 250ms 超时预算），不阻塞麦克风启动与首帧录音。
	go func() {
		hintsCh <- extractSessionVoiceHints(recCtx, host, beginRes.SessionID, recentCopy)
	}()

	// 2. 先订阅并立即启动 16kHz 麦克风采集，确保 WS 握手期间用户抢跑开口说的第一个轻声字母
	// 完整缓存在 pre-roll 队列中零切头丢失。
	unsub := host.AudioIO().OnEvent(streamID, func(ev pluginapi.AudioIOEvent) {
		c.handleCaptureEvent(host, gen, ev)
	})
	c.mu.Lock()
	if c.seqGen != gen {
		c.mu.Unlock()
		unsub()
		cancel()
		return
	}
	c.unsubEvent = unsub
	c.mu.Unlock()

	if err := host.AudioIO().CaptureStart(ctx, pluginapi.AudioCaptureStartRequest{
		StreamID:   streamID,
		SampleRate: defaultSTTSampleRate,
		Channels:   1,
		FrameMs:    60,
		HighPass:   true,
	}); err != nil {
		c.abortAndReset(host, gen, m.errMicFailed, err.Error())
		return
	}

	// 3. 若为 WebSocket 模式，在麦克风持续 pre-roll 缓存的同时完成握手；
	// 当对端明确拒绝 WebSocket 升级（400/404/405/426/501，典型于 OpenAI 兼容云端/中转站）时，
	// 无感切换至同源 HTTP /v1/audio/transcriptions 上传模式，沿用已开启的麦克风采集零报错继续录音。
	var ws *wsConn
	if useWS {
		wsURL := appendSTTQueryParams(endpoint, cfg.STTLanguage, cfg.STTModel, cfg.SmartRefineEnabled)
		dialCtx, dialCancel := context.WithTimeout(recCtx, 8*time.Second)
		ws, err = dialWebSocket(dialCtx, wsURL, apiKey)
		dialCancel()
		if err != nil {
			if httpEP, ok := maybeFallbackWSToHTTP(cfg.STTBaseURL, endpoint, err); ok {
				useWS = false
				endpoint = httpEP
				ws = nil
			} else {
				c.abortAndReset(host, gen, m.errSTTFailed, err.Error())
				return
			}
		}
	}

	c.mu.Lock()
	if c.seqGen != gen || c.phase != sttStarting {
		c.mu.Unlock()
		if ws != nil {
			_ = ws.Close()
		}
		return
	}
	c.phase = sttRecording
	c.useWS = useWS
	c.endpoint = endpoint
	if !useWS {
		// 已无感切至 HTTP 整段上传模式，释放未使用的 WS 发送队列（完整音频仍在 c.pcmBuf 中保留）。
		c.closeAudioChanLocked()
	}
	if c.level < 0.06 {
		c.level = 0.06
	}
	if !c.hasSpoken {
		c.recStartedAt = time.Now()
	}
	c.ws = ws
	audioCh := c.audioCh
	finalCh := c.finalCh
	wsErrCh := c.wsErrCh
	writerDone := c.writerDone
	readerDone := c.readerDone
	c.mu.Unlock()

	if useWS && ws != nil {
		go c.runWSWriter(recCtx, gen, ws, cfg, audioCh, hintsCh, writerDone)
		go c.runWSReader(recCtx, host, gen, ws, beginRes.StreamToken, finalCh, wsErrCh, readerDone)
	} else {
		close(writerDone)
		close(readerDone)
	}

	// 4. 立刻切换输入框右侧按钮为红圆 3 柱动态声波。
	c.plugin.publishComposerItem(ctx, host)
}

func (c *sttController) handleCaptureEvent(host *pluginsdk.Host, gen uint64, ev pluginapi.AudioIOEvent) {
	switch ev.Kind {
	case pluginapi.AudioIOEventCaptureChunk:
		pcm, err := base64.StdEncoding.DecodeString(ev.PCM16Base64)
		if err != nil || len(pcm) == 0 {
			return
		}
		pcmRMS, pcmPeak := analyzePCM16Frame(pcm)
		effRMS := max(ev.Level, pcmRMS)
		effPeak := max(ev.Peak, pcmPeak)

		var (
			pushNeed     bool
			autoFinalize bool
		)
		now := time.Now()

		// 因为音频帧发送与 stopAndFinalize 关闭 audioCh 并发发生，所以将非阻塞入队纳入同一锁边界，
		// 彻底杜绝 send on closed channel 竞态，同时在 WS 模式下也保留本地有界完整 PCM 缓冲以供断连降级。
		c.mu.Lock()
		if c.seqGen != gen || (c.phase != sttRecording && c.phase != sttStarting) {
			c.mu.Unlock()
			return
		}
		if c.pcmBuf.Len()+len(pcm) <= sttMaxHTTPBufferBytes {
			c.pcmBuf.Write(pcm)
		}
		if c.useWS && c.audioCh != nil && !c.audioClosed {
			select {
			case c.audioCh <- pcm:
			default:
				// 极端网络阻塞超 30s 缓冲时丢弃最旧帧保实时低延迟，完整音频仍保留在 c.pcmBuf 中。
				select {
				case <-c.audioCh:
				default:
				}
				select {
				case c.audioCh <- pcm:
				default:
				}
			}
		}

		c.level = effRMS
		dt := pcmFrameDuration(len(pcm), ev.SampleRate, ev.Channels)
		if dt <= 0 {
			dt = now.Sub(c.lastChunkAt)
			if dt <= 0 || dt > 250*time.Millisecond {
				dt = 60 * time.Millisecond
			}
		}
		c.lastChunkAt = now

		activeRMS := max(sttMinActiveRMS, c.noiseFloor*2.4+0.006)
		activePeak := max(sttMinActivePeak, c.noiseFloor*4.8+0.016)
		if effRMS >= activeRMS || effPeak >= activePeak {
			c.lastVoiceAt = now
			c.spokenDur += dt
			if c.spokenDur >= sttMinSpokenDuration {
				c.hasSpoken = true
			}
		} else {
			// 在安静帧慢速自适应环境底噪，避免持续说话拉高底噪或风扇声误触发人声。
			if effRMS < activeRMS*0.85 {
				alpha := 0.05
				if c.noiseFrames < 6 {
					alpha = 0.25
				}
				nextFloor := c.noiseFloor*(1-alpha) + effRMS*alpha
				if nextFloor < sttMinNoiseFloor {
					nextFloor = sttMinNoiseFloor
				} else if nextFloor > sttMaxNoiseFloor {
					nextFloor = sttMaxNoiseFloor
				}
				c.noiseFloor = nextFloor
				c.noiseFrames++
			}
			if c.phase == sttRecording {
				silenceLimit := computeAdaptiveSilenceLimit(c.spokenDur, c.lastPartial, c.silenceAutoStop)
				noSpeechLimit := c.noSpeechTimeout
				if noSpeechLimit <= 0 {
					noSpeechLimit = sttNoSpeechAutoTimeout
				}
				if c.hasSpoken && now.Sub(c.lastVoiceAt) >= silenceLimit {
					autoFinalize = true
				} else if !c.hasSpoken && now.Sub(c.recStartedAt) >= noSpeechLimit {
					autoFinalize = true
				}
			}
		}
		if c.phase == sttRecording && now.Sub(c.lastLevelPush) >= sttLevelPublishInterval {
			c.lastLevelPush = now
			pushNeed = true
		}
		c.mu.Unlock()

		if autoFinalize {
			go c.stopAndFinalize(context.Background(), host)
			return
		}
		if pushNeed {
			go c.plugin.publishComposerItem(context.Background(), host)
		}

	case pluginapi.AudioIOEventCaptureError:
		m := messagesFor(host.Locale())
		c.abortAndReset(host, gen, m.errMicFailed, ev.Error)

	case pluginapi.AudioIOEventCaptureEnded:
		c.mu.Lock()
		stillRec := c.seqGen == gen && c.phase == sttRecording
		c.mu.Unlock()
		if stillRec {
			go c.stopAndFinalize(context.Background(), host)
		}
	}
}

func buildWSConfigMessage(cfg Config, hints sttVoiceHints) string {
	payload := struct {
		Type       string   `json:"type"`
		Hotwords   []string `json:"hotwords,omitempty"`
		Context    string   `json:"context,omitempty"`
		Prompt     string   `json:"prompt,omitempty"`
		Language   string   `json:"language,omitempty"`
		SampleRate int      `json:"sample_rate"`
		Refine     bool     `json:"refine"`
	}{
		Type:       "config",
		Hotwords:   hints.Hotwords,
		Context:    strings.TrimSpace(hints.Context),
		Prompt:     strings.TrimSpace(hints.Context),
		Language:   strings.TrimSpace(cfg.STTLanguage),
		SampleRate: defaultSTTSampleRate,
		Refine:     cfg.SmartRefineEnabled,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	return string(raw)
}

func (c *sttController) storeSessionHints(gen uint64, hints sttVoiceHints) {
	c.mu.Lock()
	if c.seqGen == gen {
		c.sessionHints = hints
		c.hintsReady = true
	}
	c.mu.Unlock()
}

func (c *sttController) runWSWriter(
	ctx context.Context,
	gen uint64,
	ws *wsConn,
	cfg Config,
	audioCh <-chan []byte,
	hintsCh <-chan sttVoiceHints,
	done chan struct{},
) {
	defer close(done)
	// 若会话热词在建连期间已就绪，在发送首帧音频前立即下发 config 帧，使流式 ASR 声学层第一时间生效。
	if hintsCh != nil {
		select {
		case h := <-hintsCh:
			c.storeSessionHints(gen, h)
			hintsCh = nil
			if !h.empty() {
				if msg := buildWSConfigMessage(cfg, h); msg != "" {
					if err := ws.WriteText(msg); err != nil {
						return
					}
				}
			}
		default:
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case h := <-hintsCh:
			c.storeSessionHints(gen, h)
			hintsCh = nil
			if !h.empty() {
				if msg := buildWSConfigMessage(cfg, h); msg != "" {
					if err := ws.WriteText(msg); err != nil {
						return
					}
				}
			}
		case pcm, ok := <-audioCh:
			if !ok {
				return
			}
			if len(pcm) > 0 {
				if err := ws.WriteBinary(pcm); err != nil {
					return
				}
			}
		}
	}
}

func (c *sttController) runWSReader(
	ctx context.Context,
	host *pluginsdk.Host,
	gen uint64,
	ws *wsConn,
	draftToken string,
	finalCh chan<- sttFinalResult,
	errCh chan<- error,
	done chan struct{},
) {
	defer close(done)
	for {
		op, payload, err := ws.ReadMessage()
		if err != nil {
			if ctx.Err() == nil {
				select {
				case errCh <- err:
				default:
				}
			}
			return
		}
		if op != wsOpText || len(payload) == 0 {
			continue
		}
		var msg struct {
			Type    string `json:"type"`
			Text    string `json:"text"`
			RawText string `json:"raw_text"`
			RawAlt  string `json:"rawText"`
			Refined bool   `json:"refined"`
			Error   string `json:"error"`
		}
		if json.Unmarshal(payload, &msg) != nil {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(msg.Type)) {
		case "partial":
			txt := msg.Text
			c.mu.Lock()
			valid := c.seqGen == gen && c.phase == sttRecording && txt != c.lastPartial
			if valid {
				c.lastPartial = txt
				if strings.TrimSpace(txt) != "" {
					c.hasSpoken = true
					c.lastVoiceAt = time.Now()
				}
			}
			c.mu.Unlock()
			if valid {
				// 实时浅灰草稿为尽力推送，短暂失败会在下一帧或终稿时覆盖，忽略单帧次生错误。
				_ = host.HostAction(context.Background(), uischema.HostAction{
					Kind: uischema.HostActionDraftInSession,
					Payload: map[string]any{
						"mode":        "preview_update",
						"streamToken": draftToken,
						"text":        txt,
					},
				})
			}
		case "final":
			rawText := strings.TrimSpace(msg.RawText)
			if rawText == "" {
				rawText = strings.TrimSpace(msg.RawAlt)
			}
			select {
			case finalCh <- sttFinalResult{text: msg.Text, rawText: rawText, refined: msg.Refined}:
			default:
			}
			return
		case "error":
			select {
			case errCh <- errors.New(strings.TrimSpace(msg.Error)):
			default:
			}
			return
		}
	}
}

func (c *sttController) closeAudioChanLocked() {
	if c.audioCh != nil && !c.audioClosed {
		c.audioClosed = true
		close(c.audioCh)
	}
	c.audioCh = nil
}

func (c *sttController) stopAndFinalize(ctx context.Context, host *pluginsdk.Host) {
	c.mu.Lock()
	if c.phase != sttRecording {
		c.mu.Unlock()
		return
	}
	c.phase = sttFinalizing
	c.level = 0
	gen := c.seqGen
	streamID := c.streamID
	draftToken := c.draftToken
	useWS := c.useWS
	endpoint := c.endpoint
	apiKey := c.apiKey
	cfg := c.cfg
	ws := c.ws
	finalCh := c.finalCh
	wsErrCh := c.wsErrCh
	hintsCh := c.hintsCh
	writerDone := c.writerDone
	unsub := c.unsubEvent
	c.unsubEvent = nil
	c.closeAudioChanLocked()
	recordedPCM := append([]byte(nil), c.pcmBuf.Bytes()...)
	c.pcmBuf.Reset()
	c.mu.Unlock()

	// 1. 立即切为灰色旋转圆环 + 上方「正在完成...」提示胶囊。
	c.plugin.publishComposerItem(ctx, host)

	// 2. 停止麦克风采集并等待已缓冲尾帧刷完到 WS。
	if unsub != nil {
		unsub()
	}
	if streamID != "" && host != nil {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
		// 停止采集时允许底层流已提前结束，忽略次生停止错误。
		_ = host.AudioIO().CaptureStop(stopCtx, streamID)
		stopCancel()
	}
	if writerDone != nil {
		select {
		case <-writerDone:
		case <-time.After(1500 * time.Millisecond):
		}
	}

	// 3. 在后台等待最终精修定稿并切回静息态，避免阻塞 UI 动作回执。
	go c.finalizeAsync(host, gen, draftToken, useWS, endpoint, apiKey, cfg, ws, finalCh, wsErrCh, hintsCh, recordedPCM)
}

func collectHintsNonBlocking(hintsCh <-chan sttVoiceHints) sttVoiceHints {
	if hintsCh == nil {
		return sttVoiceHints{}
	}
	select {
	case h := <-hintsCh:
		return h
	case <-time.After(80 * time.Millisecond):
		return sttVoiceHints{}
	}
}

func buildWSCommitMessage(refine bool, hints sttVoiceHints) string {
	ctxStr := strings.TrimSpace(hints.Context)
	payload := struct {
		Type     string   `json:"type"`
		Refine   bool     `json:"refine"`
		Hotwords []string `json:"hotwords,omitempty"`
		Context  string   `json:"context,omitempty"`
		Prompt   string   `json:"prompt,omitempty"`
	}{
		Type:     "commit",
		Refine:   refine,
		Hotwords: hints.Hotwords,
		Context:  ctxStr,
		Prompt:   ctxStr,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		if refine {
			return `{"type":"commit","refine":true}`
		}
		return `{"type":"commit","refine":false}`
	}
	return string(raw)
}

func (c *sttController) resolveFinalHints(gen uint64, hintsCh <-chan sttVoiceHints) sttVoiceHints {
	c.mu.Lock()
	var saved sttVoiceHints
	var ready bool
	if c.seqGen == gen {
		saved = c.sessionHints
		ready = c.hintsReady
	}
	c.mu.Unlock()
	if ready {
		return saved
	}
	return collectHintsNonBlocking(hintsCh)
}

func (c *sttController) finalizeAsync(
	host *pluginsdk.Host,
	gen uint64,
	draftToken string,
	useWS bool,
	endpoint, apiKey string,
	cfg Config,
	ws *wsConn,
	finalCh <-chan sttFinalResult,
	wsErrCh <-chan error,
	hintsCh <-chan sttVoiceHints,
	recordedPCM []byte,
) {
	hints := c.resolveFinalHints(gen, hintsCh)
	var (
		finalRes sttFinalResult
		finalErr error
		timedOut bool
	)
	if useWS && ws != nil {
		// commit 发送失败会由后续读取超时或 wsErrCh 捕获并触发 HTTP 整段降级。
		_ = ws.WriteText(buildWSCommitMessage(cfg.SmartRefineEnabled, hints))
		timer := time.NewTimer(sttFinalTimeout)
		defer timer.Stop()
		select {
		case res := <-finalCh:
			finalRes = res
		case err := <-wsErrCh:
			finalErr = err
		case <-timer.C:
			timedOut = true
		}
		_ = ws.Close()

		// WS 中途异常断开或超时未拿到终稿时，若本地保有完整 PCM 音频，自动降级 HTTP 整段补做高精度终稿识别。
		if (finalErr != nil || timedOut) && len(recordedPCM) >= sttMinFallbackPCMBytes {
			if httpEP, ok := deriveHTTPSTTEndpoint(cfg.STTBaseURL, endpoint); ok {
				fbCtx, fbCancel := context.WithTimeout(context.Background(), sttHTTPFallbackTimeout)
				txt, rawTxt, didRefine, err := c.transcribeHTTPWAV(fbCtx, httpEP, apiKey, cfg, recordedPCM, hints)
				fbCancel()
				if err == nil {
					finalRes = sttFinalResult{text: txt, rawText: rawTxt, refined: didRefine}
					finalErr = nil
					timedOut = false
				}
			}
		}
	} else {
		if len(recordedPCM) > 0 {
			reqCtx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			txt, rawTxt, didRefine, err := c.transcribeHTTPWAV(reqCtx, endpoint, apiKey, cfg, recordedPCM, hints)
			cancel()
			finalRes = sttFinalResult{text: txt, rawText: rawTxt, refined: didRefine}
			finalErr = err
		}
	}

	c.mu.Lock()
	if c.seqGen != gen {
		c.mu.Unlock()
		return
	}
	fallbackPartial := c.lastPartial
	c.mu.Unlock()

	finalText := guardRefinedTranscript(finalRes.text, finalRes.rawText, fallbackPartial, finalRes.refined)
	if cfg.SmartRefineEnabled && !finalRes.refined && finalText != "" {
		finalText = c.refineTranscriptFallback(host, cfg, finalText, hints)
	}
	if finalText != "" {
		c.recordRecentTerms(finalText)
	}

	c.mu.Lock()
	if c.seqGen != gen {
		c.mu.Unlock()
		return
	}
	cancel := c.cancel
	c.phase = sttIdle
	c.level = 0
	c.streamID = ""
	c.draftToken = ""
	c.ws = nil
	c.cancel = nil
	c.hintsCh = nil
	c.lastPartial = ""
	c.mu.Unlock()

	if cancel != nil {
		cancel()
	}

	if host != nil {
		// 将输入框浅灰临时草稿定稿为深色正式文字（若空则干净撤回），绝不自动发送。
		mode := "preview_cancel"
		if strings.TrimSpace(finalText) != "" {
			mode = "preview_commit"
		}
		_ = host.HostAction(context.Background(), uischema.HostAction{
			Kind: uischema.HostActionDraftInSession,
			Payload: map[string]any{
				"mode":        mode,
				"streamToken": draftToken,
				"text":        finalText,
			},
		})

		c.plugin.publishComposerItem(context.Background(), host)
		if finalErr != nil && strings.TrimSpace(finalText) == "" {
			m := messagesFor(host.Locale())
			c.plugin.notify(context.Background(), host, m.errSTTFailed, finalErr.Error(), "error")
		}
	}
}

func (c *sttController) recordRecentTerms(text string) {
	terms := extractHotwordsFromText(text, 6)
	if len(terms) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, t := range terms {
		low := strings.ToLower(t)
		exists := false
		for i, old := range c.recentTerms {
			if strings.ToLower(old) == low {
				// 移到队尾保持最近活跃。
				c.recentTerms = append(append(c.recentTerms[:i], c.recentTerms[i+1:]...), t)
				exists = true
				break
			}
		}
		if !exists {
			c.recentTerms = append(c.recentTerms, t)
		}
	}
	if len(c.recentTerms) > sttMaxRecentTerms {
		c.recentTerms = append([]string(nil), c.recentTerms[len(c.recentTerms)-sttMaxRecentTerms:]...)
	}
}

func (c *sttController) abortAndReset(host *pluginsdk.Host, gen uint64, title, detail string) {
	c.mu.Lock()
	if c.seqGen != gen {
		c.mu.Unlock()
		return
	}
	streamID := c.streamID
	draftToken := c.draftToken
	ws := c.ws
	unsub := c.unsubEvent
	cancel := c.cancel
	c.phase = sttIdle
	c.level = 0
	c.streamID = ""
	c.draftToken = ""
	c.ws = nil
	c.unsubEvent = nil
	c.cancel = nil
	c.hintsCh = nil
	c.closeAudioChanLocked()
	c.lastPartial = ""
	c.pcmBuf.Reset()
	c.mu.Unlock()

	if unsub != nil {
		unsub()
	}
	if cancel != nil {
		cancel()
	}
	if ws != nil {
		_ = ws.Close()
	}
	if streamID != "" && host != nil {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = host.AudioIO().CaptureStop(stopCtx, streamID)
		stopCancel()
	}
	if draftToken != "" && host != nil {
		_ = host.HostAction(context.Background(), uischema.HostAction{
			Kind: uischema.HostActionDraftInSession,
			Payload: map[string]any{
				"mode":        "preview_cancel",
				"streamToken": draftToken,
			},
		})
	}
	if host != nil {
		c.plugin.publishComposerItem(context.Background(), host)
		if strings.TrimSpace(title) != "" {
			c.plugin.notify(context.Background(), host, title, detail, "error")
		}
	}
}

func (c *sttController) shutdown(host *pluginsdk.Host) {
	c.cancelIfActive(host)
}

// cancelIfActive 在即将播放 TTS（回复长文或单词卡发音）或插件停用时主动中止活跃录音并撤回未定稿草稿，
// 防止扬声器播放声音回灌麦克风污染输入框。
func (c *sttController) cancelIfActive(host *pluginsdk.Host) {
	c.mu.Lock()
	gen := c.seqGen
	active := c.phase != sttIdle
	c.mu.Unlock()
	if active {
		c.abortAndReset(host, gen, "", "")
	}
}

func pcmFrameDuration(numBytes, sampleRate, channels int) time.Duration {
	if numBytes <= 0 {
		return 0
	}
	if sampleRate <= 0 {
		sampleRate = defaultSTTSampleRate
	}
	if channels <= 0 {
		channels = 1
	}
	bytesPerSec := int64(sampleRate * channels * 2)
	if bytesPerSec <= 0 {
		return 0
	}
	return time.Duration(int64(numBytes) * int64(time.Second) / bytesPerSec)
}

func (c *sttController) transcribeHTTPWAV(
	ctx context.Context,
	endpoint, apiKey string,
	cfg Config,
	pcm16 []byte,
	hints sttVoiceHints,
) (text, rawText string, refined bool, err error) {
	wav := encodePCM16ToWAV(pcm16, defaultSTTSampleRate, 1)
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "speech.wav")
	if err != nil {
		return "", "", false, err
	}
	if _, err := fw.Write(wav); err != nil {
		return "", "", false, err
	}
	_ = mw.WriteField("model", cfg.STTModel)
	if cfg.STTLanguage != "" {
		_ = mw.WriteField("language", cfg.STTLanguage)
	}
	strictCloud := isCloudHTTPOnlySTTHost(endpoint)
	if strictCloud {
		// 严格 OpenAI/硅基流动/Groq 云端接口仅接受标准 multipart 字段：把热词与上下文优雅合入 prompt。
		if prompt := buildCloudSTTPrompt(hints); prompt != "" {
			_ = mw.WriteField("prompt", prompt)
		}
	} else {
		if cfg.SmartRefineEnabled {
			_ = mw.WriteField("refine", "1")
		} else {
			_ = mw.WriteField("refine", "0")
		}
		if len(hints.Hotwords) > 0 {
			_ = mw.WriteField("hotwords", strings.Join(hints.Hotwords, ","))
		}
		if ctxStr := strings.TrimSpace(hints.Context); ctxStr != "" {
			_ = mw.WriteField("context", ctxStr)
			_ = mw.WriteField("prompt", ctxStr)
		}
	}
	if err := mw.Close(); err != nil {
		return "", "", false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &body)
	if err != nil {
		return "", "", false, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return "", "", false, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", "", false, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", false, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out struct {
		Text    string `json:"text"`
		RawText string `json:"raw_text"`
		RawAlt  string `json:"rawText"`
		Refined bool   `json:"refined"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return strings.TrimSpace(string(raw)), "", false, nil
	}
	rawOut := strings.TrimSpace(out.RawText)
	if rawOut == "" {
		rawOut = strings.TrimSpace(out.RawAlt)
	}
	return strings.TrimSpace(out.Text), rawOut, out.Refined, nil
}

// shouldFallbackWSUpgradeToHTTP 报告 WS 握手失败是否因服务端不支持 WebSocket 升级（典型于云端 OpenAI 兼容网关）。
func shouldFallbackWSUpgradeToHTTP(err error) bool {
	var uerr *wsUpgradeError
	if !errors.As(err, &uerr) {
		return false
	}
	switch uerr.StatusCode {
	case http.StatusBadRequest,
		http.StatusNotFound,
		http.StatusMethodNotAllowed,
		http.StatusUpgradeRequired,
		http.StatusNotImplemented:
		return true
	default:
		return false
	}
}

func maybeFallbackWSToHTTP(baseURL, wsEndpoint string, dialErr error) (string, bool) {
	if !shouldFallbackWSUpgradeToHTTP(dialErr) {
		return "", false
	}
	return deriveHTTPSTTEndpoint(baseURL, wsEndpoint)
}

func buildCloudSTTPrompt(hints sttVoiceHints) string {
	var parts []string
	if len(hints.Hotwords) > 0 {
		limit := min(len(hints.Hotwords), 16)
		parts = append(parts, "Key terms: "+strings.Join(hints.Hotwords[:limit], ", ")+".")
	}
	if ctxStr := strings.TrimSpace(hints.Context); ctxStr != "" {
		parts = append(parts, ctxStr)
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

// deriveHTTPSTTEndpoint 从配置的 STT 地址或当前 WS 地址派生同源 HTTP /v1/audio/transcriptions 兜底地址。
func deriveHTTPSTTEndpoint(baseURL, wsEndpoint string) (string, bool) {
	candidate := strings.TrimSpace(wsEndpoint)
	if candidate == "" {
		candidate = strings.TrimSpace(baseURL)
	}
	if candidate == "" {
		return "", false
	}
	u, err := url.Parse(candidate)
	if err != nil || u.Host == "" {
		return "", false
	}
	switch u.Scheme {
	case "ws":
		u.Scheme = "http"
	case "wss":
		u.Scheme = "https"
	case "http", "https":
	default:
		return "", false
	}
	u.RawQuery = ""
	low := strings.ToLower(strings.TrimRight(u.Path, "/"))
	switch {
	case strings.HasSuffix(low, "/v1/audio/stream"):
		u.Path = u.Path[:len(low)-len("/v1/audio/stream")] + "/v1/audio/transcriptions"
	case strings.HasSuffix(low, "/audio/stream"):
		u.Path = u.Path[:len(low)-len("/audio/stream")] + "/audio/transcriptions"
	case strings.HasSuffix(low, "/v1"):
		u.Path = u.Path[:len(low)] + "/audio/transcriptions"
	case low == "":
		u.Path = "/v1/audio/transcriptions"
	case strings.HasSuffix(low, "/audio/transcriptions"):
	default:
		u.Path = "/v1/audio/transcriptions"
	}
	return u.String(), true
}

func encodePCM16ToWAV(pcm16 []byte, sampleRate, channels int) []byte {
	dataLen := uint32(len(pcm16))
	byteRate := uint32(sampleRate * channels * 2)
	blockAlign := uint16(channels * 2)
	out := make([]byte, 44+len(pcm16))
	copy(out[0:4], "RIFF")
	binary.LittleEndian.PutUint32(out[4:8], 36+dataLen)
	copy(out[8:12], "WAVE")
	copy(out[12:16], "fmt ")
	binary.LittleEndian.PutUint32(out[16:20], 16)
	binary.LittleEndian.PutUint16(out[20:22], 1) // PCM
	binary.LittleEndian.PutUint16(out[22:24], uint16(channels))
	binary.LittleEndian.PutUint32(out[24:28], uint32(sampleRate))
	binary.LittleEndian.PutUint32(out[28:32], byteRate)
	binary.LittleEndian.PutUint16(out[32:34], blockAlign)
	binary.LittleEndian.PutUint16(out[34:36], 16)
	copy(out[36:40], "data")
	binary.LittleEndian.PutUint32(out[40:44], dataLen)
	copy(out[44:], pcm16)
	return out
}

func appendSTTQueryParams(rawURL, lang, model string, refine bool) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	q := u.Query()
	if strings.TrimSpace(lang) != "" && q.Get("language") == "" {
		q.Set("language", strings.TrimSpace(lang))
	}
	if strings.TrimSpace(model) != "" && q.Get("model") == "" {
		q.Set("model", strings.TrimSpace(model))
	}
	if q.Get("refine") == "" {
		if refine {
			q.Set("refine", "1")
		} else {
			q.Set("refine", "0")
		}
	}
	if q.Get("sample_rate") == "" {
		q.Set("sample_rate", fmt.Sprintf("%d", defaultSTTSampleRate))
	}
	u.RawQuery = q.Encode()
	return u.String()
}
