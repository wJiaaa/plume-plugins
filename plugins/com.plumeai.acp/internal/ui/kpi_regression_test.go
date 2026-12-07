package ui

import (
	"strings"
	"testing"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/quota"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func TestNativeSettingsKPISelectsMostConstrainedWindow(t *testing.T) {
	doc := BuildNativeSettingsDocument(NativeSettingsState{
		Locale: "zh-CN",
		CLI: antigravity.VersionCheckResult{
			Found:     true,
			Version:   "1.5.25",
			Supported: true,
		},
		UsageSnapshot: &quota.UsageSnapshot{
			Windows: []quota.UsageWindow{
				{Group: "Gemini", Label: "每周配额", RemainingPercent: 92, WindowHours: 168},
				{Group: "Claude", Label: "5 小时配额", RemainingPercent: 18, WindowHours: 5},
			},
		},
	})
	if err := doc.Validate(); err != nil {
		t.Fatalf("doc.Validate failed: %v", err)
	}

	var sawConstrainedKPI bool
	for _, n := range doc.Nodes {
		valStr, _ := n.Value.(string)
		if n.Kind == uischema.NodeKV && strings.Contains(valStr, "18%") && strings.Contains(valStr, "Claude") {
			sawConstrainedKPI = true
		}
	}
	if !sawConstrainedKPI {
		t.Fatalf("expected KPI to display most constrained window (Claude 18%%), nodes=%+v", doc.Nodes[:5])
	}
}
