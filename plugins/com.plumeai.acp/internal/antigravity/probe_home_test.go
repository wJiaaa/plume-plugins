package antigravity

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/acp"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func TestPrepareIsolatedProbeHomeCopiesConfigAndSkipsConversations(t *testing.T) {
	src := t.TempDir()
	mustWrite := func(rel, body string) {
		t.Helper()
		full := filepath.Join(src, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(filepath.Join("antigravity-cli", "settings.json"), `{"auth":{"type":"oauth"}}`)
	mustWrite(filepath.Join("antigravity-cli", "antigravity-oauth-token"), `token-value`)
	mustWrite(filepath.Join("config", "config.json"), `{"gateway":"https://example.invalid"}`)
	mustWrite(filepath.Join("antigravity-cli", "conversations", "secret.db"), "should-not-copy")

	if runtime.GOOS != "windows" {
		symTarget := filepath.Join(t.TempDir(), "escape.json")
		_ = os.WriteFile(symTarget, []byte("secret"), 0o600)
		_ = os.MkdirAll(filepath.Join(src, "antigravity-cli", "cache"), 0o700)
		_ = os.Symlink(symTarget, filepath.Join(src, "antigravity-cli", "cache", "antigravity-keyring-unavailable"))
	}

	probeDir, cleanup, err := PrepareIsolatedProbeHome(src)
	if err != nil {
		t.Fatalf("PrepareIsolatedProbeHome failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(probeDir, "antigravity-cli", "settings.json")); err != nil {
		t.Fatalf("expected settings.json copied: %v", err)
	}
	if _, err := os.Stat(filepath.Join(probeDir, "antigravity-cli", "antigravity-oauth-token")); err != nil {
		t.Fatalf("expected oauth token copied: %v", err)
	}
	if _, err := os.Stat(filepath.Join(probeDir, "config", "config.json")); err != nil {
		t.Fatalf("expected config.json copied: %v", err)
	}
	if _, err := os.Stat(filepath.Join(probeDir, "antigravity-cli", "conversations", "secret.db")); !os.IsNotExist(err) {
		t.Fatalf("conversations DB must NOT be copied into probe dir, err=%v", err)
	}
	if runtime.GOOS != "windows" {
		if _, err := os.Stat(filepath.Join(probeDir, "antigravity-cli", "cache", "antigravity-keyring-unavailable")); !os.IsNotExist(err) {
			t.Fatalf("symlink file must NOT be copied into probe dir, err=%v", err)
		}
	}

	cleanup()
	cleanup()
	if _, err := os.Stat(probeDir); !os.IsNotExist(err) {
		t.Fatalf("expected probeDir removed after cleanup, err=%v", err)
	}
}

func TestDiscoveryAndTitleUseHostTempDirPlaceholderAndSeedFiles(t *testing.T) {
	// 模拟真实插件沙箱中 HOME 被重定向为私有空目录的场景：探测与起名绝不依赖插件内 os.UserHomeDir()。
	origHome := probeUserHomeDir
	t.Cleanup(func() { probeUserHomeDir = origHome })
	probeUserHomeDir = func() (string, error) { return "/sandbox-fake-home", nil }

	var seenReqs []pluginsdk.ProcessSpawnRequest
	var seenSeeds [][]acp.TempDirSeedFile

	bridge := &probeRecordingBridge{
		onSpawn: func(req pluginsdk.ProcessSpawnRequest, seeds []acp.TempDirSeedFile) {
			seenReqs = append(seenReqs, req)
			seenSeeds = append(seenSeeds, append([]acp.TempDirSeedFile(nil), seeds...))
		},
	}

	_, _ = DiscoverModels(context.Background(), DiscoverModelsOptions{
		Bridge:        bridge,
		Force:         true,
		VersionResult: &VersionCheckResult{Found: true, Supported: true, Version: "1.5.25", Fingerprint: "fp-1"},
		CommandsWait:  5 * time.Millisecond,
		UsageWait:     5 * time.Millisecond,
	})

	_ = GenerateSessionTitle(context.Background(), TitleGenOptions{
		Bridge:      bridge,
		UserMessage: "帮我修复沙箱问题",
		Timeout:     200 * time.Millisecond,
	})

	if len(seenReqs) != 2 {
		t.Fatalf("expected 2 isolated probe spawns (discovery+title), got %d", len(seenReqs))
	}
	for i, req := range seenReqs {
		if req.SandboxMode != "workspace-write" {
			t.Fatalf("spawn[%d] expected SandboxMode=workspace-write, got %q", i, req.SandboxMode)
		}
		if req.CWDMode != "isolated-empty" || !req.TempDir {
			t.Fatalf("spawn[%d] expected isolated-empty + TempDir=true, got cwd=%q tempDir=%v", i, req.CWDMode, req.TempDir)
		}
		if len(req.AllowWriteDirs) != 0 {
			t.Fatalf("spawn[%d] probe must NOT request AllowWriteDirs, got %v", i, req.AllowWriteDirs)
		}
		idx := slices.Index(req.Args, "--gemini-dir")
		if idx < 0 || idx+1 >= len(req.Args) || req.Args[idx+1] != HostTempDirPlaceholder {
			t.Fatalf("spawn[%d] expected --gemini-dir %s in args, got %v", i, HostTempDirPlaceholder, req.Args)
		}
		if len(seenSeeds[i]) == 0 {
			t.Fatalf("spawn[%d] expected TempDirSeedFiles populated", i)
		}
		for _, seed := range seenSeeds[i] {
			if strings.Contains(seed.Source, "conversations") || strings.Contains(seed.Target, "conversations") {
				t.Fatalf("spawn[%d] seed must never touch conversations: %+v", i, seed)
			}
			if !strings.HasPrefix(seed.Source, "~/.gemini/") {
				t.Fatalf("spawn[%d] seed source must use ~/.gemini/ subpath, got %+v", i, seed)
			}
		}
	}
}

func BenchmarkPrepareIsolatedProbeHome(b *testing.B) {
	src := b.TempDir()
	_ = os.MkdirAll(filepath.Join(src, "antigravity-cli"), 0o700)
	_ = os.MkdirAll(filepath.Join(src, "config"), 0o700)
	_ = os.WriteFile(filepath.Join(src, "antigravity-cli", "settings.json"), []byte(`{"auth":{"type":"oauth"}}`), 0o600)
	_ = os.WriteFile(filepath.Join(src, "config", "config.json"), []byte(`{}`), 0o600)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, cleanup, err := PrepareIsolatedProbeHome(src)
		if err != nil {
			b.Fatal(err)
		}
		cleanup()
	}
}

type probeRecordingBridge struct {
	onSpawn func(req pluginsdk.ProcessSpawnRequest, seeds []acp.TempDirSeedFile)
}

func (b *probeRecordingBridge) Resolve(_ context.Context, _ pluginsdk.ProcessResolveRequest) (acp.ResolveResult, error) {
	return acp.ResolveResult{Found: true, Path: "/usr/bin/agy", Fingerprint: "fp"}, nil
}

func (b *probeRecordingBridge) Spawn(_ context.Context, req pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
	if b.onSpawn != nil {
		b.onSpawn(req, nil)
	}
	return pluginsdk.ProcessSpawnResult{}, os.ErrPermission
}

func (b *probeRecordingBridge) SpawnWithSeeds(_ context.Context, req pluginsdk.ProcessSpawnRequest, seeds []acp.TempDirSeedFile) (pluginsdk.ProcessSpawnResult, error) {
	if b.onSpawn != nil {
		b.onSpawn(req, seeds)
	}
	return pluginsdk.ProcessSpawnResult{}, os.ErrPermission
}

func (b *probeRecordingBridge) Write(_ context.Context, _ string, _ []byte) (pluginsdk.ProcessWriteResult, error) {
	return pluginsdk.ProcessWriteResult{}, nil
}

func (b *probeRecordingBridge) CloseStdin(_ context.Context, _ string) error { return nil }

func (b *probeRecordingBridge) Kill(_ context.Context, _ string, _ bool) (pluginsdk.ProcessKillResult, error) {
	return pluginsdk.ProcessKillResult{}, nil
}

func (b *probeRecordingBridge) OnEvent(_ string, _ func(pluginapi.ProcessStdioEvent)) func() {
	return func() {}
}
