// ui_publish.go 实现 5 槽位原生 UI 快照构建与串行单调修订发布（复用 enginekit.PublishDocumentExplicit）。
// Antigravity 配额侧栏表盘（rail_meter）严格仅在 Antigravity 可用时展示。
package app

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/presets"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/quota"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/ui"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func (p *Plugin) publishAllMountedUI(ctx context.Context, host *pluginsdk.Host) {
	p.mu.Lock()
	sMounted := p.settingsUI.mounted
	rMounted := p.railMeterUI.mounted
	p.mu.Unlock()
	if sMounted {
		_ = p.publishNativeSettings(ctx, host)
	}
	if rMounted {
		_ = p.publishRailMeter(host)
	}
}

func (p *Plugin) publishNativeSettings(ctx context.Context, host *pluginsdk.Host) error {
	if host == nil {
		return nil
	}
	st := p.buildSettingsState(ctx, host)
	doc := ui.BuildNativeSettingsDocument(st)

	p.uiPublishMu.Lock()
	defer p.uiPublishMu.Unlock()
	p.mu.Lock()
	binding := p.settingsUI
	p.mu.Unlock()
	rev := p.settingsRev.Add(1)
	return enginekit.PublishDocumentExplicit(host, binding.surfaceID, binding.slotID, rev, doc)
}

func (p *Plugin) publishRailMeter(host *pluginsdk.Host) error {
	if host == nil {
		return nil
	}
	p.mu.Lock()
	var snapCopy *quota.UsageSnapshot
	if p.lastUsage != nil {
		cp := *p.lastUsage
		snapCopy = &cp
	}
	agyState := p.engineState(presets.EngineAntigravity)
	ready := agyState.cachedCLI != nil && agyState.cachedCLI.Found && agyState.cachedCLI.Supported
	in := ui.RailMeterInput{
		Locale:              host.Locale(),
		Snapshot:            snapCopy,
		CircuitBroken:       p.usageCircuitOpen,
		CircuitReason:       p.usageCircuitMsg,
		Error:               p.usageError,
		Loading:             p.usageLoading,
		ReadyForManualQuery: ready,
		HadActiveMeter:      p.hadActiveMeter && ready,
		Now:                 p.now(),
	}
	binding := p.railMeterUI
	p.mu.Unlock()

	built := ui.BuildRailMeterDocument(in)
	if !built.Hidden && ready {
		p.mu.Lock()
		p.hadActiveMeter = true
		p.mu.Unlock()
	}

	p.uiPublishMu.Lock()
	defer p.uiPublishMu.Unlock()
	rev := p.railMeterRev.Add(1)
	return enginekit.PublishDocumentExplicit(host, binding.surfaceID, binding.slotID, rev, built.Document)
}

func (p *Plugin) buildSettingsState(ctx context.Context, host *pluginsdk.Host) ui.NativeSettingsState {
	settings := p.getSettings(ctx, host)

	p.mu.Lock()
	agyState := p.engineState(presets.EngineAntigravity)
	var cli antigravity.VersionCheckResult
	if agyState.cachedCLI != nil {
		cli = *agyState.cachedCLI
	}
	activeProfiles := 0
	for _, pool := range p.pools {
		if pool != nil {
			activeProfiles += pool.Size()
		}
	}
	activeTurns := len(p.activeTurns)

	allPresets := presets.All()
	slots := make([]ui.EngineSlotStatus, 0, len(allPresets))
	var (
		allModels  []pluginapi.EngineModel
		allCmds    []acpkit.SlashCommand
		modelsErrs []string
		anyLoading bool
		fromCache  bool
		cachedAt   int64
	)
	for _, preset := range allPresets {
		es := p.engineState(preset.ID)
		slot := ui.EngineSlotStatus{
			ID:          preset.ID,
			DisplayName: preset.DisplayName,
			Binary:      preset.Binary,
			AuthWarning: es.authWarning,
		}
		if es.cachedCLI != nil {
			slot.Found = es.cachedCLI.Found
			slot.Supported = es.cachedCLI.Supported
			slot.Path = es.cachedCLI.Path
			slot.Version = es.cachedCLI.Version
			slot.Error = es.cachedCLI.Error
		}
		if es.lastDiscovery != nil {
			slot.ModelCount = len(es.lastDiscovery.Catalog.Models)
			allModels = append(allModels, toEngineModels(preset.ID, es.lastDiscovery.Catalog.Models)...)
			allCmds = append(allCmds, es.lastDiscovery.Catalog.Commands...)
			if es.lastDiscovery.FromCache {
				fromCache = true
			}
			if es.lastDiscovery.Catalog.FetchedAtMs > cachedAt {
				cachedAt = es.lastDiscovery.Catalog.FetchedAtMs
			}
		}
		if es.modelsLoading {
			anyLoading = true
		}
		if es.modelsError != "" && slot.Found {
			modelsErrs = append(modelsErrs, preset.DisplayName+": "+es.modelsError)
		}
		slots = append(slots, slot)
	}

	var usageSnap *quota.UsageSnapshot
	if p.lastUsage != nil {
		cp := *p.lastUsage
		usageSnap = &cp
	}
	form := ui.SettingsFormValues{
		OverridePath:            settings.OverridePath,
		OverridePathGemini:      settings.OverridePathGemini,
		OverridePathOpenCode:    settings.OverridePathOpenCode,
		OverridePathKiro:        settings.OverridePathKiro,
		OverridePathQwen:        settings.OverridePathQwen,
		AutoTitleMode:           settings.AutoTitleMode,
		SSEStallRecoveryEnabled: settings.SSEStallRecoveryEnabled,
		SSEStallThresholdSec:    "sec_" + strconv.Itoa(settings.SSEStallThresholdSec),
		SSEStallMaxRetries:      "retry_" + strconv.Itoa(settings.SSEStallMaxRetries),
	}
	if p.formDraft != nil {
		form = *p.formDraft
	}
	st := ui.NativeSettingsState{
		Locale:           host.Locale(),
		CLI:              cli,
		Slots:            slots,
		SSHWarning:       ui.FormatSSHWarning(host.Locale(), cli.SSHEnvVar),
		AuthWarning:      agyState.authWarning,
		ActiveProfiles:   activeProfiles,
		ActiveTurns:      activeTurns,
		UsageSnapshot:    usageSnap,
		UsageCircuitOpen: p.usageCircuitOpen,
		UsageCircuitMsg:  p.usageCircuitMsg,
		UsageError:       p.usageError,
		UsageLoading:     p.usageLoading,
		AllModels:        allModels,
		Commands:         allCmds,
		ModelsFromCache:  fromCache,
		ModelsCachedAtMs: cachedAt,
		ModelsError:      strings.Join(modelsErrs, "; "),
		ModelsLoading:    anyLoading,
		Form:             form,
		FormError:        p.formError,
		FormSuccess:      p.formSuccess,
		Now:              time.Now(),
	}
	p.mu.Unlock()
	return st
}

