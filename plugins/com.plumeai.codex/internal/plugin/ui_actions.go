// ui_actions.go 实现 native_settings 与 rail_meter 的挂载生命周期及全部原生交互按钮动作处理。
package plugin

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/engine"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/translator"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func (p *Plugin) handleUIMount(ctx context.Context, req pluginapi.UIMountRequest, h *pluginsdk.Host) error {
	p.bridge.bind(h)
	p.hydrateCachesFromStore(ctx, h)

	if string(req.Kind) == string(uischema.SlotRailMeter) || req.SurfaceID == RailMeterID {
		p.mu.Lock()
		p.railMeterMounted = true
		p.mu.Unlock()
		p.publishRailMeter(h)
		return nil
	}

	if string(req.Kind) == string(uischema.SlotNativeSettings) || req.SlotID == NativeSettingsID || req.SurfaceID == NativeSettingsID {
		p.mu.Lock()
		p.settingsMounted = true
		hasSnap := p.lastRateLimits != nil
		p.mu.Unlock()

		p.publishNativeSettings(ctx, h)
		if hasSnap {
			p.publishRailMeter(h)
		}
		go func() {
			probeCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			cli, err := p.discovery.ProbeCLI(probeCtx, false)
			p.mu.Lock()
			if err != nil {
				p.lastCLI = engine.CLIInfo{Found: false, Error: translator.FormatErrorMessage(err)}
				p.lastRuntimeErr = translator.FormatErrorMessage(err)
			} else {
				p.lastCLI = cli
				p.lastRuntimeErr = ""
			}
			mounted := p.settingsMounted
			p.mu.Unlock()
			if mounted {
				p.publishNativeSettings(probeCtx, h)
			}
		}()
		return nil
	}
	return nil
}

func (p *Plugin) handleUIUnmount(_ context.Context, body pluginapi.UIUnmountBody, _ *pluginsdk.Host) error {
	p.mu.Lock()
	if body.SurfaceID == NativeSettingsID || strings.HasSuffix(body.SurfaceID, ":"+NativeSettingsID) {
		p.settingsMounted = false
		p.draft = nil
	}
	if body.SurfaceID == RailMeterID || strings.HasSuffix(body.SurfaceID, ":"+RailMeterID) {
		p.railMeterMounted = false
	}
	p.mu.Unlock()
	return nil
}

func (p *Plugin) handleUIAction(ctx context.Context, req pluginapi.UIActionRequest, h *pluginsdk.Host) error {
	p.bridge.bind(h)
	actionID := req.ActionID
	var values map[string]json.RawMessage
	if len(req.Payload) > 0 {
		if ev, err := pluginsdk.DecodeUIActionEvent(req); err == nil {
			if ev.ActionID != "" {
				actionID = ev.ActionID
			}
			values = ev.Values
		}
	}

	// 侧栏配额指示器刷新动作：异步执行以避免撞上 5s OnAction 超时。
	if req.SurfaceID == RailMeterID || req.SlotID == string(uischema.SlotRailMeter) || actionID == "refresh" {
		p.triggerReadQuotaAsync(ctx, h)
		return nil
	}

	// 若动作携带了设置表单值，先保留草稿避免用户未保存输入丢失。
	if len(values) > 0 {
		draft := p.extractDraftFromValues(ctx, values)
		p.mu.Lock()
		p.draft = &draft
		p.mu.Unlock()
	}

	switch actionID {
	case ActionSaveSettings:
		p.performSaveSettings(ctx, h, values)
	case ActionRestartServer:
		p.triggerRestartServerAsync(ctx, h)
	case ActionReadQuota:
		p.triggerReadQuotaAsync(ctx, h)
	case ActionRefreshModels:
		p.triggerRefreshModelsAsync(ctx, h)
	default:
		p.publishNativeSettings(ctx, h)
	}
	return nil
}

