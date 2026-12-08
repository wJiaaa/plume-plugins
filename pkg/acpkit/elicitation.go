// elicitation.go 实现标准 ACP elicitation/create 线协议类型与表单 Schema 解析
// （qN 数值排序、qN_other 折叠与 enum/oneOf/anyOf/boolean/number/array 响应内容写回）。
package acpkit

import (
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// ElicitationRequest 描述入站 elicitation/create 表单征询载荷。
type ElicitationRequest struct {
	SessionID       string         `json:"sessionId,omitempty"`
	Message         string         `json:"message,omitempty"`
	RequestedSchema map[string]any `json:"requestedSchema,omitempty"`
	Meta            map[string]any `json:"_meta,omitempty"`
}

// ElicitationResult 描述回传给 ACP Agent 的表单征询结果。
type ElicitationResult struct {
	Action  string         `json:"action"`
	Content map[string]any `json:"content,omitempty"`
}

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
			raw := normalizeBoolAnswer(ans.Choice)
			if raw == "" {
				raw = normalizeBoolAnswer(custom)
			}
			switch raw {
			case "true":
				content[q.ID] = true
			case "false":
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

func normalizeBoolAnswer(val string) string {
	// i18n-exempt: 兼容用户在表单布尔题中直接键入常见肯定/否定值，非 UI 展示文案。
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "true", "yes", "1", "是":
		return "true"
	case "false", "no", "0", "否":
		return "false"
	default:
		return strings.TrimSpace(val)
	}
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
		v, l := strings.TrimSpace(val), strings.TrimSpace(label)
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
