// capture.go 实现截屏插件的交互式全屏采集触发、目录选择器交互与截后动作分发（剪贴板、导出、插入输入框、桌面钉图、取色）。
package screenshot

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func (p *Plugin) pickDirectory(ctx context.Context, host *pluginsdk.Host, gestureToken string, forDownload bool) {
	m := messagesFor(host.Locale())
	title := m.chooseDirTitleSave
	if forDownload {
		title = m.chooseDirTitleDL
	}
	raw, err := host.HostActionWithResult(ctx, uischema.HostAction{
		Kind:         uischema.HostActionPickDirectory,
		GestureToken: gestureToken,
		Payload:      map[string]any{"title": title},
	})
	if err != nil || len(raw) == 0 {
		return
	}
	var res struct {
		Path      string `json:"path"`
		Cancelled bool   `json:"cancelled"`
	}
	if json.Unmarshal(raw, &res) != nil || res.Cancelled || strings.TrimSpace(res.Path) == "" {
		return
	}
	chosen := strings.TrimSpace(res.Path)
	p.mutateAndPersist(ctx, host, func(s *Settings) {
		if forDownload {
			s.DownloadDir = chosen
		} else {
			s.SaveDir = chosen
			s.AutoSave = true
		}
	}, false)
}

func (p *Plugin) runCapture(ctx context.Context, host *pluginsdk.Host, triggerGesture string) {
	p.mu.Lock()
	cfg := p.cfg
	p.mu.Unlock()
	if !cfg.EffectiveEnabled() {
		return
	}
	if !p.capturing.CompareAndSwap(false, true) {
		return
	}
	defer p.capturing.Store(false)

	m := messagesFor(host.Locale())
	perm, err := host.Screen().PermissionCheck(ctx)
	if err == nil {
		p.mu.Lock()
		p.permStatus = perm
		p.mu.Unlock()
		if !perm.Granted {
			p.notify(ctx, host, m.permRequiredToast, perm.GuideText, "warning")
			if guided, gErr := host.Screen().PermissionGuide(ctx); gErr == nil {
				p.mu.Lock()
				p.permStatus = guided
				p.mu.Unlock()
				p.publishSettings(ctx, host)
			}
			return
		}
	}

	res, err := host.Screen().CaptureInteractive(ctx, pluginsdk.ScreenCaptureRequest{
		ShowLoupe:     BoolPtr(true),
		AllowAnnotate: BoolPtr(cfg.EffectiveOpenEditor()),
		AllowPin:      BoolPtr(true),
		AllowSave:     BoolPtr(true),
	})
	if err != nil {
		p.notify(ctx, host, m.toastErrorPrefix, err.Error(), "error")
		return
	}

	gesture := strings.TrimSpace(res.GestureToken)
	if gesture == "" {
		gesture = strings.TrimSpace(triggerGesture)
	}
	p.deliverCaptureResult(ctx, host, cfg, m, res, gesture)
}

func (p *Plugin) deliverCaptureResult(
	ctx context.Context,
	host *pluginsdk.Host,
	cfg Settings,
	m messages,
	res pluginsdk.ScreenCaptureResult,
	gesture string,
) {
	switch res.Action {
	case "", "cancel":
		return
	case "color":
		if hex := strings.TrimSpace(res.ColorHex); hex != "" {
			if err := host.Clipboard().WriteText(ctx, hex); err != nil {
				p.notify(ctx, host, m.toastErrorPrefix, err.Error(), "error")
				return
			}
			_ = host.Screen().ShowOverlayToast(ctx, pluginsdk.OverlayToastRequest{
				Title:    m.toastColorCopied,
				Subtitle: hex,
				Icon:     "check",
			})
		}
	case "pin":
		req := pluginsdk.ScreenPinOpenRequest{
			MediaRef: res.MediaRef,
			Width:    res.Width,
			Height:   res.Height,
			Title:    m.pinTitle,
		}
		if res.Bounds != nil {
			req.X, req.Y = res.Bounds.X, res.Bounds.Y
			if res.Bounds.W > 0 {
				req.Width = res.Bounds.W
			}
			if res.Bounds.H > 0 {
				req.Height = res.Bounds.H
			}
		}
		if _, err := host.Screen().PinOpen(ctx, req); err != nil {
			p.notify(ctx, host, m.toastErrorPrefix, err.Error(), "error")
		}
	case "save":
		exported, err := host.FilesExport().Save(ctx, pluginsdk.FileExportRequest{
			MediaRef: res.MediaRef,
			Dir:      cfg.DownloadDir,
			Filename: BuildExportFilename(p.nowFn()),
		})
		if err != nil {
			p.notify(ctx, host, m.toastErrorPrefix, err.Error(), "error")
			return
		}
		if cfg.EffectiveCopyToClipboard() {
			_ = host.Clipboard().WriteImage(ctx, res.MediaRef)
		}
		_ = host.Screen().ShowOverlayToast(ctx, pluginsdk.OverlayToastRequest{
			Title:    m.toastSaved,
			Subtitle: filepath.Base(exported.Path),
			Icon:     "check",
		})
	case "copy":
		if cfg.EffectiveCopyToClipboard() {
			if err := host.Clipboard().WriteImage(ctx, res.MediaRef); err != nil {
				p.notify(ctx, host, m.toastErrorPrefix, err.Error(), "error")
				return
			}
		}
		if cfg.ShouldAutoSaveOnFinish() {
			if _, err := host.FilesExport().Save(ctx, pluginsdk.FileExportRequest{
				MediaRef: res.MediaRef,
				Dir:      cfg.SaveDir,
				Filename: BuildExportFilename(p.nowFn()),
			}); err != nil {
				p.notify(ctx, host, m.toastErrorPrefix, err.Error(), "warning")
			}
		}
		if cfg.InsertIntoComposer && res.MediaRef != "" {
			if err := host.HostAction(ctx, uischema.HostAction{
				Kind:         uischema.HostActionDraftInSession,
				GestureToken: gesture,
				Payload: map[string]any{
					"append":          true,
					"attachMediaRefs": []any{res.MediaRef},
					"focusWindow":     true,
				},
			}); err != nil {
				p.notify(ctx, host, m.toastErrorPrefix, err.Error(), "warning")
			}
		}
		toastTitle := m.toastCopied
		if cfg.InsertIntoComposer && !cfg.EffectiveCopyToClipboard() {
			toastTitle = m.toastInserted
		}
		_ = host.Screen().ShowOverlayToast(ctx, pluginsdk.OverlayToastRequest{
			Title: toastTitle,
			Icon:  "check",
		})
	}
}
