// ui_handlers.go 实现单引擎原生设置页（与可选配额表盘扩展）的挂载、卸载、发布与交互动作处理。
package acpruntime

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func (p *Plugin) handleUIMount(ctx context.Context, req pluginapi.UIMountRequest, host *pluginsdk.Host) error {
	p.bindHost(host)
	if p.cfg.Quota != nil {
		p.cfg.Quota.Hydrate(ctx, host)
	}

	isSettings := req.SlotID == p.cfg.SettingsSlotID || req.Kind == pluginapi.UISlotNativeSettings
	isRailMeter := p.cfg.Quota != nil && (req.SlotID == p.cfg.Quota.RailMeterSlotID() || req.Kind == pluginapi.UISlotRailMeter)

	if isSettings {
		surfID := req.SurfaceID
		if surfID == "" {
			surfID = p.cfg.SettingsSlotID
		}
		slotID := req.SlotID
		if slotID == "" {
			slotID = p.cfg.SettingsSlotID
		}
		p.mu.Lock()
		p.settingsUI = uiSurfaceBinding{mounted: true, surfaceID: surfID, slotID: slotID}
		p.mu.Unlock()

		settings := p.getSettings(ctx, host)
		if err := p.publishNativeSettings(ctx, host); err != nil {
			return err
		}
		p.probeAsync(host, settings.OverridePath, false)
		return nil
	}

	if isRailMeter {
		settings := p.getSettings(ctx, host)
		if err := p.cfg.Quota.OnRailMeterMount(ctx, host, req); err != nil {
			return err
		}
		p.probeAsync(host, settings.OverridePath, false)
		return nil
	}
	return nil
}

func (p *Plugin) probeAsync(host *pluginsdk.Host, overridePath string, force bool) {
	if host == nil {
		return
	}
	go func() {
		probeCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cli, err := p.checkCLIVersion(probeCtx, host, overridePath, force)
		p.PublishAllMountedUI(probeCtx, host)
		if err == nil && cli.Found && cli.Supported && p.cfg.Quota != nil {
			p.cfg.Quota.OnSettingsMount(probeCtx, host, cli)
		}
	}()
}

func (p *Plugin) handleUIUnmount(_ context.Context, body pluginapi.UIUnmountBody, _ *pluginsdk.Host) error {
	unmountedSettings := false
	p.mu.Lock()
	if body.SurfaceID == p.settingsUI.surfaceID || body.SurfaceID == p.cfg.SettingsSlotID {
		p.settingsUI.mounted = false
		unmountedSettings = true
	}
	p.mu.Unlock()

	if p.cfg.Quota != nil {
		if unmountedSettings {
			p.cfg.Quota.OnSettingsUnmount()
		}
		p.cfg.Quota.OnRailMeterUnmount(body.SurfaceID)
	}
	return nil
}

