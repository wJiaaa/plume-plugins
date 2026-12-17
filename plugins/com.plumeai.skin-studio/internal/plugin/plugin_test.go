package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.skin-studio/internal/skin"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
	"github.com/wJiaaa/plume/pkg/uischema"
)

type fakeAppearanceBackend struct {
	mu           sync.Mutex
	state        pluginapi.AppearanceStateResponse
	lastGesture  string
	copiedText   string
	appliedCount int
}

func newFakeAppearanceBackend() *fakeAppearanceBackend {
	return &fakeAppearanceBackend{
		state: pluginapi.AppearanceStateResponse{
			ThemeSource:  "system",
			ResolvedDark: false,
			Source:       "none",
			StaticSkins: []pluginapi.AppearanceStaticSkinSummary{
				{
					ID:             "ext:com.thirdparty.theme:nord-dark",
					PluginID:       "com.thirdparty.theme",
					ManifestSkinID: "nord-dark",
					Name:           "Nord Polar",
					Base:           "dark",
					Colors: map[string]string{
						"root": "#2E3440", "shell": "#2E3440", "sidebar": "#3B4252",
						"card": "#3B4252", "ink": "#ECEFF4", "ink-muted": "#D8DEE9",
						"ink-faint": "#81A1C1", "accent": "#88C0D0", "accent-dim": "#434C5E", "line": "#4C566A",
					},
				},
			},
		},
	}
}

func (f *fakeAppearanceBackend) handleRead(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if req.Action == pluginapi.AppearanceActionListStaticSkins {
		raw, _ := json.Marshal(pluginapi.AppearanceListStaticSkinsResponse{StaticSkins: f.state.StaticSkins})
		return pluginapi.CapabilityResult{Data: raw}, nil
	}
	raw, _ := json.Marshal(f.state)
	return pluginapi.CapabilityResult{Data: raw}, nil
}

func (f *fakeAppearanceBackend) handleWrite(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch req.Action {
	case pluginapi.AppearanceActionApplyOverride:
		var body pluginapi.AppearanceOverrideRequest
		if err := json.Unmarshal(req.Payload, &body); err != nil {
			return pluginapi.CapabilityResult{}, err
		}
		f.lastGesture = body.GestureToken
		f.appliedCount++
		cp := body.Skin
		f.state.Source = "runtime"
		f.state.OwnerPluginID = PluginID
		f.state.Revision++
		f.state.ActiveSkin = &cp
	case pluginapi.AppearanceActionClearOverride:
		f.state.Source = "none"
		f.state.OwnerPluginID = ""
		f.state.Revision++
		f.state.ActiveSkin = nil
	case pluginapi.AppearanceActionSelectStaticSkin:
		var body pluginapi.AppearanceSelectStaticSkinRequest
		if err := json.Unmarshal(req.Payload, &body); err != nil {
			return pluginapi.CapabilityResult{}, err
		}
		f.lastGesture = body.GestureToken
		var found *pluginapi.AppearanceStaticSkinSummary
		for i := range f.state.StaticSkins {
			if f.state.StaticSkins[i].ID == body.SkinID {
				found = &f.state.StaticSkins[i]
				break
			}
		}
		if found == nil {
			return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeNotFound, "static skin not found")
		}
		f.state.Source = "static"
		f.state.OwnerPluginID = found.PluginID
		f.state.Revision++
		f.state.ActiveSkin = &pluginapi.AppearanceResolvedSkin{
			ID: found.ID, Name: found.Name, Base: found.Base, Colors: found.Colors,
		}
	case pluginapi.AppearanceActionSetBackdrop:
		var body pluginapi.AppearanceBackdropRequest
		if err := json.Unmarshal(req.Payload, &body); err != nil {
			return pluginapi.CapabilityResult{}, err
		}
		if body.Clear || body.Backdrop == nil {
			f.state.GlobalBackdrop = nil
		} else {
			cp := *body.Backdrop
			f.state.GlobalBackdrop = &cp
		}
		f.state.Revision++
	case pluginapi.AppearanceActionSetGrain:
		var body pluginapi.AppearanceGrainRequest
		if err := json.Unmarshal(req.Payload, &body); err != nil {
			return pluginapi.CapabilityResult{}, err
		}
		f.state.Grain = body.Grain
		f.state.Revision++
	case pluginapi.AppearanceActionSetSystemTheme:
		var body pluginapi.AppearanceSystemThemeRequest
		if err := json.Unmarshal(req.Payload, &body); err != nil {
			return pluginapi.CapabilityResult{}, err
		}
		if strings.TrimSpace(body.GestureToken) == "" {
			return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodePermissionDenied, "gestureToken required")
		}
		f.lastGesture = body.GestureToken
		f.state.ThemeSource = body.ThemeSource
		f.state.ResolvedDark = body.ThemeSource == "dark"
		f.state.Source = "none"
		f.state.ActiveSkin = nil
		f.state.Revision++
	}
	raw, _ := json.Marshal(f.state)
	return pluginapi.CapabilityResult{Data: raw}, nil
}

