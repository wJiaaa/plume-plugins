package main

import (
	"os"
	"slices"
	"testing"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/app"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func TestManifestValidAndMatchesV23DirectFiveEngines(t *testing.T) {
	raw, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	m, err := pluginapi.ParseManifest(raw)
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("manifest.Validate: %v", err)
	}
	if m.ID != app.PluginID {
		t.Fatalf("manifest id=%q want %q", m.ID, app.PluginID)
	}
	if m.Version != app.PluginVersion {
		t.Fatalf("manifest version=%q app=%q", m.Version, app.PluginVersion)
	}
	if m.Version != "0.3.0" {
		t.Fatalf("manifest version=%q want 0.3.0", m.Version)
	}
	if m.API.Major != 2 || m.API.MinMinor != 3 || m.API.MaxMinor != 3 {
		t.Fatalf("unexpected api range: %+v", m.API)
	}
	if m.Execution != pluginapi.ExecutionDirect {
		t.Fatalf("execution=%q want %q", m.Execution, pluginapi.ExecutionDirect)
	}
	if !slices.Contains(m.Events, pluginapi.EventSessionDeleted) {
		t.Fatalf("expected events to contain %q, got %+v", pluginapi.EventSessionDeleted, m.Events)
	}

	// 验证彻底移除 process.stdio 及其 searchHints。
	for _, capGrant := range m.Capabilities {
		if capGrant.Name == pluginapi.CapProcessStdio {
			t.Fatalf("v0.3.0 direct manifest must NOT declare process.stdio: %+v", capGrant)
		}
		if len(capGrant.SearchHints) > 0 {
			t.Fatalf("capability %s must not declare searchHints", capGrant.Name)
		}
	}

	// 验证精确声明 5 个固定引擎槽位且不含 copilot/cursor/custom。
	wantEngines := []string{"antigravity", "gemini", "opencode", "kiro", "qwen"}
	if len(m.Engines) != len(wantEngines) {
		t.Fatalf("engines len=%d want %d", len(m.Engines), len(wantEngines))
	}
	byID := make(map[string]pluginapi.EngineDecl, len(m.Engines))
	for i, eng := range m.Engines {
		if eng.ID != wantEngines[i] {
			t.Fatalf("engine[%d]=%q want %q", i, eng.ID, wantEngines[i])
		}
		if eng.Capabilities.ApprovalGranularity != "step" {
			t.Fatalf("engine %s approvalGranularity=%q want step", eng.ID, eng.Capabilities.ApprovalGranularity)
		}
		byID[eng.ID] = eng
	}
	for _, forbidden := range []string{"copilot", "cursor", "custom"} {
		if _, exists := byID[forbidden]; exists {
			t.Fatalf("forbidden engine slot %q must not be declared", forbidden)
		}
	}

	// 验证诚实的 nativeTools 与能力标志：不得把 Antigravity 全套 8 组盲目复制给其他 4 槽位。
	if len(byID["antigravity"].NativeTools) != 8 {
		t.Fatalf("antigravity nativeTools=%v want 8 groups", byID["antigravity"].NativeTools)
	}
	for _, id := range []string{"gemini", "opencode", "kiro", "qwen"} {
		if len(byID[id].NativeTools) >= 8 {
			t.Fatalf("engine %s must declare honest nativeTools subset, got %v", id, byID[id].NativeTools)
		}
		if slices.Contains(byID[id].NativeTools, "schedule") || slices.Contains(byID[id].NativeTools, "monitor") {
			t.Fatalf("engine %s must not claim schedule/monitor nativeTools: %v", id, byID[id].NativeTools)
		}
	}
	if byID["gemini"].Capabilities.Steer || byID["opencode"].Capabilities.Steer || byID["kiro"].Capabilities.Steer || byID["qwen"].Capabilities.Steer {
		t.Fatal("gemini/opencode/kiro/qwen must declare steer=false")
	}
	if !byID["antigravity"].Capabilities.Steer {
		t.Fatal("antigravity should declare steer=true")
	}
	if byID["gemini"].Capabilities.AutoTitle || byID["gemini"].Capabilities.OneshotText || byID["qwen"].Capabilities.AutoTitle || byID["qwen"].Capabilities.OneshotText {
		t.Fatal("gemini/qwen (keepsEverySession=true) must declare autoTitle=false and oneshotText=false")
	}
	if byID["gemini"].Capabilities.NativeSubagents {
		t.Fatal("gemini must declare nativeSubagents=false")
	}
	if !byID["antigravity"].Capabilities.NativeSubagents || !byID["opencode"].Capabilities.NativeSubagents || !byID["kiro"].Capabilities.NativeSubagents || !byID["qwen"].Capabilities.NativeSubagents {
		t.Fatal("antigravity/opencode/kiro/qwen should declare nativeSubagents=true")
	}
	if m.Limits == nil || m.Limits.MaxToolConcurrency != 8 {
		t.Fatalf("expected maxToolConcurrency=8, got %+v", m.Limits)
	}

	srv, plug, err := app.NewServer(app.Options{})
	if err != nil {
		t.Fatalf("app.NewServer: %v", err)
	}
	defer plug.DisposeAll()
	if got := srv.Identity(); got.ID != m.ID || got.Version != m.Version || got.API != m.API {
		t.Fatalf("server identity %+v does not match manifest (%s %s %+v)", got, m.ID, m.Version, m.API)
	}
	if srv.ToolConcurrency() != app.ToolConcurrencyMax {
		t.Fatalf("ToolConcurrency=%d want %d", srv.ToolConcurrency(), app.ToolConcurrencyMax)
	}
}

func TestHasMCPStdioBridgeFlag(t *testing.T) {
	if !hasFlag([]string{"--plume-mcp-stdio-bridge"}, "--plume-mcp-stdio-bridge") {
		t.Fatal("expected --plume-mcp-stdio-bridge flag detected")
	}
	if hasFlag([]string{"--other"}, "--plume-mcp-stdio-bridge") {
		t.Fatal("unexpected match for unrelated flag")
	}
}
