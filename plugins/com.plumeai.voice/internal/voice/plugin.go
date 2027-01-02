// plugin.go 装配 com.plumeai.voice 的 pluginsdk.Server，统一协调生命周期、model.context 钩子、
// 原生槽位发布（reply_action / composer_item / native_settings）、静态唤醒与配置表单交互。
package voice

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	// PluginID 与 manifest.json 保持一致。
	PluginID = "com.plumeai.voice"
	// PluginVersion 与 manifest.json 保持一致。
	PluginVersion = "0.1.0"
)

// Options 配置语音插件实例的可选依赖。
type Options struct{}

// Plugin 是 com.plumeai.voice 外置语音插件的核心协调实例。
type Plugin struct {
	server *pluginsdk.Server
	tts    *ttsController
	stt    *sttController

	mu              sync.Mutex
	cfgLoadMu       sync.Mutex
	pubMu           sync.Mutex
	host            *pluginsdk.Host
	cfg             Config
	cfgLoaded       bool
	settingsMounted bool
	settingsBanner  settingsBanner
	selectedPreset  string

	rev atomic.Uint64

	replyPubMu      sync.Mutex
	replyPubRunning bool
	replyPubDirty   bool
	replyPubHost    *pluginsdk.Host
}

// New 创建并注册全部钩子与 UI 处理器的语音插件实例。
func New(_ Options) (*Plugin, error) {
	srv := pluginsdk.New(pluginapi.Identity{
		ID:      PluginID,
		Version: PluginVersion,
		API:     pluginapi.V2_15Range,
	})
	p := &Plugin{
		server: srv,
		cfg:    DefaultConfig(),
	}
	p.tts = newTTSController(p)
	p.stt = newSTTController(p)

	if err := srv.OnStarted(p.handleStarted); err != nil {
		return nil, err
	}
	if err := srv.OnShutdown(p.handleShutdown); err != nil {
		return nil, err
	}
	if err := srv.OnIntercept(pluginapi.InterceptModelContext, pluginapi.PhaseBefore, p.handleModelContext); err != nil {
		return nil, err
	}
	if err := srv.OnUIMount(p.handleUIMount); err != nil {
		return nil, err
	}
	if err := srv.OnUIUnmount(p.handleUIUnmount); err != nil {
		return nil, err
	}
	if err := srv.OnUIAction(p.handleUIAction); err != nil {
		return nil, err
	}
	if err := srv.OnUIRPC(p.handleUIRPC); err != nil {
		return nil, err
	}
	if err := srv.OnLocaleChanged(p.handleLocaleChanged); err != nil {
		return nil, err
	}
	return p, nil
}

// Server 返回底层 pluginsdk.Server 供 main 或 plugintest 启动。
func (p *Plugin) Server() *pluginsdk.Server {
	return p.server
}

// Close 主动释放播放与采集资源。
func (p *Plugin) Close() {
	p.mu.Lock()
	host := p.host
	p.mu.Unlock()
	if p.tts != nil {
		p.tts.stopAll(context.Background(), host)
	}
	if p.stt != nil {
		p.stt.shutdown(host)
	}
}

func (p *Plugin) config() Config {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cfg
}

func (p *Plugin) nextRevision() uint64 {
	return p.rev.Add(1)
}

// ensureConfigLoaded 确保在冷启首次处理 slot.invoke / ui.action / ui.mount 时已完成宿主配置加载，
// 避免并发到达的首次点击早于 OnStarted 读取到空默认配置。
func (p *Plugin) ensureConfigLoaded(ctx context.Context, host *pluginsdk.Host) {
	if host == nil {
		return
	}
	p.mu.Lock()
	loaded := p.cfgLoaded
	p.host = host
	p.mu.Unlock()
	if loaded {
		return
	}
	p.cfgLoadMu.Lock()
	defer p.cfgLoadMu.Unlock()
	p.mu.Lock()
	if p.cfgLoaded {
		p.mu.Unlock()
		return
	}
	p.mu.Unlock()

	cfg := loadConfig(ctx, host)
	p.mu.Lock()
	p.host = host
	if !p.cfgLoaded {
		p.cfg = cfg
		p.cfgLoaded = true
	}
	p.mu.Unlock()
}

func (p *Plugin) handleStarted(ctx context.Context, host *pluginsdk.Host) {
	p.ensureConfigLoaded(ctx, host)

	p.publishReplyAction(ctx, host)
	p.publishComposerItem(ctx, host)
}

