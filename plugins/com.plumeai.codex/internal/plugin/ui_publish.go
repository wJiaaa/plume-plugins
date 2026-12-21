// ui_publish.go 实现设置页草稿提取、持久化缓存水合与 native_settings / rail_meter 原生文档发布。
package plugin

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/engine"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func (p *Plugin) extractDraftFromValues(ctx context.Context, values map[string]json.RawMessage) SettingsFormDraft {
	settings, _ := p.readSettings(ctx)
	draft := DraftFromSettings(settings)
	if raw, ok := values[ControlOverridePath]; ok {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			draft.OverridePath = s
		}
	}
	if raw, ok := values[ControlDefaultEffort]; ok {
		var s string
		if json.Unmarshal(raw, &s) == nil && strings.TrimSpace(s) != "" {
			draft.DefaultEffort = strings.TrimSpace(s)
		}
	}
	if raw, ok := values[ControlFastMode]; ok {
		var b bool
		if json.Unmarshal(raw, &b) == nil {
			draft.FastMode = b
		}
	}
	if raw, ok := values[ControlAutoMarkRead]; ok {
		var b bool
		if json.Unmarshal(raw, &b) == nil {
			draft.AutoMarkRead = b
		}
	}
	if raw, ok := values[ControlExtraArgs]; ok {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			draft.ExtraArgsText = s
		}
	}
	return draft
}

func (p *Plugin) hydrateCachesFromStore(ctx context.Context, h *pluginsdk.Host) {
	if h == nil {
		return
	}
	st := h.Store()
	if raw, ok, err := st.Get(ctx, engine.ModelCacheStoreKey); err == nil && ok && len(raw) > 0 {
		var snap enginekit.CatalogSnapshot
		if json.Unmarshal(raw, &snap) == nil && len(snap.Models) > 0 {
			p.mu.Lock()
			if len(p.lastModels) == 0 {
				p.lastModels = snap.Models
				p.lastModelsCache = true
				p.lastModelsCachedAt = snap.FetchedAtMs
			}
			p.mu.Unlock()
		} else {
			var cached engine.StoredModelCatalogCache
			if json.Unmarshal(raw, &cached) == nil && len(cached.Models) > 0 {
				p.mu.Lock()
				if len(p.lastModels) == 0 {
					p.lastModels = cached.Models
					p.lastModelsCache = true
					p.lastModelsCachedAt = cached.CachedAtMs
				}
				p.mu.Unlock()
			}
		}
	}
	if raw, ok, err := st.Get(ctx, engine.RateLimitsStoreKey); err == nil && ok && len(raw) > 0 {
		var cached engine.StoredRateLimitsSnapshot
		if json.Unmarshal(raw, &cached) == nil {
			p.mu.Lock()
			if cached.IsThirdParty {
				p.lastRateIsThirdParty = true
				p.lastRateLimits = nil
				p.lastRateLimitsAt = cached.FetchedAtMs
			} else if p.lastRateLimits == nil && cached.Snapshot != nil {
				p.lastRateLimits = cached.Snapshot.Clone()
				p.lastRateLimitsAt = cached.FetchedAtMs
			}
			p.mu.Unlock()
		}
	}
}

func (p *Plugin) publishNativeSettings(ctx context.Context, h *pluginsdk.Host) {
	if h == nil {
		return
	}
	settings, _ := p.readSettings(ctx)
	p.mu.Lock()
	form := DraftFromSettings(settings)
	if p.draft != nil {
		form = *p.draft
	}
	snap := SettingsSnapshot{
		Locale:                 h.Locale(),
		CLI:                    p.lastCLI,
		HostStatus:             p.hostPool.GetStatus(),
		ActiveTurns:            p.sessions.GetActiveTurnCount(),
		Form:                   form,
		Models:                 append([]pluginapi.EngineModel(nil), p.lastModels...),
		ModelsFromCache:        p.lastModelsCache,
		ModelsCachedAtMs:       p.lastModelsCachedAt,
		ModelsError:            p.lastModelsErr,
		RateLimits:             p.lastRateLimits.Clone(),
		RateLimitsAtMs:         p.lastRateLimitsAt,
		RateLimitsAuthRequired: p.lastRateAuthReq,
		RateLimitsError:        p.lastRateErr,
		RuntimeError:           p.lastRuntimeErr,
		NowMs:                  time.Now().UnixMilli(),
	}
	p.settingsRev++
	rev := p.settingsRev
	p.mu.Unlock()

	doc := BuildNativeSettingsDocument(snap)
	if err := enginekit.PublishDocumentExplicit(h, NativeSettingsID, string(uischema.SlotNativeSettings), rev, doc); err != nil && p.logger != nil {
		p.logger.Warn("Failed to publish native_settings document", "error", err.Error())
	}
}