func (p *Plugin) performSaveSettings(ctx context.Context, h *pluginsdk.Host, values map[string]json.RawMessage) {
	draft := p.extractDraftFromValues(ctx, values)
	draft.OverridePathErr = ""
	draft.DefaultEffortErr = ""
	draft.ExtraArgsErr = ""

	normPath, pathErr := engine.ValidateOverridePath(draft.OverridePath)
	if pathErr != nil {
		draft.OverridePathErr = pathErr.Error()
	}
	normEffort, effortErr := engine.ValidateDefaultEffort(draft.DefaultEffort)
	if effortErr != nil {
		draft.DefaultEffortErr = effortErr.Error()
	}
	parsedArgs, parseErr := engine.ParseExtraArgsInput(draft.ExtraArgsText)
	var normArgs []string
	if parseErr != nil {
		draft.ExtraArgsErr = parseErr.Error()
	} else {
		var argsErr error
		normArgs, argsErr = engine.ValidateExtraArgs(parsedArgs)
		if argsErr != nil {
			draft.ExtraArgsErr = argsErr.Error()
		}
	}

	if draft.OverridePathErr != "" || draft.DefaultEffortErr != "" || draft.ExtraArgsErr != "" {
		draft.FeedbackTone = uischema.ToneDanger
		draft.FeedbackMessage = "配置校验未通过，请修正标红项后再保存。"
		p.mu.Lock()
		p.draft = &draft
		p.mu.Unlock()
		p.publishNativeSettings(ctx, h)
		return
	}

	prev, _ := p.readSettings(ctx)
	sc := h.Settings()
	if err := sc.Set(ctx, engine.SettingsKeyOverridePath, normPath); err != nil {
		p.setSaveErrorDraft(ctx, h, draft, err)
		return
	}
	if err := sc.Set(ctx, engine.SettingsKeyDefaultEffort, normEffort); err != nil {
		p.setSaveErrorDraft(ctx, h, draft, err)
		return
	}
	if err := sc.Set(ctx, engine.SettingsKeyFastMode, draft.FastMode); err != nil {
		p.setSaveErrorDraft(ctx, h, draft, err)
		return
	}
	if err := sc.Set(ctx, engine.SettingsKeyAutoMarkRead, draft.AutoMarkRead); err != nil {
		p.setSaveErrorDraft(ctx, h, draft, err)
		return
	}
	if err := sc.Set(ctx, engine.SettingsKeyExtraArgs, normArgs); err != nil {
		p.setSaveErrorDraft(ctx, h, draft, err)
		return
	}

	next := protocol.PluginSettings{
		OverridePath:  normPath,
		DefaultEffort: normEffort,
		FastMode:      draft.FastMode,
		AutoMarkRead:  draft.AutoMarkRead,
		ExtraArgs:     normArgs,
	}
	p.hostPool.SetAutoMarkRead(next.AutoMarkRead)
	needRestart := prev.OverridePath != next.OverridePath || !equalStringSlice(prev.ExtraArgs, next.ExtraArgs)

	savedDraft := DraftFromSettings(next)
	savedDraft.FeedbackTone = uischema.ToneSuccess
	savedDraft.FeedbackMessage = "设置已保存。"
	if needRestart {
		savedDraft.FeedbackMessage = "设置已保存，正在后台重启共享 app-server…"
	}

	p.mu.Lock()
	p.draft = &savedDraft
	p.lastRuntimeErr = ""
	p.mu.Unlock()

	if err := h.NotifyProviderChanged(ctx, "settings_updated"); err != nil && p.logger != nil {
		p.logger.Warn("Failed to emit provider.changed after saving settings", "error", err.Error())
	}
	if err := h.HostAction(ctx, uischema.HostAction{
		Kind:    uischema.HostActionNotify,
		Payload: map[string]any{"message": savedDraft.FeedbackMessage, "tone": string(savedDraft.FeedbackTone)},
	}); err != nil && p.logger != nil {
		p.logger.Warn("Host notify action skipped", "error", err.Error())
	}
	p.publishNativeSettings(ctx, h)

	if needRestart {
		go func(baseDraft SettingsFormDraft) {
			bgCtx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()
			cli, _ := p.discovery.ProbeCLI(bgCtx, true)
			p.mu.Lock()
			p.lastCLI = cli
			p.mu.Unlock()
			if cli.Found {
				ver := ""
				if cli.Version != nil {
					ver = *cli.Version
				}
				if _, err := p.hostPool.Restart(bgCtx, "settings_updated", ver); err != nil {
					baseDraft.FeedbackTone = uischema.ToneWarning
					baseDraft.FeedbackMessage = "设置已保存，但重启共享服务失败：" + translator.FormatErrorMessage(err)
				} else {
					baseDraft.FeedbackMessage = "设置已保存并已重启共享 app-server。"
				}
			} else {
				p.hostPool.Shutdown("settings_updated")
				baseDraft.FeedbackMessage = "设置已保存。"
			}
			p.mu.Lock()
			p.draft = &baseDraft
			p.mu.Unlock()
			_ = h.NotifyProviderChanged(bgCtx, "settings_restarted")
			p.publishNativeSettings(bgCtx, h)
		}(savedDraft)
	} else if prev.FastMode != next.FastMode || prev.DefaultEffort != next.DefaultEffort {
		p.syncLiveThreadSettingsAsync(prev, next)
	}
}

func (p *Plugin) triggerRestartServerAsync(ctx context.Context, h *pluginsdk.Host) {
	p.mu.Lock()
	if p.restartingServer {
		p.mu.Unlock()
		return
	}
	p.restartingServer = true
	p.mu.Unlock()
	go func() {
		defer func() {
			p.mu.Lock()
			p.restartingServer = false
			p.mu.Unlock()
		}()
		bgCtx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		p.performRestartServer(bgCtx, h)
	}()
	_ = ctx
}

func (p *Plugin) triggerReadQuotaAsync(ctx context.Context, h *pluginsdk.Host) {
	p.mu.Lock()
	if p.readingQuota {
		p.mu.Unlock()
		return
	}
	p.readingQuota = true
	p.lastRateErr = ""
	shouldPublishLoading := p.hadActiveRailMeter || p.lastRateLimits.HasValidWindow()
	p.mu.Unlock()
	go func() {
		defer func() {
			p.mu.Lock()
			p.readingQuota = false
			p.mu.Unlock()
		}()
		if shouldPublishLoading {
			p.publishRailMeter(h)
		}
		bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		p.performReadQuota(bgCtx, h)
	}()
	_ = ctx
}

