// discovery.go 实现本机 Pi CLI 路径/版本探测、带 Force 穿透的模型目录缓存以及按目录斜杠命令发现。
package engine

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/bridge"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/host"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	cliNotFoundError        = "Pi CLI (pi) not found. Install @earendil-works/pi-coding-agent or set a custom path in plugin settings."
	defaultModelCacheTTL    = 10 * time.Minute
	defaultCommandCacheTTL  = 30 * time.Second
	defaultVersionTimeout   = 8 * time.Second
	defaultDiscoveryTimeout = 25 * time.Second
	maxDiscoveredModels     = 256
	maxDiscoveredCommands   = pluginapi.MaxEngineSlashCommands
)

// CLIInfo 描述本机 Pi CLI 的探测状态、路径、版本号、二进制指纹与宿主受保护目录。
type CLIInfo struct {
	Found         bool     `json:"found"`
	Path          string   `json:"path,omitempty"`
	Version       *string  `json:"version,omitempty"`
	Fingerprint   string   `json:"fingerprint,omitempty"`
	ProtectedDirs []string `json:"protectedDirs,omitempty"`
	Error         string   `json:"error,omitempty"`
}

// ListModelsResult 汇总模型发现结果、CLI 信息、缓存来源标志与错误信息。
type ListModelsResult struct {
	CLI       CLIInfo
	Models    []pluginapi.EngineModel
	Commands  []pluginapi.EngineSlashCommand
	FromCache bool
	Error     string
}

// DiscoveryOptions 配置 DiscoveryService 依赖的受控 stdio、进程池、持久化存储与设置读取器。
type DiscoveryOptions struct {
	ProcessStdio protocol.ProcessStdio
	Pool         *host.PiPool
	Store        enginekit.KVStore
	GetSettings  func(ctx context.Context) (protocol.PluginSettings, error)
	Logger       protocol.Logger
	Now          func() time.Time
}

type cachedCWDCommands struct {
	commands  []pluginapi.EngineSlashCommand
	fetchedAt time.Time
}

// DiscoveryService 管理 Pi CLI 探活、模型目录两级缓存及按项目目录发现的斜杠命令缓存。
type DiscoveryService struct {
	stdio       protocol.ProcessStdio
	pool        *host.PiPool
	getSettings func(ctx context.Context) (protocol.PluginSettings, error)
	logger      protocol.Logger
	now         func() time.Time
	catalog     *enginekit.ModelCatalogCache

	mu          sync.Mutex
	lastCLI     *CLIInfo
	lastCLITime time.Time
	cwdCommands map[string]cachedCWDCommands
}

// NewDiscoveryService 构造 Pi 模型与命令发现服务。
func NewDiscoveryService(opts DiscoveryOptions) *DiscoveryService {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &DiscoveryService{
		stdio:       opts.ProcessStdio,
		pool:        opts.Pool,
		getSettings: opts.GetSettings,
		logger:      opts.Logger,
		now:         nowFn,
		catalog: enginekit.NewModelCatalogCache(enginekit.ModelCatalogCacheOptions{
			Store:    opts.Store,
			StoreKey: ModelCacheStoreKey,
			TTL:      defaultModelCacheTTL,
			Now:      nowFn,
		}),
		cwdCommands: make(map[string]cachedCWDCommands),
	}
}

func (d *DiscoveryService) readSettings(ctx context.Context) protocol.PluginSettings {
	if d.getSettings != nil {
		if st, err := d.getSettings(ctx); err == nil {
			return st
		}
	}
	return protocol.DefaultPluginSettings()
}

