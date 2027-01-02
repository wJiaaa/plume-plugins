// tts.go 实现 AI 回复定位提取、OpenAI 兼容真流式 TTS 请求、WAV/PCM16 自动解码喂流、
// 暂停/续播/跨消息切换以及回复底栏激活态同步。
package voice

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	ttsFirstChunkMinBytes      = 4 * 1024
	ttsStreamCoalesceBytes     = 24 * 1024
	ttsStreamChunkBytes        = 32 * 1024
	ttsSentenceGapMs           = 110
	ttsMaxPCMCacheBytes        = 32 * 1024 * 1024
	ttsEnergyRepublishInterval = 130 * time.Millisecond
)

type ttsPhase uint8

const (
	ttsIdle ttsPhase = iota
	ttsPlaying
	ttsPaused
)

type cachedPCMItem struct {
	pcm        []byte
	sampleRate int
	channels   int
}

type ttsTimelineSpan struct {
	itemIdx       int
	startMs       float64
	endMs         float64
	speechStartMs float64
	speechEndMs   float64
	finalized     bool
}

type ttsController struct {
	plugin *Plugin
	client *http.Client

	mu           sync.Mutex
	phase        ttsPhase
	activeTarget string
	activeSessID string
	activeShort  bool
	streamID     string
	seqGen       uint64
	cancel       context.CancelFunc
	unsubEvent   func()

	// 当前朗读计划、实时听觉时间轴与有界 PCM 内存缓存（供拖拽往回跳转 0ms 秒播）。
	plan           []speakPlanItem
	timeline       []ttsTimelineSpan
	pcmCache       map[int]cachedPCMItem
	pcmCacheBytes  int
	shortCache     *shortTextPCMCache
	curItemIdx     int
	curUnitIdx     int
	curEnergy      float64
	lastEnergyPush time.Time
	lastPubItem    int
	lastPubUnit    int
	lastPubEnergy  float64
	lastPubDimmed  bool
}

func newTTSController(p *Plugin) *ttsController {
	return &ttsController{
		plugin: p,
		client: &http.Client{
			Timeout: 0, // 流式响应由每次播放上下文 cancel 控制，避免长文朗读被全局超时误斩。
		},
		shortCache:  newShortTextPCMCache(ttsMaxShortCacheEntries, ttsMaxShortCacheBytes),
		lastPubItem: -1,
		lastPubUnit: -1,
	}
}

func (c *ttsController) activeReplyState() (sessionID, target string, phase ttsPhase) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.activeSessID, c.activeTarget, c.phase
}

func (c *ttsController) activeReplySnapshot(locale string) (sessionID, target string, phase ttsPhase, hl *uischema.ReplyHighlightSpec) {
	c.mu.Lock()
	defer c.mu.Unlock()
	sessionID = c.activeSessID
	target = c.activeTarget
	phase = c.phase
	if phase == ttsIdle || target == "" || target == "preview:sample" || c.activeShort || len(c.plan) == 0 {
		return sessionID, target, phase, nil
	}
	idx := c.curItemIdx
	if idx < 0 {
		idx = 0
	}
	if idx >= len(c.plan) {
		idx = len(c.plan) - 1
	}
	m := messagesFor(locale)
	it := c.plan[idx]
	paused := phase == ttsPaused
	spec := &uischema.ReplyHighlightSpec{
		SessionID:          sessionID,
		MessageSeq:         it.MessageSeq,
		Sentence:           it.Sentence,
		SentenceOccurrence: it.SentenceOcc,
		BlockKind:          it.BlockKind,
		BlockIndex:         it.BlockIndex,
		BlockBadge:         it.badgeText(m, paused),
		Summary:            it.Summary,
		Energy:             clamp01Float(c.curEnergy),
		Dimmed:             paused,
		Seekable:           true,
		DragTip:            m.dragHighlightTip,
	}
	if len(it.Units) > 0 {
		uIdx := c.curUnitIdx
		if uIdx < 0 {
			uIdx = 0
		}
		if uIdx >= len(it.Units) {
			uIdx = len(it.Units) - 1
		}
		spec.Focus = it.Units[uIdx].Text
		spec.FocusOccurrence = it.Units[uIdx].Occ
	}
	limit := min(len(c.plan), uischema.MaxReplyHighlightAnchors)
	anchors := make([]uischema.ReplyHighlightAnchor, 0, limit)
	for i := 0; i < limit; i++ {
		anchors = append(anchors, c.plan[i].toAnchor(m))
	}
	spec.Anchors = anchors
	return sessionID, target, phase, spec
}

func clamp01Float(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 0
	}
	if v >= 1 {
		return 1
	}
	return v
}

type stopStreamOpts struct {
	clearPlan bool
	publish   bool
}

func (c *ttsController) stopAll(ctx context.Context, host *pluginsdk.Host) {
	c.stopStreamInternal(ctx, host, stopStreamOpts{clearPlan: true, publish: true})
}

func (c *ttsController) stopStreamInternal(ctx context.Context, host *pluginsdk.Host, opts stopStreamOpts) {
	c.mu.Lock()
	cancel := c.cancel
	unsub := c.unsubEvent
	oldStream := c.streamID
	wasActive := c.phase != ttsIdle
	c.phase = ttsIdle
	c.streamID = ""
	c.cancel = nil
	c.unsubEvent = nil
	c.timeline = nil
	if opts.clearPlan {
		c.activeTarget = ""
		c.activeSessID = ""
		c.activeShort = false
		c.plan = nil
		c.pcmCache = nil
		c.pcmCacheBytes = 0
		c.curItemIdx = 0
		c.curUnitIdx = 0
		c.curEnergy = 0
		c.lastPubItem = -1
		c.lastPubUnit = -1
	}
	c.seqGen++
	c.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if unsub != nil {
		unsub()
	}
	if oldStream != "" && host != nil {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = host.AudioIO().PlayStop(stopCtx, oldStream)
		stopCancel()
	}
	if opts.publish && opts.clearPlan && wasActive && host != nil {
		c.plugin.publishReplyAction(ctx, host)
	}
}

