// actions.go 实现 gallery.action 全部画廊交互动作路由：复制图片、手势另存为、访达定位、
// 附加到对话、跳转来源会话、基于此图继续修改（HostActionSend 直发/草稿回落）与共享作用域删除。
package gallery

import (
	"bytes"
	"context"
	"encoding/json"
	"path"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func (s *galleryService) handleAction(
	ctx context.Context,
	rawArgs json.RawMessage,
	host *pluginsdk.Host,
) (pluginapi.UIRPCResponse, error) {
	var req ActionRequest
	if trimmed := bytes.TrimSpace(rawArgs); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := json.Unmarshal(trimmed, &req); err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid gallery.action args")
		}
	}

	targetHost := s.resolveHost(host)
	if targetHost == nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeProcessExited, "host transport is not initialized")
	}
	txt := textsForLocale(s.currentLocale(targetHost))
	action := strings.ToLower(strings.TrimSpace(req.Action))
	mediaRef := strings.TrimSpace(req.MediaRef)
	tok := strings.TrimSpace(req.GestureToken)

	switch action {
	case ActionCopy:
		if !pluginapi.IsSafeMediaRef(mediaRef) {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "copy requires a safe media:// mediaRef")
		}
		if err := targetHost.Clipboard().WriteImage(ctx, mediaRef); err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		return marshalRPCResult(ActionResponse{
			OK:      true,
			Action:  ActionCopy,
			Status:  "copied",
			Message: txt.msgCopied,
		})

	case ActionSaveAs:
		if !pluginapi.IsSafeMediaRef(mediaRef) {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "save_as requires a safe media:// mediaRef")
		}
		if tok == "" {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodePermissionDenied, txt.errMissingToken)
		}
		filename := strings.TrimSpace(req.Filename)
		if filename == "" {
			filename = fallbackFilenameFromRef(mediaRef)
		}
		res, err := targetHost.FilesExport().SaveAs(ctx, pluginsdk.FileSaveAsRequest{
			MediaRef:     mediaRef,
			Filename:     filename,
			GestureToken: tok,
		})
		if err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		if res.Cancelled {
			return marshalRPCResult(ActionResponse{
				OK:      true,
				Action:  ActionSaveAs,
				Status:  "canceled",
				Message: txt.msgCanceled,
			})
		}
		return marshalRPCResult(ActionResponse{
			OK:      true,
			Action:  ActionSaveAs,
			Status:  "saved",
			Message: txt.msgSaved,
			Path:    res.Path,
		})

	case ActionReveal:
		if !pluginapi.IsSafeMediaRef(mediaRef) {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "reveal requires a safe media:// mediaRef")
		}
		if tok == "" {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodePermissionDenied, txt.errMissingToken)
		}
		if err := targetHost.FilesExport().Reveal(ctx, mediaRef, tok); err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		return marshalRPCResult(ActionResponse{
			OK:      true,
			Action:  ActionReveal,
			Status:  "revealed",
			Message: txt.msgRevealed,
		})

	case ActionAttach:
		attachRefs, err := resolveAttachMediaRefs(mediaRef, req.ExtraMediaRef, false)
		if err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		openSess := true
		if req.OpenSession != nil {
			openSess = *req.OpenSession
		}
		appendDraft := true
		if req.Append != nil {
			appendDraft = *req.Append
		}
		sid := strings.TrimSpace(req.SessionID)
		act := pluginsdk.NewAttachMediaDraftAction(pluginsdk.AttachMediaDraftOptions{
			SessionID:    sid,
			Text:         strings.TrimSpace(req.Text),
			MediaRefs:    attachRefs,
			Append:       appendDraft,
			FocusWindow:  true,
			OpenSession:  openSess,
			GestureToken: tok,
		})
		if err := targetHost.HostAction(ctx, act); err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		return marshalRPCResult(ActionResponse{
			OK:        true,
			Action:    ActionAttach,
			Status:    "attached",
			Message:   txt.msgAttached,
			SessionID: sid,
		})

	case ActionOpenSession:
		sid := strings.TrimSpace(req.SessionID)
		if sid == "" && pluginapi.IsSafeMediaRef(mediaRef) {
			if lin, err := targetHost.Media().Lineage(ctx, pluginapi.MediaAssetLineageRequest{MediaRef: mediaRef}); err == nil {
				root := mapAssetItem(lin.Root, nil, nil, nil)
				fam := make([]GalleryItem, 0, len(lin.Items))
				for _, it := range lin.Items {
					fam = append(fam, mapAssetItem(it, nil, nil, nil))
				}
				sid = resolveOpenSessionID(root, fam, lin.Edges)
			}
		}
		if sid == "" {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeNotFound, txt.errNoSession)
		}
		// 统一走 HostActionOpenSession 离开画廊页并切换主舞台会话，不向内置生图卡片发私有定位事件。
		act := uischema.HostAction{
			Kind:         uischema.HostActionOpenSession,
			Target:       sid,
			GestureToken: tok,
		}
		if err := targetHost.HostAction(ctx, act); err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		return marshalRPCResult(ActionResponse{
			OK:        true,
			Action:    ActionOpenSession,
			Status:    "opened",
			Message:   txt.msgOpened,
			SessionID: sid,
		})

	case ActionEditSend:
		text := strings.TrimSpace(req.Text)
		extraRef := strings.TrimSpace(req.ExtraMediaRef)
		// 对齐旧版改图语义：存在标绘图时允许空文字直接投递标绘图；无标绘图时须提供改图指令文本。
		if text == "" && extraRef == "" {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, txt.errEmptyEdit)
		}
		attachRefs, err := resolveAttachMediaRefs(mediaRef, extraRef, true)
		if err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		sid := strings.TrimSpace(req.SessionID)
		openSess := true
		if req.OpenSession != nil {
			openSess = *req.OpenSession
		}
		act := pluginsdk.NewSendMediaAction(pluginsdk.SendMediaOptions{
			SessionID:    sid,
			Text:         text,
			MediaRefs:    attachRefs,
			FocusWindow:  true,
			OpenSession:  openSess,
			GestureToken: tok,
		})
		rawRes, err := targetHost.HostActionWithResult(ctx, act)
		if err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		status, resolvedSID := parseSendActionOutcome(rawRes, sid)
		msg := txt.msgSent
		if status == "drafted" {
			msg = txt.msgDrafted
		}
		return marshalRPCResult(ActionResponse{
			OK:        true,
			Action:    ActionEditSend,
			Status:    status,
			Message:   msg,
			SessionID: resolvedSID,
		})

	case ActionDelete:
		if !pluginapi.IsSafeMediaRef(mediaRef) {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "delete requires a safe media:// mediaRef")
		}
		// 仅从共享画廊作用域摘除引用与资产元数据，不删除仍在对话记录中的消息附件。
		if err := targetHost.Media().DeleteAsset(ctx, pluginapi.MediaAssetDeleteRequest{MediaRef: mediaRef}); err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		s.publishSurfaceEvent(ctx, targetHost, EventGalleryUpdated, map[string]any{
			"deletedMediaRef": mediaRef,
			"itemId":          strings.TrimSpace(req.ItemID),
		})
		return marshalRPCResult(ActionResponse{
			OK:      true,
			Action:  ActionDelete,
			Status:  "deleted",
			Message: txt.msgDeleted,
			Refresh: true,
		})

	default:
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "unsupported gallery.action")
	}
}

