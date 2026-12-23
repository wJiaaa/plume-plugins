// gateway.go 负责读取、解析与 0600 原子写回 Magpie credentials.json，并将其转换为 Plume 只读连接供应商契约。
package magpie

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"slices"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	defaultContextWindow   = 200_000
	defaultMaxOutputTokens = 32_000
	defaultAPIFormat       = "openai-responses"
	pricingSourceCatalog   = "catalog"
)

// standardLevels 定义 Plume 思考档位标准顺序（从浅到深），对齐主仓模型档位约定。
var standardLevels = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"}

// PricingTier 是长上下文阶梯参考价结构，与 Plume 主仓 llm.PricingTier JSON 字段一致。
type PricingTier struct {
	AboveTokens float64  `json:"aboveTokens"`
	Input       float64  `json:"input"`
	Output      float64  `json:"output"`
	CacheRead   *float64 `json:"cacheRead,omitempty"`
	CacheWrite  *float64 `json:"cacheWrite,omitempty"`
}

// ModelPricing 是模型参考价结构，与 Plume 主仓 llm.ModelPricing JSON 字段一致。
type ModelPricing struct {
	Input      float64       `json:"input"`
	Output     float64       `json:"output"`
	CacheRead  *float64      `json:"cacheRead,omitempty"`
	CacheWrite *float64      `json:"cacheWrite,omitempty"`
	Tiers      []PricingTier `json:"tiers,omitempty"`
	Source     string        `json:"source,omitempty"`
}

// ThinkingOption 描述单个思考档位选项。
type ThinkingOption struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Detail    string `json:"detail"`
	IsDefault bool   `json:"isDefault,omitempty"`
}

// ProviderModel 描述经 ProviderInfo.Config 暴露给宿主的模型条目（字段与主仓 llm.ProviderModel 严格对齐）。
// Extra 无损承接未来宿主新增的未知模型能力字段，避免跨仓库升级前被封闭结构体静默丢弃。
type ProviderModel struct {
	ModelID          string                     `json:"modelId"`
	Name             string                     `json:"name,omitempty"`
	ContextWindow    int                        `json:"contextWindow"`
	MaxOutputTokens  int                        `json:"maxOutputTokens"`
	SupportsThinking bool                       `json:"supportsThinking"`
	SupportsImages   bool                       `json:"supportsImages"`
	SupportsTools    bool                       `json:"supportsTools"`
	Pricing          *ModelPricing              `json:"pricing,omitempty"`
	ThinkingOptions  json.RawMessage            `json:"thinkingOptions,omitempty"`
	ImageOutput      *bool                      `json:"imageOutput,omitempty"`
	SupportsFastMode *bool                      `json:"supportsFastMode,omitempty"`
	Extra            map[string]json.RawMessage `json:"-"`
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
		if len(bytes.TrimSpace(v)) == 0 {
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
		if len(bytes.TrimSpace(v)) == 0 {
			continue
		}
		out[k] = v
	}
	return json.Marshal(out)
}

// ProviderConfigMeta 对应宿主 extproviders/providers.go 解包的非敏感配置载荷。
type ProviderConfigMeta struct {
	API                string          `json:"api,omitempty"`
	Enabled            *bool           `json:"enabled,omitempty"`
	ReadOnlyConnection bool            `json:"readOnlyConnection,omitempty"`
	HasKey             bool            `json:"hasKey,omitempty"`
	Models             []ProviderModel `json:"models,omitempty"`
}

// GatewaySnapshot 汇总一次 credentials.json 解析得到的脱敏供应商信息与按需鉴权令牌。
type GatewaySnapshot struct {
	Connected    bool
	Name         string
	API          string
	BaseURL      string
	APIKey       string
	Enabled      bool
	ModelCount   int
	DefaultModel string
	Provider     *pluginapi.ProviderInfo
}

// ReadCredentials 读取并解析 <dataDir>/credentials.json。
// 文件不存在返回空 map；读失败或 JSON 非法时返回脱敏错误（绝不回显含密钥的原始内容）。
func ReadCredentials(dataDir string) (map[string]any, error) {
	path := CredentialsPath(dataDir)
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]any{}, nil
		}
		return nil, fmt.Errorf("read %s failed", CredentialsFileName)
	}
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")))
	if len(trimmed) == 0 {
		return map[string]any{}, nil
	}
	var doc map[string]any
	if err := json.Unmarshal(trimmed, &doc); err != nil || doc == nil {
		return nil, fmt.Errorf("%s is not a valid JSON object", CredentialsFileName)
	}
	return doc, nil
}

// WriteCredentials 以 0600 权限原子写回 credentials.json。
func WriteCredentials(dataDir string, doc map[string]any) error {
	if doc == nil {
		doc = map[string]any{}
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("encode %s: %w", CredentialsFileName, err)
	}
	raw = append(raw, '\n')
	return atomicWriteFile(CredentialsPath(dataDir), raw, 0o600)
}

