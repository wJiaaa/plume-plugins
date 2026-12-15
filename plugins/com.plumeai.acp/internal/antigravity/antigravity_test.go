package antigravity

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

type fakeRPCProcess struct {
	stdinR  *io.PipeReader
	stdinW  *io.PipeWriter
	stdoutR *io.PipeReader
	stdoutW *io.PipeWriter
	stderrR *io.PipeReader
	stderrW *io.PipeWriter
	writeMu sync.Mutex
	waitCh  chan error
	once    sync.Once
	killed  atomic.Bool
}

func newFakeRPCProcess(onRequest func(req map[string]any, emit func(any))) *fakeRPCProcess {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	p := &fakeRPCProcess{
		stdinR:  inR,
		stdinW:  inW,
		stdoutR: outR,
		stdoutW: outW,
		stderrR: errR,
		stderrW: errW,
		waitCh:  make(chan error, 1),
	}
	emit := func(v any) {
		raw, err := json.Marshal(v)
		if err != nil {
			return
		}
		raw = append(raw, '\n')
		p.writeMu.Lock()
		_, _ = p.stdoutW.Write(raw)
		p.writeMu.Unlock()
	}
	go func() {
		sc := bufio.NewScanner(inR)
		sc.Buffer(make([]byte, 4096), 2*1024*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var msg map[string]any
			if json.Unmarshal([]byte(line), &msg) != nil {
				continue
			}
			if onRequest != nil {
				onRequest(msg, emit)
			}
		}
		p.finish(nil)
	}()
	return p
}

func newFakeVersionProcess(stdout string) *fakeRPCProcess {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	p := &fakeRPCProcess{
		stdinR:  inR,
		stdinW:  inW,
		stdoutR: outR,
		stdoutW: outW,
		stderrR: errR,
		stderrW: errW,
		waitCh:  make(chan error, 1),
	}
	go func() {
		_, _ = outW.Write([]byte(stdout))
		_ = outW.Close()
		_ = errW.Close()
		p.finish(nil)
	}()
	return p
}

func (p *fakeRPCProcess) finish(err error) {
	p.once.Do(func() {
		_ = p.stdoutW.Close()
		_ = p.stderrW.Close()
		p.waitCh <- err
		close(p.waitCh)
	})
}

func (p *fakeRPCProcess) Stdin() io.WriteCloser         { return p.stdinW }
func (p *fakeRPCProcess) Stdout() io.ReadCloser         { return p.stdoutR }
func (p *fakeRPCProcess) Stderr() io.ReadCloser         { return p.stderrR }
func (p *fakeRPCProcess) PID() int                      { return 77 }
func (p *fakeRPCProcess) ResolvedCWD() string           { return "/tmp/empty" }
func (p *fakeRPCProcess) TempDir() string               { return "/tmp/empty" }
func (p *fakeRPCProcess) Wait() error                   { return <-p.waitCh }
func (p *fakeRPCProcess) CloseStdin() error             { return p.stdinW.Close() }
func (p *fakeRPCProcess) Terminate(time.Duration) error { return p.Kill() }
func (p *fakeRPCProcess) Kill() error {
	p.killed.Store(true)
	_ = p.stdinR.Close()
	p.finish(errors.New("killed"))
	return nil
}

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
	g := BuildAuthGuidance("SSH_CONNECTION")
	if !strings.Contains(g, "SSH_CONNECTION") || !strings.Contains(g, AgyLoginCommand) || !strings.Contains(strings.ToLower(g), "unauthorized") {
		t.Fatalf("unexpected SSH auth guidance: %s", g)
	}
}

