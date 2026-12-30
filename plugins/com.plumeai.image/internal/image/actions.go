// actions.go 实现 image.action 生图工具卡受控交互动作路由：
// 覆盖复制图片（clipboard.write）、附加到对话草稿（ui.host_action/draftInSession）、
// 手势另存为与文件管理器定位（files.export）以及标签页打开（ui.host_action/openPanel:file_preview），全部复用公开标准能力。
package image

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const filePreviewPanelTarget = "file_preview"

func (s *imageService) handleAction(
	ctx context.Context,
	rawArgs json.RawMessage,
	reqSessionID string,
	host *pluginsdk.Host,
) (pluginapi.UIRPCResponse, error) {
	var req ActionRequest
	if trimmed := bytes.TrimSpace(rawArgs); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := json.Unmarshal(trimmed, &req); err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid image.action args")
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
	sid := firstNonEmpty(req.SessionID, reqSessionID)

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

	case ActionAttach:
		if !pluginapi.IsSafeMediaRef(mediaRef) {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "attach requires a safe media:// mediaRef")
		}
		if tok == "" {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodePermissionDenied, txt.errMissingToken)
		}
		appendDraft := true
		if req.Append != nil {
			appendDraft = *req.Append
		}
		openSess := false
		if req.OpenSession != nil {
			openSess = *req.OpenSession
		}
		act := pluginsdk.NewAttachMediaDraftAction(pluginsdk.AttachMediaDraftOptions{
			SessionID:    sid,
			Text:         strings.TrimSpace(req.Text),
			MediaRefs:    []string{mediaRef},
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

	case ActionOpenTab:
		if !pluginapi.IsSafeMediaRef(mediaRef) {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "open_tab requires a safe media:// mediaRef")
		}
		if tok == "" {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodePermissionDenied, txt.errMissingToken)
		}
		payload := map[string]any{"path": mediaRef}
		if sid != "" {
			payload["sessionId"] = sid
		}
		act := uischema.HostAction{
			Kind:         uischema.HostActionOpenPanel,
			Target:       filePreviewPanelTarget,
			Payload:      payload,
			GestureToken: tok,
		}
		if err := targetHost.HostAction(ctx, act); err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		return marshalRPCResult(ActionResponse{
			OK:        true,
			Action:    ActionOpenTab,
			Status:    "opened",
			Message:   txt.msgOpenedTab,
			SessionID: sid,
		})

	default:
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "unsupported image.action")
	}
}

func marshalRPCResult(v any) (pluginapi.UIRPCResponse, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidResult, "failed to encode image rpc result")
	}
	return pluginapi.UIRPCResponse{Result: raw}, nil
}

func fallbackFilenameFromRef(mediaRef string) string {
	base := MediaFilename(mediaRef)
	if base == "" || base == ".." {
		return "image.png"
	}
	return base
}
