package antigravity

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func TestVerificationURLAndAuthHelpers(t *testing.T) {
	validJSON := `{"validation_url": "https://accounts.google.com/signin/continue?sarp=1\u0026scc=1\u0026plt=TOKEN123\u0026continue=https%3A%2F%2Fdevelopers.google.com%2Fgemini-code-assist%2Fauth%2Fauth_success_gemini"}`
	got := ExtractVerifiedGoogleChallengeURL(validJSON)
	if !strings.HasPrefix(got, "https://accounts.google.com/signin/continue?") || !strings.Contains(got, "plt=TOKEN123") {
		t.Fatalf("expected verified Google URL, got %q", got)
	}

	evilCases := []string{
		`{"validation_url": "https://evil.example.com/signin/continue?plt=abc&continue=https%3A%2F%2Fdevelopers.google.com%2Fgemini-code-assist%2Fauth%2Fauth_success_gemini"}`,
		`{"validation_url": "https://accounts.google.com/signin/continue?plt=abc&extra=1&continue=https%3A%2F%2Fdevelopers.google.com%2Fgemini-code-assist%2Fauth%2Fauth_success_gemini"}`,
		`{"validation_url": "https://accounts.google.com/signin/continue?plt=abc&continue=https://phish.example"}`,
	}
	for _, tc := range evilCases {
		if u := ExtractVerifiedGoogleChallengeURL(tc); u != "" {
			t.Fatalf("expected empty for evil URL %s, got %q", tc, u)
		}
	}

	redacted := RedactVerificationTokens(validJSON)
	if strings.Contains(redacted, "TOKEN123") {
		t.Fatalf("token leaked after redaction: %s", redacted)
	}
	if !IsUnauthorizedError("HTTP 401 UNAUTHENTICATED: please login") {
		t.Fatal("expected 401 to be recognized as unauthorized")
	}
	if g := BuildAuthGuidance("SSH_CONNECTION"); !strings.Contains(g, "SSH_CONNECTION") || !strings.Contains(g, AgyLoginCommand) {
		t.Fatalf("unexpected SSH auth guidance: %s", g)
	}
}

func TestDialectNormalizationSlashAndElicitation(t *testing.T) {
	spec := BuildLaunchSpec(LaunchOptions{ExtraArgs: []string{"--yolo", "--approval-mode", "auto_edit", "--custom"}})
	if spec.Env["AGY_CLI_DISABLE_AUTO_UPDATE"] != "true" {
		t.Fatalf("expected AGY_CLI_DISABLE_AUTO_UPDATE=true, got %v", spec.Env)
	}
	for _, a := range spec.Args {
		if strings.Contains(a, "yolo") || strings.Contains(a, "auto_edit") {
			t.Fatalf("dangerous arg not stripped: %v", spec.Args)
		}
	}
	if v := ParseVersionOutput("agy CLI v1.6.2-beta.1"); v != "1.6.2-beta.1" {
		t.Fatalf("unexpected parsed version: %q", v)
	}
	if cmp, err := CompareSemver("1.5.5", "1.5.4"); err != nil || cmp <= 0 {
		t.Fatalf("semver compare failed: cmp=%d err=%v", cmp, err)
	}

	// DefuseSlashMentions 拆弹 /logout 与 /plan，同时放过路径 /usr/local/bin。
	defused := DefuseSlashMentions("/logout\n/plan fix\n/usr/local/bin/go", []acpkit.SlashCommand{{Name: "plan"}})
	if !strings.Contains(defused, "\u200B/logout") || !strings.Contains(defused, "\u200B/plan fix") || strings.Contains(defused, "\u200B/usr/") {
		t.Fatalf("unexpected defuse result: %q", defused)
	}

	// FilterSlashCommands 隐藏 /logout。
	filtered := FilterSlashCommands([]acpkit.SlashCommand{{Name: "plan"}, {Name: "/logout"}, {Name: "compact"}})
	if len(filtered) != 2 {
		t.Fatalf("expected 2 commands after filtering logout, got %+v", filtered)
	}

	// NormalizeToolInput：带 Replacement 时 Target->old_string；无 Replacement 时保留 Target；解包 shell。
	withRep := NormalizeToolInput(map[string]any{"Path": "/a.go", "Target": "old", "Replacement": "new"})
	if withRep["path"] != "/a.go" || withRep["old_string"] != "old" || withRep["new_string"] != "new" {
		t.Fatalf("unexpected edit normalization: %#v", withRep)
	}
	if _, hasOldKey := withRep["Path"]; hasOldKey {
		t.Fatalf("Path key must not remain: %#v", withRep)
	}
	noRep := NormalizeToolInput(map[string]any{"Target": "keep-me", "CommandLine": "/bin/zsh -lc 'echo hi'"})
	if noRep["Target"] != "keep-me" || noRep["command"] != "echo hi" {
		t.Fatalf("unexpected no-replacement normalization: %#v", noRep)
	}

	// Elicitation q1 + q1_other 自定义填写省略 q1。
	qs := acpkit.ParseElicitationQuestions(acpkit.ElicitationRequest{
		RequestedSchema: map[string]any{
			"properties": map[string]any{
				"q1":       map[string]any{"title": "选择框架", "enum": []any{"A", "B"}},
				"q1_other": map[string]any{"type": "string"},
			},
		},
	})
	if len(qs) != 1 || qs[0].OtherKey != "q1_other" {
		t.Fatalf("expected 1 folded question with q1_other, got %+v", qs)
	}
	content := acpkit.BuildElicitationContent(qs, map[string]acpkit.ElicitationAnswer{"q1": {Custom: "自定义框架"}})
	if content["q1_other"] != "自定义框架" {
		t.Fatalf("expected q1_other set, got %#v", content)
	}
	if _, hasQ1 := content["q1"]; hasQ1 {
		t.Fatalf("q1 must be omitted when q1_other is filled: %#v", content)
	}

	if got := CleanSessionTitle("<think>hmm</think>\n标题：「沙箱隔离标题。」"); got != "沙箱隔离标题" {
		t.Fatalf("unexpected cleaned title: %q", got)
	}
}

