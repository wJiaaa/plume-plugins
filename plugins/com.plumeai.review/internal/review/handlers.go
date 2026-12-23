// handlers.go 实现 review_brief 工具处理器、/review 命令处理器及面向宿主的 scratch.write、
// sessions.read 与 tools.list 能力调用封装。
package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func (s *reviewService) handleCommandList(ctx context.Context, host *pluginsdk.Host) ([]pluginapi.CommandDecl, error) {
	if err := s.waitReady(ctx); err != nil {
		return nil, err
	}
	s.opMu.Lock()
	locale := s.locale
	if locale == "" && host != nil {
		locale = host.Locale()
	}
	effort := s.settings.EffectiveDefaultEffort()
	s.opMu.Unlock()
	return buildCommandDecls(locale, effort), nil
}

func (s *reviewService) handleBriefTool(ctx context.Context, run pluginsdk.ToolRun) (pluginapi.ToolResult, error) {
	if err := s.waitReady(ctx); err != nil {
		return pluginapi.ToolResult{}, err
	}
	s.opMu.Lock()
	locale := s.locale
	if locale == "" && run.Host != nil {
		locale = run.Host.Locale()
	}
	s.opMu.Unlock()
	txt := textsForLocale(locale)

	sid := strings.TrimSpace(run.Call.SessionID)
	if sid == "" {
		return pluginapi.ToolResult{
			Content: "review_brief requires an active sessionId.",
			IsError: true,
			Summary: txt.briefFailed,
		}, nil
	}

	sess, err := run.Sessions().Get(ctx, sid)
	if err != nil {
		return pluginapi.ToolResult{
			Content: "Failed to verify session context: " + err.Error(),
			IsError: true,
			Summary: txt.briefFailed,
		}, nil
	}
	if !sess.IsTopLevel {
		return pluginapi.ToolResult{
			Content: "review_brief is only available in top-level sessions.",
			IsError: true,
			Summary: txt.briefTopLevelOnly,
		}, nil
	}

	in, err := ParseBriefInput(run.Call.Input)
	if err != nil {
		return pluginapi.ToolResult{
			Content:    "Invalid review_brief arguments: " + err.Error(),
			IsError:    true,
			Summary:    txt.briefInvalidArgs,
			Uneventful: true,
		}, nil
	}

	utterances := NormalizeUtterances(sess.UserUtterances)
	var approvedPlan *ApprovedPlanSummary
	if strings.TrimSpace(sess.ApprovedPlanTitle) != "" ||
		strings.TrimSpace(sess.ApprovedPlanFile) != "" ||
		strings.TrimSpace(sess.ApprovedPlanBody) != "" ||
		strings.TrimSpace(sess.ApprovedPlanNotes) != "" {
		approvedPlan = &ApprovedPlanSummary{
			Title: strings.TrimSpace(sess.ApprovedPlanTitle),
			File:  strings.TrimSpace(sess.ApprovedPlanFile),
			Plan:  strings.TrimSpace(sess.ApprovedPlanBody),
			Notes: strings.TrimSpace(sess.ApprovedPlanNotes),
		}
	}

	markdown := RenderIntentMarkdown(in, utterances, approvedPlan)
	writtenPath, err := writeScratchIntent(ctx, run.Host, run.Call.CallID, sid, markdown)
	if err != nil {
		return pluginapi.ToolResult{
			Content: "Failed to write review brief: " + err.Error(),
			IsError: true,
			Summary: txt.briefFailed,
		}, nil
	}

	callID := strings.TrimSpace(run.Call.CallID)
	det := BriefDetails{
		CallID:         callID,
		Path:           writtenPath,
		RelPath:        IntentRelPath,
		SessionID:      sid,
		Background:     in.Background,
		Decisions:      in.Decisions,
		Implementation: in.Implementation,
		Files:          in.Files,
		FileCount:      len(in.Files),
		OutOfScope:     in.OutOfScope,
		Unverified:     in.Unverified,
		Focus:          in.Focus,
		UserUtterances: len(utterances),
		BytesWritten:   len(markdown),
	}
	if approvedPlan != nil {
		det.HasApprovedPlan = true
		det.ApprovedPlanTitle = approvedPlan.Title
		det.ApprovedPlanFile = filepath.ToSlash(approvedPlan.File)
	}
	detJSON, err := json.Marshal(det)
	if err != nil {
		return pluginapi.ToolResult{}, pluginapi.NewError(pluginapi.CodeInvalidResult, "failed to encode review brief details")
	}

	s.opMu.Lock()
	if s.host == nil && run.Host != nil {
		s.host = run.Host
	}
	s.briefs[sid] = det
	if callID != "" {
		s.briefsByCall[briefCallKey(sid, callID)] = det
	}
	// 因为 review/intent.md 已原子写盘成功，开始页条目发布失败仅降级跳过缓存标记，不阻断工具主链路返回。
	if pubErr := s.publishStartPaneItemLocked(ctx, run.Host, sid, det); pubErr == nil {
		s.publishedItems[sid] = startPaneItemID(sid)
	}
	s.opMu.Unlock()

	s.publishBriefCardsForSession(ctx, run.Host, sid, run.Call.CallID, det)

	var msg strings.Builder
	msg.WriteString(fmt.Sprintf("Review brief written to `%s` (%d bytes, %d files listed", det.Path, det.BytesWritten, det.FileCount))
	if det.UserUtterances > 0 {
		msg.WriteString(fmt.Sprintf(", %d user utterances attached", det.UserUtterances))
	}
	if det.HasApprovedPlan {
		msg.WriteString(", approved plan attached")
	}
	msg.WriteString("). Same-lineage review/verify subagents can read this path directly via scratch lineage directories.")

	return pluginapi.ToolResult{
		Content: msg.String(),
		Summary: briefSummaryText(txt, det.FileCount),
		Details: detJSON,
	}, nil
}

