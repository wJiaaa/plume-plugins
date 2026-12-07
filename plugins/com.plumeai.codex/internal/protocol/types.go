// types.go 定义 Codex app-server 原生 JSON-RPC 方法常量、协议载荷结构与配额快照归一化逻辑。
package protocol

import (
	"context"
	"encoding/json"
	"math"
	"strconv"
)

// Codex app-server JSON-RPC 方法名常量（对齐 codex-cli 0.174.0 并保留旧版兼容方法）。
const (
	MethodInitialize                      = "initialize"
	MethodInitialized                     = "initialized"
	MethodModelList                       = "model/list"
	MethodThreadStart                     = "thread/start"
	MethodThreadResume                    = "thread/resume"
	MethodThreadUnarchive                 = "thread/unarchive"
	MethodThreadUnsubscribe               = "thread/unsubscribe"
	MethodThreadCompactStart              = "thread/compact/start"
	MethodThreadClosed                    = "thread/closed"
	MethodSkillsList                      = "skills/list"
	MethodTurnStart                       = "turn/start"
	MethodTurnSteer                       = "turn/steer"
	MethodTurnInterrupt                   = "turn/interrupt"
	MethodAccountRead                     = "account/read"
	MethodAccountRateLimitsRead           = "account/rateLimits/read"
	MethodCommandExecutionRequestApproval = "item/commandExecution/requestApproval"
	MethodFileChangeRequestApproval       = "item/fileChange/requestApproval"
	MethodPermissionsRequestApproval      = "item/permissions/requestApproval"
	MethodToolRequestUserInput            = "item/tool/requestUserInput"
	MethodLegacyToolRequestUserInput      = "tool/requestUserInput"
	MethodMcpServerElicitationRequest     = "mcpServer/elicitation/request"
	MethodServerRequestResolved           = "serverRequest/resolved"
)

// RPCID 表示 jsonrpc_lite 合法请求标识符（整数或字符串），保留原始 JSON 编码以便精准回包。
type RPCID struct {
	Raw json.RawMessage
	Key string
}

// IntRPCID 构造数值型 JSON-RPC ID。
func IntRPCID(v int64) RPCID {
	s := strconv.FormatInt(v, 10)
	return RPCID{Raw: json.RawMessage(s), Key: "n:" + s}
}

// StringRPCID 构造字符串型 JSON-RPC ID。
func StringRPCID(v string) RPCID {
	raw, _ := json.Marshal(v)
	return RPCID{Raw: raw, Key: "s:" + v}
}

// ParseRPCID 从原始 JSON 字段解析整数或字符串 ID；null、对象或数组均视为无效。
func ParseRPCID(raw json.RawMessage) (RPCID, bool) {
	if len(raw) == 0 {
		return RPCID{}, false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return StringRPCID(s), true
	}
	var num json.Number
	if err := json.Unmarshal(raw, &num); err == nil {
		if iv, err := num.Int64(); err == nil {
			return IntRPCID(iv), true
		}
		if fv, err := num.Float64(); err == nil && !math.IsNaN(fv) && !math.IsInf(fv, 0) {
			canon := strconv.FormatFloat(fv, 'f', -1, 64)
			return RPCID{Raw: json.RawMessage(canon), Key: "n:" + canon}, true
		}
	}
	return RPCID{}, false
}

