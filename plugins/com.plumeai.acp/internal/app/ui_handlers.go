// ui_handlers.go 实现 5 槽位原生 UI（native_settings 与条件化 Antigravity rail_meter）的挂载、卸载、
// 动作交互处理与事件驱动配额查询调度（挂载/回合末按冷却自动刷新、零空闲轮询、手动刷新跳过冷却、保存设置仅退休受影响单一引擎池）。
package app

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/presets"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/quota"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/ui"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func (p *Plugin) handleUIMount(ctx context.Context, req pluginapi.UIMountRequest, host *pluginsdk.Host) error {
	p.bindHost(host)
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
		p.probeAllSlotsAsync(host, settings, false)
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
		p.probeAntigravityAsync(host, settings.OverridePath, false)
		return nil
	}
	return nil
}

func (p *Plugin) probeAntigravityAsync(host *pluginsdk.Host, overridePath string, force bool) {
	if host == nil {
		return
	}
	go func() {
		probeCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cli, err := p.checkCLIVersionFor(probeCtx, host, presets.Default(), overridePath, force)
		p.publishAllMountedUI(probeCtx, host)
		// 仅确认 Antigravity CLI 可用后，才在快照缺失或超过冷却期时自动拉一次配额，避免未安装 agy 时误报。
		if err == nil && cli.Found && cli.Supported {
			p.maybeAutoRefreshUsageAsync(probeCtx, host, false)
		}
	}()
}

func (p *Plugin) probeAllSlotsAsync(host *pluginsdk.Host, settings NormalizedSettings, force bool) {
	if host == nil {
		return
	}
	go func() {
		probeCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		var wg sync.WaitGroup
		for _, preset := range presets.All() {
			preset := preset
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _ = p.checkCLIVersionFor(probeCtx, host, preset, settings.OverridePathFor(preset.ID), force)
			}()
		}
		wg.Wait()
		p.publishAllMountedUI(probeCtx, host)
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
	if !p.hasMountedUsageUILocked() {
		p.stopUsageAutoTimerLocked()
	}
	p.mu.Unlock()
	return nil
}

