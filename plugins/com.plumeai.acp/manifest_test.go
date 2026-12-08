// manifest_test.go 校验 manifest.json 严格满足 Plume v2.2 清单契约并与服务端 Identity 声明完全一致。
package main

import (
	"os"
	"strings"
	"testing"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/app"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func TestManifestV22ParseValidateAndServerIdentityParity(t *testing.T) {
	raw, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	m, err := pluginapi.ParseManifest(raw)
	if err != nil {
		t.Fatalf("ParseManifest failed: %v", err)
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("Manifest.Validate failed: %v", err)
	}

	// 1. 基础身份与版本 / API 范围必须与 Server Identity 严格一致。
	if m.ID != app.PluginID {
		t.Fatalf("manifest.id = %q, want %q", m.ID, app.PluginID)
	}
	if m.Version != "0.2.0" || app.PluginVersion != "0.2.0" {
		t.Fatalf("expected version 0.2.0, got manifest=%q app=%q", m.Version, app.PluginVersion)
	}
	if m.API != pluginapi.V2_2Range {
		t.Fatalf("manifest.api = %+v, want V2_2Range %+v", m.API, pluginapi.V2_2Range)
	}

	srv, plug, err := app.NewServer(app.Options{})
	if err != nil {
		t.Fatalf("app.NewServer: %v", err)
	}
	defer plug.DisposeAll()
	id := srv.Identity()
	if id.ID != m.ID || id.Version != m.Version || id.API != m.API {
		t.Fatalf("server identity %+v diverges from manifest (%s %s %+v)", id, m.ID, m.Version, m.API)
	}

	// 2. 校验 process.stdio 跨平台 searchHints（含 macOS APPLICATIONS、Linux、Windows，<=16，无 ..）。
	var stdioCap *pluginapi.CapabilityGrant
	for i := range m.Capabilities {
		if m.Capabilities[i].Name == pluginapi.CapProcessStdio {
			stdioCap = &m.Capabilities[i]
			break
		}
	}
	if stdioCap == nil {
		t.Fatal("missing process.stdio capability declaration")
	}
	if len(stdioCap.SearchHints) == 0 || len(stdioCap.SearchHints) > 16 {
		t.Fatalf("process.stdio searchHints count out of range: %d", len(stdioCap.SearchHints))
	}
	var sawDarwinApps, sawLinux, sawWindows bool
	for _, h := range stdioCap.SearchHints {
		if strings.Contains(h.Subpath, "..") {
			t.Fatalf("searchHint subpath must not contain '..': %+v", h)
		}
		if h.Root == "APPLICATIONS" && h.OS == "darwin" {
			sawDarwinApps = true
		}
		if h.OS == "linux" {
			sawLinux = true
		}
		if h.OS == "windows" {
			sawWindows = true
		}
	}
	if !sawDarwinApps || !sawLinux || !sawWindows {
		t.Fatalf("expected darwin APPLICATIONS + linux + windows searchHints, got darwinApps=%v linux=%v windows=%v",
			sawDarwinApps, sawLinux, sawWindows)
	}

	// 3. 校验 engines[0] 全显式 v2.2 清单字段。
	if len(m.Engines) != 1 {
		t.Fatalf("expected 1 engine declaration, got %d", len(m.Engines))
	}
	eng := m.Engines[0]
	if eng.ID != "antigravity" || eng.Icon != "gemini" || eng.ModelMode != pluginapi.EngineModelModeOwnModels {
		t.Fatalf("unexpected engine metadata: %+v", eng)
	}
	c := eng.Capabilities
	if !c.Compact || !c.AutoTitle || !c.OneshotText || c.Revert || !c.Fork || !c.Steer ||
		c.CWDCommands || !c.MCPBridge || !c.NativeSubagents || !c.ContextEstimate ||
		c.IdleCompaction || c.SessionLock || c.ApprovalGranularity != "step" {
		t.Fatalf("unexpected engines[0].capabilities: %+v", c)
	}
	if len(eng.NativeTools) != 8 {
		t.Fatalf("expected 8 explicit nativeTools groups, got %v", eng.NativeTools)
	}
}
