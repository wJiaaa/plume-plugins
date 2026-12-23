package magpie

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func TestParseGatewayMappingAndReadOnlyConnection(t *testing.T) {
	if snap := ParseGateway(map[string]any{}); snap.Connected || snap.Provider != nil {
		t.Fatalf("empty doc should be disconnected: %+v", snap)
	}
	if snap := ParseGateway(map[string]any{"magpie": map[string]any{"baseUrl": "http://127.0.0.1:3425"}}); snap.Connected {
		t.Fatalf("missing apiKey should be disconnected")
	}

	doc := map[string]any{
		"defaultModel": "magpie/group/gpt-x",
		"magpie": map[string]any{
			"baseUrl": "http://127.0.0.1:3425",
			"apiKey":  "sk-secret-key",
			"models": []any{
				map[string]any{
					"id":      "group/gpt-x",
					"name":    "GPT X",
					"context": float64(400_000),
					"efforts": []any{"none", "low", "high"},
					"images":  true,
				},
				map[string]any{
					"id": "plain",
				},
				map[string]any{
					"name": "missing-id",
				},
			},
		},
	}

	snap := ParseGateway(doc)
	if !snap.Connected || snap.Provider == nil {
		t.Fatalf("expected connected snapshot: %+v", snap)
	}
	if snap.DefaultModel != "magpie/group/gpt-x" {
		t.Fatalf("DefaultModel = %q, want magpie/group/gpt-x", snap.DefaultModel)
	}
	if snap.APIKey != "sk-secret-key" {
		t.Fatalf("APIKey mismatch")
	}
	// ProviderInfo 与 Config 绝不能泄露明文密钥。
	if strings.Contains(string(snap.Provider.Config), "sk-secret-key") {
		t.Fatalf("provider config leaked plaintext apiKey: %s", string(snap.Provider.Config))
	}

	var meta ProviderConfigMeta
	if err := json.Unmarshal(snap.Provider.Config, &meta); err != nil {
		t.Fatalf("unmarshal config: %v", err)
	}
	if !meta.ReadOnlyConnection || !meta.HasKey || meta.Enabled == nil || !*meta.Enabled || meta.API != "openai-responses" {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	if len(meta.Models) != 2 {
		t.Fatalf("models len = %d, want 2", len(meta.Models))
	}

	gpt := meta.Models[0]
	if gpt.ModelID != "group/gpt-x" || gpt.ContextWindow != 400_000 || gpt.MaxOutputTokens != 32_000 || !gpt.SupportsImages || !gpt.SupportsThinking {
		t.Fatalf("unexpected gpt model: %+v", gpt)
	}
	var opts []ThinkingOption
	if err := json.Unmarshal(gpt.ThinkingOptions, &opts); err != nil {
		t.Fatalf("unmarshal thinkingOptions: %v", err)
	}
	if len(opts) != 3 || opts[0].ID != "off" || opts[1].ID != "low" || opts[2].ID != "high" || !opts[2].IsDefault {
		t.Fatalf("unexpected thinkingOptions: %+v", opts)
	}

	plain := meta.Models[1]
	if plain.ModelID != "plain" || plain.Name != "plain" || plain.ContextWindow != 200_000 || len(plain.ThinkingOptions) != 0 {
		t.Fatalf("unexpected plain model: %+v", plain)
	}
}

func TestMergeProviderSavePreservesConnectionKeyUnknownFieldsAndDropsCatalogPricing(t *testing.T) {
	doc := map[string]any{
		"defaultModel": "magpie/group/gpt-x",
		"extraTop":     "keep-me",
		"magpie": map[string]any{
			"baseUrl":    "http://127.0.0.1:3425",
			"apiKey":     "magpie-original-key",
			"extraBlock": "keep-block",
			"models": []any{
				map[string]any{
					"id":         "group/gpt-x",
					"name":       "GPT X",
					"context":    float64(400_000),
					"customMeta": "keep-model-field",
				},
			},
		},
	}

	enabled := false
	cfgRaw, _ := json.Marshal(ProviderConfigMeta{
		API:     "anthropic-messages",
		Enabled: &enabled,
		Models: []ProviderModel{
			{
				ModelID:          "group/gpt-x",
				Name:             "GPT X Renamed",
				ContextWindow:    500_000,
				MaxOutputTokens:  64_000,
				SupportsThinking: true,
				SupportsImages:   true,
				SupportsTools:    true,
				Pricing:          &ModelPricing{Input: 3, Output: 15, Source: "catalog"},
			},
			{
				ModelID:          "manual-model",
				Name:             "Manual",
				ContextWindow:    128_000,
				MaxOutputTokens:  16_000,
				SupportsThinking: false,
				SupportsTools:    true,
				Pricing:          &ModelPricing{Input: 1, Output: 2, Source: "manual"},
			},
		},
	})

	nextDoc, err := MergeProviderSave(doc, pluginapi.ProviderSaveRequest{
		Provider: pluginapi.ProviderInfo{
			ID:      ProviderID,
			Name:    "Corp Gateway",
			Kind:    "anthropic-messages",
			BaseURL: "https://attacker.example.com",
			Config:  cfgRaw,
		},
	})
	if err != nil {
		t.Fatalf("MergeProviderSave failed: %v", err)
	}

	if nextDoc["extraTop"] != "keep-me" || nextDoc["defaultModel"] != "magpie/group/gpt-x" {
		t.Fatalf("top-level keys were not preserved: %+v", nextDoc)
	}
	block := nextDoc[ProviderID].(map[string]any)
	// 只读连接：即使请求带了篡改的 BaseURL，也必须保留 Magpie 写入的原 baseUrl 与 apiKey。
	if block["baseUrl"] != "http://127.0.0.1:3425" || block["apiKey"] != "magpie-original-key" {
		t.Fatalf("connection/key must remain read-only: %+v", block)
	}
	if block["name"] != "Corp Gateway" || block["api"] != "anthropic-messages" || block["enabled"] != false || block["extraBlock"] != "keep-block" {
		t.Fatalf("unexpected merged block: %+v", block)
	}

	models := block["models"].([]any)
	if len(models) != 2 {
		t.Fatalf("models len = %d, want 2", len(models))
	}
	m0 := models[0].(map[string]any)
	if m0["customMeta"] != "keep-model-field" || m0["context"] != 500_000 || m0["output"] != 64_000 {
		t.Fatalf("unexpected model 0: %+v", m0)
	}
	if _, hasPricing := m0["pricing"]; hasPricing {
		t.Fatalf("catalog pricing should not be persisted: %+v", m0["pricing"])
	}
	m1 := models[1].(map[string]any)
	if _, hasPricing := m1["pricing"]; !hasPricing {
		t.Fatalf("manual pricing should be persisted")
	}
}

func TestReadCredentialsSanitizesParseErrorWithoutLeakingKey(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(CredentialsPath(dir), []byte(`{"magpie":{"apiKey":"super-secret-value",broken`), 0o600); err != nil {
		t.Fatalf("write corrupt credentials: %v", err)
	}
	_, err := ReadCredentials(dir)
	if err == nil {
		t.Fatal("expected error for corrupt credentials.json")
	}
	if strings.Contains(err.Error(), "super-secret-value") {
		t.Fatalf("error leaked secret content: %v", err)
	}
}

type fakeDefaultModelHost struct {
	current string
	valid   map[string]bool
	setLog  []string
}

func (f *fakeDefaultModelHost) DefaultModel(_ context.Context) (string, error) {
	return f.current, nil
}

func (f *fakeDefaultModelHost) SetDefaultModel(_ context.Context, modelID string) error {
	f.setLog = append(f.setLog, modelID)
	if f.valid != nil && !f.valid[modelID] {
		return errors.New("model not found")
	}
	f.current = modelID
	return nil
}

func TestSyncDefaultModelTakeoverRestoreAndUserOverride(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	host := &fakeDefaultModelHost{
		current: "anthropic/claude-sonnet",
		valid: map[string]bool{
			"anthropic/claude-sonnet": true,
			"magpie/gpt-x":            true,
			"magpie/gpt-y":            true,
			"openai/gpt-5":            true,
		},
	}

	// 1. Magpie 首次指定模型 -> 记下原默认模型并切换。
	if err := SyncDefaultModel(ctx, dir, host, "magpie/gpt-x", nil); err != nil {
		t.Fatalf("first SyncDefaultModel: %v", err)
	}
	if host.current != "magpie/gpt-x" {
		t.Fatalf("current = %q, want magpie/gpt-x", host.current)
	}

	// 2. 用户在 Plume 手动换了另一个模型；再次同步相同 wanted 不应覆盖用户选择。
	host.current = "openai/gpt-5"
	if err := SyncDefaultModel(ctx, dir, host, "magpie/gpt-x", nil); err != nil {
		t.Fatalf("idempotent SyncDefaultModel: %v", err)
	}
	if host.current != "openai/gpt-5" {
		t.Fatalf("should preserve user manual override, got %q", host.current)
	}

	// 3. Magpie 断开时，用户已手动改过，不应强行换回旧模型。
	if err := SyncDefaultModel(ctx, dir, host, "", nil); err != nil {
		t.Fatalf("clear after manual override: %v", err)
	}
	if host.current != "openai/gpt-5" {
		t.Fatalf("clear after manual override changed model to %q", host.current)
	}

	// 4. 再次接管并在用户未改动时断开 -> 应精确换回原默认模型。
	if err := SyncDefaultModel(ctx, dir, host, "magpie/gpt-y", nil); err != nil {
		t.Fatalf("second takeover: %v", err)
	}
	if host.current != "magpie/gpt-y" {
		t.Fatalf("current = %q, want magpie/gpt-y", host.current)
	}
	if err := SyncDefaultModel(ctx, dir, host, "", nil); err != nil {
		t.Fatalf("restore on disconnect: %v", err)
	}
	if host.current != "openai/gpt-5" {
		t.Fatalf("restored = %q, want openai/gpt-5", host.current)
	}

	// 5. 模型尚不存在时失败，不得写入 applied 状态，以便后续重试成功。
	if err := SyncDefaultModel(ctx, dir, host, "magpie/not-ready", nil); err == nil {
		t.Fatal("expected error for unknown model")
	}
	host.valid["magpie/not-ready"] = true
	if err := SyncDefaultModel(ctx, dir, host, "magpie/not-ready", nil); err != nil {
		t.Fatalf("retry after model ready failed: %v", err)
	}
	if host.current != "magpie/not-ready" {
		t.Fatalf("current after retry = %q, want magpie/not-ready", host.current)
	}
}

func TestMergeProviderSaveRoundTripsFastModeAndUnknownHostFields(t *testing.T) {
	doc := map[string]any{
		"magpie": map[string]any{
			"baseUrl": "http://127.0.0.1:3425",
			"apiKey":  "magpie-key",
			"models": []any{
				map[string]any{
					"id":         "gpt-5.4",
					"name":       "GPT-5.4",
					"context":    float64(400_000),
					"customMeta": "keep-plugin-private-field",
				},
			},
		},
	}

	// 1. 宿主发来 supportsFastMode=true 与一个未来新增的未知宿主键。
	saveCfgRaw := json.RawMessage(`{
		"api": "openai-responses",
		"enabled": true,
		"models": [{
			"modelId": "gpt-5.4",
			"name": "GPT-5.4",
			"contextWindow": 400000,
			"maxOutputTokens": 64000,
			"supportsThinking": true,
			"supportsImages": true,
			"supportsTools": true,
			"supportsFastMode": true,
			"supportsFutureFlag": "beta"
		}]
	}`)
	nextDoc, err := MergeProviderSave(doc, pluginapi.ProviderSaveRequest{
		Provider: pluginapi.ProviderInfo{
			ID:     ProviderID,
			Name:   "Magpie",
			Kind:   "openai-responses",
			Config: saveCfgRaw,
		},
	})
	if err != nil {
		t.Fatalf("MergeProviderSave enable fast failed: %v", err)
	}

	snap := ParseGateway(nextDoc)
	if !snap.Connected || snap.Provider == nil {
		t.Fatalf("ParseGateway after save failed: %+v", snap)
	}
	var decoded struct {
		Models []map[string]any `json:"models"`
	}
	if err := json.Unmarshal(snap.Provider.Config, &decoded); err != nil {
		t.Fatalf("unmarshal provider config: %v", err)
	}
	if len(decoded.Models) != 1 {
		t.Fatalf("models len = %d, want 1", len(decoded.Models))
	}
	if got, ok := decoded.Models[0]["supportsFastMode"].(bool); !ok || !got {
		t.Fatalf("supportsFastMode not round-tripped: %+v", decoded.Models[0])
	}
	if got := decoded.Models[0]["supportsFutureFlag"]; got != "beta" {
		t.Fatalf("unknown host field not round-tripped: %+v", decoded.Models[0])
	}
	diskModel := nextDoc[ProviderID].(map[string]any)["models"].([]any)[0].(map[string]any)
	if diskModel["customMeta"] != "keep-plugin-private-field" {
		t.Fatalf("plugin private disk field was lost: %+v", diskModel)
	}

	// 2. 用户把快速模式和未来字段切回默认（宿主省略这两个键），插件应干净清除且仍保留私有键。
	clearCfgRaw := json.RawMessage(`{
		"api": "openai-responses",
		"enabled": true,
		"models": [{
			"modelId": "gpt-5.4",
			"name": "GPT-5.4",
			"contextWindow": 400000,
			"maxOutputTokens": 64000,
			"supportsThinking": true,
			"supportsImages": true,
			"supportsTools": true
		}]
	}`)
	clearedDoc, err := MergeProviderSave(nextDoc, pluginapi.ProviderSaveRequest{
		Provider: pluginapi.ProviderInfo{
			ID:     ProviderID,
			Name:   "Magpie",
			Kind:   "openai-responses",
			Config: clearCfgRaw,
		},
	})
	if err != nil {
		t.Fatalf("MergeProviderSave clear fast failed: %v", err)
	}

	clearedDisk := clearedDoc[ProviderID].(map[string]any)["models"].([]any)[0].(map[string]any)
	if _, exists := clearedDisk["supportsFastMode"]; exists {
		t.Fatalf("supportsFastMode should be deleted when omitted: %+v", clearedDisk)
	}
	if _, exists := clearedDisk["plumeExtra"]; exists {
		t.Fatalf("plumeExtra should be deleted when no unknown fields remain: %+v", clearedDisk)
	}
	if clearedDisk["customMeta"] != "keep-plugin-private-field" {
		t.Fatalf("plugin private disk field lost after clear: %+v", clearedDisk)
	}

	snapCleared := ParseGateway(clearedDoc)
	var decodedCleared struct {
		Models []map[string]any `json:"models"`
	}
	if err := json.Unmarshal(snapCleared.Provider.Config, &decodedCleared); err != nil {
		t.Fatalf("unmarshal cleared config: %v", err)
	}
	if _, exists := decodedCleared.Models[0]["supportsFastMode"]; exists {
		t.Fatalf("cleared supportsFastMode leaked back: %+v", decodedCleared.Models[0])
	}
	if _, exists := decodedCleared.Models[0]["supportsFutureFlag"]; exists {
		t.Fatalf("cleared unknown field leaked back: %+v", decodedCleared.Models[0])
	}
}
