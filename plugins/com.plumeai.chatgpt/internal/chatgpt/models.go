// models.go 实现官方 GET /v1/models（Sign in with ChatGPT 订阅模型目录）查询、逐项可见性过滤、
// 上游规格字段提取与模型列表合并；上游未给出上下文窗口时留 0 交由宿主模型目录自动补齐。
package chatgpt

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"
)

const (
	maxModelsCatalogBytes = 2 << 20
	maxModelFieldRunes    = 200
	minContextWindow      = 1024
	maxContextWindow      = 10_000_000
	minOutputTokens       = 256
	maxOutputTokens       = 2_000_000
)

// DiscoveredModel 表示官方 /v1/models 返回的单条可见 ChatGPT 订阅模型摘要及可选能力上限。
type DiscoveredModel struct {
	Slug            string
	DisplayName     string
	ContextWindow   int
	MaxOutputTokens int
	ThinkingLevels  []string
	SupportsImages  *bool
}

// FetchModels 使用有效 OAuth access_token 查询当前 ChatGPT 账号可用的模型清单（仅保留 visibility=="list"）。
// 按官方 models.ts 逐项先检查对象类型与 visibility，隐藏条目的异常字段绝不影响整份目录解析；
// 同时尽可能提取上游返回的上下文窗口、输出上限、思考档位与图片模态字段。
func FetchModels(ctx context.Context, client *http.Client, baseURL, accessToken string) ([]DiscoveredModel, error) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = ChatGPTBaseURL
	}
	if err := validateModelsBaseURL(base); err != nil {
		return nil, err
	}
	tok := strings.TrimSpace(accessToken)
	if tok == "" {
		return nil, ErrOAuthInvalidToken
	}
	if client == nil {
		client = &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/models", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("authorization", "Bearer "+tok)
	req.Header.Set("accept", "application/json")
	req.Header.Set("user-agent", "Plume")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxModelsCatalogBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &oauthHTTPStatusError{status: resp.StatusCode, label: "models"}
	}

	var doc struct {
		Models []json.RawMessage `json:"models"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || doc.Models == nil {
		return nil, fmt.Errorf("invalid model catalog response")
	}

	out := make([]DiscoveredModel, 0, len(doc.Models))
	seen := make(map[string]struct{}, len(doc.Models))
	for _, elem := range doc.Models {
		var obj map[string]any
		if err := json.Unmarshal(elem, &obj); err != nil || obj == nil {
			continue
		}
		vis, _ := obj["visibility"].(string)
		if vis != "list" {
			continue
		}
		rawSlug, okSlug := obj["slug"].(string)
		rawName, okName := obj["display_name"].(string)
		slug := strings.TrimSpace(rawSlug)
		name := strings.TrimSpace(rawName)
		if !okSlug || !okName || slug == "" || name == "" ||
			utf8.RuneCountInString(rawSlug) > maxModelFieldRunes || utf8.RuneCountInString(rawName) > maxModelFieldRunes {
			return nil, fmt.Errorf("incomplete model catalog entry")
		}
		if _, dup := seen[slug]; dup {
			continue
		}
		seen[slug] = struct{}{}
		out = append(out, DiscoveredModel{
			Slug:            slug,
			DisplayName:     name,
			ContextWindow:   parseBoundedIntField(obj, minContextWindow, maxContextWindow, "context_window", "context_length", "max_context_tokens", "max_context_length", "input_token_limit"),
			MaxOutputTokens: parseBoundedIntField(obj, minOutputTokens, maxOutputTokens, "max_output_tokens", "output_token_limit", "max_completion_tokens"),
			ThinkingLevels:  parseReasoningLevels(obj),
			SupportsImages:  parseSupportsImages(obj),
		})
	}
	return out, nil
}

func validateModelsBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return fmt.Errorf("invalid models base url")
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return nil
	case "http":
		if isLoopbackHost(u.Hostname()) {
			return nil
		}
	}
	return fmt.Errorf("disallowed models url scheme %q", u.Scheme)
}

func parseBoundedIntField(obj map[string]any, minVal, maxVal int, keys ...string) int {
	for _, key := range keys {
		raw, ok := obj[key]
		if !ok || raw == nil {
			continue
		}
		if f, ok := raw.(float64); ok && !math.IsNaN(f) && !math.IsInf(f, 0) && f == math.Trunc(f) {
			v := int(f)
			if v >= minVal && v <= maxVal {
				return v
			}
		}
	}
	return 0
}

func parseReasoningLevels(obj map[string]any) []string {
	for _, key := range []string{"supported_reasoning_levels", "reasoning_levels", "thinking_levels"} {
		raw, ok := obj[key]
		if !ok || raw == nil {
			continue
		}
		arr, ok := raw.([]any)
		if !ok {
			continue
		}
		out := make([]string, 0, len(arr))
		seen := make(map[string]struct{}, len(arr))
		add := func(level string) {
			level = strings.ToLower(strings.TrimSpace(level))
			if level == "" || len(level) > 32 {
				return
			}
			if _, dup := seen[level]; dup {
				return
			}
			seen[level] = struct{}{}
			out = append(out, level)
		}
		for _, item := range arr {
			switch v := item.(type) {
			case string:
				add(v)
			case map[string]any:
				if effort, ok := v["effort"].(string); ok {
					add(effort)
				} else if id, ok := v["id"].(string); ok {
					add(id)
				}
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}

func parseSupportsImages(obj map[string]any) *bool {
	raw, ok := obj["input_modalities"]
	if !ok || raw == nil {
		return nil
	}
	arr, ok := raw.([]any)
	if !ok || len(arr) == 0 {
		return nil
	}
	hasImage := false
	for _, item := range arr {
		if s, ok := item.(string); ok && strings.EqualFold(strings.TrimSpace(s), "image") {
			hasImage = true
			break
		}
	}
	return &hasImage
}

// MergeDiscoveredModels 将官方发现的可见模型列表与本地配置合并，保留用户自定义能力参数并强制全 0 定价。
// 上游未下发上下文窗口时留 0 交由宿主模型目录补齐，同时自动清理旧版插件误写入的硬编码 128k 兜底规格。
// 当 discovered 为非 nil 空切片时明确返回空目录，区分已确认空目录与未同步状态。
func MergeDiscoveredModels(existing []ProviderModel, discovered []DiscoveredModel) []ProviderModel {
	if discovered == nil {
		out := make([]ProviderModel, len(existing))
		for i, m := range existing {
			m = clearLegacyFallbackTemplate(m)
			m.Pricing = ZeroPricing()
			out[i] = m
		}
		return out
	}
	if len(discovered) == 0 {
		return []ProviderModel{}
	}

	existingByID := make(map[string]ProviderModel, len(existing))
	for _, m := range existing {
		if id := strings.TrimSpace(m.ModelID); id != "" {
			existingByID[id] = m
		}
	}

	out := make([]ProviderModel, 0, len(discovered))
	for _, d := range discovered {
		if prev, ok := existingByID[d.Slug]; ok {
			prev = mergeExistingWithDiscovered(prev, d)
			out = append(out, prev)
			continue
		}
		out = append(out, discoveredToProviderModel(d))
	}
	return out
}

func mergeExistingWithDiscovered(prev ProviderModel, d DiscoveredModel) ProviderModel {
	if strings.TrimSpace(prev.Name) == "" || prev.Name == prev.ModelID {
		prev.Name = d.DisplayName
	}
	prev.ModelID = d.Slug
	prev.Pricing = ZeroPricing()

	// 尊重用户在设置页显式保存或手工修改过的自定义参数；仅对未自定义或命中旧版错误兜底的条目刷新上游/目录规格。
	if !prev.CustomSpecs {
		prev = clearLegacyFallbackTemplate(prev)
		if prev.ContextWindow <= 0 {
			if d.ContextWindow > 0 {
				return discoveredToProviderModelWithName(d, prev.Name)
			}
			// 上游也未下发上下文窗口时保持 0，并应用上游明确给出的部分字段，剩余交由宿主目录补齐。
			return discoveredToProviderModelWithName(d, prev.Name)
		}
	}
	return prev
}

func discoveredToProviderModel(d DiscoveredModel) ProviderModel {
	name := cmp.Or(strings.TrimSpace(d.DisplayName), strings.TrimSpace(d.Slug))
	return discoveredToProviderModelWithName(d, name)
}

func discoveredToProviderModelWithName(d DiscoveredModel, name string) ProviderModel {
	m := ProviderModel{
		ModelID:         strings.TrimSpace(d.Slug),
		Name:            cmp.Or(strings.TrimSpace(name), strings.TrimSpace(d.Slug)),
		ContextWindow:   d.ContextWindow,
		MaxOutputTokens: d.MaxOutputTokens,
		Pricing:         ZeroPricing(),
	}
	if m.ContextWindow > 0 {
		// 上游已返回明确上下文上限，补齐常规对话能力默认位并尊重上游显式思考/图片声明。
		m.SupportsTools = true
		m.SupportsImages = true
		if d.SupportsImages != nil {
			m.SupportsImages = *d.SupportsImages
		}
		if len(d.ThinkingLevels) > 0 {
			m.SupportsThinking = true
			if raw, err := json.Marshal(d.ThinkingLevels); err == nil {
				m.ThinkingOptions = raw
			}
		}
		return m
	}
	// 上游未提供 context_window 时，若也没提供其他能力字段则全部留零，交由宿主从内置/同步模型目录补齐。
	if len(d.ThinkingLevels) > 0 {
		m.SupportsThinking = true
		if raw, err := json.Marshal(d.ThinkingLevels); err == nil {
			m.ThinkingOptions = raw
		}
	}
	if d.SupportsImages != nil {
		m.SupportsImages = *d.SupportsImages
	}
	return m
}

// isLegacyFallbackTemplate 识别旧版 defaultModelTemplate 误写的硬编码上限（例如 gpt-6* 128k/32k、gpt-4.1* 128k/16k、
// gpt-5~5.3 272k/128k），用于无损清理存量自动同步条目而不影响用户显式保存的自定义配置。
func isLegacyFallbackTemplate(m ProviderModel) bool {
	if m.CustomSpecs {
		return false
	}
	low := strings.ToLower(strings.TrimSpace(m.ModelID))
	switch {
	case m.ContextWindow == 128000 && m.MaxOutputTokens == 32768:
		return true
	case strings.HasPrefix(low, "gpt-4.1") && m.ContextWindow == 128000 && m.MaxOutputTokens == 16384:
		return true
	case strings.HasPrefix(low, "gpt-5") &&
		!strings.HasPrefix(low, "gpt-5.4") &&
		!strings.HasPrefix(low, "gpt-5.5") &&
		!strings.HasPrefix(low, "gpt-5.6") &&
		m.ContextWindow == 272000 && m.MaxOutputTokens == 128000:
		return true
	default:
		return false
	}
}

func clearLegacyFallbackTemplate(m ProviderModel) ProviderModel {
	if !isLegacyFallbackTemplate(m) {
		return m
	}
	m.ContextWindow = 0
	m.MaxOutputTokens = 0
	m.SupportsThinking = false
	m.SupportsImages = false
	m.SupportsTools = false
	m.ThinkingOptions = nil
	return m
}
