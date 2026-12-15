// elicitation.go 实现标准 ACP elicitation/create 表单 Schema 解析、url 模式安全动作链接构造、
// elicitation/complete 完成通知协作以及支持会话/认证期请求作用域的并发安全征询路由器。
// 领域类型 ElicitationRequest / ElicitationResult / ElicitationCompleteNotification 统一定义于 model.go。
package acpkit

import (
	"context"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

const maxTrackedCompletedIDs = 256

// ElicitationOption 表示表单问题的单个可选项（界面展示 Label，提交写回 Value）。
type ElicitationOption struct {
	Label string
	Value string
}

// ElicitationQuestion 表示从 elicitation/create 表单请求折叠解析出的单个问题。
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

// ResolveChoiceValue 将用户选择的展示文案或原始值映射为服务端期望的规范 Value（通过非空 Label 还原合法空串选项值）。
func (q ElicitationQuestion) ResolveChoiceValue(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	for _, opt := range q.OptionItems {
		if trimmed == opt.Label || (opt.Value != "" && (raw == opt.Value || trimmed == opt.Value)) {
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

// ElicitationHandler 处理已路由到具体作用域（请求作用域或会话作用域）的入站征询。
type ElicitationHandler func(ctx context.Context, req ElicitationRequest) ElicitationResult

// ElicitationRouter 负责按请求作用域（覆盖认证期）与会话作用域路由入站 elicitation/create，
// 并联动 elicitation/complete 通知唤醒正在等待外链完成的 url 模式征询。
type ElicitationRouter struct {
	mu              sync.Mutex
	requestHandlers map[string]ElicitationHandler
	sessionHandlers map[string]ElicitationHandler
	fallback        ElicitationHandler
	pendingByID     map[string]context.CancelFunc
	completedOrder  []string
	completedSet    map[string]bool
}

// NewElicitationRouter 创建并发安全的征询路由器。
func NewElicitationRouter() *ElicitationRouter {
	return &ElicitationRouter{
		requestHandlers: make(map[string]ElicitationHandler),
		sessionHandlers: make(map[string]ElicitationHandler),
		pendingByID:     make(map[string]context.CancelFunc),
		completedSet:    make(map[string]bool),
	}
}

// BindRequestScope 注册按 JSON-RPC requestId 匹配的征询处理器（用于会话建立前的 auth/login 认证期）。
func (r *ElicitationRouter) BindRequestScope(requestID string, handler ElicitationHandler) func() {
	if r == nil {
		return func() {}
	}
	rid := strings.TrimSpace(requestID)
	if rid == "" || handler == nil {
		return func() {}
	}
	r.mu.Lock()
	r.requestHandlers[rid] = handler
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		delete(r.requestHandlers, rid)
		r.mu.Unlock()
	}
}

// BindSessionScope 注册按 sessionId 匹配的征询处理器。
func (r *ElicitationRouter) BindSessionScope(sessionID string, handler ElicitationHandler) func() {
	if r == nil {
		return func() {}
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" || handler == nil {
		return func() {}
	}
	r.mu.Lock()
	r.sessionHandlers[sid] = handler
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		delete(r.sessionHandlers, sid)
		r.mu.Unlock()
	}
}

// SetFallbackHandler 设置未命中请求或会话作用域时的兜底处理器。
func (r *ElicitationRouter) SetFallbackHandler(handler ElicitationHandler) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.fallback = handler
	r.mu.Unlock()
}

// Dispatch 按 requestId -> sessionId -> fallback 优先级分发入站征询并联动 elicitation/complete 追踪。
func (r *ElicitationRouter) Dispatch(ctx context.Context, req ElicitationRequest) ElicitationResult {
	if r == nil {
		return ElicitationResult{Action: "decline"}
	}
	r.mu.Lock()
	var handler ElicitationHandler
	if rid := strings.TrimSpace(req.RequestID); rid != "" {
		handler = r.requestHandlers[rid]
	}
	if handler == nil {
		if sid := strings.TrimSpace(req.SessionID); sid != "" {
			handler = r.sessionHandlers[sid]
		}
	}
	if handler == nil {
		handler = r.fallback
	}
	r.mu.Unlock()
	return r.Track(ctx, req, handler)
}

// Track 在 elicitation/complete 追踪上下文内执行指定处理器（供会话作用域直调与 Dispatch 复用）：
// 若 req.ElicitationID 已提前收到完成通知则直接返回 accept，在途收到完成通知则取消上下文并归一为 accept。
func (r *ElicitationRouter) Track(ctx context.Context, req ElicitationRequest, handler ElicitationHandler) ElicitationResult {
	if ctx == nil {
		ctx = context.Background()
	}
	elicitID := strings.TrimSpace(req.ElicitationID)
	if r == nil {
		if handler == nil {
			return ElicitationResult{Action: "decline"}
		}
		res := handler(ctx, req)
		if strings.TrimSpace(res.Action) == "" {
			return ElicitationResult{Action: "decline"}
		}
		return res
	}
	r.mu.Lock()
	if elicitID != "" && r.completedSet[elicitID] {
		r.mu.Unlock()
		return ElicitationResult{Action: "accept"}
	}
	if handler == nil {
		r.mu.Unlock()
		return ElicitationResult{Action: "decline"}
	}
	dispatchCtx := ctx
	var cancel context.CancelFunc
	if elicitID != "" {
		dispatchCtx, cancel = context.WithCancel(ctx)
		r.pendingByID[elicitID] = cancel
	}
	r.mu.Unlock()

	if cancel != nil {
		defer func() {
			r.mu.Lock()
			delete(r.pendingByID, elicitID)
			r.mu.Unlock()
			cancel()
		}()
	}

	res := handler(dispatchCtx, req)
	if elicitID != "" && r.IsCompleted(elicitID) && (res.Action == "" || res.Action == "cancel") {
		return ElicitationResult{Action: "accept"}
	}
	if strings.TrimSpace(res.Action) == "" {
		return ElicitationResult{Action: "decline"}
	}
	return res
}

// HandleComplete 处理入站 elicitation/complete 完成通知，唤醒对应在途 url 征询并记录完成状态。
func (r *ElicitationRouter) HandleComplete(notif ElicitationCompleteNotification) bool {
	if r == nil {
		return false
	}
	elicitID := strings.TrimSpace(notif.ElicitationID)
	if elicitID == "" {
		return false
	}
	r.mu.Lock()
	if !r.completedSet[elicitID] {
		if len(r.completedOrder) >= maxTrackedCompletedIDs {
			evict := r.completedOrder[0]
			r.completedOrder = r.completedOrder[1:]
			delete(r.completedSet, evict)
		}
		r.completedSet[elicitID] = true
		r.completedOrder = append(r.completedOrder, elicitID)
	}
	cancel, active := r.pendingByID[elicitID]
	if active {
		delete(r.pendingByID, elicitID)
	}
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return active
}

// IsCompleted 查询指定 elicitationId 是否已收到 elicitation/complete 完成通知。
func (r *ElicitationRouter) IsCompleted(elicitationID string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.completedSet[strings.TrimSpace(elicitationID)]
}

// ActivePendingCount 返回当前正在等待响应的带 elicitationId 在途征询数量。
func (r *ElicitationRouter) ActivePendingCount() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.pendingByID)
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
		prop, ok := props[k].(map[string]any)
		if !ok {
			continue
		}
		propType := strings.ToLower(strings.TrimSpace(strFromAny(prop["type"])))
		// 仅对可选单选字符串题折叠配对的可选文本 _other/_custom 伴随字段，多选题保留独立伴随字段。
		if propType != "string" || reqSet[k] || len(extractSchemaOptions(prop, propType)) == 0 {
			continue
		}
		for _, suffix := range []string{"_other", "__other", "_custom"} {
			cand := k + suffix
			candProp, exists := props[cand].(map[string]any)
			if !exists || consumedOther[cand] || reqSet[cand] {
				continue
			}
			candType := strings.ToLower(strings.TrimSpace(strFromAny(candProp["type"])))
			if candType != "" && candType != "string" {
				continue
			}
			consumedOther[cand] = true
			otherKeyFor[k] = cand
			break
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
		optItems := distinctElicitationLabels(extractSchemaOptions(prop, propType))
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

// ValidateElicitationContent 在回传 accept 前校验所有 required 字段与 array 的 minItems/maxItems 约束。
func ValidateElicitationContent(questions []ElicitationQuestion, content map[string]any) bool {
	for _, q := range questions {
		val, exists := content[q.ID]
		if !exists || val == nil {
			if q.Required {
				return false
			}
			continue
		}
		switch q.Type {
		case "array":
			n := sliceValueLen(val)
			if n < 0 {
				return false
			}
			if q.Required && n == 0 {
				return false
			}
			if q.MinItems > 0 && n < q.MinItems {
				return false
			}
			if q.MaxItems > 0 && n > q.MaxItems {
				return false
			}
		case "boolean", "integer", "number":
		default:
			s, ok := val.(string)
			if !ok {
				return false
			}
			if q.MinLength > 0 && utf8.RuneCountInString(s) < q.MinLength {
				return false
			}
			if q.Required && strings.TrimSpace(s) == "" && !questionAllowsEmptyValue(q) {
				return false
			}
		}
	}
	return true
}

func sliceValueLen(v any) int {
	switch x := v.(type) {
	case []string:
		return len(x)
	case []any:
		return len(x)
	default:
		return -1
	}
}

func questionAllowsEmptyValue(q ElicitationQuestion) bool {
	for _, opt := range q.OptionItems {
		if opt.Value == "" {
			return true
		}
	}
	return false
}

func distinctElicitationLabels(opts []ElicitationOption) []ElicitationOption {
	if len(opts) <= 1 {
		return opts
	}
	counts := make(map[string]int, len(opts))
	hasDup := false
	for _, o := range opts {
		k := strings.TrimSpace(o.Label)
		counts[k]++
		if counts[k] > 1 {
			hasDup = true
		}
	}
	if !hasDup {
		return opts
	}
	out := append([]ElicitationOption(nil), opts...)
	second := make(map[string]int, len(out))
	stillDup := false
	for i := range out {
		if counts[strings.TrimSpace(out[i].Label)] > 1 {
			out[i].Label = strconv.Quote(out[i].Value)
		}
		k := strings.TrimSpace(out[i].Label)
		second[k]++
		if second[k] > 1 {
			stillDup = true
		}
	}
	if stillDup {
		for i := range out {
			out[i].Label = strconv.Quote(out[i].Value)
		}
	}
	return out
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
	addPair := func(val, label string, hasVal bool) {
		l := strings.TrimSpace(label)
		if !hasVal {
			v := strings.TrimSpace(val)
			if v == "" && l == "" {
				return
			}
			if v == "" {
				v = l
			}
			val = v
		}
		if l == "" {
			if val == "" {
				l = strconv.Quote("")
			} else {
				l = val
			}
		}
		if seen[val] {
			return
		}
		seen[val] = true
		opts = append(opts, ElicitationOption{Label: l, Value: val})
	}
	addEnum := func(src map[string]any) {
		arr, ok := src["enum"].([]any)
		if !ok {
			return
		}
		names, _ := src["enumNames"].([]any)
		for i, item := range arr {
			if item == nil {
				continue
			}
			val := strFromAny(item)
			lbl := ""
			if i < len(names) {
				lbl = strFromAny(names[i])
			}
			addPair(val, lbl, true)
		}
	}
	addBranches := func(raw any) {
		arr, ok := raw.([]any)
		if !ok {
			return
		}
		for _, b := range arr {
			if m, ok := b.(map[string]any); ok {
				rawConst, hasConst := m["const"]
				addPair(strFromAny(rawConst), strFromAny(m["title"]), hasConst && rawConst != nil)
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
