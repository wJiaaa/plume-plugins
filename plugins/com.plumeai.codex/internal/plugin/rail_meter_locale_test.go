package plugin

import (
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
)

func TestCodexRailMeterAndSettingsEnglishLocale(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	nowMs := now.UnixMilli()
	plan := "pro"
	min5h := 300.0
	minWeek := 10080.0
	reset5h := float64(now.Add(90 * time.Minute).Unix())
	resetWeek := float64(now.Add(72 * time.Hour).Unix())
	bal := "$12.00"
	snap := &protocol.AccountRateLimitSnapshot{
		PlanType: &plan,
		Primary:  &protocol.AccountRateLimitWindow{UsedPercent: 25, WindowDurationMins: &min5h, ResetsAt: &reset5h},
		Secondary: &protocol.AccountRateLimitWindow{
			UsedPercent:        40,
			WindowDurationMins: &minWeek,
			ResetsAt:           &resetWeek,
		},
		Credits: &protocol.AccountCreditsSnapshot{HasCredits: true, Balance: &bal},
	}

	doc := BuildRailMeterDocument(RailMeterInput{
		Locale:   "en",
		Snapshot: snap,
		NowMs:    nowMs,
	})
	if err := doc.Validate(); err != nil {
		t.Fatalf("English rail_meter doc invalid: %v", err)
	}
	if len(doc.Nodes) < 4 {
		t.Fatalf("expected >=4 nodes, got %d", len(doc.Nodes))
	}
	if doc.Nodes[0].Label != "Weekly limit" || doc.Nodes[1].Label != "5h limit" {
		t.Fatalf("unexpected English window labels: %q / %q", doc.Nodes[0].Label, doc.Nodes[1].Label)
	}
	if doc.Nodes[2].Key != "Extra credits" || doc.Nodes[3].Label != "Refresh Quota" {
		t.Fatalf("unexpected English credits/button: key=%q btn=%q", doc.Nodes[2].Key, doc.Nodes[3].Label)
	}

	settingsDoc := BuildNativeSettingsDocument(SettingsSnapshot{
		Locale:         "en",
		RateLimits:     snap,
		RateLimitsAtMs: nowMs,
		NowMs:          nowMs,
	})
	if err := settingsDoc.Validate(); err != nil {
		t.Fatalf("English native_settings doc invalid: %v", err)
	}
	if settingsDoc.Nodes[0].Key != "Local CLI" || settingsDoc.Nodes[1].Key != "Quota remaining" {
		t.Fatalf("unexpected English KPI keys: %q / %q", settingsDoc.Nodes[0].Key, settingsDoc.Nodes[1].Key)
	}
}
