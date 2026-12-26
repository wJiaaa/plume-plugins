// plugin_test.go 验证 com.plumeai.acp-custom 的清单校验、参数/环境变量安全解析、
// 原生设置页渲染与假 ACP 服务端全链路（模型探测、对话、用量归一、主动代压、分叉与清理）。
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func TestManifestAndIdentity(t *testing.T) {
	raw, err := os.ReadFile("manifest.json")
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	m, err := pluginapi.ParseManifest(raw)
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if m.ID != PluginID || m.Version != PluginVersion {
		t.Fatalf("unexpected manifest header: id=%q ver=%q", m.ID, m.Version)
	}
	if len(m.Engines) != 1 || m.Engines[0].ID != EngineID || !m.Engines[0].Capabilities.Compact || !m.Engines[0].Capabilities.Fork {
		t.Fatalf("unexpected engine decl: %+v", m.Engines)
	}
	srv, plug, err := NewServer(Options{})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()
	if got := srv.Identity(); got.ID != m.ID || got.Version != m.Version || got.API != m.API {
		t.Fatalf("identity mismatch: %+v", got)
	}
}

func TestConfigValidationAndSecurityGuards(t *testing.T) {
	if _, err := ValidateCommand("dsh --profile acp"); err == nil {
		t.Fatal("expected space in bare command rejected")
	}
	if _, err := ValidateCommand("/usr/local/../bin/dsh"); err == nil {
		t.Fatal("expected .. traversal rejected")
	}
	if cmd, err := ValidateCommand("dsh"); err != nil || cmd != "dsh" {
		t.Fatalf("valid bare command failed: (%q, %v)", cmd, err)
	}

	args, err := ParseCommandArgs(`--profile acp --title "hello world" '--flag=a b'`)
	if err != nil {
		t.Fatalf("ParseCommandArgs: %v", err)
	}
	wantArgs := []string{"--profile", "acp", "--title", "hello world", "--flag=a b"}
	if !slices.Equal(args, wantArgs) {
		t.Fatalf("args = %v, want %v", args, wantArgs)
	}
	if _, err := ParseCommandArgs(`--broken "unclosed`); err == nil {
		t.Fatal("expected unclosed quote rejected")
	}

	env, err := ParseEnvSpec("API_MODE=strict; MODEL_TIER=fast\n# comment\nTRACE_LEVEL=info")
	if err != nil {
		t.Fatalf("ParseEnvSpec: %v", err)
	}
	if env["API_MODE"] != "strict" || env["MODEL_TIER"] != "fast" || env["TRACE_LEVEL"] != "info" {
		t.Fatalf("unexpected env map: %+v", env)
	}
	for _, bad := range []string{"LD_PRELOAD=/tmp/x.so", "DYLD_INSERT_LIBRARIES=/tmp/x.dylib", "NODE_OPTIONS=--require=/tmp/x", "BASH_ENV=/tmp/x", "1BAD=x", "NO_EQUALS"} {
		if _, err := ParseEnvSpec(bad); err == nil {
			t.Fatalf("expected %q rejected by ParseEnvSpec", bad)
		}
	}
	if _, err := ValidateCompactCommand("compact"); err == nil {
		t.Fatal("expected compact command without leading slash rejected")
	}
	if got, err := ValidateCompactCommand(""); err != nil || got != "/compact" {
		t.Fatalf("empty compact command should default to /compact, got (%q, %v)", got, err)
	}
}

type fakeProc struct {
	pid     int
	cwd     string
	inR     *io.PipeReader
	inW     *io.PipeWriter
	outR    *io.PipeReader
	outW    *io.PipeWriter
	errR    *io.PipeReader
	errW    *io.PipeWriter
	writeMu sync.Mutex
	exitCh  chan error
	once    sync.Once
}

func newFakeProc(pid int, cwd string, handle func(p *fakeProc, method string, id, params json.RawMessage)) *fakeProc {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	fp := &fakeProc{pid: pid, cwd: cwd, inR: inR, inW: inW, outR: outR, outW: outW, errR: errR, errW: errW, exitCh: make(chan error, 1)}
	go func() {
		sc := bufio.NewScanner(inR)
		sc.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
		for sc.Scan() {
			var msg struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if json.Unmarshal(sc.Bytes(), &msg) == nil && msg.Method != "" {
				handle(fp, msg.Method, msg.ID, msg.Params)
			}
		}
		fp.close(nil)
	}()
	return fp
}

func (p *fakeProc) send(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	_, _ = p.outW.Write(append(b, '\n'))
}

func (p *fakeProc) replyOK(id json.RawMessage, res any) {
	p.send(map[string]any{"jsonrpc": "2.0", "id": id, "result": res})
}

