// Package plugin 装配 com.plumeai.daily-quote 纯 Go 原生插件服务端，
// 负责生命周期管理、welcome_line 与 native_settings 挂载、宿主语言热切换、设置读取与跨零点刷新调度。
package plugin

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.daily-quote/internal/quotes"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	// PluginID 是每日一句外部插件的反向域名唯一标识。
	PluginID = "com.plumeai.daily-quote"
	// PluginVersion 是本插件的编译期语义版本。
	PluginVersion = "0.1.0"

	settingsKeyEnabled      = "enabled"
	settingsKeySource       = "source"
	settingsKeyCustomQuotes = "customQuotes"
)

// Options 配置每日一句插件实例（测试可注入自定义时钟）。
type Options struct {
	Clock func() time.Time
}

// Plugin 封装每日一句原生插件的全部运行时状态与协议处理器。
type Plugin struct {
	server *pluginsdk.Server
	clock  func() time.Time

	mu              sync.Mutex
	host            *pluginsdk.Host
	settingsLoaded  bool
	settings        quotes.Settings
	draft           *SettingsFormDraft
	welcomeMounted  bool
	settingsMounted bool
	welcomeRev      uint64
	settingsRev     uint64
	dayKey          string
	offset          int
	watcherStarted  bool

	closeOnce sync.Once
	stopCh    chan struct{}
}

// New 构造并注册每日一句原生插件服务端。
func New(opts Options) (*Plugin, error) {
	clk := opts.Clock
	if clk == nil {
		clk = time.Now
	}
	p := &Plugin{
		clock:    clk,
		settings: quotes.DefaultSettings(),
		dayKey:   quotes.LocalDayKey(clk()),
		stopCh:   make(chan struct{}),
	}

	srv := pluginsdk.New(pluginapi.Identity{
		ID:      PluginID,
		Version: PluginVersion,
		API:     pluginapi.VersionRange{Major: 2, MinMinor: 1, MaxMinor: 1},
	})
	if err := srv.OnUIMount(p.handleUIMount); err != nil {
		return nil, err
	}
	if err := srv.OnUIUnmount(p.handleUIUnmount); err != nil {
		return nil, err
	}
	if err := srv.OnUIAction(p.handleUIAction); err != nil {
		return nil, err
	}
	if err := srv.OnLocaleChanged(p.handleLocaleChanged); err != nil {
		return nil, err
	}
	p.server = srv
	return p, nil
}

// Server 返回底层 pluginsdk.Server。
func (p *Plugin) Server() *pluginsdk.Server { return p.server }

// Close 停止跨零点后台定时协程并释放资源（幂等）。
func (p *Plugin) Close() {
	p.closeOnce.Do(func() {
		close(p.stopCh)
	})
}

// RefreshForClock 供定时跨零点或测试在推进时钟后立即重算日期键并刷新已挂载槽位。
func (p *Plugin) RefreshForClock() {
	p.mu.Lock()
	h := p.host
	now := p.clock()
	curDay := quotes.LocalDayKey(now)
	changed := curDay != p.dayKey
	if changed {
		p.dayKey = curDay
		p.offset = 0
	}
	wMounted := p.welcomeMounted
	sMounted := p.settingsMounted
	p.mu.Unlock()

	if !changed || h == nil {
		return
	}
	if wMounted {
		p.publishWelcomeLine(h)
	}
	if sMounted {
		p.publishNativeSettings(h)
	}
}

func (p *Plugin) handleUIMount(ctx context.Context, req pluginapi.UIMountRequest, h *pluginsdk.Host) error {
	p.bindHostAndWatcher(h)
	p.ensureSettingsLoaded(ctx, h)

	isWelcome := req.Kind == pluginapi.UISlotWelcomeLine ||
		matchesSurface(req.SurfaceID, req.SlotID, WelcomeLineID)
	isSettings := req.Kind == pluginapi.UISlotNativeSettings ||
		matchesSurface(req.SurfaceID, req.SlotID, NativeSettingsID)

	if isWelcome {
		p.mu.Lock()
		p.welcomeMounted = true
		p.syncDayLocked()
		p.mu.Unlock()
		p.publishWelcomeLine(h)
	}
	if isSettings {
		p.mu.Lock()
		p.settingsMounted = true
		p.draft = nil
		p.syncDayLocked()
		wMounted := p.welcomeMounted
		p.mu.Unlock()
		p.publishNativeSettings(h)
		if wMounted && !isWelcome {
			p.publishWelcomeLine(h)
		}
	}
	return nil
}