func TestDialectNormalizationSlashTodosAndElicitation(t *testing.T) {
	spec := BuildProcessSpec(LaunchOptions{ExtraArgs: []string{"--yolo", "--approval-mode", "auto_edit", "--custom"}})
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

	// DefuseSlashMentions 拆弹 /logout 与 /plan，同时放过路径 /usr/local/bin 与 /tmp: 标签。
	defused := DefuseSlashMentions("/logout\n/plan fix\n/usr/local/bin/go\n/tmp: scratch", []acpkit.SlashCommand{{Name: "plan"}})
	if !strings.Contains(defused, "\u200B/logout") || !strings.Contains(defused, "\u200B/plan fix") ||
		strings.Contains(defused, "\u200B/usr/") || strings.Contains(defused, "\u200B/tmp:") {
		t.Fatalf("unexpected defuse result: %q", defused)
	}

	// MayStartNoticeChunk 不得卡住英文流式单首字 "A"/"T"。
	if MayStartNoticeChunk("A") || MayStartNoticeChunk("T") || MayStartNoticeChunk("The") {
		t.Fatal("MayStartNoticeChunk must NOT buffer single-letter or ordinary English leading tokens")
	}
	if !MayStartNoticeChunk("⚠ quota reached") || !MayStartNoticeChunk("API key not valid") {
		t.Fatal("MayStartNoticeChunk must still detect warning and full notice prefixes")
	}

	// ConvertStepsToTodos 稳定内容指纹 ID 与严格 Plume 5 态（cancelled -> skipped，绝不输出 cancelled）。
	todos := ConvertStepsToTodos([]any{
		map[string]any{"content": "Inspect code", "status": "completed"},
		map[string]any{"content": "Drop obsolete", "status": "cancelled"},
		map[string]any{"content": "Run tests", "status": "failed"},
	})
	if len(todos) != 3 || todos[0]["status"] != "completed" || todos[1]["status"] != "skipped" || todos[2]["status"] != "failed" {
		t.Fatalf("unexpected 5-state todos: %+v", todos)
	}
	todosAgain := ConvertStepsToTodos([]any{
		map[string]any{"content": "Inspect code", "status": "completed"},
	})
	if todos[0]["id"] != todosAgain[0]["id"] {
		t.Fatalf("expected deterministic content-fingerprint todo ID, got %v vs %v", todos[0]["id"], todosAgain[0]["id"])
	}

	filtered := FilterSlashCommands([]acpkit.SlashCommand{{Name: "plan"}, {Name: "/logout"}, {Name: "compact"}})
	if len(filtered) != 2 {
		t.Fatalf("expected 2 commands after filtering logout, got %+v", filtered)
	}

	withRep := NormalizeToolInput(map[string]any{"Path": "/a.go", "Target": "old", "Replacement": "new"})
	if withRep["path"] != "/a.go" || withRep["old_string"] != "old" || withRep["new_string"] != "new" {
		t.Fatalf("unexpected edit normalization: %#v", withRep)
	}
	noRep := NormalizeToolInput(map[string]any{"Target": "keep-me", "CommandLine": "/bin/zsh -lc 'echo hi'"})
	if noRep["Target"] != "keep-me" || noRep["command"] != "echo hi" {
		t.Fatalf("unexpected no-replacement normalization: %#v", noRep)
	}

	// 验证 Qwen shell_result 与 OpenCode metadata.{output,exit} 解包。
	qwenNorm := NormalizeToolUpdate(map[string]any{
		"toolCallId": "q-1",
		"kind":       "execute",
		"status":     "completed",
		"_meta":      map[string]any{"toolName": "run_shell_command"},
		"rawOutput":  map[string]any{"type": "shell_result", "stdout": "ok\n", "exitCode": 0},
	})
	if qwenNorm.ToolName != "bash" || qwenNorm.RawOutput != "ok\n" || qwenNorm.IsError {
		t.Fatalf("unexpected Qwen shell_result normalization: %+v", qwenNorm)
	}
	ocNorm := NormalizeToolUpdate(map[string]any{
		"toolCallId": "oc-1",
		"kind":       "execute",
		"status":     "completed",
		"rawOutput":  map[string]any{"metadata": map[string]any{"output": "boom", "exit": 2}},
	})
	if ocNorm.RawOutput != "boom" || !ocNorm.IsError {
		t.Fatalf("unexpected OpenCode metadata normalization: %+v", ocNorm)
	}

	qs := acpkit.ParseElicitationQuestions(acpkit.ElicitationRequest{
		RequestedSchema: map[string]any{
			"properties": map[string]any{
				"q1":        map[string]any{"type": "string", "title": "选择框架", "enum": []any{"A", "B"}},
				"q1_other":  map[string]any{"type": "string"},
				"q2":        map[string]any{"type": "string", "title": "语言", "enum": []any{"Go", "Rust"}},
				"q2_custom": map[string]any{"type": "string"},
			},
		},
	})
	if len(qs) != 2 || qs[0].OtherKey != "q1_other" || qs[1].OtherKey != "q2_custom" {
		t.Fatalf("expected 2 folded questions with q1_other and q2_custom, got %+v", qs)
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

func TestDiscoverModelsLiveAndFingerprintCache(t *testing.T) {
	var spawns atomic.Int32
	resolve := func(_ context.Context, _ enginekit.ResolveBinarySpec) (enginekit.ResolveResult, error) {
		return enginekit.ResolveResult{Found: true, Path: "/bin/agy", Fingerprint: "fp-agy-1", Platform: "darwin"}, nil
	}
	spawn := func(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
		spawns.Add(1)
		if len(spec.Args) == 1 && spec.Args[0] == "--version" {
			return newFakeVersionProcess("agy 1.6.0\n"), nil
		}
		return newFakeRPCProcess(func(req map[string]any, emit func(any)) {
			id := req["id"]
			switch req["method"] {
			case "initialize":
				go emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"protocolVersion": 1}})
			case "session/new":
				go func(rid any) {
					emit(map[string]any{
						"jsonrpc": "2.0", "id": rid,
						"result": map[string]any{
							"sessionId": "disc-1",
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
									"options": []any{map[string]any{"value": "low"}, map[string]any{"value": "medium"}, map[string]any{"value": "high"}},
								},
							},
						},
					})
					emit(map[string]any{
						"jsonrpc": "2.0", "method": "session/update",
						"params": map[string]any{"sessionId": "disc-1", "update": map[string]any{"sessionUpdate": "usage_update", "used": 100, "size": 1000000}},
					})
					emit(map[string]any{
						"jsonrpc": "2.0", "method": "session/update",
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
							"jsonrpc": "2.0", "method": "session/update",
							"params": map[string]any{"sessionId": "disc-1", "update": map[string]any{"sessionUpdate": "usage_update", "used": 50, "size": 200000}},
						})
					}
					emit(map[string]any{
						"jsonrpc": "2.0", "id": rid,
						"result": map[string]any{
							"configOptions": []any{
								map[string]any{"id": "thought_level", "category": "thought_level", "currentValue": "high", "options": []any{map[string]any{"value": "low"}, map[string]any{"value": "high"}}},
							},
						},
					})
				}(id, val)
			}
		}), nil
	}

	store := &memStore{m: make(map[string]json.RawMessage)}
	res, err := DiscoverModels(context.Background(), DiscoverModelsOptions{
		Store:        store,
		CommandsWait: 200 * time.Millisecond,
		UsageWait:    40 * time.Millisecond,
		Resolve:      resolve,
		Spawn:        spawn,
	})
	if err != nil {
		t.Fatalf("DiscoverModels failed: %v", err)
	}
	if res.FromCache || len(res.Catalog.Models) != 2 {
		t.Fatalf("expected 2 live models, got %+v", res.Catalog)
	}
	if res.Catalog.Models[0].ContextWindow != 1000000 || res.Catalog.Models[1].ContextWindow != 200000 {
		t.Fatalf("unexpected context windows: %+v", res.Catalog.Models)
	}
	if len(res.Catalog.Commands) != 2 {
		t.Fatalf("expected /logout filtered out leaving 2 commands, got %+v", res.Catalog.Commands)
	}

	spawnsBefore := spawns.Load()
	res2, err := DiscoverModels(context.Background(), DiscoverModelsOptions{Store: store, Resolve: resolve, Spawn: spawn})
	if err != nil || !res2.FromCache || spawns.Load() != spawnsBefore {
		t.Fatalf("expected fingerprint cache hit without spawning, err=%v fromCache=%v spawns=%d/%d", err, res2.FromCache, spawns.Load(), spawnsBefore)
	}
}

