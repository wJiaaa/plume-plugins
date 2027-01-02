package plugin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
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

func latestPublishedEvent(t *testing.T, h *plugintest.Harness, surfaceID, event string) StudioSnapshot {
	t.Helper()
	pubs := h.PublishedUIs()
	for i := len(pubs) - 1; i >= 0; i-- {
		if pubs[i].SurfaceID == surfaceID && pubs[i].Event == event {
			var snap StudioSnapshot
			if err := json.Unmarshal(pubs[i].Payload, &snap); err != nil {
				t.Fatalf("unmarshal published %s payload failed: %v", event, err)
			}
			return snap
		}
	}
	t.Fatalf("no published event %q found for surface %q (total=%d)", event, surfaceID, len(pubs))
	return StudioSnapshot{}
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

func callStudioRPC(t *testing.T, h *plugintest.Harness, surfaceID, method string, args any) StudioSnapshot {
	t.Helper()
	rawArgs, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal rpc args (%s): %v", method, err)
	}
	resp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: surfaceID,
		Method:    method,
		Args:      rawArgs,
	})
	if err != nil {
		t.Fatalf("CallUIRPC(%s) failed: %v", method, err)
	}
	var snap StudioSnapshot
	if err := json.Unmarshal(resp.Result, &snap); err != nil {
		t.Fatalf("unmarshal rpc result (%s): %v (raw=%s)", method, err, string(resp.Result))
	}
	return snap
}