type saveSettingsInput struct {
	OverridePath            string
	OverridePathGemini      string
	OverridePathOpenCode    string
	OverridePathKiro        string
	OverridePathQwen        string
	AutoTitleMode           string
	SSEStallRecoveryEnabled bool
	SSEStallThresholdSec    int
	SSEStallMaxRetries      int
}

func (p *Plugin) applySaveSettings(ctx context.Context, host *pluginsdk.Host, in saveSettingsInput) (NormalizedSettings, int, error) {
	vAgy, err := ValidateOverridePath(in.OverridePath)
	if err != nil {
		return NormalizedSettings{}, 0, err
	}
	vGemini, err := ValidateOverridePath(in.OverridePathGemini)
	if err != nil {
		return NormalizedSettings{}, 0, err
	}
	vOpenCode, err := ValidateOverridePath(in.OverridePathOpenCode)
	if err != nil {
		return NormalizedSettings{}, 0, err
	}
	vKiro, err := ValidateOverridePath(in.OverridePathKiro)
	if err != nil {
		return NormalizedSettings{}, 0, err
	}
	vQwen, err := ValidateOverridePath(in.OverridePathQwen)
	if err != nil {
		return NormalizedSettings{}, 0, err
	}
	autoTitleMode, err := ValidateAutoTitleMode(in.AutoTitleMode)
	if err != nil {
		return NormalizedSettings{}, 0, err
	}
	thresholdSec, err := ValidateSSEStallThresholdSec(in.SSEStallThresholdSec)
	if err != nil {
		return NormalizedSettings{}, 0, err
	}
	maxRetries, err := ValidateSSEStallMaxRetries(in.SSEStallMaxRetries)
	if err != nil {
		return NormalizedSettings{}, 0, err
	}

	next := NormalizedSettings{
		OverridePath:            vAgy,
		OverridePathGemini:      vGemini,
		OverridePathOpenCode:    vOpenCode,
		OverridePathKiro:        vKiro,
		OverridePathQwen:        vQwen,
		AutoTitleMode:           autoTitleMode,
		SSEStallRecoveryEnabled: in.SSEStallRecoveryEnabled,
		SSEStallThresholdSec:    thresholdSec,
		SSEStallMaxRetries:      maxRetries,
	}
	changedIDs, err := p.saveSettings(ctx, host, next)
	if err != nil {
		return NormalizedSettings{}, 0, err
	}

	retired := 0
	if len(changedIDs) > 0 {
		// 仅退休发生变更的单一引擎池并失效其缓存，绝不误杀其余 4 个引擎的活跃回合。
		retired = p.retireEnginePools(changedIDs)
		for _, id := range changedIDs {
			p.invalidateVersionCacheFor(id)
			_ = p.catalogCacheFor(id).Invalidate(ctx)
		}
		if host != nil {
			_ = host.NotifyProviderChanged(ctx, "settings_changed")
		}
	}
	return next, retired, nil
}

func firstPresent(m map[string]any, keys ...string) (any, bool) {
	for _, k := range keys {
		if v, exists := m[k]; exists {
			return v, true
		}
	}
	return nil, false
}