func (c *ttsController) toggleReply(ctx context.Context, host *pluginsdk.Host, sessionID, target string) {
	sessionID = strings.TrimSpace(sessionID)
	target = strings.TrimSpace(target)
	if host == nil {
		return
	}
	m := messagesFor(host.Locale())

	c.mu.Lock()
	sameTarget := target != "" && target == c.activeTarget && (sessionID == "" || sessionID == c.activeSessID)
	curPhase := c.phase
	curStream := c.streamID
	c.mu.Unlock()

	if sameTarget && curPhase == ttsPlaying && curStream != "" {
		if err := host.AudioIO().PlayPause(ctx, curStream); err == nil {
			c.mu.Lock()
			if c.streamID == curStream && c.phase == ttsPlaying {
				c.phase = ttsPaused
			}
			c.mu.Unlock()
			c.plugin.publishReplyAction(ctx, host)
			return
		}
	}
	if sameTarget && curPhase == ttsPaused && curStream != "" {
		if err := host.AudioIO().PlayResume(ctx, curStream); err == nil {
			c.mu.Lock()
			if c.streamID == curStream && c.phase == ttsPaused {
				c.phase = ttsPlaying
			}
			c.mu.Unlock()
			c.plugin.publishReplyAction(ctx, host)
			return
		}
	}

	cfg := c.plugin.config()
	endpoint, err := resolveTTSEndpoint(cfg.TTSBaseURL)
	if err != nil {
		c.plugin.notify(ctx, host, m.errNeedTTSURL, "", "warning")
		return
	}

	sources, resolvedSID, err := c.fetchTargetReplySources(ctx, host, sessionID, target)
	if err != nil {
		c.plugin.notify(ctx, host, m.errTTSFailed, err.Error(), "error")
		return
	}
	plan := BuildSpeakPlan(sources)
	if len(plan) == 0 {
		c.plugin.notify(ctx, host, m.errNoReplyText, "", "info")
		return
	}

	c.startPlanPlayback(host, endpoint, cfg, resolvedSID, target, plan, 0, false)
}

// seekToAnchor 响应用户拖拽高亮松手后的跳转请求（target 形如 "seek:seq:2:seg:0" 或 "seek:seg:0"）：
// 命中当前朗读计划时保留已合成 PCM 内存缓存实现往回拖 0ms 秒播，否则回落拉取回复并从目标锚点起播。
func (c *ttsController) seekToAnchor(ctx context.Context, host *pluginsdk.Host, sessionID, rawTarget string) {
	if host == nil {
		return
	}
	rest, ok := strings.CutPrefix(strings.TrimSpace(rawTarget), "seek:")
	if !ok || rest == "" {
		return
	}
	// 解析可选回复目标与锚点 ID（形如 "seq:2:seg:0" 或 "seg:0"）。
	var targetReply, anchorID string
	if idx := strings.LastIndex(rest, ":seg:"); idx >= 0 {
		targetReply = rest[:idx]
		anchorID = rest[idx+1:]
	} else {
		anchorID = rest
	}
	anchorID = strings.TrimSpace(anchorID)
	if anchorID == "" {
		return
	}

	cfg := c.plugin.config()
	m := messagesFor(host.Locale())
	endpoint, err := resolveTTSEndpoint(cfg.TTSBaseURL)
	if err != nil {
		c.plugin.notify(ctx, host, m.errNeedTTSURL, "", "warning")
		return
	}

	c.mu.Lock()
	reusePlan := len(c.plan) > 0 &&
		(targetReply == "" || targetReply == c.activeTarget) &&
		(sessionID == "" || c.activeSessID == "" || sessionID == c.activeSessID)
	var (
		plan      []speakPlanItem
		activeSID string
		activeTgt string
		startIdx  = -1
	)
	if reusePlan {
		plan = c.plan
		activeSID = c.activeSessID
		activeTgt = c.activeTarget
		for i := range plan {
			if plan[i].ID == anchorID {
				startIdx = i
				break
			}
		}
	}
	c.mu.Unlock()

	if reusePlan && startIdx >= 0 {
		if activeSID == "" {
			activeSID = strings.TrimSpace(sessionID)
		}
		c.startPlanPlayback(host, endpoint, cfg, activeSID, activeTgt, plan, startIdx, true)
		return
	}

	if targetReply == "" {
		return
	}
	sources, resolvedSID, err := c.fetchTargetReplySources(ctx, host, sessionID, targetReply)
	if err != nil {
		c.plugin.notify(ctx, host, m.errTTSFailed, err.Error(), "error")
		return
	}
	freshPlan := BuildSpeakPlan(sources)
	if len(freshPlan) == 0 {
		return
	}
	freshIdx := 0
	for i := range freshPlan {
		if freshPlan[i].ID == anchorID {
			freshIdx = i
			break
		}
	}
	c.startPlanPlayback(host, endpoint, cfg, resolvedSID, targetReply, freshPlan, freshIdx, false)
}