func (p *Plugin) handleShutdown(_ context.Context) {
	// OnShutdown 阶段仅做本地资源与网络连接回收，严禁再向宿主发起出站 RPC。
	p.tts.stopAll(context.Background(), nil)
	p.stt.shutdown(nil)
}

func (p *Plugin) handleModelContext(_ context.Context, req pluginapi.HookInterceptRequest, _ *pluginsdk.Host) (pluginapi.HookInterceptResponse, error) {
	return BuildSpeakContextPatch(req.Payload, p.config().SpeakSummaryEnabled)
}

func (p *Plugin) handleUIMount(ctx context.Context, req pluginapi.UIMountRequest, host *pluginsdk.Host) error {
	p.ensureConfigLoaded(ctx, host)
	p.mu.Lock()
	p.host = host
	if req.SlotID == slotIDSettings || req.SurfaceID == slotIDSettings {
		p.settingsMounted = true
	}
	p.mu.Unlock()

	switch req.SlotID {
	case slotIDSettings:
		p.publishSettings(ctx, host)
	case slotIDReplyAction:
		p.publishReplyAction(ctx, host)
	case slotIDComposerItem:
		p.publishComposerItem(ctx, host)
	default:
		if req.SurfaceID == slotIDSettings {
			p.publishSettings(ctx, host)
		}
	}
	return nil
}

func (p *Plugin) handleUIUnmount(_ context.Context, req pluginapi.UIUnmountBody, _ *pluginsdk.Host) error {
	if req.SurfaceID == slotIDSettings {
		p.mu.Lock()
		p.settingsMounted = false
		p.mu.Unlock()
	}
	return nil
}

func (p *Plugin) handleLocaleChanged(ctx context.Context, _ string, host *pluginsdk.Host) error {
	p.publishReplyAction(ctx, host)
	p.publishComposerItem(ctx, host)
	p.mu.Lock()
	mounted := p.settingsMounted
	p.mu.Unlock()
	if mounted {
		p.publishSettings(ctx, host)
	}
	return nil
}

func (p *Plugin) handleUIAction(ctx context.Context, req pluginapi.UIActionRequest, host *pluginsdk.Host) error {
	p.ensureConfigLoaded(ctx, host)
	p.mu.Lock()
	p.host = host
	p.mu.Unlock()

	var ev uischema.ActionEvent
	if len(req.Payload) > 0 {
		_ = json.Unmarshal(req.Payload, &ev)
	}

	switch req.ActionID {
	case slotIDReplyAction:
		if strings.HasPrefix(ev.Target, "seek:") {
			p.tts.seekToAnchor(ctx, host, req.SessionID, ev.Target)
			return nil
		}
		p.tts.toggleReply(ctx, host, req.SessionID, ev.Target)
		return nil

	case "speak_text":
		p.tts.toggleSpeakText(
			ctx,
			host,
			req.SessionID,
			firstNonEmpty(ev.Target, rawJSONString(ev.Values["target"])),
			rawJSONString(ev.Values["text"]),
			rawJSONString(ev.Values["kind"]),
		)
		return nil

	case "stop_speak":
		p.tts.stopSpeakTarget(
			ctx,
			host,
			firstNonEmpty(ev.Target, rawJSONString(ev.Values["target"])),
			rawJSONString(ev.Values["targetPrefix"]),
		)
		return nil

	case slotIDComposerItem:
		p.stt.toggle(ctx, host, req.SessionID, ev.GestureToken)
		return nil

	case "apply_preset":
		return p.handleApplyPreset(ctx, ev.Values, host)

	case "save_settings":
		return p.handleSaveSettings(ctx, ev.Values, host)

	case "reset_settings":
		return p.handleResetSettings(ctx, host)

	case "preview_tts":
		if len(ev.Values) > 0 {
			if err := p.applySettingsForm(ctx, ev.Values, host, false); err != nil {
				return nil
			}
		}
		p.tts.previewSample(ctx, host)
		return nil
	}
	return nil
}