// ParseGateway 从 credentials.json 顶层文档提取网关快照与脱敏的 ProviderInfo。
// baseUrl 或 apiKey 缺失时视为未连接，只保留可能存在的 defaultModel 引用。
func ParseGateway(doc map[string]any) GatewaySnapshot {
	snap := GatewaySnapshot{
		DefaultModel: extractDefaultModel(doc),
	}
	block, ok := doc[ProviderID].(map[string]any)
	if !ok || block == nil {
		return snap
	}
	baseURL := strings.TrimSpace(stringField(block, "baseUrl"))
	apiKey := strings.TrimSpace(stringField(block, "apiKey"))
	if baseURL == "" || apiKey == "" {
		return snap
	}

	name := cmp.Or(strings.TrimSpace(stringField(block, "name")), SourceLabel)
	apiFormat := normalizeAPIFormat(stringField(block, "api"))
	enabled := true
	if v, ok := boolField(block, "enabled"); ok {
		enabled = v
	}

	detailed, modelIDs := parseMagpieModels(block["models"])
	meta := ProviderConfigMeta{
		API:                apiFormat,
		Enabled:            &enabled,
		ReadOnlyConnection: true,
		HasKey:             true,
		Models:             detailed,
	}
	cfgRaw, _ := json.Marshal(meta)

	snap.Connected = true
	snap.Name = name
	snap.API = apiFormat
	snap.BaseURL = baseURL
	snap.APIKey = apiKey
	snap.Enabled = enabled
	snap.ModelCount = len(detailed)
	snap.Provider = &pluginapi.ProviderInfo{
		ID:      ProviderID,
		Name:    name,
		Kind:    apiFormat,
		BaseURL: baseURL,
		Models:  modelIDs,
		Config:  cfgRaw,
	}
	return snap
}

// MergeProviderSave 将 Plume 模型设置页允许编辑的字段（名称、协议、启停与模型列表）合并回 credentials.json。
// 连接地址（baseUrl）、密钥（apiKey）、defaultModel 以及 Magpie 写入的未知字段均原样保留。
func MergeProviderSave(doc map[string]any, req pluginapi.ProviderSaveRequest) (map[string]any, error) {
	if strings.TrimSpace(req.Provider.ID) != ProviderID {
		return nil, pluginapi.NewError(pluginapi.CodeNotFound, "unknown provider id")
	}
	prevBlock, ok := doc[ProviderID].(map[string]any)
	if !ok || prevBlock == nil {
		return nil, pluginapi.NewError(pluginapi.CodeNotFound, "magpie gateway is not connected")
	}
	if strings.TrimSpace(stringField(prevBlock, "baseUrl")) == "" || strings.TrimSpace(stringField(prevBlock, "apiKey")) == "" {
		return nil, pluginapi.NewError(pluginapi.CodeNotFound, "magpie gateway is not connected")
	}

	var meta ProviderConfigMeta
	if trimmed := bytes.TrimSpace(req.Provider.Config); len(trimmed) > 0 && trimmed[0] == '{' {
		if err := json.Unmarshal(trimmed, &meta); err != nil {
			return nil, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid provider config payload")
		}
	}

	nextDoc := maps.Clone(doc)
	if nextDoc == nil {
		nextDoc = map[string]any{}
	}
	nextBlock := maps.Clone(prevBlock)

	if name := strings.TrimSpace(req.Provider.Name); name != "" {
		nextBlock["name"] = name
	}
	if rawAPI := cmp.Or(strings.TrimSpace(meta.API), strings.TrimSpace(req.Provider.Kind)); rawAPI != "" {
		nextBlock["api"] = normalizeAPIFormat(rawAPI)
	}
	if meta.Enabled != nil {
		nextBlock["enabled"] = *meta.Enabled
	}

	existingExtras := map[string]map[string]any{}
	if prevModels, ok := prevBlock["models"].([]any); ok {
		for _, item := range prevModels {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if id := strings.TrimSpace(stringField(m, "id")); id != "" {
				existingExtras[id] = m
			}
		}
	}

	savedModels := collectSavedModels(meta.Models, req.Provider.Models)
	encodedModels := make([]any, 0, len(savedModels))
	for _, m := range savedModels {
		entry := map[string]any{}
		if prev, ok := existingExtras[m.ModelID]; ok {
			maps.Copy(entry, prev)
		}
		entry["id"] = m.ModelID
		entry["name"] = cmp.Or(strings.TrimSpace(m.Name), m.ModelID)
		if m.ContextWindow > 0 {
			entry["context"] = m.ContextWindow
		} else {
			delete(entry, "context")
		}
		if m.MaxOutputTokens > 0 {
			entry["output"] = m.MaxOutputTokens
		} else {
			delete(entry, "output")
		}
		delete(entry, "maxOutputTokens")
		delete(entry, "maxTokens")

		entry["supportsThinking"] = m.SupportsThinking
		entry["images"] = m.SupportsImages
		delete(entry, "supportsImages")
		entry["supportsTools"] = m.SupportsTools

		if len(bytes.TrimSpace(m.ThinkingOptions)) > 0 {
			var decoded any
			if err := json.Unmarshal(m.ThinkingOptions, &decoded); err == nil {
				entry["thinkingOptions"] = decoded
			}
		} else {
			delete(entry, "thinkingOptions")
		}

		// 按模型目录补的参考价不写回文件，避免把目录快照固化进 credentials.json。
		if m.Pricing != nil && strings.TrimSpace(m.Pricing.Source) != pricingSourceCatalog {
			entry["pricing"] = m.Pricing
		} else {
			delete(entry, "pricing")
		}

		if m.ImageOutput != nil {
			entry["imageOutput"] = *m.ImageOutput
		} else {
			delete(entry, "imageOutput")
		}
		if m.SupportsFastMode != nil {
			entry["supportsFastMode"] = *m.SupportsFastMode
		} else {
			delete(entry, "supportsFastMode")
		}
		if len(m.Extra) > 0 {
			extraObj := make(map[string]any, len(m.Extra))
			for k, rawVal := range m.Extra {
				var decoded any
				if err := json.Unmarshal(rawVal, &decoded); err == nil {
					extraObj[k] = decoded
				}
			}
			if len(extraObj) > 0 {
				entry["plumeExtra"] = extraObj
			} else {
				delete(entry, "plumeExtra")
			}
		} else {
			delete(entry, "plumeExtra")
		}
		encodedModels = append(encodedModels, entry)
	}
	nextBlock["models"] = encodedModels
	nextDoc[ProviderID] = nextBlock
	return nextDoc, nil
}

