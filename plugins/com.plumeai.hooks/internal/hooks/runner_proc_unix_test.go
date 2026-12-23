//go:build !windows

package hooks

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func waitPIDDead(t *testing.T, pid int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		err := syscall.Kill(pid, 0)
		if err == syscall.ESRCH {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("grandchild PID %d still alive after %s", pid, timeout)
}

func readPIDFileEventually(t *testing.T, path string, timeout time.Duration) int {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(path)
		if err == nil {
			if pid, perr := strconv.Atoi(strings.TrimSpace(string(raw))); perr == nil && pid > 1 {
				return pid
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for grandchild PID file %s", path)
	return 0
}

func TestShellInjectionImmunityWithMaliciousWorkDir(t *testing.T) {
	base := t.TempDir()
	pwnFile := filepath.Join(base, "pwned")
	// 故意构造含 $(...)、反引号、引号与空格的工作区路径。
	evilWS := filepath.Join(base, "ws $(touch "+pwnFile+") 'quote'")
	if err := os.MkdirAll(evilWS, 0o755); err != nil {
		t.Fatalf("mkdir evil workspace: %v", err)
	}

	exec := NewOSExecutor()
	defer exec.KillAll()

	// 1. Shell 模式通过环境变量 PLUME_PROJECT_DIR 传递路径，绝不拼接求值。
	resSh := exec.Execute(context.Background(), ExecRequest{
		Hook:      HookDefinition{Mode: ModeShell, Command: `printf '%s' "$PLUME_PROJECT_DIR"`},
		Event:     EventPreToolUse,
		SessionID: "s-inj",
		WorkDir:   evilWS,
		Timeout:   5 * time.Second,
	})
	if resSh.Err != nil || resSh.ExitCode != 0 {
		t.Fatalf("shell mode failed: %+v", resSh)
	}
	if string(resSh.Stdout) != evilWS {
		t.Fatalf("shell mode stdout mismatch: got %q want %q", string(resSh.Stdout), evilWS)
	}
	if _, err := os.Stat(pwnFile); !os.IsNotExist(err) {
		t.Fatalf("SECURITY FAILURE: shell injection executed via WorkDir!")
	}

	// 2. Process 模式通过独立 argv 传参，绝不经由 Shell 解析。
	resProc := exec.Execute(context.Background(), ExecRequest{
		Hook:      HookDefinition{Mode: ModeProcess, Command: "/bin/echo", Args: []string{"-n", "${PLUME_PROJECT_DIR}"}},
		Event:     EventPreToolUse,
		SessionID: "s-inj",
		WorkDir:   evilWS,
		Timeout:   5 * time.Second,
	})
	if resProc.Err != nil || resProc.ExitCode != 0 {
		t.Fatalf("process mode failed: %+v", resProc)
	}
	if string(resProc.Stdout) != evilWS {
		t.Fatalf("process mode stdout mismatch: got %q want %q", string(resProc.Stdout), evilWS)
	}
	if _, err := os.Stat(pwnFile); !os.IsNotExist(err) {
		t.Fatalf("SECURITY FAILURE: process mode executed injection via WorkDir!")
	}
}

func TestUnixProcessTreeCleanupOnTimeout(t *testing.T) {
	tmp := t.TempDir()
	pidFile := filepath.Join(tmp, "grandchild.pid")
	exec := NewOSExecutor()
	defer exec.KillAll()

	res := exec.Execute(context.Background(), ExecRequest{
		Hook: HookDefinition{
			Mode:    ModeShell,
			Command: `sleep 30 & echo $! > "` + pidFile + `"; wait`,
		},
		Event:     EventPreToolUse,
		SessionID: "s-timeout",
		WorkDir:   tmp,
		Timeout:   300 * time.Millisecond,
	})
	if !res.TimedOut {
		t.Fatalf("expected TimedOut=true, got %+v", res)
	}
	gcPID := readPIDFileEventually(t, pidFile, 1*time.Second)
	waitPIDDead(t, gcPID, 2*time.Second)
}

func TestUnixProcessTreeCleanupOnCancel(t *testing.T) {
	tmp := t.TempDir()
	pidFile := filepath.Join(tmp, "cancel_grandchild.pid")
	exec := NewOSExecutor()
	defer exec.KillAll()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan ExecResult, 1)
	go func() {
		done <- exec.Execute(ctx, ExecRequest{
			Hook: HookDefinition{
				Mode:    ModeShell,
				Command: `sleep 30 & echo $! > "` + pidFile + `"; wait`,
			},
			Event:     EventPreToolUse,
			SessionID: "s-cancel",
			WorkDir:   tmp,
			Timeout:   10 * time.Second,
		})
	}()

	gcPID := readPIDFileEventually(t, pidFile, 2*time.Second)
	cancel()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("Execute did not return promptly after ctx cancel")
	}
	waitPIDDead(t, gcPID, 2*time.Second)
}

func TestUnixProcessTreeCleanupOnEngineClose(t *testing.T) {
	dataDir := t.TempDir()
	tmp := t.TempDir()
	pidFile := filepath.Join(tmp, "shutdown_grandchild.pid")
	store := NewStore(dataDir)
	if err := store.SaveUserHooks(HookSet{
		Events: map[Event][]MatcherGroup{
			EventPostToolUse: {
				{
					Matcher: "*",
					Hooks: []HookDefinition{
						{
							Mode:           ModeShell,
							Command:        `sleep 30 & echo $! > "` + pidFile + `"; wait`,
							Async:          true,
							TimeoutSeconds: 120,
						},
					},
				},
			},
		},
	}); err != nil {
		t.Fatalf("save: %v", err)
	}

	eng := NewEngine(EngineConfig{Store: store, Executor: NewOSExecutor()})
	if _, err := eng.Dispatch(context.Background(), DispatchInput{
		Event:        EventPostToolUse,
		SessionID:    "s-close",
		WorkspaceDir: tmp,
		ToolName:     "bash",
	}); err != nil {
		t.Fatalf("dispatch: %v", err)
	}

	gcPID := readPIDFileEventually(t, pidFile, 2*time.Second)
	closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := eng.Close(closeCtx); err != nil {
		t.Fatalf("engine.Close: %v", err)
	}
	waitPIDDead(t, gcPID, 2*time.Second)
}
