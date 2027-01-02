// ui_rpc.go 实现换肤工坊原生 TSX 模态窗的双向 ui.rpc 接口、连续壁纸透明度调节与 studio.updated 实时推送快照。
package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.skin-studio/internal/scene"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.skin-studio/internal/skin"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	// StudioUpdatedEvent 是插件后端通过 ui.publish 推送给 TSX 模态窗的状态同步事件名。
	StudioUpdatedEvent = "studio.updated"

	minBackdropOpacity = 0.05
	maxBackdropOpacity = 0.65
)

// StudioBackdropState 描述向 TSX 模态窗暴露的全局壁纸配置快照（仅含不透明 ImageRef，不含本地路径）。
type StudioBackdropState struct {
	ImageRef  string  `json:"imageRef"`
	Fit       string  `json:"fit"`
	Opacity   float64 `json:"opacity"`
	Filter    string  `json:"filter"`
	OnNewChat bool    `json:"onNewChat"`
	InChat    bool    `json:"inChat"`
}

// StudioSkinCard 描述单套内置或自定义工坊皮肤的完整预览数据。
type StudioSkinCard struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Builtin      bool            `json:"builtin"`
	Base         string          `json:"base"`
	Active       bool            `json:"active"`
	Colors       skin.SkinColors `json:"colors"`
	BackdropFrom string          `json:"backdropFrom,omitempty"`
	BackdropTo   string          `json:"backdropTo,omitempty"`
	HasMarkdown  bool            `json:"hasMarkdown,omitempty"`
}

// StudioStaticSkinCard 描述外部只读静态皮肤插件的色卡预览摘要。
type StudioStaticSkinCard struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	PluginID     string `json:"pluginId"`
	Base         string `json:"base"`
	Active       bool   `json:"active"`
	Bg           string `json:"bg"`
	Sidebar      string `json:"sidebar"`
	Card         string `json:"card"`
	Accent       string `json:"accent"`
	Ink          string `json:"ink"`
	InkMuted     string `json:"inkMuted"`
	Border       string `json:"border"`
	BackdropFrom string `json:"backdropFrom,omitempty"`
	BackdropTo   string `json:"backdropTo,omitempty"`
}

// StudioSnapshot 是换肤工坊 TSX 模态窗的完整只读状态投影。
type StudioSnapshot struct {
	Locale          string                 `json:"locale"`
	ThemeSource     string                 `json:"themeSource"`
	ResolvedDark    bool                   `json:"resolvedDark"`
	Source          string                 `json:"source"`
	ActiveID        string                 `json:"activeId"`
	HasActiveSkin   bool                   `json:"hasActiveSkin"`
	SkinHasBackdrop bool                   `json:"skinHasBackdrop"`
	Grain           bool                   `json:"grain"`
	Backdrop        *StudioBackdropState   `json:"backdrop"`
	Skins           []StudioSkinCard       `json:"skins"`
	StaticSkins     []StudioStaticSkinCard `json:"staticSkins"`
	Scenes          []StudioSceneCard      `json:"scenes"`
}

type gestureArgsBase struct {
	SurfaceID    string `json:"surfaceId"`
	GestureToken string `json:"gestureToken"`
}

type setSystemThemeArgs struct {
	gestureArgsBase
	ThemeSource string `json:"themeSource"`
}

type skinIDArgs struct {
	gestureArgsBase
	ID string `json:"id"`
}

type saveCurrentArgs struct {
	Name string `json:"name"`
}

type importJSONArgs struct {
	gestureArgsBase
	RawJSON string `json:"rawJson"`
}

type setBackdropArgs struct {
	gestureArgsBase
	Clear     bool     `json:"clear"`
	ImageRef  string   `json:"imageRef"`
	Fit       string   `json:"fit"`
	Opacity   *float64 `json:"opacity"`
	Filter    string   `json:"filter"`
	OnNewChat *bool    `json:"onNewChat"`
	InChat    *bool    `json:"inChat"`
}

type setGrainArgs struct {
	gestureArgsBase
	Enabled bool `json:"enabled"`
}