func (p *Plugin) handleUIUnmount(_ context.Context, body pluginapi.UIUnmountBody, _ *pluginsdk.Host) error {
	p.mu.Lock()
	if matchesSurface(body.SurfaceID, "", WelcomeLineID) {
		p.welcomeMounted = false
	}
	if matchesSurface(body.SurfaceID, "", NativeSettingsID) {
		p.settingsMounted = false
		p.draft = nil
	}
	p.mu.Unlock()
	return nil
}

func (p *Plugin) handleLocaleChanged(_ context.Context, _ string, h *pluginsdk.Host) error {
	p.bindHostAndWatcher(h)
	p.mu.Lock()
	wMounted := p.welcomeMounted
	sMounted := p.settingsMounted
	p.syncDayLocked()
	p.mu.Unlock()
	if wMounted {
		p.publishWelcomeLine(h)
	}
	if sMounted {
		p.publishNativeSettings(h)
	}
	return nil
}

func (p *Plugin) ensureSettingsLoaded(ctx context.Context, h *pluginsdk.Host) {
	if h == nil {
		return
	}
	p.mu.Lock()
	already := p.settingsLoaded
	p.mu.Unlock()
	if already {
		return
	}
	loaded := readSettingsFromHost(ctx, h)
	p.mu.Lock()
	if !p.settingsLoaded {
		p.settings = loaded
		p.settingsLoaded = true
	}
	p.mu.Unlock()
}

func readSettingsFromHost(ctx context.Context, h *pluginsdk.Host) quotes.Settings {
	out := quotes.DefaultSettings()
	if h == nil {
		return out
	}
	rawMap := map[string]json.RawMessage{}
	if res, err := h.Capability(ctx, pluginapi.CapSettingsRead, "all", "", "", json.RawMessage(`{}`)); err == nil && len(res.Data) > 0 {
		var parsed struct {
			Values map[string]json.RawMessage `json:"values"`
		}
		if json.Unmarshal(res.Data, &parsed) == nil && parsed.Values != nil {
			rawMap = parsed.Values
		}
	} else {
		sc := h.Settings()
		for _, k := range []string{settingsKeyEnabled, settingsKeySource, settingsKeyCustomQuotes} {
			if raw, ok, err := sc.Get(ctx, k); err == nil && ok {
				rawMap[k] = raw
			}
		}
	}
	if raw := rawMap[settingsKeyEnabled]; len(raw) > 0 {
		var b bool
		if json.Unmarshal(raw, &b) == nil {
			out.Enabled = b
		}
	}
	if raw := rawMap[settingsKeySource]; len(raw) > 0 {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			out.Source = quotes.NormalizeSource(s)
		}
	}
	if raw := rawMap[settingsKeyCustomQuotes]; len(raw) > 0 {
		var list []string
		if json.Unmarshal(raw, &list) == nil {
			out.CustomQuotes = list
		}
	}
	return out
}

func (p *Plugin) bindHostAndWatcher(h *pluginsdk.Host) {
	if h == nil {
		return
	}
	p.mu.Lock()
	p.host = h
	startWatcher := !p.watcherStarted
	if startWatcher {
		p.watcherStarted = true
	}
	p.mu.Unlock()
	if startWatcher {
		go p.runMidnightWatcher()
	}
}

func (p *Plugin) runMidnightWatcher() {
	for {
		wait := quotes.DurationUntilNextMidnight(p.clock())
		timer := time.NewTimer(wait)
		select {
		case <-p.stopCh:
			timer.Stop()
			return
		case <-timer.C:
			p.RefreshForClock()
		}
	}
}

func (p *Plugin) syncDayLocked() {
	cur := quotes.LocalDayKey(p.clock())
	if cur != p.dayKey {
		p.dayKey = cur
		p.offset = 0
	}
}

func matchesSurface(surfaceID, slotID, targetID string) bool {
	return slotID == targetID || surfaceID == targetID || strings.HasSuffix(surfaceID, ":"+targetID)
}