func (s *reviewService) handleReviewCommand(ctx context.Context, cmdReq pluginapi.CommandExecRequest, host *pluginsdk.Host) (pluginapi.CommandExecResponse, error) {
	if err := s.waitReady(ctx); err != nil {
		return pluginapi.CommandExecResponse{}, err
	}
	s.opMu.Lock()
	locale := s.locale
	if locale == "" && host != nil {
		locale = host.Locale()
	}
	defaultEffort := s.settings.EffectiveDefaultEffort()
	s.opMu.Unlock()
	txt := textsForLocale(locale)

	req, err := ParseCommand(cmdReq.Args, defaultEffort)
	if err != nil {
		return pluginapi.CommandExecResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, txt.invalidArgsPrefix+err.Error())
	}

	sid := strings.TrimSpace(cmdReq.SessionID)
	role, err := resolveSessionRole(ctx, host, sid)
	if err != nil {
		return pluginapi.CommandExecResponse{}, err
	}

	var (
		tools      []ToolMetaLite
		scratchDir string
	)
	if role == SessionRoleMain {
		tools, err = fetchSessionTools(ctx, host, sid)
		if err != nil {
			return pluginapi.CommandExecResponse{}, err
		}
		scratchDir = fetchSessionScratchDir(ctx, host, sid)
	}

	qualifiedTool := QualifiedBriefToolName
	if pid := strings.TrimSpace(s.pluginID); pid != "" {
		qualifiedTool = pid + "/" + BriefToolName
	}

	plan := PlanReview(PromptOptions{
		Request:       req,
		Tools:         tools,
		ScratchDir:    scratchDir,
		SessionRole:   role,
		BriefToolName: qualifiedTool,
	})
	if plan.Blocked {
		notice := plan.Notice
		switch plan.Reason {
		case BlockReasonNoDelegate:
			notice = txt.delegateRequiredNotice
		case BlockReasonSubagentSession:
			notice = txt.subagentSessionRejected
		}
		blockedData, err := json.Marshal(struct {
			Blocked   bool   `json:"blocked"`
			Reason    string `json:"reason"`
			ToastType string `json:"toastType"`
		}{
			Blocked:   true,
			Reason:    plan.Reason,
			ToastType: "error",
		})
		if err != nil {
			return pluginapi.CommandExecResponse{}, pluginapi.NewError(pluginapi.CodeInvalidResult, "failed to encode blocked review result")
		}
		return pluginapi.CommandExecResponse{
			Handled: true,
			Output:  notice,
			Data:    blockedData,
		}, nil
	}

	execData, err := json.Marshal(struct {
		AutoSubmit bool   `json:"autoSubmit"`
		Effort     string `json:"effort,omitempty"`
	}{
		AutoSubmit: true,
		Effort:     string(req.Effort),
	})
	if err != nil {
		return pluginapi.CommandExecResponse{}, pluginapi.NewError(pluginapi.CodeInvalidResult, "failed to encode review command result")
	}
	return pluginapi.CommandExecResponse{
		Handled: true,
		Prompt:  plan.Prompt,
		Data:    execData,
	}, nil
}