func resolveAttachMediaRefs(primaryRef, extraRef string, preferExtraOnly bool) ([]string, error) {
	primary := strings.TrimSpace(primaryRef)
	extra := strings.TrimSpace(extraRef)
	if extra != "" && !pluginapi.IsSafeMediaRef(extra) {
		return nil, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid extraMediaRef")
	}
	if primary != "" && !pluginapi.IsSafeMediaRef(primary) {
		return nil, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid mediaRef")
	}
	// 改图时若用户已标绘，使用标绘派生图替换原图，避免双图叠加发给模型。
	if preferExtraOnly && extra != "" {
		return []string{extra}, nil
	}
	var refs []string
	if primary != "" {
		refs = append(refs, primary)
	}
	if extra != "" && extra != primary {
		refs = append(refs, extra)
	}
	if len(refs) == 0 {
		return nil, pluginapi.NewError(pluginapi.CodeInvalidArgument, "at least one safe media:// mediaRef is required")
	}
	return refs, nil
}

func parseSendActionOutcome(raw json.RawMessage, fallbackSID string) (status, sessionID string) {
	status = "sent"
	sessionID = fallbackSID
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return status, sessionID
	}
	var payload struct {
		Sent      *bool  `json:"sent"`
		Mode      string `json:"mode"`
		SessionID string `json:"sessionId"`
	}
	if json.Unmarshal(trimmed, &payload) != nil {
		return status, sessionID
	}
	if cleanSID := strings.TrimSpace(payload.SessionID); cleanSID != "" {
		sessionID = cleanSID
	}
	mode := strings.ToLower(strings.TrimSpace(payload.Mode))
	if mode == "drafted" || (payload.Sent != nil && !*payload.Sent) {
		status = "drafted"
	} else if mode == "sent" || (payload.Sent != nil && *payload.Sent) {
		status = "sent"
	}
	return status, sessionID
}

func fallbackFilenameFromRef(mediaRef string) string {
	clean := strings.TrimPrefix(strings.TrimSpace(mediaRef), "media://")
	base := path.Base(strings.ReplaceAll(clean, `\`, "/"))
	if base == "" || base == "." || base == "/" || base == ".." {
		return "image.png"
	}
	return base
}
