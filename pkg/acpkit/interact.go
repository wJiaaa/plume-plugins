// interact.go 实现 ACP 入站权限请求与表单征询向 Plume 宿主 approval.request / human.request 的统一桥接。
package acpkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

// TurnActor 抽象宿主回合级审批与人工提问能力（pluginsdk.EngineTurnRun 天然满足此接口）。
type TurnActor interface {
	Approve(ctx context.Context, req pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error)
	AskHuman(ctx context.Context, req pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error)
}

// BridgePermission 执行策略评估并在需人工决策时桥接至宿主 Approve 或 AskHuman（选择器/交互场景）。
func BridgePermission(ctx context.Context, actor TurnActor, req PermissionRequest, evalCtx PermissionEvalContext) PermissionOutcome {
	if ctx != nil && ctx.Err() != nil {
		return PermissionOutcome{Outcome: "cancelled"}
	}
	evalFn := evalCtx.Evaluate
	if evalFn == nil {
		evalFn = EvaluatePermission
	}
	decision := evalFn(req, evalCtx)
	switch decision.Decision {
	case "auto_approve":
		return ValidateSelectedOption(req.Options, decision.OptionID)
	case "deny":
		if decision.OptionID != "" {
			return ValidateSelectedOption(req.Options, decision.OptionID)
		}
		return PermissionOutcome{Outcome: "cancelled"}
	}
	if actor == nil {
		return PermissionOutcome{Outcome: "cancelled"}
	}
	dialect := evalCtx.Dialect
	if dialect == nil {
		dialect = BaseDialect{}
	}
	warnFn := evalCtx.WarningText
	if warnFn == nil {
		warnFn = ExtractSecurityWarningText
	}
	warningText := truncateRunesCompact(warnFn(req), 512)
	if IsChooserRequest(req.Options) || dialect.IsInteractionPermission(req) {
		return bridgePermissionChooser(ctx, actor, req, warningText)
	}

	title := "ACP Permission Request"
	action := "other"
	if req.ToolCall != nil {
		if t := strings.TrimSpace(req.ToolCall.Title); t != "" {
			title = t
		}
		if k := strings.TrimSpace(req.ToolCall.Kind); k != "" {
			action = k
		}
	}
	desc := decision.Reason
	if warningText != "" {
		desc = fmt.Sprintf("Security warning: %s\n\n(%s)", warningText, decision.Reason)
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

	allowOnce, hasOnce := findPermissionOption(req.Options, "allow_once", "allow")
	allowAlways, hasAlways := findPermissionOption(req.Options, "allow_always")
	rejectOpt, hasReject := findPermissionOption(req.Options, "reject_once", "reject_always", "reject")
	subject := ""
	if hasAlways {
		subject = permissionApprovalSubject(req, action, title)
	}
	risk := decision.Risk
	if risk == "" {
		risk = inferPermissionRisk(decision.Reason)
	}

	res, err := actor.Approve(ctx, pluginsdk.ApproveRequest{
		Title:       title,
		Description: desc,
		Reason:      decision.Reason,
		Action:      action,
		Risk:        risk,
		AllowAlways: hasAlways,
		Subject:     subject,
		Details:     details,
	})
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || (ctx != nil && ctx.Err() != nil) {
			return PermissionOutcome{Outcome: "cancelled"}
		}
		if hasReject {
			return ValidateSelectedOption(req.Options, rejectOpt.OptionID)
		}
		return PermissionOutcome{Outcome: "cancelled"}
	}
	if !res.Approved {
		if ctx != nil && ctx.Err() != nil {
			return PermissionOutcome{Outcome: "cancelled"}
		}
		if hasReject {
			return ValidateSelectedOption(req.Options, rejectOpt.OptionID)
		}
		return PermissionOutcome{Outcome: "cancelled"}
	}
	if res.Always && hasAlways {
		return ValidateSelectedOption(req.Options, allowAlways.OptionID)
	}
	if hasOnce {
		return ValidateSelectedOption(req.Options, allowOnce.OptionID)
	}
	if hasAlways {
		return ValidateSelectedOption(req.Options, allowAlways.OptionID)
	}
	return PermissionOutcome{Outcome: "cancelled"}
}

