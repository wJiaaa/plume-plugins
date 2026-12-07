// ui_handlers.go 实现纯 Go 原生 UI（native_settings 与 rail_meter）的挂载、卸载、
// 动作交互处理与手动配额查询调度。
package app

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/quota"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/ui"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func (p *Plugin) handleUIMount(ctx context.Context, req pluginapi.UIMountRequest, host *pluginsdk.Host) error {
	p.hydrateUsageFromStore(ctx, host)

	isSettings := req.SlotID == ui.SettingsSlotID || req.Kind == pluginapi.UISlotNativeSettings
	isRailMeter := req.SlotID == ui.RailMeterSlotID || req.Kind == pluginapi.UISlotRailMeter

	if isSettings {
		surfID := req.SurfaceID
		if surfID == "" {
			surfID = ui.SettingsSlotID
		}
		slotID := req.SlotID
		if slotID == "" {
			slotID = ui.SettingsSlotID
		}
		p.mu.Lock()
		p.settingsUI = uiSurfaceBinding{mounted: true, surfaceID: surfID, slotID: slotID}
		p.mu.Unlock()

		settings := p.getSettings(ctx, host)
		if err := p.publishNativeSettings(ctx, host); err != nil {
			return err
		}
		p.ensureUsageAutoSync(host)
		p.probeCLIAsync(host, settings.OverridePath)
		return nil
	}

	if isRailMeter {
		surfID := req.SurfaceID
		if surfID == "" {
			surfID = ui.RailMeterSlotID
		}
		slotID := req.SlotID
		if slotID == "" {
			slotID = ui.RailMeterSlotID
		}
		p.mu.Lock()
		p.railMeterUI = uiSurfaceBinding{mounted: true, surfaceID: surfID, slotID: slotID}
		p.mu.Unlock()

		settings := p.getSettings(ctx, host)
		if err := p.publishRailMeter(host); err != nil {
			return err
		}
		p.ensureUsageAutoSync(host)
		p.probeCLIAsync(host, settings.OverridePath)
		return nil
	}
	return nil
}

func (p *Plugin) probeCLIAsync(host *pluginsdk.Host, overridePath string) {
	if host == nil {
		return
	}
	go func() {
		probeCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cli, err := p.checkCLIVersion(probeCtx, host, overridePath, false)
		p.publishAllMountedUI(probeCtx, host)
		if err == nil && cli.Found && cli.Supported {
			p.kickUsageAutoSync(host)
		}
	}()
}

func (p *Plugin) handleUIUnmount(_ context.Context, body pluginapi.UIUnmountBody, _ *pluginsdk.Host) error {
	p.mu.Lock()
	if body.SurfaceID == p.settingsUI.surfaceID || body.SurfaceID == ui.SettingsSlotID {
		p.settingsUI.mounted = false
	}
	if body.SurfaceID == p.railMeterUI.surfaceID || body.SurfaceID == ui.RailMeterSlotID {
		p.railMeterUI.mounted = false
	}
	noneMounted := !p.settingsUI.mounted && !p.railMeterUI.mounted
	p.mu.Unlock()
	if noneMounted {
		p.stopUsageAutoSync()
	}
	return nil
}

