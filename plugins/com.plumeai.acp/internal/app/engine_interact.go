// engine_interact.go 实现回合内反向交互桥接：
// 权限策略闸门→approval.request 审批卡与 elicitation/create→human.request 表单提问卡。
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/acp"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const maxSecurityWarningRunes = 512

func (s *turnStreamState) interactionContext(ctx context.Context) (context.Context, func()) {
	if ctx == nil {
		ctx = context.Background()
	}
	ictx, cancel := context.WithCancel(ctx)
	var stopInteract, stopTurn func() bool
	if s.interactCtx != nil {
		stopInteract = context.AfterFunc(s.interactCtx, cancel)
	}
	if s.ctx != nil && s.ctx != s.interactCtx {
		stopTurn = context.AfterFunc(s.ctx, cancel)
	}
	return ictx, func() {
		if stopInteract != nil {
			stopInteract()
		}
		if stopTurn != nil {
			stopTurn()
		}
		cancel()
	}
}

func (s *turnStreamState) isTurnCancelled() bool {
	if s.cancelCheck != nil && s.cancelCheck() {
		return true
	}
	if s.interactCtx != nil && s.interactCtx.Err() != nil {
		return true
	}
	return s.ctx != nil && s.ctx.Err() != nil
}

func (s *turnStreamState) handlePermission(ctx context.Context, req acp.PermissionRequest) acp.PermissionOutcome {
	if s.isTurnCancelled() || (ctx != nil && ctx.Err() != nil) {
		return acp.PermissionOutcome{Outcome: "cancelled"}
	}
	decision := acp.EvaluatePermission(req, s.evalCtx)
	switch decision.Decision {
	case "deny":
		return acp.PermissionOutcome{Outcome: "cancelled"}
	case "auto_approve":
		return acp.ValidateSelectedOption(req.Options, decision.OptionID)
	}

	warningText := extractSecurityWarningText(req)
	isMultiChoice := decision.Reason == "interaction_permission" || decision.Reason == "chooser_request" ||
		acp.IsChooserRequest(req.Options) || (s.evalCtx.Dialect != nil && s.evalCtx.Dialect.IsInteractionPermission(req))
	if isMultiChoice {
		return s.handleInteractiveChoicePermission(ctx, req, warningText)
	}

	title := "Antigravity 请求执行操作"
	action := "other"
	if req.ToolCall != nil {
		if t := strings.TrimSpace(req.ToolCall.Title); t != "" {
			title = t
		}
		if k := strings.TrimSpace(req.ToolCall.Kind); k != "" {
			action = k
		}
	}
	desc := fmt.Sprintf("策略判定需要确认（%s）", decision.Reason)
	if warningText != "" {
		desc = fmt.Sprintf("⚠️ 安全警告：%s\n\n（策略原因：%s）", warningText, decision.Reason)
	}
	detailMap := map[string]any{
		"reason":   decision.Reason,
		"toolCall": req.ToolCall,
		"options":  req.Options,
	}
	if warningText != "" {
		detailMap["securityWarning"] = warningText
	}
	details, _ := json.Marshal(detailMap)

	_, hasAlways := findOptionByKind(req.Options, "allow_always")
	subject := ""
	if hasAlways {
		subject = approvalSubject(req, action, title)
	}

	ictx, cleanup := s.interactionContext(ctx)
	defer cleanup()
	res, err := s.run.Approve(ictx, pluginsdk.ApproveRequest{
		Title:       title,
		Description: desc,
		Reason:      decision.Reason,
		Action:      action,
		Risk:        riskLevelForReason(decision.Reason),
		AllowAlways: hasAlways,
		Subject:     subject,
		Details:     details,
	})
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || s.isTurnCancelled() {
			return acp.PermissionOutcome{Outcome: "cancelled"}
		}
		if rej, ok := findOptionByKind(req.Options, "reject_once", "reject"); ok {
			return acp.ValidateSelectedOption(req.Options, rej.OptionID)
		}
		return acp.PermissionOutcome{Outcome: "cancelled"}
	}
	if !res.Approved {
		if s.isTurnCancelled() {
			return acp.PermissionOutcome{Outcome: "cancelled"}
		}
		if rej, ok := findOptionByKind(req.Options, "reject_once", "reject"); ok {
			return acp.ValidateSelectedOption(req.Options, rej.OptionID)
		}
		return acp.PermissionOutcome{Outcome: "cancelled"}
	}
	if res.Always {
		if opt, ok := findOptionByKind(req.Options, "allow_always"); ok {
			return acp.ValidateSelectedOption(req.Options, opt.OptionID)
		}
	}
	if opt, ok := findOptionByKind(req.Options, "allow_once", "allow"); ok {
		return acp.ValidateSelectedOption(req.Options, opt.OptionID)
	}
	return acp.PermissionOutcome{Outcome: "cancelled"}
}

