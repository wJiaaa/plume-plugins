// plugin.go 装配 com.plumeai.magpie 的 pluginsdk.Server，编排供应商桥接、默认模型同步、model.context 指令注入、强类型 MCP 同步与目录监听。
package magpie

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	defaultPollInterval   = time.Second
	defaultSyncRPCTimeout = 10 * time.Second
)

// Options 配置 Magpie 插件的数据目录、家目录、监听间隔与日志回调（均可选，留空走运行期默认）。
type Options struct {
	DataDir      string
	HomeDir      string
	PollInterval time.Duration
	DisablePoll  bool
	Logf         func(format string, args ...any)
}

type fileSig struct {
	exists  bool
	modNano int64
	size    int64
}

type watchSigs struct {
	cred   fileSig
	mcp    fileSig
	inst   fileSig
	skills int
}

// Plugin 是 com.plumeai.magpie 外部原生插件的主控制器。
type Plugin struct {
	server       *pluginsdk.Server
	dataDir      string
	homeDir      string
	pollInterval time.Duration
	disablePoll  bool
	logf         func(format string, args ...any)

	// syncMu 串行化 credentials.json / mcp.json 的读取、写回与对外同步，避免并发写回覆盖或乱序上报。
	syncMu sync.Mutex

	mu                sync.Mutex
	host              *pluginsdk.Host
	uiMounted         bool
	settingsRev       uint64
	lastProviderJSON  []byte
	lastGateway       GatewaySnapshot
	lastCredErr       string
	defaultModelRetry int
	lastMCPSpecs      []pluginapi.MCPServerSpec
	lastMCPReady      bool
	lastMCPStatus     mcpSyncStatus
	lastMCPErr        string
	lastInstPresent   bool
	lastInstBytes     int
	lastSkillsCount   int
}

// New 构造并装配 com.plumeai.magpie 插件服务端实例。
func New(opts Options) (*Plugin, error) {
	dataDir := strings.TrimSpace(opts.DataDir)
	if dataDir == "" {
		dataDir = strings.TrimSpace(os.Getenv(EnvPluginDataDir))
	}
	homeDir := strings.TrimSpace(opts.HomeDir)
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	poll := opts.PollInterval
	if poll <= 0 {
		poll = defaultPollInterval
	}
	logf := opts.Logf
	if logf == nil {
		logf = func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, "[com.plumeai.magpie] "+format+"\n", args...)
		}
	}

	srv := pluginsdk.New(pluginapi.Identity{
		ID:      PluginID,
		Version: PluginVersion,
		API:     pluginapi.VersionRange{Major: 2, MinMinor: 11, MaxMinor: 11},
	})
	p := &Plugin{
		server:       srv,
		dataDir:      dataDir,
		homeDir:      homeDir,
		pollInterval: poll,
		disablePoll:  opts.DisablePoll,
		logf:         logf,
	}
	if err := p.registerHandlers(); err != nil {
		return nil, err
	}
	return p, nil
}

// Server 返回底层 pluginsdk.Server 供 main 或 plugintest 启动。
func (p *Plugin) Server() *pluginsdk.Server { return p.server }

func (p *Plugin) registerHandlers() error {
	if err := p.server.OnStarted(p.handleStarted); err != nil {
		return err
	}
	if err := p.server.OnProvider(pluginsdk.ProviderHandlers{
		List:   p.handleProviderList,
		Save:   p.handleProviderSave,
		Remove: p.handleProviderRemove,
		Token:  p.handleProviderToken,
	}); err != nil {
		return err
	}
	if err := p.server.OnIntercept(pluginapi.InterceptModelContext, pluginapi.PhaseBefore, p.handleModelContext); err != nil {
		return err
	}
	if err := p.server.OnUIMount(p.handleUIMount); err != nil {
		return err
	}
	if err := p.server.OnLocaleChanged(p.handleLocaleChanged); err != nil {
		return err
	}
	return p.server.OnUIAction(p.handleUIAction)
}

func (p *Plugin) handleStarted(ctx context.Context, host *pluginsdk.Host) {
	p.mu.Lock()
	p.host = host
	p.mu.Unlock()

	if p.dataDir == "" {
		p.logf("PLUME_PLUGIN_DATA_DIR is empty; Magpie sync inactive")
		return
	}
	if _, err := SetupAgent(p.dataDir, p.homeDir); err != nil {
		p.logf("setup magpie agent folder failed: %v", err)
	}

	sigs := p.snapshotWatchSigs()
	p.syncGateway(ctx, host, true)
	p.syncMCP(ctx, host, true)
	p.refreshResourceSummary()
	p.publishSettingsIfMounted(ctx, host)

	if !p.disablePoll {
		go p.watchLoop(ctx, host, sigs)
	}
}

