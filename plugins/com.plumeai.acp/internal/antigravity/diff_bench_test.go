package antigravity

import (
	"strings"
	"testing"
)

func BenchmarkMergeAndTruncateMultiDiff1MiB(b *testing.B) {
	chunk := strings.Repeat("func example(x int) int { return x + 1 }\n", 8000) // ~328 KiB
	diffs := []NormalizedToolDiff{
		{Path: "/repo/a.go", OldText: chunk, HasOld: true, NewText: chunk, HasNew: true},
		{Path: "/repo/a.go", OldText: chunk, HasOld: true, NewText: chunk, HasNew: true},
		{Path: "/repo/a.go", OldText: chunk, HasOld: true, NewText: chunk, HasNew: true},
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		p, _ := MergeToolDiffs(diffs)
		if p == nil || len(p.NewText) > DiffMaxBytes {
			b.Fatalf("unexpected merged diff len=%d", len(p.NewText))
		}
	}
}