// handleUIRPC 承接休眠静态按钮唤醒与短文本发音控制（slot.invoke），确保冷启首次点击或单词卡发音一步生效。
func (p *Plugin) handleUIRPC(ctx context.Context, req pluginapi.UIRPCRequest, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	p.ensureConfigLoaded(ctx, host)
	if strings.TrimSpace(req.Method) != "slot.invoke" {
		return pluginapi.UIRPCResponse{Result: json.RawMessage(`{"ok":false}`)}, nil
	}
	var args struct {
		SlotID       string         `json:"slotId"`
		SlotKind     string         `json:"slotKind"`
		ActionID     string         `json:"actionId"`
		SessionID    string         `json:"sessionId"`
		GestureToken string         `json:"gestureToken"`
		Payload      map[string]any `json:"payload"`
	}
	if err := json.Unmarshal(req.Args, &args); err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid slot.invoke args")
	}
	sid := strings.TrimSpace(args.SessionID)
	if sid == "" {
		sid = strings.TrimSpace(req.SessionID)
	}
	actionID := strings.TrimSpace(args.ActionID)
	if actionID == "" {
		actionID = mapStringField(args.Payload, "actionId")
	}
	slotID := strings.TrimSpace(args.SlotID)
	slotKind := strings.TrimSpace(args.SlotKind)

	switch {
	case slotID == slotIDReplyAction || slotKind == string(pluginapi.UISlotReplyAction):
		switch actionID {
		case "speak_text":
			p.tts.toggleSpeakText(
				ctx,
				host,
				sid,
				mapStringField(args.Payload, "target"),
				mapStringField(args.Payload, "text"),
				mapStringField(args.Payload, "kind"),
			)
		case "stop_speak":
			p.tts.stopSpeakTarget(
				ctx,
				host,
				mapStringField(args.Payload, "target"),
				mapStringField(args.Payload, "targetPrefix"),
			)
		default:
			target := mapStringField(args.Payload, "target")
			if strings.HasPrefix(target, "seek:") {
				p.tts.seekToAnchor(ctx, host, sid, target)
			} else {
				p.tts.toggleReply(ctx, host, sid, target)
			}
		}
	case slotID == slotIDComposerItem || slotKind == string(pluginapi.UISlotComposerItem):
		p.stt.toggle(ctx, host, sid, args.GestureToken)
	}
	return pluginapi.UIRPCResponse{Result: json.RawMessage(`{"ok":true}`)}, nil
}

func mapStringField(m map[string]any, key string) string {
	if len(m) == 0 {
		return ""
	}
	s, _ := m[key].(string)
	return strings.TrimSpace(s)
}

func rawJSONString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return strings.TrimSpace(s)
}

func firstNonEmpty(a, b string) string {
	if s := strings.TrimSpace(a); s != "" {
		return s
	}
	return strings.TrimSpace(b)
}

func (p *Plugin) handleApplyPreset(ctx context.Context, values map[string]json.RawMessage, host *pluginsdk.Host) error {
	m := messagesFor(hostLocale(host))
	presetID := rawJSONString(values["quick_preset"])
	if presetID == "" {
		p.mu.Lock()
		presetID = p.selectedPreset
		cfg := p.cfg
		p.mu.Unlock()
		if presetID == "" {
			presetID = inferQuickPreset(cfg)
		}
	}

	base := p.config()
	// 若用户在点「应用预设」前刚在输入框粘了新 API Key，先加密保存防止丢失；既有已加密密钥同样完整保留。
	if host != nil {
		if rawKey := rawJSONString(values["tts_api_key"]); rawKey != "" {
			if sealed, err := host.Secrets().Seal(ctx, rawKey); err == nil {
				base.TTSAPIKeySealed = sealed
			}
		}
		if rawKey := rawJSONString(values["stt_api_key"]); rawKey != "" {
			if sealed, err := host.Secrets().Seal(ctx, rawKey); err == nil {
				base.STTAPIKeySealed = sealed
			}
		}
		if rawKey := rawJSONString(values["refine_api_key"]); rawKey != "" {
			if sealed, err := host.Secrets().Seal(ctx, rawKey); err == nil {
				base.RefineAPIKeySealed = sealed
			}
		}
	}

	next, ok := ApplyQuickPreset(base, presetID)
	if !ok {
		return nil
	}
	if err := saveConfig(ctx, host, next); err != nil {
		p.setBannerAndPublish(ctx, host, settingsBanner{text: err.Error(), tone: uischema.ToneDanger})
		return err
	}
	notice := m.presetAppliedNotice(presetID)
	p.mu.Lock()
	p.cfg = next
	p.cfgLoaded = true
	p.selectedPreset = presetID
	p.settingsBanner = settingsBanner{text: notice, tone: uischema.ToneInfo}
	p.mu.Unlock()
	p.tts.clearShortCache()

	p.publishComposerItem(ctx, host)
	p.publishSettings(ctx, host)
	p.notify(ctx, host, notice, "", "info")
	return nil
}

func (p *Plugin) handleSaveSettings(ctx context.Context, values map[string]json.RawMessage, host *pluginsdk.Host) error {
	return p.applySettingsForm(ctx, values, host, true)
}

