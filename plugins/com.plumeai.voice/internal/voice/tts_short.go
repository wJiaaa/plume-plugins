// tts_short.go 实现单词卡（Flashcards）等短文本的极速清晰发音、LRU PCM16 内存缓存、
// 再点即停、前缀精准止播以及与长文回复朗读的互斥协调。
package voice

import (
	"bytes"
	"container/list"
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	ttsMaxShortCacheEntries   = 64
	ttsMaxShortCacheBytes     = 16 * 1024 * 1024
	ttsMaxShortCacheItemBytes = 2 * 1024 * 1024
	ttsShortTailPadMs         = 40
	ttsShortSingleChunkRunes  = 420
)

type shortCacheEntry struct {
	key        string
	pcm        []byte
	sampleRate int
	channels   int
}

// shortTextPCMCache 为短文本（如单词卡单词与例句）提供跨播放周期复用的有界 LRU PCM16 缓存，
// 使同一张卡反复点播达到 0ms 零网络延迟秒响；仅在 TTS 配置变更时清空。
type shortTextPCMCache struct {
	mu       sync.Mutex
	maxItems int
	maxBytes int
	curBytes int
	ll       *list.List
	items    map[string]*list.Element
}

func newShortTextPCMCache(maxItems, maxBytes int) *shortTextPCMCache {
	return &shortTextPCMCache{
		maxItems: maxItems,
		maxBytes: maxBytes,
		ll:       list.New(),
		items:    make(map[string]*list.Element, maxItems),
	}
}

func (c *shortTextPCMCache) get(key string) (cachedPCMItem, bool) {
	if c == nil || key == "" {
		return cachedPCMItem{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return cachedPCMItem{}, false
	}
	c.ll.MoveToFront(el)
	ent := el.Value.(*shortCacheEntry)
	cp := make([]byte, len(ent.pcm))
	copy(cp, ent.pcm)
	return cachedPCMItem{pcm: cp, sampleRate: ent.sampleRate, channels: ent.channels}, true
}

func (c *shortTextPCMCache) put(key string, pcm []byte, sampleRate, channels int) {
	if c == nil || key == "" || len(pcm) == 0 || len(pcm) > ttsMaxShortCacheItemBytes || len(pcm) > c.maxBytes {
		return
	}
	cp := make([]byte, len(pcm))
	copy(cp, pcm)

	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		ent := el.Value.(*shortCacheEntry)
		c.curBytes -= len(ent.pcm)
		ent.pcm = cp
		ent.sampleRate = sampleRate
		ent.channels = channels
		c.curBytes += len(cp)
		c.ll.MoveToFront(el)
	} else {
		ent := &shortCacheEntry{key: key, pcm: cp, sampleRate: sampleRate, channels: channels}
		el = c.ll.PushFront(ent)
		c.items[key] = el
		c.curBytes += len(cp)
	}
	for (c.ll.Len() > c.maxItems || c.curBytes > c.maxBytes) && c.ll.Len() > 0 {
		back := c.ll.Back()
		if back == nil {
			break
		}
		ent := back.Value.(*shortCacheEntry)
		delete(c.items, ent.key)
		c.curBytes -= len(ent.pcm)
		c.ll.Remove(back)
	}
}

func (c *shortTextPCMCache) clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ll.Init()
	c.items = make(map[string]*list.Element, c.maxItems)
	c.curBytes = 0
}

// prepareShortSpeakText 清理单词卡单词与例句文本：剥离残余强调符与多余空白，
// 保持纯英文单词与英文例句自然完整，不强行追加中文句号或切碎英文撇号/短句。
func prepareShortSpeakText(raw, kind string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = reHTMLTag.ReplaceAllString(s, " ")
	replacer := strings.NewReplacer(
		"***", "",
		"___", "",
		"**", "",
		"__", "",
		"~~", "",
		"`", "",
	)
	s = replacer.Replace(s)
	s = stripSingleEmphasis(s)

	var b strings.Builder
	b.Grow(len(s))
	prevSpace := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		prevSpace = false
		b.WriteRune(r)
	}
	cleaned := strings.TrimSpace(b.String())
	if strings.EqualFold(strings.TrimSpace(kind), "word") {
		// i18n-exempt: 单词发声剥离尾部中文标点符号（例如 "undermine"），不涉及界面文案。
		cleaned = strings.TrimRight(cleaned, "。，、；：")
	}
	return strings.TrimSpace(cleaned)
}