func approvalSubject(req acp.PermissionRequest, action, title string) string {
	if req.ToolCall != nil {
		if len(req.ToolCall.Locations) > 0 && strings.TrimSpace(req.ToolCall.Locations[0].Path) != "" {
			return truncateRunes(req.ToolCall.Locations[0].Path, 120)
		}
		for _, k := range []string{"command", "CommandLine", "command_line", "path", "file_path", "Path", "AbsolutePath"} {
			if v, ok := req.ToolCall.RawInput[k].(string); ok && strings.TrimSpace(v) != "" {
				return truncateRunes(v, 120)
			}
		}
	}
	if title != "" {
		return truncateRunes(title, 120)
	}
	return action
}

func (s *turnStreamState) handleInteractiveChoicePermission(ctx context.Context, req acp.PermissionRequest, warningText string) acp.PermissionOutcome {
	if s.isTurnCancelled() || (ctx != nil && ctx.Err() != nil) {
		return acp.PermissionOutcome{Outcome: "cancelled"}
	}
	labels := make([]string, 0, len(req.Options))
	labelToOptionID := make(map[string]string, len(req.Options))
	usedLabel := make(map[string]int, len(req.Options))
	for _, opt := range req.Options {
		lbl := strings.TrimSpace(opt.Name)
		if lbl == "" {
			lbl = opt.OptionID
		}
		if count := usedLabel[lbl]; count > 0 {
			lbl = fmt.Sprintf("%s (%s)", lbl, opt.OptionID)
		}
		usedLabel[lbl]++
		labels = append(labels, lbl)
		labelToOptionID[lbl] = opt.OptionID
	}
	question := "Antigravity 需要你选择一个操作选项："
	if req.ToolCall != nil && strings.TrimSpace(req.ToolCall.Title) != "" {
		question = strings.TrimSpace(req.ToolCall.Title)
	}
	if warningText != "" {
		question = fmt.Sprintf("⚠️ 安全警告：%s\n\n%s", warningText, question)
	}
	ictx, cleanup := s.interactionContext(ctx)
	defer cleanup()
	res, err := s.run.AskHuman(ictx, pluginsdk.AskHumanRequest{
		Question:      question,
		Options:       labels,
		SelectionMode: "single",
	})
	if err != nil || res.Declined || res.Skipped || !res.Answered {
		return acp.PermissionOutcome{Outcome: "cancelled"}
	}
	ans := strings.TrimSpace(res.Answer)
	if ans == "" && len(res.Answers) > 0 {
		ans = strings.TrimSpace(res.Answers[0])
	}
	if optID, ok := labelToOptionID[ans]; ok {
		return acp.ValidateSelectedOption(req.Options, optID)
	}
	// 兼容直接返回 optionId 的测试或宿主实现。
	return acp.ValidateSelectedOption(req.Options, ans)
}

func (s *turnStreamState) handleElicitation(ctx context.Context, req acp.ElicitationRequest) acp.ElicitationResult {
	if s.isTurnCancelled() || (ctx != nil && ctx.Err() != nil) {
		return acp.ElicitationResult{Action: "cancel"}
	}
	questions := antigravity.ParseElicitationQuestions(req)
	if len(questions) == 0 {
		return acp.ElicitationResult{Action: "cancel"}
	}
	ictx, cleanup := s.interactionContext(ctx)
	defer cleanup()
	answers := make(map[string]antigravity.ElicitationAnswer, len(questions))
	for _, q := range questions {
		if s.isTurnCancelled() || ictx.Err() != nil {
			return acp.ElicitationResult{Action: "cancel"}
		}
		prompt := q.Prompt
		selMode := ""
		if len(q.Options) > 0 {
			if q.MultiSelect {
				selMode = "multi"
				prompt += "\n（可多选，多个选项请用逗号分隔）"
			} else {
				selMode = "single"
			}
		}
		res, err := s.run.AskHuman(ictx, pluginsdk.AskHumanRequest{
			Question:         prompt,
			Options:          q.Options,
			SelectionMode:    selMode,
			AllowCustomInput: q.AllowOther,
			AllowSkip:        !q.Required,
		})
		if err != nil || s.isTurnCancelled() {
			return acp.ElicitationResult{Action: "cancel"}
		}
		if res.Skipped {
			if !q.Required {
				continue
			}
			return acp.ElicitationResult{Action: "decline"}
		}
		if res.Declined || !res.Answered {
			return acp.ElicitationResult{Action: "decline"}
		}
		if q.MultiSelect && len(res.Answers) > 0 {
			ans := buildMultiSelectFromAnswers(q, res.Answers)
			if q.MinItems > 0 && len(ans.Choices) < q.MinItems && strings.TrimSpace(ans.Custom) == "" {
				return acp.ElicitationResult{Action: "decline"}
			}
			answers[q.ID] = ans
			continue
		}
		val := strings.TrimSpace(res.Answer)
		if val == "" && len(res.Answers) > 0 {
			val = strings.TrimSpace(res.Answers[0])
		}
		if val == "" && !q.Required {
			continue
		}
		if q.MultiSelect {
			ans := parseMultiSelectElicitationAnswer(q, val)
			if q.MinItems > 0 && len(ans.Choices) < q.MinItems && strings.TrimSpace(ans.Custom) == "" {
				return acp.ElicitationResult{Action: "decline"}
			}
			answers[q.ID] = ans
			continue
		}
		if q.Type == "boolean" {
			answers[q.ID] = antigravity.ElicitationAnswer{Choice: normalizeBoolChoice(val)}
			continue
		}
		if canonical, ok := q.ResolveChoiceValue(val); ok {
			answers[q.ID] = antigravity.ElicitationAnswer{Choice: canonical}
		} else {
			if q.MinLength > 0 && len([]rune(val)) < q.MinLength {
				return acp.ElicitationResult{Action: "decline"}
			}
			answers[q.ID] = antigravity.ElicitationAnswer{Custom: val}
		}
	}
	return acp.ElicitationResult{
		Action:  "accept",
		Content: antigravity.BuildElicitationContent(questions, answers),
	}
}