// BuildStudioSnapshot 将宿主外观状态与插件皮肤库组装为 TSX 模态窗消费的完整快照（无 36 卡分页上限）。
func BuildStudioSnapshot(locale string, st pluginapi.AppearanceStateResponse, library []skin.StudioSkin) StudioSnapshot {
	msg := MessagesFor(locale)
	activeID := activeSkinIDFromState(st)
	hasActive := st.ActiveSkin != nil && st.Source != "none" && st.Source != ""
	skinHasBG := st.ActiveSkin != nil && st.ActiveSkin.Background != nil &&
		(st.ActiveSkin.Background.ImageRef != "" || st.ActiveSkin.Background.AssetPath != "")

	var bgSnap *StudioBackdropState
	if st.GlobalBackdrop != nil && strings.TrimSpace(st.GlobalBackdrop.ImageRef) != "" {
		bg := st.GlobalBackdrop
		fit := bg.Fit
		if fit != "tile" {
			fit = "cover"
		}
		filter := strings.TrimSpace(bg.Filter)
		if filter == "" {
			filter = "none"
		}
		onNew := true
		if bg.OnNewChat != nil {
			onNew = *bg.OnNewChat
		}
		inChat := true
		if bg.InChat != nil {
			inChat = *bg.InChat
		}
		opacity := clampBackdropOpacity(bg.Opacity)
		bgSnap = &StudioBackdropState{
			ImageRef:  bg.ImageRef,
			Fit:       fit,
			Opacity:   opacity,
			Filter:    filter,
			OnNewChat: onNew,
			InChat:    inChat,
		}
	}

	skins := make([]StudioSkinCard, 0, len(library))
	for _, s := range library {
		card := StudioSkinCard{
			ID:          s.ID,
			Name:        msg.PresetDisplayName(s),
			Builtin:     s.Builtin,
			Base:        s.Base,
			Active:      activeID != "" && activeID == s.ID,
			Colors:      s.Colors,
			HasMarkdown: s.Markdown != nil,
		}
		if s.Backdrop != nil {
			card.BackdropFrom = s.Backdrop.From
			card.BackdropTo = s.Backdrop.To
		}
		skins = append(skins, card)
	}

	statics := make([]StudioStaticSkinCard, 0, len(st.StaticSkins))
	for _, ext := range st.StaticSkins {
		sw := skin.StaticSkinSwatchPreview(ext)
		bg := "#191919"
		sidebar := "#222222"
		accent := "#4B7CF5"
		inkMuted := "#9CA3AF"
		if sw != nil {
			if sw.Bg != "" {
				bg = sw.Bg
			}
			if sw.Sidebar != "" {
				sidebar = sw.Sidebar
			}
			if sw.Accent != "" {
				accent = sw.Accent
			}
			if sw.InkMuted != "" {
				inkMuted = sw.InkMuted
			}
		}
		cardCol := firstColorOr(ext.Colors["card"], ext.Colors["elevated"], sidebar)
		inkCol := firstColorOr(ext.Colors["ink"], inkMuted, "#F3F4F6")
		borderCol := firstColorOr(ext.Colors["line"], ext.Colors["line-soft"], "#333333")
		statics = append(statics, StudioStaticSkinCard{
			ID:           ext.ID,
			Name:         ext.Name,
			PluginID:     ext.PluginID,
			Base:         ext.Base,
			Active:       activeID != "" && activeID == ext.ID,
			Bg:           bg,
			Sidebar:      sidebar,
			Card:         cardCol,
			Accent:       accent,
			Ink:          inkCol,
			InkMuted:     inkMuted,
			Border:       borderCol,
			BackdropFrom: ext.BackdropFrom,
			BackdropTo:   ext.BackdropTo,
		})
	}

	themeSrc := strings.TrimSpace(st.ThemeSource)
	if themeSrc == "" {
		themeSrc = "system"
	}
	return StudioSnapshot{
		Locale:          locale,
		ThemeSource:     themeSrc,
		ResolvedDark:    st.ResolvedDark,
		Source:          st.Source,
		ActiveID:        activeID,
		HasActiveSkin:   hasActive,
		SkinHasBackdrop: skinHasBG,
		Grain:           strings.TrimSpace(st.Grain) != "",
		Backdrop:        bgSnap,
		Skins:           skins,
		StaticSkins:     statics,
	}
}

