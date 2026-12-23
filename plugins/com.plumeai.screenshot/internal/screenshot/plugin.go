// plugin.go 装配 com.plumeai.screenshot 的 pluginsdk.Server，
// 编排启动加载、全局热键绑定与冲突去重、权限检测、TSX 设置页 ui.rpc/事件推送与输入框轻槽位发布。
package screenshot

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const uiEventUpdated = "screenshot.updated"

// Options 配置截屏插件的可选平台与时钟覆盖（留空时走运行期默认实现）。
type Options struct {
	GOOS  string
	NowFn func() time.Time
}

type mountedTSXSurface struct {
	surfaceID string
	slotID    string
	mountSeq  uint64
}

type settingsDTO struct {
	Enabled            bool   `json:"enabled"`
	Shortcut           string `json:"shortcut"`
	ShortcutDisabled   bool   `json:"shortcutDisabled"`
	ActiveShortcut     string `json:"activeShortcut"`
	SaveDir            string `json:"saveDir"`
	DownloadDir        string `json:"downloadDir"`
	AutoSave           bool   `json:"autoSave"`
	OpenEditor         bool   `json:"openEditor"`
	InsertIntoComposer bool   `json:"insertIntoComposer"`
	CopyToClipboard    bool   `json:"copyToClipboard"`
	ShowInComposer     bool   `json:"showInComposer"`
}

type stateSnapshot struct {
	GOOS           string                           `json:"goos"`
	Settings       settingsDTO                      `json:"settings"`
	ShortcutStatus pluginsdk.ShortcutStatusResult   `json:"shortcutStatus"`
	Permission     pluginsdk.ScreenPermissionResult `json:"permission"`
}

type settingsPatch struct {
	Enabled            *bool   `json:"enabled"`
	Shortcut           *string `json:"shortcut"`
	SaveDir            *string `json:"saveDir"`
	DownloadDir        *string `json:"downloadDir"`
	OpenEditor         *bool   `json:"openEditor"`
	InsertIntoComposer *bool   `json:"insertIntoComposer"`
	CopyToClipboard    *bool   `json:"copyToClipboard"`
	ShowInComposer     *bool   `json:"showInComposer"`
}

// Plugin 是 com.plumeai.screenshot 独立原生插件的主控制器。
type Plugin struct {
	server *pluginsdk.Server
	goos   string
	nowFn  func() time.Time

	readyOnce       sync.Once
	readyCh         chan struct{}
	mu              sync.Mutex
	cfg             Settings
	hkStatus        pluginsdk.ShortcutStatusResult
	permStatus      pluginsdk.ScreenPermissionResult
	composerRev     uint64
	mountedSurfaces map[string]mountedTSXSurface
	capturing       atomic.Bool
}