// ProbeCLI 探测本机 `pi` 可执行文件、指纹、宿主受保护目录与语义版本。
func (d *DiscoveryService) ProbeCLI(ctx context.Context, force bool) (CLIInfo, error) {
	if d == nil || d.stdio == nil {
		return CLIInfo{Found: false, Error: cliNotFoundError}, errors.New(cliNotFoundError)
	}
	if !force {
		d.mu.Lock()
		if d.lastCLI != nil && d.now().Sub(d.lastCLITime) < 15*time.Second {
			cp := cloneCLIInfo(*d.lastCLI)
			d.mu.Unlock()
			return cp, nil
		}
		d.mu.Unlock()
	}

	settings := d.readSettings(ctx)
	res, err := d.stdio.Resolve(ctx, pluginsdk.ProcessResolveRequest{
		Binary:       host.BinaryName,
		OverridePath: strings.TrimSpace(settings.OverridePath),
	})
	if err != nil {
		info := CLIInfo{Found: false, Error: err.Error()}
		d.saveCLI(info)
		return info, err
	}
	if !res.Found {
		info := CLIInfo{
			Found:         false,
			ProtectedDirs: append([]string(nil), res.ProtectedDirs...),
			Error:         cliNotFoundError,
		}
		d.saveCLI(info)
		return info, nil
	}

	info := CLIInfo{
		Found:         true,
		Path:          strings.TrimSpace(res.Path),
		Fingerprint:   strings.TrimSpace(res.Fingerprint),
		ProtectedDirs: append([]string(nil), res.ProtectedDirs...),
	}
	if ver, verr := d.probeVersion(ctx, settings); verr == nil && ver != "" {
		info.Version = &ver
	}
	d.saveCLI(info)
	return info, nil
}

func (d *DiscoveryService) saveCLI(info CLIInfo) {
	cp := cloneCLIInfo(info)
	d.mu.Lock()
	d.lastCLI = &cp
	d.lastCLITime = d.now()
	d.mu.Unlock()
}

// ProtectedDirs 返回最新一次探测得到的宿主受保护目录列表。
func (d *DiscoveryService) ProtectedDirs(ctx context.Context) []string {
	d.mu.Lock()
	if d.lastCLI != nil && len(d.lastCLI.ProtectedDirs) > 0 {
		out := append([]string(nil), d.lastCLI.ProtectedDirs...)
		d.mu.Unlock()
		return out
	}
	d.mu.Unlock()
	info, err := d.ProbeCLI(ctx, false)
	if err != nil {
		return nil
	}
	return info.ProtectedDirs
}

func (d *DiscoveryService) probeVersion(ctx context.Context, settings protocol.PluginSettings) (string, error) {
	pctx, cancel := context.WithTimeout(ctx, defaultVersionTimeout)
	defer cancel()

	sandboxMode := host.NormalizeSandboxMode(settings.SandboxMode)
	if sandboxMode != "none" {
		sandboxMode = "read-only"
	}
	spawnRes, err := d.stdio.Spawn(pctx, pluginsdk.ProcessSpawnRequest{
		Binary:       host.BinaryName,
		OverridePath: strings.TrimSpace(settings.OverridePath),
		Args:         []string{"--version"},
		CWDMode:      "isolated-empty",
		StripEnv:     append([]string(nil), host.StripEnvPatterns...),
		SandboxMode:  sandboxMode,
	})
	if err != nil {
		return "", err
	}

	var outBuf strings.Builder
	doneCh := make(chan struct{})
	var once sync.Once
	finish := func() { once.Do(func() { close(doneCh) }) }
	unsub := d.stdio.OnEvent(spawnRes.ProcID, func(ev pluginapi.ProcessStdioEvent) {
		switch ev.Kind {
		case "stdout", "stderr":
			raw := enginekit.DecodeStdioChunk(ev, ev.Kind == "stdout")
			if len(raw) > 0 && outBuf.Len() < 4096 {
				outBuf.Write(raw)
			}
		case "exit", "error":
			finish()
		}
	})
	defer func() {
		unsub()
		kctx, kcancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, _ = d.stdio.Kill(kctx, spawnRes.ProcID, true)
		kcancel()
	}()

	select {
	case <-doneCh:
	case <-pctx.Done():
		return "", pctx.Err()
	}
	if _, ver, ok := host.ParseSemverTuple(outBuf.String()); ok {
		return ver, nil
	}
	firstLine := strings.TrimSpace(strings.SplitN(strings.TrimSpace(outBuf.String()), "\n", 2)[0])
	return firstLine, nil
}