func (c *ttsController) previewSample(ctx context.Context, host *pluginsdk.Host) {
	if host == nil {
		return
	}
	m := messagesFor(host.Locale())
	cfg := c.plugin.config()
	endpoint, err := resolveTTSEndpoint(cfg.TTSBaseURL)
	if err != nil {
		c.plugin.notify(ctx, host, m.errNeedTTSURL, "", "warning")
		return
	}
	c.startPlanPlayback(host, endpoint, cfg, "", "preview:sample", []speakPlanItem{{ID: "seg:0", SpeakText: m.sampleText}}, 0, false)
}

func (c *ttsController) startPlanPlayback(
	host *pluginsdk.Host,
	endpoint string,
	cfg Config,
	sessionID, target string,
	plan []speakPlanItem,
	startIdx int,
	keepCache bool,
) {
	if startIdx < 0 || startIdx >= len(plan) {
		startIdx = 0
	}
	// 起播长文回复前先停止活跃语音输入，避免扬声器声音回灌麦克风；
	// 同时静默回收旧播放流，由下方直接原子发布新 ActiveTarget，避免跨条切播出现闪灭帧。
	if c.plugin != nil && c.plugin.stt != nil {
		c.plugin.stt.cancelIfActive(host)
	}
	c.stopStreamInternal(context.Background(), host, stopStreamOpts{clearPlan: !keepCache, publish: false})

	playCtx, cancel := context.WithCancel(context.Background())
	c.mu.Lock()
	c.seqGen++
	gen := c.seqGen
	streamID := fmt.Sprintf("tts-%d", gen)
	c.phase = ttsPlaying
	c.activeSessID = sessionID
	c.activeTarget = target
	c.activeShort = false
	c.streamID = streamID
	c.cancel = cancel
	c.plan = plan
	c.timeline = nil
	if !keepCache || c.pcmCache == nil {
		c.pcmCache = make(map[int]cachedPCMItem, len(plan))
		c.pcmCacheBytes = 0
	}
	c.curItemIdx = startIdx
	c.curUnitIdx = 0
	c.curEnergy = 0.48
	c.lastPubItem = startIdx
	c.lastPubUnit = 0
	c.lastPubEnergy = 0.48
	c.lastPubDimmed = false
	c.lastEnergyPush = time.Now()
	c.mu.Unlock()

	unsub := host.AudioIO().OnEvent(streamID, func(ev pluginapi.AudioIOEvent) {
		switch ev.Kind {
		case pluginapi.AudioIOEventProgress:
			c.handlePlaybackProgress(host, gen, ev.PositionMs, ev.Level)
		case pluginapi.AudioIOEventEnded, pluginapi.AudioIOEventError:
			c.finishGeneration(host, gen, ev.Error)
		}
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

	c.plugin.publishReplyAction(context.Background(), host)

	go c.runPlaybackPipeline(playCtx, host, gen, streamID, endpoint, cfg, plan, startIdx)
}

func (c *ttsController) handlePlaybackProgress(host *pluginsdk.Host, gen uint64, posMs int64, level float64) {
	if host == nil || posMs < 0 {
		return
	}
	now := time.Now()
	pos := float64(posMs)
	shouldPublish := false

	c.mu.Lock()
	if c.seqGen != gen || c.phase != ttsPlaying || c.activeShort || len(c.plan) == 0 {
		c.mu.Unlock()
		return
	}
	itemIdx := c.curItemIdx
	unitIdx := c.curUnitIdx
	if len(c.timeline) > 0 {
		chosen := c.timeline[0]
		for _, sp := range c.timeline {
			chosen = sp
			if pos < sp.endMs {
				break
			}
		}
		itemIdx = chosen.itemIdx
		if itemIdx >= 0 && itemIdx < len(c.plan) {
			units := c.plan[itemIdx].Units
			if len(units) > 0 {
				sStart := chosen.speechStartMs
				sEnd := chosen.speechEndMs
				if !chosen.finalized || sEnd <= sStart {
					sStart = chosen.startMs
					sEnd = max(chosen.endMs, chosen.startMs+350)
				}
				frac := 0.0
				if sEnd > sStart {
					frac = (pos - sStart) / (sEnd - sStart)
				}
				if frac < 0 {
					frac = 0
				}
				if frac > 1 {
					frac = 1
				}
				unitIdx = len(units) - 1
				for ui, u := range units {
					if frac <= u.EndFrac {
						unitIdx = ui
						break
					}
				}
			} else {
				unitIdx = 0
			}
		}
	}
	energy := clamp01Float(level)
	// 同一句流式下载未完时时长可能微调增长，强制句内词焦点严格单调推进永不倒车抽风。
	if itemIdx == c.curItemIdx && unitIdx < c.curUnitIdx {
		unitIdx = c.curUnitIdx
	}
	c.curItemIdx = itemIdx
	c.curUnitIdx = unitIdx
	c.curEnergy = energy

	posChanged := itemIdx != c.lastPubItem || unitIdx != c.lastPubUnit || c.lastPubDimmed
	energyChanged := math.Abs(energy-c.lastPubEnergy) >= 0.09 && now.Sub(c.lastEnergyPush) >= ttsEnergyRepublishInterval
	if posChanged || energyChanged {
		c.lastPubItem = itemIdx
		c.lastPubUnit = unitIdx
		c.lastPubEnergy = energy
		c.lastPubDimmed = false
		c.lastEnergyPush = now
		shouldPublish = true
	}
	c.mu.Unlock()

	if shouldPublish {
		c.plugin.scheduleReplyActionPublish(host)
	}
}

func isRetryableQuotaErr(err error) (bool, time.Duration) {
	if err == nil {
		return false, 0
	}
	var perr *pluginapi.Error
	if errors.As(err, &perr) {
		if perr.Code == pluginapi.CodeQuotaExceeded || perr.Retryable {
			d := time.Duration(perr.RetryAfterMs) * time.Millisecond
			if d < 60*time.Millisecond {
				d = 80 * time.Millisecond
			}
			if d > 400*time.Millisecond {
				d = 400 * time.Millisecond
			}
			return true, d
		}
	}
	low := strings.ToLower(err.Error())
	if strings.Contains(low, "quota_exceeded") || strings.Contains(low, "rate limit") {
		return true, 120 * time.Millisecond
	}
	return false, 0
}

func isBenignStreamCancelErr(ctx context.Context, err error) bool {
	if err == nil {
		return true
	}
	if ctx != nil && ctx.Err() != nil {
		return true
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "context canceled") ||
		strings.Contains(low, "stream not found") ||
		strings.Contains(low, "stream closed") ||
		strings.Contains(low, "already closed")
}

func playWriteWithRetry(ctx context.Context, host *pluginsdk.Host, streamID string, pcm []byte) error {
	const maxChunk = pluginapi.MaxAudioIOChunkBytes
	for off := 0; off < len(pcm); off += maxChunk {
		end := min(len(pcm), off+maxChunk)
		part := pcm[off:end]
		var lastErr error
		for attempt := 0; attempt < 6; attempt++ {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			err := host.AudioIO().PlayWrite(ctx, streamID, part)
			if err == nil {
				lastErr = nil
				break
			}
			lastErr = err
			retry, wait := isRetryableQuotaErr(err)
			if !retry {
				return err
			}
			t := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				t.Stop()
				return ctx.Err()
			case <-t.C:
			}
		}
		if lastErr != nil {
			return lastErr
		}
	}
	return nil
}

func (c *ttsController) finishGeneration(host *pluginsdk.Host, gen uint64, errMsg string) {
	c.mu.Lock()
	if c.seqGen != gen {
		c.mu.Unlock()
		return
	}
	unsub := c.unsubEvent
	cancel := c.cancel
	c.phase = ttsIdle
	c.activeTarget = ""
	c.activeSessID = ""
	c.activeShort = false
	c.streamID = ""
	c.cancel = nil
	c.unsubEvent = nil
	c.plan = nil
	c.timeline = nil
	c.pcmCache = nil
	c.pcmCacheBytes = 0
	c.curItemIdx = 0
	c.curUnitIdx = 0
	c.curEnergy = 0
	c.lastPubItem = -1
	c.lastPubUnit = -1
	c.mu.Unlock()

	if unsub != nil {
		unsub()
	}
	if cancel != nil {
		cancel()
	}
	if host != nil {
		c.plugin.publishReplyAction(context.Background(), host)
		if strings.TrimSpace(errMsg) != "" {
			m := messagesFor(host.Locale())
			c.plugin.notify(context.Background(), host, m.errTTSFailed, errMsg, "error")
		}
	}
}

func (c *ttsController) runPlaybackPipeline(
	ctx context.Context,
	host *pluginsdk.Host,
	gen uint64,
	streamID, endpoint string,
	cfg Config,
	plan []speakPlanItem,
	startIdx int,
) {
	apiKey := unsealSecret(ctx, host, cfg.TTSAPIKeySealed)
	opened := false
	sampleRate := inferDefaultTTSSampleRate(endpoint, cfg.TTSModel)
	if cfg.TTSSampleRate >= pluginapi.MinAudioSampleRate && cfg.TTSSampleRate <= pluginapi.MaxAudioSampleRate {
		sampleRate = cfg.TTSSampleRate
	}
	channels := 1
	var cursorMs float64

	openPlayerOnce := func(sr, ch int) error {
		if opened {
			return nil
		}
		if sr >= pluginapi.MinAudioSampleRate && sr <= pluginapi.MaxAudioSampleRate {
			sampleRate = sr
		}
		if ch == 1 || ch == 2 {
			channels = ch
		}
		err := host.AudioIO().PlayOpen(ctx, pluginapi.AudioPlayOpenRequest{
			StreamID:       streamID,
			SampleRate:     sampleRate,
			Channels:       channels,
			Volume:         1.0,
			Speed:          cfg.TTSSpeed,
			PreservesPitch: true,
		})
		if err == nil {
			opened = true
		}
		return err
	}

	writeCached := func(pcm []byte) error {
		return playWriteWithRetry(ctx, host, streamID, pcm)
	}

	var firstErr error
	for idx := startIdx; idx < len(plan); idx++ {
		if ctx.Err() != nil {
			return
		}
		it := plan[idx]
		segStartMs := cursorMs

		c.mu.Lock()
		cached, hasCached := c.pcmCache[idx]
		c.mu.Unlock()

		var segPCM []byte
		if hasCached && len(cached.pcm) > 0 && (!opened || (cached.sampleRate == sampleRate && cached.channels == channels)) {
			if err := openPlayerOnce(cached.sampleRate, cached.channels); err != nil {
				if ctx.Err() != nil {
					return
				}
				firstErr = err
				break
			}
			speechRelStart, speechRelEnd, durMs := analyzePCM16SpeechBounds(cached.pcm, sampleRate, channels)
			c.upsertTimelineSpan(gen, ttsTimelineSpan{
				itemIdx:       idx,
				startMs:       segStartMs,
				endMs:         segStartMs + durMs,
				speechStartMs: segStartMs + speechRelStart,
				speechEndMs:   segStartMs + speechRelEnd,
				finalized:     true,
			})
			if err := writeCached(cached.pcm); err != nil {
				if ctx.Err() != nil {
					return
				}
				firstErr = err
				break
			}
			cursorMs = segStartMs + durMs
		} else {
			estDurMs := estimateSpeakDurationMs(it.SpeakText, cfg.TTSSpeed)
			c.upsertTimelineSpan(gen, ttsTimelineSpan{
				itemIdx:       idx,
				startMs:       segStartMs,
				endMs:         segStartMs + estDurMs,
				speechStartMs: segStartMs,
				speechEndMs:   segStartMs + estDurMs,
				finalized:     false,
			})
			var segBuf bytes.Buffer
			onPCM := func(chunk []byte) {
				if len(chunk) == 0 {
					return
				}
				if segBuf.Len()+len(chunk) <= ttsMaxPCMCacheBytes/2 {
					_, _ = segBuf.Write(chunk)
				}
				durMs := max(estDurMs, pcmDurationMs(segBuf.Len(), sampleRate, channels))
				c.upsertTimelineSpan(gen, ttsTimelineSpan{
					itemIdx:       idx,
					startMs:       segStartMs,
					endMs:         segStartMs + durMs,
					speechStartMs: segStartMs,
					speechEndMs:   segStartMs + durMs,
					finalized:     false,
				})
			}
			if err := c.streamSingleTTSChunk(ctx, host, streamID, endpoint, apiKey, cfg, it.SpeakText, openPlayerOnce, onPCM); err != nil {
				if ctx.Err() != nil {
					return
				}
				firstErr = err
				break
			}
			segPCM = segBuf.Bytes()
			speechRelStart, speechRelEnd, durMs := analyzePCM16SpeechBounds(segPCM, sampleRate, channels)
			c.upsertTimelineSpan(gen, ttsTimelineSpan{
				itemIdx:       idx,
				startMs:       segStartMs,
				endMs:         segStartMs + durMs,
				speechStartMs: segStartMs + speechRelStart,
				speechEndMs:   segStartMs + speechRelEnd,
				finalized:     true,
			})
			c.storePCMCache(gen, idx, segPCM, sampleRate, channels)
			cursorMs = segStartMs + durMs
		}

		// 句子间补充极短自然气口，避免多句首尾粘连，并将气口时长计入时间轴。
		if opened && idx+1 < len(plan) {
			gapBytes := sampleRate * channels * 2 * ttsSentenceGapMs / 1000
			if gapBytes%2 != 0 {
				gapBytes++
			}
			if gapBytes > 0 && gapBytes <= pluginapi.MaxAudioIOChunkBytes {
				_ = playWriteWithRetry(ctx, host, streamID, make([]byte, gapBytes))
				cursorMs += pcmDurationMs(gapBytes, sampleRate, channels)
			}
		}
	}

	if firstErr != nil {
		if opened {
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = host.AudioIO().PlayStop(stopCtx, streamID)
			stopCancel()
		}
		if isBenignStreamCancelErr(ctx, firstErr) {
			c.finishGeneration(host, gen, "")
			return
		}
		c.finishGeneration(host, gen, firstErr.Error())
		return
	}
	if !opened {
		c.finishGeneration(host, gen, "TTS server returned empty audio stream")
		return
	}
	if err := host.AudioIO().PlayEOF(ctx, streamID); err != nil && !isBenignStreamCancelErr(ctx, err) {
		c.finishGeneration(host, gen, err.Error())
	}
}

func pcmDurationMs(numBytes, sampleRate, channels int) float64 {
	if numBytes <= 0 || sampleRate <= 0 || channels <= 0 {
		return 0
	}
	return float64(numBytes) / float64(sampleRate*channels*2) * 1000.0
}

func (c *ttsController) upsertTimelineSpan(gen uint64, sp ttsTimelineSpan) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seqGen != gen {
		return
	}
	for i := len(c.timeline) - 1; i >= 0; i-- {
		if c.timeline[i].itemIdx == sp.itemIdx {
			c.timeline[i] = sp
			return
		}
	}
	c.timeline = append(c.timeline, sp)
}