func (p *Plugin) handleUIAction(ctx context.Context, req pluginapi.UIActionRequest, host *pluginsdk.Host) error {
	p.bindHost(host)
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
		p.usageSignInHold = false
		p.usageRetryAfter = time.Time{}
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
			var wg sync.WaitGroup
			for _, preset := range presets.All() {
				preset := preset
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, _ = p.checkCLIVersionFor(bgCtx, host, preset, settings.OverridePathFor(preset.ID), true)
				}()
			}
			wg.Wait()
			p.publishAllMountedUI(bgCtx, host)
		}()
		return nil

	case ui.ActionRefreshModels:
		p.mu.Lock()
		esAgy := p.engineState(presets.EngineAntigravity)
		if esAgy.modelsLoading {
			p.mu.Unlock()
			return nil
		}
		for _, es := range p.engines {
			es.modelsLoading = true
		}
		p.formError = ""
		p.formSuccess = ""
		p.mu.Unlock()
		_ = p.publishNativeSettings(ctx, host)

		go func() {
			bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_, err := p.listModels(bgCtx, pluginapi.EngineModelsRequest{Force: true}, host)
			p.mu.Lock()
			for _, es := range p.engines {
				es.modelsLoading = false
			}
			p.mu.Unlock()
			if err == nil && host != nil {
				_ = host.NotifyProviderChanged(bgCtx, "models_refreshed")
			}
			_ = p.publishNativeSettings(bgCtx, host)
		}()
		return nil

	case ui.ActionSaveSettings:
		cur := p.getSettings(ctx, host)
		rawOverride := cur.OverridePath
		if v, ok := firstPresent(values, ui.FieldOverridePath, "overridePath"); ok {
			if s, ok2 := v.(string); ok2 {
				rawOverride = s
			}
		}
		rawGemini := cur.OverridePathGemini
		if v, ok := firstPresent(values, ui.FieldOverridePathGemini, "overridePathGemini"); ok {
			if s, ok2 := v.(string); ok2 {
				rawGemini = s
			}
		}
		rawOpenCode := cur.OverridePathOpenCode
		if v, ok := firstPresent(values, ui.FieldOverridePathOpenCode, "overridePathOpenCode"); ok {
			if s, ok2 := v.(string); ok2 {
				rawOpenCode = s
			}
		}
		rawKiro := cur.OverridePathKiro
		if v, ok := firstPresent(values, ui.FieldOverridePathKiro, "overridePathKiro"); ok {
			if s, ok2 := v.(string); ok2 {
				rawKiro = s
			}
		}
		rawQwen := cur.OverridePathQwen
		if v, ok := firstPresent(values, ui.FieldOverridePathQwen, "overridePathQwen"); ok {
			if s, ok2 := v.(string); ok2 {
				rawQwen = s
			}
		}
		rawAutoTitle := cur.AutoTitleMode
		if v, ok := firstPresent(values, ui.FieldAutoTitleMode, "autoTitleMode"); ok {
			if s, ok2 := v.(string); ok2 {
				rawAutoTitle = s
			}
		}
		rawStallEnabled := cur.SSEStallRecoveryEnabled
		if v, ok := firstPresent(values, ui.FieldSSEStallRecoveryEnabled, "sseStallRecoveryEnabled"); ok {
			if b, ok2 := parseActionBool(v); ok2 {
				rawStallEnabled = b
			}
		}
		rawStallThreshold := cur.SSEStallThresholdSec
		if v, ok := firstPresent(values, ui.FieldSSEStallThresholdSec, "sseStallThresholdSec"); ok {
			if n, ok2 := parseActionInt(v); ok2 {
				rawStallThreshold = n
			}
		}
		rawStallRetries := cur.SSEStallMaxRetries
		if v, ok := firstPresent(values, ui.FieldSSEStallMaxRetries, "sseStallMaxRetries"); ok {
			if n, ok2 := parseActionInt(v); ok2 {
				rawStallRetries = n
			}
		}

		saved, retired, err := p.applySaveSettings(ctx, host, saveSettingsInput{
			OverridePath:            rawOverride,
			OverridePathGemini:      rawGemini,
			OverridePathOpenCode:    rawOpenCode,
			OverridePathKiro:        rawKiro,
			OverridePathQwen:        rawQwen,
			AutoTitleMode:           rawAutoTitle,
			SSEStallRecoveryEnabled: rawStallEnabled,
			SSEStallThresholdSec:    rawStallThreshold,
			SSEStallMaxRetries:      rawStallRetries,
		})
		if err != nil {
			p.mu.Lock()
			p.formDraft = &ui.SettingsFormValues{
				OverridePath:            rawOverride,
				OverridePathGemini:      rawGemini,
				OverridePathOpenCode:    rawOpenCode,
				OverridePathKiro:        rawKiro,
				OverridePathQwen:        rawQwen,
				AutoTitleMode:           rawAutoTitle,
				SSEStallRecoveryEnabled: rawStallEnabled,
				SSEStallThresholdSec:    "sec_" + strconv.Itoa(rawStallThreshold),
				SSEStallMaxRetries:      "retry_" + strconv.Itoa(rawStallRetries),
			}
			p.formError = msgFormSaveFailedPrefix + err.Error()
			p.formSuccess = ""
			p.mu.Unlock()
			return p.publishNativeSettings(ctx, host)
		}

		msg := msgFormSettingsSaved
		if retired > 0 {
			msg = msgFormSettingsSavedRetire
		}
		p.mu.Lock()
		p.formDraft = nil
		p.formError = ""
		p.formSuccess = msg
		p.mu.Unlock()

		_ = p.publishNativeSettings(ctx, host)
		p.probeAllSlotsAsync(host, saved, false)
		if host != nil {
			_ = host.HostAction(ctx, uischema.HostAction{
				Kind:    uischema.HostActionNotify,
				Payload: map[string]any{"message": msgFormSettingsSaved, "tone": string(uischema.ToneSuccess)},
			})
		}
		return nil
	}
	return nil
}

