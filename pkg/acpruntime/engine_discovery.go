// engine_discovery.go 实现单引擎 CLI 版本门禁、模型与斜杠命令发现、指纹缓存、
// 首轮 session/new 真实模型热替换以及二进制指纹变化时的 provider.changed 通知。
package acpruntime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	versionSuccessTTL = 60 * time.Second
	versionFailureTTL = 10 * time.Second
)

type cliDiscoveryError struct {
	cli VersionCheckResult
	err error
}

func (e *cliDiscoveryError) Error() string { return e.err.Error() }
func (e *cliDiscoveryError) Unwrap() error { return e.err }

func (p *Plugin) validateRequestEngineID(rawID string) error {
	id := strings.ToLower(strings.TrimSpace(rawID))
	if id == "" || id == strings.ToLower(strings.TrimSpace(p.cfg.Engine.ID)) {
		return nil
	}
	return pluginapi.NewError(pluginapi.CodeInvalidArgument, fmt.Sprintf("unsupported ACP engine %q for plugin %s", rawID, p.pluginID()))
}

func (p *Plugin) cliNotFoundMessage() string {
	if p.cfg.Hooks.FormatCLINotFound != nil {
		if msg := strings.TrimSpace(p.cfg.Hooks.FormatCLINotFound()); msg != "" {
			return msg
		}
	}
	return fmt.Sprintf("%s CLI (%s) not found on PATH", p.cfg.Engine.DisplayName, p.cfg.Engine.Binary)
}

func (p *Plugin) checkCLIVersion(
	ctx context.Context,
	host *pluginsdk.Host,
	overridePath string,
	force bool,
) (VersionCheckResult, error) {
	p.bindHost(host)
	normOver := strings.TrimSpace(overridePath)
	if !force {
		p.mu.Lock()
		if p.cachedCLI != nil && p.cachedCLIOver == normOver {
			ttl := versionFailureTTL
			if p.cachedCLI.Found && p.cachedCLI.Supported {
				ttl = versionSuccessTTL
			}
			if p.Now().Sub(p.cachedCLIAt) < ttl {
				cached := *p.cachedCLI
				p.mu.Unlock()
				return cached, nil
			}
		}
		p.mu.Unlock()
	}

	var (
		res VersionCheckResult
		err error
	)
	if p.cfg.Hooks.CheckVersion != nil {
		res, err = p.cfg.Hooks.CheckVersion(ctx, normOver, p.resolveBinaryFn(), p.SpawnFunc())
	} else {
		resolved, rerr := p.resolveBinaryFn()(ctx, p.cfg.Engine.ResolveBinarySpec(normOver))
		if rerr != nil {
			return VersionCheckResult{}, rerr
		}
		res = VersionCheckResult{
			Found:       resolved.Found,
			Path:        resolved.Path,
			Fingerprint: resolved.Fingerprint,
			SSHEnvVar:   resolved.SSHEnvVar,
			Platform:    resolved.Platform,
			Supported:   resolved.Found,
		}
		if !resolved.Found {
			res.Error = p.cliNotFoundMessage()
		}
	}
	if err != nil {
		return VersionCheckResult{}, err
	}

	digest := p.cfg.Engine.LaunchConfigFingerprint(res.Fingerprint, normOver)
	notifyChange := false
	p.mu.Lock()
	cp := res
	p.cachedCLI = &cp
	p.cachedCLIOver = normOver
	p.cachedCLIAt = p.Now()
	if p.lastDigest != "" && p.lastDigest != digest {
		notifyChange = true
	}
	p.lastDigest = digest
	p.mu.Unlock()

	if notifyChange && host != nil {
		_ = host.NotifyProviderChanged(ctx, p.cfg.Engine.ID+":binary_changed")
	}
	return res, nil
}

func (p *Plugin) invalidateVersionCache() {
	p.mu.Lock()
	p.cachedCLI = nil
	p.cachedCLIAt = time.Time{}
	p.mu.Unlock()
}

