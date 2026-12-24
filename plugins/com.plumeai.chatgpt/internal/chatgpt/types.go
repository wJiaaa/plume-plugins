// types.go 定义 com.plumeai.chatgpt 插件的身份标识、chatgpt-plan 协议常量、模型数据结构、状态机与加密存储模型。
package chatgpt

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
)

const (
	// PluginID 是本插件在 Plume 插件市场中的唯一标识。
	PluginID = "com.plumeai.chatgpt"
	// PluginVersion 必须与 manifest.json 中的 version 保持一致。
	PluginVersion = "0.1.4"
	// NativeSettingsSlotID 是 manifest.json 声明的原生设置槽位 ID。
	NativeSettingsSlotID = "chatgpt-settings"

	// ProviderID 是暴露给宿主模型目录的供应商 ID。
	ProviderID = "chatgpt"
	// ChatGPTBaseURL 是 chatgpt-plan 通道唯一允许的 OpenAI Responses 上游地址。
	ChatGPTBaseURL = "https://api.openai.com/v1"
	// ChatGPTUsageURL 是 ChatGPT 订阅用量外链。
	ChatGPTUsageURL = "https://chatgpt.com/settings/usage"
	// RouteChatGPTPlan 对应宿主 core/llm 的订阅路由标识。
	RouteChatGPTPlan = "chatgpt-plan"
	// APIOpenAIResponses 对应宿主 core/llm 的 OpenAI Responses 协议标识。
	APIOpenAIResponses = "openai-responses"

	defaultChatGPTIssuer      = "https://auth.openai.com"
	chatGPTDynamicClientID    = "dynamic_agent_client"
	chatGPTAgentNameHint      = "Plume"
	chatGPTSharingScope       = "chatgpt.tokens.use.direct"
	chatGPTScopes             = "openid profile email offline_access resource.invoke chatgpt.tokens.use.direct"
	chatGPTRefreshLeadSeconds = 60
	authStoreKey              = "chatgpt_auth_v1"
	authDiskVersion           = 2

	failureCodeUsageLimit  = "provider-usage-limit"
	failureCodeNotEligible = "provider-not-eligible"
)

// ConnectionStatus 表示 ChatGPT 订阅账号的显式连接生命周期状态。
type ConnectionStatus string

const (
	// StatusDisconnected 表示尚未登录或用户已主动断开连接。
	StatusDisconnected ConnectionStatus = "disconnected"
	// StatusConnected 表示已完成 OAuth 验签且持有有效凭据（或待验签的刷新检查点）。
	StatusConnected ConnectionStatus = "connected"
	// StatusReauthRequired 表示刷新令牌已永久失效或身份核验失败，需用户重新授权登录。
	StatusReauthRequired ConnectionStatus = "reauth_required"
)

// AuthMode 描述单次 OAuth 授权的用户意图，决定 client_id 复用、login_hint 与主体一致性校验。
type AuthMode string

const (
	// AuthModeConnect 表示常规连接（未连接时优先复用待完成注册或已存注册；已连接时视为换号）。
	AuthModeConnect AuthMode = "connect"
	// AuthModeReconnect 表示原账号重连或重新同意用量共享（复用 client_id，强校验 sub 一致）。
	AuthModeReconnect AuthMode = "reconnect"
	// AuthModeSwitchAccount 表示切换为另一个 ChatGPT 账号（全新动态注册，保留 AgentHostID）。
	AuthModeSwitchAccount AuthMode = "switch_account"
	// AuthModeSwitchWorkspace 表示切换 ChatGPT 工作区（全新动态注册并轮换 AgentHostID）。
	AuthModeSwitchWorkspace AuthMode = "switch_workspace"
)

var (
	// ErrOAuthInvalidToken 表示 OAuth 令牌响应、刷新结果或 id_token 校验失败。
	ErrOAuthInvalidToken = errors.New("invalid oauth token or id_token")
	// ErrReadOnlyConnection 表示试图修改只读订阅通道的 BaseURL、API 或 Route 字段。
	ErrReadOnlyConnection = errors.New("provider connection settings are read-only")
	// ErrAccountMismatch 表示同账号重连或刷新返回的 id_token 主体（sub）与已绑账号不一致。
	ErrAccountMismatch = errors.New("chatgpt account subject mismatch")
	// ErrSharingDisabled 表示账号已登录但未授予 chatgpt.tokens.use.direct 用量共享权限。
	ErrSharingDisabled = errors.New("chatgpt plan token sharing scope not granted")
	// ErrIdentityVerifyUnavailable 表示 OIDC discovery 或 JWKS 临时不可用，凭据已保留可稍后重试。
	ErrIdentityVerifyUnavailable = errors.New("chatgpt identity verification temporarily unavailable")
	// ErrRefreshNotReady 表示未达到上游 earliest_refresh_at 时间窗口或刚恢复出已过期令牌，可稍后重试。
	ErrRefreshNotReady = errors.New("chatgpt token refresh not ready yet")
	// ErrRevocationUnconfirmed 表示本地凭据已清除，但未能确认远端吊销成功。
	ErrRevocationUnconfirmed = errors.New("local credentials cleared but remote revocation could not be confirmed")
)

