// server.go 装配 com.plumeai.skin-studio 纯 Go 原生插件服务端，协调声明式侧栏底槽、
// 原生 TSX 居中模态窗（ui.rpc + ui.publish）、skin_studio_theme AI 工具与 /skin 斜杠命令。
package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.skin-studio/internal/skin"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	// PluginID 是换肤工坊外部插件的反向域名唯一标识。
	PluginID = "com.plumeai.skin-studio"
	// PluginVersion 是本插件的语义版本，必须与 manifest.json 严格一致。
	PluginVersion = "0.3.1"
	// ToolName 是暴露给 Agent 的换肤工具名。
	ToolName = "skin_studio_theme"
	// CommandName 是注册的斜杠命令名（/skin）。
	CommandName = "skin"
)

// Options 配置换肤工坊插件运行实例（支持单测注入确定性时钟）。
type Options struct {
	Clock func() time.Time
}

// Plugin 封装换肤工坊插件的全部运行时状态与协议处理器。
type Plugin struct {
	server *pluginsdk.Server
	lib    *Library
	scenes *Scenes

	mu            sync.Mutex
	host          *pluginsdk.Host
	footerMounted bool
	footerSurfID  string
	footerRev     uint64
	modalMounted  bool
	modalSurfID   string
	modalMountSeq uint64
	lastState     pluginapi.AppearanceStateResponse
}

// New 构造并注册换肤工坊 v2.15 原生插件服务端。
func New(opts Options) (*Plugin, error) {
	p := &Plugin{
		lib:    NewLibrary(opts.Clock),
		scenes: newScenes(opts.Clock),
	}
	srv := pluginsdk.New(pluginapi.Identity{
		ID:      PluginID,
		Version: PluginVersion,
		API:     pluginapi.V2_15Range,
	})
	if err := srv.OnStarted(func(ctx context.Context, h *pluginsdk.Host) { p.scenes.run(ctx, h, sceneRecheckEvery) }); err != nil {
		return nil, err
	}
	if err := srv.OnUIMount(p.handleUIMount); err != nil {
		return nil, err
	}
	if err := srv.OnUIUnmount(p.handleUIUnmount); err != nil {
		return nil, err
	}
	if err := srv.OnUIAction(p.handleUIAction); err != nil {
		return nil, err
	}
	if err := srv.OnUIRPC(p.handleUIRPC); err != nil {
		return nil, err
	}
	if err := srv.OnLocaleChanged(p.handleLocaleChanged); err != nil {
		return nil, err
	}
	if err := srv.Tool(ToolName, skinStudioToolSchema(), p.handleThemeTool); err != nil {
		return nil, err
	}
	if err := srv.Tool(SceneToolName, sceneToolSchema(), p.handleSceneTool); err != nil {
		return nil, err
	}
	if err := srv.OnCommand(CommandName, p.handleSkinCommand); err != nil {
		return nil, err
	}
	p.server = srv
	return p, nil
}

// Server 返回底层 pluginsdk.Server。
func (p *Plugin) Server() *pluginsdk.Server { return p.server }

// Library 返回内部皮肤库实例（供单测核验）。
func (p *Plugin) Library() *Library { return p.lib }

// Close 释放插件资源（幂等）。
func (p *Plugin) Close() {}

func (p *Plugin) handleUIMount(ctx context.Context, req pluginapi.UIMountRequest, h *pluginsdk.Host) error {
	p.bindHost(h)
	p.scenes.ensureLoaded(ctx, h)
	if req.Kind == pluginapi.UISlotHomeBackdrop {
		return p.scenes.mount(ctx, h, req.SurfaceID)
	}
	p.lib.EnsureLoaded(ctx, h)
	st, err := h.Appearance().State(ctx)
	if err == nil {
		p.mu.Lock()
		p.lastState = st
		p.mu.Unlock()
	}

	isFooter := req.Kind == pluginapi.UISlotSidebarFooter || req.SlotID == FooterSlotID || strings.HasSuffix(req.SurfaceID, ":"+FooterSlotID)
	isModal := req.Kind == pluginapi.UISlotModal || req.SlotID == ModalSlotID || strings.HasSuffix(req.SurfaceID, ":"+ModalSlotID)

	if isFooter {
		p.mu.Lock()
		p.footerMounted = true
		p.footerSurfID = req.SurfaceID
		p.mu.Unlock()
		return p.publishFooter(ctx, h)
	}
	if isModal {
		p.mu.Lock()
		p.modalMounted = true
		p.modalSurfID = req.SurfaceID
		p.modalMountSeq = req.MountSeq
		p.mu.Unlock()
		return p.publishModalEvent(ctx, h)
	}
	return nil
}

