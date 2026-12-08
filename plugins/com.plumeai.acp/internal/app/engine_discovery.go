// engine_discovery.go 实现 Antigravity CLI 版本门禁探测、基于 enginekit.ModelCatalogCache 的无竞态模型目录发现、
// 单一 EngineHandler.ListModels 入口及结构化错误透传（供宿主设置页直接展示真实诊断）。
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	versionSuccessTTL = 60 * time.Second
	versionFailureTTL = 10 * time.Second
)

// cliDiscoveryError 通过返回值而非闭包外层栈指针携带 CLI 探测快照，彻底消除单飞并发取消时的数据竞争。
type cliDiscoveryError struct {
	cli antigravity.VersionCheckResult
	err error
}

func (e *cliDiscoveryError) Error() string { return e.err.Error() }
func (e *cliDiscoveryError) Unwrap() error { return e.err }

func (p *Plugin) checkCLIVersion(ctx context.Context, host *pluginsdk.Host, overridePath string, force bool) (antigravity.VersionCheckResult, error) {
	p.bindHost(host)
	normOver := strings.TrimSpace(overridePath)
	if !force {
		p.mu.Lock()
		if p.cachedCLI != nil && p.cachedCLIOver == normOver {
			ttl := versionFailureTTL
			if p.cachedCLI.Found && p.cachedCLI.Supported {
				ttl = versionSuccessTTL
			}
			if time.Since(p.cachedCLIAt) < ttl {
				cached := *p.cachedCLI
				p.mu.Unlock()
				return cached, nil
			}
		}
		p.mu.Unlock()
	}

	res, err := antigravity.CheckVersion(ctx, antigravity.VersionCheckOptions{
		Bridge:       p.bridge,
		OverridePath: normOver,
	})
	if err != nil {
		return antigravity.VersionCheckResult{}, err
	}
	p.mu.Lock()
	cp := res
	p.cachedCLI = &cp
	p.cachedCLIOver = normOver
	p.cachedCLIAt = time.Now()
	p.mu.Unlock()
	return res, nil
}

func (p *Plugin) invalidateVersionCache() {
	p.mu.Lock()
	p.cachedCLI = nil
	p.cachedCLIAt = time.Time{}
	p.mu.Unlock()
}

