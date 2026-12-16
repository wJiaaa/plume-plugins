package main

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/wJiaaa/plume-plugins/pkg/acpruntime"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func TestGeminiManifestAndDialect(t *testing.T) {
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
	if len(m.Engines) != 1 || m.Engines[0].ID != EngineID {
		t.Fatalf("expected single engine %q, got %+v", EngineID, m.Engines)
	}
	eng := m.Engines[0]
	if eng.Capabilities.AutoTitle || eng.Capabilities.OneshotText || eng.Capabilities.Steer || eng.Capabilities.NativeSubagents {
		t.Fatalf("unexpected Gemini capabilities: %+v", eng.Capabilities)
	}
	if !slices.Contains(m.Events, pluginapi.EventSessionDeleted) {
		t.Fatalf("expected session.deleted event")
	}

	srv, plug, err := acpruntime.NewServer(BuildConfig(acpruntime.Options{}))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()
	if got := srv.Identity(); got.ID != m.ID || got.Version != m.Version || got.API != m.API {
		t.Fatalf("server identity mismatch: got=%+v manifest=(%s %s %+v)", got, m.ID, m.Version, m.API)
	}

	if !DetectGeminiStdoutOAuthHijack("Please visit the following URL to authorize: https://accounts.google.com/o/oauth2/auth") {
		t.Fatal("expected stdout OAuth hijack detected")
	}
	if DetectGeminiStdoutOAuthHijack(`{"jsonrpc":"2.0","id":1}`) {
		t.Fatal("valid JSON-RPC line must not be flagged as OAuth hijack")
	}
	if got := ClassifyGeminiError("Please visit the following URL"); !strings.Contains(strings.ToLower(got), "unauthorized") {
		t.Fatalf("expected unauthorized classification, got %q", got)
	}
	if got := ClassifyGeminiError("RESOURCE_EXHAUSTED 429"); !strings.Contains(got, "429") {
		t.Fatalf("expected 429 classification, got %q", got)
	}
	cat := DefaultGeminiCatalog(acpruntime.VersionCheckResult{Fingerprint: "fp-1", Version: "0.70.0"})
	if len(cat.Models) != 1 || cat.Models[0].ID != "default" {
		t.Fatalf("unexpected default Gemini catalog: %+v", cat)
	}
}