func (p *Plugin) handleUIAction(ctx context.Context, req pluginapi.UIActionRequest, host *pluginsdk.Host) error {
	p.bindHost(host)
	if p.cfg.Quota != nil {
		if handled, err := p.cfg.Quota.HandleAction(ctx, req.ActionID, host); handled {
			return err
		}
	}

	values := decodeActionValues(req)
	switch req.ActionID {
	case ActionRecheck:
		settings := p.getSettings(ctx, host)
		p.mu.Lock()
		if p.recheckRunning {
			p.mu.Unlock()
			return nil
		}
		p.recheckRunning = true
		p.authWarning = ""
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
			if p.cfg.Quota != nil {
				p.cfg.Quota.OnRecheck(bgCtx, host)
			}
			_, _ = p.checkCLIVersion(bgCtx, host, settings.OverridePath, true)
			p.PublishAllMountedUI(bgCtx, host)
		}()
		return nil

	case ActionRefreshModels:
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
			_, err := p.listModels(bgCtx, pluginapi.EngineModelsRequest{EngineID: p.cfg.Engine.ID, Force: true}, host)
			p.mu.Lock()
			p.modelsLoading = false
			p.mu.Unlock()
			if err == nil && host != nil {
				_ = host.NotifyProviderChanged(bgCtx, "models_refreshed")
			}
			_ = p.publishNativeSettings(bgCtx, host)
		}()
		return nil

	case ActionSaveSettings:
		cur := p.getSettings(ctx, host)
		rawOverride := cur.OverridePath
		if v, ok := values[FieldOverridePath]; ok {
			if s, ok2 := v.(string); ok2 {
				rawOverride = s
			}
		}
		rawAutoTitle := cur.AutoTitleMode
		if p.cfg.Engine.SupportsAutoTitle {
			if v, ok := values[FieldAutoTitleMode]; ok {
				if s, ok2 := v.(string); ok2 {
					rawAutoTitle = s
				}
			}
		}
		rawDisconnectEnabled := cur.DisconnectRecoveryEnabled
		if v, ok := values[FieldDisconnectRecoveryEnabled]; ok {
			if b, ok2 := parseActionBool(v); ok2 {
				rawDisconnectEnabled = b
			}
		}
		rawDisconnectRetries := cur.DisconnectMaxRetries
		if v, ok := values[FieldDisconnectMaxRetries]; ok {
			if n, ok2 := parseActionInt(v); ok2 {
				rawDisconnectRetries = n
			}
		}
		rawStallEnabled := cur.SSEStallRecoveryEnabled
		rawStallThreshold := cur.SSEStallThresholdSec
		rawStallRetries := cur.SSEStallMaxRetries
		if p.cfg.Engine.SupportsSSEStallRecovery {
			if v, ok := values[FieldSSEStallRecoveryEnabled]; ok {
				if b, ok2 := parseActionBool(v); ok2 {
					rawStallEnabled = b
				}
			}
			if v, ok := values[FieldSSEStallThresholdSec]; ok {
				if n, ok2 := parseActionInt(v); ok2 {
					rawStallThreshold = n
				}
			}
			if v, ok := values[FieldSSEStallMaxRetries]; ok {
				if n, ok2 := parseActionInt(v); ok2 {
					rawStallRetries = n
				}
			}
		}

		rawAutoCompactEnabled := cur.AutoCompactEnabled
		rawAutoCompactPct := cur.AutoCompactThresholdPct
		if _, _, canCompact := supportsCompactionDialect(p.cfg.Engine.Dialect); canCompact {
			if v, ok := values[FieldAutoCompactEnabled]; ok {
				if b, ok2 := parseActionBool(v); ok2 {
					rawAutoCompactEnabled = b
				}
			}
			if v, ok := values[FieldAutoCompactThresholdPct]; ok {
				if n, ok2 := parseActionInt(v); ok2 {
					rawAutoCompactPct = n
				}
			}
		}

		saved, retired, err := p.applySaveSettings(ctx, host, saveSettingsInput{
			OverridePath:              rawOverride,
			AutoTitleMode:             rawAutoTitle,
			DisconnectRecoveryEnabled: rawDisconnectEnabled,
			DisconnectMaxRetries:      rawDisconnectRetries,
			SSEStallRecoveryEnabled:   rawStallEnabled,
			SSEStallThresholdSec:      rawStallThreshold,
			SSEStallMaxRetries:        rawStallRetries,
			AutoCompactEnabled:        rawAutoCompactEnabled,
			AutoCompactThresholdPct:   rawAutoCompactPct,
		})
		if err != nil {
			p.mu.Lock()
			p.formDraft = &SettingsFormValues{
				OverridePath:              rawOverride,
				AutoTitleMode:             rawAutoTitle,
				DisconnectRecoveryEnabled: rawDisconnectEnabled,
				DisconnectMaxRetries:      "retry_" + strconv.Itoa(rawDisconnectRetries),
				SSEStallRecoveryEnabled:   rawStallEnabled,
				SSEStallThresholdSec:      "sec_" + strconv.Itoa(rawStallThreshold),
				SSEStallMaxRetries:        "retry_" + strconv.Itoa(rawStallRetries),
				AutoCompactEnabled:        rawAutoCompactEnabled,
				AutoCompactThresholdPct:   "pct_" + strconv.Itoa(rawAutoCompactPct),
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
		p.probeAsync(host, saved.OverridePath, false)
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

// PublishAllMountedUI 重新发布所有处于挂载状态的原生界面（设置页与可选侧栏配额环）。
func (p *Plugin) PublishAllMountedUI(ctx context.Context, host *pluginsdk.Host) {
	p.mu.Lock()
	sMounted := p.settingsUI.mounted
	p.mu.Unlock()
	if sMounted {
		_ = p.publishNativeSettings(ctx, host)
	}
	if p.cfg.Quota != nil {
		_ = p.PublishRailMeter(host)
	}
}

// PublishRailMeter 将当前缓存 CLI 状态交给 QuotaExtension 发布侧栏配额环。
func (p *Plugin) PublishRailMeter(host *pluginsdk.Host) error {
	if p.cfg.Quota == nil || host == nil {
		return nil
	}
	p.mu.Lock()
	var cli VersionCheckResult
	if p.cachedCLI != nil {
		cli = *p.cachedCLI
	}
	p.mu.Unlock()
	return p.cfg.Quota.PublishRailMeter(host, cli)
}

func (p *Plugin) publishNativeSettings(ctx context.Context, host *pluginsdk.Host) error {
	if host == nil {
		return nil
	}
	st := p.buildSettingsState(ctx, host)
	doc := BuildNativeSettingsDocument(st)

	p.uiPublishMu.Lock()
	defer p.uiPublishMu.Unlock()
	p.mu.Lock()
	binding := p.settingsUI
	p.mu.Unlock()
	rev := p.settingsRev.Add(1)
	return enginekit.PublishDocumentExplicit(host, binding.surfaceID, binding.slotID, rev, doc)
}

func (p *Plugin) buildSettingsState(ctx context.Context, host *pluginsdk.Host) NativeSettingsState {
	settings := p.getSettings(ctx, host)
	locale := ""
	if host != nil {
		locale = host.Locale()
	}

	p.mu.Lock()
	var cli VersionCheckResult
	if p.cachedCLI != nil {
		cli = *p.cachedCLI
	}
	activeProfiles := 0
	if p.pool != nil {
		activeProfiles = p.pool.Size()
	}
	activeTurns := len(p.activeTurns)

	var (
		models    []pluginapi.EngineModel
		cmds      []acpkit.SlashCommand
		fromCache bool
		cachedAt  int64
	)
	if p.lastDiscovery != nil {
		models = ToEngineModels(p.cfg.Engine.ID, p.lastDiscovery.Catalog.Models)
		cmds = append([]acpkit.SlashCommand(nil), p.lastDiscovery.Catalog.Commands...)
		fromCache = p.lastDiscovery.FromCache
		cachedAt = p.lastDiscovery.Catalog.FetchedAtMs
	}
	modelsErr := p.modelsError
	modelsLoading := p.modelsLoading
	authWarning := p.authWarning

	form := SettingsFormValues{
		OverridePath:              settings.OverridePath,
		AutoTitleMode:             settings.AutoTitleMode,
		DisconnectRecoveryEnabled: settings.DisconnectRecoveryEnabled,
		DisconnectMaxRetries:      "retry_" + strconv.Itoa(settings.DisconnectMaxRetries),
		SSEStallRecoveryEnabled:   settings.SSEStallRecoveryEnabled,
		SSEStallThresholdSec:      "sec_" + strconv.Itoa(settings.SSEStallThresholdSec),
		SSEStallMaxRetries:        "retry_" + strconv.Itoa(settings.SSEStallMaxRetries),
		AutoCompactEnabled:        settings.AutoCompactEnabled,
		AutoCompactThresholdPct:   "pct_" + strconv.Itoa(settings.AutoCompactThresholdPct),
	}
	if p.formDraft != nil {
		form = *p.formDraft
	}
	formErr := p.formError
	formSuccess := p.formSuccess
	p.mu.Unlock()

	now := p.Now()
	var (
		quotaKPI     *enginekit.KPISpec
		quotaSection *enginekit.QuotaSectionSpec
		quotaAlerts  []enginekit.CalloutSpec
	)
	if p.cfg.Quota != nil {
		quotaKPI, quotaSection, quotaAlerts = p.cfg.Quota.BuildSettingsQuota(locale, cli, now)
	}

	return NativeSettingsState{
		SlotID:           p.cfg.SettingsSlotID,
		TitleZh:          p.cfg.SettingsTitleZh,
		TitleEn:          p.cfg.SettingsTitleEn,
		SubtitleZh:       p.cfg.SettingsSubtitleZh,
		SubtitleEn:       p.cfg.SettingsSubtitleEn,
		Icon:             p.cfg.SettingsIcon,
		Priority:         p.cfg.SettingsPriority,
		Engine:           p.cfg.Engine,
		Locale:           locale,
		CLI:              cli,
		SSHWarning:       FormatSSHWarning(locale, cli.SSHEnvVar, p.cfg.Engine.LoginCommand),
		AuthWarning:      authWarning,
		ActiveProfiles:   activeProfiles,
		ActiveTurns:      activeTurns,
		QuotaKPI:         quotaKPI,
		QuotaSection:     quotaSection,
		QuotaAlerts:      quotaAlerts,
		Models:           models,
		Commands:         cmds,
		ModelsFromCache:  fromCache,
		ModelsCachedAtMs: cachedAt,
		ModelsError:      modelsErr,
		ModelsLoading:    modelsLoading,
		Form:             form,
		FormError:        formErr,
		FormSuccess:      formSuccess,
		Now:              now,
	}
}

type saveSettingsInput struct {
	OverridePath              string
	AutoTitleMode             string
	DisconnectRecoveryEnabled bool
	DisconnectMaxRetries      int
	SSEStallRecoveryEnabled   bool
	SSEStallThresholdSec      int
	SSEStallMaxRetries        int
	AutoCompactEnabled        bool
	AutoCompactThresholdPct   int
}

func (p *Plugin) applySaveSettings(ctx context.Context, host *pluginsdk.Host, in saveSettingsInput) (NormalizedSettings, int, error) {
	vOver, err := ValidateOverridePath(in.OverridePath)
	if err != nil {
		return NormalizedSettings{}, 0, err
	}
	autoTitleMode := DefaultAutoTitleMode
	if p.cfg.Engine.SupportsAutoTitle {
		autoTitleMode, err = ValidateAutoTitleMode(in.AutoTitleMode)
		if err != nil {
			return NormalizedSettings{}, 0, err
		}
	}
	disconnectRetries, err := ValidateDisconnectMaxRetries(in.DisconnectMaxRetries)
	if err != nil {
		return NormalizedSettings{}, 0, err
	}
	thresholdSec := DefaultSSEStallThresholdSec
	maxRetries := DefaultSSEStallMaxRetries
	stallEnabled := false
	if p.cfg.Engine.SupportsSSEStallRecovery {
		stallEnabled = in.SSEStallRecoveryEnabled
		thresholdSec, err = ValidateSSEStallThresholdSec(in.SSEStallThresholdSec)
		if err != nil {
			return NormalizedSettings{}, 0, err
		}
		maxRetries, err = ValidateSSEStallMaxRetries(in.SSEStallMaxRetries)
		if err != nil {
			return NormalizedSettings{}, 0, err
		}
	}

	autoCompactEnabled := false
	autoCompactPct := DefaultAutoCompactThresholdPct
	if _, _, canCompact := supportsCompactionDialect(p.cfg.Engine.Dialect); canCompact {
		autoCompactEnabled = in.AutoCompactEnabled
		autoCompactPct, err = ValidateAutoCompactThresholdPct(in.AutoCompactThresholdPct)
		if err != nil {
			return NormalizedSettings{}, 0, err
		}
	}

	next := NormalizedSettings{
		OverridePath:              vOver,
		AutoTitleMode:             autoTitleMode,
		DisconnectRecoveryEnabled: in.DisconnectRecoveryEnabled,
		DisconnectMaxRetries:      disconnectRetries,
		SSEStallRecoveryEnabled:   stallEnabled,
		SSEStallThresholdSec:      thresholdSec,
		SSEStallMaxRetries:        maxRetries,
		AutoCompactEnabled:        autoCompactEnabled,
		AutoCompactThresholdPct:   autoCompactPct,
	}
	pathChanged, err := p.saveSettings(ctx, host, next)
	if err != nil {
		return NormalizedSettings{}, 0, err
	}

	retired := 0
	if pathChanged {
		retired = p.retirePool()
		p.invalidateVersionCache()
		_ = p.catalogCache.Invalidate(ctx)
		if host != nil {
			_ = host.NotifyProviderChanged(ctx, "settings_changed")
		}
	}
	return next, retired, nil
}

func decodeActionValues(req pluginapi.UIActionRequest) map[string]any {
	if len(req.Payload) == 0 {
		return nil
	}
	ev, err := pluginsdk.DecodeUIActionEvent(req)
	if err != nil || len(ev.Values) == 0 {
		return nil
	}
	out := make(map[string]any, len(ev.Values))
	for k, raw := range ev.Values {
		var v any
		if json.Unmarshal(raw, &v) == nil {
			out[k] = v
		}
	}
	return out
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
		trimmed = strings.TrimPrefix(trimmed, "pct_")
		if n, err := strconv.Atoi(trimmed); err == nil {
			return n, true
		}
	}
	return 0, false
}
