// interact.go 实现 ACP 入站征询（elicitation/create form 与 url 模式）与多选器交互向 Plume 宿主 human.request 的统一桥接，
// 并提供安全警告元数据提取、选项合法性校验、审批卡片展示辅助、子代理归属前缀与宿主回合能力接口 TurnActor。
package acpkit

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	maxWarningMetaDepth    = 4
	maxWarningDisplayRunes = 512
)

// TurnActor 抽象宿主回合级审批与人工提问能力（pluginsdk.EngineTurnRun 天然满足此接口）。
type TurnActor interface {
	Approve(ctx context.Context, req pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error)
	AskHuman(ctx context.Context, req pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error)
}

// IsChooserRequest 判定权限选项是否为多选器（allow_once >= 2 或 allow >= 2）：
// Qwen 常规审批的双 allow_always（Project/User 作用域拆分）不误转为 Chooser，同时完整保留 exit_plan_mode 4 选 1。
func IsChooserRequest(options []PermissionOption) bool {
	if len(options) < 2 {
		return false
	}
	allowOnceCount := 0
	allowCount := 0
	for _, opt := range options {
		switch strings.ToLower(strings.TrimSpace(opt.Kind)) {
		case "allow_once":
			allowOnceCount++
			if allowOnceCount >= 2 {
				return true
			}
		case "allow":
			allowCount++
			if allowCount >= 2 {
				return true
			}
		}
	}
	return false
}

// ValidateSelectedOption 强校验选中的 optionId 必须存在于原始 options，否则 fail-closed 返回 cancelled。
func ValidateSelectedOption(options []PermissionOption, optionID string) PermissionOutcome {
	if optionID == "" {
		return PermissionOutcome{Outcome: "cancelled"}
	}
	for _, opt := range options {
		if opt.OptionID == optionID {
			return PermissionOutcome{Outcome: "selected", OptionID: optionID}
		}
	}
	return PermissionOutcome{Outcome: "cancelled"}
}

func validateOutcomePreserveExtra(options []PermissionOption, raw PermissionOutcome) PermissionOutcome {
	if raw.Outcome != "selected" {
		return PermissionOutcome{Outcome: "cancelled"}
	}
	out := ValidateSelectedOption(options, raw.OptionID)
	if out.Outcome == "selected" {
		out.Meta = raw.Meta
		out.ExtraFields = raw.ExtraFields
	}
	return out
}

func bridgePermissionChooser(ctx context.Context, actor TurnActor, req PermissionRequest, tc *ToolCall, warningText string) PermissionOutcome {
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
	if tc != nil && strings.TrimSpace(tc.Title) != "" {
		question = strings.TrimSpace(tc.Title)
	} else if strings.TrimSpace(req.Title) != "" {
		question = strings.TrimSpace(req.Title)
	}
	if warningText != "" {
		question = fmt.Sprintf("Security warning: %s\n\n%s", warningText, question)
	}
	_, subLabel, hasSub := subagentRouteLabel(ctx, req.Meta)
	question = prefixSubagentText(question, subLabel, hasSub)

	askReq := enginekit.BuildSingleAskHumanRequest(enginekit.SingleAskHumanSpec{
		Question:  question,
		Options:   labels,
		AllowSkip: true,
	})
	res, err := actor.AskHuman(ctx, askReq)
	parsed := enginekit.ParseSingleAskHumanResult(askReq, res)
	if err != nil || !parsed.Answered || parsed.Dismissed || parsed.Skipped || parsed.Expired {
		return PermissionOutcome{Outcome: "cancelled"}
	}
	ans := parsed.First
	if optID, ok := byLabel[ans]; ok {
		return ValidateSelectedOption(req.Options, optID)
	}
	return ValidateSelectedOption(req.Options, ans)
}

// ExtractSecurityWarningText 提取 req / toolCall / subject / options 元数据中携带的安全警告文本。
func ExtractSecurityWarningText(req PermissionRequest) string {
	var parts []string
	seen := map[string]bool{}
	collect := func(meta map[string]any) {
		_, texts := walkSecurityWarningMeta(meta, 0)
		for _, s := range texts {
			if !seen[s] {
				seen[s] = true
				parts = append(parts, s)
			}
		}
	}
	collect(req.Meta)
	if req.ToolCall != nil {
		collect(req.ToolCall.Meta)
	}
	if req.Subject != nil && req.Subject.Command != nil {
		collect(req.Subject.Command.Meta)
	}
	for _, opt := range req.Options {
		collect(opt.Meta)
	}
	return strings.Join(parts, "\n")
}

