// ui_publish.go 实现纯 Go 原生 UI 快照构建与串行单调修订发布（native_settings 与 rail_meter）。
package app

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/acp"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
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

func (p *Plugin) publishRailMeterIfMounted(host *pluginsdk.Host) {
	p.mu.Lock()
	mounted := p.railMeterUI.mounted
	p.mu.Unlock()
	if mounted {
		_ = p.publishRailMeter(host)
	}
}

func (p *Plugin) publishNativeSettings(ctx context.Context, host *pluginsdk.Host) error {
	if host == nil {
		return nil
	}
	st := p.buildSettingsState(ctx, host)
	doc := ui.BuildNativeSettingsDocument(st)
	if err := doc.Validate(); err != nil {
		return err
	}
	rawDoc, err := json.Marshal(doc)
	if err != nil {
		return err
	}

	p.uiPublishMu.Lock()
	defer p.uiPublishMu.Unlock()
	p.mu.Lock()
	binding := p.settingsUI
	p.mu.Unlock()
	rev := p.settingsRev.Add(1)
	return host.PublishUI(context.Background(), pluginapi.UIPublishBody{
		SurfaceID: binding.surfaceID,
		SlotID:    binding.slotID,
		Revision:  rev,
		Document:  rawDoc,
	})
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
	}
	binding := p.railMeterUI
	p.mu.Unlock()

	built := ui.BuildRailMeterDocument(in)
	if err := built.Document.Validate(); err != nil {
		return err
	}
	if !built.Hidden {
		p.mu.Lock()
		p.hadActiveMeter = true
		p.mu.Unlock()
	}
	rawDoc, err := json.Marshal(built.Document)
	if err != nil {
		return err
	}

	p.uiPublishMu.Lock()
	defer p.uiPublishMu.Unlock()
	rev := p.railMeterRev.Add(1)
	return host.PublishUI(context.Background(), pluginapi.UIPublishBody{
		SurfaceID: binding.surfaceID,
		SlotID:    binding.slotID,
		Revision:  rev,
		Document:  rawDoc,
	})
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
	var cmds []acp.SlashCommand
	var fromCache bool
	var cachedAt int64
	if p.lastDiscovery != nil {
		models = append([]antigravity.DiscoveredModel(nil), p.lastDiscovery.Catalog.Models...)
		cmds = append([]acp.SlashCommand(nil), p.lastDiscovery.Catalog.Commands...)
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
