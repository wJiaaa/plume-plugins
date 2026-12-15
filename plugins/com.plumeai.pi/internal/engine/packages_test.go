package engine

import (
	"context"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/host"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/protocol"
)

func TestValidatePackageSource(t *testing.T) {
	validCases := []string{
		"npm:@scope/pi-ext",
		"npm:pi-subagents@1.2.3",
		"git:github.com/org/pi-ext",
		"https://github.com/org/pi-ext.git",
		"ssh://git@github.com/org/pi-ext.git",
		"/Users/dev/pi-ext",
		"~/pi-extensions/demo",
		"./local-ext",
		`C:\Users\dev\pi-ext`,
	}
	for _, raw := range validCases {
		got, err := ValidatePackageSource("  " + raw + "  ")
		if err != nil {
			t.Fatalf("expected valid source %q, got error: %v", raw, err)
		}
		if got != raw {
			t.Fatalf("expected trimmed %q, got %q", raw, got)
		}
	}

	invalidCases := []struct {
		name string
		raw  string
	}{
		{"empty", "   "},
		{"flag_injection", "--approve"},
		{"whitespace", "npm:foo bar"},
		{"newline", "npm:foo\nbar"},
		{"nul", "npm:foo\x00bar"},
		{"shell_semicolon", "npm:foo;rm"},
		{"shell_pipe", "npm:foo|cat"},
		{"shell_dollar", "npm:foo$(id)"},
		{"shell_backtick", "npm:foo`id`"},
		{"empty_npm", "npm:"},
		{"empty_git", "git:"},
		{"empty_https", "https://"},
		{"unknown_scheme", "file:///etc/passwd"},
		{"bare_word", "some-pkg"},
		{"path_traversal", "/Users/dev/../../etc"},
		{"tilde_traversal", "~/../secret"},
		{"too_long", "npm:" + strings.Repeat("a", maxPkgSourceBytes+1)},
	}
	for _, tc := range invalidCases {
		if _, err := ValidatePackageSource(tc.raw); err == nil {
			t.Errorf("case %s (%q): expected validation error, got nil", tc.name, tc.raw)
		}
	}
}

func TestParsePiListOutput(t *testing.T) {
	sample := strings.Join([]string{
		"User packages:",
		"  /Applications/mux0.app/Contents/Resources/agent-hooks/pi-extension",
		"    /Applications/mux0.app/Contents/Resources/agent-hooks/pi-extension",
		"  npm:@acme/pi-review",
		"    /Users/dev/.pi/agent/node_modules/@acme/pi-review",
		"  npm:@acme/pi-review",
		"    /Users/dev/.pi/agent/node_modules/@acme/pi-review",
		"",
		"Project packages:",
		"  ./.pi/local-tools",
		"    /workspace/.pi/local-tools",
		"  None",
	}, "\r\n")

	pkgs := ParsePiListOutput(sample)
	want := []PiPackage{
		{
			Source:       "/Applications/mux0.app/Contents/Resources/agent-hooks/pi-extension",
			Scope:        "user",
			ResolvedPath: "/Applications/mux0.app/Contents/Resources/agent-hooks/pi-extension",
		},
		{
			Source:       "npm:@acme/pi-review",
			Scope:        "user",
			ResolvedPath: "/Users/dev/.pi/agent/node_modules/@acme/pi-review",
		},
		{
			Source:       "./.pi/local-tools",
			Scope:        "project",
			ResolvedPath: "/workspace/.pi/local-tools",
		},
	}
	if !reflect.DeepEqual(pkgs, want) {
		t.Fatalf("ParsePiListOutput mismatch:\ngot:  %+v\nwant: %+v", pkgs, want)
	}
}

func TestPackageDisplayLabel(t *testing.T) {
	cases := map[string]string{
		"npm:@acme/pi-review":                  "npm:@acme/pi-review",
		"git:github.com/a/b":                   "git:github.com/a/b",
		"https://example.com":                  "https://example.com",
		"/Users/dev/.vibe-island/pi-extension": ".vibe-island/pi-extension",
		"single":                               "single",
	}
	for in, want := range cases {
		if got := PackageDisplayLabel(in); got != want {
			t.Errorf("PackageDisplayLabel(%q) = %q, want %q", in, got, want)
		}
	}
}

type fakeExitCodeError struct {
	code int
}

func (e fakeExitCodeError) Error() string { return fmt.Sprintf("exit status %d", e.code) }
func (e fakeExitCodeError) ExitCode() int { return e.code }