func (p *Plugin) usageAutoCooldown() time.Duration {
	if p.opts.UsageAutoCooldown > 0 {
		return p.opts.UsageAutoCooldown
	}
	return DefaultUsageAutoCooldown
}

func (p *Plugin) latestUsageFreshnessLocked() time.Time {
	latest := p.lastUsageAttemptAt
	if p.lastUsage != nil && p.lastUsage.FetchedAtMs > 0 {
		fetched := time.UnixMilli(p.lastUsage.FetchedAtMs)
		if latest.IsZero() || fetched.After(latest) {
			latest = fetched
		}
	}
	return latest
}

func (p *Plugin) stopUsageAutoTimerLocked() {
	if p.usageAutoTimer != nil {
		p.usageAutoTimer.Stop()
		p.usageAutoTimer = nil
	}
}

func (p *Plugin) hasMountedUsageUILocked() bool {
	return p.railMeterUI.mounted || p.settingsUI.mounted
}

func (p *Plugin) hasActiveAntigravityTurnLocked() bool {
	for _, rec := range p.activeTurns {
		if rec != nil && rec.engineID == presets.EngineAntigravity {
			return true
		}
	}
	return false
}

func (p *Plugin) scheduleAutoUsageRefreshAfterTurn(ctx context.Context, host *pluginsdk.Host, turnSucceeded bool) {
	if host == nil {
		return
	}
	if turnSucceeded {
		// 回合成功说明 Antigravity 登录态正常，解除此前的交互登录挂起标记。
		p.mu.Lock()
		p.usageSignInHold = false
		p.mu.Unlock()
	}
	p.maybeAutoRefreshUsageAsync(ctx, host, true)
}

func (p *Plugin) maybeAutoRefreshUsageAsync(ctx context.Context, host *pluginsdk.Host, allowDefer bool) {
	if host == nil {
		return
	}
	p.hydrateUsageFromStore(ctx, host)

	p.mu.Lock()
	// 仅在存在可见配额 UI 且无其他 Antigravity 活跃回合时自动拉起 agy usage，避免无界面空跑或与兄弟回合争抢资源。
	if p.disposed || p.usageLoading || p.usageCircuitOpen || p.usageSignInHold || !p.hasMountedUsageUILocked() || p.hasActiveAntigravityTurnLocked() {
		p.mu.Unlock()
		return
	}
	now := p.now()
	if !p.usageRetryAfter.IsZero() && now.Before(p.usageRetryAfter) {
		p.mu.Unlock()
		return
	}
	cooldown := p.usageAutoCooldown()
	if latest := p.latestUsageFreshnessLocked(); !latest.IsZero() {
		elapsed := now.Sub(latest)
		// 仅在系统时钟未回拨且仍在冷却窗口内时节流；回合末允许安排单次尾部补刷，冷却到期后补齐最新配额即停止。
		if elapsed >= 0 && elapsed < cooldown {
			if allowDefer && p.usageAutoTimer == nil {
				wait := cooldown - elapsed
				var timer *time.Timer
				timer = time.AfterFunc(wait, func() {
					p.mu.Lock()
					if p.usageAutoTimer == timer {
						p.usageAutoTimer = nil
					}
					if p.disposed {
						p.mu.Unlock()
						return
					}
					h := p.host
					p.mu.Unlock()
					if h != nil {
						p.maybeAutoRefreshUsageAsync(context.Background(), h, false)
					}
				})
				p.usageAutoTimer = timer
			}
			p.mu.Unlock()
			return
		}
	}
	p.stopUsageAutoTimerLocked()
	p.usageLoading = true
	p.usageManualRequested = false
	p.lastUsageAttemptAt = now
	p.mu.Unlock()
	p.publishAllMountedUI(ctx, host)

	go func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		p.runUsageQueryBody(bgCtx, host, false)
	}()
}