// HasSecurityWarning 报告权限请求的任一元数据包中是否携带安全警告标志（如 agy.security.warning）。
func HasSecurityWarning(req PermissionRequest) bool {
	check := func(meta map[string]any) bool {
		found, _ := walkSecurityWarningMeta(meta, 0)
		return found
	}
	if check(req.Meta) ||
		(req.ToolCall != nil && check(req.ToolCall.Meta)) ||
		(req.Subject != nil && req.Subject.Command != nil && check(req.Subject.Command.Meta)) {
		return true
	}
	for _, opt := range req.Options {
		if check(opt.Meta) {
			return true
		}
	}
	return false
}

func walkSecurityWarningMeta(meta map[string]any, depth int) (bool, []string) {
	if depth > maxWarningMetaDepth || len(meta) == 0 {
		return false, nil
	}
	found := false
	var texts []string
	for k, v := range meta {
		lk := strings.ToLower(k)
		if lk == "agy.security.warning" || strings.Contains(lk, "security.warning") {
			if v != nil && v != false && v != "" {
				found = true
			}
			switch x := v.(type) {
			case string:
				if t := strings.TrimSpace(x); t != "" {
					texts = append(texts, t)
				}
			case map[string]any:
				title := strings.TrimSpace(firstStringMap(x, "title"))
				msg := strings.TrimSpace(firstStringMap(x, "message", "detail", "reason"))
				if title != "" && msg != "" {
					texts = append(texts, title+": "+msg)
				} else if msg != "" {
					texts = append(texts, msg)
				} else if title != "" {
					texts = append(texts, title)
				}
			}
			continue
		}
		if sub, ok := v.(map[string]any); ok {
			subFound, subTexts := walkSecurityWarningMeta(sub, depth+1)
			if subFound {
				found = true
			}
			texts = append(texts, subTexts...)
		}
	}
	return found, texts
}

func mergeRequestToolCall(req PermissionRequest, tracker *ToolCallTracker) *ToolCall {
	base := req.ToolCall
	if base == nil && req.Subject != nil {
		base = req.Subject.ToolCall
	}
	if base != nil {
		return tracker.MergeWithRequest(base)
	}
	if tracker != nil && req.Subject != nil && req.Subject.Command != nil && strings.TrimSpace(req.Subject.Command.ToolCallID) != "" {
		if tracked, ok := tracker.Get(req.Subject.Command.ToolCallID); ok {
			return &tracked
		}
	}
	return nil
}

func resolvePermissionToolCallID(req PermissionRequest, tc *ToolCall) string {
	if tc != nil && strings.TrimSpace(tc.ToolCallID) != "" {
		return strings.TrimSpace(tc.ToolCallID)
	}
	if req.Subject != nil && req.Subject.Command != nil && strings.TrimSpace(req.Subject.Command.ToolCallID) != "" {
		return strings.TrimSpace(req.Subject.Command.ToolCallID)
	}
	return ""
}

func isInteractionToolCallID(toolCallID string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(toolCallID)), "interaction_")
}

func buildApprovalTitle(req PermissionRequest, tc *ToolCall, cmdText, toolName string) string {
	title := req.Title
	if strings.TrimSpace(title) == "" && tc != nil {
		title = tc.Title
	}
	// 若标题缺省或被线层解码去掉了命令尾随空白，则回填原样 verbatim 命令以防审批展示与执行字符不一致。
	if cmdText != "" && (strings.TrimSpace(title) == "" || strings.TrimSpace(title) == strings.TrimSpace(cmdText)) {
		return cmdText
	}
	if u, ok := UnwrapToolCallMetaMCP(tc); ok {
		trimmedTitle := strings.TrimSpace(title)
		if trimmedTitle == "" || IsMetaMCPToolName(trimmedTitle) || strings.EqualFold(trimmedTitle, u.CanonicalName) {
			return u.DisplayTitle
		}
	}
	if strings.TrimSpace(title) != "" {
		return title
	}
	if toolName != "" && toolName != "tool" {
		return toolName
	}
	return "ACP Permission Request"
}