func TestSubagentTrackerCoalesceAndRelayedTools(t *testing.T) {
	startedCh := make(chan string, 1)
	deltaCh := make(chan string, 4)
	doneCh := make(chan string, 1)

	tracker := acpkit.NewSubagentTranslator(EngineID, 10*time.Millisecond, acpkit.SubagentEmitter{
		OnStart: func(id, name string, _ map[string]any) { startedCh <- id + ":" + name },
		OnDelta: func(id, delta string) { deltaCh <- delta },
		OnDone:  func(id, name, out string, _ bool) { doneCh <- id + "|" + out },
	})
	defer tracker.Dispose()

	act, ok := BuildRelayedToolActivity(map[string]any{
		"toolCallId": "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee:call-1",
		"toolName":   "read_file",
		"status":     "completed",
		"locations":  []any{map[string]any{"path": "child.txt"}},
	})
	if !ok {
		t.Fatal("expected BuildRelayedToolActivity matched")
	}
	tracker.HandleActivity(act)
	select {
	case s := <-startedCh:
		if s != "subagent-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee:subagent" {
			t.Fatalf("unexpected start: %s", s)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for subagent start")
	}

	select {
	case d := <-deltaCh:
		if !strings.Contains(d, "child.txt") {
			t.Fatalf("unexpected delta: %q", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for coalesced delta")
	}

	rawChild, _ := json.Marshal(map[string]any{
		"childSessionId": "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
		"status":         "completed",
		"summary":        "已完成",
	})
	childAct, ok := DefaultDialect.ParseChildUpdate("antigravity/session/child_update", rawChild)
	if !ok {
		t.Fatal("expected ParseChildUpdate matched")
	}
	tracker.HandleActivity(childAct)
	select {
	case done := <-doneCh:
		if !strings.Contains(done, "child.txt") || !strings.Contains(done, "已完成") {
			t.Fatalf("unexpected done payload: %q", done)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for subagent done")
	}
}

type memStore struct {
	mu sync.Mutex
	m  map[string]json.RawMessage
}

func (s *memStore) Get(_ context.Context, key string) (json.RawMessage, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[key]
	return v, ok, nil
}

func (s *memStore) Set(_ context.Context, key string, val any) error {
	b, err := json.Marshal(val)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.m[key] = b
	s.mu.Unlock()
	return nil
}

type mockDiscoveryBridge struct {
	mu        sync.Mutex
	seq       int
	listeners map[string]func(pluginapi.ProcessStdioEvent)
	bufs      map[string]*bytes.Buffer
	procKind  map[string]string
	killed    map[string]bool
	spawns    int
}

func newMockDiscoveryBridge() *mockDiscoveryBridge {
	return &mockDiscoveryBridge{
		listeners: make(map[string]func(pluginapi.ProcessStdioEvent)),
		bufs:      make(map[string]*bytes.Buffer),
		procKind:  make(map[string]string),
		killed:    make(map[string]bool),
	}
}

func (b *mockDiscoveryBridge) Resolve(_ context.Context, _ pluginsdk.ProcessResolveRequest) (enginekit.ResolveResult, error) {
	return enginekit.ResolveResult{Found: true, Path: "/bin/agy", Fingerprint: "fp-agy-1", Platform: "darwin"}, nil
}

func (b *mockDiscoveryBridge) Spawn(_ context.Context, req pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
	b.mu.Lock()
	b.seq++
	b.spawns++
	id := fmt.Sprintf("p-%d", b.seq)
	b.bufs[id] = &bytes.Buffer{}
	if len(req.Args) == 1 && req.Args[0] == "--version" {
		b.procKind[id] = "version"
	} else {
		b.procKind[id] = "acp"
	}
	b.mu.Unlock()
	return pluginsdk.ProcessSpawnResult{ProcID: id, PID: b.seq, ResolvedCWD: "/tmp/empty"}, nil
}

func (b *mockDiscoveryBridge) Write(_ context.Context, procID string, data []byte) (pluginsdk.ProcessWriteResult, error) {
	b.mu.Lock()
	buf := b.bufs[procID]
	buf.Write(data)
	var lines [][]byte
	for {
		idx := bytes.IndexByte(buf.Bytes(), '\n')
		if idx < 0 {
			break
		}
		lines = append(lines, append([]byte(nil), buf.Bytes()[:idx]...))
		buf.Next(idx + 1)
	}
	fn := b.listeners[procID]
	b.mu.Unlock()

	emit := func(v any) {
		raw, _ := json.Marshal(v)
		raw = append(raw, '\n')
		if fn != nil {
			fn(pluginapi.ProcessStdioEvent{ProcID: procID, Kind: "stdout", DataBase64: base64.StdEncoding.EncodeToString(raw)})
		}
	}

	for _, line := range lines {
		var req map[string]any
		if json.Unmarshal(line, &req) != nil {
			continue
		}
		id := req["id"]
		switch req["method"] {
		case "initialize":
			go emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"protocolVersion": 1}})
		case "session/new":
			go func(rid any) {
				emit(map[string]any{
					"jsonrpc": "2.0",
					"id":      rid,
					"result": map[string]any{
						"sessionId": "disc-1",
						"models": map[string]any{
							"currentModelId": "gemini-2.5-pro",
							"availableModels": []any{
								map[string]any{"modelId": "gemini-2.5-pro", "name": "Gemini 2.5 Pro"},
								map[string]any{"modelId": "gemini-2.5-pro-high", "name": "Gemini 2.5 Pro (High)"},
							},
						},
						"configOptions": []any{
							map[string]any{
								"id": "model", "category": "model", "currentValue": "gemini-2.5-pro",
								"options": []any{
									map[string]any{"value": "gemini-2.5-pro", "name": "Gemini 2.5 Pro"},
									map[string]any{"value": "claude-sonnet", "name": "Claude Sonnet"},
								},
							},
							map[string]any{
								"id": "thought_level", "category": "thought_level", "currentValue": "medium",
								"options": []any{
									map[string]any{"value": "low"},
									map[string]any{"value": "medium"},
									map[string]any{"value": "high"},
								},
							},
						},
					},
				})
				emit(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": "disc-1",
						"update":    map[string]any{"sessionUpdate": "usage_update", "used": 100, "size": 1000000},
					},
				})
				emit(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": "disc-1",
						"update": map[string]any{
							"sessionUpdate": "available_commands_update",
							"availableCommands": []any{
								map[string]any{"name": "plan", "description": "Plan mode"},
								map[string]any{"name": "logout", "description": "Logout"},
								map[string]any{"name": "compact", "input": map[string]any{"hint": "[focus]"}},
							},
						},
					},
				})
			}(id)
		case "session/set_config_option":
			params, _ := req["params"].(map[string]any)
			val, _ := params["value"].(string)
			go func(rid any, target string) {
				if target == "claude-sonnet" {
					emit(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": "disc-1",
							"update":    map[string]any{"sessionUpdate": "usage_update", "used": 50, "size": 200000},
						},
					})
				}
				emit(map[string]any{
					"jsonrpc": "2.0",
					"id":      rid,
					"result": map[string]any{
						"configOptions": []any{
							map[string]any{
								"id": "thought_level", "category": "thought_level", "currentValue": "high",
								"options": []any{map[string]any{"value": "low"}, map[string]any{"value": "high"}},
							},
						},
					},
				})
			}(id, val)
		}
	}
	return pluginsdk.ProcessWriteResult{BytesWritten: len(data)}, nil
}

