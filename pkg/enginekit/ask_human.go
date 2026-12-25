// ask_human.go 提供单轨多题 human.request 请求构造与类型化答复解析原语，供全部外部引擎插件与 acpkit 复用。
package enginekit

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	// DefaultAskHumanQuestionID 为单题 human.request 使用的稳定题目标识。
	DefaultAskHumanQuestionID = "q1"
	maxAskHumanChoiceOptions  = 8
)

// SingleAskHumanSpec 描述单题人工提问的规范化入参；
// BuildSingleAskHumanRequest 会按去重后的选项数量自动选择 choice（2..8 项）或 text 题型，保证严格满足宿主单轨校验规则。
type SingleAskHumanSpec struct {
	Question         string
	Header           string
	Options          []string
	MultiSelect      bool
	AllowCustomInput bool
	AllowSkip        bool
	Placeholder      string
	ActionURL        string
	ActionLabel      string
}

// AskHumanParsedResult 汇总单题 AskHumanResult 的终态与解析后的文本值（选项下标已还原为对应选项文案）。
type AskHumanParsedResult struct {
	Answered      bool
	Dismissed     bool
	Expired       bool
	Skipped       bool
	RepliedInChat bool
	ChatMessage   string
	Values        []string
	First         string
}

// BuildSingleAskHumanRequest 构造严格符合 pluginapi.ValidateAskHumanRequest 契约的单题 AskHumanRequest。
func BuildSingleAskHumanRequest(spec SingleAskHumanSpec) pluginsdk.AskHumanRequest {
	question := strings.TrimSpace(spec.Question)
	if question == "" {
		question = "Please respond"
	}

	uniqOpts := dedupeTrimmedOptions(spec.Options)
	placeholder := strings.TrimSpace(spec.Placeholder)

	q := pluginsdk.AskHumanQuestion{
		ID:          DefaultAskHumanQuestionID,
		Header:      sanitizeAskHumanHeader(spec.Header),
		Question:    question,
		AllowSkip:   spec.AllowSkip,
		Placeholder: placeholder,
	}

	if len(uniqOpts) >= 2 {
		q.Kind = pluginsdk.AskHumanKindChoice
		q.SelectionMode = "single"
		if spec.MultiSelect {
			q.SelectionMode = "multi"
		}
		allowCustom := spec.AllowCustomInput
		shown := uniqOpts
		if len(shown) > maxAskHumanChoiceOptions {
			// 宿主 choice 题型严格限制 2..8 项；超出项回填到题干并开放自由输入，避免触发协议拒绝。
			overflow := shown[maxAskHumanChoiceOptions:]
			shown = shown[:maxAskHumanChoiceOptions]
			q.Question = fmt.Sprintf("%s\n\nOther options: %s", q.Question, strings.Join(overflow, ", "))
			allowCustom = true
		}
		q.AllowCustomInput = allowCustom
		q.Options = make([]pluginsdk.AskHumanOption, 0, len(shown))
		for _, lbl := range shown {
			q.Options = append(q.Options, pluginsdk.AskHumanOption{Label: lbl})
		}
	} else {
		q.Kind = pluginsdk.AskHumanKindText
		q.AllowCustomInput = true
		if len(uniqOpts) == 1 && q.Placeholder == "" {
			q.Placeholder = uniqOpts[0]
		}
	}

	req := pluginsdk.AskHumanRequest{
		Kind:        "question",
		Questions:   []pluginsdk.AskHumanQuestion{q},
		ActionURL:   strings.TrimSpace(spec.ActionURL),
		ActionLabel: strings.TrimSpace(spec.ActionLabel),
	}
	return req
}

// ParseSingleAskHumanResult 按发起提问时的单轨请求解析宿主返回的 AskHumanResult。
func ParseSingleAskHumanResult(req pluginsdk.AskHumanRequest, res pluginsdk.AskHumanResult) AskHumanParsedResult {
	switch strings.TrimSpace(res.Outcome) {
	case pluginsdk.AskHumanOutcomeExpired:
		return AskHumanParsedResult{Expired: true}
	case pluginsdk.AskHumanOutcomeDismissed:
		return AskHumanParsedResult{Dismissed: true}
	case pluginsdk.AskHumanOutcomeRepliedInChat:
		return AskHumanParsedResult{
			Dismissed:     true,
			RepliedInChat: true,
			ChatMessage:   strings.TrimSpace(res.ChatMessage),
		}
	case pluginsdk.AskHumanOutcomeAnswered:
		if len(res.Answers) == 0 {
			return AskHumanParsedResult{Answered: true}
		}
		var q *pluginsdk.AskHumanQuestion
		if len(req.Questions) > 0 {
			q = &req.Questions[0]
		}
		ans := pickAskHumanAnswer(q, res.Answers)
		if ans.Skipped {
			return AskHumanParsedResult{Answered: true, Skipped: true}
		}
		values := extractAskHumanAnswerValues(q, ans)
		first := ""
		if len(values) > 0 {
			first = values[0]
		}
		return AskHumanParsedResult{
			Answered: true,
			Values:   values,
			First:    first,
		}
	default:
		return AskHumanParsedResult{Dismissed: true}
	}
}

func pickAskHumanAnswer(q *pluginsdk.AskHumanQuestion, answers []pluginsdk.AskHumanAnswer) pluginsdk.AskHumanAnswer {
	if q != nil && strings.TrimSpace(q.ID) != "" {
		wantID := strings.TrimSpace(q.ID)
		for _, a := range answers {
			if strings.TrimSpace(a.QuestionID) == wantID {
				return a
			}
		}
	}
	return answers[0]
}

func extractAskHumanAnswerValues(q *pluginsdk.AskHumanQuestion, ans pluginsdk.AskHumanAnswer) []string {
	var out []string
	seen := make(map[string]struct{}, len(ans.Selected)+1)
	add := func(s string) {
		t := strings.TrimSpace(s)
		if t == "" {
			return
		}
		if _, dup := seen[t]; dup {
			return
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	if q != nil && len(q.Options) > 0 {
		for _, idx := range ans.Selected {
			if idx >= 0 && idx < len(q.Options) {
				add(q.Options[idx].Label)
			}
		}
	}
	add(ans.CustomText)
	if len(out) == 0 && ans.Number != nil {
		add(strconv.FormatFloat(*ans.Number, 'f', -1, 64))
	}
	return out
}

func dedupeTrimmedOptions(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, item := range raw {
		t := strings.TrimSpace(item)
		if t == "" {
			continue
		}
		if _, dup := seen[t]; dup {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	return out
}

func sanitizeAskHumanHeader(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	count := 0
	for _, r := range trimmed {
		if unicode.IsControl(r) {
			continue
		}
		if count >= pluginapi.MaxAskHumanHeaderRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	return strings.TrimSpace(b.String())
}