func (p *Plugin) applySettingsForm(ctx context.Context, values map[string]json.RawMessage, host *pluginsdk.Host, notifySaved bool) error {
	m := messagesFor(hostLocale(host))
	next := p.config()

	readStr := func(key string) (string, bool) {
		raw, ok := values[key]
		if !ok {
			return "", false
		}
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return "", false
		}
		return strings.TrimSpace(s), true
	}
	readBool := func(key string) (bool, bool) {
		raw, ok := values[key]
		if !ok {
			return false, false
		}
		var b bool
		if json.Unmarshal(raw, &b) != nil {
			return false, false
		}
		return b, true
	}

	if v, ok := readStr("tts_base_url"); ok {
		next.TTSBaseURL = v
	}
	if v, ok := readStr("tts_model"); ok && v != "" {
		next.TTSModel = v
	}
	if v, ok := readStr("tts_voice"); ok && v != "" {
		next.TTSVoice = v
	}
	if v, ok := readStr("tts_format"); ok && v != "" {
		next.TTSFormat = v
	}
	if v, ok := readStr("tts_sample_rate"); ok {
		next.TTSSampleRate = parseSampleRateOption(v, next.TTSSampleRate)
	}
	if v, ok := readStr("tts_speed"); ok {
		next.TTSSpeed = parseSpeedOption(v, next.TTSSpeed)
	}
	if v, ok := readBool("speak_summary"); ok {
		next.SpeakSummaryEnabled = v
	}
	if v, ok := readStr("stt_mode"); ok {
		next.STTMode = v
	}
	if v, ok := readStr("stt_base_url"); ok {
		next.STTBaseURL = v
	}
	if v, ok := readStr("stt_model"); ok && v != "" {
		next.STTModel = v
	}
	if v, ok := readStr("stt_language"); ok {
		next.STTLanguage = v
	}
	if v, ok := readBool("smart_refine"); ok {
		next.SmartRefineEnabled = v
	}
	if v, ok := readStr("refine_base_url"); ok {
		next.RefineBaseURL = v
	}
	if v, ok := readStr("refine_model"); ok {
		next.RefineModel = v
	}
	if v, ok := readStr("shortcut"); ok && v != "" {
		parsed, err := pluginapi.ParsePanelShortcut(v)
		if err != nil {
			p.setBannerAndPublish(ctx, host, settingsBanner{text: m.errInvalidShortcut, tone: uischema.ToneDanger})
			return err
		}
		next.Shortcut = parsed.String()
	}

	if rawKey, ok := readStr("tts_api_key"); ok && rawKey != "" && host != nil {
		sealed, err := host.Secrets().Seal(ctx, rawKey)
		if err != nil {
			p.setBannerAndPublish(ctx, host, settingsBanner{text: err.Error(), tone: uischema.ToneDanger})
			return err
		}
		next.TTSAPIKeySealed = sealed
	}
	if rawKey, ok := readStr("stt_api_key"); ok && rawKey != "" && host != nil {
		sealed, err := host.Secrets().Seal(ctx, rawKey)
		if err != nil {
			p.setBannerAndPublish(ctx, host, settingsBanner{text: err.Error(), tone: uischema.ToneDanger})
			return err
		}
		next.STTAPIKeySealed = sealed
	}
	if rawKey, ok := readStr("refine_api_key"); ok && rawKey != "" && host != nil {
		sealed, err := host.Secrets().Seal(ctx, rawKey)
		if err != nil {
			p.setBannerAndPublish(ctx, host, settingsBanner{text: err.Error(), tone: uischema.ToneDanger})
			return err
		}
		next.RefineAPIKeySealed = sealed
	}

	next = next.normalized()
	if err := saveConfig(ctx, host, next); err != nil {
		p.setBannerAndPublish(ctx, host, settingsBanner{text: err.Error(), tone: uischema.ToneDanger})
		return err
	}
	p.mu.Lock()
	prev := p.cfg
	p.cfg = next
	p.cfgLoaded = true
	if notifySaved {
		p.settingsBanner = settingsBanner{text: m.savedNotice, tone: uischema.ToneSuccess}
	}
	p.mu.Unlock()
	if prev.TTSBaseURL != next.TTSBaseURL ||
		prev.TTSModel != next.TTSModel ||
		prev.TTSVoice != next.TTSVoice ||
		prev.TTSFormat != next.TTSFormat ||
		prev.TTSSampleRate != next.TTSSampleRate ||
		prev.TTSAPIKeySealed != next.TTSAPIKeySealed {
		p.tts.clearShortCache()
	}

	p.publishComposerItem(ctx, host)
	p.publishSettings(ctx, host)
	if notifySaved {
		p.notify(ctx, host, m.savedNotice, "", "success")
	}
	return nil
}

