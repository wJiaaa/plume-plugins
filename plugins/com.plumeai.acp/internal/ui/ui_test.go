package ui

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/quota"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func assertValidDocument(t *testing.T, doc uischema.Document) []byte {
	t.Helper()
	if err := doc.Validate(); err != nil {
		t.Fatalf("doc.Validate() failed: %v", err)
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal doc failed: %v", err)
	}
	if len(raw) > uischema.MaxDocumentBytes {
		t.Fatalf("document exceeds 64 KiB: %d", len(raw))
	}
	if _, err := uischema.DecodeDocument(raw); err != nil {
		t.Fatalf("uischema.DecodeDocument failed: %v", err)
	}
	return raw
}

func TestBuildRailMeterDocumentStates(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	hidden := BuildRailMeterDocument(RailMeterInput{Now: now})
	if !hidden.Hidden {
		t.Fatal("expected hidden rail meter when Antigravity unavailable and no prior meter")
	}
	assertValidDocument(t, hidden.Document)

	ready := BuildRailMeterDocument(RailMeterInput{ReadyForManualQuery: true, Now: now})
	if ready.Hidden {
		t.Fatal("expected visible manual-query rail meter when Antigravity ready")
	}
	assertValidDocument(t, ready.Document)

	active := BuildRailMeterDocument(RailMeterInput{
		ReadyForManualQuery: true,
		Now:                 now,
		Snapshot: &quota.UsageSnapshot{
			FetchedAtMs: now.UnixMilli(),
			Windows: []quota.UsageWindow{
				{ID: "w1", Label: "5 小时配额", Group: "Gemini", RemainingPercent: 72, WindowHours: 5, ResetAt: now.Add(2 * time.Hour).Format(time.RFC3339)},
				{ID: "w2", Label: "每周配额", Group: "Gemini", RemainingPercent: 18, WindowHours: 168, ResetAt: now.Add(48 * time.Hour).Format(time.RFC3339)},
				{ID: "w3", Label: "每周配额", Group: "Claude", RemainingPercent: 85, WindowHours: 168},
			},
		},
	})
	assertValidDocument(t, active.Document)
	if err := uischema.ValidateAction(active.Document, uischema.ActionEvent{
		DocumentID: active.Document.ID,
		Slot:       active.Document.Slot,
		Revision:   1,
		ActionID:   RailMeterRefreshActionID,
		Values:     map[string]json.RawMessage{},
	}); err != nil {
		t.Fatalf("rail_meter refresh action validation failed: %v", err)
	}

	// 中英双语本地化验证。
	localized := BuildRailMeterDocument(RailMeterInput{
		ReadyForManualQuery: true,
		Now:                 now,
		Snapshot: &quota.UsageSnapshot{
			FetchedAtMs: now.UnixMilli(),
			Windows: []quota.UsageWindow{
				{ID: "w1", Label: "Weekly Limit Remaining", Group: "Gemini models", RemainingPercent: 64, WindowHours: 168, ResetAt: now.Add(5*24*time.Hour + 17*time.Hour).Format(time.RFC3339)},
				{ID: "w2", Label: "Five Hour Limit Remaining", Group: "Gemini models", RemainingPercent: 95, WindowHours: 5, ResetAt: now.Add(90 * time.Minute).Format(time.RFC3339)},
				{ID: "w3", Label: "Weekly Limit Remaining", Group: "Claude and GPT models", RemainingPercent: 100, WindowHours: 168},
			},
		},
	})
	assertValidDocument(t, localized.Document)
	if localized.Document.Nodes[0].Label != "每周配额" || localized.Document.Nodes[0].Tooltip != "约 5 天 17 小时后重置" {
		t.Fatalf("unexpected weekly localized node: %+v", localized.Document.Nodes[0])
	}
	if localized.Document.Nodes[2].Key != "Claude / GPT 模型" {
		t.Fatalf("unexpected secondary group label: %+v", localized.Document.Nodes[2])
	}

	enMeter := BuildRailMeterDocument(RailMeterInput{
		Locale:              "en",
		ReadyForManualQuery: true,
		Now:                 now,
		Snapshot: &quota.UsageSnapshot{
			FetchedAtMs: now.UnixMilli(),
			Windows: []quota.UsageWindow{
				{ID: "w1", Label: "Weekly Limit Remaining", Group: "Gemini models", RemainingPercent: 64, WindowHours: 168, ResetAt: now.Add(5*24*time.Hour + 17*time.Hour).Format(time.RFC3339)},
			},
		},
	})
	assertValidDocument(t, enMeter.Document)
	if enMeter.Document.Nodes[0].Label != "Weekly limit" || enMeter.Document.Nodes[0].Tooltip != "Resets in 5d 17h" {
		t.Fatalf("unexpected English weekly node: %+v", enMeter.Document.Nodes[0])
	}
}

