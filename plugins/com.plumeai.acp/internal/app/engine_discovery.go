// engine_discovery.go 实现 5 个固定 ACP 槽位的 CLI 检测、模型与命令发现、按引擎指纹缓存、
// 空 EngineID 并发隔离聚合（总模型 <= 256、命令 <= 128）以及二进制/配置指纹变化时的 provider.changed 通知。
package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/presets"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	versionSuccessTTL = 60 * time.Second
	versionFailureTTL = 10 * time.Second
)

type cliDiscoveryError struct {
	cli antigravity.VersionCheckResult
	err error
}

func (e *cliDiscoveryError) Error() string { return e.err.Error() }
func (e *cliDiscoveryError) Unwrap() error { return e.err }

func (p *Plugin) checkCLIVersionFor(
	ctx context.Context,
	host *pluginsdk.Host,
	preset presets.Preset,
	overridePath string,
	force bool,
) (antigravity.VersionCheckResult, error) {
	p.bindHost(host)
	normOver := strings.TrimSpace(overridePath)
	if !force {
		p.mu.Lock()
		es := p.engineState(preset.ID)
		if es.cachedCLI != nil && es.cachedCLIOver == normOver {
			ttl := versionFailureTTL
			if es.cachedCLI.Found && es.cachedCLI.Supported {
				ttl = versionSuccessTTL
			}
			if time.Since(es.cachedCLIAt) < ttl {
				cached := *es.cachedCLI
				p.mu.Unlock()
				return cached, nil
			}
		}
		p.mu.Unlock()
	}

	var (
		res antigravity.VersionCheckResult
		err error
	)
	switch preset.ID {
	case presets.EngineAntigravity:
		res, err = antigravity.CheckVersion(ctx, antigravity.VersionCheckOptions{
			OverridePath: normOver,
			Resolve:      p.resolveBinaryFn(),
			Spawn:        p.spawnProcessFn(),
		})
	case presets.EngineGemini:
		res, err = presets.CheckGeminiVersion(ctx, normOver, p.resolveBinaryFn(), p.spawnProcessFn())
	default:
		resolved, rerr := p.resolveBinaryFn()(ctx, preset.ResolveBinarySpec(normOver))
		if rerr != nil {
			return antigravity.VersionCheckResult{}, rerr
		}
		res = antigravity.VersionCheckResult{
			Found:       resolved.Found,
			Path:        resolved.Path,
			Fingerprint: resolved.Fingerprint,
			SSHEnvVar:   resolved.SSHEnvVar,
			Platform:    resolved.Platform,
			Supported:   resolved.Found,
		}
		if !resolved.Found {
			res.Error = fmt.Sprintf("%s CLI (%s) not found on PATH", preset.DisplayName, preset.Binary)
		}
	}
	if err != nil {
		return antigravity.VersionCheckResult{}, err
	}

	digest := preset.LaunchConfigFingerprint(res.Fingerprint, normOver)
	notifyChange := false
	p.mu.Lock()
	es := p.engineState(preset.ID)
	cp := res
	es.cachedCLI = &cp
	es.cachedCLIOver = normOver
	es.cachedCLIAt = time.Now()
	if es.lastDigest != "" && es.lastDigest != digest {
		notifyChange = true
	}
	es.lastDigest = digest
	p.mu.Unlock()

	if notifyChange && host != nil {
		_ = host.NotifyProviderChanged(ctx, preset.ID+":binary_changed")
	}
	return res, nil
}

func (p *Plugin) invalidateVersionCacheFor(engineID string) {
	p.mu.Lock()
	es := p.engineState(engineID)
	es.cachedCLI = nil
	es.cachedCLIAt = time.Time{}
	p.mu.Unlock()
}

func (p *Plugin) invalidateAllVersionCaches() {
	p.mu.Lock()
	for _, es := range p.engines {
		es.cachedCLI = nil
		es.cachedCLIAt = time.Time{}
	}
	p.mu.Unlock()
}