func (c *ttsController) storePCMCache(gen uint64, idx int, pcm []byte, sr, ch int) {
	if len(pcm) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seqGen != gen || c.pcmCache == nil {
		return
	}
	if c.pcmCacheBytes+len(pcm) > ttsMaxPCMCacheBytes {
		return
	}
	cp := make([]byte, len(pcm))
	copy(cp, pcm)
	c.pcmCache[idx] = cachedPCMItem{pcm: cp, sampleRate: sr, channels: ch}
	c.pcmCacheBytes += len(cp)
}

func (c *ttsController) streamSingleTTSChunk(
	ctx context.Context,
	host *pluginsdk.Host,
	streamID, endpoint, apiKey string,
	cfg Config,
	text string,
	openPlayer func(sampleRate, channels int) error,
	onPCM func(chunk []byte),
) error {
	primaryFmt := resolveEffectiveTTSFormat(endpoint, cfg)
	formats := []string{primaryFmt}
	if strings.EqualFold(strings.TrimSpace(cfg.TTSFormat), TTSFormatAuto) || strings.TrimSpace(cfg.TTSFormat) == "" {
		if primaryFmt == TTSFormatWAV {
			formats = append(formats, TTSFormatPCM)
		} else {
			formats = append(formats, TTSFormatWAV)
		}
	}
	var lastErr error
	for idx, reqFmt := range formats {
		statusCode, err := c.streamSingleTTSChunkWithFormat(ctx, host, streamID, endpoint, apiKey, cfg, reqFmt, text, openPlayer, onPCM)
		if err == nil {
			return nil
		}
		lastErr = err
		// 仅在 auto 模式下且首轮因音频格式不被云端支持返回 400/415/422 时回落备选格式重试。
		canRetry := idx+1 < len(formats) && (statusCode == http.StatusBadRequest || statusCode == http.StatusUnsupportedMediaType || statusCode == http.StatusUnprocessableEntity)
		if !canRetry {
			return err
		}
	}
	return lastErr
}

