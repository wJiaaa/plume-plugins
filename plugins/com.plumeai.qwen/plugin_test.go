package main

import (
	"context"
	"os"
	"testing"

	"github.com/wJiaaa/plume-plugins/pkg/acpruntime"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func TestQwenManifestAndDialect(t *testing.T) {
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
	if len(m.Engines) != 1 || m.Engines[0].ID != EngineID || m.Engines[0].Capabilities.AutoTitle || m.Engines[0].Capabilities.OneshotText {
		t.Fatalf("unexpected Qwen engine decl: %+v", m.Engines)
	}

	srv, plug, err := acpruntime.NewServer(BuildConfig(acpruntime.Options{}))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()
	if got := srv.Identity(); got.ID != m.ID || got.Version != m.Version || got.API != m.API {
		t.Fatalf("identity mismatch: %+v", got)
	}

	if !DefaultQwenDialect.ForbidsSetModel() || DefaultQwenDialect.SupportsLegacySetModel(nil) {
		t.Fatal("Qwen dialect must forbid legacy session/set_model")
	}
	if !IsQwenPreparingPlaceholder(map[string]any{"_meta": map[string]any{"phase": "preparing"}, "rawInput": map[string]any{}}) {
		t.Fatal("expected preparing placeholder detected")
	}
	if IsQwenPreparingPlaceholder(map[string]any{"_meta": map[string]any{"phase": "preparing"}, "rawInput": map[string]any{"path": "a.go"}}) {
		t.Fatal("non-empty rawInput must not be dropped as placeholder")
	}
	if id, ok := ExtractQwenParentToolCallID(map[string]any{"_meta": map[string]any{"parentToolCallId": "p-1"}}); !ok || id != "p-1" {
		t.Fatalf("unexpected parentToolCallId: id=%q ok=%v", id, ok)
	}
	if resp, handled, err := DefaultQwenDialect.HandleDialectRequest(context.Background(), "craft/drainMidTurnQueue", nil); !handled || err != nil || resp == nil {
		t.Fatalf("expected craft/drainMidTurnQueue handled, got resp=%v handled=%v err=%v", resp, handled, err)
	}
	models := ParseQwenListModels(`["qwen3-coder","qwen3-trunc…","qwen-max"]`)
	if len(models) != 2 || models[0].ID != "qwen3-coder" || models[1].ID != "qwen-max" {
		t.Fatalf("expected truncated Qwen model filtered, got %+v", models)
	}
}
