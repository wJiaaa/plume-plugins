// server.go 装配 com.plumeai.skin-studio 纯 Go 原生插件服务端，协调侧栏底槽、居中模态窗、
// skin_studio_theme AI 工具与 /skin 斜杠命令，并在任一入口变更外观后同步刷新全部已挂载表面。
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
	PluginVersion = "0.1.0"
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

	mu            sync.Mutex
	host          *pluginsdk.Host
	footerMounted bool
	footerSurfID  string
	footerRev     uint64
	modalMounted  bool
	modalSurfID   string
	modalRev      uint64
	modalUI       modalUIState
	lastState     pluginapi.AppearanceStateResponse
}

// New 构造并注册换肤工坊 v2.5 原生插件服务端。
func New(opts Options) (*Plugin, error) {
	p := &Plugin{
		lib: NewLibrary(opts.Clock),
	}
	srv := pluginsdk.New(pluginapi.Identity{
		ID:      PluginID,
		Version: PluginVersion,
		API:     pluginapi.VersionRange{Major: 2, MinMinor: 5, MaxMinor: 5},
	})
	if err := srv.OnUIMount(p.handleUIMount); err != nil {
		return nil, err
	}
	if err := srv.OnUIUnmount(p.handleUIUnmount); err != nil {
		return nil, err
	}
	if err := srv.OnUIAction(p.handleUIAction); err != nil {
		return nil, err
	}
	if err := srv.OnLocaleChanged(p.handleLocaleChanged); err != nil {
		return nil, err
	}
	if err := srv.Tool(ToolName, skinStudioToolSchema(), p.handleThemeTool); err != nil {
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
		p.modalUI.subKind = subNone
		p.modalUI.subError = ""
		p.mu.Unlock()
		return p.publishModal(ctx, h)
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
		p.modalMounted = false
		p.modalUI.subKind = subNone
		p.modalUI.subError = ""
	}
	return nil
}