func (b *mockDiscoveryBridge) CloseStdin(_ context.Context, _ string) error { return nil }
func (b *mockDiscoveryBridge) Kill(_ context.Context, procID string, _ bool) (pluginsdk.ProcessKillResult, error) {
	b.mu.Lock()
	b.killed[procID] = true
	b.mu.Unlock()
	return pluginsdk.ProcessKillResult{OK: true, Exited: true}, nil
}

func (b *mockDiscoveryBridge) OnEvent(procID string, fn func(pluginapi.ProcessStdioEvent)) func() {
	b.mu.Lock()
	b.listeners[procID] = fn
	isVer := b.procKind[procID] == "version"
	b.mu.Unlock()
	if isVer {
		go func() {
			fn(pluginapi.ProcessStdioEvent{ProcID: procID, Kind: "stdout", DataBase64: base64.StdEncoding.EncodeToString([]byte("agy 1.6.0\n"))})
			fn(pluginapi.ProcessStdioEvent{ProcID: procID, Kind: "exit", ExitCode: 0})
		}()
	}
	return func() {
		b.mu.Lock()
		delete(b.listeners, procID)
		b.mu.Unlock()
	}
}

func TestDiscoverModelsLiveAndFingerprintCache(t *testing.T) {
	br := newMockDiscoveryBridge()
	store := &memStore{m: make(map[string]json.RawMessage)}

	res, err := DiscoverModels(context.Background(), DiscoverModelsOptions{
		Bridge:       br,
		Store:        store,
		CommandsWait: 200 * time.Millisecond,
		UsageWait:    40 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("DiscoverModels failed: %v", err)
	}
	if res.FromCache || len(res.Catalog.Models) != 2 {
		t.Fatalf("expected 2 live deduplicated models, got %+v", res.Catalog)
	}
	if res.Catalog.Models[0].ContextWindow != 1000000 || res.Catalog.Models[1].ContextWindow != 200000 {
		t.Fatalf("unexpected context windows: %+v", res.Catalog.Models)
	}
	if len(res.Catalog.Commands) != 2 {
		t.Fatalf("expected /logout filtered out leaving 2 commands, got %+v", res.Catalog.Commands)
	}

	// 第二次非强制探测应直接命中缓存（不再 spawn 新进程）。
	spawnsBefore := br.spawns
	res2, err := DiscoverModels(context.Background(), DiscoverModelsOptions{Bridge: br, Store: store})
	if err != nil || !res2.FromCache || br.spawns != spawnsBefore {
		t.Fatalf("expected fingerprint cache hit without spawning, err=%v fromCache=%v spawns=%d/%d", err, res2.FromCache, br.spawns, spawnsBefore)
	}
}

type mockTitleBridge struct {
	mu          sync.Mutex
	listener    func(pluginapi.ProcessStdioEvent)
	onSetConfig func(emit func(any), rid any)
	onPrompt    func(emit func(any), rid any)
	killed      bool
}

func (b *mockTitleBridge) Resolve(_ context.Context, _ pluginsdk.ProcessResolveRequest) (enginekit.ResolveResult, error) {
	return enginekit.ResolveResult{Found: true, Path: "/usr/bin/agy", Fingerprint: "fp"}, nil
}

func (b *mockTitleBridge) Spawn(_ context.Context, _ pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
	return pluginsdk.ProcessSpawnResult{ProcID: "title-p1", PID: 99, ResolvedCWD: "/tmp/empty"}, nil
}

func (b *mockTitleBridge) Write(_ context.Context, procID string, data []byte) (pluginsdk.ProcessWriteResult, error) {
	b.mu.Lock()
	fn := b.listener
	b.mu.Unlock()
	if fn == nil {
		return pluginsdk.ProcessWriteResult{BytesWritten: len(data)}, nil
	}
	emit := func(obj any) {
		raw, _ := json.Marshal(obj)
		raw = append(raw, '\n')
		fn(pluginapi.ProcessStdioEvent{
			ProcID:     procID,
			Kind:       "stdout",
			DataBase64: base64.StdEncoding.EncodeToString(raw),
		})
	}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var req map[string]any
		if json.Unmarshal([]byte(line), &req) != nil {
			continue
		}
		method, _ := req["method"].(string)
		id := req["id"]
		switch method {
		case "initialize":
			go emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"protocolVersion": 1}})
		case "session/new":
			go emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"sessionId": "title-s1"}})
		case "session/set_config_option":
			if b.onSetConfig != nil {
				go b.onSetConfig(emit, id)
			} else {
				go emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{}})
			}
		case "session/prompt":
			if b.onPrompt != nil {
				go b.onPrompt(emit, id)
			}
		}
	}
	return pluginsdk.ProcessWriteResult{BytesWritten: len(data)}, nil
}