// PricingTier 与宿主 llm.PricingTier JSON 布局保持一致。
type PricingTier struct {
	AboveTokens float64  `json:"aboveTokens"`
	Input       float64  `json:"input"`
	Output      float64  `json:"output"`
	CacheRead   *float64 `json:"cacheRead,omitempty"`
	CacheWrite  *float64 `json:"cacheWrite,omitempty"`
}

// ModelPricing 与宿主 llm.ModelPricing JSON 布局保持一致。
type ModelPricing struct {
	Input      float64       `json:"input"`
	Output     float64       `json:"output"`
	CacheRead  *float64      `json:"cacheRead,omitempty"`
	CacheWrite *float64      `json:"cacheWrite,omitempty"`
	Tiers      []PricingTier `json:"tiers,omitempty"`
	Source     string        `json:"source,omitempty"`
}

// ProviderModel 与宿主 llm.ProviderModel JSON 布局逐字段对齐。
// Extra 无损保留宿主未来新增的未知模型字段，避免插件结构体滞后导致用户设置丢失。
type ProviderModel struct {
	ModelID          string          `json:"modelId"`
	Name             string          `json:"name,omitempty"`
	ContextWindow    int             `json:"contextWindow"`
	MaxOutputTokens  int             `json:"maxOutputTokens"`
	SupportsThinking bool            `json:"supportsThinking"`
	SupportsImages   bool            `json:"supportsImages"`
	SupportsTools    bool            `json:"supportsTools"`
	Pricing          *ModelPricing   `json:"pricing,omitempty"`
	ThinkingOptions  json.RawMessage `json:"thinkingOptions,omitempty"`
	ImageOutput      *bool           `json:"imageOutput,omitempty"`
	SupportsFastMode *bool           `json:"supportsFastMode,omitempty"`
	// CustomSpecs 标记该条模型规格是否由用户经设置页显式保存，避免同步或升级迁移覆盖手工自定义值。
	CustomSpecs bool                       `json:"customSpecs,omitempty"`
	Extra       map[string]json.RawMessage `json:"-"`
}

var knownProviderModelJSONKeys = map[string]struct{}{
	"modelId":          {},
	"name":             {},
	"contextWindow":    {},
	"maxOutputTokens":  {},
	"supportsThinking": {},
	"supportsImages":   {},
	"supportsTools":    {},
	"pricing":          {},
	"thinkingOptions":  {},
	"imageOutput":      {},
	"supportsFastMode": {},
	"customSpecs":      {},
}

// UnmarshalJSON 在解码已知模型字段的同时保留宿主新增的未知 JSON 键。
func (m *ProviderModel) UnmarshalJSON(data []byte) error {
	type alias ProviderModel
	var decoded alias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var extra map[string]json.RawMessage
	for k, v := range raw {
		if _, known := knownProviderModelJSONKeys[k]; known {
			continue
		}
		if len(strings.TrimSpace(string(v))) == 0 {
			continue
		}
		if extra == nil {
			extra = make(map[string]json.RawMessage)
		}
		extra[k] = append(json.RawMessage(nil), v...)
	}
	decoded.Extra = extra
	*m = ProviderModel(decoded)
	return nil
}