// RemoveProviderFromDoc 返回删除 magpie 网关块后的 credentials.json 副本，保留其余顶层键。
func RemoveProviderFromDoc(doc map[string]any) map[string]any {
	next := maps.Clone(doc)
	if next == nil {
		return map[string]any{}
	}
	delete(next, ProviderID)
	return next
}

func extractDefaultModel(doc map[string]any) string {
	val, ok := doc["defaultModel"].(string)
	if !ok {
		return ""
	}
	val = strings.TrimSpace(val)
	if !strings.HasPrefix(val, ModelPrefix) || len(val) <= len(ModelPrefix) {
		return ""
	}
	return val
}

func normalizeAPIFormat(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "openai-responses", "responses":
		return defaultAPIFormat
	case "openai-chat-completions", "openai", "openai-chat":
		return "openai-chat-completions"
	case "anthropic-messages", "anthropic":
		return "anthropic-messages"
	default:
		return strings.TrimSpace(raw)
	}
}

func parseMagpieModels(raw any) ([]ProviderModel, []string) {
	items, ok := raw.([]any)
	if !ok || len(items) == 0 {
		return nil, nil
	}
	models := make([]ProviderModel, 0, len(items))
	ids := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id := strings.TrimSpace(stringField(m, "id"))
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}

		name := cmp.Or(strings.TrimSpace(stringField(m, "name")), id)
		ctxWin := positiveIntField(m, "context")
		if ctxWin <= 0 {
			ctxWin = defaultContextWindow
		}
		maxOut := positiveIntField(m, "output")
		if maxOut <= 0 {
			maxOut = positiveIntField(m, "maxOutputTokens")
		}
		if maxOut <= 0 {
			maxOut = positiveIntField(m, "maxTokens")
		}
		if maxOut <= 0 {
			maxOut = defaultMaxOutputTokens
		}
		if maxOut > ctxWin {
			maxOut = ctxWin
		}

		supportsThinking := true
		if v, ok := boolField(m, "supportsThinking"); ok {
			supportsThinking = v
		}
		supportsImages := false
		if v, ok := boolField(m, "images"); ok {
			supportsImages = v
		} else if v, ok := boolField(m, "supportsImages"); ok {
			supportsImages = v
		}
		supportsTools := true
		if v, ok := boolField(m, "supportsTools"); ok {
			supportsTools = v
		}

		var imageOutput *bool
		if v, ok := boolField(m, "imageOutput"); ok {
			cp := v
			imageOutput = &cp
		}
		var supportsFastMode *bool
		if v, ok := boolField(m, "supportsFastMode"); ok {
			cp := v
			supportsFastMode = &cp
		}
		extra := extractPlumeExtra(m["plumeExtra"])

		thinkingRaw := extractThinkingOptions(m)
		pricing := extractPricing(m["pricing"])

		models = append(models, ProviderModel{
			ModelID:          id,
			Name:             name,
			ContextWindow:    ctxWin,
			MaxOutputTokens:  maxOut,
			SupportsThinking: supportsThinking,
			SupportsImages:   supportsImages,
			SupportsTools:    supportsTools,
			Pricing:          pricing,
			ThinkingOptions:  thinkingRaw,
			ImageOutput:      imageOutput,
			SupportsFastMode: supportsFastMode,
			Extra:            extra,
		})
		ids = append(ids, id)
	}
	return models, ids
}