func (p *Plugin) handleResetSettings(ctx context.Context, host *pluginsdk.Host) error {
	m := messagesFor(hostLocale(host))
	next := DefaultConfig()
	if err := saveConfig(ctx, host, next); err != nil {
		p.setBannerAndPublish(ctx, host, settingsBanner{text: err.Error(), tone: uischema.ToneDanger})
		return err
	}
	p.mu.Lock()
	p.cfg = next
	p.cfgLoaded = true
	p.selectedPreset = ""
	p.settingsBanner = settingsBanner{text: m.resetNotice, tone: uischema.ToneInfo}
	p.mu.Unlock()
	p.tts.clearShortCache()
	p.publishComposerItem(ctx, host)
	p.publishSettings(ctx, host)
	return nil
}

func (p *Plugin) setBannerAndPublish(ctx context.Context, host *pluginsdk.Host, banner settingsBanner) {
	p.mu.Lock()
	p.settingsBanner = banner
	p.mu.Unlock()
	p.publishSettings(ctx, host)
}

// scheduleReplyActionPublish 将高频朗读进度高亮推送合并为单通道串行发送，杜绝并发堆积与旧帧乱序覆盖。
func (p *Plugin) scheduleReplyActionPublish(host *pluginsdk.Host) {
	if host == nil {
		return
	}
	p.replyPubMu.Lock()
	p.replyPubHost = host
	p.replyPubDirty = true
	if p.replyPubRunning {
		p.replyPubMu.Unlock()
		return
	}
	p.replyPubRunning = true
	p.replyPubMu.Unlock()

	go func() {
		for {
			p.replyPubMu.Lock()
			if !p.replyPubDirty {
				p.replyPubRunning = false
				p.replyPubMu.Unlock()
				return
			}
			p.replyPubDirty = false
			h := p.replyPubHost
			p.replyPubMu.Unlock()
			p.publishReplyAction(context.Background(), h)
		}
	}()
}

func (p *Plugin) publishReplyAction(ctx context.Context, host *pluginsdk.Host) {
	if host == nil {
		return
	}
	p.pubMu.Lock()
	defer p.pubMu.Unlock()
	locale := hostLocale(host)
	_, activeTarget, phase, hl := p.tts.activeReplySnapshot(locale)
	doc := BuildReplyActionDocument(locale, activeTarget, phase, hl)
	_ = host.PublishDocumentForSurface(ctx, slotIDReplyAction, slotIDReplyAction, p.nextRevision(), doc)
}

func (p *Plugin) publishComposerItem(ctx context.Context, host *pluginsdk.Host) {
	if host == nil {
		return
	}
	// 因为高频音量推送与停止切转圈可能并发触发，所以串行化快照读取、修订递增与发布，防止旧电平帧覆盖新状态。
	p.pubMu.Lock()
	defer p.pubMu.Unlock()
	phase, level := p.stt.viewSnapshot()
	doc := BuildComposerItemDocument(hostLocale(host), p.config(), phase, level)
	_ = host.PublishDocumentForSurface(ctx, slotIDComposerItem, slotIDComposerItem, p.nextRevision(), doc)
}

func (p *Plugin) publishSettings(ctx context.Context, host *pluginsdk.Host) {
	if host == nil {
		return
	}
	p.mu.Lock()
	cfg := p.cfg
	banner := p.settingsBanner
	preset := p.selectedPreset
	p.mu.Unlock()
	doc := BuildSettingsDocument(hostLocale(host), cfg, banner, preset)
	_ = host.PublishDocumentForSurface(ctx, slotIDSettings, slotIDSettings, p.nextRevision(), doc)
}

func (p *Plugin) notify(ctx context.Context, host *pluginsdk.Host, title, desc, level string) {
	if host == nil || strings.TrimSpace(title) == "" {
		return
	}
	payload := map[string]any{"title": title, "type": level}
	if strings.TrimSpace(desc) != "" {
		payload["description"] = desc
	}
	_ = host.HostAction(ctx, uischema.HostAction{
		Kind:    uischema.HostActionNotify,
		Payload: payload,
	})
}

func hostLocale(host *pluginsdk.Host) string {
	if host == nil {
		return pluginapi.LocaleZhHans
	}
	return host.Locale()
}
