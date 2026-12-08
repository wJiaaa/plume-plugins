// ui_rpc.go 保留向后兼容的 ui.rpc 诊断与配置管理接口（codex.getStatus / refreshModels / readRateLimits / saveSettings / restartServer）。
package plugin

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/engine"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/translator"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func (p *Plugin) handleUIRPC(ctx context.Context, req pluginapi.UIRPCRequest, h *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	p.bridge.bind(h)

	switch req.Method {
	case "codex.getStatus":
		return p.rpcGetStatus(ctx, h)
	case "codex.refreshModels":
		return p.rpcRefreshModels(ctx, h)
	case "codex.readRateLimits":
		return p.rpcReadRateLimits(ctx, h)
	case "codex.saveSettings":
		return p.rpcSaveSettings(ctx, req.Args, h)
	case "codex.restartServer":
		return p.rpcRestartServer(ctx, h)
	default:
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeNotFound, "unknown codex ui.rpc method: "+req.Method)
	}
}

func (p *Plugin) rpcGetStatus(ctx context.Context, h *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	p.hydrateCachesFromStore(ctx, h)
	cli, err := p.discovery.ProbeCLI(ctx, false)
	if err != nil {
		cli = engine.CLIInfo{Found: false, Error: translator.FormatErrorMessage(err)}
	}
	settings, _ := p.readSettings(ctx)

	p.mu.Lock()
	p.lastCLI = cli
	models := append([]pluginapi.EngineModel(nil), p.lastModels...)
	fromCache := p.lastModelsCache
	cachedAt := p.lastModelsCachedAt
	rlSnap := p.lastRateLimits.Clone()
	rlAt := p.lastRateLimitsAt
	p.mu.Unlock()

	var cachedAtPtr *int64
	if cachedAt > 0 {
		cachedAtPtr = &cachedAt
	}
	var rlAtPtr *int64
	if rlAt > 0 {
		rlAtPtr = &rlAt
	}
	payload := map[string]any{
		"cli":             cli,
		"host":            p.hostPool.GetStatus(),
		"activeTurns":     p.sessions.GetActiveTurnCount(),
		"settings":        settings,
		"models":          models,
		"modelsFromCache": fromCache,
		"modelsCachedAt":  cachedAtPtr,
		"rateLimits": map[string]any{
			"snapshot":    rlSnap,
			"fetchedAtMs": rlAtPtr,
		},
	}
	return encodeRPCResult(payload)
}

func (p *Plugin) rpcRefreshModels(ctx context.Context, h *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	res := p.performRefreshModels(ctx, h)
	return encodeRPCResult(res)
}

func (p *Plugin) rpcReadRateLimits(ctx context.Context, h *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	res := p.performReadQuota(ctx, h)
	return encodeRPCResult(res)
}

func (p *Plugin) rpcSaveSettings(ctx context.Context, rawParams json.RawMessage, h *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	var params map[string]any
	if len(rawParams) > 0 {
		if err := json.Unmarshal(rawParams, &params); err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid saveSettings params")
		}
	}
	prev, _ := p.readSettings(ctx)

	rawPath := prev.OverridePath
	if v, ok := params["overridePath"].(string); ok {
		rawPath = v
	}
	normPath, err := engine.ValidateOverridePath(rawPath)
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, err.Error())
	}

	rawEffort := prev.DefaultEffort
	if v, ok := params["defaultEffort"].(string); ok {
		rawEffort = v
	}
	normEffort, err := engine.ValidateDefaultEffort(rawEffort)
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, err.Error())
	}

	fastMode := prev.FastMode
	if b, ok := params["fastMode"].(bool); ok {
		fastMode = b
	}

	var parsedArgs []string
	if rawArgs, exists := params["extraArgs"]; exists {
		switch x := rawArgs.(type) {
		case string:
			parsedArgs, err = engine.ParseExtraArgsInput(x)
			if err != nil {
				return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, err.Error())
			}
		case []any:
			for _, item := range x {
				if s, ok := item.(string); ok {
					parsedArgs = append(parsedArgs, s)
				}
			}
		default:
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "extraArgs 必须是字符串或字符串数组")
		}
	} else {
		parsedArgs = prev.ExtraArgs
	}
	normArgs, err := engine.ValidateExtraArgs(parsedArgs)
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, err.Error())
	}

	sc := h.Settings()
	if err := sc.Set(ctx, engine.SettingsKeyOverridePath, normPath); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	if err := sc.Set(ctx, engine.SettingsKeyDefaultEffort, normEffort); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	if err := sc.Set(ctx, engine.SettingsKeyFastMode, fastMode); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	if err := sc.Set(ctx, engine.SettingsKeyExtraArgs, normArgs); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}

	next := protocol.PluginSettings{
		OverridePath:  normPath,
		DefaultEffort: normEffort,
		FastMode:      fastMode,
		ExtraArgs:     normArgs,
	}
	needRestart := prev.OverridePath != next.OverridePath || !equalStringSlice(prev.ExtraArgs, next.ExtraArgs)
	restarted := false
	restartErr := ""

	if needRestart {
		cli, _ := p.discovery.ProbeCLI(ctx, true)
		p.mu.Lock()
		p.lastCLI = cli
		p.mu.Unlock()
		if cli.Found {
			ver := ""
			if cli.Version != nil {
				ver = *cli.Version
			}
			if _, rerr := p.hostPool.Restart(ctx, "settings_updated", ver); rerr != nil {
				restartErr = translator.FormatErrorMessage(rerr)
			} else {
				restarted = true
			}
		} else {
			p.hostPool.Shutdown("settings_updated")
		}
	} else if prev.FastMode != next.FastMode || prev.DefaultEffort != next.DefaultEffort {
		p.syncLiveThreadSettingsAsync(prev, next)
	}

	draft := DraftFromSettings(next)
	p.mu.Lock()
	p.draft = &draft
	settingsMounted := p.settingsMounted
	p.mu.Unlock()

	if err := h.NotifyProviderChanged(ctx, "settings_updated"); err != nil && p.logger != nil {
		p.logger.Warn("Failed to emit provider.changed from ui.rpc saveSettings", "error", err.Error())
	}
	if settingsMounted {
		p.publishNativeSettings(ctx, h)
	}

	out := map[string]any{
		"ok":        true,
		"settings":  next,
		"restarted": restarted,
		"host":      p.hostPool.GetStatus(),
	}
	if strings.TrimSpace(restartErr) != "" {
		out["restartError"] = restartErr
	}
	return encodeRPCResult(out)
}

func (p *Plugin) rpcRestartServer(ctx context.Context, h *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	p.performRestartServer(ctx, h)
	p.mu.Lock()
	cli := p.lastCLI
	rtErr := p.lastRuntimeErr
	p.mu.Unlock()
	out := map[string]any{
		"ok":   rtErr == "",
		"cli":  cli,
		"host": p.hostPool.GetStatus(),
	}
	if rtErr != "" {
		out["error"] = rtErr
	}
	return encodeRPCResult(out)
}

func encodeRPCResult(v any) (pluginapi.UIRPCResponse, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	return pluginapi.UIRPCResponse{Result: raw}, nil
}
