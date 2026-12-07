// dialect_elicitation.go 实现 elicitation/create 表单解析（qN 数值排序、qN_other 折叠、多选与布尔写回）
// 及 interaction_* 交互式权限请求识别。
package antigravity

import (
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/acp"
)

// ElicitationOption 表示表单问题的单个可选项（界面展示 Label，提交写回 Value）。
type ElicitationOption struct {
	Label string
	Value string
}

// ElicitationQuestion 表示从 elicitation/create 表单折叠解析出的单个问题。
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

// ResolveChoiceValue 将用户选择的展示文案（Label）或原始值（Value）映射为服务端期望的 canonical Value。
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

// ElicitationAnswer 表示用户对单个问题的回答（选项或自定义填写）。
type ElicitationAnswer struct {
	Choice  string
	Choices []string
	Custom  string
}

var (
	elicitationQKeyRe     = regexp.MustCompile(`^q(\d+)$`)
	elicitationCountMsgRe = regexp.MustCompile(`^The agent has (?:a question|\d+ questions)\.$`)
)

// ParseElicitationQuestions 将 elicitation/create 的成对 qN 与 qN_other 折叠为单个可自定义问题，并按 qN 数值升序排列。
func ParseElicitationQuestions(req acp.ElicitationRequest) []ElicitationQuestion {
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
		mi, mj := elicitationQKeyRe.FindStringSubmatch(keys[i]), elicitationQKeyRe.FindStringSubmatch(keys[j])
		if len(mi) == 2 && len(mj) == 2 {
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
	var questions []ElicitationQuestion
	for _, k := range keys {
		if consumedOther[k] {
			continue
		}
		prop, ok := props[k].(map[string]any)
		if !ok {
			continue
		}
		otherKey := otherKeyFor[k]
		propType := strings.ToLower(strings.TrimSpace(stringVal(prop["type"])))
		optItems := extractSchemaOptions(prop, propType)
		opts := make([]string, len(optItems))
		for i, item := range optItems {
			opts[i] = item.Label
		}
		prompt := strings.TrimSpace(firstString(prop, "title", "description"))
		if prompt == "" {
			if msg := strings.TrimSpace(req.Message); msg != "" && !elicitationCountMsgRe.MatchString(msg) {
				prompt = msg
			}
		}
		if prompt == "" {
			prompt = k
		}
		minItems, _ := finitePosInt(prop["minItems"])
		maxItems, _ := finitePosInt(prop["maxItems"])
		minLength, _ := finitePosInt(prop["minLength"])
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
			MinItems:    minItems,
			MaxItems:    maxItems,
			MinLength:   minLength,
		})
	}
	return questions
}

func extractSchemaOptions(prop map[string]any, propType string) []ElicitationOption {
	if propType == "boolean" {
		return []ElicitationOption{{Label: "true", Value: "true"}, {Label: "false", Value: "false"}}
	}
	var opts []ElicitationOption
	seenVal := map[string]bool{}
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
		if seenVal[v] {
			return
		}
		seenVal[v] = true
		opts = append(opts, ElicitationOption{Label: l, Value: v})
	}
	addScalar := func(raw any) {
		if s, ok := raw.(string); ok {
			addPair(s, s)
		}
	}
	addBranches := func(raw any) {
		arr, ok := raw.([]any)
		if !ok {
			return
		}
		for _, branch := range arr {
			if m, ok := branch.(map[string]any); ok {
				val, _ := m["const"].(string)
				title, _ := m["title"].(string)
				addPair(val, title)
			}
		}
	}
	if arr, ok := prop["enum"].([]any); ok {
		for _, item := range arr {
			addScalar(item)
		}
	}
	if items, ok := prop["items"].(map[string]any); ok {
		if arr, ok := items["enum"].([]any); ok {
			for _, item := range arr {
				addScalar(item)
			}
		}
		addBranches(items["anyOf"])
		addBranches(items["oneOf"])
	}
	addBranches(prop["oneOf"])
	addBranches(prop["anyOf"])

	// 不同 Value 撞车同名 Label 时追加 (Value) 消歧，避免界面回传无法唯一映射。
	labelCount := make(map[string]int, len(opts))
	for _, o := range opts {
		labelCount[o.Label]++
	}
	for i := range opts {
		if labelCount[opts[i].Label] > 1 && opts[i].Label != opts[i].Value {
			opts[i].Label = opts[i].Label + " (" + opts[i].Value + ")"
		}
	}
	return opts
}