func bridgePermissionChooser(ctx context.Context, actor TurnActor, req PermissionRequest, warningText string) PermissionOutcome {
	labels := make([]string, 0, len(req.Options))
	byLabel := make(map[string]string, len(req.Options))
	usedLabel := make(map[string]int, len(req.Options))
	for _, opt := range req.Options {
		lbl := strings.TrimSpace(opt.Name)
		if lbl == "" {
			lbl = opt.OptionID
		}
		if usedLabel[lbl] > 0 {
			lbl = fmt.Sprintf("%s (%s)", lbl, opt.OptionID)
		}
		usedLabel[lbl]++
		labels = append(labels, lbl)
		byLabel[lbl] = opt.OptionID
	}
	question := "Select an option for the ACP agent"
	if req.ToolCall != nil && strings.TrimSpace(req.ToolCall.Title) != "" {
		question = strings.TrimSpace(req.ToolCall.Title)
	}
	if warningText != "" {
		question = fmt.Sprintf("Security warning: %s\n\n%s", warningText, question)
	}
	res, err := actor.AskHuman(ctx, pluginsdk.AskHumanRequest{
		Question:      question,
		Options:       labels,
		SelectionMode: "single",
		AllowSkip:     true,
	})
	if err != nil || !res.Answered || res.Declined || res.Skipped {
		return PermissionOutcome{Outcome: "cancelled"}
	}
	ans := strings.TrimSpace(res.Answer)
	if ans == "" && len(res.Answers) > 0 {
		ans = strings.TrimSpace(res.Answers[0])
	}
	if optID, ok := byLabel[ans]; ok {
		return ValidateSelectedOption(req.Options, optID)
	}
	return ValidateSelectedOption(req.Options, ans)
}

// BridgeElicitation 逐题调用宿主 AskHuman 收集表单输入并构造标准 ElicitationResult（多选模式使用宿主契约 "multi"）。
func BridgeElicitation(ctx context.Context, actor TurnActor, req ElicitationRequest) ElicitationResult {
	if actor == nil || (ctx != nil && ctx.Err() != nil) {
		return ElicitationResult{Action: "cancel"}
	}
	questions := ParseElicitationQuestions(req)
	if len(questions) == 0 {
		msg := strings.TrimSpace(req.Message)
		if msg == "" {
			return ElicitationResult{Action: "cancel"}
		}
		res, err := actor.AskHuman(ctx, pluginsdk.AskHumanRequest{
			Question:         msg,
			AllowCustomInput: true,
			AllowSkip:        true,
		})
		if err != nil || (ctx != nil && ctx.Err() != nil) {
			return ElicitationResult{Action: "cancel"}
		}
		if res.Declined {
			return ElicitationResult{Action: "decline"}
		}
		if !res.Answered || res.Skipped {
			return ElicitationResult{Action: "cancel"}
		}
		return ElicitationResult{Action: "accept", Content: map[string]any{"answer": strings.TrimSpace(res.Answer)}}
	}

	answers := make(map[string]ElicitationAnswer, len(questions))
	for _, q := range questions {
		if ctx != nil && ctx.Err() != nil {
			return ElicitationResult{Action: "cancel"}
		}
		selMode := ""
		if len(q.Options) > 0 {
			if q.MultiSelect {
				selMode = "multi"
			} else {
				selMode = "single"
			}
		}
		res, err := actor.AskHuman(ctx, pluginsdk.AskHumanRequest{
			Question:         q.Prompt,
			Options:          q.Options,
			SelectionMode:    selMode,
			AllowCustomInput: q.AllowOther,
			AllowSkip:        !q.Required,
		})
		if err != nil || (ctx != nil && ctx.Err() != nil) {
			return ElicitationResult{Action: "cancel"}
		}
		if res.Skipped {
			if !q.Required {
				continue
			}
			return ElicitationResult{Action: "decline"}
		}
		if res.Declined || !res.Answered {
			return ElicitationResult{Action: "decline"}
		}
		ans, valid := decodeElicitationQuestionAnswer(q, res)
		if !valid {
			return ElicitationResult{Action: "decline"}
		}
		if ans != nil {
			answers[q.ID] = *ans
		}
	}
	return ElicitationResult{Action: "accept", Content: BuildElicitationContent(questions, answers)}
}