func (p *Plugin) runDiscoveryFor(
	ctx context.Context,
	host *pluginsdk.Host,
	preset presets.Preset,
	force bool,
) (antigravity.DiscoverModelsResult, error) {
	p.bindHost(host)
	settings := p.getSettings(ctx, host)
	overridePath := settings.OverridePathFor(preset.ID)

	var (
		fingerprint string
		resolvedCLI antigravity.VersionCheckResult
		hasCLI      bool
	)
	if force {
		cli, err := p.checkCLIVersionFor(ctx, host, preset, overridePath, true)
		if err != nil {
			p.recordDiscoveryFailureFor(preset.ID, err, antigravity.VersionCheckResult{}, overridePath)
			return antigravity.DiscoverModelsResult{}, err
		}
		if !cli.Found || !cli.Supported {
			msg := strings.TrimSpace(cli.Error)
			if msg == "" {
				msg = fmt.Sprintf("%s CLI (%s) unavailable", preset.DisplayName, preset.Binary)
			}
			err := pluginapi.NewError(pluginapi.CodeDependencyMissing, msg)
			p.recordDiscoveryFailureFor(preset.ID, err, cli, overridePath)
			return antigravity.DiscoverModelsResult{CLI: cli}, err
		}
		resolvedCLI = cli
		fingerprint = cli.Fingerprint
		hasCLI = true
	} else {
		resolved, err := p.resolveBinaryFn()(ctx, preset.ResolveBinarySpec(overridePath))
		if err != nil {
			p.recordDiscoveryFailureFor(preset.ID, err, antigravity.VersionCheckResult{}, overridePath)
			return antigravity.DiscoverModelsResult{}, err
		}
		if !resolved.Found {
			msg := fmt.Sprintf("%s CLI (%s) not found on PATH", preset.DisplayName, preset.Binary)
			if preset.ID == presets.EngineAntigravity {
				msg = antigravity.MsgCLINotFound(antigravity.MinVersion)
			}
			cli := antigravity.VersionCheckResult{Found: false, Error: msg}
			err := pluginapi.NewError(pluginapi.CodeDependencyMissing, msg)
			p.recordDiscoveryFailureFor(preset.ID, err, cli, overridePath)
			return antigravity.DiscoverModelsResult{CLI: cli}, err
		}
		fingerprint = resolved.Fingerprint
		resolvedCLI = antigravity.VersionCheckResult{
			Found:       true,
			Path:        resolved.Path,
			Fingerprint: resolved.Fingerprint,
			SSHEnvVar:   resolved.SSHEnvVar,
			Platform:    resolved.Platform,
		}
		digest := preset.LaunchConfigFingerprint(resolved.Fingerprint, overridePath)
		p.mu.Lock()
		es := p.engineState(preset.ID)
		changed := es.lastDigest != "" && es.lastDigest != digest
		es.lastDigest = digest
		p.mu.Unlock()
		if changed && host != nil {
			_ = host.NotifyProviderChanged(ctx, preset.ID+":binary_changed")
		}
	}

	cache := p.catalogCacheFor(preset.ID)
	cacheRes, err := cache.GetOrFetch(ctx, fingerprint, force, func(fctx context.Context) (enginekit.CatalogSnapshot, error) {
		cli := resolvedCLI
		if !hasCLI {
			checked, cerr := p.checkCLIVersionFor(fctx, host, preset, overridePath, false)
			if cerr != nil {
				return enginekit.CatalogSnapshot{}, cerr
			}
			if !checked.Found || !checked.Supported {
				msg := strings.TrimSpace(checked.Error)
				if msg == "" {
					msg = fmt.Sprintf("%s CLI unavailable", preset.DisplayName)
				}
				return enginekit.CatalogSnapshot{}, &cliDiscoveryError{
					cli: checked,
					err: pluginapi.NewError(pluginapi.CodeDependencyMissing, msg),
				}
			}
			cli = checked
		}
		cat, liveErr := p.discoverModelsLiveForPreset(fctx, preset, overridePath, cli)
		if liveErr != nil {
			return enginekit.CatalogSnapshot{}, &cliDiscoveryError{cli: cli, err: liveErr}
		}
		if isSyntheticDefaultCatalog(cat) {
			// 合成默认模型仅在内存态兜底破除 0 模型死锁，不写入持久化正缓存，待首轮真实 session/new 热替换。
			return enginekit.CatalogSnapshot{}, &syntheticCatalogSignal{cat: cat, cli: cli}
		}
		return enginekit.CatalogSnapshot{
			SchemaVersion: antigravity.CatalogCacheSchemaVersion,
			Fingerprint:   cli.Fingerprint,
			Version:       cat.Version,
			Models:        toEngineModels(preset.ID, cat.Models),
			Commands:      toEngineSlashCommands(preset.ID, preset.Dialect, cat.Commands),
			FetchedAtMs:   cat.FetchedAtMs,
		}, nil
	})
	if err != nil {
		var syn *syntheticCatalogSignal
		if errors.As(err, &syn) {
			res := antigravity.DiscoverModelsResult{
				Catalog:   syn.cat,
				CLI:       syn.cli,
				FromCache: false,
			}
			p.mu.Lock()
			es := p.engineState(preset.ID)
			es.lastDiscovery = &res
			es.modelsError = ""
			cliCopy := syn.cli
			es.cachedCLI = &cliCopy
			es.cachedCLIOver = strings.TrimSpace(overridePath)
			es.cachedCLIAt = time.Now()
			p.mu.Unlock()
			return res, nil
		}
		cliSnap := resolvedCLI
		var derr *cliDiscoveryError
		if errors.As(err, &derr) {
			cliSnap = derr.cli
			err = derr.err
		}
		p.recordDiscoveryFailureFor(preset.ID, err, cliSnap, overridePath)
		return antigravity.DiscoverModelsResult{CLI: cliSnap}, err
	}

	cat := catalogFromSnapshot(preset.ID, cacheRes.Snapshot)
	cli := resolvedCLI
	cli.Found = true
	cli.Supported = true
	if cli.Version == "" {
		cli.Version = cat.Version
	}
	res := antigravity.DiscoverModelsResult{
		Catalog:   cat,
		CLI:       cli,
		FromCache: cacheRes.FromCache,
	}
	p.mu.Lock()
	es := p.engineState(preset.ID)
	es.lastDiscovery = &res
	es.modelsError = ""
	es.cachedCLI = &cli
	es.cachedCLIOver = strings.TrimSpace(overridePath)
	es.cachedCLIAt = time.Now()
	p.mu.Unlock()
	return res, nil
}