func TestManifestStructureAndUIAssetsIntegrity(t *testing.T) {
	rootDir := filepath.Join("..", "..")
	raw, err := os.ReadFile(filepath.Join(rootDir, "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json failed: %v", err)
	}
	var m struct {
		ManifestVersion int    `json:"manifestVersion"`
		ID              string `json:"id"`
		Version         string `json:"version"`
		API             struct {
			Major    int `json:"major"`
			MinMinor int `json:"minMinor"`
			MaxMinor int `json:"maxMinor"`
		} `json:"api"`
		UISlots []struct {
			Kind         string `json:"kind"`
			ID           string `json:"id"`
			Presentation string `json:"presentation"`
			Entry        string `json:"entry"`
		} `json:"uiSlots"`
		UIAssets []struct {
			Path   string `json:"path"`
			SHA256 string `json:"sha256"`
			Size   int64  `json:"size"`
		} `json:"uiAssets"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal manifest.json failed: %v", err)
	}
	if m.ManifestVersion != 2 || m.ID != PluginID || m.Version != PluginVersion {
		t.Fatalf("manifest identity mismatch: got v%d %s@%s, want v2 %s@%s", m.ManifestVersion, m.ID, m.Version, PluginID, PluginVersion)
	}
	if m.API.Major != 2 || m.API.MinMinor != 15 || m.API.MaxMinor != 15 {
		t.Fatalf("expected api 2.15..2.15, got %+v", m.API)
	}

	var foundFooter, foundTSXModal, foundToolLine bool
	for _, slot := range m.UISlots {
		switch slot.ID {
		case FooterSlotID:
			if slot.Kind != "sidebar_footer_item" || slot.Presentation != "" || slot.Entry != "" {
				t.Fatalf("footer slot must stay declarative light slot, got %+v", slot)
			}
			foundFooter = true
		case ModalSlotID:
			if slot.Kind != "modal" || slot.Presentation != "tsx" || slot.Entry != "ui/StudioModal.tsx" {
				t.Fatalf("modal slot must declare presentation=tsx entry=ui/StudioModal.tsx, got %+v", slot)
			}
			foundTSXModal = true
		case "skin-studio-theme-tool-line":
			if slot.Kind != "tool_line" {
				t.Fatalf("tool line slot must declare kind=tool_line, got %+v", slot)
			}
			foundToolLine = true
		}
	}
	if !foundFooter || !foundTSXModal || !foundToolLine {
		t.Fatalf("missing expected slots: footer=%v modal=%v toolLine=%v", foundFooter, foundTSXModal, foundToolLine)
	}

	if len(m.UIAssets) == 0 {
		t.Fatal("expected uiAssets declared for TSX modal")
	}
	assetMap := make(map[string]bool, len(m.UIAssets))
	for _, a := range m.UIAssets {
		assetMap[a.Path] = true
		data, err := os.ReadFile(filepath.Join(rootDir, filepath.FromSlash(a.Path)))
		if err != nil {
			t.Fatalf("missing uiAsset %q on disk: %v", a.Path, err)
		}
		sum := sha256.Sum256(data)
		gotSHA := hex.EncodeToString(sum[:])
		if gotSHA != a.SHA256 || int64(len(data)) != a.Size {
			t.Fatalf("uiAsset %q digest mismatch: manifest=(%s, %dB) disk=(%s, %dB)", a.Path, a.SHA256, a.Size, gotSHA, len(data))
		}
	}
	if !assetMap["ui/StudioModal.tsx"] {
		t.Fatal("ui/StudioModal.tsx missing from manifest uiAssets")
	}
}

func TestSkinStudioEndToEndFooterTSXModalRPCToolAndCommand(t *testing.T) {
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

	// 1. 声明式侧栏底槽保持完全不变（64 KiB 上限、12 预设 + 外部静态皮肤、三态主题分段器）。
	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: footerSurf, SlotID: FooterSlotID, Kind: pluginapi.UISlotSidebarFooter, MountSeq: 1,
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

	// 底槽点击应用 Clawd 深色并透传手势切换系统深色。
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
		t.Fatalf("activating custom skin must leave system theme segmented unselected, got %v", got)
	}

	// 2. 挂载原生 TSX 模态窗：推首帧 studio.updated 事件并经 studio.* OnUIRPC 交互。
	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: modalSurf, SlotID: ModalSlotID, Kind: pluginapi.UISlotModal, MountSeq: 1,
	}); err != nil {
		t.Fatalf("MountUI modal failed: %v", err)
	}
	initSnap := latestPublishedEvent(t, h, modalSurf, StudioUpdatedEvent)
	if len(initSnap.Skins) != 12 || initSnap.ActiveID != "dark-clawd" {
		t.Fatalf("unexpected initial studio.updated snapshot: skins=%d active=%q", len(initSnap.Skins), initSnap.ActiveID)
	}

	// 切换系统深色（校验 GestureToken 透传）。
	snap := callStudioRPC(t, h, modalSurf, "studio.setSystemTheme", map[string]any{
		"themeSource":  "dark",
		"surfaceId":    modalSurf,
		"gestureToken": "gt_sys_dark_02",
	})
	if snap.ThemeSource != "dark" || snap.HasActiveSkin {
		t.Fatalf("setSystemTheme failed: %+v", snap)
	}

	// 连续壁纸透明度调节（从旧 5 档离散升级为 0.04..0.65 连续浮点）。
	snap = callStudioRPC(t, h, modalSurf, "studio.setBackdrop", map[string]any{
		"imageRef":     "chat-1700000001.png",
		"opacity":      0.37,
		"fit":          "tile",
		"filter":       "dither",
		"onNewChat":    true,
		"inChat":       false,
		"surfaceId":    modalSurf,
		"gestureToken": "gt_bg_03",
	})
	if snap.Backdrop == nil || snap.Backdrop.ImageRef != "chat-1700000001.png" ||
		math.Abs(snap.Backdrop.Opacity-0.37) > 0.001 || snap.Backdrop.Fit != "tile" ||
		snap.Backdrop.Filter != "dither" || !snap.Backdrop.OnNewChat || snap.Backdrop.InChat {
		t.Fatalf("unexpected continuous backdrop state: %+v", snap.Backdrop)
	}

	// 开启磨砂颗粒。
	snap = callStudioRPC(t, h, modalSurf, "studio.setGrain", map[string]any{
		"enabled":      true,
		"surfaceId":    modalSurf,
		"gestureToken": "gt_grain_04",
	})
	if !snap.Grain || fake.state.Grain != "grain" {
		t.Fatalf("expected grain enabled, got snap=%v backend=%q", snap.Grain, fake.state.Grain)
	}

	// 选中外部只读静态皮肤。
	snap = callStudioRPC(t, h, modalSurf, "studio.selectStaticSkin", map[string]any{
		"id":           "ext:com.thirdparty.theme:nord-dark",
		"surfaceId":    modalSurf,
		"gestureToken": "gt_static_05",
	})
	if snap.Source != "static" || snap.ActiveID != "ext:com.thirdparty.theme:nord-dark" {
		t.Fatalf("selectStaticSkin failed: source=%q active=%q", snap.Source, snap.ActiveID)
	}

	// 复制皮肤 JSON 到剪贴板。
	copyResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: modalSurf,
		Method:    "studio.copySkin",
		Args:      json.RawMessage(`{"id":"dark-clawd"}`),
	})
	if err != nil || !strings.Contains(fake.copiedText, "Clawd") || !strings.Contains(string(copyResp.Result), `"ok":true`) {
		t.Fatalf("copySkin failed: err=%v copied=%q res=%s", err, fake.copiedText, string(copyResp.Result))
	}

	// 3. 调用 AI 工具 skin_studio_theme：创建并应用 AI Ocean，须实时向已挂载的 footer 与 TSX modal 推送更新。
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
		t.Fatalf("AI tool mutation must refresh both mounted footer & TSX modal (before=%d after=%d)", prevPubs, len(h.PublishedUIs()))
	}
	pushedSnap := latestPublishedEvent(t, h, modalSurf, StudioUpdatedEvent)
	if len(pushedSnap.Skins) != 13 || pushedSnap.ActiveID == "" {
		t.Fatalf("expected studio.updated push with AI Ocean active, got skins=%d active=%q", len(pushedSnap.Skins), pushedSnap.ActiveID)
	}

	// 删除刚才创建的自定义皮肤 AI Ocean。
	customID := pushedSnap.ActiveID
	snap = callStudioRPC(t, h, modalSurf, "studio.deleteSkin", map[string]any{
		"id":           customID,
		"surfaceId":    modalSurf,
		"gestureToken": "gt_del_06",
	})
	if len(snap.Skins) != 12 || snap.HasActiveSkin {
		t.Fatalf("deleteSkin failed: skins=%d hasActive=%v", len(snap.Skins), snap.HasActiveSkin)
	}

	// 4. 执行 /skin dark-clawd 与 /skin reset 斜杠命令。
	cmdRes, err := h.ExecCommand(pluginapi.CommandExecRequest{Command: CommandName, Prefix: "/", Args: "dark-clawd"})
	if err != nil || !cmdRes.Handled || fake.state.ActiveSkin == nil || fake.state.ActiveSkin.ID != "dark-clawd" {
		t.Fatalf("/skin dark-clawd failed: res=%+v err=%v state=%+v", cmdRes, err, fake.state)
	}
	cmdRes, err = h.ExecCommand(pluginapi.CommandExecRequest{Command: CommandName, Prefix: "/", Args: "reset"})
	if err != nil || !cmdRes.Handled || fake.state.Source != "none" || fake.state.ActiveSkin != nil {
		t.Fatalf("/skin reset failed: res=%+v err=%v state=%+v", cmdRes, err, fake.state)
	}
}

func TestLargeSkinLibraryFooterCapAndUnlimitedTSXSnapshot(t *testing.T) {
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

	// TSX 模态窗快照不再受声明式 36 卡分页或 128 KiB JSON 文档上限约束，直接承载全部 312 套皮肤供前端即时搜索。
	snap := BuildStudioSnapshot(pluginapi.LocaleZhHans, st, all)
	if len(snap.Skins) != 312 {
		t.Fatalf("expected all 312 skins in TSX snapshot without pagination cap, got %d", len(snap.Skins))
	}
}