func formatApprovalDescription(baseDesc, warningText string, persistentOnly bool) string {
	desc := strings.TrimSpace(baseDesc)
	if warningText != "" {
		if desc != "" {
			desc = fmt.Sprintf("Security warning: %s\n\n%s", warningText, desc)
		} else {
			desc = "Security warning: " + warningText
		}
	}
	if persistentOnly {
		note := "Agent only provides a persistent allow_always option (no single-use allow_once); explicit human confirmation required."
		if desc != "" {
			desc += "\n\n" + note
		} else {
			desc = note
		}
	}
	return desc
}

func extractApprovalCWD(req PermissionRequest, tc *ToolCall, fallback string) string {
	if req.Subject != nil && req.Subject.Command != nil && strings.TrimSpace(req.Subject.Command.CWD) != "" {
		return normalizeFileURIPath(req.Subject.Command.CWD)
	}
	if tc != nil && len(tc.RawInput) > 0 {
		for _, k := range []string{"cwd", "Cwd", "working_directory", "WorkingDirectory", "working_dir", "workingDir", "workdir"} {
			if s, ok := tc.RawInput[k].(string); ok && strings.TrimSpace(s) != "" {
				return normalizeFileURIPath(s)
			}
		}
	}
	return strings.TrimSpace(fallback)
}

func extractApprovalDiffPreview(tc *ToolCall, paths []string, op pluginsdk.ApproveOpKind) (path, oldText, newText string) {
	if tc == nil {
		return "", "", ""
	}
	updateMap := make(map[string]any, 2)
	if len(tc.Content) > 0 {
		updateMap["content"] = tc.Content
	}
	if tc.RawOutput != nil {
		updateMap["rawOutput"] = tc.RawOutput
	}
	if len(updateMap) > 0 {
		if diffs := ExtractToolDiffs(updateMap, paths...); len(diffs) > 0 {
			d := diffs[0]
			newVal := TruncateDiffText(enginekit.SanitizeUTF8(d.NewText), maxApprovalDiffBytes)
			if d.Deleted {
				newVal = ""
			}
			return d.Path, TruncateDiffText(enginekit.SanitizeUTF8(d.OldText), maxApprovalDiffBytes), newVal
		}
	}
	if op != pluginsdk.ApproveOpWrite || len(tc.RawInput) == 0 {
		return "", "", ""
	}
	norm := NormalizeToolInput(tc.RawInput)
	p := normalizeFileURIPath(strFromAny(norm["path"]))
	if p == "" && len(paths) > 0 {
		p = paths[0]
	}
	if p == "" {
		return "", "", ""
	}
	oldStr, hasOld := norm["old_string"].(string)
	newStr, hasNew := norm["new_string"].(string)
	if !hasNew {
		newStr, hasNew = norm["content"].(string)
	}
	if !hasOld && !hasNew {
		return "", "", ""
	}
	return p, TruncateDiffText(enginekit.SanitizeUTF8(oldStr), maxApprovalDiffBytes), TruncateDiffText(enginekit.SanitizeUTF8(newStr), maxApprovalDiffBytes)
}

func findPermissionOptionByKind(options []PermissionOption, kinds ...string) (PermissionOption, bool) {
	for _, wanted := range kinds {
		for _, opt := range options {
			if opt.OptionID != "" && strings.EqualFold(strings.TrimSpace(opt.Kind), wanted) {
				return opt, true
			}
		}
	}
	return PermissionOption{}, false
}

func permissionApprovalSubject(tc *ToolCall, action, title string) string {
	if tc != nil {
		if len(tc.Locations) > 0 && strings.TrimSpace(tc.Locations[0].Path) != "" {
			return truncateRunesCompact(tc.Locations[0].Path, 120)
		}
		if u, ok := UnwrapToolCallMetaMCP(tc); ok {
			if u.HasArguments {
				for _, k := range []string{"path", "file_path", "Path", "AbsolutePath", "url", "URL"} {
					if v, ok := u.Arguments[k].(string); ok && strings.TrimSpace(v) != "" {
						return truncateRunesCompact(u.CanonicalName+":"+v, 120)
					}
				}
			}
			return truncateRunesCompact(u.CanonicalName, 120)
		}
		for _, k := range []string{"path", "file_path", "Path", "AbsolutePath", "url", "URL"} {
			if v, ok := tc.RawInput[k].(string); ok && strings.TrimSpace(v) != "" {
				return truncateRunesCompact(v, 120)
			}
		}
	}
	if strings.TrimSpace(title) != "" {
		return truncateRunesCompact(title, 120)
	}
	return action
}