func extractPlumeExtra(raw any) map[string]json.RawMessage {
	obj, ok := raw.(map[string]any)
	if !ok || len(obj) == 0 {
		return nil
	}
	out := make(map[string]json.RawMessage, len(obj))
	for k, v := range obj {
		if _, known := knownProviderModelJSONKeys[k]; known {
			continue
		}
		b, err := json.Marshal(v)
		if err != nil || len(bytes.TrimSpace(b)) == 0 {
			continue
		}
		out[k] = b
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func extractThinkingOptions(m map[string]any) json.RawMessage {
	if rawOpts, exists := m["thinkingOptions"]; exists && rawOpts != nil {
		if b, err := json.Marshal(rawOpts); err == nil && len(bytes.TrimSpace(b)) > 2 {
			return b
		}
	}
	rawEfforts, ok := m["efforts"].([]any)
	if !ok || len(rawEfforts) == 0 {
		return nil
	}
	levels := make([]string, 0, len(rawEfforts))
	for _, item := range rawEfforts {
		s, ok := item.(string)
		if !ok {
			continue
		}
		s = strings.ToLower(strings.TrimSpace(s))
		if s == "none" {
			s = "off"
		}
		levels = append(levels, s)
	}
	opts := buildThinkingOptions(levels)
	if len(opts) == 0 {
		return nil
	}
	b, err := json.Marshal(opts)
	if err != nil {
		return nil
	}
	return b
}

// buildThinkingOptions 按标准顺序筛选合法档位；默认档优先选 medium，其次往深、再往浅，最后才落到 off。
func buildThinkingOptions(levels []string) []ThinkingOption {
	present := make([]string, 0, len(standardLevels))
	for _, lvl := range standardLevels {
		if slices.Contains(levels, lvl) {
			present = append(present, lvl)
		}
	}
	if len(present) == 0 {
		return nil
	}
	mid := slices.Index(standardLevels, "medium")
	order := make([]string, 0, len(standardLevels))
	order = append(order, standardLevels[mid:]...)
	for i := mid - 1; i >= 1; i-- {
		order = append(order, standardLevels[i])
	}
	order = append(order, "off")

	defaultID := ""
	for _, cand := range order {
		if slices.Contains(present, cand) {
			defaultID = cand
			break
		}
	}

	out := make([]ThinkingOption, len(present))
	for i, id := range present {
		out[i] = ThinkingOption{
			ID:        id,
			Label:     id,
			Detail:    "",
			IsDefault: id == defaultID,
		}
	}
	return out
}

func extractPricing(raw any) *ModelPricing {
	obj, ok := raw.(map[string]any)
	if !ok || obj == nil {
		return nil
	}
	inVal, inOK := finiteFloatField(obj, "input")
	outVal, outOK := finiteFloatField(obj, "output")
	if !inOK || !outOK || inVal < 0 || outVal < 0 {
		return nil
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return nil
	}
	var p ModelPricing
	if err := json.Unmarshal(b, &p); err != nil {
		return nil
	}
	return &p
}

func collectSavedModels(detailed []ProviderModel, fallbackIDs []string) []ProviderModel {
	out := make([]ProviderModel, 0, len(detailed)+len(fallbackIDs))
	seen := make(map[string]struct{}, len(detailed)+len(fallbackIDs))
	for _, m := range detailed {
		id := strings.TrimSpace(m.ModelID)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		m.ModelID = id
		out = append(out, m)
	}
	for _, rawID := range fallbackIDs {
		id := strings.TrimSpace(rawID)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, ProviderModel{
			ModelID:          id,
			Name:             id,
			ContextWindow:    defaultContextWindow,
			MaxOutputTokens:  defaultMaxOutputTokens,
			SupportsThinking: true,
			SupportsTools:    true,
		})
	}
	return out
}

func stringField(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func boolField(m map[string]any, key string) (bool, bool) {
	v, ok := m[key].(bool)
	return v, ok
}

func positiveIntField(m map[string]any, key string) int {
	f, ok := finiteFloatField(m, key)
	if !ok || f <= 0 {
		return 0
	}
	return int(f)
}

func finiteFloatField(m map[string]any, key string) (float64, bool) {
	switch v := m[key].(type) {
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, false
		}
		return v, true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case json.Number:
		f, err := v.Float64()
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	default:
		return 0, false
	}
}