func (p *Plugin) handleUIAction(ctx context.Context, req pluginapi.UIActionRequest, host *pluginsdk.Host) error {
	values := decodeActionValues(req.Payload)

	switch req.ActionID {
	case ui.RailMeterRefreshActionID, ui.ActionQueryUsage:
		p.triggerManualUsageQueryAsync(ctx, host)
		return nil

	case ui.ActionRecheck:
		settings := p.getSettings(ctx, host)
		p.mu.Lock()
		if p.recheckRunning {
			p.mu.Unlock()
			return nil
		}
		p.recheckRunning = true
		p.usageCircuitOpen = false
		p.usageCircuitMsg = ""
		p.resetUsageAutoSyncGateLocked()
		p.formError = ""
		p.formSuccess = ""
		p.mu.Unlock()
		go func() {
			defer func() {
				p.mu.Lock()
				p.recheckRunning = false
				p.mu.Unlock()
			}()
			bgCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if host != nil {
				quota.ResetUsageCircuitState(bgCtx, newHostStoreAdapter(host))
			}
			cli, err := p.checkCLIVersion(bgCtx, host, settings.OverridePath, true)
			p.publishAllMountedUI(bgCtx, host)
			if err == nil && cli.Found && cli.Supported {
				p.kickUsageAutoSync(host)
			}
		}()
		return nil

	case ui.ActionRefreshModels:
		p.mu.Lock()
		if p.modelsLoading {
			p.mu.Unlock()
			return nil
		}
		p.modelsLoading = true
		p.formError = ""
		p.formSuccess = ""
		p.mu.Unlock()
		_ = p.publishNativeSettings(ctx, host)

		go func() {
			bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_, err := p.runDiscovery(bgCtx, host, true)
			p.mu.Lock()
			p.modelsLoading = false
			p.mu.Unlock()
			if err == nil {
				_ = host.NotifyProviderChanged(bgCtx, "models_refreshed")
			}
			_ = p.publishNativeSettings(bgCtx, host)
		}()
		return nil

	case ui.ActionSaveSettings:
		cur := p.getSettings(ctx, host)
		rawOverride := stringFromMap(values, ui.FieldOverridePath, "overridePath")
		rawSandbox := stringFromMap(values, ui.FieldSandboxMode, "sandboxMode")
		rawPolicy := stringFromMap(values, ui.FieldPermissionPolicy, "permissionPolicy")
		rawAutoTitle := cur.AutoTitleMode
		if v, ok := firstPresent(values, ui.FieldAutoTitleMode, "autoTitleMode"); ok {
			if s, ok := v.(string); ok {
				rawAutoTitle = s
			}
		}
		rawBlocked := stringFromMap(values, ui.FieldExtraBlockedRoots, "extraBlockedRoots")

		saved, retired, err := p.applySaveSettings(ctx, host, saveSettingsInput{
			OverridePath:      rawOverride,
			SandboxMode:       rawSandbox,
			PermissionPolicy:  rawPolicy,
			AutoTitleMode:     rawAutoTitle,
			ExtraBlockedRoots: rawBlocked,
		})
		if err != nil {
			p.mu.Lock()
			p.formDraft = &ui.SettingsFormValues{
				OverridePath:      rawOverride,
				SandboxMode:       rawSandbox,
				PermissionPolicy:  rawPolicy,
				AutoTitleMode:     rawAutoTitle,
				ExtraBlockedRoots: rawBlocked,
			}
			p.formError = err.Error()
			p.formSuccess = ""
			p.mu.Unlock()
			return p.publishNativeSettings(ctx, host)
		}

		msg := "配置已保存并立即生效。"
		if retired > 0 {
			msg = fmt.Sprintf("配置已保存，并已重建 %d 个受影响的共享进程池。", retired)
		}
		p.mu.Lock()
		p.formDraft = nil
		p.formError = ""
		p.formSuccess = msg
		p.mu.Unlock()

		_ = p.publishNativeSettings(ctx, host)
		p.probeCLIAsync(host, saved.OverridePath)
		// 宿主通知失败不影响设置持久化结果。
		_ = host.HostAction(ctx, uischema.HostAction{
			Kind:    uischema.HostActionNotify,
			Payload: map[string]any{"message": "Antigravity 设置已保存", "tone": string(uischema.ToneSuccess)},
		})
		return nil
	}
	return nil
}

func (p *Plugin) triggerManualUsageQueryAsync(ctx context.Context, host *pluginsdk.Host) {
	p.hydrateUsageFromStore(ctx, host)
	p.mu.Lock()
	if p.usageLoading {
		p.mu.Unlock()
		return
	}
	p.usageLoading = true
	p.usageError = ""
	p.resetUsageAutoSyncGateLocked()
	p.mu.Unlock()
	p.publishAllMountedUI(ctx, host)

	go func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		p.runUsageQueryBody(bgCtx, host, true)
	}()
}

