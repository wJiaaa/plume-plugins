// proc_tree_test.go 验证跨平台进程表解析、自底向上子孙收集、防环与基线差集逻辑。
package enginekit

import (
	"slices"
	"testing"
)

func TestParseUnixPSOutputAndDescendantDiff(t *testing.T) {
	raw := `
  100   1
  200 100
  201 100
  300 200
  400 300
  500 500
  bad line
  600 999
`
	entries := parseUnixPSOutput(raw)
	got := collectDescendantsBottomUp(entries, 100, 9999)
	// BFS 顺序应为 [200, 201, 300, 400]，反转后深层孙进程 400、300 必须在 200 之前。
	want := []int{400, 300, 201, 200}
	if !slices.Equal(got, want) {
		t.Fatalf("collectDescendantsBottomUp = %v, want %v", got, want)
	}

	// 若 selfPID 恰好命中子树，必须排除防自杀。
	gotNoSelf := collectDescendantsBottomUp(entries, 100, 300)
	wantNoSelf := []int{201, 200}
	if !slices.Equal(gotNoSelf, wantNoSelf) {
		t.Fatalf("collectDescendantsBottomUp(self=300) = %v, want %v", gotNoSelf, wantNoSelf)
	}

	// baseline 为 nil 时必须返回空切片，严禁误杀未知既有进程。
	if delta := diffDescendantPIDs(got, nil); len(delta) != 0 {
		t.Fatalf("nil baseline must yield empty delta, got %v", delta)
	}

	// 仅保留 baseline 之后新增的子孙进程（300 与 400）。
	baseline := map[int]struct{}{200: {}, 201: {}}
	delta := diffDescendantPIDs(got, baseline)
	wantDelta := []int{400, 300}
	if !slices.Equal(delta, wantDelta) {
		t.Fatalf("diffDescendantPIDs = %v, want %v", delta, wantDelta)
	}
}
