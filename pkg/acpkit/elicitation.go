// elicitation.go 实现标准 ACP elicitation/create 表单解析（qN 数值排序、qN_other 折叠、
// enum/oneOf/anyOf/boolean/number/array 写回）与宿主 human.request 提问桥接。
package acpkit

import (
	"context"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

// ElicitationOption 表示表单问题的单个可选项（界面展示 Label，提交写回 Value）。
type ElicitationOption struct {
	Label string
	Value string
}

// ElicitationQuestion 表示从 elicitation/create 请求折叠解析出的单个问题。
type ElicitationQuestion struct {
	ID          string
	Prompt      string
	Type        string
	MultiSelect bool
	Options     []string
	OptionItems []ElicitationOption
	AllowOther  bool
	OtherKey    string
	Required    bool
	MinItems    int
	MaxItems    int
	MinLength   int
}

// ResolveChoiceValue 将用户选择的展示文案或原始值映射为服务端期望的规范 Value。
func (q ElicitationQuestion) ResolveChoiceValue(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	for _, opt := range q.OptionItems {
		if trimmed == opt.Label || trimmed == opt.Value {
			return opt.Value, true
		}
	}
	for _, lbl := range q.Options {
		if trimmed == lbl {
			return lbl, true
		}
	}
	return "", false
}

// ElicitationAnswer 表示用户对单个问题的回答（单选、多选或自定义填写）。
type ElicitationAnswer struct {
	Choice  string
	Choices []string
	Custom  string
}

var (
	elicitQKeyRe     = regexp.MustCompile(`^q(\d+)$`)
	elicitCountMsgRe = regexp.MustCompile(`^The agent has (?:a question|\d+ questions)\.$`)
)

// ParseElicitationQuestions 解析 JSON-Schema 表单并按 qN 数值升序折叠配对的 qN_other 字段。
func ParseElicitationQuestions(req ElicitationRequest) []ElicitationQuestion {
	props, ok := req.RequestedSchema["properties"].(map[string]any)
	if !ok || len(props) == 0 {
		return nil
	}
	reqSet := map[string]bool{}
	if arr, ok := req.RequestedSchema["required"].([]any); ok {
		for _, item := range arr {
			if s, ok := item.(string); ok {
				reqSet[s] = true
			}
		}
	}
	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		mi, mj := elicitQKeyRe.FindStringSubmatch(keys[i]), elicitQKeyRe.FindStringSubmatch(keys[j])
		iIsQ, jIsQ := len(mi) == 2, len(mj) == 2
		if iIsQ != jIsQ {
			return iIsQ
		}
		if iIsQ {
			ni, _ := strconv.Atoi(mi[1])
			nj, _ := strconv.Atoi(mj[1])
			if ni != nj {
				return ni < nj
			}
		}
		return keys[i] < keys[j]
	})

	consumedOther := map[string]bool{}
	otherKeyFor := map[string]string{}
	for _, k := range keys {
		for _, suffix := range []string{"_other", "__other", "_custom"} {
			cand := k + suffix
			if _, exists := props[cand]; exists && !consumedOther[cand] {
				consumedOther[cand] = true
				otherKeyFor[k] = cand
				break
			}
		}
	}

	questions := make([]ElicitationQuestion, 0, len(keys))
	for _, k := range keys {
		if consumedOther[k] {
			continue
		}
		prop, ok := props[k].(map[string]any)
		if !ok {
			continue
		}
		otherKey := otherKeyFor[k]
		propType := strings.ToLower(strings.TrimSpace(strFromAny(prop["type"])))
		optItems := extractSchemaOptions(prop, propType)
		opts := make([]string, len(optItems))
		for i, item := range optItems {
			opts[i] = item.Label
		}
		prompt := strings.TrimSpace(firstStringMap(prop, "title", "description"))
		if prompt == "" {
			if msg := strings.TrimSpace(req.Message); msg != "" && !elicitCountMsgRe.MatchString(msg) {
				prompt = msg
			}
		}
		if prompt == "" {
			prompt = k
		}
		questions = append(questions, ElicitationQuestion{
			ID:          k,
			Prompt:      prompt,
			Type:        propType,
			MultiSelect: propType == "array",
			Options:     opts,
			OptionItems: optItems,
			AllowOther:  otherKey != "" || len(opts) == 0,
			OtherKey:    otherKey,
			Required:    reqSet[k],
			MinItems:    finitePosInt(prop["minItems"]),
			MaxItems:    finitePosInt(prop["maxItems"]),
			MinLength:   finitePosInt(prop["minLength"]),
		})
	}
	return questions
}

