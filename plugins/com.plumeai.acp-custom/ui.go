// ui.go 实现自定义 ACP 插件的原生设置页文档构建与交互动作处理（保存、重新检测、刷新模型）。
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	ActionRecheck       = "recheck"
	ActionRefreshModels = "refresh_models"
	ActionSaveSettings  = "save_settings"

	FieldCommand                 = "command"
	FieldArgs                    = "args"
	FieldEnv                     = "env"
	FieldAuthMethod              = "auth_method"
	FieldCompactCommand          = "compact_command"
	FieldAutoCompactEnabled      = "auto_compact_enabled"
	FieldAutoCompactThresholdPct = "auto_compact_threshold_pct"
)

type customFormValues struct {
	Command                 string
	ArgsRaw                 string
	EnvRaw                  string
	AuthMethod              string
	CompactCommand          string
	AutoCompactEnabled      bool
	AutoCompactThresholdPct string
}

// BuildSettingsDocument 构建通用自定义 ACP 原生设置页文档（严格符合 uischema v2 契约）。
func (p *Plugin) BuildSettingsDocument(ctx context.Context, host *pluginsdk.Host) uischema.Document {
	settings := p.getSettings(ctx, host)
	locale := ""
	if host != nil {
		locale = host.Locale()
	}
	m := uiMessagesFor(locale)

	p.mu.Lock()
	var resolved enginekit.ResolveResult
	if p.lastResolve != nil {
		resolved = *p.lastResolve
	}
	activeProfiles := 0
	if p.pool != nil {
		activeProfiles = p.pool.Size()
	}
	activeTurns := len(p.activeTurns)
	var (
		models    []pluginapi.EngineModel
		cmds      []pluginapi.EngineSlashCommand
		fromCache bool
	)
	if p.lastCatalog != nil {
		models = append([]pluginapi.EngineModel(nil), p.lastCatalog.Snapshot.Models...)
		cmds = append([]pluginapi.EngineSlashCommand(nil), p.lastCatalog.Snapshot.Commands...)
		fromCache = p.lastCatalog.FromCache
	}
	modelsErr := p.modelsError
	modelsLoading := p.modelsLoading
	authWarn := p.authWarning
	form := customFormValues{
		Command:                 settings.Command,
		ArgsRaw:                 settings.ArgsRaw,
		EnvRaw:                  settings.EnvRaw,
		AuthMethod:              settings.AuthMethod,
		CompactCommand:          settings.CompactCommand,
		AutoCompactEnabled:      settings.AutoCompactEnabled,
		AutoCompactThresholdPct: "pct_" + strconv.Itoa(settings.AutoCompactThresholdPct),
	}
	if p.formDraft != nil {
		form = *p.formDraft
	}
	formErr := p.formError
	formSuccess := p.formSuccess
	p.mu.Unlock()

	configured := strings.TrimSpace(settings.Command) != ""
	ready := configured && resolved.Found

	cliVal := m.kpiNotConfigured
	cliTone := uischema.ToneNeutral
	if configured {
		if resolved.Found {
			cliVal = m.kpiReady
			cliTone = uischema.ToneSuccess
		} else {
			cliVal = m.kpiNotFound
			cliTone = uischema.ToneDanger
		}
	}

	modelsTip := m.kpiModelsUnprobed
	modelsTone := uischema.ToneNeutral
	if len(models) > 0 {
		modelsTone = uischema.ToneInfo
		if fromCache {
			modelsTip = m.kpiModelsCache
		} else {
			modelsTip = m.kpiModelsLive
		}
	}

	var alerts []enginekit.CalloutSpec
	if !configured {
		alerts = append(alerts, enginekit.CalloutSpec{
			Title: m.alertNotConfiguredTitle,
			Text:  m.alertNotConfiguredText,
			Tone:  uischema.ToneInfo,
		})
	} else if !resolved.Found {
		alerts = append(alerts, enginekit.CalloutSpec{
			Title: m.alertCLIErrTitle,
			Text:  msgCommandNotFound(settings.Command),
			Tone:  uischema.ToneDanger,
		})
	}
	if authWarn != "" {
		alerts = append(alerts, enginekit.CalloutSpec{
			Title: m.alertAuthWarnTitle,
			Text:  authWarn,
			Tone:  uischema.ToneWarning,
		})
	}

	pctVal := form.AutoCompactThresholdPct
	switch pctVal {
	case "pct_75", "pct_80", "pct_85", "pct_90", "pct_95":
	default:
		pctVal = "pct_90"
	}

	prefNodes := []uischema.Node{
		{
			Kind:        uischema.NodeInput,
			ID:          FieldCommand,
			Label:       m.fieldCommand,
			Placeholder: m.phCommand,
			Tooltip:     m.tipCommand,
			Value:       enginekit.SanitizeUIText(form.Command, ""),
		},
		{
			Kind:        uischema.NodeInput,
			ID:          FieldArgs,
			Label:       m.fieldArgs,
			Placeholder: m.phArgs,
			Tooltip:     m.tipArgs,
			Value:       enginekit.SanitizeUIText(form.ArgsRaw, ""),
		},
		{
			Kind:        uischema.NodeInput,
			ID:          FieldEnv,
			Label:       m.fieldEnv,
			Placeholder: m.phEnv,
			Tooltip:     m.tipEnv,
			Value:       enginekit.SanitizeUIText(form.EnvRaw, ""),
		},
		{
			Kind:        uischema.NodeInput,
			ID:          FieldAuthMethod,
			Label:       m.fieldAuthMethod,
			Placeholder: m.phAuthMethod,
			Tooltip:     m.tipAuthMethod,
			Value:       enginekit.SanitizeUIText(form.AuthMethod, ""),
		},
		{Kind: uischema.NodeDivider},
		{
			Kind:        uischema.NodeInput,
			ID:          FieldCompactCommand,
			Label:       m.fieldCompactCommand,
			Placeholder: m.phCompactCommand,
			Tooltip:     m.tipCompactCommand,
			Value:       enginekit.SanitizeUIText(form.CompactCommand, DefaultCompactCommand),
		},
		{
			Kind:    uischema.NodeToggle,
			ID:      FieldAutoCompactEnabled,
			Label:   m.fieldAutoCompactEnabled,
			Value:   form.AutoCompactEnabled,
			Tooltip: m.tipAutoCompactEnabled,
		},
		{
			Kind:    uischema.NodeSelect,
			ID:      FieldAutoCompactThresholdPct,
			Label:   m.fieldAutoCompactThreshold,
			Value:   pctVal,
			Tooltip: m.tipAutoCompactThreshold,
			Options: []uischema.Option{
				{ID: "pct_75", Label: m.optPct75},
				{ID: "pct_80", Label: m.optPct80},
				{ID: "pct_85", Label: m.optPct85},
				{ID: "pct_90", Label: m.optPct90},
				{ID: "pct_95", Label: m.optPct95},
			},
		},
	}

	pathVal := resolved.Path
	if pathVal == "" {
		pathVal = m.diagNone
	}
	argsVal := m.diagNone
	if len(settings.Args) > 0 {
		argsVal = strings.Join(settings.Args, " ")
	}
	platVal := resolved.Platform
	if platVal == "" {
		platVal = "unknown"
	}
	if resolved.Fingerprint != "" {
		fp := resolved.Fingerprint
		if len(fp) > 16 {
			fp = fp[:16]
		}
		platVal = fmt.Sprintf("%s / %s", platVal, fp)
	}
	cmdSummary := m.diagNone
	if len(cmds) > 0 {
		names := make([]string, 0, len(cmds))
		for _, c := range cmds {
			names = append(names, "/"+strings.TrimLeft(c.Name, "/"))
		}
		cmdSummary = strings.Join(names, ", ")
	}

	return enginekit.BuildNativeSettingsDocument(enginekit.NativeSettingsSpec{
		SlotID:           SettingsSlotID,
		Title:            m.title,
		Subtitle:         m.subtitle,
		Icon:             "terminal",
		Priority:         35,
		Locale:           locale,
		Now:              p.now(),
		KPIs:             []enginekit.KPISpec{{Key: m.kpiCLILabel, Value: cliVal, Tooltip: fmt.Sprintf(m.kpiCLITipFmt, activeProfiles, activeTurns), Tone: cliTone}, {Key: m.kpiModelsLabel, Value: fmt.Sprintf("%d", len(models)), Tooltip: modelsTip, Tone: modelsTone}},
		Alerts:           alerts,
		TopActionID:      ActionRecheck,
		TopActionLabel:   m.btnRecheck,
		TopActionTooltip: m.btnRecheckTip,
		PreferenceNodes:  prefNodes,
		SaveActionID:     ActionSaveSettings,
		FormError:        formErr,
		FormSuccess:      formSuccess,
		Models:           models,
		ModelsFromCache:  fromCache,
		ModelsLoading:    modelsLoading,
		ModelsDisabled:   !ready,
		ModelsError:      modelsErr,
		RefreshActionID:  ActionRefreshModels,
		MaxModelsShown:   24,
		DiagnosticsTitle: m.diagTitle,
		Diagnostics: []enginekit.KVItem{
			{Key: m.diagPath, Value: pathVal, Mono: true},
			{Key: m.diagArgs, Value: argsVal, Mono: true},
			{Key: m.diagPlatform, Value: platVal, Mono: true},
			{Key: m.diagPool, Value: fmt.Sprintf(m.diagPoolFmt, activeProfiles, activeTurns), Mono: true},
			{Key: m.diagCommands, Value: cmdSummary, Mono: true},
		},
		DiagnosticsHelp: &enginekit.CalloutSpec{Title: m.helpTitle, Text: m.helpText, Tone: uischema.ToneInfo},
	})
}

