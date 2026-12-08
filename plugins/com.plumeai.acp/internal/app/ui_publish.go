// ui_publish.go 实现纯 Go 原生 UI 快照构建与串行单调修订发布（复用 enginekit.PublishDocumentExplicit）。
package app

import (
	"context"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/quota"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/ui"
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
	ready := p.cachedCLI != nil && p.cachedCLI.Found && p.cachedCLI.Supported
	in := ui.RailMeterInput{
		Locale:              host.Locale(),
		Snapshot:            snapCopy,
		CircuitBroken:       p.usageCircuitOpen,
		CircuitReason:       p.usageCircuitMsg,
		Error:               p.usageError,
		Loading:             p.usageLoading,
		ReadyForManualQuery: ready,
		HadActiveMeter:      p.hadActiveMeter,
		Now:                 p.now(),
	}
	binding := p.railMeterUI
	p.mu.Unlock()

	built := ui.BuildRailMeterDocument(in)
	if !built.Hidden {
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
	var cli antigravity.VersionCheckResult
	if p.cachedCLI != nil {
		cli = *p.cachedCLI
	}
	activeProfiles := 0
	if p.pool != nil {
		activeProfiles = p.pool.Size()
	}
	activeTurns := len(p.activeTurns)
	var models []antigravity.DiscoveredModel
	var cmds []acpkit.SlashCommand
	var fromCache bool
	var cachedAt int64
	if p.lastDiscovery != nil {
		models = append([]antigravity.DiscoveredModel(nil), p.lastDiscovery.Catalog.Models...)
		cmds = append([]acpkit.SlashCommand(nil), p.lastDiscovery.Catalog.Commands...)
		fromCache = p.lastDiscovery.FromCache
		cachedAt = p.lastDiscovery.Catalog.FetchedAtMs
	}
	var usageSnap *quota.UsageSnapshot
	if p.lastUsage != nil {
		cp := *p.lastUsage
		usageSnap = &cp
	}
	form := ui.SettingsFormValues{
		OverridePath:      settings.OverridePath,
		SandboxMode:       settings.SandboxMode,
		PermissionPolicy:  settings.PermissionPolicy,
		AutoTitleMode:     settings.AutoTitleMode,
		ExtraBlockedRoots: strings.Join(settings.ExtraBlockedRoots, "\n"),
	}
	if p.formDraft != nil {
		form = *p.formDraft
	}
	st := ui.NativeSettingsState{
		Locale:           host.Locale(),
		CLI:              cli,
		SSHWarning:       ui.FormatSSHWarning(host.Locale(), cli.SSHEnvVar),
		AuthWarning:      p.authWarning,
		ActiveProfiles:   activeProfiles,
		ActiveTurns:      activeTurns,
		UsageSnapshot:    usageSnap,
		UsageCircuitOpen: p.usageCircuitOpen,
		UsageCircuitMsg:  p.usageCircuitMsg,
		UsageError:       p.usageError,
		UsageLoading:     p.usageLoading,
		Models:           models,
		Commands:         cmds,
		ModelsFromCache:  fromCache,
		ModelsCachedAtMs: cachedAt,
		ModelsError:      p.modelsError,
		ModelsLoading:    p.modelsLoading,
		Form:             form,
		FormError:        p.formError,
		FormSuccess:      p.formSuccess,
		Now:              time.Now(),
	}
	p.mu.Unlock()
	return st
}

type saveSettingsInput struct {
	OverridePath      string
	SandboxMode       string
	PermissionPolicy  string
	AutoTitleMode     string
	ExtraBlockedRoots any
}

func (p *Plugin) applySaveSettings(ctx context.Context, host *pluginsdk.Host, in saveSettingsInput) (NormalizedSettings, int, error) {
	prev := p.getSettings(ctx, host)
	overridePath, err := ValidateOverridePath(in.OverridePath)
	if err != nil {
		return NormalizedSettings{}, 0, err
	}
	sandboxMode, err := ValidateSandboxMode(in.SandboxMode)
	if err != nil {
		return NormalizedSettings{}, 0, err
	}
	policy, err := ValidatePermissionPolicy(in.PermissionPolicy)
	if err != nil {
		return NormalizedSettings{}, 0, err
	}
	autoTitleMode, err := ValidateAutoTitleMode(in.AutoTitleMode)
	if err != nil {
		return NormalizedSettings{}, 0, err
	}
	roots, err := ParseExtraBlockedRootsInput(in.ExtraBlockedRoots)
	if err != nil {
		return NormalizedSettings{}, 0, err
	}

	next := NormalizedSettings{
		OverridePath:      overridePath,
		SandboxMode:       sandboxMode,
		PermissionPolicy:  policy,
		AutoTitleMode:     autoTitleMode,
		ExtraBlockedRoots: roots,
	}
	if err := PersistNormalizedSettings(ctx, host, next); err != nil {
		return NormalizedSettings{}, 0, err
	}
	p.setCachedSettings(next)

	retired := 0
	if prev.OverridePath != next.OverridePath || prev.SandboxMode != next.SandboxMode {
		retired = p.retireAllPools()
		p.invalidateVersionCache()
		_ = p.catalogCache.Invalidate(ctx)
		_ = host.NotifyProviderChanged(ctx, "settings_changed")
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