func (p *Plugin) watchLoop(ctx context.Context, host *pluginsdk.Host, prev watchSigs) {
	ticker := time.NewTicker(p.pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			cur := p.snapshotWatchSigs()
			changedUI := false
			if cur.cred != prev.cred {
				p.syncGateway(ctx, host, false)
				changedUI = true
			} else if p.shouldRetryDefaultModel() {
				p.retryDefaultModel(ctx, host)
			}
			if cur.mcp != prev.mcp {
				p.syncMCP(ctx, host, false)
				changedUI = true
			}
			if cur.inst != prev.inst || cur.skills != prev.skills {
				p.refreshResourceSummary()
				changedUI = true
			}
			prev = cur
			if changedUI {
				p.publishSettingsIfMounted(ctx, host)
			}
		}
	}
}

func (p *Plugin) snapshotWatchSigs() watchSigs {
	if p.dataDir == "" {
		return watchSigs{}
	}
	return watchSigs{
		cred:   statFileSig(CredentialsPath(p.dataDir)),
		mcp:    statFileSig(MCPConfigPath(p.dataDir)),
		inst:   statFileSig(InstructionsPath(p.dataDir)),
		skills: CountSkills(p.dataDir),
	}
}

func (p *Plugin) syncGateway(ctx context.Context, host *pluginsdk.Host, initial bool) {
	if p.dataDir == "" {
		return
	}
	p.syncMu.Lock()
	defer p.syncMu.Unlock()

	doc, err := ReadCredentials(p.dataDir)
	if err != nil {
		p.logf("read credentials failed: %v", err)
		p.mu.Lock()
		p.lastCredErr = err.Error()
		p.mu.Unlock()
		return
	}

	snap := ParseGateway(doc)
	nextJSON := encodeProviderInfo(snap.Provider)

	p.mu.Lock()
	changed := !bytes.Equal(nextJSON, p.lastProviderJSON)
	p.lastProviderJSON = nextJSON
	p.lastGateway = snap
	p.lastCredErr = ""
	p.mu.Unlock()

	if host != nil && (changed || (initial && snap.Connected)) {
		reason := "magpie_credentials_updated"
		if initial {
			reason = "magpie_started"
		}
		rpcCtx, cancel := context.WithTimeout(ctx, defaultSyncRPCTimeout)
		_ = host.NotifyProviderChanged(rpcCtx, reason)
		cancel()
	}

	if host != nil {
		rpcCtx, cancel := context.WithTimeout(ctx, defaultSyncRPCTimeout)
		err := SyncDefaultModel(rpcCtx, p.dataDir, host, snap.DefaultModel, p.logf)
		cancel()
		p.mu.Lock()
		if err != nil {
			p.defaultModelRetry = 5
			p.logf("sync default model failed: %v", err)
		} else {
			p.defaultModelRetry = 0
		}
		p.mu.Unlock()
	}
}

func (p *Plugin) shouldRetryDefaultModel() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.defaultModelRetry > 0
}

func (p *Plugin) retryDefaultModel(ctx context.Context, host *pluginsdk.Host) {
	if host == nil || p.dataDir == "" {
		return
	}
	p.syncMu.Lock()
	defer p.syncMu.Unlock()

	p.mu.Lock()
	wanted := p.lastGateway.DefaultModel
	retries := p.defaultModelRetry
	p.mu.Unlock()
	if retries <= 0 {
		return
	}

	rpcCtx, cancel := context.WithTimeout(ctx, defaultSyncRPCTimeout)
	err := SyncDefaultModel(rpcCtx, p.dataDir, host, wanted, p.logf)
	cancel()

	p.mu.Lock()
	if err == nil {
		p.defaultModelRetry = 0
	} else {
		p.defaultModelRetry = retries - 1
	}
	p.mu.Unlock()
}