func shortSpeakCacheKey(endpoint string, cfg Config, kind, text string) string {
	// 播放倍速由宿主音频引擎无级变速实时控制，缓存原始 PCM16 可跨倍速无缝复用。
	return fmt.Sprintf("%s|%s|%s|%s|%d|%s|%s",
		endpoint, cfg.TTSModel, cfg.TTSVoice, cfg.TTSFormat, cfg.TTSSampleRate,
		strings.ToLower(strings.TrimSpace(kind)), text)
}

func (c *ttsController) clearShortCache() {
	c.shortCache.clear()
}

// toggleSpeakText 响应短文本发音动作（如单词卡单词/例句点播）：
// 同一 target 正在播放时再次触发立即停止（不进入暂停态）；不同 target 时无缝停旧起播，并与长文朗读互斥。
func (c *ttsController) toggleSpeakText(ctx context.Context, host *pluginsdk.Host, sessionID, target, text, kind string) {
	if host == nil {
		return
	}
	target = strings.TrimSpace(target)
	sessionID = strings.TrimSpace(sessionID)
	kind = strings.ToLower(strings.TrimSpace(kind))
	if target == "" {
		return
	}

	c.mu.Lock()
	sameActive := c.phase != ttsIdle && c.activeTarget == target
	c.mu.Unlock()
	if sameActive {
		c.stopAll(ctx, host)
		return
	}

	speakText := prepareShortSpeakText(text, kind)
	if speakText == "" {
		return
	}

	m := messagesFor(host.Locale())
	cfg := c.plugin.config()
	endpoint, err := resolveTTSEndpoint(cfg.TTSBaseURL)
	if err != nil {
		c.plugin.notify(ctx, host, m.errNeedTTSURL, "", "warning")
		return
	}

	c.startShortTextPlayback(host, endpoint, cfg, sessionID, target, speakText, kind)
}

// stopSpeakTarget 响应切卡/卸载时的精准止播请求：仅当当前活跃目标精确匹配 target 或命中 targetPrefix 时停止，
// 绝不误停正在进行的回复长文朗读或其他卡片。
func (c *ttsController) stopSpeakTarget(ctx context.Context, host *pluginsdk.Host, target, targetPrefix string) {
	target = strings.TrimSpace(target)
	targetPrefix = strings.TrimSpace(targetPrefix)
	if target == "" && targetPrefix == "" {
		return
	}
	c.mu.Lock()
	active := c.phase != ttsIdle && c.activeTarget != ""
	curTarget := c.activeTarget
	c.mu.Unlock()
	if !active {
		return
	}
	matched := (target != "" && curTarget == target) || (targetPrefix != "" && strings.HasPrefix(curTarget, targetPrefix))
	if matched {
		c.stopAll(ctx, host)
	}
}

