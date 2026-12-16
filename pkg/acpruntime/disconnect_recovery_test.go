package acpruntime

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
	"github.com/wJiaaa/plume/pkg/uischema"
)

type fakeACPProcess struct {
	pid     int
	inR     *io.PipeReader
	inW     *io.PipeWriter
	outR    *io.PipeReader
	outW    *io.PipeWriter
	errR    *io.PipeReader
	errW    *io.PipeWriter
	writeMu sync.Mutex
	exitCh  chan error
	exitOne sync.Once
}

func newFakeACPProcess(pid int, handler func(p *fakeACPProcess, method string, id json.RawMessage, params json.RawMessage)) *fakeACPProcess {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	p := &fakeACPProcess{
		pid:    pid,
		inR:    inR,
		inW:    inW,
		outR:   outR,
		outW:   outW,
		errR:   errR,
		errW:   errW,
		exitCh: make(chan error, 1),
	}
	go func() {
		sc := bufio.NewScanner(inR)
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var msg struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if err := json.Unmarshal([]byte(line), &msg); err != nil {
				continue
			}
			if msg.Method != "" {
				handler(p, msg.Method, msg.ID, msg.Params)
			}
		}
		p.crash(nil)
	}()
	return p
}

func (p *fakeACPProcess) sendJSON(v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		return
	}
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	_, _ = p.outW.Write(append(raw, '\n'))
}

func (p *fakeACPProcess) replyOK(id json.RawMessage, result any) {
	p.sendJSON(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func (p *fakeACPProcess) replyErr(id json.RawMessage, code int, message string) {
	p.sendJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error":   map[string]any{"code": code, "message": message},
	})
}