func (p *Plugin) runDiscovery(ctx context.Context, host *pluginsdk.Host, force bool) (DiscoverModelsResult, error) {
	p.bindHost(host)
	settings := p.getSettings(ctx, host)
	overridePath := settings.OverridePath

	var (
		fingerprint string
		resolvedCLI VersionCheckResult
		hasCLI      bool
	)
	if force {
		cli, err := p.checkCLIVersion(ctx, host, overridePath, true)
		if err != nil {
			p.recordDiscoveryFailure(err, VersionCheckResult{}, overridePath)
			return DiscoverModelsResult{}, err
		}
		if !cli.Found || !cli.Supported {
			msg := strings.TrimSpace(cli.Error)
			if msg == "" {
				msg = fmt.Sprintf("%s CLI (%s) unavailable", p.cfg.Engine.DisplayName, p.cfg.Engine.Binary)
			}
			err := pluginapi.NewError(pluginapi.CodeDependencyMissing, msg)
			p.recordDiscoveryFailure(err, cli, overridePath)
			return DiscoverModelsResult{CLI: cli}, err
		}
		resolvedCLI = cli
		fingerprint = cli.Fingerprint
		hasCLI = true
	} else {
		resolved, err := p.resolveBinaryFn()(ctx, p.cfg.Engine.ResolveBinarySpec(overridePath))
		if err != nil {
			p.recordDiscoveryFailure(err, VersionCheckResult{}, overridePath)
			return DiscoverModelsResult{}, err
		}
		if !resolved.Found {
			msg := p.cliNotFoundMessage()
			cli := VersionCheckResult{Found: false, Error: msg}
			err := pluginapi.NewError(pluginapi.CodeDependencyMissing, msg)
			p.recordDiscoveryFailure(err, cli, overridePath)
			return DiscoverModelsResult{CLI: cli}, err
		}
		fingerprint = resolved.Fingerprint
		resolvedCLI = VersionCheckResult{
			Found:       true,
			Path:        resolved.Path,
			Fingerprint: resolved.Fingerprint,
			SSHEnvVar:   resolved.SSHEnvVar,
			Platform:    resolved.Platform,
		}
		digest := p.cfg.Engine.LaunchConfigFingerprint(resolved.Fingerprint, overridePath)
		p.mu.Lock()
		changed := p.lastDigest != "" && p.lastDigest != digest
		p.lastDigest = digest
		p.mu.Unlock()
		if changed && host != nil {
			_ = host.NotifyProviderChanged(ctx, p.cfg.Engine.ID+":binary_changed")
		}
	}

	cacheRes, err := p.catalogCache.GetOrFetch(ctx, fingerprint, force, func(fctx context.Context) (enginekit.CatalogSnapshot, error) {
		cli := resolvedCLI
		if !hasCLI {
			checked, cerr := p.checkCLIVersion(fctx, host, overridePath, false)
			if cerr != nil {
				return enginekit.CatalogSnapshot{}, cerr
			}
			if !checked.Found || !checked.Supported {
				msg := strings.TrimSpace(checked.Error)
				if msg == "" {
					msg = fmt.Sprintf("%s CLI unavailable", p.cfg.Engine.DisplayName)
				}
				return enginekit.CatalogSnapshot{}, &cliDiscoveryError{
					cli: checked,
					err: pluginapi.NewError(pluginapi.CodeDependencyMissing, msg),
				}
			}
			cli = checked
		}
		cat, liveErr := p.discoverModelsLive(fctx, overridePath, cli)
		if liveErr != nil {
			return enginekit.CatalogSnapshot{}, &cliDiscoveryError{cli: cli, err: liveErr}
		}
		if isSyntheticDefaultCatalog(cat) {
			return enginekit.CatalogSnapshot{}, &syntheticCatalogSignal{cat: cat, cli: cli}
		}
		return enginekit.CatalogSnapshot{
			SchemaVersion: CatalogCacheSchemaVersion,
			Fingerprint:   cli.Fingerprint,
			Version:       cat.Version,
			Models:        ToEngineModels(p.cfg.Engine.ID, cat.Models),
			Commands:      ToEngineSlashCommands(p.cfg.Engine.ID, p.cfg.Engine.Dialect, cat.Commands),
			FetchedAtMs:   cat.FetchedAtMs,
		}, nil
	})
	if err != nil {
		var syn *syntheticCatalogSignal
		if errors.As(err, &syn) {
			res := DiscoverModelsResult{
				Catalog:   syn.cat,
				CLI:       syn.cli,
				FromCache: false,
			}
			p.mu.Lock()
			p.lastDiscovery = &res
			p.modelsError = ""
			cliCopy := syn.cli
			p.cachedCLI = &cliCopy
			p.cachedCLIOver = strings.TrimSpace(overridePath)
			p.cachedCLIAt = p.Now()
			p.mu.Unlock()
			return res, nil
		}
		cliSnap := resolvedCLI
		var derr *cliDiscoveryError
		if errors.As(err, &derr) {
			cliSnap = derr.cli
			err = derr.err
		}
		p.recordDiscoveryFailure(err, cliSnap, overridePath)
		return DiscoverModelsResult{CLI: cliSnap}, err
	}

	cat := catalogFromSnapshot(p.cfg.Engine.ID, cacheRes.Snapshot)
	cli := resolvedCLI
	cli.Found = true
	cli.Supported = true
	if cli.Version == "" {
		cli.Version = cat.Version
	}
	res := DiscoverModelsResult{
		Catalog:   cat,
		CLI:       cli,
		FromCache: cacheRes.FromCache,
	}
	p.mu.Lock()
	p.lastDiscovery = &res
	p.modelsError = ""
	p.cachedCLI = &cli
	p.cachedCLIOver = strings.TrimSpace(overridePath)
	p.cachedCLIAt = p.Now()
	p.mu.Unlock()
	return res, nil
}