func (p *Plugin) discoverModelsLiveForPreset(
	ctx context.Context,
	preset presets.Preset,
	overridePath string,
	cli antigravity.VersionCheckResult,
) (antigravity.DiscoveredCatalog, error) {
	switch preset.ID {
	case presets.EngineGemini:
		// keepsEverySession=true：严禁开临时 ACP 会话探测。
		return presets.DefaultGeminiCatalog(cli), nil
	case presets.EngineQwen:
		// keepsEverySession=true：仅通过 --version / --list-models 探测，不开设临时 ACP 会话。
		cat, ver, err := presets.DiscoverQwenModelsViaCLI(ctx, overridePath, cli, p.spawnProcessFn())
		if err != nil {
			return antigravity.DiscoveredCatalog{}, err
		}
		if ver != "" {
			cat.Version = ver
		}
		return cat, nil
	case presets.EngineKiro:
		// 必须先执行 whoami 首行 JSON 门控，防止未登录时弹浏览器卡死。
		cat, err := presets.DiscoverKiroModelsViaCLI(ctx, overridePath, cli, p.spawnProcessFn())
		if err != nil {
			return antigravity.DiscoveredCatalog{}, err
		}
		if len(cat.Models) > 0 {
			return cat, nil
		}
		// 若 --list-models 返回空列表但已通过 whoami 登录门控，再回落 ACP 探测。
	}

	probeSpec := preset.BuildProbeProcessSpec(overridePath)
	cat, err := antigravity.DiscoverModelsLive(ctx, antigravity.DiscoverModelsOptions{
		EngineID:           preset.ID,
		OverridePath:       overridePath,
		ProcessSpec:        &probeSpec,
		Dialect:            preset.Dialect,
		ClientCapabilities: preset.BuildClientCapabilities(),
		SkipVersionGate:    preset.ID != presets.EngineAntigravity,
		DeleteSessionAfter: preset.DeleteProbeSession,
		ClientName:         PluginID,
		ClientVersion:      PluginVersion,
		CommandsWait:       p.opts.CommandsWait,
		UsageWait:          p.opts.UsageWait,
		Resolve:            p.resolveBinaryFn(),
		Spawn:              p.spawnProcessFn(),
	}, cli)
	if err != nil {
		if acpkit.IsDirectoryNotTrustedError(err) {
			return antigravity.DiscoveredCatalog{}, errors.New(acpkit.FormatDirectoryNotTrustedHint(err, ""))
		}
		if preset.ID == presets.EngineOpenCode {
			return antigravity.DiscoveredCatalog{}, errors.New(presets.FormatOpenCodeColdStartError(err))
		}
		if preset.ID == presets.EngineGemini {
			return antigravity.DiscoveredCatalog{}, errors.New(presets.ClassifyGeminiError(err.Error()))
		}
		if acpkit.ClassifyErrorWithDialect(err, 0, preset.Dialect) == acpkit.ErrCatAuthRequired ||
			(preset.ID == presets.EngineAntigravity && antigravity.IsUnauthorizedError(err)) {
			return antigravity.DiscoveredCatalog{}, errors.New(preset.FormatAuthError(err.Error()))
		}
		return antigravity.DiscoveredCatalog{}, err
	}
	return cat, nil
}