type oneshotFakeProcess struct {
	pid      int
	stdinW   io.WriteCloser
	stdoutR  io.ReadCloser
	stderrR  io.ReadCloser
	exitDone chan struct{}
	exitErr  error
	once     sync.Once
}

var _ enginekit.Process = (*oneshotFakeProcess)(nil)

func newOneshotFakeProcess(pid int, stdout, stderr string, exitCode int) *oneshotFakeProcess {
	inR, inW := io.Pipe()
	_ = inR.Close()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	p := &oneshotFakeProcess{
		pid:      pid,
		stdinW:   inW,
		stdoutR:  outR,
		stderrR:  errR,
		exitDone: make(chan struct{}),
	}
	if exitCode != 0 {
		p.exitErr = fakeExitCodeError{code: exitCode}
	}
	go func() {
		if stdout != "" {
			_, _ = outW.Write([]byte(stdout))
		}
		_ = outW.Close()
		if stderr != "" {
			_, _ = errW.Write([]byte(stderr))
		}
		_ = errW.Close()
		p.once.Do(func() { close(p.exitDone) })
	}()
	return p
}

func (p *oneshotFakeProcess) Stdin() io.WriteCloser         { return p.stdinW }
func (p *oneshotFakeProcess) Stdout() io.ReadCloser         { return p.stdoutR }
func (p *oneshotFakeProcess) Stderr() io.ReadCloser         { return p.stderrR }
func (p *oneshotFakeProcess) PID() int                      { return p.pid }
func (p *oneshotFakeProcess) ResolvedCWD() string           { return "" }
func (p *oneshotFakeProcess) TempDir() string               { return "" }
func (p *oneshotFakeProcess) CloseStdin() error             { return p.stdinW.Close() }
func (p *oneshotFakeProcess) Wait() error                   { <-p.exitDone; return p.exitErr }
func (p *oneshotFakeProcess) Terminate(time.Duration) error { return p.Kill() }
func (p *oneshotFakeProcess) Kill() error {
	_ = p.stdoutR.Close()
	_ = p.stderrR.Close()
	p.once.Do(func() { close(p.exitDone) })
	return nil
}

func TestPackageServiceCommandsAndIsolatedNpmCache(t *testing.T) {
	var (
		mu    sync.Mutex
		specs []enginekit.ProcessSpec
		seq   int
	)
	spawnFn := func(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
		mu.Lock()
		seq++
		pid := 4000 + seq
		specs = append(specs, spec)
		mu.Unlock()
		if len(spec.Args) == 0 {
			return newOneshotFakeProcess(pid, "", "missing args", 1), nil
		}
		switch spec.Args[0] {
		case "list":
			return newOneshotFakeProcess(pid, "User packages:\n  npm:@acme/pi-ext\n    /home/.pi/agent/node_modules/@acme/pi-ext\n", "", 0), nil
		case "install":
			return newOneshotFakeProcess(pid, "Installed npm:@acme/pi-ext\n", "", 0), nil
		case "remove":
			return newOneshotFakeProcess(pid, "Removed npm:@acme/pi-ext\n", "", 0), nil
		case "update":
			return newOneshotFakeProcess(pid, "Updated extensions\n", "", 0), nil
		default:
			return newOneshotFakeProcess(pid, "", "unknown command", 2), nil
		}
	}

	svc := NewPackageService(PackageServiceOptions{
		Spawn: spawnFn,
		GetSettings: func(context.Context) (protocol.PluginSettings, error) {
			return protocol.DefaultPluginSettings(), nil
		},
	})

	ctx := context.Background()
	pkgs, err := svc.ListPackages(ctx)
	if err != nil {
		t.Fatalf("ListPackages: %v", err)
	}
	if len(pkgs) != 1 || pkgs[0].Source != "npm:@acme/pi-ext" || pkgs[0].Scope != "user" {
		t.Fatalf("unexpected packages: %+v", pkgs)
	}

	if msg, err := svc.InstallPackage(ctx, "npm:@acme/pi-ext"); err != nil || !strings.Contains(msg, "Installed") {
		t.Fatalf("InstallPackage failed: msg=%q err=%v", msg, err)
	}
	if msg, err := svc.RemovePackage(ctx, "npm:@acme/pi-ext"); err != nil || !strings.Contains(msg, "Removed") {
		t.Fatalf("RemovePackage failed: msg=%q err=%v", msg, err)
	}
	if msg, err := svc.UpdateExtensions(ctx); err != nil || !strings.Contains(msg, "Updated") {
		t.Fatalf("UpdateExtensions failed: msg=%q err=%v", msg, err)
	}

	mu.Lock()
	gotSpecs := append([]enginekit.ProcessSpec(nil), specs...)
	mu.Unlock()
	if len(gotSpecs) != 4 {
		t.Fatalf("expected 4 spawn specs, got %d", len(gotSpecs))
	}

	// list: 空 CWD（自动分配隔离空目录），不创建 NPM_CONFIG_CACHE 临时目录，携带 --no-approve。
	if !reflect.DeepEqual(gotSpecs[0].Args, []string{"list", "--no-approve"}) {
		t.Fatalf("list args mismatch: %v", gotSpecs[0].Args)
	}
	if gotSpecs[0].CWD != "" || gotSpecs[0].IsolatedTempDir || gotSpecs[0].TempDirEnvKey != "" {
		t.Fatalf("list spec mismatch: cwd=%q isoTemp=%v envKey=%q", gotSpecs[0].CWD, gotSpecs[0].IsolatedTempDir, gotSpecs[0].TempDirEnvKey)
	}
	if len(gotSpecs[0].SearchHints) == 0 {
		t.Fatal("list spec must carry PiBinarySearchHints")
	}

	// install/remove/update: 挂载独立隔离临时目录作为 NPM_CONFIG_CACHE，携带 --no-approve。
	wantArgs := [][]string{
		{"install", "npm:@acme/pi-ext", "--no-approve"},
		{"remove", "npm:@acme/pi-ext", "--no-approve"},
		{"update", "--extensions", "--no-approve"},
	}
	for i, wa := range wantArgs {
		s := gotSpecs[i+1]
		if !reflect.DeepEqual(s.Args, wa) {
			t.Fatalf("cmd %d args=%v, want %v", i+1, s.Args, wa)
		}
		if !s.IsolatedTempDir || s.TempDirEnvKey != "NPM_CONFIG_CACHE" {
			t.Fatalf("cmd %d isolated npm cache mismatch: isoTemp=%v envKey=%q", i+1, s.IsolatedTempDir, s.TempDirEnvKey)
		}
	}
}

