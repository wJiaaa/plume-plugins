package antigravity

import (
	"testing"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/acp"
)

func TestExtractInitialModelsFiltersPlaceholdersAndFamilyKeyVariants(t *testing.T) {
	cfgOpts := []acp.ConfigOption{
		{
			ID:           "model",
			Category:     "model",
			CurrentValue: "gemini-2.5-pro",
			Options: []acp.ConfigOptionValue{
				{Value: "gemini-2.5-pro", Name: "Gemini 2.5 Pro"},
				{Value: "MODEL_PLACEHOLDER_M18", Name: "Placeholder"},
				{Value: "claude-sonnet:high", Name: "Claude Sonnet High"},
			},
		},
	}
	models, _, _ := extractInitialModels(acp.SessionNewResult{}, cfgOpts)
	if len(models) != 2 {
		t.Fatalf("expected MODEL_PLACEHOLDER_* filtered out, got %+v", models)
	}
	for _, m := range models {
		if isPlaceholderModelID(m.ID) {
			t.Fatalf("placeholder model leaked: %+v", m)
		}
	}
	if got := modelFamilyKey("claude-sonnet:high"); got != "claude-sonnet" {
		t.Fatalf("expected colon variant stripped, got %q", got)
	}
	if got := modelFamilyKey("gemini-2.5-pro-high"); got != "gemini-2.5-pro" {
		t.Fatalf("expected effort suffix stripped, got %q", got)
	}
	if modelFamilyKey("gemini-2.5-pro") == modelFamilyKey("gemini-2.5-flash") {
		t.Fatalf("distinct model families pro vs flash must not collapse to same key")
	}
}