// runDiscovery 使用 enginekit.ModelCatalogCache 管理模型目录缓存：
// Force=true 时穿透版本与模型缓存并实时重探 CLI 与模型；任何报错原样冒泡且绝不写正缓存，空模型列表亦不写正缓存。
func (p *Plugin) runDiscovery(ctx context.Context, host *pluginsdk.Host, force bool) (antigravity.DiscoverModelsResult, error) {
	p.bindHost(host)
	settings := p.getSettings(ctx, host)

	var (
		fingerprint string
		resolvedCLI antigravity.VersionCheckResult
		hasCLI      bool
	)
	if force {
		cli, err := p.checkCLIVersion(ctx, host, settings.OverridePath, true)
		if err != nil {
			p.recordDiscoveryFailure(err, antigravity.VersionCheckResult{}, settings.OverridePath)
			return antigravity.DiscoverModelsResult{}, err
		}
		if !cli.Found || !cli.Supported {
			msg := strings.TrimSpace(cli.Error)
			if msg == "" {
				msg = fmt.Sprintf("agy CLI 不可用或版本低于 %s。", antigravity.MinVersion)
			}
			err := pluginapi.NewError(pluginapi.CodeDependencyMissing, msg)
			p.recordDiscoveryFailure(err, cli, settings.OverridePath)
			return antigravity.DiscoverModelsResult{CLI: cli}, err
		}
		resolvedCLI = cli
		fingerprint = cli.Fingerprint
		hasCLI = true
	} else {
		resolved, err := p.bridge.Resolve(ctx, pluginsdk.ProcessResolveRequest{
			Binary:       antigravity.BinaryName,
			OverridePath: strings.TrimSpace(settings.OverridePath),
		})
		if err != nil {
			p.recordDiscoveryFailure(err, antigravity.VersionCheckResult{}, settings.OverridePath)
			return antigravity.DiscoverModelsResult{}, err
		}
		if !resolved.Found {
			msg := fmt.Sprintf("未在本机找到 agy CLI，请安装 Antigravity CLI (>= %s) 并确认已加入 PATH。", antigravity.MinVersion)
			cli := antigravity.VersionCheckResult{Found: false, Error: msg}
			err := pluginapi.NewError(pluginapi.CodeDependencyMissing, msg)
			p.recordDiscoveryFailure(err, cli, settings.OverridePath)
			return antigravity.DiscoverModelsResult{CLI: cli}, err
		}
		fingerprint = resolved.Fingerprint
		resolvedCLI = antigravity.VersionCheckResult{
			Found:         true,
			Path:          resolved.Path,
			Fingerprint:   resolved.Fingerprint,
			SSHEnvVar:     resolved.SSHEnvVar,
			Platform:      resolved.Platform,
			ProtectedDirs: resolved.ProtectedDirs,
		}
	}

	// 单飞回调只通过返回值与错误向上游传递快照/CLI 状态，绝不跨协程写调用方栈变量。
	catRes, err := p.catalogCache.GetOrFetch(ctx, fingerprint, force, func(fctx context.Context) (enginekit.CatalogSnapshot, error) {
		cli := resolvedCLI
		if !hasCLI {
			checked, cerr := p.checkCLIVersion(fctx, host, settings.OverridePath, false)
			if cerr != nil {
				return enginekit.CatalogSnapshot{}, cerr
			}
			if !checked.Found || !checked.Supported {
				msg := strings.TrimSpace(checked.Error)
				if msg == "" {
					msg = fmt.Sprintf("agy CLI 不可用或版本低于 %s。", antigravity.MinVersion)
				}
				return enginekit.CatalogSnapshot{}, &cliDiscoveryError{
					cli: checked,
					err: pluginapi.NewError(pluginapi.CodeDependencyMissing, msg),
				}
			}
			cli = checked
		}

		cat, derr := antigravity.DiscoverModelsLive(fctx, antigravity.DiscoverModelsOptions{
			Bridge:        p.bridge,
			OverridePath:  settings.OverridePath,
			ClientName:    PluginID,
			ClientVersion: PluginVersion,
			CommandsWait:  p.opts.CommandsWait,
			UsageWait:     p.opts.UsageWait,
		}, cli)
		if derr != nil {
			return enginekit.CatalogSnapshot{}, &cliDiscoveryError{cli: cli, err: derr}
		}
		return enginekit.CatalogSnapshot{
			SchemaVersion: antigravity.CatalogCacheSchemaVersion,
			Fingerprint:   cli.Fingerprint,
			Version:       cli.Version,
			Models:        toEngineModels(cat.Models),
			Commands:      toEngineSlashCommands(cat.Commands),
			FetchedAtMs:   cat.FetchedAtMs,
		}, nil
	})
	if err != nil {
		errCLI := resolvedCLI
		var cliErr *cliDiscoveryError
		if errors.As(err, &cliErr) {
			errCLI = cliErr.cli
			err = cliErr.err
		}
		p.recordDiscoveryFailure(err, errCLI, settings.OverridePath)
		return antigravity.DiscoverModelsResult{CLI: errCLI}, err
	}

	// 兼容从持久缓存命中的旧版本记录：若版本号低于最低要求则穿透重探。
	if catRes.FromCache {
		if cmp, cerr := antigravity.CompareSemver(catRes.Snapshot.Version, antigravity.MinVersion); cerr != nil || cmp < 0 {
			return p.runDiscovery(ctx, host, true)
		}
	}

	finalCLI := resolvedCLI
	if snapVer := strings.TrimSpace(catRes.Snapshot.Version); snapVer != "" {
		finalCLI.Version = snapVer
	}
	finalCLI.Supported = true

	res := antigravity.DiscoverModelsResult{
		Catalog:   catalogFromSnapshot(catRes.Snapshot),
		CLI:       finalCLI,
		FromCache: catRes.FromCache,
	}

	p.mu.Lock()
	p.modelsError = ""
	cp := res
	p.lastDiscovery = &cp
	cliCp := finalCLI
	p.cachedCLI = &cliCp
	p.cachedCLIOver = settings.OverridePath
	p.cachedCLIAt = time.Now()
	p.mu.Unlock()
	return res, nil
}