func (p *Plugin) handleUIRPC(ctx context.Context, req pluginapi.UIRPCRequest, h *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	p.bindHost(h)
	p.lib.EnsureLoaded(ctx, h)
	p.scenes.ensureLoaded(ctx, h)
	msg := MessagesFor(h.Locale())

	switch method := strings.TrimSpace(req.Method); method {
	case "studio.setScene", "studio.deleteScene", "studio.copyScene":
		return p.handleSceneRPC(ctx, method, req, h)

	case "studio.state":
		st, err := h.Appearance().State(ctx)
		if err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		p.mu.Lock()
		p.lastState = st
		p.mu.Unlock()
		return p.marshalSnapshotResponse(h.Locale(), st)

	case "studio.setSystemTheme":
		var args setSystemThemeArgs
		if err := decodeRPCArgs(req.Args, &args); err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		src := strings.TrimSpace(args.ThemeSource)
		if src != "system" && src != "light" && src != "dark" {
			return pluginapi.UIRPCResponse{}, fmt.Errorf("invalid themeSource %q", src)
		}
		st, err := h.Appearance().SetSystemTheme(ctx, pluginapi.AppearanceSystemThemeRequest{
			ThemeSource:  src,
			SurfaceID:    firstNonEmptyStr(args.SurfaceID, req.SurfaceID),
			GestureToken: strings.TrimSpace(args.GestureToken),
		})
		if err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		p.setStateAndRefresh(ctx, h, st)
		return p.marshalSnapshotResponse(h.Locale(), st)

	case "studio.applySkin":
		var args skinIDArgs
		if err := decodeRPCArgs(req.Args, &args); err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		target, ok := p.lib.FindByID(strings.TrimSpace(args.ID))
		if !ok {
			return pluginapi.UIRPCResponse{}, fmt.Errorf("%s", msg.ErrMissingSkin)
		}
		st, err := h.Appearance().ApplyOverride(ctx, pluginapi.AppearanceOverrideRequest{
			Skin:         skin.ToAppearanceResolvedSkin(target),
			SurfaceID:    firstNonEmptyStr(args.SurfaceID, req.SurfaceID),
			GestureToken: strings.TrimSpace(args.GestureToken),
		})
		if err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		p.setStateAndRefresh(ctx, h, st)
		return p.marshalSnapshotResponse(h.Locale(), st)

	case "studio.selectStaticSkin":
		var args skinIDArgs
		if err := decodeRPCArgs(req.Args, &args); err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		staticID := strings.TrimSpace(args.ID)
		if resolved := p.resolveStaticSkinID(staticID); resolved != "" {
			staticID = resolved
		}
		if staticID == "" {
			return pluginapi.UIRPCResponse{}, fmt.Errorf("%s", msg.ErrMissingSkin)
		}
		st, err := h.Appearance().SelectStaticSkin(ctx, pluginapi.AppearanceSelectStaticSkinRequest{
			SkinID:       staticID,
			SurfaceID:    firstNonEmptyStr(args.SurfaceID, req.SurfaceID),
			GestureToken: strings.TrimSpace(args.GestureToken),
		})
		if err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		p.setStateAndRefresh(ctx, h, st)
		return p.marshalSnapshotResponse(h.Locale(), st)

	case "studio.resetSkin":
		var args gestureArgsBase
		if err := decodeRPCArgs(req.Args, &args); err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		st, err := h.Appearance().ClearOverride(ctx, pluginapi.AppearanceClearOverrideRequest{
			SurfaceID:    firstNonEmptyStr(args.SurfaceID, req.SurfaceID),
			GestureToken: strings.TrimSpace(args.GestureToken),
		})
		if err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		p.setStateAndRefresh(ctx, h, st)
		p.notifyToast(ctx, h, msg.ToastReset, "success")
		return p.marshalSnapshotResponse(h.Locale(), st)

	case "studio.copySkin":
		var args skinIDArgs
		if err := decodeRPCArgs(req.Args, &args); err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		target, ok := p.lib.FindByID(strings.TrimSpace(args.ID))
		if !ok {
			return pluginapi.UIRPCResponse{}, fmt.Errorf("%s", msg.ErrMissingSkin)
		}
		raw, err := json.MarshalIndent(target.ToSkin(), "", "  ")
		if err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		if err := h.Clipboard().WriteText(ctx, string(raw)); err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		p.notifyToast(ctx, h, msg.ToastCopied, "success")
		resRaw, err := json.Marshal(map[string]any{"ok": true, "json": string(raw)})
		return pluginapi.UIRPCResponse{Result: resRaw}, err

	case "studio.saveCurrent":
		var args saveCurrentArgs
		if err := decodeRPCArgs(req.Args, &args); err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		st, err := h.Appearance().State(ctx)
		if err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		if st.ActiveSkin == nil || st.Source == "none" || st.Source == "" {
			return pluginapi.UIRPCResponse{}, fmt.Errorf("%s", msg.ErrNoCurrent)
		}
		var candidate skin.Skin
		if baseSkin, ok := p.lib.FindByID(st.ActiveSkin.ID); ok {
			candidate = baseSkin.ToSkin()
			candidate.Name = strings.TrimSpace(args.Name)
		} else {
			candidate = skinFromResolved(strings.TrimSpace(args.Name), *st.ActiveSkin)
		}
		if _, err := p.lib.Add(ctx, h, candidate); err != nil {
			return pluginapi.UIRPCResponse{}, fmt.Errorf("%s", msg.ErrorText(err))
		}
		p.setStateAndRefresh(ctx, h, st)
		p.notifyToast(ctx, h, msg.ToastSaved, "success")
		return p.marshalSnapshotResponse(h.Locale(), st)

	case "studio.importJson":
		var args importJSONArgs
		if err := decodeRPCArgs(req.Args, &args); err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		if scene.LooksLikeScene(args.RawJSON) {
			parsed, err := scene.Parse(args.RawJSON)
			if err == nil {
				_, err = p.scenes.add(ctx, h, parsed)
			}
			if err != nil {
				return pluginapi.UIRPCResponse{}, fmt.Errorf("%s", msg.SceneErrorText(err))
			}
			p.notifyToast(ctx, h, msg.ToastImported, "success")
			return p.currentSnapshotResponse(h)
		}
		parsed, err := skin.ParseSkinJSON(args.RawJSON)
		if err != nil {
			return pluginapi.UIRPCResponse{}, fmt.Errorf("%s", msg.ErrorText(err))
		}
		saved, err := p.lib.Add(ctx, h, parsed)
		if err != nil {
			return pluginapi.UIRPCResponse{}, fmt.Errorf("%s", msg.ErrorText(err))
		}
		st, err := h.Appearance().ApplyOverride(ctx, pluginapi.AppearanceOverrideRequest{
			Skin:         skin.ToAppearanceResolvedSkin(saved),
			SurfaceID:    firstNonEmptyStr(args.SurfaceID, req.SurfaceID),
			GestureToken: strings.TrimSpace(args.GestureToken),
		})
		if err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		p.setStateAndRefresh(ctx, h, st)
		p.notifyToast(ctx, h, msg.ToastImported, "success")
		return p.marshalSnapshotResponse(h.Locale(), st)

	case "studio.deleteSkin":
		var args skinIDArgs
		if err := decodeRPCArgs(req.Args, &args); err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		targetID := strings.TrimSpace(args.ID)
		if err := p.lib.Remove(ctx, h, targetID); err != nil {
			return pluginapi.UIRPCResponse{}, fmt.Errorf("%s", msg.ErrorText(err))
		}
		st, err := h.Appearance().State(ctx)
		if err == nil && st.ActiveSkin != nil && st.ActiveSkin.ID == targetID {
			if cleared, cerr := h.Appearance().ClearOverride(ctx, pluginapi.AppearanceClearOverrideRequest{
				SurfaceID:    firstNonEmptyStr(args.SurfaceID, req.SurfaceID),
				GestureToken: strings.TrimSpace(args.GestureToken),
			}); cerr == nil {
				st = cleared
			}
		}
		if err != nil {
			p.refreshAllMounted(ctx, h)
			return pluginapi.UIRPCResponse{}, err
		}
		p.setStateAndRefresh(ctx, h, st)
		p.notifyToast(ctx, h, msg.ToastDeleted, "success")
		return p.marshalSnapshotResponse(h.Locale(), st)

	case "studio.aiDesign":
		var args gestureArgsBase
		if err := decodeRPCArgs(req.Args, &args); err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		gesture := strings.TrimSpace(args.GestureToken)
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
		return pluginapi.UIRPCResponse{Result: json.RawMessage(`{"ok":true}`)}, nil

	case "studio.setBackdrop":
		return p.handleRPCSetBackdrop(ctx, req, h, msg)

	case "studio.setGrain":
		var args setGrainArgs
		if err := decodeRPCArgs(req.Args, &args); err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		grain := ""
		if args.Enabled {
			grain = "grain"
		}
		st, err := h.Appearance().SetGrain(ctx, pluginapi.AppearanceGrainRequest{
			Grain:        grain,
			SurfaceID:    firstNonEmptyStr(args.SurfaceID, req.SurfaceID),
			GestureToken: strings.TrimSpace(args.GestureToken),
		})
		if err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		p.setStateAndRefresh(ctx, h, st)
		return p.marshalSnapshotResponse(h.Locale(), st)

	default:
		return pluginapi.UIRPCResponse{}, fmt.Errorf("unknown studio rpc method %q", req.Method)
	}
}