func (p *Plugin) recordDiscoveryFailureFor(engineID string, err error, cli antigravity.VersionCheckResult, overridePath string) {
	p.mu.Lock()
	es := p.engineState(engineID)
	es.modelsError = strings.TrimSpace(antigravity.RedactVerificationTokens(err.Error()))
	if cli.Found || cli.Error != "" {
		cp := cli
		es.cachedCLI = &cp
		es.cachedCLIOver = strings.TrimSpace(overridePath)
		es.cachedCLIAt = time.Now()
	}
	p.mu.Unlock()
}

func (p *Plugin) listModels(ctx context.Context, req pluginapi.EngineModelsRequest, host *pluginsdk.Host) (pluginapi.EngineModelsResponse, error) {
	p.bindHost(host)
	targetID := strings.ToLower(strings.TrimSpace(req.EngineID))
	if targetID != "" {
		preset, ok := presets.ByID(targetID)
		if !ok {
			return pluginapi.EngineModelsResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, fmt.Sprintf("unknown ACP engine %q", req.EngineID))
		}
		res, err := p.runDiscoveryFor(ctx, host, preset, req.Force)
		if err != nil {
			return pluginapi.EngineModelsResponse{}, wrapListModelsError(err)
		}
		return pluginapi.EngineModelsResponse{
			Models:   toEngineModels(preset.ID, res.Catalog.Models),
			Commands: toEngineSlashCommands(preset.ID, preset.Dialect, res.Catalog.Commands),
		}, nil
	}

	// 空 EngineID 全量聚合：先用零子进程 ResolveBinary 预筛已安装槽位，并发探测并隔离单槽位错误。
	settings := p.getSettings(ctx, host)
	allPresets := presets.All()
	type slotResult struct {
		preset   presets.Preset
		models   []pluginapi.EngineModel
		commands []pluginapi.EngineSlashCommand
		err      error
		found    bool
	}
	results := make([]slotResult, len(allPresets))
	var wg sync.WaitGroup
	for i, preset := range allPresets {
		i, preset := i, preset
		wg.Add(1)
		go func() {
			defer wg.Done()
			resolved, rerr := p.resolveBinaryFn()(ctx, preset.ResolveBinarySpec(settings.OverridePathFor(preset.ID)))
			if rerr != nil || !resolved.Found {
				results[i] = slotResult{preset: preset, found: false, err: rerr}
				return
			}
			disc, derr := p.runDiscoveryFor(ctx, host, preset, req.Force)
			if derr != nil {
				results[i] = slotResult{preset: preset, found: true, err: derr}
				return
			}
			results[i] = slotResult{
				preset:   preset,
				found:    true,
				models:   toEngineModels(preset.ID, disc.Catalog.Models),
				commands: toEngineSlashCommands(preset.ID, preset.Dialect, disc.Catalog.Commands),
			}
		}()
	}
	wg.Wait()

	var (
		allModels   []pluginapi.EngineModel
		allCommands []pluginapi.EngineSlashCommand
		installed   int
		firstErr    error
	)
	for _, r := range results {
		if r.found {
			installed++
		}
		if r.err != nil {
			if firstErr == nil {
				firstErr = r.err
			}
			continue
		}
		for _, m := range r.models {
			if len(allModels) >= maxEngineModels {
				break
			}
			allModels = append(allModels, m)
		}
		for _, c := range r.commands {
			if len(allCommands) >= maxEngineCommands {
				break
			}
			allCommands = append(allCommands, c)
		}
	}
	if len(allModels) == 0 && installed > 0 && firstErr != nil {
		return pluginapi.EngineModelsResponse{}, wrapListModelsError(firstErr)
	}
	return pluginapi.EngineModelsResponse{
		Models:   allModels,
		Commands: allCommands,
	}, nil
}