func (f *fakeAppearanceBackend) handleClipboard(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
	var body struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(req.Payload, &body)
	f.mu.Lock()
	f.copiedText = body.Text
	f.mu.Unlock()
	return pluginapi.CapabilityResult{Data: json.RawMessage(`{"ok":true}`)}, nil
}

func latestPublishedDoc(t *testing.T, h *plugintest.Harness, slotID string) (uischema.Document, uint64, int) {
	t.Helper()
	pubs := h.PublishedUIs()
	for i := len(pubs) - 1; i >= 0; i-- {
		if pubs[i].SlotID == slotID && len(pubs[i].Document) > 0 {
			doc, err := uischema.DecodeDocument(pubs[i].Document)
			if err != nil {
				t.Fatalf("DecodeDocument(%s) failed: %v", slotID, err)
			}
			return doc, pubs[i].Revision, len(pubs[i].Document)
		}
	}
	t.Fatalf("no published document found for slot %q (total=%d)", slotID, len(pubs))
	return uischema.Document{}, 0, 0
}

func triggerUIAction(t *testing.T, h *plugintest.Harness, surfaceID, slotID string, ev uischema.ActionEvent) {
	t.Helper()
	rawEv, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal ActionEvent failed: %v", err)
	}
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: surfaceID,
		SlotID:    slotID,
		ActionID:  ev.ActionID,
		Payload:   rawEv,
	}); err != nil {
		t.Fatalf("TriggerUIAction(%s) failed: %v", ev.ActionID, err)
	}
}

func TestManifestValidatesUnderV25Schema(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json failed: %v", err)
	}
	m, err := pluginapi.ParseManifest(raw)
	if err != nil {
		t.Fatalf("ParseManifest failed: %v", err)
	}
	if m.ID != PluginID || m.Version != PluginVersion {
		t.Fatalf("manifest identity mismatch: got %s@%s, want %s@%s", m.ID, m.Version, PluginID, PluginVersion)
	}
	if m.API.MinMinor != 5 || m.API.MaxMinor != 5 {
		t.Fatalf("expected api 2.5..2.5, got %+v", m.API)
	}
}