func (p *Plugin) discoverModelsLive(
	ctx context.Context,
	overridePath string,
	cli VersionCheckResult,
) (DiscoveredCatalog, error) {
	if p.cfg.Hooks.DiscoverModels != nil {
		cat, handled, err := p.cfg.Hooks.DiscoverModels(ctx, overridePath, cli, p.SpawnFunc())
		if err != nil {
			return DiscoveredCatalog{}, err
		}
		if handled {
			return cat, nil
		}
	}

	probeSpec := p.cfg.Engine.ProbeProcessSpec(overridePath)
	cat, err := DiscoverModelsLive(ctx, DiscoverModelsOptions{
		EngineID:           p.cfg.Engine.ID,
		ProcessSpec:        probeSpec,
		Dialect:            p.cfg.Engine.Dialect,
		ClientCapabilities: p.cfg.Engine.BuildClientCapabilities(),
		DeleteSessionAfter: p.cfg.Engine.DeleteProbeSession,
		ClientName:         p.pluginID(),
		ClientVersion:      p.pluginVersion(),
		CommandsWait:       p.opts.CommandsWait,
		UsageWait:          p.opts.UsageWait,
		Spawn:              p.SpawnFunc(),
	}, cli)
	if err != nil {
		if acpkit.IsDirectoryNotTrustedError(err) {
			return DiscoveredCatalog{}, errors.New(acpkit.FormatDirectoryNotTrustedHint(err, ""))
		}
		if p.cfg.Hooks.FormatError != nil {
			if msg, _, handled := p.cfg.Hooks.FormatError(err, cli.SSHEnvVar, ""); handled {
				return DiscoveredCatalog{}, errors.New(msg)
			}
		}
		if acpkit.ClassifyErrorWithDialect(err, 0, p.cfg.Engine.Dialect) == acpkit.ErrCatAuthRequired ||
			(p.cfg.Hooks.IsFatalAuthError != nil && p.cfg.Hooks.IsFatalAuthError(err)) {
			return DiscoveredCatalog{}, errors.New(p.cfg.Engine.FormatAuthError(err.Error()))
		}
		return DiscoveredCatalog{}, err
	}
	return cat, nil
}

func (p *Plugin) recordDiscoveryFailure(err error, cli VersionCheckResult, overridePath string) {
	p.mu.Lock()
	p.modelsError = strings.TrimSpace(RedactVerificationTokens(err.Error()))
	if cli.Found || cli.Error != "" {
		cp := cli
		p.cachedCLI = &cp
		p.cachedCLIOver = strings.TrimSpace(overridePath)
		p.cachedCLIAt = p.Now()
	}
	p.mu.Unlock()
}