// MarshalJSON 将已知字段与 Extra 中保留的未知宿主键平铺回同一层 JSON 对象。
func (m ProviderModel) MarshalJSON() ([]byte, error) {
	type alias ProviderModel
	base, err := json.Marshal(alias(m))
	if err != nil {
		return nil, err
	}
	if len(m.Extra) == 0 {
		return base, nil
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(base, &out); err != nil {
		return nil, err
	}
	for k, v := range m.Extra {
		if _, known := knownProviderModelJSONKeys[k]; known {
			continue
		}
		if len(strings.TrimSpace(string(v))) == 0 {
			continue
		}
		out[k] = v
	}
	return json.Marshal(out)
}

// ZeroPricing 返回订阅套餐专用的全 0 人工确认定价。
func ZeroPricing() *ModelPricing {
	z1, z2 := 0.0, 0.0
	return &ModelPricing{
		Input:      0,
		Output:     0,
		CacheRead:  &z1,
		CacheWrite: &z2,
		Source:     "manual",
	}
}

// DefaultModels 返回 ChatGPT 订阅通道默认的模型配置列表（强制全 0 定价）。
func DefaultModels() []ProviderModel {
	return []ProviderModel{{
		ModelID:          "gpt-5.4",
		Name:             "GPT-5.4",
		ContextWindow:    272000,
		MaxOutputTokens:  128000,
		SupportsThinking: true,
		SupportsImages:   true,
		SupportsTools:    true,
		ThinkingOptions:  json.RawMessage(`["off","low","medium","high","xhigh"]`),
		Pricing:          ZeroPricing(),
	}}
}

// PendingRefresh 保存刷新响应带回的新凭据与待验签 id_token 检查点。
// 验签通过前绝不作为可用 AccessToken 返回给宿主。
type PendingRefresh struct {
	AccessToken       string   `json:"-"`
	RefreshToken      string   `json:"-"`
	ExpiresAt         int64    `json:"expiresAt"`
	TTLSeconds        int64    `json:"ttlSeconds,omitempty"`
	EarliestRefreshAt int64    `json:"earliestRefreshAt,omitempty"`
	Scopes            []string `json:"scopes,omitempty"`
	IDToken           string   `json:"-"`
	ReceivedAt        int64    `json:"receivedAt"`
}

// AuthState 表示内存态解密后的 ChatGPT 订阅账号与配置状态。
type AuthState struct {
	Status            ConnectionStatus `json:"status"`
	AgentHostID       string           `json:"agentHostId"`
	ClientID          string           `json:"clientId"`
	PendingClientID   string           `json:"pendingClientId,omitempty"`
	PendingAuthMode   AuthMode         `json:"pendingAuthMode,omitempty"`
	PendingHostID     string           `json:"pendingHostId,omitempty"`
	AccessToken       string           `json:"-"`
	RefreshToken      string           `json:"-"`
	ExpiresAt         int64            `json:"expiresAt"`
	TTLSeconds        int64            `json:"ttlSeconds,omitempty"`
	EarliestRefreshAt int64            `json:"earliestRefreshAt,omitempty"`
	Scopes            []string         `json:"scopes,omitempty"`
	AccountSub        string           `json:"accountSub,omitempty"`
	AccountName       string           `json:"accountName,omitempty"`
	AccountEmail      string           `json:"accountEmail,omitempty"`
	WorkspaceID       string           `json:"workspaceId,omitempty"`
	RevokeURL         string           `json:"revokeUrl,omitempty"`
	TokenURL          string           `json:"tokenUrl,omitempty"`
	PendingRefresh    *PendingRefresh  `json:"pendingRefresh,omitempty"`
	Name              string           `json:"name,omitempty"`
	Enabled           bool             `json:"enabled"`
	Models            []ProviderModel  `json:"models,omitempty"`
	ModelsInitialized bool             `json:"modelsInitialized,omitempty"`
	// RevokeUnconfirmed 仅在切换账号/工作区完成后表示旧连接远端吊销未能确认，不落盘。
	RevokeUnconfirmed bool `json:"-"`
}

// HasValidClientID 报告当前状态是否持有服务端正式签发的合法 client_id（拒绝 dynamic_agent_client 占位值）。
func (s AuthState) HasValidClientID() bool {
	return isValidIssuedClientID(s.ClientID)
}

// HasSharingScope 报告当前授权是否包含 chatgpt.tokens.use.direct 订阅额度共享权限。
func (s AuthState) HasSharingScope() bool {
	return slices.Contains(s.Scopes, chatGPTSharingScope)
}

// IsConnected 报告当前账号是否处于已连接状态（含仅登录但未授予用量共享权限的状态）。
func (s AuthState) IsConnected() bool {
	if s.Status != StatusConnected || !s.HasValidClientID() {
		return false
	}
	if !s.HasSharingScope() {
		return s.AccountSub != "" || s.AccessToken != "" || s.RefreshToken != ""
	}
	return s.AccessToken != "" || s.RefreshToken != "" || s.PendingRefresh != nil
}

// IsUsable 报告当前连接是否可用于暴露模型通道并发起 Responses 推理请求。
func (s AuthState) IsUsable() bool {
	return s.IsConnected() && s.HasSharingScope()
}

// AuthorizeOptions 控制单次 OAuth 授权行为。
type AuthorizeOptions struct {
	// Mode 指定本次授权语义；留空时按 RotateHostID 与当前连接态自动归类。
	Mode AuthMode
	// RotateHostID 为真时生成全新 AgentHostID 重新注册客户端，用于切换 ChatGPT 工作区。
	RotateHostID bool
	// Reconsent 为真时在授权链接中附带 prompt=consent，引导用户重新确认用量共享权限。
	Reconsent bool
	// OpenBrowser 覆盖本次授权拉起浏览器的回调（例如携带当次点击的手势令牌调用 ui.host_action）。
	OpenBrowser func(ctx context.Context, authURL string) error
}

type pendingRefreshDisk struct {
	SealedAccessToken  string   `json:"sealedAccessToken,omitempty"`
	SealedRefreshToken string   `json:"sealedRefreshToken,omitempty"`
	SealedIDToken      string   `json:"sealedIdToken,omitempty"`
	ExpiresAt          int64    `json:"expiresAt"`
	TTLSeconds         int64    `json:"ttlSeconds,omitempty"`
	EarliestRefreshAt  int64    `json:"earliestRefreshAt,omitempty"`
	Scopes             []string `json:"scopes,omitempty"`
	ReceivedAt         int64    `json:"receivedAt"`
}

type authDisk struct {
	Version            int                 `json:"version"`
	Status             ConnectionStatus    `json:"status,omitempty"`
	AgentHostID        string              `json:"agentHostId"`
	ClientID           string              `json:"clientId,omitempty"`
	PendingClientID    string              `json:"pendingClientId,omitempty"`
	PendingAuthMode    AuthMode            `json:"pendingAuthMode,omitempty"`
	PendingHostID      string              `json:"pendingHostId,omitempty"`
	SealedAccessToken  string              `json:"sealedAccessToken,omitempty"`
	SealedRefreshToken string              `json:"sealedRefreshToken,omitempty"`
	ExpiresAt          int64               `json:"expiresAt,omitempty"`
	TTLSeconds         int64               `json:"ttlSeconds,omitempty"`
	EarliestRefreshAt  int64               `json:"earliestRefreshAt,omitempty"`
	Scopes             []string            `json:"scopes,omitempty"`
	AccountSub         string              `json:"accountSub,omitempty"`
	AccountName        string              `json:"accountName,omitempty"`
	AccountEmail       string              `json:"accountEmail,omitempty"`
	WorkspaceID        string              `json:"workspaceId,omitempty"`
	RevokeURL          string              `json:"revokeUrl,omitempty"`
	TokenURL           string              `json:"tokenUrl,omitempty"`
	PendingRefresh     *pendingRefreshDisk `json:"pendingRefresh,omitempty"`
	Name               string              `json:"name,omitempty"`
	Enabled            bool                `json:"enabled"`
	Models             []ProviderModel     `json:"models,omitempty"`
	ModelsInitialized  bool                `json:"modelsInitialized,omitempty"`
}

type providerConfigMeta struct {
	API                string          `json:"api,omitempty"`
	Route              string          `json:"route,omitempty"`
	Enabled            *bool           `json:"enabled,omitempty"`
	ReadOnlyConnection bool            `json:"readOnlyConnection,omitempty"`
	HasKey             bool            `json:"hasKey,omitempty"`
	Models             []ProviderModel `json:"models,omitempty"`
}

func isValidIssuedClientID(raw string) bool {
	id := strings.TrimSpace(raw)
	if id == "" || len(id) > 200 || id == chatGPTDynamicClientID {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-'
		if !ok {
			return false
		}
	}
	return true
}

func parseScopes(raw string) []string {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return nil
	}
	out := make([]string, 0, len(fields))
	seen := make(map[string]struct{}, len(fields))
	for _, f := range fields {
		if _, dup := seen[f]; dup {
			continue
		}
		seen[f] = struct{}{}
		out = append(out, f)
	}
	return out
}

func isExactChatGPTBaseURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	if !strings.EqualFold(u.Scheme, "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	if !strings.EqualFold(u.Host, "api.openai.com") {
		return false
	}
	return strings.TrimRight(u.Path, "/") == "/v1"
}

func formatAccountLabel(st AuthState) string {
	email := strings.TrimSpace(st.AccountEmail)
	ws := strings.TrimSpace(st.WorkspaceID)
	name := strings.TrimSpace(st.AccountName)
	switch {
	case email != "" && ws != "":
		return email + " (" + ws + ")"
	case email != "":
		return email
	case name != "" && ws != "":
		return name + " (" + ws + ")"
	case name != "":
		return name
	case ws != "":
		return ws
	default:
		return strings.TrimSpace(st.AccountSub)
	}
}
