package antigravity

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func TestDiscoveryTitleAndOneshotUseHostTempDirPlaceholderAndSeedFiles(t *testing.T) {
	var seenReqs []pluginsdk.ProcessSpawnRequest

	bridge := &probeRecordingBridge{
		onSpawn: func(req pluginsdk.ProcessSpawnRequest) {
			seenReqs = append(seenReqs, req)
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

	_, _ = RunOneshot(context.Background(), OneshotOptions{
		Bridge:  bridge,
		Prompt:  "总结这段文本",
		Timeout: 200 * time.Millisecond,
	})

	if len(seenReqs) != 3 {
		t.Fatalf("expected 3 isolated probe spawns (discovery+title+oneshot), got %d", len(seenReqs))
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
		if len(req.TempDirSeedFiles) == 0 {
			t.Fatalf("spawn[%d] expected TempDirSeedFiles populated", i)
		}
		for _, seed := range req.TempDirSeedFiles {
			if strings.Contains(seed.Source, "conversations") || strings.Contains(seed.Target, "conversations") {
				t.Fatalf("spawn[%d] seed must never touch conversations: %+v", i, seed)
			}
			if !strings.HasPrefix(seed.Source, "~/.gemini/") {
				t.Fatalf("spawn[%d] seed source must use ~/.gemini/ subpath, got %+v", i, seed)
			}
		}
	}
}

type probeRecordingBridge struct {
	onSpawn func(req pluginsdk.ProcessSpawnRequest)
}

func (b *probeRecordingBridge) Resolve(_ context.Context, _ pluginsdk.ProcessResolveRequest) (enginekit.ResolveResult, error) {
	return enginekit.ResolveResult{Found: true, Path: "/usr/bin/agy", Fingerprint: "fp"}, nil
}

func (b *probeRecordingBridge) Spawn(_ context.Context, req pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
	if b.onSpawn != nil {
		b.onSpawn(req)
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
