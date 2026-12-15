// ui_actions.go 实现 native_settings 挂载生命周期、设置读取与保存校验、模型刷新和会话进程重启动作。
package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/engine"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/protocol"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/translator"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func (p *Plugin) handleUIMount(ctx context.Context, req pluginapi.UIMountRequest, h *pluginsdk.Host) error {
	p.bridge.bind(h)
	p.hydrateCacheFromStore(ctx, h)

	if string(req.Kind) == string(uischema.SlotNativeSettings) || req.SlotID == NativeSettingsID || req.SurfaceID == NativeSettingsID {
		p.mu.Lock()
		p.settingsMounted = true
		p.mu.Unlock()
		p.publishNativeSettings(ctx, h)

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
			needPkgLoad := err == nil && cli.Found && !p.packagesLoaded && !p.packagesLoading
			p.mu.Unlock()
			if mounted {
				p.publishNativeSettings(probeCtx, h)
				if needPkgLoad {
					p.triggerRefreshPackagesAsync(h)
				}
			}
		}()
	}
	return nil
}

func (p *Plugin) handleUIUnmount(_ context.Context, body pluginapi.UIUnmountBody, _ *pluginsdk.Host) error {
	p.mu.Lock()
	if body.SurfaceID == NativeSettingsID || strings.HasSuffix(body.SurfaceID, ":"+NativeSettingsID) {
		p.settingsMounted = false
		p.draft = nil
		p.pendingPkgOp = nil
		p.pkgSourceErr = ""
	}
	p.mu.Unlock()
	return nil
}

func (p *Plugin) handleLocaleChanged(ctx context.Context, _ string, h *pluginsdk.Host) error {
	p.bridge.bind(h)
	p.mu.Lock()
	mounted := p.settingsMounted
	p.mu.Unlock()
	if mounted {
		p.publishNativeSettings(ctx, h)
	}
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

	if len(values) > 0 {
		p.capturePackageSourceInput(values)
		draft := p.extractDraftFromValues(ctx, values)
		p.mu.Lock()
		p.draft = &draft
		p.mu.Unlock()
	}

	switch {
	case actionID == ActionSaveSettings:
		p.performSaveSettings(ctx, h, values)
	case actionID == ActionRestartPool:
		p.triggerRestartPoolAsync(h)
	case actionID == ActionRefreshModels:
		p.triggerRefreshModelsAsync(h)
	case actionID == ActionRefreshPackages:
		p.triggerRefreshPackagesAsync(h)
	case actionID == ActionUpdatePackages:
		p.triggerUpdatePackagesAsync(h)
	case actionID == ActionInstallPackage:
		p.requestInstallPackage(ctx, h, values)
	case actionID == ActionConfirmPackageOp:
		p.confirmPendingPackageOpAsync(h)
	case actionID == ActionCancelPackageOp:
		p.cancelPendingPackageOp(ctx, h)
	case strings.HasPrefix(actionID, ActionRemovePackagePrefix):
		p.requestRemovePackage(ctx, h, actionID)
	default:
		p.publishNativeSettings(ctx, h)
	}
	return nil
}