func wrapListModelsError(err error) error {
	if err == nil {
		return nil
	}
	var perr *pluginapi.Error
	if errors.As(err, &perr) {
		return err
	}
	if errors.Is(err, context.Canceled) {
		return pluginapi.NewError(pluginapi.CodeCancelled, err.Error())
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return pluginapi.NewError(pluginapi.CodeDeadlineExceeded, err.Error())
	}
	msg := strings.TrimSpace(antigravity.RedactVerificationTokens(err.Error()))
	if msg == "" {
		msg = "model discovery failed"
	}
	return pluginapi.NewError(pluginapi.CodeHandlerError, msg)
}

func (p *Plugin) resolveKnownSlashCommandsFor(ctx context.Context, host *pluginsdk.Host, engineID string) []acpkit.SlashCommand {
	p.mu.Lock()
	es := p.engineState(engineID)
	if es.lastDiscovery != nil && len(es.lastDiscovery.Catalog.Commands) > 0 {
		out := append([]acpkit.SlashCommand(nil), es.lastDiscovery.Catalog.Commands...)
		p.mu.Unlock()
		return out
	}
	p.mu.Unlock()
	if snap, ok := p.catalogCacheFor(engineID).Peek(); ok && len(snap.Commands) > 0 {
		return slashCommandsFromEngine(snap.Commands)
	}
	return nil
}

func (p *Plugin) updateCachedSlashCommandsFor(engineID string, dialect acpkit.Dialect, cmds []acpkit.SlashCommand) {
	if len(cmds) == 0 {
		return
	}
	filtered := cmds
	if dialect != nil {
		filtered = dialect.FilterSlashCommands(cmds)
	}
	p.mu.Lock()
	es := p.engineState(engineID)
	if es.lastDiscovery != nil {
		es.lastDiscovery.Catalog.Commands = append([]acpkit.SlashCommand(nil), filtered...)
	}
	p.mu.Unlock()
}

func (p *Plugin) knownContextWindowFor(engineID, modelID string) int {
	mid := strings.TrimSpace(modelID)
	if mid == "" {
		return 0
	}
	p.mu.Lock()
	es := p.engineState(engineID)
	if es.lastDiscovery != nil {
		for _, m := range es.lastDiscovery.Catalog.Models {
			if strings.EqualFold(strings.TrimSpace(m.ID), mid) && m.ContextWindow > 0 {
				w := m.ContextWindow
				p.mu.Unlock()
				return w
			}
		}
	}
	p.mu.Unlock()
	if snap, ok := p.catalogCacheFor(engineID).Peek(); ok {
		for _, m := range snap.Models {
			if strings.EqualFold(strings.TrimSpace(m.ModelID), mid) && m.ContextWindow > 0 {
				return m.ContextWindow
			}
		}
	}
	return 0
}

