// discovery_models.go 实现 Codex CLI 版本提取、model/list 到 EngineModel 映射与模型能力元数据提取。
package engine

import (
	"math"
	"regexp"
	"strings"
	"unicode"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	// ModelCacheStoreKey 是模型目录缓存写入插件 store 的固定键名（由 enginekit.ModelCatalogCache 管理）。
	ModelCacheStoreKey = "codex.modelCatalogCache"
	// ModelMetaStoreKey 是 Codex 专属模型能力元数据（思考档位/Fast 支持/实测窗口）的持久化键名。
	ModelMetaStoreKey = "codex.modelMetaCache"
	// RateLimitsStoreKey 是账号配额快照写入插件 store 的固定键名。
	RateLimitsStoreKey = "codex.rateLimitsSnapshot"

	maxEngineModels    = 256
	maxThinkingOptions = 16
)

var (
	reCodexSemver = regexp.MustCompile(`\bv?(\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?)\b`)
	effortLabels  = map[string]string{
		"none":    "None",
		"minimal": "Minimal",
		"low":     "Low",
		"medium":  "Medium",
		"high":    "High",
		"xhigh":   "Extra High",
		"max":     "Max",
		"ultra":   "Ultra",
	}
	validReasoningEfforts = map[string]bool{
		"none":    true,
		"minimal": true,
		"low":     true,
		"medium":  true,
		"high":    true,
		"xhigh":   true,
		"max":     true,
		"ultra":   true,
	}
)

// CLIInfo 描述本机 codex 可执行文件探测结果（含宿主下发的只读受保护目录列表）。
type CLIInfo struct {
	Found         bool     `json:"found"`
	Path          string   `json:"path,omitempty"`
	Version       *string  `json:"version,omitempty"`
	Fingerprint   string   `json:"fingerprint,omitempty"`
	Platform      string   `json:"platform,omitempty"`
	ProtectedDirs []string `json:"protectedDirs,omitempty"`
	Error         string   `json:"error,omitempty"`
}

// CachedModelMeta 记录单个模型的默认思考强度、支持档位与 Fast mode 支持标记。
type CachedModelMeta struct {
	DefaultEffort    string   `json:"defaultEffort,omitempty"`
	SupportedEfforts []string `json:"supportedEfforts,omitempty"`
	SupportsFast     *bool    `json:"supportsFast,omitempty"`
}

// Clone 返回 CachedModelMeta 的深拷贝。
func (m CachedModelMeta) Clone() CachedModelMeta {
	cp := CachedModelMeta{DefaultEffort: m.DefaultEffort}
	if len(m.SupportedEfforts) > 0 {
		cp.SupportedEfforts = append([]string(nil), m.SupportedEfforts...)
	}
	if m.SupportsFast != nil {
		b := *m.SupportsFast
		cp.SupportsFast = &b
	}
	return cp
}

// StoredModelCatalogCache 是持久化在插件 KV store 中的模型目录缓存结构。
type StoredModelCatalogCache struct {
	Fingerprint     string                     `json:"fingerprint"`
	Version         *string                    `json:"version,omitempty"`
	CachedAtMs      int64                      `json:"cachedAtMs"`
	Models          []pluginapi.EngineModel    `json:"models"`
	ModelMeta       map[string]CachedModelMeta `json:"modelMeta,omitempty"`
	ObservedWindows map[string]int             `json:"observedWindows,omitempty"`
}

// StoredRateLimitsSnapshot 是持久化在插件 KV store 中的账号配额快照结构。
type StoredRateLimitsSnapshot struct {
	Snapshot     *protocol.AccountRateLimitSnapshot `json:"snapshot"`
	FetchedAtMs  int64                              `json:"fetchedAtMs"`
	IsThirdParty bool                               `json:"isThirdParty,omitempty"`
}

// ParseCodexVersion 从 `codex --version` 输出中提取 semver 版本号。
func ParseCodexVersion(output string) string {
	trimmed := strings.TrimSpace(output)
	if trimmed == "" {
		return ""
	}
	m := reCodexSemver.FindStringSubmatch(trimmed)
	if len(m) < 2 {
		return ""
	}
	return m[1]
}

// MapCodexModelsToEngineModels 将 Codex model/list 原始项转换为满足 Plume 严格解码约束的 EngineModel 列表。
func MapCodexModelsToEngineModels(items []map[string]any) []pluginapi.EngineModel {
	if len(items) == 0 {
		return []pluginapi.EngineModel{}
	}
	result := make([]pluginapi.EngineModel, 0, len(items))
	seenIDs := make(map[string]bool)

	for _, item := range items {
		if item == nil {
			continue
		}
		if hidden, _ := item["hidden"].(bool); hidden {
			continue
		}
		modelID := strings.TrimSpace(strVal(item["model"]))
		if modelID == "" {
			modelID = strings.TrimSpace(strVal(item["id"]))
		}
		if modelID == "" || seenIDs[modelID] {
			continue
		}
		rawName := strings.TrimSpace(strVal(item["displayName"]))
		if rawName == "" {
			rawName = modelID
		}
		name := sanitizeDisplayText(rawName, 128)
		if name == "" {
			name = sanitizeDisplayText(modelID, 128)
		}
		if name == "" {
			continue
		}

		defaultEffort := strings.ToLower(strings.TrimSpace(strVal(item["defaultReasoningEffort"])))
		var options []pluginapi.EngineThinkingOption
		seenEfforts := make(map[string]bool)
		if rawEfforts, ok := item["supportedReasoningEfforts"].([]any); ok {
			for _, entry := range rawEfforts {
				if len(options) >= maxThinkingOptions {
					break
				}
				id := extractEffortID(entry)
				if id == "" {
					continue
				}
				key := strings.ToLower(id)
				if seenEfforts[key] {
					continue
				}
				seenEfforts[key] = true
				options = append(options, pluginapi.EngineThinkingOption{
					ID:        id,
					Label:     formatEffortLabel(id),
					IsDefault: defaultEffort != "" && key == defaultEffort,
				})
			}
		}

		em := pluginapi.EngineModel{
			EngineID:         "codex",
			ModelID:          modelID,
			Name:             name,
			ContextWindow:    extractPositiveInt(item["contextWindow"]),
			MaxOutputTokens:  extractPositiveInt(item["maxOutputTokens"]),
			SupportsThinking: len(options) > 0,
			SupportsImages:   extractSupportsImages(item),
			SupportsTools:    true,
			ThinkingOptions:  options,
		}
		seenIDs[modelID] = true
		result = append(result, em)
		if len(result) >= maxEngineModels {
			break
		}
	}
	return result
}