func (p *Plugin) syncMCP(ctx context.Context, host *pluginsdk.Host, force bool) {
	if p.dataDir == "" {
		return
	}
	p.syncMu.Lock()
	defer p.syncMu.Unlock()

	specs, ok, warnings := ReadMCPServers(p.dataDir)
	for _, w := range warnings {
		p.logf("mcp warning: %s", w)
	}
	if !ok {
		// 文件不可读或损坏时跳过 sync，保留宿主既有快照与 OAuth 令牌。
		errMsg := strings.Join(warnings, "; ")
		p.mu.Lock()
		p.lastMCPStatus = mcpSyncError
		p.lastMCPErr = errMsg
		p.mu.Unlock()
		return
	}

	p.mu.Lock()
	same := p.lastMCPReady && reflect.DeepEqual(specs, p.lastMCPSpecs) && p.lastMCPStatus == mcpSyncOK
	p.mu.Unlock()
	if !force && same {
		return
	}

	if host == nil {
		p.mu.Lock()
		p.lastMCPSpecs = specs
		p.lastMCPReady = true
		p.lastMCPStatus = mcpSyncIdle
		p.lastMCPErr = ""
		p.mu.Unlock()
		return
	}

	rpcCtx, cancel := context.WithTimeout(ctx, defaultSyncRPCTimeout)
	err := host.SyncExternalMCPServers(rpcCtx, SourceLabel, specs)
	cancel()

	p.mu.Lock()
	p.lastMCPSpecs = specs
	p.lastMCPReady = true
	switch {
	case err == nil:
		p.lastMCPStatus = mcpSyncOK
		p.lastMCPErr = ""
	case isExternalMCPAuthDenied(err):
		p.lastMCPStatus = mcpSyncAuthDenied
		p.lastMCPErr = ""
	default:
		p.lastMCPStatus = mcpSyncError
		p.lastMCPErr = err.Error()
		p.logf("sync external mcp failed: %v", err)
	}
	p.mu.Unlock()
}

func (p *Plugin) refreshResourceSummary() {
	if p.dataDir == "" {
		return
	}
	text, truncated, err := ReadInstructions(p.dataDir)
	if err != nil {
		p.logf("read %s failed: %v", InstructionsFileName, err)
	} else if truncated {
		p.logf("%s exceeds %d bytes; truncated to prefix", InstructionsFileName, MaxInstructionsBytes)
	}
	skills := CountSkills(p.dataDir)

	p.mu.Lock()
	p.lastInstPresent = text != ""
	p.lastInstBytes = len(text)
	p.lastSkillsCount = skills
	p.mu.Unlock()
}