type syntheticCatalogSignal struct {
	cat antigravity.DiscoveredCatalog
	cli antigravity.VersionCheckResult
}

func (s *syntheticCatalogSignal) Error() string { return "synthetic default catalog" }

func isSyntheticDefaultCatalog(cat antigravity.DiscoveredCatalog) bool {
	return len(cat.Models) == 1 && strings.EqualFold(strings.TrimSpace(cat.Models[0].ID), "default")
}

// ingestSessionDiscoveredModels 在首轮真实 session/new 返回模型目录后回写该引擎缓存，
// 并调用 host.NotifyProviderChanged 热替换宿主菜单中的合成默认模型。
func (p *Plugin) ingestSessionDiscoveredModels(
	ctx context.Context,
	host *pluginsdk.Host,
	preset presets.Preset,
	cli antigravity.VersionCheckResult,
	sessRes acpkit.SessionNewResult,
	latestCfgOpts []acpkit.ConfigOption,
) {
	cfgOpts := sessRes.ConfigOptions
	if len(latestCfgOpts) > 0 {
		cfgOpts = latestCfgOpts
	}
	models, defID := antigravity.ExtractSessionModels(sessRes, cfgOpts)
	if len(models) == 0 {
		return
	}
	// 判断是否需要热替换：先前无真实模型缓存、或缓存中仅含合成 "default"、或模型集合发生变化。
	needRefresh := true
	if snap, ok := p.catalogCacheFor(preset.ID).Peek(); ok && len(snap.Models) > 0 {
		if sameModelIDSet(snap.Models, models) {
			needRefresh = false
		}
	}
	if !needRefresh {
		return
	}
	cat := antigravity.DiscoveredCatalog{
		SchemaVersion:  antigravity.CatalogCacheSchemaVersion,
		EngineID:       preset.ID,
		Fingerprint:    cli.Fingerprint,
		Version:        cli.Version,
		Models:         models,
		DefaultModelID: defID,
		FetchedAtMs:    p.now().UnixMilli(),
	}
	var existingCmds []acpkit.SlashCommand
	p.mu.Lock()
	if es := p.engineState(preset.ID); es.lastDiscovery != nil && len(es.lastDiscovery.Catalog.Commands) > 0 {
		existingCmds = append([]acpkit.SlashCommand(nil), es.lastDiscovery.Catalog.Commands...)
	}
	p.mu.Unlock()
	cat.Commands = existingCmds

	_, _ = p.catalogCacheFor(preset.ID).GetOrFetch(ctx, cli.Fingerprint, true, func(_ context.Context) (enginekit.CatalogSnapshot, error) {
		return enginekit.CatalogSnapshot{
			SchemaVersion: antigravity.CatalogCacheSchemaVersion,
			Fingerprint:   cli.Fingerprint,
			Version:       cat.Version,
			Models:        toEngineModels(preset.ID, cat.Models),
			Commands:      toEngineSlashCommands(preset.ID, preset.Dialect, cat.Commands),
			FetchedAtMs:   cat.FetchedAtMs,
		}, nil
	})
	p.mu.Lock()
	es := p.engineState(preset.ID)
	es.lastDiscovery = &antigravity.DiscoverModelsResult{
		Catalog:   cat,
		CLI:       cli,
		FromCache: false,
	}
	es.modelsError = ""
	p.mu.Unlock()

	if host != nil {
		_ = host.NotifyProviderChanged(ctx, preset.ID+":models_discovered")
	}
}

func sameModelIDSet(existing []pluginapi.EngineModel, incoming []antigravity.DiscoveredModel) bool {
	if len(existing) != len(incoming) {
		return false
	}
	seen := make(map[string]struct{}, len(existing))
	for _, m := range existing {
		seen[m.ModelID] = struct{}{}
	}
	for _, m := range incoming {
		if _, ok := seen[m.ID]; !ok {
			return false
		}
	}
	return true
}
