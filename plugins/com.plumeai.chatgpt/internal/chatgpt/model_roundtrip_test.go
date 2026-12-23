package chatgpt

import (
	"encoding/json"
	"testing"
)

func TestProviderModelRoundTripsFastModeAndUnknownFields(t *testing.T) {
	raw := []byte(`{
		"modelId": "gpt-5.4",
		"name": "GPT-5.4",
		"contextWindow": 272000,
		"maxOutputTokens": 128000,
		"supportsThinking": true,
		"supportsImages": true,
		"supportsTools": true,
		"supportsFastMode": false,
		"supportsFutureFlag": "v2"
	}`)

	var m ProviderModel
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal ProviderModel: %v", err)
	}
	if m.SupportsFastMode == nil || *m.SupportsFastMode {
		t.Fatalf("SupportsFastMode = %v, want false", m.SupportsFastMode)
	}
	if len(m.Extra) != 1 || string(m.Extra["supportsFutureFlag"]) != `"v2"` {
		t.Fatalf("unexpected Extra: %+v", m.Extra)
	}

	// 经过上游模型同步合并后，用户保存的 supportsFastMode 与未知字段仍必须完整保留。
	merged := MergeDiscoveredModels([]ProviderModel{m}, []DiscoveredModel{{
		Slug:        "gpt-5.4",
		DisplayName: "GPT-5.4",
	}})
	if len(merged) != 1 {
		t.Fatalf("merged len = %d, want 1", len(merged))
	}
	out, err := json.Marshal(merged[0])
	if err != nil {
		t.Fatalf("marshal ProviderModel: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(out, &fields); err != nil {
		t.Fatalf("unmarshal marshaled model: %v", err)
	}
	if got, ok := fields["supportsFastMode"].(bool); !ok || got {
		t.Fatalf("supportsFastMode not preserved after marshal: %+v", fields)
	}
	if got := fields["supportsFutureFlag"]; got != "v2" {
		t.Fatalf("supportsFutureFlag not preserved after marshal: %+v", fields)
	}

	// 清空指针与未知字段后应省略对应键。
	merged[0].SupportsFastMode = nil
	merged[0].Extra = nil
	outCleared, err := json.Marshal(merged[0])
	if err != nil {
		t.Fatalf("marshal cleared ProviderModel: %v", err)
	}
	var cleared map[string]any
	if err := json.Unmarshal(outCleared, &cleared); err != nil {
		t.Fatalf("unmarshal cleared model: %v", err)
	}
	if _, exists := cleared["supportsFastMode"]; exists {
		t.Fatalf("nil SupportsFastMode should be omitted: %+v", cleared)
	}
	if _, exists := cleared["supportsFutureFlag"]; exists {
		t.Fatalf("cleared Extra should be omitted: %+v", cleared)
	}
}
