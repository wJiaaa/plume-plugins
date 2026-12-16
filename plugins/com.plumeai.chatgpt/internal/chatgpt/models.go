// models.go 实现官方 GET /v1/models（Sign in with ChatGPT 订阅模型目录）查询、逐项可见性过滤与模型能力合并。
package chatgpt

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"
)

const (
	maxModelsCatalogBytes = 2 << 20
	maxModelFieldRunes    = 200
)

// DiscoveredModel 表示官方 /v1/models 返回的单条可见 ChatGPT 订阅模型摘要。
type DiscoveredModel struct {
	Slug        string
	DisplayName string
}

// FetchModels 使用有效 OAuth access_token 查询当前 ChatGPT 账号可用的模型清单（仅保留 visibility=="list"）。
// 按官方 models.ts 逐项先检查对象类型与 visibility，隐藏条目的异常字段绝不影响整份目录解析。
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
		out = append(out, DiscoveredModel{Slug: slug, DisplayName: name})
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

// MergeDiscoveredModels 将官方发现的可见模型列表与本地配置合并，保留已有模型的自定义能力参数并强制全 0 定价。
// 当 discovered 为非 nil 空切片时明确返回空目录，区分已确认空目录与未同步状态。
func MergeDiscoveredModels(existing []ProviderModel, discovered []DiscoveredModel) []ProviderModel {
	if discovered == nil {
		out := make([]ProviderModel, len(existing))
		for i, m := range existing {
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
			if strings.TrimSpace(prev.Name) == "" || prev.Name == prev.ModelID {
				prev.Name = d.DisplayName
			}
			prev.ModelID = d.Slug
			prev.Pricing = ZeroPricing()
			out = append(out, prev)
			continue
		}
		out = append(out, defaultModelTemplate(d.Slug, d.DisplayName))
	}
	return out
}

func defaultModelTemplate(slug, displayName string) ProviderModel {
	name := cmp.Or(strings.TrimSpace(displayName), strings.TrimSpace(slug))
	low := strings.ToLower(strings.TrimSpace(slug))
	switch {
	case strings.HasPrefix(low, "gpt-5"):
		return ProviderModel{
			ModelID:          slug,
			Name:             name,
			ContextWindow:    272000,
			MaxOutputTokens:  128000,
			SupportsThinking: true,
			SupportsImages:   true,
			SupportsTools:    true,
			ThinkingOptions:  json.RawMessage(`["off","low","medium","high","xhigh"]`),
			Pricing:          ZeroPricing(),
		}
	case strings.HasPrefix(low, "o1") || strings.HasPrefix(low, "o3") || strings.HasPrefix(low, "o4"):
		return ProviderModel{
			ModelID:          slug,
			Name:             name,
			ContextWindow:    200000,
			MaxOutputTokens:  100000,
			SupportsThinking: true,
			SupportsImages:   true,
			SupportsTools:    true,
			ThinkingOptions:  json.RawMessage(`["low","medium","high"]`),
			Pricing:          ZeroPricing(),
		}
	case strings.HasPrefix(low, "gpt-4.1") || strings.HasPrefix(low, "gpt-4o"):
		return ProviderModel{
			ModelID:          slug,
			Name:             name,
			ContextWindow:    128000,
			MaxOutputTokens:  16384,
			SupportsThinking: false,
			SupportsImages:   true,
			SupportsTools:    true,
			Pricing:          ZeroPricing(),
		}
	default:
		return ProviderModel{
			ModelID:          slug,
			Name:             name,
			ContextWindow:    128000,
			MaxOutputTokens:  32768,
			SupportsThinking: true,
			SupportsImages:   true,
			SupportsTools:    true,
			ThinkingOptions:  json.RawMessage(`["off","low","medium","high"]`),
			Pricing:          ZeroPricing(),
		}
	}
}