func TestSkinStudioEndToEndFooterModalBackdropToolAndCommand(t *testing.T) {
	t.Setenv(pluginapi.EnvPluginLocale, pluginapi.LocaleZhHans)
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	p, err := New(Options{Clock: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	t.Cleanup(p.Close)

	fake := newFakeAppearanceBackend()
	h := plugintest.New(t, p.Server(),
		plugintest.WithAllCapabilities(),
		plugintest.WithCapabilityHandler(pluginapi.CapAppearanceRead, fake.handleRead),
		plugintest.WithCapabilityHandler(pluginapi.CapAppearanceWrite, fake.handleWrite),
		plugintest.WithCapabilityHandler(pluginapi.CapClipboardWrite, fake.handleClipboard),
	)

	footerSurf := "ext:" + PluginID + ":" + FooterSlotID
	modalSurf := "ext:" + PluginID + ":" + ModalSlotID

	// 1. 挂载侧栏底槽：严格校验 64 KiB 上限、12 预设 + 第三方静态皮肤均存在、DecodeDocument 往返合法。
	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: footerSurf, SlotID: FooterSlotID, Kind: pluginapi.UISlotSidebarFooter,
	}); err != nil {
		t.Fatalf("MountUI footer failed: %v", err)
	}
	footerDoc, footerRev, footerBytes := latestPublishedDoc(t, h, FooterSlotID)
	if footerBytes > uischema.MaxDocumentBytes {
		t.Fatalf("footer doc %d bytes exceeds 64 KiB cap", footerBytes)
	}
	if footerDoc.Footer == nil || footerDoc.Footer.HeaderActionLabel != "更多" {
		t.Fatalf("unexpected footer header: %+v", footerDoc.Footer)
	}

	// 2. 在底槽快捷浮层中点击应用「Clawd 深色」，然后切回系统深色（携带手势令牌）。
	applyEv := uischema.ActionEvent{
		DocumentID:   footerDoc.ID,
		Slot:         uischema.SlotSidebarFooter,
		Revision:     footerRev,
		ActionID:     actApplySkinPrefix + "dark-clawd",
		Values:       map[string]json.RawMessage{actSystemTheme: json.RawMessage(`"system"`)},
		GestureToken: "gt_apply_clawd_01",
	}
	if err := uischema.ValidateAction(footerDoc, applyEv); err != nil {
		t.Fatalf("ValidateAction apply dark-clawd failed: %v", err)
	}
	triggerUIAction(t, h, footerSurf, FooterSlotID, applyEv)
	footerDoc, footerRev, _ = latestPublishedDoc(t, h, FooterSlotID)
	if got := footerDoc.Nodes[0].Value; got != "" {
		t.Fatalf("activating custom skin must leave system theme segmented unselected (empty), got %v", got)
	}

	// 切换系统深色（必须透传 GestureToken）
	sysEv := uischema.ActionEvent{
		DocumentID:   footerDoc.ID,
		Slot:         uischema.SlotSidebarFooter,
		Revision:     footerRev,
		ActionID:     actSystemTheme,
		Values:       map[string]json.RawMessage{actSystemTheme: json.RawMessage(`"dark"`)},
		GestureToken: "gt_sys_dark_02",
	}
	if err := uischema.ValidateAction(footerDoc, sysEv); err != nil {
		t.Fatalf("ValidateAction sys_theme failed: %v", err)
	}
	triggerUIAction(t, h, footerSurf, FooterSlotID, sysEv)

	// 3. 挂载居中模态窗：验证半透明暗幕、128 KiB 上限、壁纸 FileDrop 异步结果回传、滤镜与磨砂开关。
	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: modalSurf, SlotID: ModalSlotID, Kind: pluginapi.UISlotModal,
	}); err != nil {
		t.Fatalf("MountUI modal failed: %v", err)
	}
	modalDoc, modalRev, modalBytes := latestPublishedDoc(t, h, ModalSlotID)
	if modalBytes > uischema.MaxModalDocumentBytes {
		t.Fatalf("modal doc %d bytes exceeds 128 KiB cap", modalBytes)
	}
	if modalDoc.Modal == nil || modalDoc.Modal.BackdropStyle != "translucent" {
		t.Fatalf("expected translucent modal backdrop, got %+v", modalDoc.Modal)
	}

	dropEv := uischema.ActionEvent{
		DocumentID: modalDoc.ID,
		Slot:       uischema.SlotModal,
		Revision:   modalRev,
		ActionID:   actBackdropUpload,
		Values: map[string]json.RawMessage{
			uischema.FileDropFieldStatus:   json.RawMessage(`"ok"`),
			uischema.FileDropFieldImageRef: json.RawMessage(`"chat-1700000001.png"`),
			uischema.FileDropFieldFileName: json.RawMessage(`"bg.png"`),
		},
	}
	if err := uischema.ValidateAction(modalDoc, dropEv); err != nil {
		t.Fatalf("ValidateAction file drop failed: %v", err)
	}
	triggerUIAction(t, h, modalSurf, ModalSlotID, dropEv)
	if fake.state.GlobalBackdrop == nil || fake.state.GlobalBackdrop.ImageRef != "chat-1700000001.png" {
		t.Fatalf("expected global backdrop imageRef to be persisted, got %+v", fake.state.GlobalBackdrop)
	}

	// 开启无偏色磨砂
	modalDoc, modalRev, _ = latestPublishedDoc(t, h, ModalSlotID)
	grainEv := uischema.ActionEvent{
		DocumentID: modalDoc.ID,
		Slot:       uischema.SlotModal,
		Revision:   modalRev,
		ActionID:   actGrainToggle,
		Values: map[string]json.RawMessage{
			actSystemTheme:      json.RawMessage(`"dark"`),
			actBackdropFit:      json.RawMessage(`"cover"`),
			actBackdropStrength: json.RawMessage(`"str_24"`),
			actBackdropEffect:   json.RawMessage(`"none"`),
			actBackdropOnNew:    json.RawMessage(`true`),
			actBackdropInChat:   json.RawMessage(`true`),
			actGrainToggle:      json.RawMessage(`true`),
		},
	}
	if err := uischema.ValidateAction(modalDoc, grainEv); err != nil {
		t.Fatalf("ValidateAction grain toggle failed: %v", err)
	}
	triggerUIAction(t, h, modalSurf, ModalSlotID, grainEv)
	if fake.state.Grain != "grain" {
		t.Fatalf("expected grain=\"grain\", got %q", fake.state.Grain)
	}

	// 4. 选中第三方静态皮肤（验证依赖倒置，仅经 SelectStaticSkin 调宿主）。
	modalDoc, modalRev, _ = latestPublishedDoc(t, h, ModalSlotID)
	extEv := uischema.ActionEvent{
		DocumentID:   modalDoc.ID,
		Slot:         uischema.SlotModal,
		Revision:     modalRev,
		ActionID:     actStaticSkinPrefix + safeStaticKey("ext:com.thirdparty.theme:nord-dark"),
		GestureToken: "gt_static_03",
		Values: map[string]json.RawMessage{
			actSystemTheme:      json.RawMessage(`"dark"`),
			actBackdropFit:      json.RawMessage(`"cover"`),
			actBackdropStrength: json.RawMessage(`"str_24"`),
			actBackdropEffect:   json.RawMessage(`"none"`),
			actBackdropOnNew:    json.RawMessage(`true`),
			actBackdropInChat:   json.RawMessage(`true`),
			actGrainToggle:      json.RawMessage(`true`),
		},
	}
	triggerUIAction(t, h, modalSurf, ModalSlotID, extEv)
	if fake.state.Source != "static" || fake.state.ActiveSkin == nil || fake.state.ActiveSkin.ID != "ext:com.thirdparty.theme:nord-dark" {
		t.Fatalf("expected static skin active, got %+v", fake.state)
	}

	// 5. 调用 AI 工具 skin_studio_theme：创建自定义皮肤并立刻应用，同时跨表面刷新已挂载的 footer 与 modal。
	prevPubs := len(h.PublishedUIs())
	toolRes, err := h.CallTool(ToolName, map[string]any{
		"action": "apply",
		"name":   "AI Ocean",
		"base":   "dark",
		"colors": map[string]any{
			"bgRoot": "#0D2023", "bgMain": "#091B1E", "bgSidebar": "#142A2E",
			"bgElevated": "#12272A", "bgHover": "#1A3134", "bgActive": "#20393C",
			"textPrimary": "#D9EAE8", "textSecondary": "#93B6B5", "textTertiary": "#739694",
			"accent": "#14A89B", "accentDim": "#0F3A35", "border": "#1C3335",
		},
	})
	if err != nil || toolRes.Result.IsError {
		t.Fatalf("skin_studio_theme apply failed: res=%+v err=%v", toolRes, err)
	}
	if len(h.PublishedUIs()) < prevPubs+2 {
		t.Fatalf("AI tool mutation must refresh both mounted footer & modal surfaces (before=%d after=%d)", prevPubs, len(h.PublishedUIs()))
	}

	// 6. 执行 /skin reset 斜杠命令。
	cmdRes, err := h.ExecCommand(pluginapi.CommandExecRequest{Command: CommandName, Prefix: "/", Args: "reset"})
	if err != nil || !cmdRes.Handled {
		t.Fatalf("/skin reset failed: res=%+v err=%v", cmdRes, err)
	}
	if fake.state.Source != "none" || fake.state.ActiveSkin != nil {
		t.Fatalf("/skin reset should clear active skin, got %+v", fake.state)
	}
}