func firstRawStringMap(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func subagentRouteLabel(ctx context.Context, meta map[string]any) (string, string, bool) {
	var id, lbl string
	if rc, found := RouteContextFrom(ctx); found {
		id, lbl = strings.TrimSpace(rc.SubagentID), strings.TrimSpace(rc.SubagentLabel)
	} else if len(meta) > 0 {
		id = strings.TrimSpace(strFromAny(meta[MetaKeySubagentID]))
		lbl = strings.TrimSpace(strFromAny(meta[MetaKeySubagentLabel]))
	}
	if id == "" && lbl == "" {
		return "", "", false
	}
	if lbl == "" {
		lbl = shortSubagentID(id)
	}
	return id, lbl, true
}

func prefixSubagentVerbatim(text, subLabel string) string {
	prefix := fmt.Sprintf("[Subagent: %s]", sanitizeDisplayField(subLabel, 64))
	if strings.HasPrefix(text, prefix) {
		return text
	}
	if text == "" {
		return prefix
	}
	return prefix + " " + text
}

func prefixSubagentText(text, subLabel string, hasSub bool) string {
	if !hasSub {
		return text
	}
	return prefixSubagentVerbatim(strings.TrimSpace(text), subLabel)
}

func toolCallHasDiff(tc *ToolCall) bool {
	if tc == nil {
		return false
	}
	for _, item := range tc.Content {
		if m, ok := item.(map[string]any); ok {
			if strings.EqualFold(strings.TrimSpace(strFromAny(m["type"])), "diff") {
				return true
			}
			if sub, ok := m["content"].(map[string]any); ok && strings.EqualFold(strings.TrimSpace(strFromAny(sub["type"])), "diff") {
				return true
			}
		}
	}
	return false
}

func extractMCPConnectionID(req PermissionRequest, tc *ToolCall) string {
	fromMeta := func(meta map[string]any) string {
		if cid := firstStringMap(meta, "mcpConnectionId", "connectionId", "mcp_connection_id"); cid != "" {
			return cid
		}
		if sub, ok := meta["mcp"].(map[string]any); ok {
			return firstStringMap(sub, "connectionId", "mcpConnectionId")
		}
		return ""
	}
	if cid := fromMeta(req.Meta); cid != "" {
		return cid
	}
	if tc != nil {
		return fromMeta(tc.Meta)
	}
	return ""
}

// BridgeElicitation 将入站 ACP elicitation/create（支持 form 与 url 双模式）桥接至宿主 AskHuman：
// - url 模式经 BuildURLElicitationPrompt 按 pluginapi.ValidateAskHumanAction 安全校验外链；
// - form 模式在回包 accept 前经 ValidateElicitationContent 校验 required/minItems/maxItems/minLength，不合法返回 decline；
// - 命中子会话 RouteContext 时自动在提问前注入 [Subagent: <label>] 归属前缀。
func BridgeElicitation(ctx context.Context, actor TurnActor, req ElicitationRequest) ElicitationResult {
	if actor == nil || (ctx != nil && ctx.Err() != nil) {
		return ElicitationResult{Action: "cancel"}
	}
	_, subLabel, hasSub := subagentRouteLabel(ctx, req.Meta)

	mode := req.Mode
	if mode == "" && strings.TrimSpace(req.URL) != "" && len(req.RequestedSchema) == 0 {
		mode = ElicitationModeURL
	}
	if mode == ElicitationModeURL {
		return bridgeURLElicitation(ctx, actor, req, subLabel, hasSub)
	}

	questions := ParseElicitationQuestions(req)
	if len(questions) == 0 {
		msg := strings.TrimSpace(req.Message)
		if msg == "" {
			return ElicitationResult{Action: "cancel"}
		}
		askReq := enginekit.BuildSingleAskHumanRequest(enginekit.SingleAskHumanSpec{
			Question:         prefixSubagentText(msg, subLabel, hasSub),
			AllowCustomInput: true,
			AllowSkip:        true,
		})
		res, err := actor.AskHuman(ctx, askReq)
		parsed := enginekit.ParseSingleAskHumanResult(askReq, res)
		if err != nil || (ctx != nil && ctx.Err() != nil) || parsed.Expired {
			return ElicitationResult{Action: "cancel"}
		}
		if parsed.Dismissed {
			return ElicitationResult{Action: "decline"}
		}
		if !parsed.Answered || parsed.Skipped {
			return ElicitationResult{Action: "cancel"}
		}
		return ElicitationResult{Action: "accept", Content: map[string]any{"answer": parsed.First}}
	}

	answers := make(map[string]ElicitationAnswer, len(questions))
	for _, q := range questions {
		if ctx != nil && ctx.Err() != nil {
			return ElicitationResult{Action: "cancel"}
		}
		askReq := enginekit.BuildSingleAskHumanRequest(enginekit.SingleAskHumanSpec{
			Question:         prefixSubagentText(q.Prompt, subLabel, hasSub),
			Options:          q.Options,
			MultiSelect:      q.MultiSelect,
			AllowCustomInput: q.AllowOther,
			AllowSkip:        !q.Required,
		})
		res, err := actor.AskHuman(ctx, askReq)
		parsed := enginekit.ParseSingleAskHumanResult(askReq, res)
		if err != nil || (ctx != nil && ctx.Err() != nil) || parsed.Expired {
			return ElicitationResult{Action: "cancel"}
		}
		if parsed.Skipped {
			if !q.Required {
				continue
			}
			return ElicitationResult{Action: "decline"}
		}
		if parsed.Dismissed || !parsed.Answered {
			return ElicitationResult{Action: "decline"}
		}
		ans, valid := decodeElicitationQuestionAnswer(q, parsed)
		if !valid {
			return ElicitationResult{Action: "decline"}
		}
		if ans != nil {
			answers[q.ID] = *ans
		}
	}

	content := BuildElicitationContent(questions, answers)
	if !ValidateElicitationContent(questions, content) {
		return ElicitationResult{Action: "decline"}
	}
	return ElicitationResult{Action: "accept", Content: content}
}

func bridgeURLElicitation(ctx context.Context, actor TurnActor, req ElicitationRequest, subLabel string, hasSub bool) ElicitationResult {
	prompt := BuildURLElicitationPrompt(req, "")
	askReq := enginekit.BuildSingleAskHumanRequest(enginekit.SingleAskHumanSpec{
		Question:    prefixSubagentText(prompt.Question, subLabel, hasSub),
		ActionURL:   prompt.ActionURL,
		ActionLabel: prompt.ActionLabel,
		AllowSkip:   true,
	})
	res, err := actor.AskHuman(ctx, askReq)
	parsed := enginekit.ParseSingleAskHumanResult(askReq, res)
	if err != nil || (ctx != nil && ctx.Err() != nil) || parsed.Expired {
		return ElicitationResult{Action: "cancel"}
	}
	if parsed.Dismissed {
		return ElicitationResult{Action: "decline"}
	}
	if !parsed.Answered || parsed.Skipped {
		return ElicitationResult{Action: "cancel"}
	}
	return ElicitationResult{Action: "accept"}
}

func decodeElicitationQuestionAnswer(q ElicitationQuestion, parsed enginekit.AskHumanParsedResult) (*ElicitationAnswer, bool) {
	if q.MultiSelect {
		var ans ElicitationAnswer
		if len(parsed.Values) > 1 {
			ans = splitMultiSelectAnswers(q, parsed.Values)
		} else {
			val := parsed.First
			if val == "" && !q.Required {
				return nil, true
			}
			if canonical, ok := q.ResolveChoiceValue(val); ok {
				choice := canonical
				if choice == "" {
					choice = val
				}
				ans = ElicitationAnswer{Choices: []string{choice}}
			} else {
				ans = splitMultiSelectAnswers(q, splitMultiAnswerTokens(val))
			}
		}
		if q.MinItems > 0 && len(ans.Choices) < q.MinItems && strings.TrimSpace(ans.Custom) == "" {
			return nil, false
		}
		return &ans, true
	}

	val := parsed.First
	if val == "" && !q.Required {
		return nil, true
	}
	if q.Type == "boolean" {
		return &ElicitationAnswer{Choice: normalizeBoolAnswer(val)}, true
	}
	if canonical, ok := q.ResolveChoiceValue(val); ok {
		// 合法空串选项（const: ""）保留展示 Label，供 BuildElicitationContent 经 ResolveChoiceValue 准确还原 ""。
		if canonical == "" {
			return &ElicitationAnswer{Choice: val}, true
		}
		return &ElicitationAnswer{Choice: canonical}, true
	}
	if q.MinLength > 0 && utf8.RuneCountInString(val) < q.MinLength {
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
				if canonical == "" {
					choices = append(choices, part)
				} else {
					choices = append(choices, canonical)
				}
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
