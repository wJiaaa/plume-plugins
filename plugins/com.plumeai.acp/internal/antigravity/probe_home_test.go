package antigravity

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

func TestDiscoveryTitleAndOneshotUseTempDirPlaceholderAndSeedFiles(t *testing.T) {
	var seenSpecs []enginekit.ProcessSpec

	spawn := func(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
		seenSpecs = append(seenSpecs, spec)
		return nil, os.ErrPermission
	}

	_, _ = DiscoverModels(context.Background(), DiscoverModelsOptions{
		Force:         true,
		VersionResult: &VersionCheckResult{Found: true, Supported: true, Version: "1.5.25", Fingerprint: "fp-1"},
		CommandsWait:  5 * time.Millisecond,
		UsageWait:     5 * time.Millisecond,
		Spawn:         spawn,
	})

	_ = GenerateSessionTitle(context.Background(), TitleGenOptions{
		UserMessage: "帮我修复沙箱问题",
		Timeout:     200 * time.Millisecond,
		Spawn:       spawn,
	})

	_, _ = RunOneshot(context.Background(), OneshotOptions{
		Prompt:  "总结这段文本",
		Timeout: 200 * time.Millisecond,
		Spawn:   spawn,
	})

	if len(seenSpecs) != 3 {
		t.Fatalf("expected 3 isolated probe spawns (discovery+title+oneshot), got %d", len(seenSpecs))
	}
	for i, spec := range seenSpecs {
		if !spec.IsolatedTempDir || spec.CWD != "" {
			t.Fatalf("spawn[%d] expected IsolatedTempDir=true and empty CWD, got cwd=%q isolated=%v", i, spec.CWD, spec.IsolatedTempDir)
		}
		if len(spec.SearchHints) != 11 {
			t.Fatalf("spawn[%d] expected 11 migrated SearchHints, got %d", i, len(spec.SearchHints))
		}
		idx := slices.Index(spec.Args, "--gemini-dir")
		if idx < 0 || idx+1 >= len(spec.Args) || spec.Args[idx+1] != HostTempDirPlaceholder {
			t.Fatalf("spawn[%d] expected --gemini-dir %s in args, got %v", i, HostTempDirPlaceholder, spec.Args)
		}
		if len(spec.TempDirSeedFiles) != 4 {
			t.Fatalf("spawn[%d] expected 4 TempDirSeedFiles, got %d", i, len(spec.TempDirSeedFiles))
		}
		for _, seed := range spec.TempDirSeedFiles {
			if strings.Contains(seed.Source, "conversations") || strings.Contains(seed.Target, "conversations") {
				t.Fatalf("spawn[%d] seed must never touch conversations: %+v", i, seed)
			}
			if !strings.HasPrefix(seed.Source, "~/.gemini/") {
				t.Fatalf("spawn[%d] seed source must use ~/.gemini/ subpath, got %+v", i, seed)
			}
		}
	}
}