func (p *Plugin) triggerManualUsageQueryAsync(ctx context.Context, host *pluginsdk.Host) {
	p.hydrateUsageFromStore(ctx, host)
	p.mu.Lock()
	if p.disposed {
		p.mu.Unlock()
		return
	}
	p.stopUsageAutoTimerLocked()
	p.usageSignInHold = false
	p.usageRetryAfter = time.Time{}
	p.usageManualRequested = true
	if p.usageLoading {
		p.mu.Unlock()
		return
	}
	p.usageLoading = true
	p.usageError = ""
	p.lastUsageAttemptAt = p.now()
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
		return quota.UsageResult{Error: "usage query already in progress"}
	}
	p.stopUsageAutoTimerLocked()
	p.usageSignInHold = false
	p.usageRetryAfter = time.Time{}
	p.usageManualRequested = true
	p.usageLoading = true
	p.usageError = ""
	p.lastUsageAttemptAt = p.now()
	p.mu.Unlock()
	p.publishAllMountedUI(ctx, host)
	return p.runUsageQueryBody(ctx, host, true)
}

func (p *Plugin) runUsageQueryBody(ctx context.Context, host *pluginsdk.Host, manual bool) quota.UsageResult {
	p.bindHost(host)
	settings := p.getSettings(ctx, host)
	cli, cliErr := p.checkCLIVersionFor(ctx, host, presets.Default(), settings.OverridePath, false)
	var cliVersion, cliFingerprint string
	if cliErr == nil && cli.Found {
		cliVersion = cli.Version
		cliFingerprint = cli.Fingerprint
	}
	res := quota.QueryUsageManual(ctx, quota.QueryUsageOptions{
		Store:        newHostStoreAdapter(host),
		OverridePath: settings.OverridePath,
		CLIVersion:   cliVersion,
		Fingerprint:  cliFingerprint,
		Timeout:      p.opts.UsageTimeout,
		Spawn:        p.spawnProcessFn(),
	})

	p.mu.Lock()
	persisted := p.applyUsageResultLocked(res, manual)
	p.mu.Unlock()

	if persisted != nil && host != nil {
		// 快照持久化失败不阻断界面展示。
		_ = host.Store().Set(ctx, StoreKeyUsageSnapshot, persisted)
	}
	p.publishAllMountedUI(ctx, host)
	return res
}

func (p *Plugin) applyUsageResultLocked(res quota.UsageResult, manual bool) *quota.UsageSnapshot {
	now := p.now()
	wasManual := manual || p.usageManualRequested
	p.usageLoading = false
	p.usageManualRequested = false
	p.lastUsageAttemptAt = now

	if res.CircuitBroken {
		p.usageCircuitOpen = true
		p.usageCircuitMsg = res.CircuitReason
		p.usageError = ""
		return nil
	}
	if res.OK && res.Snapshot != nil {
		cp := *res.Snapshot
		if p.opts.NowFunc != nil {
			cp.FetchedAtMs = now.UnixMilli()
		}
		p.lastUsage = &cp
		p.hadActiveMeter = true
		p.usageError = ""
		p.usageSignInHold = false
		p.usageRetryAfter = time.Time{}
		out := cp
		return &out
	}
	if res.SignInHold {
		p.usageSignInHold = true
	}
	if res.RetryAfterSec > 0 {
		p.usageRetryAfter = now.Add(time.Duration(res.RetryAfterSec) * time.Second)
	}
	// 静默自动刷新若遇瞬态失败且已有缓存快照，则保留现有配额显示不覆盖告警条；手动刷新始终暴露具体错误。
	if res.Error != "" && (wasManual || p.lastUsage == nil) {
		p.usageError = res.Error
	}
	return nil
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
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func parseActionBool(v any) (bool, bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case string:
		s := strings.ToLower(strings.TrimSpace(x))
		if s == "true" || s == "1" {
			return true, true
		}
		if s == "false" || s == "0" {
			return false, true
		}
	}
	return false, false
}

func parseActionInt(v any) (int, bool) {
	switch x := v.(type) {
	case float64:
		return int(x), true
	case int:
		return x, true
	case int64:
		return int(x), true
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return int(n), true
		}
	case string:
		trimmed := strings.TrimSpace(x)
		trimmed = strings.TrimPrefix(trimmed, "sec_")
		trimmed = strings.TrimPrefix(trimmed, "retry_")
		if n, err := strconv.Atoi(trimmed); err == nil {
			return n, true
		}
	}
	return 0, false
}