// BuildElicitationContent 按各题 Schema 类型将用户回答编码为 ACP elicitation 响应 content 对象。
func BuildElicitationContent(questions []ElicitationQuestion, answers map[string]ElicitationAnswer) map[string]any {
	content := make(map[string]any, len(questions))
	for _, q := range questions {
		ans, ok := answers[q.ID]
		if !ok {
			continue
		}
		custom := strings.TrimSpace(ans.Custom)
		if q.OtherKey != "" && custom != "" {
			content[q.OtherKey] = custom
		}
		switch q.Type {
		case "boolean":
			raw := strings.ToLower(strings.TrimSpace(ans.Choice))
			if raw == "" {
				raw = strings.ToLower(custom)
			}
			switch raw {
			case "true", "yes", "1":
				content[q.ID] = true
			case "false", "no", "0":
				content[q.ID] = false
			}
		case "integer":
			raw := strings.TrimSpace(ans.Choice)
			if raw == "" {
				raw = custom
			}
			if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
				content[q.ID] = n
			}
		case "number":
			raw := strings.TrimSpace(ans.Choice)
			if raw == "" {
				raw = custom
			}
			if f, err := strconv.ParseFloat(raw, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
				content[q.ID] = f
			}
		case "array":
			selected := collectMultiChoices(q, ans)
			if len(selected) > 0 {
				content[q.ID] = selected
			}
		default:
			if val, matched := q.ResolveChoiceValue(ans.Choice); matched {
				content[q.ID] = val
			} else if custom != "" && q.OtherKey == "" {
				content[q.ID] = custom
			} else if strings.TrimSpace(ans.Choice) != "" {
				content[q.ID] = strings.TrimSpace(ans.Choice)
			}
		}
	}
	return content
}

// BridgeElicitation 逐题调用宿主 AskHuman 收集表单输入并构造标准 ElicitationResult。
func BridgeElicitation(ctx context.Context, actor TurnActor, req ElicitationRequest) ElicitationResult {
	if actor == nil {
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
		if err != nil {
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
		selMode := ""
		if len(q.Options) > 0 {
			if q.MultiSelect {
				selMode = "multiple"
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
		if err != nil {
			return ElicitationResult{Action: "cancel"}
		}
		if res.Declined {
			return ElicitationResult{Action: "decline"}
		}
		if res.Skipped {
			if q.Required {
				return ElicitationResult{Action: "cancel"}
			}
			continue
		}
		if !res.Answered {
			return ElicitationResult{Action: "cancel"}
		}
		ans := ElicitationAnswer{}
		if q.MultiSelect {
			if len(res.Answers) > 0 {
				ans.Choices = append([]string(nil), res.Answers...)
			} else if strings.TrimSpace(res.Answer) != "" {
				ans.Custom = strings.TrimSpace(res.Answer)
			}
		} else {
			if _, matched := q.ResolveChoiceValue(res.Answer); matched {
				ans.Choice = strings.TrimSpace(res.Answer)
			} else {
				ans.Custom = strings.TrimSpace(res.Answer)
			}
		}
		answers[q.ID] = ans
	}
	return ElicitationResult{Action: "accept", Content: BuildElicitationContent(questions, answers)}
}

func collectMultiChoices(q ElicitationQuestion, ans ElicitationAnswer) []string {
	var out []string
	seen := map[string]bool{}
	add := func(v string) {
		t := strings.TrimSpace(v)
		if t == "" || seen[t] {
			return
		}
		seen[t] = true
		out = append(out, t)
	}
	for _, raw := range ans.Choices {
		if val, ok := q.ResolveChoiceValue(raw); ok {
			add(val)
		} else if q.OtherKey == "" {
			add(raw)
		}
	}
	if len(out) == 0 && ans.Choice != "" {
		if val, ok := q.ResolveChoiceValue(ans.Choice); ok {
			add(val)
		}
	}
	if q.OtherKey == "" && strings.TrimSpace(ans.Custom) != "" {
		add(ans.Custom)
	}
	if q.MaxItems > 0 && len(out) > q.MaxItems {
		out = out[:q.MaxItems]
	}
	return out
}

func extractSchemaOptions(prop map[string]any, propType string) []ElicitationOption {
	if propType == "boolean" {
		return []ElicitationOption{{Label: "true", Value: "true"}, {Label: "false", Value: "false"}}
	}
	var opts []ElicitationOption
	seen := map[string]bool{}
	addPair := func(val, label string) {
		v := strings.TrimSpace(val)
		l := strings.TrimSpace(label)
		if v == "" && l == "" {
			return
		}
		if v == "" {
			v = l
		}
		if l == "" {
			l = v
		}
		if seen[v] {
			return
		}
		seen[v] = true
		opts = append(opts, ElicitationOption{Label: l, Value: v})
	}
	addEnum := func(src map[string]any) {
		arr, ok := src["enum"].([]any)
		if !ok {
			return
		}
		names, _ := src["enumNames"].([]any)
		for i, item := range arr {
			val := strFromAny(item)
			lbl := val
			if i < len(names) {
				if n := strFromAny(names[i]); n != "" {
					lbl = n
				}
			}
			addPair(val, lbl)
		}
	}
	addBranches := func(raw any) {
		arr, ok := raw.([]any)
		if !ok {
			return
		}
		for _, b := range arr {
			if m, ok := b.(map[string]any); ok {
				addPair(strFromAny(m["const"]), strFromAny(m["title"]))
			}
		}
	}
	addEnum(prop)
	addBranches(prop["oneOf"])
	addBranches(prop["anyOf"])
	if items, ok := prop["items"].(map[string]any); ok {
		addEnum(items)
		addBranches(items["oneOf"])
		addBranches(items["anyOf"])
	}
	return opts
}