func (p *Plugin) handleUIMount(ctx context.Context, req pluginapi.UIMountRequest, host *pluginsdk.Host) error {
	p.bindHost(host)
	surfID := req.SurfaceID
	if surfID == "" {
		surfID = SettingsSlotID
	}
	slotID := req.SlotID
	if slotID == "" {
		slotID = SettingsSlotID
	}
	p.mu.Lock()
	p.ui = uiSurface{mounted: true, surfaceID: surfID, slotID: slotID}
	p.mu.Unlock()

	settings := p.getSettings(ctx, host)
	if err := p.publishSettings(ctx, host); err != nil {
		return err
	}
	go func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, _ = p.probeCLI(bgCtx, settings)
		p.publishIfMounted(bgCtx, host)
	}()
	return nil
}

func (p *Plugin) handleUIUnmount(_ context.Context, body pluginapi.UIUnmountBody, _ *pluginsdk.Host) error {
	p.mu.Lock()
	if body.SurfaceID == p.ui.surfaceID || body.SurfaceID == SettingsSlotID {
		p.ui.mounted = false
	}
	p.mu.Unlock()
	return nil
}

func (p *Plugin) publishIfMounted(ctx context.Context, host *pluginsdk.Host) {
	p.mu.Lock()
	mounted := p.ui.mounted
	p.mu.Unlock()
	if mounted {
		_ = p.publishSettings(ctx, host)
	}
}