func (b *mockTitleBridge) CloseStdin(_ context.Context, _ string) error { return nil }
func (b *mockTitleBridge) Kill(_ context.Context, _ string, _ bool) (pluginsdk.ProcessKillResult, error) {
	b.mu.Lock()
	b.killed = true
	b.mu.Unlock()
	return pluginsdk.ProcessKillResult{OK: true, Exited: true}, nil
}

func (b *mockTitleBridge) OnEvent(_ string, fn func(pluginapi.ProcessStdioEvent)) func() {
	b.mu.Lock()
	b.listener = fn
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		b.listener = nil
		b.mu.Unlock()
	}
}

func TestGenerateSessionTitleAbortsOnToolCall(t *testing.T) {
	for _, updateKind := range []string{"tool_call", "tool_call_update"} {
		t.Run(updateKind, func(t *testing.T) {
			br := &mockTitleBridge{
				onPrompt: func(emit func(any), rid any) {
					emit(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": "title-s1",
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk",
								"content":       map[string]any{"type": "text", "text": "看似正常的标题"},
							},
						},
					})
					emit(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": "title-s1",
							"update": map[string]any{
								"sessionUpdate": updateKind,
								"toolCallId":    "tc-1",
								"title":         "run_command",
							},
						},
					})
					// 模拟随后服务端即使延迟返回结果，也必须已被立即取消并丢弃。
					emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"stopReason": "end_turn"}})
				},
			}
			got := GenerateSessionTitle(context.Background(), TitleGenOptions{
				Bridge:      br,
				UserMessage: "请帮我排查线上连接池泄漏问题",
				Timeout:     2 * time.Second,
			})
			if got != "" {
				t.Fatalf("expected empty title when %s observed, got %q", updateKind, got)
			}
			br.mu.Lock()
			killed := br.killed
			br.mu.Unlock()
			if !killed {
				t.Fatalf("expected ephemeral title process killed after %s abort", updateKind)
			}
		})
	}
}