func (p *Plugin) performSaveSettings(ctx context.Context, h *pluginsdk.Host, values map[string]json.RawMessage) {
	m := messagesFor(hostLocale(h))
	draft := p.extractDraftFromValues(ctx, values)
	draft.DefaultThinkingErr = ""
	draft.SandboxModeErr = ""
	draft.ProjectTrustErr = ""
	draft.OverridePathErr = ""
	draft.ExtraArgsErr = ""

	normThink, thinkErr := engine.ValidateDefaultThinking(draft.DefaultThinking)
	if thinkErr != nil {
		draft.DefaultThinkingErr = thinkErr.Error()
	}
	normSandbox, sbErr := engine.ValidateSandboxMode(draft.SandboxMode)
	if sbErr != nil {
		draft.SandboxModeErr = sbErr.Error()
	}
	normTrust, trustErr := engine.ValidateProjectTrust(draft.ProjectTrust)
	if trustErr != nil {
		draft.ProjectTrustErr = trustErr.Error()
	}
	normPath, pathErr := engine.ValidateOverridePath(draft.OverridePath)
	if pathErr != nil {
		draft.OverridePathErr = pathErr.Error()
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

	if draft.DefaultThinkingErr != "" || draft.SandboxModeErr != "" || draft.ProjectTrustErr != "" || draft.OverridePathErr != "" || draft.ExtraArgsErr != "" {
		draft.FeedbackTone = uischema.ToneDanger
		draft.FeedbackMessage = m.msgValidationFailed
		p.mu.Lock()
		p.draft = &draft
		p.mu.Unlock()
		p.publishNativeSettings(ctx, h)
		return
	}

	prev, _ := p.readSettings(ctx)
	sc := h.Settings()
	for _, kv := range []struct {
		key string
		val any
	}{
		{engine.SettingsKeyDefaultThinking, normThink},
		{engine.SettingsKeySandboxMode, normSandbox},
		{engine.SettingsKeyProjectTrust, normTrust},
		{engine.SettingsKeyEnableBridge, draft.EnableBridge},
		{engine.SettingsKeyLoadUserExtensions, draft.LoadUserExtensions},
		{engine.SettingsKeyOverridePath, normPath},
		{engine.SettingsKeyExtraArgs, normArgs},
	} {
		if err := sc.Set(ctx, kv.key, kv.val); err != nil {
			draft.FeedbackTone = uischema.ToneDanger
			draft.FeedbackMessage = fmt.Sprintf(m.msgSaveFailedFmt, translator.FormatErrorMessage(err))
			p.mu.Lock()
			p.draft = &draft
			p.mu.Unlock()
			p.publishNativeSettings(ctx, h)
			return
		}
	}

	next := protocol.PluginSettings{
		OverridePath:       normPath,
		DefaultThinking:    normThink,
		SandboxMode:        normSandbox,
		ProjectTrust:       normTrust,
		EnableBridge:       draft.EnableBridge,
		LoadUserExtensions: draft.LoadUserExtensions,
		ExtraArgs:          normArgs,
	}
	needRestart := prev.OverridePath != next.OverridePath ||
		prev.SandboxMode != next.SandboxMode ||
		prev.ProjectTrust != next.ProjectTrust ||
		prev.EnableBridge != next.EnableBridge ||
		prev.LoadUserExtensions != next.LoadUserExtensions ||
		!equalStringSlices(prev.ExtraArgs, next.ExtraArgs)

	savedDraft := DraftFromSettings(next)
	savedDraft.FeedbackTone = uischema.ToneSuccess
	savedDraft.FeedbackMessage = m.msgSaved
	if needRestart {
		savedDraft.FeedbackMessage = m.msgSavedRestarting
	}

	p.mu.Lock()
	p.draft = &savedDraft
	p.lastRuntimeErr = ""
	p.mu.Unlock()

	_ = h.NotifyProviderChanged(ctx, "settings_updated")
	_ = h.HostAction(ctx, uischema.HostAction{
		Kind:    uischema.HostActionNotify,
		Payload: map[string]any{"message": savedDraft.FeedbackMessage, "tone": string(savedDraft.FeedbackTone)},
	})
	p.publishNativeSettings(ctx, h)

	if needRestart {
		go func(baseDraft SettingsFormDraft) {
			bgCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			p.pool.ShutdownAll("settings_updated")
			if p.extUI != nil {
				p.extUI.ClearAll()
			}
			p.discovery.InvalidateAll(bgCtx)
			cli, _ := p.discovery.ProbeCLI(bgCtx, true)
			baseDraft.FeedbackMessage = messagesFor(hostLocale(h)).msgSavedRestarted
			p.mu.Lock()
			p.lastCLI = cli
			p.draft = &baseDraft
			p.mu.Unlock()
			_ = h.NotifyProviderChanged(bgCtx, "settings_restarted")
			p.publishNativeSettings(bgCtx, h)
		}(savedDraft)
	}
}

func (p *Plugin) triggerRestartPoolAsync(h *pluginsdk.Host) {
	p.mu.Lock()
	if p.restartingPool {
		p.mu.Unlock()
		return
	}
	p.restartingPool = true
	p.mu.Unlock()
	go func() {
		defer func() {
			p.mu.Lock()
			p.restartingPool = false
			p.mu.Unlock()
		}()
		bgCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		p.pool.ShutdownAll("manual_restart")
		if p.extUI != nil {
			p.extUI.ClearAll()
		}
		cli, err := p.discovery.ProbeCLI(bgCtx, true)
		p.mu.Lock()
		if err != nil {
			p.lastCLI = engine.CLIInfo{Found: false, Error: translator.FormatErrorMessage(err)}
			p.lastRuntimeErr = translator.FormatErrorMessage(err)
		} else {
			p.lastCLI = cli
			p.lastRuntimeErr = ""
		}
		p.mu.Unlock()
		_ = h.NotifyProviderChanged(bgCtx, "pool_restarted")
		p.publishNativeSettings(bgCtx, h)
	}()
}

func (p *Plugin) triggerRefreshModelsAsync(h *pluginsdk.Host) {
	p.mu.Lock()
	if p.refreshingModels {
		p.mu.Unlock()
		return
	}
	p.refreshingModels = true
	p.mu.Unlock()
	p.publishNativeSettings(context.Background(), h)

	go func() {
		defer func() {
			p.mu.Lock()
			p.refreshingModels = false
			p.mu.Unlock()
			p.publishNativeSettings(context.Background(), h)
		}()
		bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		res, err := p.discovery.ListModels(bgCtx, true)
		p.mu.Lock()
		p.lastCLI = res.CLI
		if err == nil {
			p.lastModels = append([]pluginapi.EngineModel(nil), res.Models...)
			p.lastModelsCache = res.FromCache
		}
		p.lastModelsErr = res.Error
		p.mu.Unlock()
		_ = h.NotifyProviderChanged(bgCtx, "models_refreshed")
	}()
}

func (p *Plugin) hydrateCacheFromStore(ctx context.Context, h *pluginsdk.Host) {
	if h == nil {
		return
	}
	raw, ok, err := h.Store().Get(ctx, engine.ModelCacheStoreKey)
	if err != nil || !ok || len(raw) == 0 {
		return
	}
	var snap enginekit.CatalogSnapshot
	if json.Unmarshal(raw, &snap) == nil && len(snap.Models) > 0 {
		p.mu.Lock()
		if len(p.lastModels) == 0 {
			p.lastModels = snap.Models
			p.lastModelsCache = true
		}
		p.mu.Unlock()
	}
}

func (p *Plugin) extractDraftFromValues(ctx context.Context, values map[string]json.RawMessage) SettingsFormDraft {
	settings, _ := p.readSettings(ctx)
	draft := DraftFromSettings(settings)
	if raw, ok := values[ControlDefaultThinking]; ok {
		var s string
		if json.Unmarshal(raw, &s) == nil && strings.TrimSpace(s) != "" {
			draft.DefaultThinking = strings.TrimSpace(s)
		}
	}
	if raw, ok := values[ControlSandboxMode]; ok {
		var s string
		if json.Unmarshal(raw, &s) == nil && strings.TrimSpace(s) != "" {
			draft.SandboxMode = strings.TrimSpace(s)
		}
	}
	if raw, ok := values[ControlProjectTrust]; ok {
		var s string
		if json.Unmarshal(raw, &s) == nil && strings.TrimSpace(s) != "" {
			draft.ProjectTrust = strings.TrimSpace(s)
		}
	}
	if raw, ok := values[ControlEnableBridge]; ok {
		var b bool
		if json.Unmarshal(raw, &b) == nil {
			draft.EnableBridge = b
		}
	}
	if raw, ok := values[ControlLoadUserExtensions]; ok {
		var b bool
		if json.Unmarshal(raw, &b) == nil {
			draft.LoadUserExtensions = b
		}
	}
	if raw, ok := values[ControlOverridePath]; ok {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			draft.OverridePath = s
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
	var pendingCopy *PendingPackageOp
	if p.pendingPkgOp != nil {
		cp := *p.pendingPkgOp
		pendingCopy = &cp
	}
	snap := SettingsSnapshot{
		Locale:          h.Locale(),
		CLI:             p.lastCLI,
		PoolStatus:      p.pool.GetStatus(),
		ActiveTurns:     p.sessions.GetActiveTurnCount(),
		Settings:        settings,
		Form:            form,
		Models:          append([]pluginapi.EngineModel(nil), p.lastModels...),
		ModelsFromCache: p.lastModelsCache,
		ModelsLoading:   p.refreshingModels,
		ModelsError:     p.lastModelsErr,
		RuntimeError:    p.lastRuntimeErr,
		NowMs:           time.Now().UnixMilli(),
		Packages:        append([]engine.PiPackage(nil), p.lastPackages...),
		PackagesLoaded:  p.packagesLoaded,
		PackagesLoading: p.packagesLoading,
		PackagesError:   p.packagesErr,
		PkgOpRunning:    p.pkgOpRunning,
		PkgSourceInput:  p.pkgSourceInput,
		PkgSourceErr:    p.pkgSourceErr,
		PkgFeedbackTone: p.pkgFeedbackTone,
		PkgFeedbackMsg:  p.pkgFeedbackMsg,
		PendingPkgOp:    pendingCopy,
	}
	p.settingsRev++
	rev := p.settingsRev
	p.mu.Unlock()

	doc := BuildNativeSettingsDocument(snap)
	if err := enginekit.PublishDocumentExplicit(h, NativeSettingsID, string(uischema.SlotNativeSettings), rev, doc); err != nil && p.logger != nil {
		p.logger.Warn("Failed to publish native_settings document", "error", err.Error())
	}
}

func (p *Plugin) readSettings(ctx context.Context) (protocol.PluginSettings, error) {
	out := protocol.DefaultPluginSettings()
	h := p.bridge.currentHost()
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
		for _, k := range []string{
			engine.SettingsKeyOverridePath,
			engine.SettingsKeyDefaultThinking,
			engine.SettingsKeySandboxMode,
			engine.SettingsKeyProjectTrust,
			engine.SettingsKeyEnableBridge,
			engine.SettingsKeyLoadUserExtensions,
			engine.SettingsKeyExtraArgs,
		} {
			if raw, ok, err := sc.Get(ctx, k); err == nil && ok {
				rawMap[k] = raw
			}
		}
	}

	if raw := rawMap[engine.SettingsKeyOverridePath]; len(raw) > 0 {
		_ = json.Unmarshal(raw, &out.OverridePath)
	}
	if raw := rawMap[engine.SettingsKeyDefaultThinking]; len(raw) > 0 {
		var s string
		if json.Unmarshal(raw, &s) == nil && s != "" {
			out.DefaultThinking = s
		}
	}
	if raw := rawMap[engine.SettingsKeySandboxMode]; len(raw) > 0 {
		var s string
		if json.Unmarshal(raw, &s) == nil && s != "" {
			out.SandboxMode = s
		}
	}
	if raw := rawMap[engine.SettingsKeyProjectTrust]; len(raw) > 0 {
		var s string
		if json.Unmarshal(raw, &s) == nil && s != "" {
			out.ProjectTrust = s
		}
	}
	if raw := rawMap[engine.SettingsKeyEnableBridge]; len(raw) > 0 {
		_ = json.Unmarshal(raw, &out.EnableBridge)
	}
	if raw := rawMap[engine.SettingsKeyLoadUserExtensions]; len(raw) > 0 {
		_ = json.Unmarshal(raw, &out.LoadUserExtensions)
	}
	if raw := rawMap[engine.SettingsKeyExtraArgs]; len(raw) > 0 {
		_ = json.Unmarshal(raw, &out.ExtraArgs)
	}
	return out, nil
}

func hostLocale(h *pluginsdk.Host) string {
	if h == nil {
		return ""
	}
	return h.Locale()
}

func equalStringSlices(a, b []string) bool {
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