func (p *Plugin) onObservedContextWindow(ctx context.Context, modelID string, windowTokens int) {
	if !p.discovery.RecordObservedContextWindow(ctx, modelID, windowTokens) {
		return
	}
	p.mu.Lock()
	for i := range p.lastModels {
		if p.lastModels[i].ModelID == modelID {
			p.lastModels[i].ContextWindow = windowTokens
		}
	}
	settingsMounted := p.settingsMounted
	p.mu.Unlock()

	h := p.bridge.currentHost()
	if h == nil {
		return
	}
	go func() {
		nctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = h.NotifyProviderChanged(nctx, "codex_context_window_observed")
		if settingsMounted {
			p.publishNativeSettings(nctx, h)
		}
	}()
}

func (p *Plugin) drainRateLimitsPush() {
	for {
		p.mu.Lock()
		if !p.ratePushPending {
			p.ratePushRunning = false
			p.mu.Unlock()
			return
		}
		p.ratePushPending = false
		snap := p.lastRateLimits.Clone()
		authReq := p.lastRateAuthReq
		isThirdParty := p.lastRateIsThirdParty
		rateErr := p.lastRateErr
		settingsMounted := p.settingsMounted
		p.mu.Unlock()

		h := p.bridge.currentHost()
		if h == nil {
			continue
		}
		p.publishRailMeter(h, snap, authReq, isThirdParty, rateErr)
		if settingsMounted {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			p.publishNativeSettings(ctx, h)
			cancel()
		}
	}
}

func (p *Plugin) publishRailMeter(h *pluginsdk.Host, snap *protocol.AccountRateLimitSnapshot, authRequired, isThirdParty bool, errMsg string) {
	if h == nil {
		return
	}
	p.mu.Lock()
	p.railMeterRev++
	rev := p.railMeterRev
	p.mu.Unlock()

	doc := BuildRailMeterDocument(RailMeterInput{
		Locale:       h.Locale(),
		Snapshot:     snap,
		AuthRequired: authRequired,
		IsThirdParty: isThirdParty,
		Error:        errMsg,
		NowMs:        time.Now().UnixMilli(),
	})
	if err := enginekit.PublishDocumentExplicit(h, RailMeterID, string(uischema.SlotRailMeter), rev, doc); err != nil && p.logger != nil {
		p.logger.Warn("Failed to publish rail_meter document", "error", err.Error())
	}
}

func (p *Plugin) onSkillsChanged() {
	p.discovery.InvalidateCommandsCache()
	h := p.bridge.currentHost()
	if h == nil {
		return
	}
	nctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = h.NotifyProviderChanged(nctx, "codex_skills_changed")
}

func (p *Plugin) syncLiveThreadSettingsAsync(prev, next protocol.PluginSettings) {
	if p.sessions == nil {
		return
	}
	go func() {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		p.sessions.SyncLiveThreadSettings(sctx, prev, next)
	}()
}

func (p *Plugin) handleLocaleChanged(ctx context.Context, _ string, h *pluginsdk.Host) error {
	p.bridge.bind(h)
	p.mu.Lock()
	settingsMounted := p.settingsMounted
	railMounted := p.railMeterMounted
	snap := p.lastRateLimits.Clone()
	authReq := p.lastRateAuthReq
	isThirdParty := p.lastRateIsThirdParty
	rateErr := p.lastRateErr
	p.mu.Unlock()
	if settingsMounted {
		p.publishNativeSettings(ctx, h)
	}
	if railMounted {
		p.publishRailMeter(h, snap, authReq, isThirdParty, rateErr)
	}
	return nil
}

func equalStringSlice(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (p *Plugin) readSettings(ctx context.Context) (protocol.PluginSettings, error) {
	h := p.bridge.currentHost()
	out := protocol.PluginSettings{
		DefaultEffort: "auto",
		AutoMarkRead:  true,
	}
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
		for _, k := range []string{engine.SettingsKeyOverridePath, engine.SettingsKeyDefaultEffort, engine.SettingsKeyFastMode, engine.SettingsKeyAutoMarkRead, engine.SettingsKeyExtraArgs} {
			if raw, ok, err := sc.Get(ctx, k); err == nil && ok {
				rawMap[k] = raw
			}
		}
	}
	if raw := rawMap[engine.SettingsKeyOverridePath]; len(raw) > 0 {
		_ = json.Unmarshal(raw, &out.OverridePath)
	}
	if raw := rawMap[engine.SettingsKeyDefaultEffort]; len(raw) > 0 {
		var s string
		if json.Unmarshal(raw, &s) == nil && s != "" {
			out.DefaultEffort = s
		}
	}
	if raw := rawMap[engine.SettingsKeyFastMode]; len(raw) > 0 {
		_ = json.Unmarshal(raw, &out.FastMode)
	}
	if raw := rawMap[engine.SettingsKeyAutoMarkRead]; len(raw) > 0 {
		_ = json.Unmarshal(raw, &out.AutoMarkRead)
	}
	if raw := rawMap[engine.SettingsKeyExtraArgs]; len(raw) > 0 {
		_ = json.Unmarshal(raw, &out.ExtraArgs)
	}
	if p.hostPool != nil {
		p.hostPool.SetAutoMarkRead(out.AutoMarkRead)
	}
	return out, nil
}