func (p *Plugin) recordDiscoveryFailure(err error, cli antigravity.VersionCheckResult, overridePath string) {
	p.mu.Lock()
	p.modelsError = err.Error()
	if cli.Found || cli.Error != "" {
		cp := cli
		p.cachedCLI = &cp
		p.cachedCLIOver = overridePath
		p.cachedCLIAt = time.Now()
	}
	p.mu.Unlock()
}

func (p *Plugin) listModels(ctx context.Context, req pluginapi.EngineModelsRequest, host *pluginsdk.Host) (pluginapi.EngineModelsResponse, error) {
	res, err := p.runDiscovery(ctx, host, req.Force)
	if err != nil {
		return pluginapi.EngineModelsResponse{}, wrapModelDiscoveryError(err)
	}
	return pluginapi.EngineModelsResponse{
		Models:   toEngineModels(res.Catalog.Models),
		Commands: toEngineSlashCommands(res.Catalog.Commands),
	}, nil
}

// wrapModelDiscoveryError 将模型探测错误封装为结构化 *pluginapi.Error，避免被 pluginsdk 脱敏成笼统的 "plugin handler failed"。
func wrapModelDiscoveryError(err error) error {
	if err == nil {
		return nil
	}
	var perr *pluginapi.Error
	if errors.As(err, &perr) {
		return perr
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return pluginapi.NewError(pluginapi.CodeDeadlineExceeded, "request deadline exceeded")
	}
	if errors.Is(err, context.Canceled) {
		return pluginapi.NewError(pluginapi.CodeCancelled, "request cancelled")
	}
	msg := strings.TrimSpace(antigravity.RedactVerificationTokens(err.Error()))
	if msg == "" {
		msg = "antigravity model discovery failed"
	}
	return pluginapi.NewError(pluginapi.CodeHandlerError, msg)
}

func (p *Plugin) resolveKnownSlashCommands(ctx context.Context, host *pluginsdk.Host) []acpkit.SlashCommand {
	p.bindHost(host)
	p.mu.Lock()
	if p.lastDiscovery != nil && len(p.lastDiscovery.Catalog.Commands) > 0 {
		cmds := append([]acpkit.SlashCommand(nil), p.lastDiscovery.Catalog.Commands...)
		p.mu.Unlock()
		return antigravity.FilterSlashCommands(cmds)
	}
	p.mu.Unlock()

	if snap, ok := p.catalogCache.Peek(); ok && len(snap.Commands) > 0 {
		return antigravity.FilterSlashCommands(slashCommandsFromEngine(snap.Commands))
	}
	if host != nil {
		if raw, found, err := host.Store().Get(ctx, antigravity.CatalogCacheStoreKey); err == nil && found && len(raw) > 0 {
			var snap enginekit.CatalogSnapshot
			if json.Unmarshal(raw, &snap) == nil && len(snap.Commands) > 0 {
				return antigravity.FilterSlashCommands(slashCommandsFromEngine(snap.Commands))
			}
		}
	}
	return nil
}

func (p *Plugin) updateCachedSlashCommands(cmds []acpkit.SlashCommand) {
	filtered := antigravity.FilterSlashCommands(cmds)
	p.mu.Lock()
	if p.lastDiscovery == nil {
		p.lastDiscovery = &antigravity.DiscoverModelsResult{}
	}
	p.lastDiscovery.Catalog.Commands = filtered
	p.mu.Unlock()
}
