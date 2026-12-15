//go:build !windows

// proc_unix_test.go 验证 Unix 平台 DirectProcess 共享父进程组（不设嵌套 Setpgid），确保宿主单 PGID 可原子回收整棵进程树。
package enginekit

import (
	"bufio"
	"context"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestDirectProcessSharesParentPGIDOnUnix(t *testing.T) {
	proc, err := SpawnDirectProcess(context.Background(), ProcessSpec{
		OverridePath: helperExecutable(t),
		Args:         []string{"-test.run=^TestEnginekitHelperProcess$"},
		Env:          map[string]string{testHelperEnvKey: "sleep"},
	})
	if err != nil {
		t.Fatalf("spawn sleep: %v", err)
	}
	defer func() { _ = proc.Kill() }()

	br := bufio.NewReader(proc.Stdout())
	line, err := br.ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "ready" {
		t.Fatalf("ready line = %q, err=%v", line, err)
	}

	parentPGID, err := syscall.Getpgid(os.Getpid())
	if err != nil {
		t.Fatalf("Getpgid(parent): %v", err)
	}
	childPGID, err := syscall.Getpgid(proc.PID())
	if err != nil {
		t.Fatalf("Getpgid(child): %v", err)
	}
	if childPGID != parentPGID {
		t.Fatalf("child PGID (%d) != parent PGID (%d); DirectProcess must not create nested Setpgid", childPGID, parentPGID)
	}
	if err := proc.Terminate(100 * time.Millisecond); err != nil {
		t.Fatalf("Terminate: %v", err)
	}
}