func (c *ttsController) startShortTextPlayback(
	host *pluginsdk.Host,
	endpoint string,
	cfg Config,
	sessionID, target, speakText, kind string,
) {
	// 起播短文本前先中止活跃 STT 防止回声灌入输入框，并静默回收旧播放流（不发空 ActiveTarget），
	// 使单词与例句/跨卡切播直接原子切换至新目标，彻底消除按钮闪灭帧。
	if c.plugin != nil && c.plugin.stt != nil {
		c.plugin.stt.cancelIfActive(host)
	}
	c.stopStreamInternal(context.Background(), host, stopStreamOpts{clearPlan: true, publish: false})

	playCtx, cancel := context.WithCancel(context.Background())
	c.mu.Lock()
	c.seqGen++
	gen := c.seqGen
	streamID := fmt.Sprintf("tts-%d", gen)
	c.phase = ttsPlaying
	c.activeSessID = sessionID
	c.activeTarget = target
	c.activeShort = true
	c.streamID = streamID
	c.cancel = cancel
	c.plan = nil
	c.timeline = nil
	c.mu.Unlock()

	unsub := host.AudioIO().OnEvent(streamID, func(ev pluginapi.AudioIOEvent) {
		switch ev.Kind {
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

	// 立即发布 SlotReplyAction（ActiveTarget=target，Highlight=nil）驱动宿主单词卡播放态动画。
	c.plugin.publishReplyAction(context.Background(), host)

	go c.runShortPlaybackPipeline(playCtx, host, gen, streamID, endpoint, cfg, speakText, kind)
}

func (c *ttsController) runShortPlaybackPipeline(
	ctx context.Context,
	host *pluginsdk.Host,
	gen uint64,
	streamID, endpoint string,
	cfg Config,
	speakText, kind string,
) {
	opened := false
	sampleRate := inferDefaultTTSSampleRate(endpoint, cfg.TTSModel)
	if cfg.TTSSampleRate >= pluginapi.MinAudioSampleRate && cfg.TTSSampleRate <= pluginapi.MaxAudioSampleRate {
		sampleRate = cfg.TTSSampleRate
	}
	channels := 1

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

	cacheKey := shortSpeakCacheKey(endpoint, cfg, kind, speakText)
	if cached, ok := c.shortCache.get(cacheKey); ok && len(cached.pcm) > 0 {
		if err := openPlayerOnce(cached.sampleRate, cached.channels); err != nil {
			if !isBenignStreamCancelErr(ctx, err) {
				c.finishGeneration(host, gen, err.Error())
			}
			return
		}
		if err := playWriteWithRetry(ctx, host, streamID, cached.pcm); err != nil {
			c.stopFailedShortStream(ctx, host, gen, streamID, opened, err)
			return
		}
		c.writeShortTailPadding(ctx, host, streamID, sampleRate, channels)
		if err := host.AudioIO().PlayEOF(ctx, streamID); err != nil && !isBenignStreamCancelErr(ctx, err) {
			c.finishGeneration(host, gen, err.Error())
		}
		return
	}

	// 常规单词与例句按单段整发避免拆句停顿；仅极端超长文本才回退按自然句界分段。
	chunks := []string{speakText}
	if utf8.RuneCountInString(speakText) > ttsShortSingleChunkRunes {
		if split := SplitSpeakChunks(speakText); len(split) > 0 {
			chunks = split
		}
	}

	apiKey := unsealSecret(ctx, host, cfg.TTSAPIKeySealed)
	var fullPCM bytes.Buffer
	cacheable := len(chunks) == 1

	for i, part := range chunks {
		if ctx.Err() != nil {
			return
		}
		onPCM := func(chunk []byte) {
			if cacheable && fullPCM.Len()+len(chunk) <= ttsMaxShortCacheItemBytes {
				_, _ = fullPCM.Write(chunk)
			}
		}
		if err := c.streamSingleTTSChunk(ctx, host, streamID, endpoint, apiKey, cfg, part, openPlayerOnce, onPCM); err != nil {
			c.stopFailedShortStream(ctx, host, gen, streamID, opened, err)
			return
		}
		if opened && i+1 < len(chunks) {
			gapBytes := sampleRate * channels * 2 * ttsSentenceGapMs / 1000
			if gapBytes%2 != 0 {
				gapBytes++
			}
			if gapBytes > 0 && gapBytes <= pluginapi.MaxAudioIOChunkBytes {
				// 句间气口写失败将在下一段或 PlayEOF 统一收敛，此处忽略次生错误。
				_ = playWriteWithRetry(ctx, host, streamID, make([]byte, gapBytes))
			}
		}
	}

	if !opened {
		c.finishGeneration(host, gen, "TTS server returned empty audio stream")
		return
	}
	if cacheable && fullPCM.Len() > 0 {
		c.shortCache.put(cacheKey, fullPCM.Bytes(), sampleRate, channels)
	}
	c.writeShortTailPadding(ctx, host, streamID, sampleRate, channels)
	if err := host.AudioIO().PlayEOF(ctx, streamID); err != nil && !isBenignStreamCancelErr(ctx, err) {
		c.finishGeneration(host, gen, err.Error())
	}
}

// writeShortTailPadding 在短音频末尾补 40ms 静音，防止部分音频输出驱动在 EOF 瞬间截断英文单词尾辅音。
func (c *ttsController) writeShortTailPadding(ctx context.Context, host *pluginsdk.Host, streamID string, sampleRate, channels int) {
	padBytes := sampleRate * channels * 2 * ttsShortTailPadMs / 1000
	if padBytes%2 != 0 {
		padBytes++
	}
	if padBytes > 0 && padBytes <= pluginapi.MaxAudioIOChunkBytes {
		_ = playWriteWithRetry(ctx, host, streamID, make([]byte, padBytes))
	}
}

func (c *ttsController) stopFailedShortStream(ctx context.Context, host *pluginsdk.Host, gen uint64, streamID string, opened bool, err error) {
	if opened {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = host.AudioIO().PlayStop(stopCtx, streamID)
		stopCancel()
	}
	if isBenignStreamCancelErr(ctx, err) {
		c.finishGeneration(host, gen, "")
		return
	}
	c.finishGeneration(host, gen, err.Error())
}