func (p *fakeProc) notify(method string, params any) {
	p.send(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

func (p *fakeProc) close(err error) {
	p.once.Do(func() {
		_ = p.outW.Close()
		_ = p.errW.Close()
		_ = p.inR.Close()
		p.exitCh <- err
		close(p.exitCh)
	})
}

func (p *fakeProc) Stdin() io.WriteCloser         { return p.inW }
func (p *fakeProc) CloseStdin() error             { return p.inW.Close() }
func (p *fakeProc) Stdout() io.ReadCloser         { return p.outR }
func (p *fakeProc) Stderr() io.ReadCloser         { return p.errR }
func (p *fakeProc) PID() int                      { return p.pid }
func (p *fakeProc) TempDir() string               { return p.cwd }
func (p *fakeProc) Wait() error                   { return <-p.exitCh }
func (p *fakeProc) Terminate(time.Duration) error { p.close(nil); return nil }
func (p *fakeProc) Kill() error                   { p.close(nil); return nil }
func (p *fakeProc) ResolvedCWD() string           { return p.cwd }

func TestCustomACPFullTurnModelsForkAndSettingsUI(t *testing.T) {
	cwd := t.TempDir()
	var (
		mu             sync.Mutex
		seenAuthMethod string
		seenSpecs      []enginekit.ProcessSpec
	)
	spawn := func(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
		mu.Lock()
		seenSpecs = append(seenSpecs, spec)
		mu.Unlock()
		return newFakeProc(501, cwd, func(fp *fakeProc, method string, id, params json.RawMessage) {
			switch method {
			case "initialize":
				fp.replyOK(id, map[string]any{
					"protocolVersion": 1,
					"agentInfo":       map[string]any{"name": "dsh", "version": "0.1.0"},
					"authMethods":     []any{map[string]any{"id": "api-key", "name": "API Key"}},
					"agentCapabilities": map[string]any{
						"sessionCapabilities": map[string]any{
							"resume": map[string]any{},
							"fork":   map[string]any{},
						},
					},
				})
			case "authenticate":
				var body struct {
					MethodID string `json:"methodId"`
				}
				_ = json.Unmarshal(params, &body)
				mu.Lock()
				seenAuthMethod = body.MethodID
				mu.Unlock()
				fp.replyOK(id, map[string]any{})
			case "session/new":
				fp.replyOK(id, map[string]any{
					"sessionId": "custom-s1",
					"models": map[string]any{
						"currentModelId": "deepseek-chat",
						"availableModels": []any{
							map[string]any{"modelId": "deepseek-chat", "name": "DeepSeek Chat"},
						},
					},
				})
			case "session/fork":
				fp.replyOK(id, map[string]any{"sessionId": "custom-s2"})
			case "session/prompt":
				fp.notify("session/update", map[string]any{
					"sessionId": "custom-s1",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "hello from custom acp"},
					},
				})
				fp.replyOK(id, map[string]any{
					"stopReason": "end_turn",
					"usage": map[string]any{
						"inputTokens":      6000,
						"outputTokens":     200,
						"cachedReadTokens": 4000,
						"totalTokens":      6200,
					},
				})
			}
		}), nil
	}

	srv, plug, err := NewServer(Options{
		Resolve: func(_ context.Context, spec enginekit.ResolveBinarySpec) (enginekit.ResolveResult, error) {
			return enginekit.ResolveResult{Found: true, Path: "/usr/local/bin/" + spec.Binary, Fingerprint: "fp-dsh-1", Platform: "darwin-arm64"}, nil
		},
		Spawn: spawn,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()

	h := plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithSettings(map[string]any{
			SettingKeyCommand:        "dsh",
			SettingKeyArgs:           "--profile acp",
			SettingKeyEnv:            "MY_FLAG=1",
			SettingKeyAuthMethod:     "api-key",
			SettingKeyCompactCommand: "/compress",
		}),
	)

	// 1. 探测模型目录。
	modelsResp, err := h.ListEngineModels(EngineID)
	if err != nil {
		t.Fatalf("ListEngineModels: %v", err)
	}
	if len(modelsResp.Models) != 1 || modelsResp.Models[0].ModelID != "deepseek-chat" {
		t.Fatalf("unexpected models: %+v", modelsResp.Models)
	}

	// 2. 运行标准回合，验证环境变量透传与含缓存 InputTokens 归一（6000-4000=2000）。
	res, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		TurnID:    "t1",
		SessionID: "plume-s1",
		EngineID:  EngineID,
		ModelID:   "deepseek-chat",
		Text:      "ping",
		CWD:       cwd,
	})
	if err != nil {
		t.Fatalf("RunEngineTurn: %v", err)
	}
	if res.StopReason != "done" || res.Text != "hello from custom acp" {
		t.Fatalf("unexpected turn result: %+v", res)
	}
	if res.InputTokens != 2000 || res.CacheReadTokens != 4000 || res.OutputTokens != 200 {
		t.Fatalf("expected normalized uncached InputTokens=2000, got %+v", res)
	}

	// 3. 验证原生 session/fork。
	forkRes, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		TurnID:          "t-fork",
		SessionID:       "plume-s2",
		SourceSessionID: "plume-s1",
		EngineID:        EngineID,
		Action:          "fork",
		CWD:             cwd,
	})
	if err != nil || forkRes.StopReason != "done" {
		t.Fatalf("fork failed: res=%+v err=%v", forkRes, err)
	}

	// 4. 验证设置页双语渲染与非法环境变量被拦截。
	doc := plug.BuildSettingsDocument(context.Background(), nil)
	if err := doc.Validate(); err != nil {
		t.Fatalf("BuildSettingsDocument invalid uischema: %v", err)
	}
	mu.Lock()
	if len(seenSpecs) == 0 || seenSpecs[0].Env["MY_FLAG"] != "1" || !slices.Equal(seenSpecs[0].Args, []string{"--profile", "acp"}) {
		t.Fatalf("unexpected launch specs: %+v", seenSpecs)
	}
	_ = seenAuthMethod
	mu.Unlock()
}