// BuildElicitationContent 构造写回载荷：当存在 otherKey 且填写自定义答案时写入 otherKey，按 schema 类型写回数组或布尔值。
func BuildElicitationContent(questions []ElicitationQuestion, answers map[string]ElicitationAnswer) map[string]any {
	content := map[string]any{}
	for _, q := range questions {
		ans, ok := answers[q.ID]
		if !ok {
			continue
		}
		custom := strings.TrimSpace(ans.Custom)
		if custom != "" && q.OtherKey != "" {
			content[q.OtherKey] = custom
			if len(ans.Choices) > 0 {
				content[q.ID] = ans.Choices
			} else if q.Required && !q.MultiSelect {
				// 若必填单选枚举显式含 other 哨兵项，补写该哨兵值以满足服务端 required 校验。
				if sentinel := findOtherSentinelValue(q.OptionItems); sentinel != "" {
					content[q.ID] = sentinel
				}
			}
			continue
		}
		if custom != "" {
			content[q.ID] = coerceElicitationScalar(q.Type, custom)
			continue
		}
		if len(ans.Choices) > 0 {
			content[q.ID] = ans.Choices
			continue
		}
		if ans.Choice != "" {
			if q.MultiSelect {
				content[q.ID] = []string{ans.Choice}
			} else {
				content[q.ID] = coerceElicitationScalar(q.Type, ans.Choice)
			}
		}
	}
	return content
}

func findOtherSentinelValue(opts []ElicitationOption) string {
	for _, o := range opts {
		if strings.EqualFold(strings.TrimSpace(o.Value), "other") {
			return o.Value
		}
	}
	return ""
}

func coerceElicitationScalar(propType, val string) any {
	trimmed := strings.TrimSpace(val)
	switch propType {
	case "boolean":
		switch strings.ToLower(trimmed) {
		case "true", "yes", "1", "是":
			return true
		case "false", "no", "0", "否":
			return false
		}
	case "integer":
		if n, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
			return n
		}
	case "number":
		if f, err := strconv.ParseFloat(trimmed, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f
		}
	}
	return val
}

// IsInteractionPermission 识别带有 interaction_ 前缀的交互式提问权限请求。
func (Dialect) IsInteractionPermission(req acp.PermissionRequest) bool {
	if req.ToolCall != nil {
		if hasInteractionPrefix(req.ToolCall.ToolCallID) ||
			hasInteractionPrefix(req.ToolCall.Title) ||
			hasInteractionPrefix(req.ToolCall.Kind) ||
			checkInteractionMeta(req.ToolCall.Meta) {
			return true
		}
	}
	return checkInteractionMeta(req.Meta)
}

func hasInteractionPrefix(s string) bool {
	lower := strings.ToLower(strings.TrimSpace(s))
	if strings.HasPrefix(lower, "interaction_") {
		return true
	}
	if idx := strings.IndexByte(lower, ':'); idx >= 0 && strings.HasPrefix(lower[idx+1:], "interaction_") {
		return true
	}
	return false
}

func checkInteractionMeta(meta map[string]any) bool {
	if len(meta) == 0 {
		return false
	}
	if meta["interaction"] == true {
		return true
	}
	for _, k := range []string{"toolName", "kind", "type", "id"} {
		if hasInteractionPrefix(stringVal(meta[k])) {
			return true
		}
	}
	if sub, ok := meta["antigravity"].(map[string]any); ok {
		return checkInteractionMeta(sub)
	}
	return false
}