func (c *ttsController) streamSingleTTSChunkWithFormat(
	ctx context.Context,
	host *pluginsdk.Host,
	streamID, endpoint, apiKey string,
	cfg Config,
	reqFmt, text string,
	openPlayer func(sampleRate, channels int) error,
	onPCM func(chunk []byte),
) (int, error) {
	reqBody := map[string]any{
		"model":           cfg.TTSModel,
		"voice":           cfg.TTSVoice,
		"input":           text,
		"response_format": reqFmt,
	}
	// 标准 OpenAI/硅基流动/百炼等云端 /v1/audio/speech 原生即流式响应，省略非标准 "stream" 字段以防严格 schema 校验 400。
	if !isStrictOpenAICloudTTSHost(endpoint) {
		reqBody["stream"] = true
	}
	rawBody, err := json.Marshal(reqBody)
	if err != nil {
		return 0, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
	if err != nil {
		return 0, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := c.client.Do(httpReq)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return resp.StatusCode, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(errBody)))
	}

	hdrRate := parseHeaderInt(resp.Header.Get("X-Sample-Rate"))
	if hdrRate == 0 {
		hdrRate = parseHeaderInt(resp.Header.Get("X-Audio-Sample-Rate"))
	}
	if hdrRate == 0 {
		hdrRate = parseContentTypeSampleRate(resp.Header.Get("Content-Type"))
	}
	hdrCh := parseHeaderInt(resp.Header.Get("X-Audio-Channels"))
	if hdrCh != 1 && hdrCh != 2 {
		hdrCh = 1
	}

	fallbackRate := hdrRate
	if cfg.TTSSampleRate >= pluginapi.MinAudioSampleRate && cfg.TTSSampleRate <= pluginapi.MaxAudioSampleRate {
		fallbackRate = cfg.TTSSampleRate
	}
	if fallbackRate == 0 {
		fallbackRate = inferDefaultTTSSampleRate(endpoint, cfg.TTSModel)
	}

	// 读取首段流式嗅探 WAV 头或 raw PCM；首包满足最小门限即刻开播保证低延迟，后续聚合 ~24KB 降低 RPC 频次。
	buf := make([]byte, ttsStreamChunkBytes)
	var pending bytes.Buffer
	var leftover byte
	hasLeftover := false
	firstSent := false
	parser := newWAVStreamParser(fallbackRate, hdrCh)
	playerOpened := false

	flushPending := func(force bool) error {
		if pending.Len() == 0 {
			return nil
		}
		threshold := ttsStreamCoalesceBytes
		if !firstSent {
			threshold = ttsFirstChunkMinBytes
		}
		if !force && pending.Len() < threshold {
			return nil
		}
		chunk := make([]byte, pending.Len())
		copy(chunk, pending.Bytes())
		pending.Reset()
		firstSent = true
		if onPCM != nil {
			onPCM(chunk)
		}
		return playWriteWithRetry(ctx, host, streamID, chunk)
	}

	writeAligned := func(data []byte) error {
		if len(data) == 0 {
			return nil
		}
		if hasLeftover {
			merged := make([]byte, 1+len(data))
			merged[0] = leftover
			copy(merged[1:], data)
			data = merged
			hasLeftover = false
		}
		if len(data)%2 != 0 {
			leftover = data[len(data)-1]
			hasLeftover = true
			data = data[:len(data)-1]
		}
		if len(data) == 0 {
			return nil
		}
		_, _ = pending.Write(data)
		return flushPending(false)
	}

	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			ready, sr, ch, pcmPayload := parser.feed(buf[:n])
			if ready {
				if !playerOpened {
					if err := openPlayer(sr, ch); err != nil {
						return resp.StatusCode, err
					}
					playerOpened = true
				}
				if err := writeAligned(pcmPayload); err != nil {
					return resp.StatusCode, err
				}
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				if !playerOpened {
					if ok, sr, ch, pcmPayload := parser.flushEOF(); ok {
						if err := openPlayer(sr, ch); err != nil {
							return resp.StatusCode, err
						}
						playerOpened = true
						if err := writeAligned(pcmPayload); err != nil {
							return resp.StatusCode, err
						}
					}
				}
				return resp.StatusCode, flushPending(true)
			}
			return resp.StatusCode, rerr
		}
	}
}