func (p *fakeACPProcess) notify(method string, params any) {
	p.sendJSON(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

func (p *fakeACPProcess) sendRequest(id int, method string, params any) {
	p.sendJSON(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
}

func (p *fakeACPProcess) crash(exitErr error) {
	p.exitOne.Do(func() {
		_ = p.outW.Close()
		_ = p.errW.Close()
		_ = p.inR.Close()
		p.exitCh <- exitErr
		close(p.exitCh)
	})
}

func (p *fakeACPProcess) Stdin() io.WriteCloser         { return p.inW }
func (p *fakeACPProcess) CloseStdin() error             { return p.inW.Close() }
func (p *fakeACPProcess) Stdout() io.ReadCloser         { return p.outR }
func (p *fakeACPProcess) Stderr() io.ReadCloser         { return p.errR }
func (p *fakeACPProcess) PID() int                      { return p.pid }
func (p *fakeACPProcess) TempDir() string               { return "" }
func (p *fakeACPProcess) Wait() error                   { return <-p.exitCh }
func (p *fakeACPProcess) Terminate(time.Duration) error { p.crash(nil); return nil }
func (p *fakeACPProcess) Kill() error                   { p.crash(nil); return nil }
func (p *fakeACPProcess) ResolvedCWD() string           { return "" }

func extractPromptText(params json.RawMessage) string {
	var body struct {
		Prompt []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"prompt"`
	}
	if err := json.Unmarshal(params, &body); err != nil {
		return ""
	}
	var parts []string
	for _, b := range body.Prompt {
		if b.Type == "text" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func extractSessionID(params json.RawMessage) string {
	var body struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(params, &body)
	return body.SessionID
}

func newRecoveryTestConfig(spawn SpawnFunc) Config {
	return Config{
		Identity: pluginapi.Identity{
			ID:      "com.plumeai.demo",
			Version: "0.1.0",
			API:     APIVersionRange,
		},
		Engine: EngineSpec{
			ID:          "demo",
			DisplayName: "Demo (ACP)",
			Binary:      "demo-cli",
		},
		Options: Options{
			Resolve: func(_ context.Context, _ enginekit.ResolveBinarySpec) (enginekit.ResolveResult, error) {
				return enginekit.ResolveResult{Found: true, Path: "/opt/bin/demo-cli", Fingerprint: "fp-demo-1", Platform: "darwin-arm64"}, nil
			},
			Spawn:              spawn,
			DisconnectBackoffs: []time.Duration{5 * time.Millisecond, 10 * time.Millisecond},
			StallTickInterval:  time.Hour,
		},
	}
}

func initCapsWithResume() map[string]any {
	return map[string]any{
		"protocolVersion": 1,
		"agentInfo":       map[string]any{"name": "demo", "version": "1.0.0"},
		"agentCapabilities": map[string]any{
			"loadSession": false,
			"sessionCapabilities": map[string]any{
				"resume": map[string]any{},
				"close":  map[string]any{},
			},
		},
	}
}

func TestDisconnectAutoRecoveryResumesOriginalSession(t *testing.T) {
	var (
		mu          sync.Mutex
		spawns      int
		resumedIDs  []string
		newCount    int
		promptTexts []string
	)
	spawn := func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
		mu.Lock()
		spawns++
		gen := spawns
		mu.Unlock()
		return newFakeACPProcess(100+gen, func(p *fakeACPProcess, method string, id, params json.RawMessage) {
			switch method {
			case "initialize":
				p.replyOK(id, initCapsWithResume())
			case "session/new":
				mu.Lock()
				newCount++
				mu.Unlock()
				p.replyOK(id, map[string]any{"sessionId": "native-1"})
			case "session/resume":
				sid := extractSessionID(params)
				mu.Lock()
				resumedIDs = append(resumedIDs, sid)
				mu.Unlock()
				p.replyOK(id, map[string]any{"sessionId": sid})
			case "session/prompt":
				txt := extractPromptText(params)
				mu.Lock()
				promptTexts = append(promptTexts, txt)
				mu.Unlock()
				if gen == 1 {
					p.notify("session/update", map[string]any{
						"sessionId": "native-1",
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "前半段回复"},
						},
					})
					time.Sleep(15 * time.Millisecond)
					p.crash(errors.New("signal: killed"))
					return
				}
				p.notify("session/update", map[string]any{
					"sessionId": "native-1",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "后半段续跑完成"},
					},
				})
				p.replyOK(id, map[string]any{"stopReason": "end_turn"})
			}
		}), nil
	}

	srv, plug, err := NewServer(newRecoveryTestConfig(spawn))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()
	h := plugintest.New(t, srv, plugintest.WithAllCapabilities())

	res, events, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		TurnID:    "turn-disc-1",
		SessionID: "sess-disc-1",
		EngineID:  "demo",
		Text:      "请帮我重构模块",
		CWD:       t.TempDir(),
	})
	if err != nil {
		t.Fatalf("RunEngineTurn error: %v", err)
	}
	if res.StopReason != "done" {
		t.Fatalf("StopReason=%q err=%q want done", res.StopReason, res.ErrorMessage)
	}
	if !strings.Contains(res.Text, "前半段回复") || !strings.Contains(res.Text, "后半段续跑完成") {
		t.Fatalf("expected merged text across reconnect, got %q", res.Text)
	}

	mu.Lock()
	defer mu.Unlock()
	if spawns != 2 || newCount != 1 {
		t.Fatalf("expected 2 spawns and exactly 1 session/new, got spawns=%d new=%d", spawns, newCount)
	}
	if len(resumedIDs) != 1 || resumedIDs[0] != "native-1" {
		t.Fatalf("expected resume native-1, got %v", resumedIDs)
	}
	if len(promptTexts) != 2 || promptTexts[1] != InterruptedContinuePrompt {
		t.Fatalf("expected second prompt to be InterruptedContinuePrompt, got %q", promptTexts)
	}

	sawRetry := false
	for _, ev := range events {
		if ev.Kind == "retry" && ev.Attempt == 1 && ev.MaxAttempts == DefaultDisconnectMaxRetries {
			sawRetry = true
		}
	}
	if !sawRetry {
		t.Fatalf("expected retry event emitted on disconnect recovery, got events=%+v", events)
	}
}

func TestDisconnectAutoRecoveryDisabledViaSettings(t *testing.T) {
	var spawns atomic.Int32
	spawn := func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
		n := spawns.Add(1)
		return newFakeACPProcess(int(200+n), func(p *fakeACPProcess, method string, id, _ json.RawMessage) {
			switch method {
			case "initialize":
				p.replyOK(id, initCapsWithResume())
			case "session/new":
				p.replyOK(id, map[string]any{"sessionId": "native-off"})
			case "session/prompt":
				p.notify("session/update", map[string]any{
					"sessionId": "native-off",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "已输出片段"},
					},
				})
				time.Sleep(15 * time.Millisecond)
				p.crash(errors.New("eof"))
			}
		}), nil
	}

	srv, plug, err := NewServer(newRecoveryTestConfig(spawn))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()
	h := plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithSettings(map[string]any{SettingKeyDisconnectRecoveryEnabled: false}),
	)

	res, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		TurnID:    "turn-off-1",
		SessionID: "sess-off-1",
		EngineID:  "demo",
		Text:      "执行任务",
		CWD:       t.TempDir(),
	})
	if err != nil {
		t.Fatalf("RunEngineTurn rpc err: %v", err)
	}
	if res.StopReason != "error" || !strings.Contains(res.Text, "已输出片段") {
		t.Fatalf("expected error preserving partial text, got %+v", res)
	}
	if spawns.Load() != 1 {
		t.Fatalf("disabled recovery must not spawn a second process, got spawns=%d", spawns.Load())
	}
	if raw, ok := h.SessionStoreValue("sess-off-1", SessionKeyACPSession); !ok || !strings.Contains(string(raw), "native-off") {
		t.Fatalf("original NativeSessionID must stay persisted for manual continue, got ok=%v raw=%s", ok, string(raw))
	}
}

func TestDisconnectAutoRecoveryAbortsWhenCannotReopenOriginalSession(t *testing.T) {
	var (
		mu             sync.Mutex
		spawns         int
		closedSessions []string
		promptSessions []string
	)
	spawn := func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
		mu.Lock()
		spawns++
		gen := spawns
		mu.Unlock()
		return newFakeACPProcess(300+gen, func(p *fakeACPProcess, method string, id, params json.RawMessage) {
			switch method {
			case "initialize":
				p.replyOK(id, initCapsWithResume())
			case "session/new":
				if gen == 1 {
					p.replyOK(id, map[string]any{"sessionId": "native-orig"})
				} else {
					p.replyOK(id, map[string]any{"sessionId": "native-brand-new"})
				}
			case "session/resume":
				// 模拟远端确认原会话不存在，establishSession 会退回 session/new，必须被重连守卫拦下。
				p.replyErr(id, acpkit.JSONRPCResourceNotFound, "session not found")
			case "session/close":
				mu.Lock()
				closedSessions = append(closedSessions, extractSessionID(params))
				mu.Unlock()
				p.replyOK(id, map[string]any{})
			case "session/prompt":
				sid := extractSessionID(params)
				mu.Lock()
				promptSessions = append(promptSessions, sid)
				mu.Unlock()
				p.crash(errors.New("crash"))
			}
		}), nil
	}

	srv, plug, err := NewServer(newRecoveryTestConfig(spawn))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()
	h := plugintest.New(t, srv, plugintest.WithAllCapabilities())

	res, events, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		TurnID:    "turn-noreopen",
		SessionID: "sess-noreopen",
		EngineID:  "demo",
		Text:      "测试严禁新开空会话",
		CWD:       t.TempDir(),
	})
	if err != nil {
		t.Fatalf("RunEngineTurn rpc err: %v", err)
	}
	if res.StopReason != "error" {
		t.Fatalf("expected error stop reason when original session cannot be reopened, got %+v", res)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(promptSessions) != 1 || promptSessions[0] != "native-orig" {
		t.Fatalf("must never send prompt to newly created fallback session, got %v", promptSessions)
	}
	if len(closedSessions) != 1 || closedSessions[0] != "native-brand-new" {
		t.Fatalf("expected accidentally created fallback session closed, got %v", closedSessions)
	}
	sawWarn := false
	for _, ev := range events {
		if ev.Kind == "warning" && strings.Contains(ev.Text, "未能恢复原原生会话上下文") {
			sawWarn = true
		}
	}
	if !sawWarn {
		t.Fatalf("expected reload failed warning, got events=%+v", events)
	}
}

func TestDisconnectAutoRecoverySkipsOnInterruptedPermission(t *testing.T) {
	var spawns atomic.Int32
	approveEntered := make(chan struct{}, 1)
	spawn := func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
		n := spawns.Add(1)
		return newFakeACPProcess(int(400+n), func(p *fakeACPProcess, method string, id, _ json.RawMessage) {
			switch method {
			case "initialize":
				p.replyOK(id, initCapsWithResume())
			case "session/new":
				p.replyOK(id, map[string]any{"sessionId": "native-perm"})
			case "session/prompt":
				// 发起审批请求并在等待审批期间崩掉，验证交互中断守卫拦截自动续跑。
				p.sendRequest(99, "session/request_permission", map[string]any{
					"sessionId": "native-perm",
					"toolCall":  map[string]any{"toolCallId": "tc-1", "title": "Run rm"},
					"options": []map[string]any{
						{"optionId": "allow_once", "name": "Allow once", "kind": "allow_once"},
						{"optionId": "reject_once", "name": "Reject", "kind": "reject_once"},
					},
				})
				go func() {
					<-approveEntered
					time.Sleep(20 * time.Millisecond)
					p.crash(errors.New("process killed during approval"))
				}()
			}
		}), nil
	}

	srv, plug, err := NewServer(newRecoveryTestConfig(spawn))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()
	h := plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithApproveHandler(func(ctx context.Context, _ pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
			select {
			case approveEntered <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return pluginsdk.ApproveResult{}, ctx.Err()
		}),
	)

	res, events, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		TurnID:    "turn-perm",
		SessionID: "sess-perm",
		EngineID:  "demo",
		Text:      "执行需要审批的命令",
		CWD:       t.TempDir(),
	})
	if err != nil {
		t.Fatalf("RunEngineTurn rpc err: %v", err)
	}
	if res.StopReason != "error" {
		t.Fatalf("expected error stop when permission interrupted by crash, got %+v", res)
	}
	if spawns.Load() != 1 {
		t.Fatalf("interrupted approval must block auto-reconnect, got spawns=%d", spawns.Load())
	}
	sawWarn := false
	for _, ev := range events {
		if ev.Kind == "warning" && strings.Contains(ev.Text, "待处理的审批或提问") {
			sawWarn = true
		}
	}
	if !sawWarn {
		t.Fatalf("expected pending interaction skip warning, got events=%+v", events)
	}
}

func TestDisconnectAutoRecoverySkipsSharedProcessAndUnsupportedAndExhausted(t *testing.T) {
	t.Run("shared process with another active turn skips auto-reconnect", func(t *testing.T) {
		var spawns atomic.Int32
		cwd := t.TempDir()
		var plugRef *Plugin
		spawn := func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
			n := spawns.Add(1)
			return newFakeACPProcess(int(500+n), func(p *fakeACPProcess, method string, id, _ json.RawMessage) {
				switch method {
				case "initialize":
					p.replyOK(id, initCapsWithResume())
				case "session/new":
					p.replyOK(id, map[string]any{"sessionId": "native-shared"})
				case "session/prompt":
					// 模拟同一 profileKey 上存在另一个活跃回合。
					plugRef.mu.Lock()
					for _, rec := range plugRef.activeTurns {
						plugRef.activeTurns["other-turn"] = &activeTurnRecord{
							turnID:     "other-turn",
							profileKey: rec.profileKey,
						}
						break
					}
					plugRef.mu.Unlock()
					p.crash(errors.New("shared crash"))
				}
			}), nil
		}

		srv, plug, err := NewServer(newRecoveryTestConfig(spawn))
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		plugRef = plug
		defer plug.DisposeAll()
		h := plugintest.New(t, srv, plugintest.WithAllCapabilities())

		res, events, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
			TurnID: "turn-shared", SessionID: "sess-shared", EngineID: "demo", Text: "hi", CWD: cwd,
		})
		if err != nil || res.StopReason != "error" {
			t.Fatalf("expected error stop, got res=%+v err=%v", res, err)
		}
		if spawns.Load() != 1 {
			t.Fatalf("shared active turn must skip respawn, got spawns=%d", spawns.Load())
		}
		sawWarn := false
		for _, ev := range events {
			if ev.Kind == "warning" && strings.Contains(ev.Text, "其他进行中的会话") {
				sawWarn = true
			}
		}
		if !sawWarn {
			t.Fatalf("expected shared process warning, got events=%+v", events)
		}
	})

	t.Run("engine without resume or load capability skips auto-reconnect", func(t *testing.T) {
		var spawns atomic.Int32
		spawn := func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
			n := spawns.Add(1)
			return newFakeACPProcess(int(600+n), func(p *fakeACPProcess, method string, id, _ json.RawMessage) {
				switch method {
				case "initialize":
					p.replyOK(id, map[string]any{
						"protocolVersion": 1,
						"agentCapabilities": map[string]any{
							"loadSession":         false,
							"sessionCapabilities": map[string]any{},
						},
					})
				case "session/new":
					p.replyOK(id, map[string]any{"sessionId": "native-norecover"})
				case "session/prompt":
					p.crash(errors.New("exit"))
				}
			}), nil
		}
		srv, plug, err := NewServer(newRecoveryTestConfig(spawn))
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		defer plug.DisposeAll()
		h := plugintest.New(t, srv, plugintest.WithAllCapabilities())

		res, events, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
			TurnID: "turn-unsup", SessionID: "sess-unsup", EngineID: "demo", Text: "hi", CWD: t.TempDir(),
		})
		if err != nil || res.StopReason != "error" {
			t.Fatalf("expected error stop, got res=%+v err=%v", res, err)
		}
		if spawns.Load() != 1 {
			t.Fatalf("unsupported engine must not respawn, got spawns=%d", spawns.Load())
		}
		sawWarn := false
		for _, ev := range events {
			if ev.Kind == "warning" && strings.Contains(ev.Text, "未宣告原生会话恢复能力") {
				sawWarn = true
			}
		}
		if !sawWarn {
			t.Fatalf("expected unsupported recovery warning, got events=%+v", events)
		}
	})

	t.Run("non-disconnect RPC auth or quota error never triggers auto-reconnect", func(t *testing.T) {
		var spawns atomic.Int32
		spawn := func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
			n := spawns.Add(1)
			return newFakeACPProcess(int(650+n), func(p *fakeACPProcess, method string, id, _ json.RawMessage) {
				switch method {
				case "initialize":
					p.replyOK(id, initCapsWithResume())
				case "session/new":
					p.replyOK(id, map[string]any{"sessionId": "native-autherr"})
				case "session/prompt":
					p.replyErr(id, acpkit.JSONRPCAuthRequired, "unauthorized: token expired")
				}
			}), nil
		}
		srv, plug, err := NewServer(newRecoveryTestConfig(spawn))
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		defer plug.DisposeAll()
		h := plugintest.New(t, srv, plugintest.WithAllCapabilities())

		res, events, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
			TurnID: "turn-auth", SessionID: "sess-auth", EngineID: "demo", Text: "hi", CWD: t.TempDir(),
		})
		if err != nil || res.StopReason != "error" {
			t.Fatalf("expected error stop on auth failure, got res=%+v err=%v", res, err)
		}
		if spawns.Load() != 1 {
			t.Fatalf("RPC auth error must not trigger respawn, got spawns=%d", spawns.Load())
		}
		for _, ev := range events {
			if ev.Kind == "retry" {
				t.Fatalf("RPC auth error must not emit disconnect retry event: %+v", ev)
			}
		}
	})

	t.Run("retries exhausted emits warning and stops safely", func(t *testing.T) {
		var spawns atomic.Int32
		spawn := func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
			n := spawns.Add(1)
			return newFakeACPProcess(int(700+n), func(p *fakeACPProcess, method string, id, params json.RawMessage) {
				switch method {
				case "initialize":
					p.replyOK(id, initCapsWithResume())
				case "session/new":
					p.replyOK(id, map[string]any{"sessionId": "native-exh"})
				case "session/resume":
					p.replyOK(id, map[string]any{"sessionId": extractSessionID(params)})
				case "session/prompt":
					p.notify("session/update", map[string]any{
						"sessionId": "native-exh",
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": fmt.Sprintf("段%d", n)},
						},
					})
					time.Sleep(10 * time.Millisecond)
					p.crash(errors.New("repeated crash"))
				}
			}), nil
		}
		srv, plug, err := NewServer(newRecoveryTestConfig(spawn))
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		defer plug.DisposeAll()
		h := plugintest.New(t, srv,
			plugintest.WithAllCapabilities(),
			plugintest.WithSettings(map[string]any{
				SettingKeyDisconnectRecoveryEnabled: true,
				SettingKeyDisconnectMaxRetries:      1,
			}),
		)

		res, events, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
			TurnID: "turn-exh", SessionID: "sess-exh", EngineID: "demo", Text: "hi", CWD: t.TempDir(),
		})
		if err != nil || res.StopReason != "error" {
			t.Fatalf("expected error stop on exhausted retries, got res=%+v err=%v", res, err)
		}
		if spawns.Load() != 2 {
			t.Fatalf("maxRetries=1 should spawn 2 processes total, got %d", spawns.Load())
		}
		if !strings.Contains(res.Text, "段1") || !strings.Contains(res.Text, "段2") {
			t.Fatalf("expected partial text from both attempts preserved, got %q", res.Text)
		}
		sawWarn := false
		for _, ev := range events {
			if ev.Kind == "warning" && strings.Contains(ev.Text, "最大自动续连次数") {
				sawWarn = true
			}
		}
		if !sawWarn {
			t.Fatalf("expected exhausted warning, got events=%+v", events)
		}
	})
}

func TestManualContinueEmptyTextAndSessionFallbackWarning(t *testing.T) {
	cwd := CanonicalizeWorkspaceCWD(t.TempDir())
	spec := newRecoveryTestConfig(nil).Engine
	launchFP := spec.LaunchConfigFingerprint("fp-demo-1", "")

	t.Run("empty Continue injects InterruptedContinuePrompt and reuses original session", func(t *testing.T) {
		var (
			mu          sync.Mutex
			promptTexts []string
			resumedID   string
		)
		spawn := func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
			return newFakeACPProcess(801, func(p *fakeACPProcess, method string, id, params json.RawMessage) {
				switch method {
				case "initialize":
					p.replyOK(id, initCapsWithResume())
				case "session/resume":
					sid := extractSessionID(params)
					mu.Lock()
					resumedID = sid
					mu.Unlock()
					p.replyOK(id, map[string]any{"sessionId": sid})
				case "session/prompt":
					mu.Lock()
					promptTexts = append(promptTexts, extractPromptText(params))
					mu.Unlock()
					p.notify("session/update", map[string]any{
						"sessionId": "native-keep",
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "已从原会话续写"},
						},
					})
					p.replyOK(id, map[string]any{"stopReason": "end_turn"})
				}
			}), nil
		}

		srv, plug, err := NewServer(newRecoveryTestConfig(spawn))
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		defer plug.DisposeAll()
		h := plugintest.New(t, srv,
			plugintest.WithAllCapabilities(),
			plugintest.WithSessionStore("sess-cont", map[string]any{
				SessionKeyACPSession: acpkit.PersistedSessionState{
					EngineID:                "demo",
					LaunchConfigFingerprint: launchFP,
					NativeSessionID:         "native-keep",
					CanonicalCWD:            cwd,
					BriefingDelivered:       true,
				},
			}),
		)

		res, events, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
			TurnID:    "turn-cont-1",
			SessionID: "sess-cont",
			EngineID:  "demo",
			Text:      "",
			Continue:  true,
			CWD:       cwd,
		})
		if err != nil || res.StopReason != "done" {
			t.Fatalf("expected done, got res=%+v err=%v", res, err)
		}
		mu.Lock()
		defer mu.Unlock()
		if resumedID != "native-keep" {
			t.Fatalf("expected resumed native-keep, got %q", resumedID)
		}
		if len(promptTexts) != 1 || promptTexts[0] != InterruptedContinuePrompt {
			t.Fatalf("expected InterruptedContinuePrompt sent on empty Continue, got %q", promptTexts)
		}
		for _, ev := range events {
			if ev.Kind == "warning" && strings.Contains(ev.Text, "已失效") {
				t.Fatalf("reused session must not emit fallback warning: %+v", ev)
			}
		}
	})

	t.Run("expired original session fallback emits warning with briefing", func(t *testing.T) {
		var (
			mu          sync.Mutex
			promptTexts []string
		)
		spawn := func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
			return newFakeACPProcess(802, func(p *fakeACPProcess, method string, id, params json.RawMessage) {
				switch method {
				case "initialize":
					p.replyOK(id, initCapsWithResume())
				case "session/resume":
					p.replyErr(id, acpkit.JSONRPCResourceNotFound, "session not found")
				case "session/new":
					p.replyOK(id, map[string]any{"sessionId": "native-rebuilt"})
				case "session/prompt":
					mu.Lock()
					promptTexts = append(promptTexts, extractPromptText(params))
					mu.Unlock()
					p.replyOK(id, map[string]any{"stopReason": "end_turn"})
				}
			}), nil
		}

		srv, plug, err := NewServer(newRecoveryTestConfig(spawn))
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		defer plug.DisposeAll()
		h := plugintest.New(t, srv,
			plugintest.WithAllCapabilities(),
			plugintest.WithSessionStore("sess-fb", map[string]any{
				SessionKeyACPSession: acpkit.PersistedSessionState{
					EngineID:                "demo",
					LaunchConfigFingerprint: launchFP,
					NativeSessionID:         "native-expired",
					CanonicalCWD:            cwd,
					BriefingDelivered:       true,
				},
			}),
		)

		res, events, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
			TurnID:    "turn-fb-1",
			SessionID: "sess-fb",
			EngineID:  "demo",
			Text:      "",
			Continue:  true,
			Briefing:  "[User] 请实现模块 A\n[Assistant] 已完成一半",
			CWD:       cwd,
		})
		if err != nil || res.StopReason != "done" {
			t.Fatalf("expected done after fallback rebuild, got res=%+v err=%v", res, err)
		}
		sawFallbackWarn := false
		for _, ev := range events {
			if ev.Kind == "warning" && strings.Contains(ev.Text, "已携带对话历史摘要重建新会话") {
				sawFallbackWarn = true
			}
		}
		if !sawFallbackWarn {
			t.Fatalf("expected session fallback rebuilt warning, got events=%+v", events)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(promptTexts) != 1 || !strings.Contains(promptTexts[0], "<plume_context_briefing>") || !strings.Contains(promptTexts[0], InterruptedContinuePrompt) {
			t.Fatalf("expected rebuilt session prompt to include briefing + continue instruction, got %q", promptTexts)
		}
	})

	t.Run("cwd change creates new session without misleading lost-session warning", func(t *testing.T) {
		otherCWD := CanonicalizeWorkspaceCWD(t.TempDir())
		var resumeCalls atomic.Int32
		spawn := func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
			return newFakeACPProcess(803, func(p *fakeACPProcess, method string, id, _ json.RawMessage) {
				switch method {
				case "initialize":
					p.replyOK(id, initCapsWithResume())
				case "session/resume":
					resumeCalls.Add(1)
					p.replyErr(id, acpkit.JSONRPCResourceNotFound, "session not found")
				case "session/new":
					p.replyOK(id, map[string]any{"sessionId": "native-new-cwd"})
				case "session/prompt":
					p.replyOK(id, map[string]any{"stopReason": "end_turn"})
				}
			}), nil
		}

		srv, plug, err := NewServer(newRecoveryTestConfig(spawn))
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		defer plug.DisposeAll()
		h := plugintest.New(t, srv,
			plugintest.WithAllCapabilities(),
			plugintest.WithSessionStore("sess-cwd", map[string]any{
				SessionKeyACPSession: acpkit.PersistedSessionState{
					EngineID:                "demo",
					LaunchConfigFingerprint: launchFP,
					NativeSessionID:         "native-old-cwd",
					CanonicalCWD:            otherCWD,
					BriefingDelivered:       true,
				},
			}),
		)

		res, events, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
			TurnID:    "turn-cwd-1",
			SessionID: "sess-cwd",
			EngineID:  "demo",
			Text:      "换目录继续",
			CWD:       cwd,
		})
		if err != nil || res.StopReason != "done" {
			t.Fatalf("expected done, got res=%+v err=%v", res, err)
		}
		if resumeCalls.Load() != 0 {
			t.Fatalf("cwd mismatch must not call session/resume, calls=%d", resumeCalls.Load())
		}
		for _, ev := range events {
			if ev.Kind == "warning" && strings.Contains(ev.Text, "已失效") {
				t.Fatalf("cwd switch must not emit lost-session fallback warning: %+v", ev)
			}
		}
	})

	t.Run("fallback session prompt failure before progress keeps BriefingDelivered false", func(t *testing.T) {
		spawn := func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
			return newFakeACPProcess(804, func(p *fakeACPProcess, method string, id, _ json.RawMessage) {
				switch method {
				case "initialize":
					p.replyOK(id, initCapsWithResume())
				case "session/resume":
					p.replyErr(id, acpkit.JSONRPCResourceNotFound, "session not found")
				case "session/new":
					p.replyOK(id, map[string]any{"sessionId": "native-fb-fail"})
				case "session/prompt":
					p.crash(errors.New("eof before any output"))
				}
			}), nil
		}

		srv, plug, err := NewServer(newRecoveryTestConfig(spawn))
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		defer plug.DisposeAll()
		h := plugintest.New(t, srv,
			plugintest.WithAllCapabilities(),
			plugintest.WithSettings(map[string]any{SettingKeyDisconnectRecoveryEnabled: false}),
			plugintest.WithSessionStore("sess-fb-fail", map[string]any{
				SessionKeyACPSession: acpkit.PersistedSessionState{
					EngineID:                "demo",
					LaunchConfigFingerprint: launchFP,
					NativeSessionID:         "native-expired-2",
					CanonicalCWD:            cwd,
					BriefingDelivered:       true,
				},
			}),
		)

		res, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
			TurnID:    "turn-fb-fail-1",
			SessionID: "sess-fb-fail",
			EngineID:  "demo",
			Text:      "",
			Continue:  true,
			Briefing:  "[User] 上轮摘要",
			CWD:       cwd,
		})
		if err != nil || res.StopReason != "error" {
			t.Fatalf("expected error, got res=%+v err=%v", res, err)
		}
		raw, ok := h.SessionStoreValue("sess-fb-fail", SessionKeyACPSession)
		if !ok {
			t.Fatal("expected persisted session state")
		}
		var saved acpkit.PersistedSessionState
		if err := json.Unmarshal(raw, &saved); err != nil {
			t.Fatalf("unmarshal saved state: %v", err)
		}
		if saved.BriefingDelivered {
			t.Fatalf("failed fallback turn with zero live progress must keep BriefingDelivered=false, got %+v", saved)
		}
	})
}

func TestSettingsSaveTogglesDisconnectRecovery(t *testing.T) {
	srv, plug, err := NewServer(newRecoveryTestConfig(nil))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()
	h := plugintest.New(t, srv, plugintest.WithAllCapabilities())

	payload, err := json.Marshal(uischema.ActionEvent{
		DocumentID: "demo-settings",
		Slot:       uischema.SlotNativeSettings,
		Revision:   1,
		ActionID:   ActionSaveSettings,
		Values: map[string]json.RawMessage{
			FieldDisconnectRecoveryEnabled: json.RawMessage(`false`),
			FieldDisconnectMaxRetries:      json.RawMessage(`"retry_5"`),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: "demo-settings",
		ActionID:  ActionSaveSettings,
		Payload:   payload,
	}); err != nil {
		t.Fatalf("TriggerUIAction save settings: %v", err)
	}

	got := plug.getSettings(context.Background(), plug.Host())
	if got.DisconnectRecoveryEnabled || got.DisconnectMaxRetries != 5 {
		t.Fatalf("expected saved settings enabled=false retries=5, got %+v", got)
	}
	st := plug.buildSettingsState(context.Background(), plug.Host())
	nodes := buildSingleEnginePreferenceNodes(uiMessagesFor("zh-CN"), st)
	foundRetrySelect := false
	for _, n := range nodes {
		if n.ID == FieldDisconnectMaxRetries {
			foundRetrySelect = true
			if n.Value != "retry_5" || len(n.Options) != 5 {
				t.Fatalf("expected retry_5 preserved with 5 options, got value=%v opts=%d", n.Value, len(n.Options))
			}
		}
	}
	if !foundRetrySelect {
		t.Fatal("missing FieldDisconnectMaxRetries select node")
	}
}

func TestDisconnectAutoRecoveryClosesInFlightToolsBeforeContinue(t *testing.T) {
	var spawns atomic.Int32
	spawn := func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
		gen := spawns.Add(1)
		return newFakeACPProcess(int(900+gen), func(p *fakeACPProcess, method string, id, params json.RawMessage) {
			switch method {
			case "initialize":
				p.replyOK(id, initCapsWithResume())
			case "session/new":
				p.replyOK(id, map[string]any{"sessionId": "native-tool"})
			case "session/resume":
				p.replyOK(id, map[string]any{"sessionId": extractSessionID(params)})
			case "session/prompt":
				if gen == 1 {
					p.notify("session/update", map[string]any{
						"sessionId": "native-tool",
						"update": map[string]any{
							"sessionUpdate": "tool_call",
							"toolCallId":    "call-1",
							"title":         "bash",
							"kind":          "execute",
							"status":        "in_progress",
							"rawInput":      map[string]any{"command": "go test ./..."},
						},
					})
					time.Sleep(15 * time.Millisecond)
					p.crash(errors.New("signal: killed"))
					return
				}
				// 重连后故意复用相同 toolCallId="call-1"，验证旧工具已收口且索引已清空不会冲突。
				p.notify("session/update", map[string]any{
					"sessionId": "native-tool",
					"update": map[string]any{
						"sessionUpdate": "tool_call",
						"toolCallId":    "call-1",
						"title":         "bash",
						"kind":          "execute",
						"status":        "completed",
						"rawInput":      map[string]any{"command": "git status"},
						"rawOutput":     "clean",
					},
				})
				p.notify("session/update", map[string]any{
					"sessionId": "native-tool",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "核查完毕"},
					},
				})
				p.replyOK(id, map[string]any{"stopReason": "end_turn"})
			}
		}), nil
	}

	srv, plug, err := NewServer(newRecoveryTestConfig(spawn))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()
	h := plugintest.New(t, srv, plugintest.WithAllCapabilities())

	res, events, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		TurnID:    "turn-tool-1",
		SessionID: "sess-tool-1",
		EngineID:  "demo",
		Text:      "跑一下测试",
		CWD:       t.TempDir(),
	})
	if err != nil || res.StopReason != "done" {
		t.Fatalf("expected done, got res=%+v err=%v", res, err)
	}
	toolDoneIdx := -1
	stepStartIdx := -1
	secondDoneIdx := -1
	for i, ev := range events {
		if ev.Kind == "tool_done" && ev.ToolCallID == "call-1" && ev.IsError && toolDoneIdx < 0 {
			toolDoneIdx = i
		}
		if ev.Kind == "step_start" && toolDoneIdx >= 0 && stepStartIdx < 0 {
			stepStartIdx = i
		}
		if ev.Kind == "tool_done" && ev.ToolCallID == "call-1" && !ev.IsError && stepStartIdx >= 0 {
			secondDoneIdx = i
		}
	}
	if toolDoneIdx < 0 || stepStartIdx < 0 || secondDoneIdx < 0 {
		t.Fatalf("expected synthetic error tool_done -> step_start -> reconnected tool_done, got indices (%d,%d,%d) events=%+v", toolDoneIdx, stepStartIdx, secondDoneIdx, events)
	}
}

type failOnPromptStdinProcess struct {
	*fakeACPProcess
	failWriter io.WriteCloser
}

func (f *failOnPromptStdinProcess) Stdin() io.WriteCloser { return f.failWriter }

type zeroByteFailOnMethodWriter struct {
	inner      io.WriteCloser
	failMethod string
	failed     atomic.Bool
}

func (w *zeroByteFailOnMethodWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), w.failMethod) && w.failed.CompareAndSwap(false, true) {
		return 0, io.ErrClosedPipe
	}
	return w.inner.Write(p)
}

func (w *zeroByteFailOnMethodWriter) Close() error { return w.inner.Close() }

func TestDisconnectAutoRecoveryResendsInitialBlocksOnZeroByteWriteFailure(t *testing.T) {
	var (
		mu          sync.Mutex
		spawns      int
		promptTexts []string
	)
	spawn := func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
		mu.Lock()
		spawns++
		gen := spawns
		mu.Unlock()
		base := newFakeACPProcess(920+gen, func(p *fakeACPProcess, method string, id, params json.RawMessage) {
			switch method {
			case "initialize":
				p.replyOK(id, initCapsWithResume())
			case "session/new":
				p.replyOK(id, map[string]any{"sessionId": "native-zero-write"})
			case "session/resume":
				p.replyOK(id, map[string]any{"sessionId": extractSessionID(params)})
			case "session/prompt":
				mu.Lock()
				promptTexts = append(promptTexts, extractPromptText(params))
				mu.Unlock()
				p.notify("session/update", map[string]any{
					"sessionId": "native-zero-write",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "已收到原消息"},
					},
				})
				p.replyOK(id, map[string]any{"stopReason": "end_turn"})
			}
		})
		if gen == 1 {
			return &failOnPromptStdinProcess{
				fakeACPProcess: base,
				failWriter:     &zeroByteFailOnMethodWriter{inner: base.Stdin(), failMethod: `"session/prompt"`},
			}, nil
		}
		return base, nil
	}

	srv, plug, err := NewServer(newRecoveryTestConfig(spawn))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()
	h := plugintest.New(t, srv, plugintest.WithAllCapabilities())

	res, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		TurnID:    "turn-zero-write-1",
		SessionID: "sess-zero-write-1",
		EngineID:  "demo",
		Text:      "请迁移数据库并保留备份",
		CWD:       t.TempDir(),
	})
	if err != nil || res.StopReason != "done" {
		t.Fatalf("expected done after zero-byte write reconnect, got res=%+v err=%v", res, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if spawns != 2 {
		t.Fatalf("expected 2 spawns, got %d", spawns)
	}
	if len(promptTexts) != 1 || promptTexts[0] != "请迁移数据库并保留备份" {
		t.Fatalf("zero-byte prompt write failure must resend original user prompt, got %q", promptTexts)
	}
}

func TestDisconnectAutoRecoverySkipsUnflushedFatalQuotaNotice(t *testing.T) {
	var spawns atomic.Int32
	spawn := func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
		n := spawns.Add(1)
		return newFakeACPProcess(int(940+n), func(p *fakeACPProcess, method string, id, _ json.RawMessage) {
			switch method {
			case "initialize":
				p.replyOK(id, initCapsWithResume())
			case "session/new":
				p.replyOK(id, map[string]any{"sessionId": "native-quota"})
			case "session/prompt":
				// 故意不带结尾换行符，使配额致命通知停留在 noticeBuf 中直到进程崩溃退出。
				p.notify("session/update", map[string]any{
					"sessionId": "native-quota",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "⚠️ Individual quota reached, resets in 2h"},
					},
				})
				time.Sleep(15 * time.Millisecond)
				p.crash(errors.New("process exited"))
			}
		}), nil
	}

	srv, plug, err := NewServer(newRecoveryTestConfig(spawn))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()
	h := plugintest.New(t, srv, plugintest.WithAllCapabilities())

	res, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		TurnID:    "turn-quota-1",
		SessionID: "sess-quota-1",
		EngineID:  "demo",
		Text:      "继续分析",
		CWD:       t.TempDir(),
	})
	if err != nil || res.StopReason != "error" {
		t.Fatalf("expected error stop on fatal quota notice, got res=%+v err=%v", res, err)
	}
	if spawns.Load() != 1 {
		t.Fatalf("unflushed fatal quota notice must block auto-reconnect, got spawns=%d", spawns.Load())
	}
}

func TestDisconnectAutoRecoveryAbortsWhenApplySessionOptionsFails(t *testing.T) {
	var (
		spawns           atomic.Int32
		gen2PromptCalled atomic.Bool
	)
	spawn := func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
		gen := spawns.Add(1)
		return newFakeACPProcess(int(960+gen), func(p *fakeACPProcess, method string, id, params json.RawMessage) {
			switch method {
			case "initialize":
				p.replyOK(id, initCapsWithResume())
			case "session/new":
				p.replyOK(id, map[string]any{
					"sessionId": "native-opt-fail",
					"modes": map[string]any{
						"currentModeId": "default",
						"availableModes": []map[string]any{
							{"id": "default", "name": "Default"},
							{"id": "plan", "name": "Plan"},
						},
					},
				})
			case "session/resume":
				p.replyOK(id, map[string]any{
					"sessionId": extractSessionID(params),
					"modes": map[string]any{
						"currentModeId": "default",
						"availableModes": []map[string]any{
							{"id": "default", "name": "Default"},
							{"id": "plan", "name": "Plan"},
						},
					},
				})
			case "session/set_mode":
				if gen == 1 {
					p.replyOK(id, map[string]any{})
					return
				}
				p.replyErr(id, acpkit.JSONRPCInternalError, "cannot switch to plan mode")
			case "session/prompt":
				if gen == 1 {
					p.crash(errors.New("signal: killed"))
					return
				}
				gen2PromptCalled.Store(true)
				p.replyOK(id, map[string]any{"stopReason": "end_turn"})
			}
		}), nil
	}

	srv, plug, err := NewServer(newRecoveryTestConfig(spawn))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()
	h := plugintest.New(t, srv, plugintest.WithAllCapabilities())

	res, events, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		TurnID:    "turn-opt-fail-1",
		SessionID: "sess-opt-fail-1",
		EngineID:  "demo",
		Text:      "先给只读方案",
		ReadOnly:  true,
		CWD:       t.TempDir(),
	})
	if err != nil || res.StopReason != "error" {
		t.Fatalf("expected error when applySessionOptions fails during reconnect, got res=%+v err=%v", res, err)
	}
	if gen2PromptCalled.Load() {
		t.Fatal("must not send prompt on reconnected session when ReadOnly/Plan applySessionOptions failed")
	}
	sawReloadFailWarn := false
	for _, ev := range events {
		if ev.Kind == "warning" && strings.Contains(ev.Text, "未能恢复原原生会话上下文") {
			sawReloadFailWarn = true
		}
	}
	if !sawReloadFailWarn {
		t.Fatalf("expected reload failed warning, got events=%+v", events)
	}
}

func TestSetupDisconnectRetriesStalePooledProcess(t *testing.T) {
	var (
		mu         sync.Mutex
		spawns     int
		proc1      *fakeACPProcess
		resumedIDs []string
	)
	spawn := func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
		mu.Lock()
		spawns++
		gen := spawns
		mu.Unlock()
		p := newFakeACPProcess(980+gen, func(p *fakeACPProcess, method string, id, params json.RawMessage) {
			switch method {
			case "initialize":
				p.replyOK(id, initCapsWithResume())
			case "session/new":
				p.replyOK(id, map[string]any{"sessionId": "native-stale"})
			case "session/resume":
				sid := extractSessionID(params)
				mu.Lock()
				resumedIDs = append(resumedIDs, sid)
				mu.Unlock()
				p.replyOK(id, map[string]any{"sessionId": sid})
			case "session/prompt":
				p.notify("session/update", map[string]any{
					"sessionId": "native-stale",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": fmt.Sprintf("gen-%d-ok", gen)},
					},
				})
				p.replyOK(id, map[string]any{"stopReason": "end_turn"})
			}
		})
		if gen == 1 {
			mu.Lock()
			proc1 = p
			mu.Unlock()
		}
		return p, nil
	}

	srv, plug, err := NewServer(newRecoveryTestConfig(spawn))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()
	h := plugintest.New(t, srv, plugintest.WithAllCapabilities())
	cwd := t.TempDir()

	res1, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		TurnID: "turn-stale-1", SessionID: "sess-stale", EngineID: "demo", Text: "第一轮", CWD: cwd,
	})
	if err != nil || res1.StopReason != "done" {
		t.Fatalf("turn 1 failed: res=%+v err=%v", res1, err)
	}

	// 模拟两轮空闲期间常驻进程意外退出，但进程尚未被清理前的陈旧连接。
	mu.Lock()
	p1 := proc1
	mu.Unlock()
	p1.crash(errors.New("idle process died"))

	res2, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		TurnID: "turn-stale-2", SessionID: "sess-stale", EngineID: "demo", Text: "第二轮", CWD: cwd,
	})
	if err != nil || res2.StopReason != "done" || !strings.Contains(res2.Text, "gen-2-ok") {
		t.Fatalf("turn 2 expected transparent stale-pool recovery, got res=%+v err=%v", res2, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if spawns != 2 || len(resumedIDs) == 0 || resumedIDs[len(resumedIDs)-1] != "native-stale" {
		t.Fatalf("expected 2 spawns resuming native-stale, got spawns=%d resumed=%v", spawns, resumedIDs)
	}
}

func TestHandlePermissionMarksInterruptedWhenEntryCtxAlreadyCanceled(t *testing.T) {
	stream := newTurnStreamState("demo", context.Background(), pluginsdk.EngineTurnRun{}, EngineSpec{ID: "demo"}, EngineHooks{}, acpkit.ApprovalBridgeContext{})
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	out := stream.handlePermission(canceledCtx, acpkit.PermissionRequest{SessionID: "native-1"})
	if out.Outcome != "cancelled" {
		t.Fatalf("expected cancelled outcome, got %+v", out)
	}
	if !stream.hasPendingOrInterruptedInteraction() {
		t.Fatal("expected entry-canceled permission ctx to mark interactionInterrupted")
	}

	stream2 := newTurnStreamState("demo", context.Background(), pluginsdk.EngineTurnRun{}, EngineSpec{ID: "demo"}, EngineHooks{}, acpkit.ApprovalBridgeContext{})
	eres := stream2.handleElicitation(canceledCtx, acpkit.ElicitationRequest{SessionID: "native-1"})
	if eres.Action != "cancel" || !stream2.hasPendingOrInterruptedInteraction() {
		t.Fatalf("expected entry-canceled elicitation ctx to cancel and mark interrupted, got res=%+v interrupted=%v", eres, stream2.hasPendingOrInterruptedInteraction())
	}
}