// ListModels 查询可用模型与全局斜杠命令（通过 enginekit.ModelCatalogCache 缓存，force=true 强制刷新）。
func (d *DiscoveryService) ListModels(ctx context.Context, force bool) (ListModelsResult, error) {
	cli, err := d.ProbeCLI(ctx, force)
	if err != nil {
		return ListModelsResult{CLI: cli, Error: err.Error()}, err
	}
	if !cli.Found {
		return ListModelsResult{CLI: cli, Error: cliNotFoundError}, errors.New(cliNotFoundError)
	}
	settings := d.readSettings(ctx)
	fp := buildDiscoveryFingerprint(cli, settings)

	catRes, err := d.catalog.GetOrFetch(ctx, fp, force, func(fetchCtx context.Context) (enginekit.CatalogSnapshot, error) {
		models, commands, ferr := d.fetchCatalogLive(fetchCtx, "", settings)
		if ferr != nil {
			return enginekit.CatalogSnapshot{}, ferr
		}
		ver := ""
		if cli.Version != nil {
			ver = *cli.Version
		}
		return enginekit.CatalogSnapshot{
			Fingerprint: fp,
			Version:     ver,
			Models:      models,
			Commands:    commands,
		}, nil
	})
	if err != nil {
		return ListModelsResult{CLI: cli, Error: err.Error()}, err
	}
	return ListModelsResult{
		CLI:       cli,
		Models:    catRes.Snapshot.Models,
		Commands:  catRes.Snapshot.Commands,
		FromCache: catRes.FromCache,
	}, nil
}

// LookupContextWindow 从缓存的模型目录中查找指定 modelID 的上下文窗口大小。
func (d *DiscoveryService) LookupContextWindow(modelID string) int {
	if d == nil || d.catalog == nil {
		return 0
	}
	snap, ok := d.catalog.Peek()
	if !ok {
		return 0
	}
	target := strings.TrimSpace(modelID)
	for _, m := range snap.Models {
		if m.ModelID == target && m.ContextWindow > 0 {
			return m.ContextWindow
		}
	}
	return 0
}

// ListCommandsForCWD 按指定工作目录发现 Pi 斜杠命令（过滤 Plume 内部私有命令），带 30s 短缓存。
func (d *DiscoveryService) ListCommandsForCWD(ctx context.Context, cwd string) []pluginapi.EngineSlashCommand {
	normCWD := strings.TrimSpace(cwd)
	if normCWD == "" {
		if snap, ok := d.catalog.Peek(); ok {
			return snap.Commands
		}
		return nil
	}
	d.mu.Lock()
	if entry, ok := d.cwdCommands[normCWD]; ok && d.now().Sub(entry.fetchedAt) < defaultCommandCacheTTL {
		out := append([]pluginapi.EngineSlashCommand(nil), entry.commands...)
		d.mu.Unlock()
		return out
	}
	d.mu.Unlock()

	settings := d.readSettings(ctx)
	fctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	cmds, err := d.fetchCommandsLive(fctx, normCWD, settings)
	if err != nil {
		if snap, ok := d.catalog.Peek(); ok {
			return snap.Commands
		}
		return nil
	}
	d.mu.Lock()
	d.cwdCommands[normCWD] = cachedCWDCommands{commands: cmds, fetchedAt: d.now()}
	d.mu.Unlock()
	return append([]pluginapi.EngineSlashCommand(nil), cmds...)
}

// EvictModelCacheMemory 仅驱逐内存缓存（供宿主 state.sync 通知使用）。
func (d *DiscoveryService) EvictModelCacheMemory() {
	if d == nil {
		return
	}
	if d.catalog != nil {
		d.catalog.EvictMemory()
	}
	d.mu.Lock()
	clear(d.cwdCommands)
	d.mu.Unlock()
}

// InvalidateAll 清空模型、CLI 与按目录斜杠命令缓存。
func (d *DiscoveryService) InvalidateAll(ctx context.Context) {
	if d == nil {
		return
	}
	if d.catalog != nil {
		_ = d.catalog.Invalidate(ctx)
	}
	d.mu.Lock()
	d.lastCLI = nil
	clear(d.cwdCommands)
	d.mu.Unlock()
}