func (p *Plugin) handleRPCSetBackdrop(ctx context.Context, req pluginapi.UIRPCRequest, h *pluginsdk.Host, msg Messages) (pluginapi.UIRPCResponse, error) {
	var args setBackdropArgs
	if err := decodeRPCArgs(req.Args, &args); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	surfID := firstNonEmptyStr(args.SurfaceID, req.SurfaceID)
	gesture := strings.TrimSpace(args.GestureToken)

	if args.Clear {
		st, err := h.Appearance().SetBackdrop(ctx, pluginapi.AppearanceBackdropRequest{
			Clear:        true,
			SurfaceID:    surfID,
			GestureToken: gesture,
		})
		if err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		p.setStateAndRefresh(ctx, h, st)
		p.notifyToast(ctx, h, msg.ToastBackdropCleared, "success")
		return p.marshalSnapshotResponse(h.Locale(), st)
	}

	p.mu.Lock()
	prev := p.lastState.GlobalBackdrop
	p.mu.Unlock()
	if (prev == nil || prev.ImageRef == "") && strings.TrimSpace(args.ImageRef) == "" {
		if st, err := h.Appearance().State(ctx); err == nil {
			prev = st.GlobalBackdrop
		}
	}

	cfg := pluginapi.AppearanceBackdropConfig{
		Fit:     "cover",
		Opacity: 0.24,
		Filter:  "none",
	}
	if prev != nil {
		cfg = *prev
	}
	imageChanged := false
	if nextRef := strings.TrimSpace(args.ImageRef); nextRef != "" {
		imageChanged = cfg.ImageRef != nextRef
		cfg.ImageRef = nextRef
	}
	if strings.TrimSpace(cfg.ImageRef) == "" {
		return pluginapi.UIRPCResponse{}, fmt.Errorf("missing backdrop imageRef")
	}
	if fit := strings.TrimSpace(args.Fit); fit == "cover" || fit == "tile" {
		cfg.Fit = fit
	}
	if args.Opacity != nil {
		cfg.Opacity = clampBackdropOpacity(*args.Opacity)
	} else {
		cfg.Opacity = clampBackdropOpacity(cfg.Opacity)
	}
	if flt := strings.TrimSpace(args.Filter); flt != "" {
		cfg.Filter = flt
	}
	if args.OnNewChat != nil {
		v := *args.OnNewChat
		cfg.OnNewChat = &v
	}
	if args.InChat != nil {
		v := *args.InChat
		cfg.InChat = &v
	}

	st, err := h.Appearance().SetBackdrop(ctx, pluginapi.AppearanceBackdropRequest{
		Backdrop:     &cfg,
		SurfaceID:    surfID,
		GestureToken: gesture,
	})
	if err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	p.setStateAndRefresh(ctx, h, st)
	if imageChanged {
		p.notifyToast(ctx, h, msg.ToastBackdropSet, "success")
	}
	return p.marshalSnapshotResponse(h.Locale(), st)
}