// String 返回可读的 ID 文本，用于日志与错误信息。
func (id RPCID) String() string {
	if len(id.Raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(id.Raw, &s); err == nil {
		return s
	}
	return string(id.Raw)
}

// OversizedNotification 是单行超过 maxLineBytes 时从行首/行尾窗口合成的降级通知信封。
type OversizedNotification struct {
	Method     string         `json:"method"`
	ThreadID   string         `json:"threadId,omitempty"`
	TurnID     string         `json:"turnId,omitempty"`
	ItemID     string         `json:"itemId,omitempty"`
	ItemType   string         `json:"itemType,omitempty"`
	ItemStatus string         `json:"itemStatus,omitempty"`
	Turn       map[string]any `json:"turn,omitempty"`
	Length     int            `json:"length"`
}

// InitializeResponse 表示 initialize 握手返回的服务端信息。
type InitializeResponse struct {
	UserAgent      string `json:"userAgent"`
	CodexHome      string `json:"codexHome,omitempty"`
	PlatformFamily string `json:"platformFamily,omitempty"`
	PlatformOS     string `json:"platformOs,omitempty"`
}

// AccountRateLimitWindow 描述单个滚动配额窗口的使用占比、时长与重置时间。
type AccountRateLimitWindow struct {
	UsedPercent        float64  `json:"usedPercent"`
	WindowDurationMins *float64 `json:"windowDurationMins,omitempty"`
	ResetsAt           *float64 `json:"resetsAt,omitempty"`
}

// AccountCreditsSnapshot 描述账号额外积分余额信息。
type AccountCreditsSnapshot struct {
	HasCredits bool    `json:"hasCredits"`
	Unlimited  bool    `json:"unlimited"`
	Balance    *string `json:"balance,omitempty"`
}

// AccountRateLimitSnapshot 描述账号当前限流与订阅套餐快照。
type AccountRateLimitSnapshot struct {
	LimitID              *string                 `json:"limitId,omitempty"`
	LimitName            *string                 `json:"limitName,omitempty"`
	NormalModelSlug      *string                 `json:"normalModelSlug,omitempty"`
	Primary              *AccountRateLimitWindow `json:"primary,omitempty"`
	Secondary            *AccountRateLimitWindow `json:"secondary,omitempty"`
	Credits              *AccountCreditsSnapshot `json:"credits,omitempty"`
	SpendControlReached  *bool                   `json:"spendControlReached,omitempty"`
	PlanType             *string                 `json:"planType,omitempty"`
	RateLimitReachedType *string                 `json:"rateLimitReachedType,omitempty"`
}

// Clone 返回配额快照的浅层独立副本，避免跨协程共享指针被就地修改。
func (s *AccountRateLimitSnapshot) Clone() *AccountRateLimitSnapshot {
	if s == nil {
		return nil
	}
	cp := *s
	if s.Primary != nil {
		w := *s.Primary
		cp.Primary = &w
	}
	if s.Secondary != nil {
		w := *s.Secondary
		cp.Secondary = &w
	}
	if s.Credits != nil {
		c := *s.Credits
		cp.Credits = &c
	}
	return &cp
}

// PluginSettings 表示宿主池与会话协调器读取的 Codex 插件配置。
type PluginSettings struct {
	OverridePath  string   `json:"overridePath"`
	DefaultEffort string   `json:"defaultEffort"`
	FastMode      bool     `json:"fastMode"`
	ExtraArgs     []string `json:"extraArgs"`
}

// ThreadSubscriptionHandlers 定义单个 Codex 线程订阅者接收通知、超限通知、反向请求与传输错误的回调。
type ThreadSubscriptionHandlers struct {
	OnNotification          func(method string, params map[string]any)
	OnOversizedNotification func(ev OversizedNotification)
	OnServerRequest         func(ctx context.Context, method string, params map[string]any, reqID RPCID) (any, error)
	OnTransportError        func(err error)
}

// NormalizeAccountRateLimitSnapshot 统一 camelCase/snake_case 字段并将 usedPercent 夹紧到 [0, 100]。
func NormalizeAccountRateLimitSnapshot(raw map[string]any) *AccountRateLimitSnapshot {
	if raw == nil {
		return nil
	}
	res := &AccountRateLimitSnapshot{
		LimitID:              pickStringPtr(raw, "limitId", "limit_id"),
		LimitName:            pickStringPtr(raw, "limitName", "limit_name"),
		NormalModelSlug:      pickStringPtr(raw, "normalModelSlug", "normal_model_slug"),
		Primary:              normalizeRateLimitWindow(raw["primary"]),
		Secondary:            normalizeRateLimitWindow(raw["secondary"]),
		Credits:              normalizeCreditsSnapshot(raw["credits"]),
		PlanType:             pickStringPtr(raw, "planType", "plan_type"),
		RateLimitReachedType: pickStringPtr(raw, "rateLimitReachedType", "rate_limit_reached_type"),
	}
	if v, ok := raw["spendControlReached"]; ok {
		if b, ok := v.(bool); ok {
			res.SpendControlReached = &b
		}
	} else if v, ok := raw["spend_control_reached"]; ok {
		if b, ok := v.(bool); ok {
			res.SpendControlReached = &b
		}
	}
	return res
}

func normalizeRateLimitWindow(raw any) *AccountRateLimitWindow {
	rec, ok := raw.(map[string]any)
	if !ok || rec == nil {
		return nil
	}
	pct := 0.0
	if p := pickFloatPtr(rec, "usedPercent", "used_percent"); p != nil {
		pct = math.Min(100, math.Max(0, *p))
	}
	return &AccountRateLimitWindow{
		UsedPercent:        pct,
		WindowDurationMins: pickFloatPtr(rec, "windowDurationMins", "window_duration_mins", "windowMinutes"),
		ResetsAt:           pickFloatPtr(rec, "resetsAt", "resets_at"),
	}
}

func normalizeCreditsSnapshot(raw any) *AccountCreditsSnapshot {
	rec, ok := raw.(map[string]any)
	if !ok || rec == nil {
		return nil
	}
	hasCredits := asBool(rec["hasCredits"]) || asBool(rec["has_credits"])
	unlimited := asBool(rec["unlimited"])
	var balance *string
	switch v := rec["balance"].(type) {
	case string:
		s := v
		balance = &s
	case float64:
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			s := strconv.FormatFloat(v, 'f', -1, 64)
			balance = &s
		}
	}
	return &AccountCreditsSnapshot{
		HasCredits: hasCredits,
		Unlimited:  unlimited,
		Balance:    balance,
	}
}

func pickStringPtr(rec map[string]any, keys ...string) *string {
	for _, k := range keys {
		v, exists := rec[k]
		if !exists || v == nil {
			continue
		}
		if s, ok := v.(string); ok {
			cp := s
			return &cp
		}
	}
	return nil
}

func pickFloatPtr(rec map[string]any, keys ...string) *float64 {
	for _, k := range keys {
		v, exists := rec[k]
		if !exists || v == nil {
			continue
		}
		if f, ok := v.(float64); ok && !math.IsNaN(f) && !math.IsInf(f, 0) {
			cp := f
			return &cp
		}
	}
	return nil
}

func asBool(v any) bool {
	b, _ := v.(bool)
	return b
}
