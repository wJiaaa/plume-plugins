// Package plugin 装配 com.plumeai.daily-quote 纯 Go 原生插件服务端（mygo-tsx 试点版），
// 保留新对话欢迎页 welcome_line 轻槽位，并通过 ui.rpc 驱动原生 TSX 灵感面板与设置工作台。
package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.daily-quote/internal/quotes"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	// PluginID 是每日一句外部插件的反向域名唯一标识。
	PluginID = "com.plumeai.daily-quote"
	// PluginVersion 是本次 mygo-tsx 试点版的语义版本。
	PluginVersion = "0.2.2"

	// WelcomeLineID 是 manifest.json 中声明的 welcome_line 槽位 ID。
	WelcomeLineID = "daily-quote"

	settingsKeyEnabled      = "enabled"
	settingsKeySource       = "source"
	settingsKeyCustomQuotes = "customQuotes"
	settingsKeyFavorites    = "favorites"

	maxFavorites = 100
)

// Options 配置每日一句插件实例（测试可注入自定义时钟）。
type Options struct {
	Clock func() time.Time
}

// Plugin 封装每日一句原生插件的全部运行时状态与协议处理器。
type Plugin struct {
	server *pluginsdk.Server
	clock  func() time.Time

	mu             sync.Mutex
	host           *pluginsdk.Host
	settingsLoaded bool
	settings       quotes.Settings
	favorites      []string
	welcomeMounted bool
	welcomeRev     uint64
	dayKey         string
	offset         int
	watcherStarted bool

	closeOnce sync.Once
	stopCh    chan struct{}
}

// New 构造并注册每日一句原生插件服务端（同时支持 welcome_line 与 TSX ui.rpc）。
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
		API:     pluginapi.VersionRange{Major: 2, MinMinor: 11, MaxMinor: 11},
	})
	if err := srv.OnUIMount(p.handleUIMount); err != nil {
		return nil, err
	}
	if err := srv.OnUIUnmount(p.handleUIUnmount); err != nil {
		return nil, err
	}
	if err := srv.OnUIRPC(p.handleUIRPC); err != nil {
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

// RefreshForClock 供定时跨零点或测试在推进时钟后立即重算日期键并刷新 welcome_line。
func (p *Plugin) RefreshForClock() {
	p.mu.Lock()
	h := p.host
	curDay := quotes.LocalDayKey(p.clock())
	changed := curDay != p.dayKey
	if changed {
		p.dayKey = curDay
		p.offset = 0
	}
	wMounted := p.welcomeMounted
	p.mu.Unlock()

	if !changed || h == nil || !wMounted {
		return
	}
	p.publishWelcomeLine(h)
}

func (p *Plugin) handleUIMount(ctx context.Context, req pluginapi.UIMountRequest, h *pluginsdk.Host) error {
	p.bindHostAndWatcher(h)
	p.ensureSettingsLoaded(ctx, h)

	isWelcome := req.Kind == pluginapi.UISlotWelcomeLine ||
		matchesSurface(req.SurfaceID, req.SlotID, WelcomeLineID)
	if isWelcome {
		p.mu.Lock()
		p.welcomeMounted = true
		p.syncDayLocked()
		p.mu.Unlock()
		p.publishWelcomeLine(h)
	}
	return nil
}

func (p *Plugin) handleUIUnmount(_ context.Context, body pluginapi.UIUnmountBody, _ *pluginsdk.Host) error {
	p.mu.Lock()
	if matchesSurface(body.SurfaceID, "", WelcomeLineID) {
		p.welcomeMounted = false
	}
	p.mu.Unlock()
	return nil
}

func (p *Plugin) handleLocaleChanged(ctx context.Context, _ string, h *pluginsdk.Host) error {
	p.bindHostAndWatcher(h)
	p.ensureSettingsLoaded(ctx, h)
	p.mu.Lock()
	p.syncDayLocked()
	p.mu.Unlock()
	if h != nil {
		p.publishWelcomeLine(h)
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
	loaded, favs := readSettingsFromHost(ctx, h)
	p.mu.Lock()
	if !p.settingsLoaded {
		p.settings = loaded
		p.favorites = favs
		p.settingsLoaded = true
	}
	p.mu.Unlock()
}

func readSettingsFromHost(ctx context.Context, h *pluginsdk.Host) (quotes.Settings, []string) {
	out := quotes.DefaultSettings()
	var favs []string
	if h == nil {
		return out, nil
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
		for _, k := range []string{settingsKeyEnabled, settingsKeySource, settingsKeyCustomQuotes, settingsKeyFavorites} {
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
	if raw := rawMap[settingsKeyFavorites]; len(raw) > 0 {
		var list []string
		if json.Unmarshal(raw, &list) == nil {
			favs = normalizeFavorites(list)
		}
	}
	return out, favs
}

func normalizeFavorites(raw []string) []string {
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		clean := quotes.SanitizeQuote(item)
		if clean == "" {
			continue
		}
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
		if len(out) >= maxFavorites {
			break
		}
	}
	return out
}

func (p *Plugin) publishWelcomeLine(h *pluginsdk.Host) {
	if h == nil {
		return
	}
	p.mu.Lock()
	p.syncDayLocked()
	sel := quotes.Pick(h.Locale(), p.settings, p.clock(), p.offset)
	enabled := p.settings.Enabled
	p.welcomeRev++
	rev := p.welcomeRev
	p.mu.Unlock()

	doc := buildWelcomeLineDocument(enabled, sel.Text)
	if err := doc.Validate(); err != nil {
		fmt.Fprintf(os.Stderr, "[%s] validate welcome_line failed: %v\n", PluginID, err)
		return
	}
	rawDoc, err := json.Marshal(doc)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[%s] marshal welcome_line failed: %v\n", PluginID, err)
		return
	}
	if err := h.PublishUI(context.Background(), pluginapi.UIPublishBody{
		SurfaceID: WelcomeLineID,
		SlotID:    string(uischema.SlotWelcomeLine),
		Revision:  rev,
		Document:  rawDoc,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "[%s] publish welcome_line failed: %v\n", PluginID, err)
	}
}

func buildWelcomeLineDocument(enabled bool, text string) uischema.Document {
	clean := quotes.SanitizeQuote(text)
	if !enabled || clean == "" {
		return uischema.Document{
			SchemaVersion: uischema.SchemaVersion,
			Slot:          uischema.SlotWelcomeLine,
			ID:            WelcomeLineID,
			Badge:         "hidden",
			Icon:          "sparkles",
			Disabled:      true,
		}
	}
	return uischema.Document{
		SchemaVersion: uischema.SchemaVersion,
		Slot:          uischema.SlotWelcomeLine,
		ID:            WelcomeLineID,
		Title:         clean,
		Icon:          "sparkles",
	}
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
