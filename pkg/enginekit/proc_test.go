// proc_test.go 覆盖 DirectProcess 原生管道通信、环境净化、NO_PROXY 硬化、隔离临时目录/种子复制与清理、
// ResolveBinary（覆盖路径/PATH/SearchHints 自然版本降序）以及 AppendValidUTF8Tail。
package enginekit

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const testHelperEnvKey = "PLUME_ENGINEKIT_PROC_HELPER"

type helperReport struct {
	Args    []string          `json:"args"`
	CWD     string            `json:"cwd"`
	Env     map[string]string `json:"env"`
	Seed    string            `json:"seed,omitempty"`
	SeedMod int64             `json:"seedMod,omitempty"`
}

// TestEnginekitHelperProcess 在子进程测试模式下充当跨平台零依赖回显/驻留进程。
func TestEnginekitHelperProcess(t *testing.T) {
	mode := os.Getenv(testHelperEnvKey)
	if mode == "" {
		return
	}
	var args []string
	for i, a := range os.Args {
		if a == "--" && i+1 <= len(os.Args) {
			args = os.Args[i+1:]
			break
		}
	}
	switch mode {
	case "inspect":
		cwd, _ := os.Getwd()
		envMap := make(map[string]string)
		for _, kv := range os.Environ() {
			if k, v, ok := strings.Cut(kv, "="); ok {
				envMap[k] = v
			}
		}
		rep := helperReport{Args: args, CWD: cwd, Env: envMap}
		if tmp := os.Getenv("ISOLATED_TEST_HOME"); tmp != "" {
			seedPath := filepath.Join(tmp, "antigravity-cli", "settings.json")
			if raw, err := os.ReadFile(seedPath); err == nil {
				rep.Seed = string(raw)
				if st, serr := os.Stat(seedPath); serr == nil {
					rep.SeedMod = st.ModTime().Unix()
				}
			}
		}
		b, _ := json.Marshal(rep)
		_, _ = os.Stdout.Write(append(b, '\n'))
		_, _ = io.WriteString(os.Stderr, "helper-stderr-ok\n")
		os.Exit(0)

	case "echo":
		sc := bufio.NewScanner(os.Stdin)
		for sc.Scan() {
			_, _ = fmt.Fprintf(os.Stdout, "echo:%s\n", sc.Text())
		}
		os.Exit(0)

	case "sleep":
		_, _ = io.WriteString(os.Stdout, "ready\n")
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
}

func helperExecutable(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	return exe
}

func TestDirectProcessIsolatedTempDirSeedEnvSanitizationAndCleanup(t *testing.T) {
	fakeHome := t.TempDir()
	seedDir := filepath.Join(fakeHome, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(seedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	seedFile := filepath.Join(seedDir, "settings.json")
	if err := os.WriteFile(seedFile, []byte(`{"theme":"ok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fixedTime := time.Date(2025, 6, 1, 12, 0, 0, 0, time.UTC)
	if err := os.Chtimes(seedFile, fixedTime, fixedTime); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", fakeHome)
	} else {
		t.Setenv("HOME", fakeHome)
	}
	// 注入高危环境变量与小写 no_proxy，确认子进程自动剥离并硬化 NO_PROXY。
	t.Setenv("DYLD_INSERT_LIBRARIES", "/tmp/evil.dylib")
	t.Setenv("LD_PRELOAD", "/tmp/evil.so")
	t.Setenv("NODE_OPTIONS", "--require=/tmp/evil.js")
	t.Setenv("BASH_ENV", "/tmp/evil.sh")
	t.Setenv("ENV", "/tmp/evil2.sh")
	t.Setenv("IFS", ":")
	t.Setenv("STRIP_ME_PREFIX_A", "secret")
	t.Setenv("no_proxy", "corp.internal")

	proc, err := SpawnDirectProcess(context.Background(), ProcessSpec{
		OverridePath:    helperExecutable(t),
		Args:            []string{"-test.run=^TestEnginekitHelperProcess$", "--", "--gemini-dir", TempDirArgPlaceholder},
		IsolatedTempDir: true,
		TempDirEnvKey:   "ISOLATED_TEST_HOME",
		TempDirSeedFiles: []TempDirSeedFile{
			{Source: "~/.gemini/antigravity-cli/settings.json", Target: "antigravity-cli/settings.json"},
			{Source: "~/.gemini/antigravity-cli/missing.json", Target: "antigravity-cli/missing.json"},
		},
		Env: map[string]string{
			testHelperEnvKey: "inspect",
			"CUSTOM_OK":      "yes",
		},
		StripEnv: []string{"STRIP_ME_PREFIX_*"},
	})
	if err != nil {
		t.Fatalf("SpawnDirectProcess failed: %v", err)
	}
	tempDir := proc.TempDir()
	cwdDir := proc.ResolvedCWD()
	if tempDir == "" || cwdDir == "" {
		t.Fatalf("expected non-empty tempDir=%q and resolvedCWD=%q", tempDir, cwdDir)
	}

	outBytes, err := io.ReadAll(proc.Stdout())
	if err != nil {
		t.Fatalf("read stdout: %v", err)
	}
	errBytes, err := io.ReadAll(proc.Stderr())
	if err != nil {
		t.Fatalf("read stderr: %v", err)
	}
	if err := proc.Wait(); err != nil {
		t.Fatalf("Wait failed: %v (stderr=%q)", err, string(errBytes))
	}
	if !strings.Contains(string(errBytes), "helper-stderr-ok") {
		t.Fatalf("unexpected stderr: %q", string(errBytes))
	}

	var rep helperReport
	if err := json.Unmarshal(outBytes, &rep); err != nil {
		t.Fatalf("unmarshal helper report failed: %v raw=%q", err, string(outBytes))
	}
	if len(rep.Args) != 2 || rep.Args[0] != "--gemini-dir" || rep.Args[1] != tempDir {
		t.Fatalf("expected expanded tempDir arg %q, got %v", tempDir, rep.Args)
	}
	if rep.Seed != `{"theme":"ok"}` {
		t.Fatalf("seeded file mismatch: %q", rep.Seed)
	}
	if rep.SeedMod != fixedTime.Unix() {
		t.Fatalf("seeded mtime = %d, want %d", rep.SeedMod, fixedTime.Unix())
	}
	for _, banned := range []string{"DYLD_INSERT_LIBRARIES", "LD_PRELOAD", "NODE_OPTIONS", "BASH_ENV", "ENV", "IFS", "STRIP_ME_PREFIX_A", "no_proxy"} {
		if _, exists := rep.Env[banned]; exists {
			t.Fatalf("expected env %q to be stripped", banned)
		}
	}
	if rep.Env["CUSTOM_OK"] != "yes" || rep.Env["ISOLATED_TEST_HOME"] != tempDir {
		t.Fatalf("expected CUSTOM_OK and ISOLATED_TEST_HOME in child env")
	}
	noProxy := rep.Env["NO_PROXY"]
	for _, want := range []string{"corp.internal", "127.0.0.1", "localhost", "::1"} {
		if !strings.Contains(noProxy, want) {
			t.Fatalf("NO_PROXY=%q missing %q", noProxy, want)
		}
	}

	// 子进程退出后，自建隔离临时目录与空 CWD 必须自动回收。
	if _, err := os.Stat(tempDir); !os.IsNotExist(err) {
		t.Fatalf("expected isolated tempDir %q removed after exit", tempDir)
	}
	if _, err := os.Stat(cwdDir); !os.IsNotExist(err) {
		t.Fatalf("expected isolated cwd %q removed after exit", cwdDir)
	}
}

func TestDirectProcessPipesAndTerminate(t *testing.T) {
	// 1. 验证原生双向管道读写与优雅 EOF 退出。
	pEcho, err := SpawnDirectProcess(context.Background(), ProcessSpec{
		OverridePath: helperExecutable(t),
		Args:         []string{"-test.run=^TestEnginekitHelperProcess$"},
		Env:          map[string]string{testHelperEnvKey: "echo"},
	})
	if err != nil {
		t.Fatalf("spawn echo: %v", err)
	}
	if _, err := io.WriteString(pEcho.Stdin(), "hello\n"); err != nil {
		t.Fatalf("write stdin: %v", err)
	}
	if err := pEcho.CloseStdin(); err != nil {
		t.Fatalf("close stdin: %v", err)
	}
	got, err := io.ReadAll(pEcho.Stdout())
	if err != nil {
		t.Fatalf("read stdout: %v", err)
	}
	if err := pEcho.Wait(); err != nil {
		t.Fatalf("echo wait: %v", err)
	}
	if strings.TrimSpace(string(got)) != "echo:hello" {
		t.Fatalf("echo stdout = %q, want echo:hello", string(got))
	}

	// 2. 验证长时间驻留进程 Terminate / Kill 及时退出不卡死。
	pSleep, err := SpawnDirectProcess(context.Background(), ProcessSpec{
		OverridePath: helperExecutable(t),
		Args:         []string{"-test.run=^TestEnginekitHelperProcess$"},
		Env:          map[string]string{testHelperEnvKey: "sleep"},
	})
	if err != nil {
		t.Fatalf("spawn sleep: %v", err)
	}
	br := bufio.NewReader(pSleep.Stdout())
	line, err := br.ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "ready" {
		t.Fatalf("sleep ready line = %q, err=%v", line, err)
	}
	start := time.Now()
	if err := pSleep.Terminate(100 * time.Millisecond); err != nil {
		t.Fatalf("Terminate failed: %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("Terminate took too long: %v", time.Since(start))
	}
}

func TestDirectProcessSpecRejections(t *testing.T) {
	if _, err := SpawnDirectProcess(context.Background(), ProcessSpec{
		OverridePath: helperExecutable(t),
		Args:         []string{TempDirArgPlaceholder},
	}); err == nil {
		t.Fatalf("expected error for ${PLUME_TEMP_DIR} without IsolatedTempDir")
	}
	if _, err := SpawnDirectProcess(context.Background(), ProcessSpec{
		OverridePath: helperExecutable(t),
		Env:          map[string]string{"LD_PRELOAD": "/tmp/x.so"},
	}); err == nil {
		t.Fatalf("expected error for forbidden LD_PRELOAD env")
	}
	if _, err := SpawnDirectProcess(context.Background(), ProcessSpec{
		OverridePath:     helperExecutable(t),
		IsolatedTempDir:  true,
		TempDirSeedFiles: []TempDirSeedFile{{Source: "~/.ssh/id_rsa", Target: "id_rsa"}},
	}); err == nil {
		t.Fatalf("expected protected ~/.ssh seed rejection")
	}
}

func TestResolveBinaryHintsVersionOrderAndOverride(t *testing.T) {
	root := t.TempDir()
	vOld := filepath.Join(root, "tools", "v0.9.9", "bin")
	vNew := filepath.Join(root, "tools", "v0.10.2", "bin")
	if err := os.MkdirAll(vOld, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(vNew, 0o755); err != nil {
		t.Fatal(err)
	}
	binName := "demo-cli"
	if runtime.GOOS == "windows" {
		binName = "demo-cli.exe"
	}
	oldBin := filepath.Join(vOld, binName)
	newBin := filepath.Join(vNew, binName)
	if err := os.WriteFile(oldBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newBin, []byte("#!/bin/sh\necho new\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	env := map[string]string{
		"PATH":           "",
		"SSH_CONNECTION": "1.2.3.4 22 5.6.7.8 22",
	}
	if runtime.GOOS == "windows" {
		env["USERPROFILE"] = root
	} else {
		env["HOME"] = root
	}
	res, err := ResolveBinary(context.Background(), ResolveBinarySpec{
		Binary: "demo-cli",
		SearchHints: []BinarySearchHint{
			{Root: SearchHintRootHome, Subpath: "tools", Glob: "v*/bin"},
		},
		Env: env,
	})
	if err != nil {
		t.Fatalf("ResolveBinary failed: %v", err)
	}
	if !res.Found || res.Path != newBin || res.Fingerprint == "" {
		t.Fatalf("expected v0.10.2 binary %q with fingerprint, got %+v", newBin, res)
	}
	if res.SSHEnvVar != "SSH_CONNECTION" {
		t.Fatalf("expected SSH_CONNECTION diagnostic key, got %q", res.SSHEnvVar)
	}

	// OverridePath 应保留原始软链/垫片路径不展开。
	if runtime.GOOS != "windows" {
		shim := filepath.Join(root, "demo-shim")
		if err := os.Symlink(oldBin, shim); err == nil {
			ov, err := ResolveBinary(context.Background(), ResolveBinarySpec{OverridePath: shim, Env: env})
			if err != nil || !ov.Found || ov.Path != shim {
				t.Fatalf("expected unexpanded shim path %q, got %+v err=%v", shim, ov, err)
			}
		}
	}
}

func TestAppendValidUTF8Tail(t *testing.T) {
	// “你好世界”每字 3 字节，共 12 字节；截断至 7 字节时应跳过残缺首字节保留完整“世界”（6 字节）。
	raw := []byte("你好世界")
	got := AppendValidUTF8Tail(nil, raw, 7)
	if string(got) != "世界" {
		t.Fatalf("AppendValidUTF8Tail = %q, want 世界", string(got))
	}
	if got := AppendValidUTF8Tail([]byte("ab"), []byte("cd"), 0); got != nil {
		t.Fatalf("maxBytes=0 should return nil, got %q", string(got))
	}
}