func (p *Plugin) triggerRefreshModelsAsync(ctx context.Context, h *pluginsdk.Host) {
	p.mu.Lock()
	if p.refreshingModels {
		p.mu.Unlock()
		return
	}
	p.refreshingModels = true
	p.mu.Unlock()
	go func() {
		defer func() {
			p.mu.Lock()
			p.refreshingModels = false
			p.mu.Unlock()
		}()
		bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		p.performRefreshModels(bgCtx, h)
	}()
	_ = ctx
}

func (p *Plugin) setSaveErrorDraft(ctx context.Context, h *pluginsdk.Host, draft SettingsFormDraft, err error) {
	draft.FeedbackTone = uischema.ToneDanger
	draft.FeedbackMessage = "保存设置失败：" + translator.FormatErrorMessage(err)
	p.mu.Lock()
	p.draft = &draft
	p.mu.Unlock()
	p.publishNativeSettings(ctx, h)
}

func (p *Plugin) performRestartServer(ctx context.Context, h *pluginsdk.Host) {
	cli, err := p.discovery.ProbeCLI(ctx, true)
	p.mu.Lock()
	if err != nil {
		p.lastCLI = engine.CLIInfo{Found: false, Error: translator.FormatErrorMessage(err)}
		p.lastRuntimeErr = translator.FormatErrorMessage(err)
	} else {
		p.lastCLI = cli
		p.lastRuntimeErr = ""
	}
	p.mu.Unlock()

	if err == nil && cli.Found {
		ver := ""
		if cli.Version != nil {
			ver = *cli.Version
		}
		if _, rerr := p.hostPool.Restart(ctx, "manual_restart", ver); rerr != nil {
			p.mu.Lock()
			p.lastRuntimeErr = translator.FormatErrorMessage(rerr)
			p.mu.Unlock()
		}
	} else {
		p.hostPool.Shutdown("manual_restart")
	}

	if nerr := h.NotifyProviderChanged(ctx, "server_restarted"); nerr != nil && p.logger != nil {
		p.logger.Warn("Failed to emit provider.changed after server restart", "error", nerr.Error())
	}
	p.publishNativeSettings(ctx, h)
}

func (p *Plugin) performReadQuota(ctx context.Context, h *pluginsdk.Host) engine.RateLimitsResult {
	res := p.discovery.ReadRateLimits(ctx)
	p.mu.Lock()
	// 在发布终态文档前先清掉 readingQuota，避免 publishRailMeter 仍以 Loading=true 禁用刷新按钮。
	p.readingQuota = false
	switch {
	case res.IsThirdParty:
		p.lastRateLimits = nil
		p.lastRateLimitsAt = res.FetchedAtMs
		p.lastRateAuthReq = false
		p.lastRateIsThirdParty = true
		p.lastRateErr = ""
		p.hadActiveRailMeter = false
	case res.AuthRequired:
		p.lastRateLimits = nil
		p.lastRateLimitsAt = res.FetchedAtMs
		p.lastRateAuthReq = true
		p.lastRateIsThirdParty = false
		p.lastRateErr = res.Error
	case res.Snapshot.HasValidWindow():
		p.lastRateLimits = res.Snapshot.Clone()
		p.lastRateLimitsAt = res.FetchedAtMs
		p.lastRateAuthReq = false
		p.lastRateIsThirdParty = false
		p.lastRateErr = res.Error
		p.hadActiveRailMeter = true
	default:
		// 因为单次网络/RPC 抖动或空窗口回包不应抹掉已展示的有效配额，所以保留既有快照仅更新错误提示。
		p.lastRateAuthReq = false
		p.lastRateIsThirdParty = false
		p.lastRateErr = res.Error
		if p.lastRateLimits == nil && res.Snapshot != nil {
			p.lastRateLimits = res.Snapshot.Clone()
			p.lastRateLimitsAt = res.FetchedAtMs
		}
	}
	settingsMounted := p.settingsMounted
	p.mu.Unlock()

	p.publishRailMeter(h)
	if settingsMounted {
		p.publishNativeSettings(ctx, h)
	}
	return res
}

func (p *Plugin) performRefreshModels(ctx context.Context, h *pluginsdk.Host) engine.ListModelsResult {
	res, err := p.discovery.ListModels(ctx, true)
	p.mu.Lock()
	p.lastCLI = res.CLI
	if err == nil {
		p.lastModels = append([]pluginapi.EngineModel(nil), res.Models...)
		p.lastModelsCache = res.FromCache
		p.lastModelsCachedAt = time.Now().UnixMilli()
	}
	p.lastModelsErr = res.Error
	p.mu.Unlock()

	if nerr := h.NotifyProviderChanged(ctx, "models_refreshed"); nerr != nil && p.logger != nil {
		p.logger.Warn("Failed to emit provider.changed after model refresh", "error", nerr.Error())
	}
	p.publishNativeSettings(ctx, h)
	return res
}