func decodeElicitationQuestionAnswer(q ElicitationQuestion, res pluginsdk.AskHumanResult) (*ElicitationAnswer, bool) {
	if q.MultiSelect {
		var ans ElicitationAnswer
		if len(res.Answers) > 0 {
			ans = splitMultiSelectAnswers(q, res.Answers)
		} else {
			val := strings.TrimSpace(res.Answer)
			if val == "" && !q.Required {
				return nil, true
			}
			if canonical, ok := q.ResolveChoiceValue(val); ok {
				ans = ElicitationAnswer{Choices: []string{canonical}}
			} else {
				ans = splitMultiSelectAnswers(q, splitMultiAnswerTokens(val))
			}
		}
		if q.MinItems > 0 && len(ans.Choices) < q.MinItems && strings.TrimSpace(ans.Custom) == "" {
			return nil, false
		}
		return &ans, true
	}

	val := strings.TrimSpace(res.Answer)
	if val == "" && len(res.Answers) > 0 {
		val = strings.TrimSpace(res.Answers[0])
	}
	if val == "" && !q.Required {
		return nil, true
	}
	if q.Type == "boolean" {
		return &ElicitationAnswer{Choice: normalizeBoolAnswer(val)}, true
	}
	if canonical, ok := q.ResolveChoiceValue(val); ok {
		return &ElicitationAnswer{Choice: canonical}, true
	}
	if q.MinLength > 0 && len([]rune(val)) < q.MinLength {
		return nil, false
	}
	return &ElicitationAnswer{Custom: val}, true
}

func splitMultiSelectAnswers(q ElicitationQuestion, rawItems []string) ElicitationAnswer {
	var choices, customs []string
	seen := map[string]bool{}
	for _, item := range rawItems {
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
	return ElicitationAnswer{Choices: choices, Custom: strings.Join(customs, ", ")}
}

func splitMultiAnswerTokens(raw string) []string {
	// i18n-exempt: 解析多选文本时兼容全角逗号分隔符，非 UI 展示文案。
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

func permissionApprovalSubject(req PermissionRequest, action, title string) string {
	if req.ToolCall != nil {
		if len(req.ToolCall.Locations) > 0 && strings.TrimSpace(req.ToolCall.Locations[0].Path) != "" {
			return truncateRunesCompact(req.ToolCall.Locations[0].Path, 120)
		}
		for _, k := range []string{"command", "CommandLine", "command_line", "path", "file_path", "Path", "AbsolutePath"} {
			if v, ok := req.ToolCall.RawInput[k].(string); ok && strings.TrimSpace(v) != "" {
				return truncateRunesCompact(v, 120)
			}
		}
	}
	if title != "" {
		return truncateRunesCompact(title, 120)
	}
	return action
}

func inferPermissionRisk(reason string) string {
	low := strings.ToLower(reason)
	if strings.Contains(low, "security") || strings.Contains(low, "sensitive") ||
		strings.Contains(low, "outside workspace") || strings.Contains(low, "command execution") {
		return "high"
	}
	return "medium"
}

func truncateRunesCompact(s string, max int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= max {
		return string(r)
	}
	if max <= 1 {
		return string(r[:max])
	}
	return string(r[:max-1]) + "..."
}