func (p *Plugin) publishSettings(ctx context.Context, host *pluginsdk.Host) error {
	if host == nil {
		return nil
	}
	doc := p.BuildSettingsDocument(ctx, host)
	p.uiPublishMu.Lock()
	defer p.uiPublishMu.Unlock()
	p.mu.Lock()
	binding := p.ui
	p.mu.Unlock()
	return enginekit.PublishDocumentExplicit(host, binding.surfaceID, binding.slotID, p.settingsRev.Add(1), doc)
}

func (p *Plugin) handleUIAction(ctx context.Context, req pluginapi.UIActionRequest, host *pluginsdk.Host) error {
	p.bindHost(host)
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
			bgCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			_, _ = p.probeCLI(bgCtx, settings)
			p.publishIfMounted(bgCtx, host)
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
		_ = p.publishSettings(ctx, host)
		go func() {
			bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_, err := p.listModels(bgCtx, pluginapi.EngineModelsRequest{EngineID: EngineID, Force: true}, host)
			p.mu.Lock()
			p.modelsLoading = false
			p.mu.Unlock()
			if err == nil && host != nil {
				_ = host.NotifyProviderChanged(bgCtx, "models_refreshed")
			}
			p.publishIfMounted(bgCtx, host)
		}()
		return nil

	case ActionSaveSettings:
		cur := p.getSettings(ctx, host)
		rawCmd := pickString(values, FieldCommand, cur.Command)
		rawArgs := pickString(values, FieldArgs, cur.ArgsRaw)
		rawEnv := pickString(values, FieldEnv, cur.EnvRaw)
		rawAuth := pickString(values, FieldAuthMethod, cur.AuthMethod)
		rawCompact := pickString(values, FieldCompactCommand, cur.CompactCommand)
		rawAutoCmp := pickBool(values, FieldAutoCompactEnabled, cur.AutoCompactEnabled)
		rawPct := pickInt(values, FieldAutoCompactThresholdPct, cur.AutoCompactThresholdPct)

		saved, retired, err := p.applySaveSettings(ctx, host, rawCmd, rawArgs, rawEnv, rawAuth, rawCompact, rawAutoCmp, rawPct)
		if err != nil {
			p.mu.Lock()
			p.formDraft = &customFormValues{
				Command:                 rawCmd,
				ArgsRaw:                 rawArgs,
				EnvRaw:                  rawEnv,
				AuthMethod:              rawAuth,
				CompactCommand:          rawCompact,
				AutoCompactEnabled:      rawAutoCmp,
				AutoCompactThresholdPct: "pct_" + strconv.Itoa(rawPct),
			}
			p.formError = msgSaveFailedPrefix + err.Error()
			p.formSuccess = ""
			p.mu.Unlock()
			return p.publishSettings(ctx, host)
		}

		msg := msgSettingsSaved
		if retired > 0 {
			msg = msgSettingsSavedReset
		}
		p.mu.Lock()
		p.formDraft = nil
		p.formError = ""
		p.formSuccess = msg
		p.mu.Unlock()
		_ = p.publishSettings(ctx, host)
		go func() {
			bgCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			_, _ = p.probeCLI(bgCtx, saved)
			p.publishIfMounted(bgCtx, host)
		}()
		if host != nil {
			_ = host.HostAction(ctx, uischema.HostAction{
				Kind:    uischema.HostActionNotify,
				Payload: map[string]any{"message": msgSettingsSaved, "tone": string(uischema.ToneSuccess)},
			})
		}
		return nil
	}
	return nil
}

