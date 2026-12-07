package acp

import "testing"

func TestShouldSkipConfigOptionAfterCascade(t *testing.T) {
	latestWithLimitedThink := []ConfigOption{
		{ID: "model", Category: "model", CurrentValue: "claude-haiku"},
		{
			ID: "thought_level", Category: "thought_level", CurrentValue: "low",
			Options: []ConfigOptionValue{{Value: "low"}, {Value: "medium"}},
		},
	}

	// 新模型不支持 high 思考档位时应跳过，避免整轮报错。
	if !shouldSkipConfigOptionAfterCascade(latestWithLimitedThink, ConfigOptionUpdate{
		ConfigID: "thought_level", Category: "thought_level", Value: "high",
	}) {
		t.Fatalf("expected incompatible thought_level=high to be skipped")
	}
	// 已等于当前值 low 时也跳过，避免多余 RPC。
	if !shouldSkipConfigOptionAfterCascade(latestWithLimitedThink, ConfigOptionUpdate{
		ConfigID: "thought_level", Category: "thought_level", Value: "low",
	}) {
		t.Fatalf("expected already-active thought_level=low to be skipped")
	}
	// 合法且不同的 medium 允许下发。
	if shouldSkipConfigOptionAfterCascade(latestWithLimitedThink, ConfigOptionUpdate{
		ConfigID: "thought_level", Category: "thought_level", Value: "medium",
	}) {
		t.Fatalf("expected valid thought_level=medium to be sent")
	}

	// 若新模型返回的配置里彻底没有 thought_level，也应跳过。
	latestNoThink := []ConfigOption{
		{ID: "model", Category: "model", CurrentValue: "fast-no-think"},
	}
	if !shouldSkipConfigOptionAfterCascade(latestNoThink, ConfigOptionUpdate{
		ConfigID: "thought_level", Category: "thought_level", Value: "high",
	}) {
		t.Fatalf("expected missing thought_level option on new model to be skipped")
	}
}
