// ui_publish.go 实现设置页草稿提取、持久化缓存水合与 native_settings / rail_meter 原生文档发布。
package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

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
		var cached engine.StoredModelCatalogCache
		if json.Unmarshal(raw, &cached) == nil {
			p.mu.Lock()
			if len(p.lastModels) == 0 && len(cached.Models) > 0 {
				p.lastModels = cached.Models
				p.lastModelsCache = true
				p.lastModelsCachedAt = cached.CachedAtMs
			}
			p.mu.Unlock()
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
	if err := p.publishDocumentExplicit(h, NativeSettingsID, string(uischema.SlotNativeSettings), rev, doc); err != nil && p.logger != nil {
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
	if err := p.publishDocumentExplicit(h, RailMeterID, string(uischema.SlotRailMeter), rev, doc); err != nil && p.logger != nil {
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

func (p *Plugin) publishDocumentExplicit(h *pluginsdk.Host, surfaceID, slotID string, rev uint64, doc uischema.Document) error {
	if h == nil {
		return nil
	}
	if err := doc.Validate(); err != nil {
		return fmt.Errorf("validate ui document %s: %w", doc.ID, err)
	}
	rawDoc, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	if len(rawDoc) > uischema.MaxDocumentBytes {
		return fmt.Errorf("ui document %s exceeds 64 KiB limit (%d bytes)", doc.ID, len(rawDoc))
	}
	// 使用无 callScope 的 Background 上下文，防止跨槽位发布时被当前请求 surfaceId/slotId 覆盖。
	return h.PublishUI(context.Background(), pluginapi.UIPublishBody{
		SurfaceID: surfaceID,
		SlotID:    slotID,
		Revision:  rev,
		Document:  rawDoc,
	})
}