func buildMultiSelectFromAnswers(q antigravity.ElicitationQuestion, rawAnswers []string) antigravity.ElicitationAnswer {
	var choices, customs []string
	seen := map[string]bool{}
	for _, item := range rawAnswers {
		part := strings.TrimSpace(item)
		if part == "" {
			continue
		}
		if canonical, ok := q.ResolveChoiceValue(part); ok {
			if !seen[canonical] {
				seen[canonical] = true
				choices = append(choices, canonical)
			}
		} else {
			customs = append(customs, part)
		}
	}
	if q.MaxItems > 0 && len(choices) > q.MaxItems {
		choices = choices[:q.MaxItems]
	}
	return antigravity.ElicitationAnswer{
		Choices: choices,
		Custom:  strings.Join(customs, ", "),
	}
}

func parseMultiSelectElicitationAnswer(q antigravity.ElicitationQuestion, raw string) antigravity.ElicitationAnswer {
	if canonical, ok := q.ResolveChoiceValue(raw); ok {
		return antigravity.ElicitationAnswer{Choices: []string{canonical}}
	}
	var choices, customs []string
	seen := map[string]bool{}
	for _, part := range splitCommaList(raw) {
		if canonical, ok := q.ResolveChoiceValue(part); ok {
			if !seen[canonical] {
				seen[canonical] = true
				choices = append(choices, canonical)
			}
		} else if part != "" {
			customs = append(customs, part)
		}
	}
	if q.MaxItems > 0 && len(choices) > q.MaxItems {
		choices = choices[:q.MaxItems]
	}
	return antigravity.ElicitationAnswer{
		Choices: choices,
		Custom:  strings.Join(customs, ", "),
	}
}

func splitCommaList(raw string) []string {
	normalized := strings.ReplaceAll(raw, "，", ",")
	parts := strings.Split(normalized, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func normalizeBoolChoice(val string) string {
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "true", "yes", "1", "是":
		return "true"
	case "false", "no", "0", "否":
		return "false"
	default:
		return strings.TrimSpace(val)
	}
}

func (s *turnStreamState) handlePlanUpdate(upd acp.RawSessionUpdate, removed bool) {
	var todos []map[string]any
	if removed {
		todos = []map[string]any{}
	} else {
		for _, k := range []string{"entries", "steps", "items", "todos"} {
			if raw, exists := upd[k]; exists {
				if parsed := antigravity.ConvertStepsToTodos(raw); len(parsed) > 0 {
					todos = parsed
					break
				}
			}
		}
		if len(todos) == 0 {
			return
		}
	}
	s.mu.Lock()
	s.planSeq++
	callID := fmt.Sprintf("plan-%d", s.planSeq)
	s.mu.Unlock()
	rawIn, _ := json.Marshal(map[string]any{"todos": todos})
	s.emit(pluginapi.EngineTurnEvent{Kind: "tool_use_start", ToolCallID: callID, ToolName: "todo_write"})
	s.emit(pluginapi.EngineTurnEvent{Kind: "tool_start", ToolCallID: callID, ToolName: "todo_write", ToolInput: rawIn})
	s.emit(pluginapi.EngineTurnEvent{Kind: "tool_done", ToolCallID: callID, ToolName: "todo_write", ToolInput: rawIn})
}