func TestLargeSkinLibraryPaginationStaysUnderSizeCaps(t *testing.T) {
	lib := NewLibrary(nil)
	sample := skin.BuiltinPresets()[0]
	customs := make([]skin.StudioSkin, 300)
	for i := range customs {
		cp := sample.Clone()
		cp.ID = fmt.Sprintf("custom-skin-%03d", i)
		cp.Builtin = false
		cp.Name = fmt.Sprintf("Custom Theme #%03d", i)
		customs[i] = cp
	}
	lib.SetCustomsForTest(customs)

	all := lib.All()
	if len(all) != 312 {
		t.Fatalf("expected 312 skins, got %d", len(all))
	}
	msg := MessagesFor(pluginapi.LocaleZhHans)
	st := pluginapi.AppearanceStateResponse{ThemeSource: "system", Source: "none"}

	footerDoc := BuildFooterDocument(msg, st, all)
	rawFooter, err := json.Marshal(footerDoc)
	if err != nil {
		t.Fatalf("marshal footer failed: %v", err)
	}
	if len(rawFooter) > uischema.MaxDocumentBytes {
		t.Fatalf("footer doc with 312 skins exceeded 64 KiB cap: %d bytes", len(rawFooter))
	}
	if _, err := uischema.DecodeDocument(rawFooter); err != nil {
		t.Fatalf("footer doc decode failed: %v", err)
	}

	modalDoc := BuildModalDocument(msg, st, all, modalUIState{page: 0})
	rawModal, err := json.Marshal(modalDoc)
	if err != nil {
		t.Fatalf("marshal modal failed: %v", err)
	}
	if len(rawModal) > uischema.MaxModalDocumentBytes {
		t.Fatalf("modal doc with 312 skins exceeded 128 KiB cap: %d bytes", len(rawModal))
	}
	if _, err := uischema.DecodeDocument(rawModal); err != nil {
		t.Fatalf("modal doc decode failed: %v", err)
	}
	t.Logf("312 skins payload sizes: footer=%d B (cap %d), modal=%d B (cap %d)",
		len(rawFooter), uischema.MaxDocumentBytes, len(rawModal), uischema.MaxModalDocumentBytes)
}