func (p *Plugin) handleProviderList(_ context.Context, _ *pluginsdk.Host) ([]pluginapi.ProviderInfo, error) {
	if p.dataDir == "" {
		return []pluginapi.ProviderInfo{}, nil
	}
	p.syncMu.Lock()
	doc, err := ReadCredentials(p.dataDir)
	p.syncMu.Unlock()
	if err == nil {
		snap := ParseGateway(doc)
		p.mu.Lock()
		p.lastGateway = snap
		p.lastProviderJSON = encodeProviderInfo(snap.Provider)
		p.lastCredErr = ""
		p.mu.Unlock()
		if snap.Provider != nil {
			return []pluginapi.ProviderInfo{*snap.Provider}, nil
		}
		return []pluginapi.ProviderInfo{}, nil
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lastGateway.Provider != nil {
		return []pluginapi.ProviderInfo{*p.lastGateway.Provider}, nil
	}
	return []pluginapi.ProviderInfo{}, nil
}

func (p *Plugin) handleProviderSave(ctx context.Context, req pluginapi.ProviderSaveRequest, host *pluginsdk.Host) error {
	if p.dataDir == "" {
		return pluginapi.NewError(pluginapi.CodeProcessExited, "plugin data dir unavailable")
	}
	p.syncMu.Lock()
	defer p.syncMu.Unlock()

	doc, err := ReadCredentials(p.dataDir)
	if err != nil {
		locale := pluginapi.LocaleZhHans
		if host != nil {
			locale = host.Locale()
		}
		return pluginapi.NewError(pluginapi.CodeHandlerError, messagesFor(locale).unreadableCredentials(CredentialsPath(p.dataDir)))
	}
	nextDoc, err := MergeProviderSave(doc, req)
	if err != nil {
		return err
	}
	if err := WriteCredentials(p.dataDir, nextDoc); err != nil {
		return pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
	}
	snap := ParseGateway(nextDoc)
	p.mu.Lock()
	p.lastGateway = snap
	p.lastProviderJSON = encodeProviderInfo(snap.Provider)
	p.lastCredErr = ""
	p.mu.Unlock()

	p.publishSettingsIfMounted(ctx, host)
	return nil
}

func (p *Plugin) handleProviderRemove(ctx context.Context, req pluginapi.ProviderRemoveRequest, host *pluginsdk.Host) error {
	if strings.TrimSpace(req.ProviderID) != ProviderID {
		return pluginapi.NewError(pluginapi.CodeNotFound, "unknown provider id")
	}
	if p.dataDir == "" {
		return pluginapi.NewError(pluginapi.CodeProcessExited, "plugin data dir unavailable")
	}
	p.syncMu.Lock()
	defer p.syncMu.Unlock()

	doc, err := ReadCredentials(p.dataDir)
	if err != nil {
		locale := pluginapi.LocaleZhHans
		if host != nil {
			locale = host.Locale()
		}
		return pluginapi.NewError(pluginapi.CodeHandlerError, messagesFor(locale).unreadableCredentials(CredentialsPath(p.dataDir)))
	}
	nextDoc := RemoveProviderFromDoc(doc)
	if err := WriteCredentials(p.dataDir, nextDoc); err != nil {
		return pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
	}
	snap := ParseGateway(nextDoc)
	p.mu.Lock()
	p.lastGateway = snap
	p.lastProviderJSON = encodeProviderInfo(snap.Provider)
	p.lastCredErr = ""
	p.mu.Unlock()

	if host != nil {
		rpcCtx, cancel := context.WithTimeout(ctx, defaultSyncRPCTimeout)
		_ = SyncDefaultModel(rpcCtx, p.dataDir, host, "", p.logf)
		cancel()
	}
	p.publishSettingsIfMounted(ctx, host)
	return nil
}

func (p *Plugin) handleProviderToken(_ context.Context, req pluginapi.ProviderTokenRequest, _ *pluginsdk.Host) (pluginapi.ProviderTokenResponse, error) {
	if strings.TrimSpace(req.ProviderID) != ProviderID {
		return pluginapi.ProviderTokenResponse{}, pluginapi.NewError(pluginapi.CodeNotFound, "unknown provider id")
	}
	if p.dataDir == "" {
		return pluginapi.ProviderTokenResponse{}, pluginapi.NewError(pluginapi.CodeNotFound, "magpie gateway is not connected")
	}
	p.syncMu.Lock()
	doc, err := ReadCredentials(p.dataDir)
	p.syncMu.Unlock()
	if err == nil {
		snap := ParseGateway(doc)
		if snap.Connected && snap.APIKey != "" {
			return pluginapi.ProviderTokenResponse{Token: snap.APIKey}, nil
		}
		return pluginapi.ProviderTokenResponse{}, pluginapi.NewError(pluginapi.CodeNotFound, "magpie gateway is not connected")
	}

	p.mu.Lock()
	key := p.lastGateway.APIKey
	connected := p.lastGateway.Connected
	p.mu.Unlock()
	if connected && key != "" {
		return pluginapi.ProviderTokenResponse{Token: key}, nil
	}
	return pluginapi.ProviderTokenResponse{}, pluginapi.NewError(pluginapi.CodeNotFound, "magpie gateway is not connected")
}

func (p *Plugin) handleModelContext(_ context.Context, req pluginapi.HookInterceptRequest, _ *pluginsdk.Host) (pluginapi.HookInterceptResponse, error) {
	if p.dataDir == "" {
		return pluginapi.HookInterceptResponse{Action: "continue"}, nil
	}
	text, truncated, err := ReadInstructions(p.dataDir)
	if err != nil {
		p.logf("read %s failed during model.context: %v", InstructionsFileName, err)
		return pluginapi.HookInterceptResponse{Action: "continue"}, nil
	}
	if truncated {
		p.logf("%s exceeds %d bytes; truncated to prefix", InstructionsFileName, MaxInstructionsBytes)
	}
	return ApplyInstructionsPatch(req.Payload, text)
}

func (p *Plugin) handleUIMount(ctx context.Context, req pluginapi.UIMountRequest, host *pluginsdk.Host) error {
	if req.SlotID != SettingsSurfaceID && req.SurfaceID != SettingsSurfaceID {
		return nil
	}
	p.mu.Lock()
	p.host = host
	p.uiMounted = true
	p.mu.Unlock()
	p.refreshResourceSummary()
	p.publishSettings(ctx, host)
	return nil
}

func (p *Plugin) handleLocaleChanged(ctx context.Context, _ string, host *pluginsdk.Host) error {
	p.publishSettingsIfMounted(ctx, host)
	return nil
}

func (p *Plugin) handleUIAction(ctx context.Context, req pluginapi.UIActionRequest, host *pluginsdk.Host) error {
	m := messagesFor(hostLocale(host))
	switch req.ActionID {
	case "copy_agent_dir":
		if host == nil {
			return nil
		}
		target := ""
		if p.dataDir != "" {
			target = AgentDir(p.dataDir)
		}
		if err := host.Clipboard().WriteText(ctx, target); err != nil {
			p.notify(ctx, host, m.toastCopyFailed, err.Error(), "error")
			return nil
		}
		p.notify(ctx, host, m.toastCopied, target, "info")
		return nil
	case "reload":
		if p.dataDir != "" {
			if _, err := SetupAgent(p.dataDir, p.homeDir); err != nil {
				p.notify(ctx, host, m.toastReloadFailed, err.Error(), "error")
				return nil
			}
		}
		p.syncGateway(ctx, host, false)
		p.syncMCP(ctx, host, true)
		p.refreshResourceSummary()
		p.publishSettings(ctx, host)
		p.notify(ctx, host, m.toastReloaded, "", "info")
		return nil
	default:
		return nil
	}
}

func (p *Plugin) publishSettingsIfMounted(ctx context.Context, host *pluginsdk.Host) {
	p.mu.Lock()
	mounted := p.uiMounted
	if host == nil {
		host = p.host
	}
	p.mu.Unlock()
	if !mounted || host == nil {
		return
	}
	p.publishSettings(ctx, host)
}

func (p *Plugin) publishSettings(ctx context.Context, host *pluginsdk.Host) {
	if host == nil {
		return
	}
	p.mu.Lock()
	p.settingsRev++
	rev := p.settingsRev
	state := ViewState{
		AgentDir:            tildePath(AgentDir(p.dataDir), p.homeDir),
		CredentialsPath:     tildePath(CredentialsPath(p.dataDir), p.homeDir),
		Gateway:             p.lastGateway,
		CredentialsErr:      p.lastCredErr,
		InstructionsPresent: p.lastInstPresent,
		InstructionsBytes:   p.lastInstBytes,
		SkillsCount:         p.lastSkillsCount,
		MCPCount:            len(p.lastMCPSpecs),
		MCPStatus:           p.lastMCPStatus,
		MCPErr:              p.lastMCPErr,
	}
	if p.dataDir == "" {
		state.AgentDir = ""
		state.CredentialsPath = ""
	}
	p.mu.Unlock()

	doc := BuildSettingsDocument(hostLocale(host), state)
	if err := doc.Validate(); err != nil {
		p.logf("invalid settings document: %v", err)
		return
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return
	}
	_ = host.PublishUI(ctx, pluginapi.UIPublishBody{
		SurfaceID: doc.ID,
		SlotID:    string(doc.Slot),
		Revision:  rev,
		Document:  raw,
	})
}

func (p *Plugin) notify(ctx context.Context, host *pluginsdk.Host, title, body, level string) {
	if host == nil {
		return
	}
	payload := map[string]any{"title": title, "level": level}
	if strings.TrimSpace(body) != "" {
		payload["body"] = body
	}
	_ = host.HostAction(ctx, uischema.HostAction{
		Kind:    uischema.HostActionNotify,
		Payload: payload,
	})
}

func hostLocale(host *pluginsdk.Host) string {
	if host == nil {
		return pluginapi.LocaleZhHans
	}
	return host.Locale()
}

func encodeProviderInfo(info *pluginapi.ProviderInfo) []byte {
	if info == nil {
		return nil
	}
	b, _ := json.Marshal(info)
	return b
}

func statFileSig(path string) fileSig {
	info, err := os.Stat(path)
	if err != nil {
		return fileSig{}
	}
	return fileSig{
		exists:  true,
		modNano: info.ModTime().UnixNano(),
		size:    info.Size(),
	}
}

// isExternalMCPAuthDenied 仅识别宿主因缺少「托管外部 MCP」显式用户授权返回的拒绝错误，
// 避免将缺失 inject 声明、插件停用等其他 permission_denied 误判为「待授权」并吞掉原始错误。
func isExternalMCPAuthDenied(err error) bool {
	var perr *pluginapi.Error
	if !errors.As(err, &perr) || perr.Code != pluginapi.CodePermissionDenied {
		return false
	}
	msg := strings.ToLower(perr.Message)
	return strings.Contains(msg, "explicit user authorization") ||
		(strings.Contains(msg, "external") && strings.Contains(msg, "authorization"))
}