func (p *Plugin) handleUIUnmount(_ context.Context, body pluginapi.UIUnmountBody, _ *pluginsdk.Host) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if body.SurfaceID == p.footerSurfID || strings.HasSuffix(body.SurfaceID, ":"+FooterSlotID) {
		p.footerMounted = false
	}
	if body.SurfaceID == p.modalSurfID || strings.HasSuffix(body.SurfaceID, ":"+ModalSlotID) {
		if body.MountSeq == 0 || p.modalMountSeq == 0 || body.MountSeq == p.modalMountSeq {
			p.modalMounted = false
			p.modalMountSeq = 0
		}
	}
	return nil
}

func (p *Plugin) handleLocaleChanged(ctx context.Context, _ string, h *pluginsdk.Host) error {
	p.bindHost(h)
	p.refreshAllMounted(ctx, h)
	return nil
}

// handleUIAction 处理声明式侧栏底槽（sidebar_footer_item）交互事件；居中模态窗全部经由 ui_rpc.go 的 OnUIRPC 通信。
func (p *Plugin) handleUIAction(ctx context.Context, req pluginapi.UIActionRequest, h *pluginsdk.Host) error {
	p.bindHost(h)
	p.lib.EnsureLoaded(ctx, h)
	msg := MessagesFor(h.Locale())

	actID := strings.TrimSpace(req.ActionID)
	var ev uischema.ActionEvent
	if len(req.Payload) > 0 {
		if decoded, err := pluginsdk.DecodeUIActionEvent(req); err == nil {
			ev = decoded
			if strings.TrimSpace(ev.ActionID) != "" {
				actID = strings.TrimSpace(ev.ActionID)
			}
		}
	}
	surfaceID := strings.TrimSpace(req.SurfaceID)
	gesture := strings.TrimSpace(ev.GestureToken)

	switch {
	case actID == actOpenStudio:
		_ = h.HostAction(ctx, uischema.HostAction{
			Kind:         uischema.HostActionOpenModal,
			Target:       ModalSlotID,
			GestureToken: gesture,
		})
		return nil

	case actID == actSystemTheme:
		val := decodeStringValue(ev.Values, actSystemTheme)
		if val == "" {
			return nil
		}
		st, err := h.Appearance().SetSystemTheme(ctx, pluginapi.AppearanceSystemThemeRequest{
			ThemeSource:  val,
			SurfaceID:    surfaceID,
			GestureToken: gesture,
		})
		if err != nil {
			p.notifyToast(ctx, h, err.Error(), "error")
			return err
		}
		p.setStateAndRefresh(ctx, h, st)
		return nil

	case strings.HasPrefix(actID, actApplySkinPrefix):
		skinID := strings.TrimPrefix(actID, actApplySkinPrefix)
		target, ok := p.lib.FindByID(skinID)
		if !ok {
			p.notifyToast(ctx, h, msg.ErrMissingSkin, "error")
			return skin.ErrorFromCode(skin.ErrMissingSkin)
		}
		st, err := h.Appearance().ApplyOverride(ctx, pluginapi.AppearanceOverrideRequest{
			Skin:         skin.ToAppearanceResolvedSkin(target),
			SurfaceID:    surfaceID,
			GestureToken: gesture,
		})
		if err != nil {
			p.notifyToast(ctx, h, err.Error(), "error")
			return err
		}
		p.setStateAndRefresh(ctx, h, st)
		return nil

	case strings.HasPrefix(actID, actStaticSkinPrefix):
		staticKey := strings.TrimPrefix(actID, actStaticSkinPrefix)
		staticID := p.resolveStaticSkinID(staticKey)
		if staticID == "" {
			return skin.ErrorFromCode(skin.ErrMissingSkin)
		}
		st, err := h.Appearance().SelectStaticSkin(ctx, pluginapi.AppearanceSelectStaticSkinRequest{
			SkinID:       staticID,
			SurfaceID:    surfaceID,
			GestureToken: gesture,
		})
		if err != nil {
			p.notifyToast(ctx, h, err.Error(), "error")
			return err
		}
		p.setStateAndRefresh(ctx, h, st)
		return nil
	}

	return nil
}