func (p *Plugin) listModels(ctx context.Context, req pluginapi.EngineModelsRequest, host *pluginsdk.Host) (pluginapi.EngineModelsResponse, error) {
	p.bindHost(host)
	if err := p.validateRequestEngineID(req.EngineID); err != nil {
		return pluginapi.EngineModelsResponse{}, err
	}
	res, err := p.runDiscovery(ctx, host, req.Force)
	if err != nil {
		return pluginapi.EngineModelsResponse{}, wrapListModelsError(err)
	}
	return pluginapi.EngineModelsResponse{
		Models:   ToEngineModels(p.cfg.Engine.ID, res.Catalog.Models),
		Commands: ToEngineSlashCommands(p.cfg.Engine.ID, p.cfg.Engine.Dialect, res.Catalog.Commands),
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
	msg := strings.TrimSpace(RedactVerificationTokens(err.Error()))
	if msg == "" {
		msg = "model discovery failed"
	}
	return pluginapi.NewError(pluginapi.CodeHandlerError, msg)
}

func (p *Plugin) resolveKnownSlashCommands() []acpkit.SlashCommand {
	p.mu.Lock()
	if p.lastDiscovery != nil && len(p.lastDiscovery.Catalog.Commands) > 0 {
		out := append([]acpkit.SlashCommand(nil), p.lastDiscovery.Catalog.Commands...)
		p.mu.Unlock()
		return out
	}
	p.mu.Unlock()
	if snap, ok := p.catalogCache.Peek(); ok && len(snap.Commands) > 0 {
		return slashCommandsFromEngine(snap.Commands)
	}
	return nil
}

func (p *Plugin) updateCachedSlashCommands(cmds []acpkit.SlashCommand) {
	if len(cmds) == 0 {
		return
	}
	filtered := cmds
	if p.cfg.Engine.Dialect != nil {
		filtered = p.cfg.Engine.Dialect.FilterSlashCommands(cmds)
	}
	p.mu.Lock()
	if p.lastDiscovery != nil {
		p.lastDiscovery.Catalog.Commands = append([]acpkit.SlashCommand(nil), filtered...)
	}
	p.mu.Unlock()
}

func (p *Plugin) knownContextWindow(modelID string) int {
	mid := strings.TrimSpace(modelID)
	if mid == "" {
		return 0
	}
	p.mu.Lock()
	if p.lastDiscovery != nil {
		for _, m := range p.lastDiscovery.Catalog.Models {
			if strings.EqualFold(strings.TrimSpace(m.ID), mid) && m.ContextWindow > 0 {
				w := m.ContextWindow
				p.mu.Unlock()
				return w
			}
		}
	}
	p.mu.Unlock()
	if snap, ok := p.catalogCache.Peek(); ok {
		for _, m := range snap.Models {
			if strings.EqualFold(strings.TrimSpace(m.ModelID), mid) && m.ContextWindow > 0 {
				return m.ContextWindow
			}
		}
	}
	return 0
}

type syntheticCatalogSignal struct {
	cat DiscoveredCatalog
	cli VersionCheckResult
}

func (s *syntheticCatalogSignal) Error() string { return "synthetic default catalog" }

func isSyntheticDefaultCatalog(cat DiscoveredCatalog) bool {
	return len(cat.Models) == 1 && strings.EqualFold(strings.TrimSpace(cat.Models[0].ID), "default")
}

// ingestSessionDiscoveredModels 在首轮真实 session/new 返回模型目录后回写缓存并通知宿主热替换菜单。
func (p *Plugin) ingestSessionDiscoveredModels(
	ctx context.Context,
	host *pluginsdk.Host,
	cli VersionCheckResult,
	sessRes acpkit.SessionNewResult,
	latestCfgOpts []acpkit.ConfigOption,
) {
	cfgOpts := sessRes.ConfigOptions
	if len(latestCfgOpts) > 0 {
		cfgOpts = latestCfgOpts
	}
	models, defID := ExtractSessionModels(sessRes, cfgOpts)
	if len(models) == 0 {
		return
	}
	needRefresh := true
	if snap, ok := p.catalogCache.Peek(); ok && len(snap.Models) > 0 {
		if sameModelIDSet(snap.Models, models) {
			needRefresh = false
		}
	}
	if !needRefresh {
		return
	}
	cat := DiscoveredCatalog{
		SchemaVersion:  CatalogCacheSchemaVersion,
		EngineID:       p.cfg.Engine.ID,
		Fingerprint:    cli.Fingerprint,
		Version:        cli.Version,
		Models:         models,
		DefaultModelID: defID,
		FetchedAtMs:    p.Now().UnixMilli(),
	}
	var existingCmds []acpkit.SlashCommand
	p.mu.Lock()
	if p.lastDiscovery != nil && len(p.lastDiscovery.Catalog.Commands) > 0 {
		existingCmds = append([]acpkit.SlashCommand(nil), p.lastDiscovery.Catalog.Commands...)
	}
	p.mu.Unlock()
	cat.Commands = existingCmds

	_, _ = p.catalogCache.GetOrFetch(ctx, cli.Fingerprint, true, func(_ context.Context) (enginekit.CatalogSnapshot, error) {
		return enginekit.CatalogSnapshot{
			SchemaVersion: CatalogCacheSchemaVersion,
			Fingerprint:   cli.Fingerprint,
			Version:       cat.Version,
			Models:        ToEngineModels(p.cfg.Engine.ID, cat.Models),
			Commands:      ToEngineSlashCommands(p.cfg.Engine.ID, p.cfg.Engine.Dialect, cat.Commands),
			FetchedAtMs:   cat.FetchedAtMs,
		}, nil
	})
	p.mu.Lock()
	p.lastDiscovery = &DiscoverModelsResult{
		Catalog:   cat,
		CLI:       cli,
		FromCache: false,
	}
	p.modelsError = ""
	p.mu.Unlock()

	if host != nil {
		_ = host.NotifyProviderChanged(ctx, p.cfg.Engine.ID+":models_discovered")
	}
}

func sameModelIDSet(existing []pluginapi.EngineModel, incoming []DiscoveredModel) bool {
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
