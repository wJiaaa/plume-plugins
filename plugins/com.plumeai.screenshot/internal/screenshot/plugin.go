// plugin.go 装配 com.plumeai.screenshot 的 pluginsdk.Server，
// 编排启动加载、全局热键绑定与冲突去重、权限检测、交互式截屏结果分发（剪贴板/落盘/插框/钉图/取色）与设置实时响应。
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

// Options 配置截屏插件的可选平台与时钟覆盖（留空时走运行期默认实现）。
type Options struct {
	GOOS  string
	NowFn func() time.Time
}

// Plugin 是 com.plumeai.screenshot 独立原生插件的主控制器。
type Plugin struct {
	server *pluginsdk.Server
	goos   string
	nowFn  func() time.Time

	mu          sync.Mutex
	cfg         Settings
	hkStatus    pluginsdk.ShortcutStatusResult
	permStatus  pluginsdk.ScreenPermissionResult
	settingsRev uint64
	composerRev uint64
	capturing   atomic.Bool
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
		API:     pluginapi.V2_2Range,
	})
	p := &Plugin{
		server: srv,
		goos:   goos,
		nowFn:  nowFn,
		cfg:    DefaultSettings(),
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
	if err := p.server.OnLocaleChanged(p.handleLocaleChanged); err != nil {
		return err
	}
	if err := p.server.OnUIAction(p.handleUIAction); err != nil {
		return err
	}
	return p.server.OnUIRPC(p.handleUIRPC)
}

func (p *Plugin) handleStarted(ctx context.Context, host *pluginsdk.Host) {
	p.loadSettings(ctx, host)
	p.refreshPermission(ctx, host)
	p.syncShortcut(ctx, host, true)
	p.publishAll(ctx, host)
}

func (p *Plugin) handleShortcutTriggered(ctx context.Context, ev pluginapi.ShortcutTriggeredEvent, host *pluginsdk.Host) error {
	if ev.ID != ShortcutID {
		return nil
	}
	go p.runCapture(ctx, host, ev.GestureToken)
	return nil
}

func (p *Plugin) handleUIMount(ctx context.Context, _ pluginapi.UIMountRequest, host *pluginsdk.Host) error {
	p.refreshPermission(ctx, host)
	p.publishAll(ctx, host)
	return nil
}

func (p *Plugin) handleLocaleChanged(ctx context.Context, _ string, host *pluginsdk.Host) error {
	p.publishAll(ctx, host)
	return nil
}

func (p *Plugin) handleUIRPC(ctx context.Context, req pluginapi.UIRPCRequest, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	if req.Method == "slot.invoke" {
		// 因为 ui.rpc 返回后宿主会立即取消当次请求 ctx，所以后台截屏必须脱离请求取消信号。
		go p.runCapture(context.WithoutCancel(ctx), host, "")
		return pluginapi.UIRPCResponse{Result: json.RawMessage(`{"ok":true}`)}, nil
	}
	return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeUnsupported, "unsupported ui.rpc method")
}