func writeScratchIntent(ctx context.Context, host *pluginsdk.Host, callID, sessionID, markdown string) (string, error) {
	if host == nil {
		return "", pluginapi.NewError(pluginapi.CodeProcessExited, "host transport is not initialized")
	}
	payload, err := json.Marshal(map[string]string{
		"name":    IntentRelPath,
		"content": markdown,
	})
	if err != nil {
		return "", pluginapi.NewError(pluginapi.CodeInvalidArgument, "failed to encode scratch.write payload")
	}
	res, err := host.Capability(ctx, pluginapi.CapScratchWrite, "write", callID, sessionID, payload)
	if err != nil {
		return "", err
	}
	var out struct {
		URI  string `json:"uri"`
		Path string `json:"path"`
	}
	if err := json.Unmarshal(res.Data, &out); err != nil {
		return "", pluginapi.NewError(pluginapi.CodeProtocolError, "failed to decode scratch.write result")
	}
	if p := strings.TrimSpace(out.Path); p != "" {
		return filepath.ToSlash(p), nil
	}
	if u := strings.TrimSpace(out.URI); u != "" {
		return u, nil
	}
	return IntentRelPath, nil
}

func resolveSessionRole(ctx context.Context, host *pluginsdk.Host, sessionID string) (SessionRole, error) {
	if host == nil || sessionID == "" {
		return SessionRoleMain, nil
	}
	payload, err := json.Marshal(map[string]string{"sessionId": sessionID})
	if err != nil {
		return SessionRoleMain, pluginapi.NewError(pluginapi.CodeInvalidArgument, "failed to encode sessions.read payload")
	}
	res, err := host.Capability(ctx, pluginapi.CapSessionsRead, "get", "", sessionID, payload)
	if err != nil {
		var perr *pluginapi.Error
		// 尚未落盘的新草稿会话在 store 中不存在时视为顶层主会话；取消/超时等传输错误继续向上返回。
		if errors.As(err, &perr) && perr.Code == pluginapi.CodeNotFound {
			return SessionRoleMain, nil
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return SessionRoleMain, err
		}
		return SessionRoleMain, nil
	}
	var resp struct {
		Session struct {
			ID         string `json:"id"`
			Owner      string `json:"owner,omitempty"`
			ParentID   string `json:"parentId,omitempty"`
			IsTopLevel bool   `json:"isTopLevel,omitempty"`
		} `json:"session"`
	}
	if err := json.Unmarshal(res.Data, &resp); err != nil {
		return SessionRoleMain, nil
	}
	if strings.TrimSpace(resp.Session.ID) == "" && strings.TrimSpace(resp.Session.Owner) == "" && strings.TrimSpace(resp.Session.ParentID) == "" {
		return SessionRoleMain, nil
	}
	if strings.EqualFold(strings.TrimSpace(resp.Session.Owner), sideChatOwnerID) {
		return SessionRoleSideChat, nil
	}
	if !resp.Session.IsTopLevel {
		return SessionRoleSubagent, nil
	}
	return SessionRoleMain, nil
}

func fetchSessionTools(ctx context.Context, host *pluginsdk.Host, sessionID string) ([]ToolMetaLite, error) {
	if host == nil {
		return nil, nil
	}
	var payload json.RawMessage
	if sessionID != "" {
		b, err := json.Marshal(map[string]string{"sessionId": sessionID})
		if err != nil {
			return nil, pluginapi.NewError(pluginapi.CodeInvalidArgument, "failed to encode tools.list payload")
		}
		payload = b
	} else {
		payload = json.RawMessage(`{}`)
	}
	res, err := host.Capability(ctx, pluginapi.CapToolsList, "list", "", sessionID, payload)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		// 若宿主未提供 tools.list 或无授权，回退空工具集让 PlanReview 返回明确的无 delegate 引导提示。
		return nil, nil
	}
	var resp struct {
		Tools []ToolMetaLite `json:"tools"`
	}
	if err := json.Unmarshal(res.Data, &resp); err != nil {
		return nil, nil
	}
	return resp.Tools, nil
}

func fetchSessionScratchDir(ctx context.Context, host *pluginsdk.Host, sessionID string) string {
	if host == nil || sessionID == "" {
		return ""
	}
	payload, err := json.Marshal(map[string]string{"sessionId": sessionID})
	if err != nil {
		return ""
	}
	res, err := host.Capability(ctx, pluginapi.CapSessionsRead, "scratchDir", "", sessionID, payload)
	if err != nil {
		return ""
	}
	var resp struct {
		ScratchDir string `json:"scratchDir"`
	}
	if json.Unmarshal(res.Data, &resp) != nil {
		return ""
	}
	return strings.TrimSpace(resp.ScratchDir)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