func (d *DiscoveryService) fetchCatalogLive(ctx context.Context, cwd string, settings protocol.PluginSettings) ([]pluginapi.EngineModel, []pluginapi.EngineSlashCommand, error) {
	if d.pool == nil {
		return nil, nil, errors.New("pi process pool is unavailable")
	}
	fctx, cancel := context.WithTimeout(ctx, defaultDiscoveryTimeout)
	defer cancel()

	args := host.BuildDiscoveryLaunchArgs(settings.ProjectTrust, !settings.LoadUserExtensions, settings.ExtraArgs)
	cwdMode := "isolated-empty"
	if strings.TrimSpace(cwd) != "" {
		cwdMode = "workspace"
	}
	// Pi CLI 读取 ~/.pi/agent/settings.json 与 auth.json 时会通过 proper-lockfile 创建 .lock 目录，
	// read-only 沙箱会触发 EPERM 并静默返回空模型列表；因此放行 ~/.pi/agent 同时以 --no-tools + isolated-empty 保护工作区。
	eph, err := d.pool.SpawnEphemeral(fctx, cwd, cwdMode, args, true)
	if err != nil {
		return nil, nil, err
	}
	defer eph.Close()

	rawModels, err := eph.Client.GetAvailableModels(fctx, defaultDiscoveryTimeout)
	if err != nil {
		return nil, nil, fmt.Errorf("pi get_available_models failed: %w", err)
	}
	models := normalizeDiscoveredModels(rawModels)

	var commands []pluginapi.EngineSlashCommand
	if rawCmds, cerr := eph.Client.GetCommands(fctx, 10*time.Second); cerr == nil {
		commands = normalizeDiscoveredCommands(rawCmds)
	}
	return models, commands, nil
}

func (d *DiscoveryService) fetchCommandsLive(ctx context.Context, cwd string, settings protocol.PluginSettings) ([]pluginapi.EngineSlashCommand, error) {
	if d.pool == nil {
		return nil, errors.New("pi process pool is unavailable")
	}
	args := host.BuildDiscoveryLaunchArgs(settings.ProjectTrust, !settings.LoadUserExtensions, settings.ExtraArgs)
	// 同 fetchCatalogLive：允许 Pi 在 ~/.pi/agent 创建设置文件锁目录，命令本身带 --no-tools。
	eph, err := d.pool.SpawnEphemeral(ctx, cwd, "workspace", args, true)
	if err != nil {
		return nil, err
	}
	defer eph.Close()

	rawCmds, err := eph.Client.GetCommands(ctx, 10*time.Second)
	if err != nil {
		return nil, err
	}
	return normalizeDiscoveredCommands(rawCmds), nil
}

func normalizeDiscoveredModels(raw []protocol.PiModel) []pluginapi.EngineModel {
	seen := make(map[string]bool, len(raw))
	out := make([]pluginapi.EngineModel, 0, len(raw))
	for _, m := range raw {
		mapped, ok := MapPiModel(m)
		if !ok || seen[mapped.ModelID] {
			continue
		}
		seen[mapped.ModelID] = true
		out = append(out, mapped)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ModelID != out[j].ModelID {
			return out[i].ModelID < out[j].ModelID
		}
		return out[i].Name < out[j].Name
	})
	if len(out) > maxDiscoveredModels {
		out = out[:maxDiscoveredModels]
	}
	return out
}

func normalizeDiscoveredCommands(raw []protocol.PiSlashCommand) []pluginapi.EngineSlashCommand {
	seen := make(map[string]bool, len(raw))
	out := make([]pluginapi.EngineSlashCommand, 0, len(raw))
	for _, c := range raw {
		name := strings.TrimPrefix(strings.TrimSpace(c.Name), "/")
		if name == "" || bridge.IsInternalCommandName(name) || seen[name] {
			continue
		}
		if len(name) > 64 || strings.ContainsAny(name, " \t\r\n") {
			continue
		}
		seen[name] = true
		desc := strings.TrimSpace(enginekit.SanitizeUTF8(c.Description))
		if runes := []rune(desc); len(runes) > 250 {
			desc = strings.TrimSpace(string(runes[:250]))
		}
		out = append(out, pluginapi.EngineSlashCommand{
			EngineID:    EngineID,
			Name:        name,
			Description: desc,
		})
		if len(out) >= maxDiscoveredCommands {
			break
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func buildDiscoveryFingerprint(cli CLIInfo, settings protocol.PluginSettings) string {
	ver := ""
	if cli.Version != nil {
		ver = *cli.Version
	}
	return enginekit.ShortHash(strings.Join([]string{
		cli.Path,
		cli.Fingerprint,
		ver,
		settings.ProjectTrust,
		strconv.FormatBool(settings.LoadUserExtensions),
		strings.Join(host.FilterSafeExtraArgs(settings.ExtraArgs), "\x00"),
	}, "\x01"))
}

func cloneCLIInfo(in CLIInfo) CLIInfo {
	out := in
	if in.Version != nil {
		v := *in.Version
		out.Version = &v
	}
	if len(in.ProtectedDirs) > 0 {
		out.ProtectedDirs = append([]string(nil), in.ProtectedDirs...)
	}
	return out
}
