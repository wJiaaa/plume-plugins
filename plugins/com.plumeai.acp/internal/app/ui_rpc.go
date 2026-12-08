// ui_rpc.go 保留对宿主 E2E 与外部控制调用的 ui.rpc 完整兼容层：
// getStatus、recheck、saveSettings、refreshModels、queryUsage 与 resetSession。
package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/acp"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/quota"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/ui"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

type saveSettingsInput struct {
	OverridePath      string
	SandboxMode       string
	PermissionPolicy  string
	AutoTitleMode     string
	ExtraBlockedRoots any
}

func (p *Plugin) handleUIRPC(ctx context.Context, req pluginapi.UIRPCRequest, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	switch req.Method {
	case "getStatus":
		p.hydrateUsageFromStore(ctx, host)
		settings := p.getSettings(ctx, host)
		_, _ = p.checkCLIVersion(ctx, host, settings.OverridePath, false)
		return marshalRPCResult(p.buildStatusPayload(ctx, host))

	case "recheck":
		p.mu.Lock()
		p.usageCircuitOpen = false
		p.usageCircuitMsg = ""
		p.resetUsageAutoSyncGateLocked()
		p.mu.Unlock()
		if host != nil {
			quota.ResetUsageCircuitState(ctx, newHostStoreAdapter(host))
		}
		p.hydrateUsageFromStore(ctx, host)
		settings := p.getSettings(ctx, host)
		_, _ = p.checkCLIVersion(ctx, host, settings.OverridePath, true)
		p.publishAllMountedUI(ctx, host)
		return marshalRPCResult(p.buildStatusPayload(ctx, host))

	case "saveSettings":
		var args map[string]any
		if len(req.Args) > 0 {
			if err := json.Unmarshal(req.Args, &args); err != nil {
				return marshalRPCResult(map[string]any{"ok": false, "error": "配置参数 JSON 格式无效。"})
			}
		}
		cur := p.getSettings(ctx, host)
		in := saveSettingsInput{
			OverridePath:      cur.OverridePath,
			SandboxMode:       cur.SandboxMode,
			PermissionPolicy:  cur.PermissionPolicy,
			AutoTitleMode:     cur.AutoTitleMode,
			ExtraBlockedRoots: cur.ExtraBlockedRoots,
		}
		if v, ok := firstPresent(args, "overridePath", SettingKeyOverridePath); ok {
			if s, ok := v.(string); ok {
				in.OverridePath = s
			}
		}
		if v, ok := firstPresent(args, "sandboxMode", SettingKeySandboxMode); ok {
			if s, ok := v.(string); ok {
				in.SandboxMode = s
			}
		}
		if v, ok := firstPresent(args, "permissionPolicy", SettingKeyPermissionPolicy); ok {
			if s, ok := v.(string); ok {
				in.PermissionPolicy = s
			}
		}
		if v, ok := firstPresent(args, "autoTitleMode", SettingKeyAutoTitleMode); ok {
			if s, ok := v.(string); ok {
				in.AutoTitleMode = s
			}
		}
		if v, ok := firstPresent(args, "extraBlockedRoots", SettingKeyExtraBlockedRoots); ok {
			in.ExtraBlockedRoots = v
		}
		saved, retired, err := p.applySaveSettings(ctx, host, in)
		if err != nil {
			return marshalRPCResult(map[string]any{"ok": false, "error": err.Error()})
		}
		p.publishAllMountedUI(ctx, host)
		return marshalRPCResult(map[string]any{
			"ok":          true,
			"settings":    saved,
			"retiredPool": retired,
		})

	case "refreshModels":
		res, err := p.runDiscovery(ctx, host, true)
		p.publishAllMountedUI(ctx, host)
		if err != nil {
			return marshalRPCResult(map[string]any{
				"ok":    false,
				"cli":   buildCLIStatusMap(res.CLI),
				"error": err.Error(),
			})
		}
		_ = host.NotifyProviderChanged(ctx, "models_refreshed")
		return marshalRPCResult(map[string]any{
			"ok":          true,
			"cli":         buildCLIStatusMap(res.CLI),
			"models":      res.Catalog.Models,
			"commands":    res.Catalog.Commands,
			"fetchedAtMs": res.Catalog.FetchedAtMs,
		})

	case "queryUsage":
		res := p.executeManualUsageQuery(ctx, host)
		return marshalRPCResult(map[string]any{
			"ok":            res.OK,
			"snapshot":      res.Snapshot,
			"windows":       res.Windows,
			"fetchedAtMs":   res.FetchedAtMs,
			"circuitOpen":   res.CircuitBroken,
			"circuitBroken": res.CircuitBroken,
			"circuitReason": res.CircuitReason,
			"error":         res.Error,
		})

	case "resetSession":
		sid := strings.TrimSpace(req.SessionID)
		if len(req.Args) > 0 {
			var args struct {
				SessionID string `json:"sessionId"`
			}
			if json.Unmarshal(req.Args, &args) == nil && strings.TrimSpace(args.SessionID) != "" {
				sid = strings.TrimSpace(args.SessionID)
			}
		}
		if sid == "" {
			return marshalRPCResult(map[string]any{"ok": false, "error": "缺少 sessionId，无法重置会话。"})
		}
		if err := host.SessionStore(sid).Delete(ctx, SessionKeyACPSession); err != nil {
			return marshalRPCResult(map[string]any{"ok": false, "error": err.Error()})
		}
		return marshalRPCResult(map[string]any{"ok": true, "sessionId": sid})

	case "forkSession":
		return p.handleForkSessionRPC(ctx, req, host)

	default:
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeUnsupported, fmt.Sprintf("unknown ui.rpc method %q", req.Method))
	}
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
		p.mu.Lock()
		p.resetUsageAutoSyncGateLocked()
		p.mu.Unlock()
		_ = host.NotifyProviderChanged(ctx, "settings_changed")
	}
	return next, retired, nil
}

