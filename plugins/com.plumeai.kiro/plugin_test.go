package main

import (
	"os"
	"testing"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/acpruntime"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func TestKiroManifestAndDialect(t *testing.T) {
	raw, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	m, err := pluginapi.ParseManifest(raw)
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if m.ID != PluginID || m.Version != PluginVersion {
		t.Fatalf("unexpected manifest header: id=%q ver=%q", m.ID, m.Version)
	}
	if len(m.Engines) != 1 || m.Engines[0].ID != EngineID || !m.Engines[0].Capabilities.Compact || m.Engines[0].Capabilities.Steer {
		t.Fatalf("unexpected Kiro engine decl: %+v", m.Engines)
	}

	srv, plug, err := acpruntime.NewServer(BuildConfig(acpruntime.Options{}))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()
	if got := srv.Identity(); got.ID != m.ID || got.Version != m.Version || got.API != m.API {
		t.Fatalf("identity mismatch: %+v", got)
	}

	if opt := KiroAutopilotConfigOption("ask"); opt.ConfigID != "autopilot" || opt.Value != "off" {
		t.Fatalf("ask mode must force autopilot off, got %+v", opt)
	}
	if opt := KiroAutopilotConfigOption("auto"); opt.ConfigID != "autopilot" || opt.Value != "on" {
		t.Fatalf("auto mode must set autopilot on, got %+v", opt)
	}
	if _, _, ok := ComputeKiroContextEstimate(50, 0); ok {
		t.Fatal("must refuse to fabricate WindowTokens when real window is unknown")
	}
	if used, win, ok := ComputeKiroContextEstimate(25, 200000); !ok || used != 50000 || win != 200000 {
		t.Fatalf("unexpected context estimate: used=%d win=%d ok=%v", used, win, ok)
	}
	if id, ok := ExtractKiroSubtaskID(map[string]any{"_meta": map[string]any{"kiro": map[string]any{"agentSubtaskId": "sub-9"}}}); !ok || id != "sub-9" {
		t.Fatalf("unexpected Kiro subtask extraction: id=%q ok=%v", id, ok)
	}
	filtered := DefaultKiroDialect.FilterSlashCommands([]acpkit.SlashCommand{{Name: "fetch_cloud_config"}, {Name: "logout"}, {Name: "review"}})
	if len(filtered) != 1 || filtered[0].Name != "review" {
		t.Fatalf("unexpected filtered Kiro slash commands: %+v", filtered)
	}
	caps := BuildConfig(acpruntime.Options{}).Engine.BuildClientCapabilities()
	kiroMeta, _ := caps.Meta["kiro"].(map[string]any)
	hooksMeta, _ := kiroMeta["hooks"].(map[string]any)
	if hooksMeta["enabled"] != true || hooksMeta["v2"] != true {
		t.Fatalf("expected Kiro ClientCapabilitiesMeta propagated via dialect, got %+v", caps.Meta)
	}
}