// wavStreamParser 跨任意 HTTP 分包流式识别 RIFF WAV 头或原始 PCM：
// 收到前 4 字节非 "RIFF" 立即按 raw PCM 零延迟透传；收到 "RIFF" 则解析任意扩展子块（JUNK/LIST/fact）
// 直到 "fmt " 与 "data"，精准提取真实采样率、声道数与 PCM 数据起点。
type wavStreamParser struct {
	fallbackRate int
	fallbackCh   int
	done         bool
	sampleRate   int
	channels     int
	hdrBuf       []byte
}

const maxWAVHeaderInspectBytes = 64 * 1024

func newWAVStreamParser(fallbackRate, fallbackCh int) *wavStreamParser {
	if fallbackRate < pluginapi.MinAudioSampleRate || fallbackRate > pluginapi.MaxAudioSampleRate {
		fallbackRate = cloudTTSSampleRate
	}
	if fallbackCh != 1 && fallbackCh != 2 {
		fallbackCh = 1
	}
	return &wavStreamParser{
		fallbackRate: fallbackRate,
		fallbackCh:   fallbackCh,
		sampleRate:   fallbackRate,
		channels:     fallbackCh,
	}
}

func (p *wavStreamParser) feed(chunk []byte) (ready bool, sampleRate, channels int, pcm []byte) {
	if p.done {
		return true, p.sampleRate, p.channels, chunk
	}
	p.hdrBuf = append(p.hdrBuf, chunk...)
	if len(p.hdrBuf) < 4 {
		return false, 0, 0, nil
	}
	if string(p.hdrBuf[:4]) != "RIFF" {
		p.done = true
		out := p.hdrBuf
		p.hdrBuf = nil
		return true, p.sampleRate, p.channels, out
	}
	if len(p.hdrBuf) < 12 {
		return false, 0, 0, nil
	}
	if string(p.hdrBuf[8:12]) != "WAVE" {
		p.done = true
		out := p.hdrBuf
		p.hdrBuf = nil
		return true, p.sampleRate, p.channels, out
	}

	sr := p.fallbackRate
	ch := p.fallbackCh
	pos := 12
	for {
		if pos+8 > len(p.hdrBuf) {
			if len(p.hdrBuf) >= maxWAVHeaderInspectBytes {
				break
			}
			return false, 0, 0, nil
		}
		chunkID := string(p.hdrBuf[pos : pos+4])
		chunkSize := uint64(binary.LittleEndian.Uint32(p.hdrBuf[pos+4 : pos+8]))
		pos += 8
		if chunkID == "data" {
			p.done = true
			p.sampleRate = sr
			p.channels = ch
			out := p.hdrBuf[pos:]
			p.hdrBuf = nil
			return true, p.sampleRate, p.channels, out
		}
		if chunkID == "fmt " {
			if uint64(pos)+max(uint64(16), chunkSize) > uint64(len(p.hdrBuf)) {
				if len(p.hdrBuf) >= maxWAVHeaderInspectBytes {
					break
				}
				return false, 0, 0, nil
			}
			parsedCh := int(binary.LittleEndian.Uint16(p.hdrBuf[pos+2 : pos+4]))
			parsedSR := int(binary.LittleEndian.Uint32(p.hdrBuf[pos+4 : pos+8]))
			if parsedCh == 1 || parsedCh == 2 {
				ch = parsedCh
			}
			if parsedSR >= pluginapi.MinAudioSampleRate && parsedSR <= pluginapi.MaxAudioSampleRate {
				sr = parsedSR
			}
		}
		// RIFF 子块按偶数边界对齐；流式异常超大非 data 块保护避免死等。
		advance := chunkSize + (chunkSize & 1)
		if advance > maxWAVHeaderInspectBytes {
			break
		}
		if uint64(pos)+advance > uint64(len(p.hdrBuf)) {
			if len(p.hdrBuf) >= maxWAVHeaderInspectBytes {
				break
			}
			return false, 0, 0, nil
		}
		pos += int(advance)
	}

	p.done = true
	p.sampleRate = sr
	p.channels = ch
	out := p.hdrBuf
	if len(out) >= 44 {
		out = out[44:]
	}
	p.hdrBuf = nil
	return true, p.sampleRate, p.channels, out
}