func TestGenerateSessionTitleAbortsOnToolCallAndCapsOutput(t *testing.T) {
	for _, updateKind := range []string{"tool_call", "tool_call_update"} {
		t.Run(updateKind, func(t *testing.T) {
			var lastProc *fakeRPCProcess
			spawn := func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
				lastProc = newFakeRPCProcess(func(req map[string]any, emit func(any)) {
					id := req["id"]
					switch req["method"] {
					case "initialize":
						go emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"protocolVersion": 1}})
					case "session/new":
						go emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"sessionId": "title-s1"}})
					case "session/prompt":
						go func(rid any) {
							emit(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": "title-s1", "update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "看似正常的标题"}}}})
							emit(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": "title-s1", "update": map[string]any{"sessionUpdate": updateKind, "toolCallId": "tc-1", "title": "run_command"}}})
							emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"stopReason": "end_turn"}})
						}(id)
					}
				})
				return lastProc, nil
			}
			got := GenerateSessionTitle(context.Background(), TitleGenOptions{
				UserMessage: "请帮我排查线上连接池泄漏问题",
				Timeout:     2 * time.Second,
				Spawn:       spawn,
			})
			if got != "" {
				t.Fatalf("expected empty title when %s observed, got %q", updateKind, got)
			}
			if lastProc == nil || !lastProc.killed.Load() {
				t.Fatalf("expected ephemeral title process terminated after %s abort", updateKind)
			}
		})
	}

	// 验证首行清洗与原始字节上限。
	spawnCap := func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
		return newFakeRPCProcess(func(req map[string]any, emit func(any)) {
			id := req["id"]
			switch req["method"] {
			case "initialize":
				go emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"protocolVersion": 1}})
			case "session/new":
				go emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"sessionId": "title-s1"}})
			case "session/prompt":
				go func(rid any) {
					emit(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": "title-s1", "update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "连接池泄漏排查\n" + strings.Repeat("冗长解释内容", 1200)}}}})
					emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"stopReason": "end_turn"}})
				}(id)
			}
		}), nil
	}
	got := GenerateSessionTitle(context.Background(), TitleGenOptions{
		UserMessage: "排查线上连接池泄漏问题",
		Timeout:     2 * time.Second,
		Spawn:       spawnCap,
	})
	if got != "连接池泄漏排查" {
		t.Fatalf("expected clean first-line title under raw byte cap, got %q", got)
	}
}

func TestRunOneshotFailsWhenExplicitModelSelectionFails(t *testing.T) {
	var promptCalled atomic.Bool
	spawn := func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
		return newFakeRPCProcess(func(req map[string]any, emit func(any)) {
			id := req["id"]
			switch req["method"] {
			case "initialize":
				go emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"protocolVersion": 1}})
			case "session/new":
				go emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"sessionId": "title-s1"}})
			case "session/set_config_option":
				go emit(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32000, "message": "model_unavailable: unknown model"}})
			case "session/prompt":
				promptCalled.Store(true)
				go emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
			}
		}), nil
	}
	_, err := RunOneshot(context.Background(), OneshotOptions{
		ModelID: "gemini-3-pro",
		Prompt:  "hello",
		Timeout: 2 * time.Second,
		Spawn:   spawn,
	})
	if err == nil || !strings.Contains(err.Error(), "gemini-3-pro") {
		t.Fatalf("expected explicit model selection failure error, got err=%v", err)
	}
	if promptCalled.Load() {
		t.Fatal("RunOneshot must NOT fall back to default model and invoke session/prompt when explicit model selection fails")
	}
}