func (p *Plugin) marshalSnapshotResponse(locale string, st pluginapi.AppearanceStateResponse) (pluginapi.UIRPCResponse, error) {
	raw, err := p.marshalSnapshot(locale, st)
	if err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	return pluginapi.UIRPCResponse{Result: raw}, nil
}

func (p *Plugin) publishModalEvent(ctx context.Context, h *pluginsdk.Host) error {
	p.mu.Lock()
	surfID := p.modalSurfID
	mountSeq := p.modalMountSeq
	st := p.lastState
	p.mu.Unlock()
	if surfID == "" {
		surfID = "ext:" + PluginID + ":" + ModalSlotID
	}
	raw, err := p.marshalSnapshot(h.Locale(), st)
	if err != nil {
		return err
	}
	return h.PublishUI(ctx, pluginapi.UIPublishBody{
		SurfaceID: surfID,
		MountSeq:  mountSeq,
		Event:     StudioUpdatedEvent,
		Payload:   raw,
	})
}

func (p *Plugin) marshalSnapshot(locale string, st pluginapi.AppearanceStateResponse) (json.RawMessage, error) {
	snap := BuildStudioSnapshot(locale, st, p.lib.All())
	snap.Scenes = p.scenes.cards(MessagesFor(locale))
	return json.Marshal(snap)
}

func decodeRPCArgs(raw json.RawMessage, dst any) error {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

func clampBackdropOpacity(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 0.24
	}
	if v < minBackdropOpacity {
		return minBackdropOpacity
	}
	if v > maxBackdropOpacity {
		return maxBackdropOpacity
	}
	return math.Round(v*100) / 100
}

func firstColorOr(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); len(t) == 7 && t[0] == '#' {
			return strings.ToUpper(t)
		}
	}
	return "#333333"
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