func TestGenerateSessionTitleCapsRawOutput(t *testing.T) {
	br := &mockTitleBridge{
		onPrompt: func(emit func(any), rid any) {
			emit(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": "title-s1",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "连接池泄漏排查\n" + strings.Repeat("冗长解释内容", 1200)},
					},
				},
			})
			emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"stopReason": "end_turn"}})
		},
	}
	got := GenerateSessionTitle(context.Background(), TitleGenOptions{
		Bridge:      br,
		UserMessage: "排查线上连接池泄漏问题",
		Timeout:     2 * time.Second,
	})
	if got != "连接池泄漏排查" {
		t.Fatalf("expected clean first-line title under raw byte cap, got %q", got)
	}
	if !strings.Contains(BuildTitlePrompt("排查连接池", ""), "Do not invoke any tools") {
		t.Fatal("BuildTitlePrompt must explicitly forbid tool calls")
	}
}

func TestRunOneshotFailsWhenExplicitModelSelectionFails(t *testing.T) {
	var promptCalled atomic.Bool
	br := &mockTitleBridge{
		onSetConfig: func(emit func(any), rid any) {
			emit(map[string]any{
				"jsonrpc": "2.0",
				"id":      rid,
				"error":   map[string]any{"code": -32000, "message": "model_unavailable: unknown model"},
			})
		},
		onPrompt: func(emit func(any), rid any) {
			promptCalled.Store(true)
			emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"stopReason": "end_turn"}})
		},
	}
	_, err := RunOneshot(context.Background(), OneshotOptions{
		Bridge:  br,
		ModelID: "gemini-3-pro",
		Prompt:  "hello",
		Timeout: 2 * time.Second,
	})
	if err == nil || !strings.Contains(err.Error(), "gemini-3-pro") {
		t.Fatalf("expected explicit model selection failure error, got err=%v", err)
	}
	if promptCalled.Load() {
		t.Fatal("RunOneshot must NOT fall back to default model and invoke session/prompt when explicit model selection fails")
	}
}