func (p *Plugin) handleSkinCommand(ctx context.Context, req pluginapi.CommandExecRequest, h *pluginsdk.Host) (pluginapi.CommandExecResponse, error) {
	p.bindHost(h)
	p.lib.EnsureLoaded(ctx, h)
	msg := MessagesFor(h.Locale())
	arg := strings.TrimSpace(req.Args)

	if arg == "" {
		_ = h.HostAction(ctx, uischema.HostAction{
			Kind:   uischema.HostActionOpenModal,
			Target: ModalSlotID,
		})
		return pluginapi.CommandExecResponse{Handled: true, Output: msg.CmdOpened}, nil
	}
	if strings.EqualFold(arg, "reset") {
		st, err := h.Appearance().ClearOverride(ctx, pluginapi.AppearanceClearOverrideRequest{})
		if err != nil {
			return pluginapi.CommandExecResponse{Handled: true, Output: err.Error()}, nil
		}
		p.setStateAndRefresh(ctx, h, st)
		return pluginapi.CommandExecResponse{Handled: true, Output: msg.CmdReset}, nil
	}
	if target, ok := p.lib.FindByID(arg); ok {
		st, err := h.Appearance().ApplyOverride(ctx, pluginapi.AppearanceOverrideRequest{
			Skin: skin.ToAppearanceResolvedSkin(target),
		})
		if err != nil {
			return pluginapi.CommandExecResponse{Handled: true, Output: err.Error()}, nil
		}
		p.setStateAndRefresh(ctx, h, st)
		return pluginapi.CommandExecResponse{
			Handled: true,
			Output:  fmt.Sprintf(msg.CmdSwitchedFmt, msg.PresetDisplayName(target)),
		}, nil
	}
	return pluginapi.CommandExecResponse{
		Handled: true,
		Output:  fmt.Sprintf(msg.CmdUnknownFmt, arg),
	}, nil
}

func (p *Plugin) resolveStaticSkinID(key string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, s := range p.lastState.StaticSkins {
		if safeStaticKey(s.ID) == key || s.ID == key {
			return s.ID
		}
	}
	return ""
}

func (p *Plugin) bindHost(h *pluginsdk.Host) {
	if h == nil {
		return
	}
	p.mu.Lock()
	p.host = h
	p.mu.Unlock()
}

func (p *Plugin) setStateAndRefresh(ctx context.Context, h *pluginsdk.Host, st pluginapi.AppearanceStateResponse) {
	p.mu.Lock()
	p.lastState = st
	p.mu.Unlock()
	p.refreshAllMounted(ctx, h)
}

func (p *Plugin) refreshAllMounted(ctx context.Context, h *pluginsdk.Host) {
	if h == nil {
		return
	}
	p.mu.Lock()
	fMounted := p.footerMounted
	mMounted := p.modalMounted
	p.mu.Unlock()
	if fMounted {
		_ = p.publishFooter(ctx, h)
	}
	if mMounted {
		_ = p.publishModalEvent(ctx, h)
	}
}

func (p *Plugin) publishFooter(ctx context.Context, h *pluginsdk.Host) error {
	p.mu.Lock()
	p.footerRev++
	rev := p.footerRev
	surfID := p.footerSurfID
	st := p.lastState
	p.mu.Unlock()
	if surfID == "" {
		surfID = "ext:" + PluginID + ":" + FooterSlotID
	}
	doc := BuildFooterDocument(MessagesFor(h.Locale()), st, p.lib.All())
	return h.PublishDocumentForSurface(ctx, surfID, FooterSlotID, rev, doc)
}

func (p *Plugin) notifyToast(ctx context.Context, h *pluginsdk.Host, title, level string) {
	if h == nil || strings.TrimSpace(title) == "" {
		return
	}
	_ = h.HostAction(ctx, uischema.HostAction{
		Kind: uischema.HostActionNotify,
		Payload: map[string]any{
			"title": title,
			"type":  level,
		},
	})
}

func decodeStringValue(values map[string]json.RawMessage, key string) string {
	raw, ok := values[key]
	if !ok || len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return ""
}

func skinFromResolved(name string, r pluginapi.AppearanceResolvedSkin) skin.Skin {
	pick := func(keys ...string) string {
		for _, k := range keys {
			if v := strings.TrimSpace(r.Colors[k]); len(v) == 7 && v[0] == '#' {
				return strings.ToUpper(v)
			}
		}
		return "#191919"
	}
	out := skin.Skin{
		Name: name,
		Base: r.Base,
		Colors: skin.SkinColors{
			BgRoot:        pick("root", "shell"),
			BgMain:        pick("shell", "root"),
			BgSidebar:     pick("sidebar", "card", "root"),
			BgElevated:    pick("card", "float", "shell"),
			BgHover:       pick("card-hover", "elevated", "card"),
			BgActive:      pick("elevated", "card", "sidebar"),
			TextPrimary:   pick("ink"),
			TextSecondary: pick("ink-muted", "ink"),
			TextTertiary:  pick("ink-faint", "ink-muted"),
			Accent:        pick("accent"),
			AccentDim:     pick("accent-dim", "card"),
			Border:        pick("line", "line-soft"),
		},
	}
	if r.BackdropFrom != "" && r.BackdropTo != "" {
		out.Backdrop = &skin.Backdrop{From: r.BackdropFrom, To: r.BackdropTo}
	}
	return out
}