// New 构造并装配 com.plumeai.screenshot 插件服务端实例。
func New(opts Options) (*Plugin, error) {
	goos := strings.TrimSpace(opts.GOOS)
	if goos == "" {
		goos = runtime.GOOS
	}
	nowFn := opts.NowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	srv := pluginsdk.New(pluginapi.Identity{
		ID:      PluginID,
		Version: PluginVersion,
		API:     pluginapi.VersionRange{Major: 2, MinMinor: 11, MaxMinor: 11},
	})
	p := &Plugin{
		server:          srv,
		goos:            goos,
		nowFn:           nowFn,
		readyCh:         make(chan struct{}),
		cfg:             DefaultSettings(),
		mountedSurfaces: make(map[string]mountedTSXSurface),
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
	if err := p.server.OnShortcutTriggered(p.handleShortcutTriggered); err != nil {
		return err
	}
	if err := p.server.OnUIMount(p.handleUIMount); err != nil {
		return err
	}
	if err := p.server.OnUIUnmount(p.handleUIUnmount); err != nil {
		return err
	}
	if err := p.server.OnLocaleChanged(p.handleLocaleChanged); err != nil {
		return err
	}
	if err := p.server.OnUIAction(p.handleUIAction); err != nil {
		return err
	}
	return p.server.OnUIRPC(p.handleUIRPC)
}

func (p *Plugin) waitReady(ctx context.Context) error {
	select {
	case <-p.readyCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *Plugin) handleStarted(ctx context.Context, host *pluginsdk.Host) {
	p.readyOnce.Do(func() {
		p.loadSettings(ctx, host)
		close(p.readyCh)
	})
	p.refreshPermission(ctx, host)
	p.syncShortcut(ctx, host, true)
	p.publishComposerItem(ctx, host)
	p.notifyTSXSurfaces(ctx, host)
}

func (p *Plugin) handleShortcutTriggered(ctx context.Context, ev pluginapi.ShortcutTriggeredEvent, host *pluginsdk.Host) error {
	if ev.ID != ShortcutID {
		return nil
	}
	if err := p.waitReady(ctx); err != nil {
		return err
	}
	go p.runCapture(context.WithoutCancel(ctx), host, ev.GestureToken)
	return nil
}

func (p *Plugin) handleUIMount(ctx context.Context, req pluginapi.UIMountRequest, host *pluginsdk.Host) error {
	if err := p.waitReady(ctx); err != nil {
		return err
	}
	if req.SlotID == SettingsSlotID && strings.TrimSpace(req.SurfaceID) != "" {
		p.mu.Lock()
		p.mountedSurfaces[req.SurfaceID] = mountedTSXSurface{
			surfaceID: req.SurfaceID,
			slotID:    req.SlotID,
			mountSeq:  req.MountSeq,
		}
		p.mu.Unlock()
		p.refreshPermission(ctx, host)
		p.notifyTSXSurfaces(ctx, host)
	}
	p.publishComposerItem(ctx, host)
	return nil
}

func (p *Plugin) handleUIUnmount(_ context.Context, body pluginapi.UIUnmountBody, _ *pluginsdk.Host) error {
	p.mu.Lock()
	delete(p.mountedSurfaces, body.SurfaceID)
	p.mu.Unlock()
	return nil
}

func (p *Plugin) handleLocaleChanged(ctx context.Context, _ string, host *pluginsdk.Host) error {
	if err := p.waitReady(ctx); err != nil {
		return err
	}
	p.publishComposerItem(ctx, host)
	return nil
}

func (p *Plugin) handleUIAction(ctx context.Context, req pluginapi.UIActionRequest, host *pluginsdk.Host) error {
	if err := p.waitReady(ctx); err != nil {
		return err
	}
	actionID := req.ActionID
	gestureToken := ""
	if len(req.Payload) > 0 {
		if ev, err := pluginsdk.DecodeUIActionEvent(req); err == nil {
			if ev.ActionID != "" {
				actionID = ev.ActionID
			}
			gestureToken = ev.GestureToken
		}
	}
	if actionID == ComposerSlotID {
		go p.runCapture(context.WithoutCancel(ctx), host, gestureToken)
	}
	return nil
}

func (p *Plugin) handleUIRPC(ctx context.Context, req pluginapi.UIRPCRequest, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	if err := p.waitReady(ctx); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	switch req.Method {
	case "slot.invoke":
		var in struct {
			GestureToken string `json:"gestureToken"`
		}
		if len(req.Args) > 0 {
			_ = json.Unmarshal(req.Args, &in)
		}
		// 因为 ui.rpc 返回后宿主会立即取消当次请求 ctx，所以后台截屏必须脱离请求取消信号。
		go p.runCapture(context.WithoutCancel(ctx), host, strings.TrimSpace(in.GestureToken))
		return marshalRPC(map[string]any{"ok": true})
	case "screenshot.state":
		p.refreshPermission(ctx, host)
		return marshalRPC(p.snapshot())
	case "screenshot.update":
		var patch settingsPatch
		if len(req.Args) > 0 {
			if err := json.Unmarshal(req.Args, &patch); err != nil {
				return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid screenshot.update args")
			}
		}
		resyncShortcut := patch.Enabled != nil || patch.Shortcut != nil
		p.mutateAndPersist(ctx, host, func(s *Settings) {
			if patch.Enabled != nil {
				s.Enabled = BoolPtr(*patch.Enabled)
			}
			if patch.Shortcut != nil {
				norm := NormalizeOptionalShortcut(*patch.Shortcut)
				s.Shortcut = norm
				s.ShortcutDisabled = norm == ""
				s.ConflictNotified = false
			}
			if patch.SaveDir != nil {
				dir := strings.TrimSpace(*patch.SaveDir)
				s.SaveDir = dir
				s.AutoSave = dir != ""
			}
			if patch.DownloadDir != nil {
				s.DownloadDir = strings.TrimSpace(*patch.DownloadDir)
			}
			if patch.OpenEditor != nil {
				s.OpenEditor = BoolPtr(*patch.OpenEditor)
			}
			if patch.InsertIntoComposer != nil {
				s.InsertIntoComposer = *patch.InsertIntoComposer
			}
			if patch.CopyToClipboard != nil {
				s.CopyToClipboard = BoolPtr(*patch.CopyToClipboard)
			}
			if patch.ShowInComposer != nil {
				s.ShowInComposer = BoolPtr(*patch.ShowInComposer)
			}
		}, resyncShortcut)
		return marshalRPC(p.snapshot())
	case "screenshot.trigger":
		var in struct {
			GestureToken string `json:"gestureToken"`
		}
		if len(req.Args) > 0 {
			_ = json.Unmarshal(req.Args, &in)
		}
		go p.runCapture(context.WithoutCancel(ctx), host, strings.TrimSpace(in.GestureToken))
		return marshalRPC(map[string]any{"ok": true})
	case "screenshot.permission.check":
		p.refreshPermission(ctx, host)
		p.notifyTSXSurfaces(ctx, host)
		return marshalRPC(p.snapshot())
	case "screenshot.permission.guide":
		gCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if res, err := host.Screen().PermissionGuide(gCtx); err == nil {
			p.mu.Lock()
			p.permStatus = res
			p.mu.Unlock()
			p.notifyTSXSurfaces(gCtx, host)
		}
		return marshalRPC(p.snapshot())
	case "screenshot.reset":
		p.mutateAndPersist(ctx, host, func(s *Settings) { *s = DefaultSettings() }, true)
		p.notify(ctx, host, messagesFor(host.Locale()).resetDoneToast, "", "success")
		return marshalRPC(p.snapshot())
	default:
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeUnsupported, "unsupported ui.rpc method")
	}
}

func (p *Plugin) snapshot() stateSnapshot {
	p.mu.Lock()
	cfg, hk, perm := p.cfg, p.hkStatus, p.permStatus
	p.mu.Unlock()
	return stateSnapshot{
		GOOS: p.goos,
		Settings: settingsDTO{
			Enabled:            cfg.EffectiveEnabled(),
			Shortcut:           cfg.Shortcut,
			ShortcutDisabled:   cfg.ShortcutDisabled,
			ActiveShortcut:     cfg.ActiveShortcut(),
			SaveDir:            cfg.SaveDir,
			DownloadDir:        cfg.DownloadDir,
			AutoSave:           cfg.AutoSave,
			OpenEditor:         cfg.EffectiveOpenEditor(),
			InsertIntoComposer: cfg.InsertIntoComposer,
			CopyToClipboard:    cfg.EffectiveCopyToClipboard(),
			ShowInComposer:     cfg.EffectiveShowInComposer(),
		},
		ShortcutStatus: hk,
		Permission:     perm,
	}
}

func (p *Plugin) loadSettings(ctx context.Context, host *pluginsdk.Host) {
	raw, ok, err := host.Settings().Get(ctx, settingsStorageKey)
	if err != nil || !ok || len(raw) == 0 {
		return
	}
	var loaded Settings
	if json.Unmarshal(raw, &loaded) == nil {
		p.mu.Lock()
		p.cfg = loaded.Normalized()
		p.mu.Unlock()
	}
}

func (p *Plugin) mutateAndPersist(ctx context.Context, host *pluginsdk.Host, fn func(*Settings), resyncShortcut bool) {
	p.mu.Lock()
	next := p.cfg
	fn(&next)
	next = next.Normalized()
	p.cfg = next
	p.mu.Unlock()

	_ = host.Settings().Set(ctx, settingsStorageKey, next)
	if resyncShortcut {
		p.syncShortcut(ctx, host, false)
	}
	p.publishComposerItem(ctx, host)
	p.notifyTSXSurfaces(ctx, host)
}

func (p *Plugin) syncShortcut(ctx context.Context, host *pluginsdk.Host, startup bool) {
	p.mu.Lock()
	cfg := p.cfg
	p.mu.Unlock()

	acc := cfg.ActiveShortcut()
	if acc == "" {
		_ = host.Shortcuts().Unregister(ctx, ShortcutID)
		p.mu.Lock()
		p.hkStatus = pluginsdk.ShortcutStatusResult{}
		p.mu.Unlock()
		return
	}
	st, err := host.Shortcuts().Register(ctx, pluginsdk.ShortcutRegisterRequest{
		ID:          ShortcutID,
		Accelerator: acc,
	})
	if err != nil {
		st = pluginsdk.ShortcutStatusResult{Conflict: true, Message: err.Error(), Accelerator: acc}
	}
	p.mu.Lock()
	p.hkStatus = st
	shouldNotify := (st.Conflict || st.Invalid) && (!startup || !p.cfg.ConflictNotified)
	if shouldNotify && !p.cfg.ConflictNotified {
		p.cfg.ConflictNotified = true
		updated := p.cfg
		p.mu.Unlock()
		_ = host.Settings().Set(ctx, settingsStorageKey, updated)
	} else {
		p.mu.Unlock()
	}
	if shouldNotify {
		m := messagesFor(host.Locale())
		detail := m.shortcutConflictNotice(st.Message)
		if st.Invalid {
			detail = m.shortcutInvalid
		}
		p.notify(ctx, host, m.shortcutConflictTitle, detail, "warning")
	}
}

func (p *Plugin) refreshPermission(ctx context.Context, host *pluginsdk.Host) {
	res, err := host.Screen().PermissionCheck(ctx)
	if err != nil {
		return
	}
	p.mu.Lock()
	p.permStatus = res
	p.mu.Unlock()
}

func (p *Plugin) publishComposerItem(ctx context.Context, host *pluginsdk.Host) {
	p.mu.Lock()
	p.composerRev++
	rev, cfg := p.composerRev, p.cfg
	p.mu.Unlock()
	doc := BuildComposerItemDocument(host.Locale(), p.goos, cfg)
	if err := doc.Validate(); err != nil {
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

func (p *Plugin) notifyTSXSurfaces(ctx context.Context, host *pluginsdk.Host) {
	if host == nil {
		return
	}
	p.mu.Lock()
	if len(p.mountedSurfaces) == 0 {
		p.mu.Unlock()
		return
	}
	surfaces := make([]mountedTSXSurface, 0, len(p.mountedSurfaces))
	for _, s := range p.mountedSurfaces {
		surfaces = append(surfaces, s)
	}
	p.mu.Unlock()

	raw, err := json.Marshal(p.snapshot())
	if err != nil {
		return
	}
	pubCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 1500*time.Millisecond)
	defer cancel()
	for _, surf := range surfaces {
		_ = host.PublishUI(pubCtx, pluginapi.UIPublishBody{
			SurfaceID: surf.surfaceID,
			SlotID:    surf.slotID,
			MountSeq:  surf.mountSeq,
			Event:     uiEventUpdated,
			Payload:   raw,
		})
	}
}

func (p *Plugin) notify(ctx context.Context, host *pluginsdk.Host, title, body, level string) {
	payload := map[string]any{"title": title, "level": level}
	if strings.TrimSpace(body) != "" {
		payload["body"] = body
	}
	_ = host.HostAction(ctx, uischema.HostAction{
		Kind:    uischema.HostActionNotify,
		Payload: payload,
	})
}

func marshalRPC(v any) (pluginapi.UIRPCResponse, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	return pluginapi.UIRPCResponse{Result: raw}, nil
}

// String 返回调试用插件标识。
func (p *Plugin) String() string {
	return fmt.Sprintf("screenshot(%s)", PluginID)
}
