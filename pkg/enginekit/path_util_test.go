// path_util_test.go 覆盖 CanonicalizeWorkspacePath 的 file:// URI、Windows 盘符、UNC、软链与非法输入边界。
package enginekit

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestCanonicalizeWorkspacePathValidationAndFileURI(t *testing.T) {
	if got := CanonicalizeWorkspacePath(""); got != "" {
		t.Fatalf("empty path = %q, want empty", got)
	}
	if got := CanonicalizeWorkspacePath("   "); got != "" {
		t.Fatalf("whitespace path = %q, want empty", got)
	}
	if got := CanonicalizeWorkspacePath("/tmp/bad\x00path"); got != "" {
		t.Fatalf("NUL path = %q, want empty", got)
	}
	if got := CanonicalizeWorkspacePath("https://example.com/repo"); got != "" {
		t.Fatalf("https scheme = %q, want empty", got)
	}

	root := t.TempDir()
	ws := filepath.Join(root, "my repo")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	wantReal, err := filepath.EvalSymlinks(ws)
	if err != nil {
		t.Fatal(err)
	}

	if runtime.GOOS != "windows" {
		uri := "file://" + filepath.ToSlash(root) + "/sub/../my%20repo"
		if got := CanonicalizeWorkspacePath(uri); got != wantReal {
			t.Fatalf("file URI = %q, want %q", got, wantReal)
		}
		localURI := "file://localhost" + filepath.ToSlash(ws)
		if got := CanonicalizeWorkspacePath(localURI); got != wantReal {
			t.Fatalf("file://localhost URI = %q, want %q", got, wantReal)
		}
	}
}

func TestCanonicalizeWorkspacePathSymlinkAndMissingLeaf(t *testing.T) {
	root := t.TempDir()
	realDir := filepath.Join(root, "real-ws")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(root, "link-ws")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	wantReal, err := filepath.EvalSymlinks(realDir)
	if err != nil {
		t.Fatal(err)
	}
	if got := CanonicalizeWorkspacePath(linkDir); got != wantReal {
		t.Fatalf("symlink dir = %q, want %q", got, wantReal)
	}

	// 未创建的子目录也应沿已存在祖先软链解析出统一规范前缀。
	missingLeaf := filepath.Join(linkDir, "nested", "future")
	wantLeaf := filepath.Join(wantReal, "nested", "future")
	if got := CanonicalizeWorkspacePath(missingLeaf); got != wantLeaf {
		t.Fatalf("missing leaf under symlink = %q, want %q", got, wantLeaf)
	}
}

func TestCanonicalizeWorkspacePathWindowsDriveAndUNC(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("cross-platform Windows lexical normalization test runs on non-Windows hosts")
	}

	cases := []struct {
		in   string
		want string
	}{
		{in: `c:\Users\demo\..\repo\`, want: `C:\Users\repo`},
		{in: `C:/Users/demo/repo`, want: `C:\Users\demo\repo`},
		{in: `file:///c:/Users/demo/../repo`, want: `C:\Users\repo`},
		{in: `C:\`, want: `C:\`},
		{in: `\\filesrv\share\dir\..\project\`, want: `\\filesrv\share\project`},
		{in: `//filesrv/share/project`, want: `\\filesrv\share\project`},
		{in: `file://filesrv/share/sub/../project`, want: `\\filesrv\share\project`},
	}
	for _, tc := range cases {
		if got := CanonicalizeWorkspacePath(tc.in); got != tc.want {
			t.Errorf("CanonicalizeWorkspacePath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