func (p *Plugin) handleLocaleChanged(ctx context.Context, _ string, h *pluginsdk.Host) error {
	p.bindHost(h)
	p.refreshAllMounted(ctx, h)
	return nil
}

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

	case actID == actCloseStudio:
		p.mu.Lock()
		p.modalUI.subKind = subNone
		p.modalUI.subError = ""
		p.mu.Unlock()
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

	case actID == actResetSkin:
		st, err := h.Appearance().ClearOverride(ctx, pluginapi.AppearanceClearOverrideRequest{
			SurfaceID:    surfaceID,
			GestureToken: gesture,
		})
		if err != nil {
			p.notifyToast(ctx, h, err.Error(), "error")
			return err
		}
		p.setStateAndRefresh(ctx, h, st)
		p.notifyToast(ctx, h, msg.ToastReset, "success")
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

	case strings.HasPrefix(actID, actCopySkinPrefix):
		skinID := strings.TrimPrefix(actID, actCopySkinPrefix)
		target, ok := p.lib.FindByID(skinID)
		if !ok {
			return skin.ErrorFromCode(skin.ErrMissingSkin)
		}
		raw, err := json.MarshalIndent(target.ToSkin(), "", "  ")
		if err != nil {
			return err
		}
		if err := h.Clipboard().WriteText(ctx, string(raw)); err != nil {
			p.notifyToast(ctx, h, err.Error(), "error")
			return err
		}
		p.notifyToast(ctx, h, msg.ToastCopied, "success")
		return nil

	case strings.HasPrefix(actID, actAskDeletePrefix):
		skinID := strings.TrimPrefix(actID, actAskDeletePrefix)
		target, ok := p.lib.FindByID(skinID)
		if !ok || target.Builtin {
			return skin.ErrorFromCode(skin.ErrBuiltinSkin)
		}
		p.mu.Lock()
		p.modalUI.subKind = subConfirmDelete
		p.modalUI.subError = ""
		p.modalUI.deleteID = target.ID
		p.modalUI.deleteTitle = target.Name
		p.mu.Unlock()
		_ = p.publishModal(ctx, h)
		return nil

	case actID == actAIDesign:
		_ = h.HostAction(ctx, uischema.HostAction{
			Kind:         uischema.HostActionCloseModal,
			Target:       ModalSlotID,
			GestureToken: gesture,
		})
		_ = h.HostAction(ctx, uischema.HostAction{
			Kind:         uischema.HostActionDraftInSession,
			Payload:      map[string]any{"text": msg.AIDesignPrompt},
			GestureToken: gesture,
		})
		p.notifyToast(ctx, h, msg.ToastDrafted, "info")
		return nil

	case actID == actOpenSave || actID == actOpenSaveCard:
		p.mu.Lock()
		p.modalUI.subKind = subSaveCurrent
		p.modalUI.subError = ""
		p.mu.Unlock()
		_ = p.publishModal(ctx, h)
		return nil

	case actID == actOpenImport:
		p.mu.Lock()
		p.modalUI.subKind = subImportJSON
		p.modalUI.subError = ""
		p.mu.Unlock()
		_ = p.publishModal(ctx, h)
		return nil

	case actID == actSubDismiss:
		p.mu.Lock()
		p.modalUI.subKind = subNone
		p.modalUI.subError = ""
		p.mu.Unlock()
		_ = p.publishModal(ctx, h)
		return nil

	case actID == actSubConfirmSave:
		return p.handleConfirmSave(ctx, h, msg, decodeStringValue(ev.Values, fieldSaveName))

	case actID == actSubConfirmImport:
		return p.handleConfirmImport(ctx, h, msg, surfaceID, gesture, decodeStringValue(ev.Values, fieldImportJSON))

	case actID == actSubConfirmDelete:
		return p.handleConfirmDelete(ctx, h, msg, surfaceID, gesture)

	case actID == actPagePrev:
		p.mu.Lock()
		if p.modalUI.page > 0 {
			p.modalUI.page--
		}
		p.mu.Unlock()
		_ = p.publishModal(ctx, h)
		return nil

	case actID == actPageNext:
		p.mu.Lock()
		p.modalUI.page++
		p.mu.Unlock()
		_ = p.publishModal(ctx, h)
		return nil

	case actID == actBackdropUpload:
		return p.handleBackdropUpload(ctx, h, msg, surfaceID, gesture, ev.Values)

	case actID == actBackdropClear:
		st, err := h.Appearance().SetBackdrop(ctx, pluginapi.AppearanceBackdropRequest{
			Clear:        true,
			SurfaceID:    surfaceID,
			GestureToken: gesture,
		})
		if err != nil {
			p.notifyToast(ctx, h, err.Error(), "error")
			return err
		}
		p.setStateAndRefresh(ctx, h, st)
		p.notifyToast(ctx, h, msg.ToastBackdropCleared, "success")
		return nil

	case actID == actBackdropFit, actID == actBackdropStrength, actID == actBackdropEffect,
		actID == actBackdropOnNew, actID == actBackdropInChat:
		return p.handleBackdropOptionChange(ctx, h, surfaceID, gesture, actID, ev.Values)

	case actID == actGrainToggle:
		on := decodeBoolValue(ev.Values, actGrainToggle)
		grain := ""
		if on {
			grain = "grain"
		}
		st, err := h.Appearance().SetGrain(ctx, pluginapi.AppearanceGrainRequest{
			Grain:        grain,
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

func (p *Plugin) handleConfirmSave(ctx context.Context, h *pluginsdk.Host, msg Messages, name string) error {
	st, err := h.Appearance().State(ctx)
	if err != nil {
		return p.failSubDialog(ctx, h, err.Error())
	}
	if st.ActiveSkin == nil || st.Source == "none" || st.Source == "" {
		return p.failSubDialog(ctx, h, msg.ErrNoCurrent)
	}
	baseSkin, ok := p.lib.FindByID(st.ActiveSkin.ID)
	var candidate skin.Skin
	if ok {
		candidate = baseSkin.ToSkin()
		candidate.Name = strings.TrimSpace(name)
	} else {
		candidate = skinFromResolved(strings.TrimSpace(name), *st.ActiveSkin)
	}
	if _, err := p.lib.Add(ctx, h, candidate); err != nil {
		return p.failSubDialog(ctx, h, msg.ErrorText(err))
	}
	p.mu.Lock()
	p.lastState = st
	p.modalUI.subKind = subNone
	p.modalUI.subError = ""
	p.mu.Unlock()
	p.refreshAllMounted(ctx, h)
	p.notifyToast(ctx, h, msg.ToastSaved, "success")
	return nil
}

func (p *Plugin) handleConfirmImport(ctx context.Context, h *pluginsdk.Host, msg Messages, surfaceID, gesture, rawJSON string) error {
	parsed, err := skin.ParseSkinJSON(rawJSON)
	if err != nil {
		return p.failSubDialog(ctx, h, msg.ErrorText(err))
	}
	saved, err := p.lib.Add(ctx, h, parsed)
	if err != nil {
		return p.failSubDialog(ctx, h, msg.ErrorText(err))
	}
	st, err := h.Appearance().ApplyOverride(ctx, pluginapi.AppearanceOverrideRequest{
		Skin:         skin.ToAppearanceResolvedSkin(saved),
		SurfaceID:    surfaceID,
		GestureToken: gesture,
	})
	if err != nil {
		return p.failSubDialog(ctx, h, err.Error())
	}
	p.mu.Lock()
	p.lastState = st
	p.modalUI.subKind = subNone
	p.modalUI.subError = ""
	p.mu.Unlock()
	p.refreshAllMounted(ctx, h)
	p.notifyToast(ctx, h, msg.ToastImported, "success")
	return nil
}

func (p *Plugin) handleConfirmDelete(ctx context.Context, h *pluginsdk.Host, msg Messages, surfaceID, gesture string) error {
	p.mu.Lock()
	targetID := p.modalUI.deleteID
	p.modalUI.subKind = subNone
	p.modalUI.subError = ""
	p.modalUI.deleteID = ""
	p.modalUI.deleteTitle = ""
	p.mu.Unlock()

	if err := p.lib.Remove(ctx, h, targetID); err != nil {
		p.notifyToast(ctx, h, msg.ErrorText(err), "error")
		_ = p.publishModal(ctx, h)
		return err
	}
	st, err := h.Appearance().State(ctx)
	if err == nil && st.ActiveSkin != nil && st.ActiveSkin.ID == targetID {
		if cleared, cerr := h.Appearance().ClearOverride(ctx, pluginapi.AppearanceClearOverrideRequest{
			SurfaceID:    surfaceID,
			GestureToken: gesture,
		}); cerr == nil {
			st = cleared
		}
	}
	if err == nil {
		p.setStateAndRefresh(ctx, h, st)
	} else {
		p.refreshAllMounted(ctx, h)
	}
	p.notifyToast(ctx, h, msg.ToastDeleted, "success")
	return nil
}

func (p *Plugin) handleBackdropUpload(ctx context.Context, h *pluginsdk.Host, msg Messages, surfaceID, gesture string, values map[string]json.RawMessage) error {
	status := decodeStringValue(values, uischema.FileDropFieldStatus)
	if status == "canceled" {
		return nil
	}
	if status != "ok" {
		errText := decodeStringValue(values, uischema.FileDropFieldErrorMessage)
		if errText == "" {
			errText = "backdrop import failed"
		}
		p.notifyToast(ctx, h, errText, "error")
		return fmt.Errorf("%s", errText)
	}
	imageRef := decodeStringValue(values, uischema.FileDropFieldImageRef)
	if imageRef == "" {
		return fmt.Errorf("missing image_ref")
	}
	p.mu.Lock()
	prev := p.lastState.GlobalBackdrop
	p.mu.Unlock()

	cfg := pluginapi.AppearanceBackdropConfig{
		ImageRef: imageRef,
		Fit:      "cover",
		Opacity:  0.24,
		Filter:   "none",
	}
	if prev != nil {
		if prev.Fit != "" {
			cfg.Fit = prev.Fit
		}
		if prev.Opacity > 0 {
			cfg.Opacity = prev.Opacity
		}
		if prev.Filter != "" {
			cfg.Filter = prev.Filter
		}
		cfg.OnNewChat = prev.OnNewChat
		cfg.InChat = prev.InChat
	}
	st, err := h.Appearance().SetBackdrop(ctx, pluginapi.AppearanceBackdropRequest{
		Backdrop:     &cfg,
		SurfaceID:    surfaceID,
		GestureToken: gesture,
	})
	if err != nil {
		p.notifyToast(ctx, h, err.Error(), "error")
		return err
	}
	p.setStateAndRefresh(ctx, h, st)
	p.notifyToast(ctx, h, msg.ToastBackdropSet, "success")
	return nil
}

func (p *Plugin) handleBackdropOptionChange(ctx context.Context, h *pluginsdk.Host, surfaceID, gesture, actID string, values map[string]json.RawMessage) error {
	p.mu.Lock()
	prev := p.lastState.GlobalBackdrop
	p.mu.Unlock()
	if prev == nil || prev.ImageRef == "" {
		st, err := h.Appearance().State(ctx)
		if err != nil || st.GlobalBackdrop == nil || st.GlobalBackdrop.ImageRef == "" {
			return nil
		}
		prev = st.GlobalBackdrop
	}
	cfg := *prev
	switch actID {
	case actBackdropFit:
		if v := decodeStringValue(values, actBackdropFit); v == "cover" || v == "tile" {
			cfg.Fit = v
		}
	case actBackdropStrength:
		if v, ok := strengthValueForOptionID(decodeStringValue(values, actBackdropStrength)); ok {
			cfg.Opacity = v
		}
	case actBackdropEffect:
		if v := decodeStringValue(values, actBackdropEffect); v != "" {
			cfg.Filter = v
		}
	case actBackdropOnNew:
		v := decodeBoolValue(values, actBackdropOnNew)
		cfg.OnNewChat = &v
	case actBackdropInChat:
		v := decodeBoolValue(values, actBackdropInChat)
		cfg.InChat = &v
	}
	st, err := h.Appearance().SetBackdrop(ctx, pluginapi.AppearanceBackdropRequest{
		Backdrop:     &cfg,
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

func (p *Plugin) failSubDialog(ctx context.Context, h *pluginsdk.Host, errText string) error {
	p.mu.Lock()
	p.modalUI.subError = errText
	p.mu.Unlock()
	_ = p.publishModal(ctx, h)
	return fmt.Errorf("%s", errText)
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
		_ = p.publishModal(ctx, h)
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

func (p *Plugin) publishModal(ctx context.Context, h *pluginsdk.Host) error {
	p.mu.Lock()
	p.modalRev++
	rev := p.modalRev
	surfID := p.modalSurfID
	st := p.lastState
	uiSt := p.modalUI
	p.mu.Unlock()
	if surfID == "" {
		surfID = "ext:" + PluginID + ":" + ModalSlotID
	}
	doc := BuildModalDocument(MessagesFor(h.Locale()), st, p.lib.All(), uiSt)
	return h.PublishDocumentForSurface(ctx, surfID, ModalSlotID, rev, doc)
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

func decodeBoolValue(values map[string]json.RawMessage, key string) bool {
	raw, ok := values[key]
	if !ok || len(raw) == 0 {
		return false
	}
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		return b
	}
	return false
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