func TestBuildNativeSettingsDocumentFiveSlotsAndActions(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	models := make([]antigravity.DiscoveredModel, 0, 22)
	for i := 0; i < 22; i++ {
		models = append(models, antigravity.DiscoveredModel{
			ID:              fmt.Sprintf("model-%02d", i),
			Name:            fmt.Sprintf("Model %02d", i),
			ThinkingOptions: []string{"low", "medium", "high"},
			ContextWindow:   200000,
		})
	}

	doc := BuildNativeSettingsDocument(NativeSettingsState{
		CLI: antigravity.VersionCheckResult{
			Found:       true,
			Path:        "/usr/local/bin/agy",
			Version:     "1.6.2",
			Supported:   true,
			Platform:    "darwin",
			Fingerprint: "abcdef0123456789abcdef",
			SSHEnvVar:   "SSH_CONNECTION",
		},
		Slots: []EngineSlotStatus{
			{ID: "antigravity", DisplayName: "Antigravity (ACP)", Binary: "agy", Found: true, Supported: true, Path: "/usr/local/bin/agy", Version: "1.6.2", ModelCount: 22},
			{ID: "gemini", DisplayName: "Gemini CLI (ACP)", Binary: "gemini", Found: true, Supported: true, Path: "/opt/bin/gemini", Version: "0.70.0", ModelCount: 1},
			{ID: "opencode", DisplayName: "OpenCode (ACP)", Binary: "opencode", Found: false},
			{ID: "kiro", DisplayName: "Kiro CLI (ACP)", Binary: "kiro-cli", Found: false},
			{ID: "qwen", DisplayName: "Qwen Code (ACP)", Binary: "qwen", Found: false},
		},
		SSHWarning:     "SSH 远程登录隔离提示",
		AuthWarning:    "需要登录",
		ActiveProfiles: 2,
		ActiveTurns:    1,
		UsageSnapshot: &quota.UsageSnapshot{
			FetchedAtMs: now.UnixMilli(),
			Windows: []quota.UsageWindow{
				{ID: "5h", Label: "5 小时配额", RemainingPercent: 55, WindowHours: 5},
			},
		},
		Models:          models,
		Commands:        []acpkit.SlashCommand{{Name: "plan"}, {Name: "compact"}},
		ModelsFromCache: true,
		Form: SettingsFormValues{
			OverridePath:         "/opt/agy/bin/agy",
			OverridePathGemini:   "/opt/bin/gemini",
			OverridePathOpenCode: "/opt/bin/opencode",
			OverridePathKiro:     "/opt/bin/kiro-cli",
			OverridePathQwen:     "/opt/bin/qwen",
			AutoTitleMode:        "native_only",
		},
		Now: now,
	})
	raw := assertValidDocument(t, doc)

	// 验证彻底移除旧沙箱/权限策略/黑名单控件与 custom 命令字段。
	rawStr := string(raw)
	for _, removed := range []string{"sandbox_mode", "permission_policy", "extra_blocked_roots", "custom_cli"} {
		if strings.Contains(rawStr, removed) {
			t.Fatalf("legacy/forbidden field %q must not appear in native settings doc", removed)
		}
	}

	formVals := map[string]json.RawMessage{
		FieldOverridePath:            json.RawMessage(`"/opt/agy/bin/agy"`),
		FieldOverridePathGemini:      json.RawMessage(`"/opt/bin/gemini"`),
		FieldOverridePathOpenCode:    json.RawMessage(`"/opt/bin/opencode"`),
		FieldOverridePathKiro:        json.RawMessage(`"/opt/bin/kiro-cli"`),
		FieldOverridePathQwen:        json.RawMessage(`"/opt/bin/qwen"`),
		FieldAutoTitleMode:           json.RawMessage(`"dedicated"`),
		FieldSSEStallRecoveryEnabled: json.RawMessage(`true`),
		FieldSSEStallThresholdSec:    json.RawMessage(`"sec_180"`),
		FieldSSEStallMaxRetries:      json.RawMessage(`"retry_2"`),
	}
	for _, actID := range []string{ActionRecheck, ActionQueryUsage, ActionRefreshModels, ActionSaveSettings} {
		ev := uischema.ActionEvent{
			DocumentID: doc.ID,
			Slot:       doc.Slot,
			Revision:   1,
			ActionID:   actID,
			Values:     formVals,
		}
		if err := uischema.ValidateAction(doc, ev); err != nil {
			t.Fatalf("ValidateAction(%q) failed: %v", actID, err)
		}
	}
}

func TestNativeSettingsOmitsQuotaSectionWhenAntigravityUnavailable(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	doc := BuildNativeSettingsDocument(NativeSettingsState{
		Locale: "en",
		CLI:    antigravity.VersionCheckResult{Found: false},
		Slots: []EngineSlotStatus{
			{ID: "antigravity", DisplayName: "Antigravity (ACP)", Binary: "agy", Found: false},
			{ID: "opencode", DisplayName: "OpenCode (ACP)", Binary: "opencode", Found: true, Supported: true, Path: "/usr/local/bin/opencode", ModelCount: 2},
		},
		Form: SettingsFormValues{AutoTitleMode: "native_only"},
		Now:  now,
	})
	raw := assertValidDocument(t, doc)
	if strings.Contains(string(raw), ActionQueryUsage) {
		t.Fatal("quota query action must NOT be rendered when Antigravity is unavailable")
	}
}