func (p *Plugin) applySaveSettings(
	ctx context.Context,
	host *pluginsdk.Host,
	rawCmd, rawArgs, rawEnv, rawAuth, rawCompact string,
	autoCompact bool,
	thresholdPct int,
) (CustomSettings, int, error) {
	cmd, err := ValidateCommand(rawCmd)
	if err != nil {
		return CustomSettings{}, 0, err
	}
	args, err := ParseCommandArgs(rawArgs)
	if err != nil {
		return CustomSettings{}, 0, err
	}
	envMap, err := ParseEnvSpec(rawEnv)
	if err != nil {
		return CustomSettings{}, 0, err
	}
	authMethod, err := ValidateAuthMethod(rawAuth)
	if err != nil {
		return CustomSettings{}, 0, err
	}
	compactCmd, err := ValidateCompactCommand(rawCompact)
	if err != nil {
		return CustomSettings{}, 0, err
	}
	pct, err := ValidateThresholdPct(thresholdPct)
	if err != nil {
		return CustomSettings{}, 0, err
	}

	prev := p.getSettings(ctx, host)
	next := CustomSettings{
		Command:                 cmd,
		ArgsRaw:                 strings.TrimSpace(rawArgs),
		Args:                    args,
		EnvRaw:                  strings.TrimSpace(rawEnv),
		Env:                     envMap,
		AuthMethod:              authMethod,
		CompactCommand:          compactCmd,
		AutoCompactEnabled:      autoCompact,
		AutoCompactThresholdPct: pct,
	}
	if host != nil {
		pairs := []struct {
			k string
			v any
		}{
			{SettingKeyCommand, next.Command},
			{SettingKeyArgs, next.ArgsRaw},
			{SettingKeyEnv, next.EnvRaw},
			{SettingKeyAuthMethod, next.AuthMethod},
			{SettingKeyCompactCommand, next.CompactCommand},
			{SettingKeyAutoCompactEnabled, next.AutoCompactEnabled},
			{SettingKeyAutoCompactThresholdPct, next.AutoCompactThresholdPct},
		}
		for _, kv := range pairs {
			if err := host.Settings().Set(ctx, kv.k, kv.v); err != nil {
				return CustomSettings{}, 0, err
			}
		}
	}
	p.mu.Lock()
	cp := cloneCustomSettings(next)
	p.cachedSettings = &cp
	p.mu.Unlock()

	launchChanged := prev.LaunchFingerprint("") != next.LaunchFingerprint("")
	retired := 0
	if launchChanged {
		retired = p.retirePool()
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

func pickString(vals map[string]any, key, fallback string) string {
	if v, ok := vals[key]; ok {
		if s, ok2 := v.(string); ok2 {
			return s
		}
	}
	return fallback
}

func pickBool(vals map[string]any, key string, fallback bool) bool {
	if v, ok := vals[key]; ok {
		switch x := v.(type) {
		case bool:
			return x
		case string:
			s := strings.ToLower(strings.TrimSpace(x))
			if s == "true" || s == "1" {
				return true
			}
			if s == "false" || s == "0" {
				return false
			}
		}
	}
	return fallback
}

func pickInt(vals map[string]any, key string, fallback int) int {
	if v, ok := vals[key]; ok {
		switch x := v.(type) {
		case float64:
			return int(x)
		case int:
			return x
		case string:
			trimmed := strings.TrimPrefix(strings.TrimSpace(x), "pct_")
			if n, err := strconv.Atoi(trimmed); err == nil {
				return n
			}
		}
	}
	return fallback
}
