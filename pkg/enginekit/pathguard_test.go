// pathguard_test.go 覆盖路径归一化、路径穿越/软链逃逸/悬空软链拦截、敏感目录与命令检测。
package enginekit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizePath(t *testing.T) {
	got, err := normalizePath("file:///tmp/demo/../work/a.go")
	if err != nil {
		t.Fatalf("normalizePath file URI failed: %v", err)
	}
	if got != "/tmp/work/a.go" {
		t.Fatalf("got %q, want /tmp/work/a.go", got)
	}
	if _, err := normalizePath("bad\x00path"); err == nil {
		t.Fatalf("expected NUL byte rejection")
	}
	if _, err := normalizePath("https://example.com/a"); err == nil {
		t.Fatalf("expected non-file URL scheme rejection")
	}
}

func TestIsPathWithinWorkspaceSymlinkAndTraversal(t *testing.T) {
	root := t.TempDir()
	ws := filepath.Join(root, "ws")
	outside := filepath.Join(root, "outside")
	if err := os.MkdirAll(filepath.Join(ws, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	escapeLink := filepath.Join(ws, "escape")
	if err := os.Symlink(outside, escapeLink); err != nil {
		t.Fatal(err)
	}
	danglingLink := filepath.Join(ws, "dangling")
	if err := os.Symlink(filepath.Join(outside, "missing"), danglingLink); err != nil {
		t.Fatal(err)
	}

	if !IsPathWithinWorkspace("sub/newfile.go", ws) {
		t.Fatalf("expected relative in-workspace path allowed")
	}
	if !IsPathWithinWorkspace(filepath.Join(ws, "sub", "newfile.go"), ws) {
		t.Fatalf("expected absolute in-workspace path allowed")
	}
	if IsPathWithinWorkspace("../outside/secret.txt", ws) {
		t.Fatalf("expected .. traversal rejected")
	}
	if IsPathWithinWorkspace(filepath.Join(escapeLink, "secret.txt"), ws) {
		t.Fatalf("expected symlink escape rejected")
	}
	if IsPathWithinWorkspace(danglingLink, ws) {
		t.Fatalf("expected dangling symlink rejected fail-closed")
	}
	if IsPathWithinWorkspace("~/notes.txt", ws) {
		t.Fatalf("expected ~ path rejected")
	}
	if IsPathWithinWorkspace(`sub\escape`, ws) {
		t.Fatalf("expected backslash path rejected on POSIX workspace")
	}
}

func TestIsSensitivePathAndExtraBlockedRoots(t *testing.T) {
	root := t.TempDir()
	protectedDir := filepath.Join(root, "vault")
	if err := os.MkdirAll(protectedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	aliasLink := filepath.Join(root, "alias-vault")
	if err := os.Symlink(protectedDir, aliasLink); err != nil {
		t.Fatal(err)
	}

	sensitiveCases := []string{
		"/Users/alice/.ssh/id_rsa",
		"/Users/alice/.aws/credentials",
		"/work/repo/.env",
		"/work/repo/.env.production",
		"/work/repo/server.pem",
		"/Users/alice/.plume-mygo/sessions.db",
		"/Users/alice/.codex/auth.json",
		filepath.Join(aliasLink, "token.json"),
	}
	for _, tc := range sensitiveCases {
		ok, reasons := IsSensitivePath(tc, []string{protectedDir})
		if !ok || len(reasons) == 0 {
			t.Fatalf("expected %q to be flagged sensitive", tc)
		}
	}

	safeCases := []string{
		"/work/repo/.env.example",
		"/work/repo/.env.template",
		"/work/repo/main.go",
	}
	for _, tc := range safeCases {
		if ok, reasons := IsSensitivePath(tc, []string{protectedDir}); ok {
			t.Fatalf("expected %q safe, got reasons: %v", tc, reasons)
		}
	}
}

func TestCheckApprovalPathsAndSensitiveCommand(t *testing.T) {
	ws := t.TempDir()
	audit := CheckApprovalPaths(ws, []string{
		"src/app.go",
		"../outside.txt",
		".env",
		"bad\x00file",
	}, nil)
	if audit.AllWithinWorkspace {
		t.Fatalf("expected AllWithinWorkspace=false")
	}
	if !audit.HasSensitive {
		t.Fatalf("expected HasSensitive=true for .env")
	}
	if len(audit.OutsidePaths) != 1 || len(audit.InvalidPaths) != 1 || len(audit.SensitivePaths) != 1 {
		t.Fatalf("unexpected audit breakdown: %+v", audit)
	}

	cmdRes := CheckSensitiveCommand("cat ~/.ssh/id_ed25519", nil, ws, nil)
	if !cmdRes.Sensitive || !strings.Contains(strings.Join(cmdRes.Reasons, ","), ".ssh") {
		t.Fatalf("expected sensitive command detection, got %+v", cmdRes)
	}
}