func (p *wavStreamParser) flushEOF() (ok bool, sampleRate, channels int, pcm []byte) {
	if p.done || len(p.hdrBuf) == 0 {
		return false, 0, 0, nil
	}
	p.done = true
	out := p.hdrBuf
	p.hdrBuf = nil
	if len(out) >= 4 && string(out[:4]) == "RIFF" {
		if len(out) <= 44 {
			return false, 0, 0, nil
		}
		out = out[44:]
	}
	return true, p.sampleRate, p.channels, out
}

func sniffWAVOrRawPCM(first []byte, hdrRate, hdrCh int, model string) (sampleRate, channels int, pcm []byte) {
	fallbackRate := hdrRate
	if fallbackRate == 0 {
		fallbackRate = inferDefaultTTSSampleRate("", model)
	}
	p := newWAVStreamParser(fallbackRate, hdrCh)
	if ready, sr, ch, out := p.feed(first); ready {
		return sr, ch, out
	}
	if ok, sr, ch, out := p.flushEOF(); ok {
		return sr, ch, out
	}
	return p.sampleRate, p.channels, nil
}

func parseContentTypeSampleRate(ct string) int {
	for _, part := range strings.Split(ct, ";") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) != 2 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(kv[0]))
		if k == "rate" || k == "samplerate" || k == "sample_rate" {
			if sr := parseHeaderInt(strings.Trim(kv[1], `"' `)); sr >= pluginapi.MinAudioSampleRate && sr <= pluginapi.MaxAudioSampleRate {
				return sr
			}
		}
	}
	return 0
}

func parseHeaderInt(raw string) int {
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || v <= 0 {
		return 0
	}
	return v
}