func TestPackageServicePropagatesNonZeroExitError(t *testing.T) {
	svc := NewPackageService(PackageServiceOptions{
		Spawn: func(context.Context, enginekit.ProcessSpec) (enginekit.Process, error) {
			return newOneshotFakeProcess(4100, "", "network timeout while fetching npm package\n", 1), nil
		},
	})

	if _, err := svc.InstallPackage(context.Background(), "npm:@acme/broken"); err == nil || !strings.Contains(err.Error(), "network timeout") {
		t.Fatalf("expected stderr error propagation, got %v", err)
	}
	if _, err := svc.InstallPackage(context.Background(), "--bad-flag"); err == nil {
		t.Fatal("expected validation failure before spawning")
	}
}

func TestDiscoveryUsesDirectProcessWithNoToolsAndSearchHints(t *testing.T) {
	var (
		mu    sync.Mutex
		specs []enginekit.ProcessSpec
	)
	rt := newFakePiRuntime()
	recordingSpawn := func(ctx context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
		mu.Lock()
		specs = append(specs, spec)
		mu.Unlock()
		return rt.Spawn(ctx, spec)
	}
	pool := host.New(host.Options{
		Spawn:              recordingSpawn,
		BridgeDir:          t.TempDir(),
		DisableIdleTimeout: true,
	})
	defer pool.Dispose()
	disc := NewDiscoveryService(DiscoveryOptions{
		ResolveBinary: rt.ResolveBinary,
		Spawn:         recordingSpawn,
		Pool:          pool,
	})

	res, err := disc.ListModels(context.Background(), true)
	if err != nil || len(res.Models) == 0 {
		t.Fatalf("ListModels failed: res=%+v err=%v", res, err)
	}
	_ = disc.ListCommandsForCWD(context.Background(), t.TempDir())

	mu.Lock()
	defer mu.Unlock()
	var sawDiscoveryRPC bool
	for _, spec := range specs {
		if len(spec.SearchHints) == 0 {
			t.Fatalf("spawn spec missing PiBinarySearchHints: %+v", spec)
		}
		if len(spec.Args) > 0 && spec.Args[0] == "--version" {
			continue
		}
		sawDiscoveryRPC = true
		if !strings.Contains(strings.Join(spec.Args, " "), "--no-tools") {
			t.Fatalf("pi discovery RPC must include --no-tools: %v", spec.Args)
		}
	}
	if !sawDiscoveryRPC {
		t.Fatal("expected at least one discovery RPC spawn")
	}
}