func buildModelMetaRecord(items []map[string]any) map[string]CachedModelMeta {
	meta := make(map[string]CachedModelMeta)
	for _, item := range items {
		if item == nil {
			continue
		}
		if hidden, _ := item["hidden"].(bool); hidden {
			continue
		}
		modelID := strings.TrimSpace(strVal(item["model"]))
		if modelID == "" {
			modelID = strings.TrimSpace(strVal(item["id"]))
		}
		if modelID == "" {
			continue
		}
		entry := CachedModelMeta{
			DefaultEffort:    normalizeReasoningEffort(strVal(item["defaultReasoningEffort"])),
			SupportedEfforts: extractSupportedEfforts(item["supportedReasoningEfforts"]),
			SupportsFast:     supportsFastTier(item),
		}
		meta[modelID] = entry
	}
	return meta
}

func sanitizeDisplayText(raw string, maxRunes int) string {
	var b strings.Builder
	prevSpace := true
	for _, r := range raw {
		if r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	s := strings.TrimSpace(b.String())
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return strings.TrimSpace(string(runes[:maxRunes]))
}

func normalizeReasoningEffort(raw string) string {
	norm := strings.ToLower(strings.TrimSpace(raw))
	if validReasoningEfforts[norm] {
		return norm
	}
	return ""
}

func formatEffortLabel(effortID string) string {
	if lbl, ok := effortLabels[strings.ToLower(effortID)]; ok {
		return lbl
	}
	cleaned := sanitizeDisplayText(effortID, 80)
	if cleaned == "" {
		return "Default"
	}
	return strings.ToUpper(cleaned[:1]) + cleaned[1:]
}

func extractEffortID(entry any) string {
	if s, ok := entry.(string); ok {
		return sanitizeDisplayText(s, 64)
	}
	rec, ok := entry.(map[string]any)
	if !ok || rec == nil {
		return ""
	}
	for _, k := range []string{"reasoningEffort", "effort", "id"} {
		if s := strVal(rec[k]); s != "" {
			return sanitizeDisplayText(s, 64)
		}
	}
	return ""
}

func extractSupportedEfforts(raw any) []string {
	list, ok := raw.([]any)
	if !ok || len(list) == 0 {
		return nil
	}
	var out []string
	seen := make(map[string]bool)
	for _, entry := range list {
		norm := normalizeReasoningEffort(extractEffortID(entry))
		if norm == "" || seen[norm] {
			continue
		}
		seen[norm] = true
		out = append(out, norm)
		if len(out) >= maxThinkingOptions {
			break
		}
	}
	return out
}

func isFastTierID(raw string) bool {
	norm := strings.ToLower(strings.TrimSpace(raw))
	return norm == "fast" || norm == "priority"
}

func isFastTierEntry(entry any) bool {
	if s, ok := entry.(string); ok {
		return isFastTierID(s)
	}
	if rec, ok := entry.(map[string]any); ok {
		return isFastTierID(strVal(rec["id"])) || isFastTierID(strVal(rec["tier"])) || isFastTierID(strVal(rec["name"]))
	}
	return false
}

func supportsFastTier(item map[string]any) *bool {
	if b, ok := item["supportsFast"].(bool); ok {
		return &b
	}
	if b, ok := item["supportsFastMode"].(bool); ok {
		return &b
	}
	if isFastTierID(strVal(item["defaultServiceTier"])) {
		t := true
		return &t
	}
	sawTierMeta := false
	for _, key := range []string{"serviceTiers", "additionalSpeedTiers", "supportedServiceTiers"} {
		if list, ok := item[key].([]any); ok {
			sawTierMeta = true
			for _, entry := range list {
				if isFastTierEntry(entry) {
					t := true
					return &t
				}
			}
		}
	}
	if sawTierMeta {
		f := false
		return &f
	}
	return nil
}

func extractSupportsImages(item map[string]any) bool {
	modalities, ok := item["inputModalities"].([]any)
	if !ok || len(modalities) == 0 {
		return true
	}
	for _, m := range modalities {
		if s, ok := m.(string); ok && strings.ToLower(strings.TrimSpace(s)) == "image" {
			return true
		}
	}
	return false
}

func extractPositiveInt(v any) int {
	f, ok := v.(float64)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	n := int(f)
	if n <= 0 || n > 1<<30 {
		return 0
	}
	return n
}

func strVal(v any) string {
	s, _ := v.(string)
	return s
}