type storedSessionMessage struct {
	Seq     int    `json:"seq"`
	Role    string `json:"role"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

func (m storedSessionMessage) isAssistant() bool {
	return strings.EqualFold(strings.TrimSpace(m.Role), "assistant")
}

// isHumanUserBoundary 报告消息是否属于真正的人类用户发言边界（排除仅携带 tool_result 的工具回传消息）。
func (m storedSessionMessage) isHumanUserBoundary() bool {
	if !strings.EqualFold(strings.TrimSpace(m.Role), "user") {
		return false
	}
	if len(m.Content) == 0 {
		return true
	}
	hasToolResult := false
	for _, b := range m.Content {
		if strings.EqualFold(strings.TrimSpace(b.Type), "tool_result") {
			hasToolResult = true
			continue
		}
		if strings.EqualFold(strings.TrimSpace(b.Type), "text") && strings.TrimSpace(b.Text) != "" {
			return true
		}
		if !strings.EqualFold(strings.TrimSpace(b.Type), "text") {
			return true
		}
	}
	return !hasToolResult
}

func (m storedSessionMessage) joinedText() string {
	var parts []string
	for _, b := range m.Content {
		if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n\n")
}

// collectAssistantTurnSources 在已按 seq 升序排列的消息窗口中，提取 targetIdx 所属智能体回复回合的全部正文消息段（含 1-based Seq）。
func collectAssistantTurnSources(msgs []storedSessionMessage, targetIdx int) ([]turnMessageSource, error) {
	if targetIdx < 0 || targetIdx >= len(msgs) {
		return nil, errors.New("target reply not found")
	}
	if msgs[targetIdx].isHumanUserBoundary() {
		return nil, errors.New("target points to a user message, not an assistant reply")
	}
	start := targetIdx
	for start > 0 && !msgs[start-1].isHumanUserBoundary() {
		start--
	}
	end := targetIdx
	for end+1 < len(msgs) && !msgs[end+1].isHumanUserBoundary() {
		end++
	}
	var sources []turnMessageSource
	for i := start; i <= end; i++ {
		if !msgs[i].isAssistant() {
			continue
		}
		if txt := strings.TrimSpace(msgs[i].joinedText()); txt != "" {
			sources = append(sources, turnMessageSource{Seq: msgs[i].Seq, Raw: txt})
		}
	}
	return sources, nil
}

// collectAssistantTurnText 在已按 seq 升序排列的消息窗口中，提取 targetIdx 所属智能体回复回合的全部正文段落：
// 自动跳过工具调用与工具结果块，并严格拦截人类用户发言，绝不误读用户气泡。
func collectAssistantTurnText(msgs []storedSessionMessage, targetIdx int) (string, error) {
	sources, err := collectAssistantTurnSources(msgs, targetIdx)
	if err != nil {
		return "", err
	}
	parts := make([]string, 0, len(sources))
	for _, s := range sources {
		parts = append(parts, s.Raw)
	}
	return strings.Join(parts, "\n\n"), nil
}

func decodeSessionMessages(raws []json.RawMessage) []storedSessionMessage {
	out := make([]storedSessionMessage, 0, len(raws))
	for _, raw := range raws {
		var msg storedSessionMessage
		if json.Unmarshal(raw, &msg) == nil {
			out = append(out, msg)
		}
	}
	return out
}

func (c *ttsController) fetchTargetReplySources(ctx context.Context, host *pluginsdk.Host, sessionID, target string) ([]turnMessageSource, string, error) {
	if sessionID == "" {
		if active, err := host.Sessions().Active(ctx); err == nil {
			sessionID = strings.TrimSpace(active.SessionID)
		}
	}
	if sessionID == "" {
		return nil, "", errors.New("no active session")
	}
	wantSeq := 0
	if rawSeq, ok := strings.CutPrefix(target, "seq:"); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(rawSeq)); err == nil && n > 0 {
			wantSeq = n
		}
	}

	if wantSeq > 0 {
		// 拉取覆盖当前智能体完整多工具回合的局部窗口，确保跳过中间折叠工具行并完整拼接同回合正文。
		winStart := max(0, wantSeq-24)
		page, err := host.Sessions().Messages(ctx, pluginsdk.SessionMessagesRequest{
			SessionID: sessionID,
			Start:     pluginapi.SessionMessagesStartHead,
			Offset:    winStart,
			Limit:     48,
			View:      pluginapi.SessionMessagesViewFull,
		})
		if err == nil {
			msgs := decodeSessionMessages(page.Messages)
			for i := range msgs {
				if msgs[i].Seq == wantSeq {
					srcs, cerr := collectAssistantTurnSources(msgs, i)
					return srcs, sessionID, cerr
				}
			}
		}
	}

	// 兜底从尾部扫描最近消息：有明确 seq 时严格定位该条智能体回复，否则回落最近一轮智能体回复。
	page, err := host.Sessions().Messages(ctx, pluginsdk.SessionMessagesRequest{
		SessionID: sessionID,
		Start:     pluginapi.SessionMessagesStartTail,
		Limit:     60,
		View:      pluginapi.SessionMessagesViewFull,
	})
	if err != nil {
		return nil, sessionID, err
	}
	msgs := decodeSessionMessages(page.Messages)
	if wantSeq > 0 {
		for i := range msgs {
			if msgs[i].Seq == wantSeq {
				srcs, cerr := collectAssistantTurnSources(msgs, i)
				return srcs, sessionID, cerr
			}
		}
		return nil, sessionID, fmt.Errorf("assistant reply seq:%d not found", wantSeq)
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].isAssistant() && strings.TrimSpace(msgs[i].joinedText()) != "" {
			srcs, cerr := collectAssistantTurnSources(msgs, i)
			return srcs, sessionID, cerr
		}
	}
	return nil, sessionID, nil
}
