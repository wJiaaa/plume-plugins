package engine

import (
	"context"
	"encoding/base64"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/host"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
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

type fakePkgStdio struct {
	mu       sync.Mutex
	nextID   int
	requests []pluginsdk.ProcessSpawnRequest
	handlers map[string]func(pluginapi.ProcessStdioEvent)
	respond  func(req pluginsdk.ProcessSpawnRequest) (stdout, stderr string, exitCode int)
}

func newFakePkgStdio(respond func(req pluginsdk.ProcessSpawnRequest) (string, string, int)) *fakePkgStdio {
	return &fakePkgStdio{
		handlers: make(map[string]func(pluginapi.ProcessStdioEvent)),
		respond:  respond,
	}
}

func (f *fakePkgStdio) Resolve(context.Context, pluginsdk.ProcessResolveRequest) (enginekit.ResolveResult, error) {
	return enginekit.ResolveResult{Found: true, Path: "/usr/local/bin/pi"}, nil
}

func (f *fakePkgStdio) Spawn(_ context.Context, req pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
	f.mu.Lock()
	f.nextID++
	pid := fmt.Sprintf("pkg-proc-%d", f.nextID)
	f.requests = append(f.requests, req)
	f.mu.Unlock()
	return pluginsdk.ProcessSpawnResult{ProcID: pid, PID: 4000 + f.nextID}, nil
}

func (f *fakePkgStdio) Write(context.Context, string, []byte) (pluginsdk.ProcessWriteResult, error) {
	return pluginsdk.ProcessWriteResult{}, nil
}
func (f *fakePkgStdio) CloseStdin(context.Context, string) error { return nil }
func (f *fakePkgStdio) Kill(context.Context, string, bool) (pluginsdk.ProcessKillResult, error) {
	return pluginsdk.ProcessKillResult{OK: true, Exited: true}, nil
}

func (f *fakePkgStdio) OnEvent(procID string, fn func(pluginapi.ProcessStdioEvent)) func() {
	f.mu.Lock()
	f.handlers[procID] = fn
	idx := len(f.requests) - 1
	req := f.requests[idx]
	f.mu.Unlock()

	go func() {
		out, errOut, code := f.respond(req)
		if out != "" {
			fn(pluginapi.ProcessStdioEvent{
				ProcID:     procID,
				Kind:       "stdout",
				DataBase64: base64.StdEncoding.EncodeToString([]byte(out)),
			})
		}
		if errOut != "" {
			fn(pluginapi.ProcessStdioEvent{
				ProcID:     procID,
				Kind:       "stderr",
				DataBase64: base64.StdEncoding.EncodeToString([]byte(errOut)),
			})
		}
		fn(pluginapi.ProcessStdioEvent{ProcID: procID, Kind: "exit", ExitCode: code})
	}()

	return func() {
		f.mu.Lock()
		delete(f.handlers, procID)
		f.mu.Unlock()
	}
}

func TestPackageServiceCommandsAndSandboxPolicies(t *testing.T) {
	fake := newFakePkgStdio(func(req pluginsdk.ProcessSpawnRequest) (string, string, int) {
		if len(req.Args) == 0 {
			return "", "missing args", 1
		}
		switch req.Args[0] {
		case "list":
			return "User packages:\n  npm:@acme/pi-ext\n    /home/.pi/agent/node_modules/@acme/pi-ext\n", "", 0
		case "install":
			return "Installed npm:@acme/pi-ext\n", "", 0
		case "remove":
			return "Removed npm:@acme/pi-ext\n", "", 0
		case "update":
			return "Updated extensions\n", "", 0
		default:
			return "", "unknown command", 2
		}
	})
	svc := NewPackageService(PackageServiceOptions{
		ProcessStdio: fake,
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

	fake.mu.Lock()
	reqs := append([]pluginsdk.ProcessSpawnRequest(nil), fake.requests...)
	fake.mu.Unlock()
	if len(reqs) != 4 {
		t.Fatalf("expected 4 spawn requests, got %d", len(reqs))
	}

	// list: workspace-write + isolated-empty + ~/.pi/agent（兼容 Pi settings.json.lock），无 TempDir，带 --no-approve
	if !reflect.DeepEqual(reqs[0].Args, []string{"list", "--no-approve"}) {
		t.Fatalf("list args mismatch: %v", reqs[0].Args)
	}
	if reqs[0].SandboxMode != "workspace-write" || reqs[0].CWDMode != "isolated-empty" || reqs[0].TempDir {
		t.Fatalf("list sandbox mismatch: mode=%q cwdMode=%q tempDir=%v", reqs[0].SandboxMode, reqs[0].CWDMode, reqs[0].TempDir)
	}
	if !reflect.DeepEqual(reqs[0].AllowWriteDirs, []string{host.PiAgentAllowWriteDir}) {
		t.Fatalf("list allowWriteDirs=%v, want [%s]", reqs[0].AllowWriteDirs, host.PiAgentAllowWriteDir)
	}

	// install/remove/update: workspace-write + ~/.pi/agent + TempDir(NPM_CONFIG_CACHE) + --no-approve
	wantArgs := [][]string{
		{"install", "npm:@acme/pi-ext", "--no-approve"},
		{"remove", "npm:@acme/pi-ext", "--no-approve"},
		{"update", "--extensions", "--no-approve"},
	}
	for i, wa := range wantArgs {
		r := reqs[i+1]
		if !reflect.DeepEqual(r.Args, wa) {
			t.Fatalf("cmd %d args=%v, want %v", i+1, r.Args, wa)
		}
		if r.SandboxMode != "workspace-write" || !r.TempDir || r.TempDirEnvKey != "NPM_CONFIG_CACHE" {
			t.Fatalf("cmd %d sandbox mismatch: mode=%q tempDir=%v envKey=%q", i+1, r.SandboxMode, r.TempDir, r.TempDirEnvKey)
		}
		if !reflect.DeepEqual(r.AllowWriteDirs, []string{host.PiAgentAllowWriteDir}) {
			t.Fatalf("cmd %d allowWriteDirs=%v, want [%s]", i+1, r.AllowWriteDirs, host.PiAgentAllowWriteDir)
		}
	}
}

func TestPackageServicePropagatesNonZeroExitError(t *testing.T) {
	fake := newFakePkgStdio(func(pluginsdk.ProcessSpawnRequest) (string, string, int) {
		return "", "network timeout while fetching npm package\n", 1
	})
	svc := NewPackageService(PackageServiceOptions{ProcessStdio: fake})

	if _, err := svc.InstallPackage(context.Background(), "npm:@acme/broken"); err == nil || !strings.Contains(err.Error(), "network timeout") {
		t.Fatalf("expected stderr error propagation, got %v", err)
	}
	if _, err := svc.InstallPackage(context.Background(), "--bad-flag"); err == nil {
		t.Fatal("expected validation failure before spawning")
	}
}

func TestDiscoveryAllowsPiAgentLockDirInSandbox(t *testing.T) {
	var (
		mu       sync.Mutex
		requests []pluginsdk.ProcessSpawnRequest
	)
	stdio := newFakePiStdio()
	wrapped := &recordingProcessStdio{
		inner: stdio,
		onSpawn: func(req pluginsdk.ProcessSpawnRequest) {
			mu.Lock()
			requests = append(requests, req)
			mu.Unlock()
		},
	}
	pool := host.New(host.Options{
		ProcessStdio:       wrapped,
		DisableIdleTimeout: true,
	})
	defer pool.Dispose()
	disc := NewDiscoveryService(DiscoveryOptions{
		ProcessStdio: wrapped,
		Pool:         pool,
	})

	res, err := disc.ListModels(context.Background(), true)
	if err != nil || len(res.Models) == 0 {
		t.Fatalf("ListModels failed: res=%+v err=%v", res, err)
	}
	_ = disc.ListCommandsForCWD(context.Background(), t.TempDir())

	mu.Lock()
	defer mu.Unlock()
	var sawDiscoveryRPC bool
	for _, req := range requests {
		if len(req.Args) > 0 && req.Args[0] == "--version" {
			continue
		}
		sawDiscoveryRPC = true
		if req.SandboxMode == "read-only" {
			t.Fatalf("pi discovery RPC must not use read-only sandbox (blocks settings.json.lock): %+v", req)
		}
		if !reflect.DeepEqual(req.AllowWriteDirs, []string{host.PiAgentAllowWriteDir}) {
			t.Fatalf("pi discovery RPC allowWriteDirs=%v, want [%s]", req.AllowWriteDirs, host.PiAgentAllowWriteDir)
		}
	}
	if !sawDiscoveryRPC {
		t.Fatal("expected at least one discovery RPC spawn")
	}
}

type recordingProcessStdio struct {
	inner   protocol.ProcessStdio
	onSpawn func(pluginsdk.ProcessSpawnRequest)
}

func (r *recordingProcessStdio) Resolve(ctx context.Context, req pluginsdk.ProcessResolveRequest) (enginekit.ResolveResult, error) {
	return r.inner.Resolve(ctx, req)
}
func (r *recordingProcessStdio) Spawn(ctx context.Context, req pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
	if r.onSpawn != nil {
		r.onSpawn(req)
	}
	return r.inner.Spawn(ctx, req)
}
func (r *recordingProcessStdio) Write(ctx context.Context, procID string, data []byte) (pluginsdk.ProcessWriteResult, error) {
	return r.inner.Write(ctx, procID, data)
}
func (r *recordingProcessStdio) CloseStdin(ctx context.Context, procID string) error {
	return r.inner.CloseStdin(ctx, procID)
}
func (r *recordingProcessStdio) Kill(ctx context.Context, procID string, force bool) (pluginsdk.ProcessKillResult, error) {
	return r.inner.Kill(ctx, procID, force)
}
func (r *recordingProcessStdio) OnEvent(procID string, fn func(pluginapi.ProcessStdioEvent)) func() {
	return r.inner.OnEvent(procID, fn)
}