func (p *Plugin) handleUIAction(ctx context.Context, req pluginapi.UIActionRequest, host *pluginsdk.Host) error {
	actionID := req.ActionID
	var values map[string]json.RawMessage
	gestureToken := ""
	if len(req.Payload) > 0 {
		if ev, err := pluginsdk.DecodeUIActionEvent(req); err == nil {
			if ev.ActionID != "" {
				actionID = ev.ActionID
			}
			values = ev.Values
			gestureToken = ev.GestureToken
		}
	}

	switch actionID {
	case ComposerSlotID, "trigger_capture":
		go p.runCapture(context.WithoutCancel(ctx), host, gestureToken)
		return nil
	case "enabled":
		if on, ok := decodeBoolValue(values, "enabled"); ok {
			p.mutateAndPersist(ctx, host, func(s *Settings) { s.Enabled = BoolPtr(on) }, true)
		}
	case "shortcut":
		if raw, ok := decodeStringValue(values, "shortcut"); ok {
			norm := NormalizeOptionalShortcut(raw)
			p.mutateAndPersist(ctx, host, func(s *Settings) {
				s.Shortcut = norm
				s.ShortcutDisabled = norm == ""
				s.ConflictNotified = false
			}, true)
		}
	case "show_in_composer":
		if on, ok := decodeBoolValue(values, "show_in_composer"); ok {
			p.mutateAndPersist(ctx, host, func(s *Settings) { s.ShowInComposer = BoolPtr(on) }, false)
		}
	case "open_editor":
		if on, ok := decodeBoolValue(values, "open_editor"); ok {
			p.mutateAndPersist(ctx, host, func(s *Settings) { s.OpenEditor = BoolPtr(on) }, false)
		}
	case "insert_into_composer":
		if on, ok := decodeBoolValue(values, "insert_into_composer"); ok {
			p.mutateAndPersist(ctx, host, func(s *Settings) { s.InsertIntoComposer = on }, false)
		}
	case "copy_to_clipboard":
		if on, ok := decodeBoolValue(values, "copy_to_clipboard"); ok {
			p.mutateAndPersist(ctx, host, func(s *Settings) { s.CopyToClipboard = BoolPtr(on) }, false)
		}
	case "clear_save_dir":
		p.mutateAndPersist(ctx, host, func(s *Settings) {
			s.SaveDir = ""
			s.AutoSave = false
		}, false)
	case "clear_download_dir":
		p.mutateAndPersist(ctx, host, func(s *Settings) { s.DownloadDir = "" }, false)
	case "pick_save_dir":
		go p.pickDirectory(context.WithoutCancel(ctx), host, gestureToken, false)
	case "pick_download_dir":
		go p.pickDirectory(context.WithoutCancel(ctx), host, gestureToken, true)
	case "check_perm":
		p.refreshPermission(ctx, host)
		p.publishSettings(ctx, host)
	case "open_perm":
		go func() {
			gCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			if res, err := host.Screen().PermissionGuide(gCtx); err == nil {
				p.mu.Lock()
				p.permStatus = res
				p.mu.Unlock()
				p.publishSettings(gCtx, host)
			}
		}()
	case "reset_defaults":
		p.mutateAndPersist(ctx, host, func(s *Settings) { *s = DefaultSettings() }, true)
		p.notify(ctx, host, messagesFor(host.Locale()).resetDoneToast, "", "success")
	}
	return nil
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
	p.publishAll(ctx, host)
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

func (p *Plugin) publishAll(ctx context.Context, host *pluginsdk.Host) {
	p.publishComposerItem(ctx, host)
	p.publishSettings(ctx, host)
}

func (p *Plugin) publishSettings(ctx context.Context, host *pluginsdk.Host) {
	p.mu.Lock()
	p.settingsRev++
	rev, cfg, hk, perm := p.settingsRev, p.cfg, p.hkStatus, p.permStatus
	p.mu.Unlock()
	doc := BuildSettingsDocument(host.Locale(), p.goos, cfg, hk, perm)
	_ = publishExplicit(ctx, host, rev, doc)
}

func (p *Plugin) publishComposerItem(ctx context.Context, host *pluginsdk.Host) {
	p.mu.Lock()
	p.composerRev++
	rev, cfg := p.composerRev, p.cfg
	p.mu.Unlock()
	doc := BuildComposerItemDocument(host.Locale(), p.goos, cfg)
	_ = publishExplicit(ctx, host, rev, doc)
}

func publishExplicit(ctx context.Context, host *pluginsdk.Host, rev uint64, doc uischema.Document) error {
	if err := doc.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	return host.PublishUI(ctx, pluginapi.UIPublishBody{
		SurfaceID: doc.ID,
		SlotID:    string(doc.Slot),
		Revision:  rev,
		Document:  raw,
	})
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

func decodeBoolValue(vals map[string]json.RawMessage, key string) (bool, bool) {
	raw, ok := vals[key]
	if !ok || len(raw) == 0 {
		return false, false
	}
	var out bool
	if err := json.Unmarshal(raw, &out); err != nil {
		return false, false
	}
	return out, true
}

func decodeStringValue(vals map[string]json.RawMessage, key string) (string, bool) {
	raw, ok := vals[key]
	if !ok || len(raw) == 0 {
		return "", false
	}
	var out string
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", false
	}
	return out, true
}

// String 返回调试用插件标识。
func (p *Plugin) String() string {
	return fmt.Sprintf("screenshot(%s)", PluginID)
}