func (p *Plugin) buildStatusPayload(ctx context.Context, host *pluginsdk.Host) map[string]any {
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
	models := []antigravity.DiscoveredModel{}
	commands := []acp.SlashCommand{}
	fromCache := false
	cachedAtMs := int64(0)
	if p.lastDiscovery != nil {
		models = p.lastDiscovery.Catalog.Models
		commands = p.lastDiscovery.Catalog.Commands
		fromCache = p.lastDiscovery.FromCache
		cachedAtMs = p.lastDiscovery.Catalog.FetchedAtMs
	}
	modelsErr := p.modelsError
	authWarn := p.authWarning
	usageMap := map[string]any{
		"snapshot":      p.lastUsage,
		"circuitOpen":   p.usageCircuitOpen,
		"circuitBroken": p.usageCircuitOpen,
		"circuitReason": p.usageCircuitMsg,
		"error":         p.usageError,
	}
	if p.lastUsage != nil {
		usageMap["fetchedAtMs"] = p.lastUsage.FetchedAtMs
	}
	p.mu.Unlock()

	return map[string]any{
		"cli":              buildCLIStatusMap(cli),
		"sshWarning":       ui.FormatSSHWarning(host.Locale(), cli.SSHEnvVar),
		"authWarning":      authWarn,
		"pool":             map[string]any{"activeProfiles": activeProfiles, "activeTurns": activeTurns},
		"settings":         settings,
		"models":           models,
		"commands":         commands,
		"modelsFromCache":  fromCache,
		"modelsCachedAtMs": cachedAtMs,
		"modelsError":      modelsErr,
		"usage":            usageMap,
	}
}

func buildCLIStatusMap(cli antigravity.VersionCheckResult) map[string]any {
	return map[string]any{
		"found":           cli.Found,
		"path":            cli.Path,
		"version":         cli.Version,
		"meetsMinVersion": cli.Supported,
		"supported":       cli.Supported,
		"minVersion":      antigravity.MinVersion,
		"platform":        cli.Platform,
		"fingerprint":     cli.Fingerprint,
		"sshEnvVar":       cli.SSHEnvVar,
		"error":           cli.Error,
	}
}

func marshalRPCResult(v any) (pluginapi.UIRPCResponse, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	return pluginapi.UIRPCResponse{Result: b}, nil
}

func firstPresent(m map[string]any, keys ...string) (any, bool) {
	for _, k := range keys {
		if v, exists := m[k]; exists {
			return v, true
		}
	}
	return nil, false
}