func (p *Plugin) executeManualUsageQuery(ctx context.Context, host *pluginsdk.Host) quota.UsageResult {
	p.hydrateUsageFromStore(ctx, host)
	p.mu.Lock()
	if p.usageLoading {
		p.mu.Unlock()
		return quota.UsageResult{Error: "配额查询正在进行中，请稍候。"}
	}
	p.usageLoading = true
	p.usageError = ""
	p.resetUsageAutoSyncGateLocked()
	p.mu.Unlock()
	p.publishAllMountedUI(ctx, host)
	return p.runUsageQueryBody(ctx, host, true)
}

func (p *Plugin) runUsageQueryBody(ctx context.Context, host *pluginsdk.Host, explicit bool) quota.UsageResult {
	settings := p.getSettings(ctx, host)
	cli, cliErr := p.checkCLIVersion(ctx, host, settings.OverridePath, false)
	if !explicit && (cliErr != nil || !cli.Found || !cli.Supported || ctx.Err() != nil) {
		p.mu.Lock()
		p.usageLoading = false
		p.mu.Unlock()
		return quota.UsageResult{}
	}
	var cliVersion, cliFingerprint string
	if cliErr == nil && cli.Found {
		cliVersion = cli.Version
		cliFingerprint = cli.Fingerprint
	}
	res := quota.QueryUsageManual(ctx, quota.QueryUsageOptions{
		Bridge:       newHostStdioAdapter(host),
		Store:        newHostStoreAdapter(host),
		OverridePath: settings.OverridePath,
		CLIVersion:   cliVersion,
		Fingerprint:  cliFingerprint,
		Timeout:      p.opts.UsageTimeout,
	})
	if !explicit && ctx.Err() != nil {
		p.mu.Lock()
		p.usageLoading = false
		p.mu.Unlock()
		return quota.UsageResult{}
	}

	p.mu.Lock()
	p.applyUsageResultLocked(res, p.now())
	p.mu.Unlock()

	if res.OK && res.Snapshot != nil {
		// 快照持久化失败不阻断界面展示。
		_ = host.Store().Set(ctx, StoreKeyUsageSnapshot, res.Snapshot)
	}
	p.publishAllMountedUI(ctx, host)
	return res
}

func (p *Plugin) hydrateUsageFromStore(ctx context.Context, host *pluginsdk.Host) {
	if host == nil {
		return
	}
	p.mu.Lock()
	alreadyLoaded := p.lastUsage != nil || p.usageCircuitOpen
	p.mu.Unlock()
	if alreadyLoaded {
		return
	}
	store := newHostStoreAdapter(host)
	broken, reason := quota.LoadUsageCircuitState(ctx, store)
	var snap *quota.UsageSnapshot
	if raw, found, err := store.Get(ctx, StoreKeyUsageSnapshot); err == nil && found && len(raw) > 0 {
		var parsed quota.UsageSnapshot
		if json.Unmarshal(raw, &parsed) == nil && len(parsed.Windows) > 0 {
			snap = &parsed
		}
	}
	p.mu.Lock()
	if broken {
		p.usageCircuitOpen = true
		p.usageCircuitMsg = reason
	}
	if snap != nil && p.lastUsage == nil {
		p.lastUsage = snap
		p.hadActiveMeter = true
	}
	p.mu.Unlock()
}

func decodeActionValues(payload json.RawMessage) map[string]any {
	if len(payload) == 0 {
		return nil
	}
	var ev uischema.ActionEvent
	if json.Unmarshal(payload, &ev) == nil && len(ev.Values) > 0 {
		out := make(map[string]any, len(ev.Values))
		for k, raw := range ev.Values {
			var v any
			if json.Unmarshal(raw, &v) == nil {
				out[k] = v
			}
		}
		return out
	}
	var flat map[string]any
	if json.Unmarshal(payload, &flat) == nil {
		if nested, ok := flat["values"].(map[string]any); ok {
			return nested
		}
		return flat
	}
	return nil
}

func stringFromMap(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s, ok := v.(string); ok {
				return s
			}
		}
	}
	return ""
}
