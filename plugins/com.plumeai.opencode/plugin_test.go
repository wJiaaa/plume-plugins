package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/acpruntime"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func TestOpenCodeManifestAndDialect(t *testing.T) {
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
	if len(m.Engines) != 1 || m.Engines[0].ID != EngineID || !m.Engines[0].Capabilities.Fork || m.Engines[0].Capabilities.Steer {
		t.Fatalf("unexpected OpenCode engine decl: %+v", m.Engines)
	}

	srv, plug, err := acpruntime.NewServer(BuildConfig(acpruntime.Options{}))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()
	if got := srv.Identity(); got.ID != m.ID || got.Version != m.Version || got.API != m.API {
		t.Fatalf("identity mismatch: %+v", got)
	}

	if StripOpenCodeChildTitlePrefix("Explorer", "Explorer: found 3 files") != "found 3 files" {
		t.Fatal("failed to strip OpenCode child title prefix")
	}

	cid, title, isReplay, ok := OpenCodeChildMeta("opencode/session/child_update", json.RawMessage(`{"childSessionId":"c1","title":"Search"}`))
	if !ok || isReplay || cid != "c1" || title != "Search" {
		t.Fatalf("unexpected OpenCodeChildMeta: cid=%q title=%q replay=%v ok=%v", cid, title, isReplay, ok)
	}
	_, _, isReplay, ok = OpenCodeChildMeta("opencode/session/child_update", json.RawMessage(`{"childSessionId":"c1","_meta":{"isReplay":true}}`))
	if !ok || !isReplay {
		t.Fatalf("expected replay flagged: replay=%v ok=%v", isReplay, ok)
	}

	ocEv, matched := ParseOpenCodeSessionInfoMeta(map[string]any{
		"opencode/compaction": map[string]any{"status": "completed", "summary": "trimmed"},
		"opencode/retry":      map[string]any{"message": "rate limit", "attempt": float64(2)},
	})
	if !matched || ocEv.CompactionStatus != "completed" || ocEv.CompactionSummary != "trimmed" || ocEv.RetryAttempt != 2 {
		t.Fatalf("unexpected session info meta: %+v", ocEv)
	}

	coldMsg := FormatOpenCodeColdStartError(&acpkit.RPCError{Code: -32603, Message: "provider missing"})
	if !strings.Contains(coldMsg, "opencode auth login") {
		t.Fatalf("expected cold start guidance, got %q", coldMsg)
	}
}
