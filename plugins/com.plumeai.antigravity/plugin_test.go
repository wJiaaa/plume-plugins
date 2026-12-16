package main

import (
	"os"
	"slices"
	"testing"

	"github.com/wJiaaa/plume-plugins/pkg/acpruntime"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.antigravity/internal/antigravity"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.antigravity/internal/quota"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.antigravity/internal/ui"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func TestAntigravityManifestAndVerificationAndRailMeter(t *testing.T) {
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
	if !eng.Capabilities.Steer || !eng.Capabilities.Fork || !eng.Capabilities.Compact || len(eng.NativeTools) != 8 {
		t.Fatalf("unexpected Antigravity capabilities/nativeTools: caps=%+v tools=%v", eng.Capabilities, eng.NativeTools)
	}
	if !slices.Contains(m.Events, pluginapi.EventSessionDeleted) {
		t.Fatal("expected session.deleted event")
	}

	srv, plug, err := acpruntime.NewServer(BuildConfig(acpruntime.Options{}, QuotaOptions{}))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()
	if got := srv.Identity(); got.ID != m.ID || got.Version != m.Version || got.API != m.API {
		t.Fatalf("identity mismatch: %+v", got)
	}

	// 验证 #3501 URL 白名单仅接受合法 Google 验证地址，拦截伪造域名。
	goodURL := "https://accounts.google.com/v3/signin/continue?plt=abc123&continue=https%3A%2F%2Fdevelopers.google.com%2Fgemini-code-assist%2Fauth%2Fauth_success_gemini"
	if got := antigravity.ValidateVerifiedGoogleChallengeURL(goodURL); got == "" {
		t.Fatal("expected valid #3501 URL accepted")
	}
	if got := antigravity.ValidateVerifiedGoogleChallengeURL("https://evil.example.com/v3/signin/continue?plt=abc"); got != "" {
		t.Fatalf("evil host must be rejected, got %q", got)
	}
	if !antigravity.IsUnauthorizedError("please run agy acp --login first") {
		t.Fatal("expected agy acp --login recognized as unauthorized by Antigravity")
	}
	if childID, ok := antigravity.DefaultDialect.IsSubagentToolCall("12345678-1234-1234:call_1"); !ok || childID != "12345678-1234-1234" {
		t.Fatalf("expected relayed subagent call parsed, got childID=%q ok=%v", childID, ok)
	}

	// 验证隔离探针进程规格包含 --gemini-dir ${PLUME_TEMP_DIR} 与 4 个只读种子文件。
	probeSpec := antigravity.BuildIsolatedProbeProcessSpec("")
	if !probeSpec.IsolatedTempDir || len(probeSpec.TempDirSeedFiles) != 4 {
		t.Fatalf("unexpected isolated probe spec: %+v", probeSpec)
	}

	// 验证 Antigravity 侧栏配额环可正常渲染。
	built := ui.BuildRailMeterDocument(ui.RailMeterInput{
		Locale: "zh-Hans",
		Snapshot: &quota.UsageSnapshot{
			Windows: []quota.UsageWindow{
				{ID: "w1", Label: "Weekly", RemainingPercent: 72, WindowHours: 168},
				{ID: "w2", Label: "5h", RemainingPercent: 45, WindowHours: 5},
			},
		},
		ReadyForManualQuery: true,
	})
	if built.Hidden {
		t.Fatal("expected rail meter visible when CLI is ready and snapshot has windows")
	}
	if err := built.Document.Validate(); err != nil {
		t.Fatalf("rail meter document invalid: %v", err)
	}
}
