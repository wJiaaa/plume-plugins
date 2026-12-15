// replay_test.go 使用原生 io.Pipe 假进程驱动 testdata/replay 下全部 7 组确定性 JSONL 回放夹具，
// 端到端验证 v1/v2 握手、能力驱动恢复、PromptResponse ACK + state_update 终态机、-32000 认证期征询、
// session/load 回放防污染、MCP-over-ACP 全生命周期、form/url 征询与子会话父子路由/级联关闭。
package acpkit

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

type replayFixtureLine struct {
	Dir string          `json:"dir"`
	Msg json.RawMessage `json:"msg"`
}

func loadReplayFixture(t *testing.T, filename string) []replayFixtureLine {
	t.Helper()
	path := filepath.Join("testdata", "replay", filename)
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open replay fixture %s: %v", path, err)
	}
	defer f.Close()

	var lines []replayFixtureLine
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		trimmed := strings.TrimSpace(sc.Text())
		if trimmed == "" {
			continue
		}
		var entry replayFixtureLine
		if err := json.Unmarshal([]byte(trimmed), &entry); err != nil {
			t.Fatalf("%s:%d invalid JSON: %v", filename, lineNo, err)
		}
		if entry.Dir != "c2a" && entry.Dir != "a2c" {
			t.Fatalf("%s:%d invalid dir %q", filename, lineNo, entry.Dir)
		}
		lines = append(lines, entry)
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan replay fixture %s: %v", filename, err)
	}
	if len(lines) == 0 {
		t.Fatalf("replay fixture %s is empty", filename)
	}
	return lines
}

type replayScriptHooks struct {
	onC2A      func(lineIdx int, actual map[string]any) error
	rewriteA2C func(lineIdx int, msg map[string]any) error
	// unorderedPair 允许连续两条 c2a 帧（如并发 session/cancel 与 session/close）以任意顺序到达。
	unorderedPair map[int]bool
}

func startReplayScript(t *testing.T, proc *pipeTestProcess, entries []replayFixtureLine, hooks replayScriptHooks) <-chan error {
	t.Helper()
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- runReplayScript(proc, entries, hooks)
	}()
	return doneCh
}

func runReplayScript(proc *pipeTestProcess, entries []replayFixtureLine, hooks replayScriptHooks) error {
	sc := bufio.NewScanner(proc.stdinR)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	readNext := func() (map[string]any, error) {
		if !sc.Scan() {
			if err := sc.Err(); err != nil {
				return nil, fmt.Errorf("read client stdin: %w", err)
			}
			return nil, io.EOF
		}
		var got map[string]any
		if err := json.Unmarshal(sc.Bytes(), &got); err != nil {
			return nil, fmt.Errorf("unmarshal client frame %q: %w", sc.Text(), err)
		}
		return got, nil
	}

	idMap := map[string]any{}
	matchC2A := func(idx int, expected map[string]any, actual map[string]any) error {
		expMethod, _ := expected["method"].(string)
		gotMethod, _ := actual["method"].(string)
		if expMethod != gotMethod {
			return fmt.Errorf("line %d: method got %q, want %q (frame=%v)", idx+1, gotMethod, expMethod, actual)
		}
		if expID, hasExpID := expected["id"]; hasExpID && expMethod != "" {
			gotID, hasGotID := actual["id"]
			if !hasGotID {
				return fmt.Errorf("line %d: expected request id for %q", idx+1, expMethod)
			}
			idMap[fmt.Sprint(expID)] = gotID
		}
		if expMethod == "" {
			if expID, hasExpID := expected["id"]; hasExpID && fmt.Sprint(actual["id"]) != fmt.Sprint(expID) {
				return fmt.Errorf("line %d: client response id got %v, want %v", idx+1, actual["id"], expID)
			}
		}
		if hooks.onC2A != nil {
			if err := hooks.onC2A(idx, actual); err != nil {
				return fmt.Errorf("line %d hook failed: %w", idx+1, err)
			}
		}
		return nil
	}

	for i := 0; i < len(entries); i++ {
		var msg map[string]any
		if err := json.Unmarshal(entries[i].Msg, &msg); err != nil {
			return fmt.Errorf("line %d bad fixture msg: %w", i+1, err)
		}
		if entries[i].Dir == "c2a" {
			if hooks.unorderedPair[i] && i+1 < len(entries) && entries[i+1].Dir == "c2a" {
				var msg2 map[string]any
				if err := json.Unmarshal(entries[i+1].Msg, &msg2); err != nil {
					return fmt.Errorf("line %d bad fixture msg: %w", i+2, err)
				}
				gotA, err := readNext()
				if err != nil {
					return fmt.Errorf("line %d-%d first frame: %w", i+1, i+2, err)
				}
				gotB, err := readNext()
				if err != nil {
					return fmt.Errorf("line %d-%d second frame: %w", i+1, i+2, err)
				}
				m1, _ := msg["method"].(string)
				if gotMethod, _ := gotA["method"].(string); gotMethod == m1 {
					if err := matchC2A(i, msg, gotA); err != nil {
						return err
					}
					if err := matchC2A(i+1, msg2, gotB); err != nil {
						return err
					}
				} else {
					if err := matchC2A(i, msg, gotB); err != nil {
						return err
					}
					if err := matchC2A(i+1, msg2, gotA); err != nil {
						return err
					}
				}
				i++
				continue
			}
			actual, err := readNext()
			if err != nil {
				return fmt.Errorf("line %d (%s): %w", i+1, entries[i].Dir, err)
			}
			if err := matchC2A(i, msg, actual); err != nil {
				return err
			}
			continue
		}

		// a2c: 映射客户端实际出站请求 ID 后写入 stdout。
		if _, hasMethod := msg["method"]; !hasMethod {
			if expID, hasID := msg["id"]; hasID {
				if actualID, ok := idMap[fmt.Sprint(expID)]; ok {
					msg["id"] = actualID
				}
			}
		}
		if hooks.rewriteA2C != nil {
			if err := hooks.rewriteA2C(i, msg); err != nil {
				return fmt.Errorf("line %d rewrite failed: %w", i+1, err)
			}
		}
		raw, err := json.Marshal(msg)
		if err != nil {
			return fmt.Errorf("line %d marshal a2c: %w", i+1, err)
		}
		if _, err := proc.stdoutW.Write(append(raw, '\n')); err != nil {
			return fmt.Errorf("line %d write a2c: %w", i+1, err)
		}
	}
	return nil
}

func assertReplayDone(t *testing.T, doneCh <-chan error) {
	t.Helper()
	select {
	case err := <-doneCh:
		if err != nil {
			t.Fatalf("replay script failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for replay script completion")
	}
}

func TestReplayFixturesAllCovered(t *testing.T) {
	dirEntries, err := os.ReadDir(filepath.Join("testdata", "replay"))
	if err != nil {
		t.Fatalf("readdir testdata/replay: %v", err)
	}
	var got []string
	for _, de := range dirEntries {
		if !de.IsDir() && strings.HasSuffix(de.Name(), ".jsonl") {
			got = append(got, de.Name())
		}
	}
	sort.Strings(got)
	want := []string{
		"v1_agy_resume_and_turn.jsonl",
		"v1_load_replay_guard.jsonl",
		"v2_auth_and_pre_session_elicitation.jsonl",
		"v2_child_session_routing_and_cascade.jsonl",
		"v2_elicitation_form_and_url.jsonl",
		"v2_mcp_over_acp.jsonl",
		"v2_state_machine_turn.jsonl",
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("replay fixtures mismatch:\ngot:  %v\nwant: %v", got, want)
	}
}

func TestReplayV1AgyResumeAndTurn(t *testing.T) {
	entries := loadReplayFixture(t, "v1_agy_resume_and_turn.jsonl")
	proc := newPipeTestProcess()
	defer proc.Kill()

	var permOptionSent string
	doneCh := startReplayScript(t, proc, entries, replayScriptHooks{
		onC2A: func(idx int, actual map[string]any) error {
			if idx == 8 { // line 9: permission response
				res, _ := actual["result"].(map[string]any)
				out, _ := res["outcome"].(map[string]any)
				permOptionSent, _ = out["optionId"].(string)
				if out["outcome"] != "selected" || permOptionSent != "allow_once" {
					return fmt.Errorf("expected allow_once (never allow_always), got %+v", out)
				}
			}
			return nil
		},
	})

	rpcClient, err := NewRPCClient(RPCClientOptions{Process: proc})
	if err != nil {
		t.Fatal(err)
	}
	tracker := NewToolCallTracker()
	actor := &fakeTurnActor{approveRes: pluginsdk.ApproveResult{Decision: pluginsdk.ApproveDecisionAlwaysAllow}}
	var textBuf strings.Builder
	var textMu sync.Mutex

	conn, err := NewConnection(ConnectionOptions{
		RPC:        rpcClient,
		ClientInfo: ClientInfo{Name: "plume", Version: "0.3.0", Title: "Plume"},
		Handlers: ConnectionHandlers{
			OnSessionUpdate: func(_ string, upd RawSessionUpdate) {
				kind := strings.ToLower(strings.TrimSpace(firstStringMap(upd, "sessionUpdate", "type")))
				switch kind {
				case "tool_call", "tool_call_update":
					tracker.ApplyRawUpdate(upd)
				case "agent_message_chunk":
					for _, cb := range ExtractContentBlocks(upd) {
						textMu.Lock()
						textBuf.WriteString(FormatContentBlockText(cb))
						textMu.Unlock()
					}
				}
			},
			OnPermission: func(ctx context.Context, req PermissionRequest) PermissionOutcome {
				return BridgePermission(ctx, actor, req, ApprovalBridgeContext{
					Tracker:      tracker,
					WorkspaceCWD: "/workspace/demo",
				})
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Dispose("done", nil)

	initRes, err := conn.Initialize(context.Background(), 2*time.Second)
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if initRes.ProtocolVersion != 1 || initRes.NegotiatedV2 || !conn.SupportsSessionResume() || !conn.SupportsAdditionalDirectories() || !conn.MCPCapabilities().HTTP {
		t.Fatalf("unexpected v1 agy init result: %+v", initRes)
	}

	est, err := EstablishSession(context.Background(), conn, EstablishSessionInput{
		CWD:                   "/workspace/demo",
		AdditionalDirectories: []string{"/workspace/extra"},
		HostMCPServers:        []pluginapi.EngineMCPServer{{Name: "plume", URL: "http://127.0.0.1:49152/mcp/demo", Headers: map[string]string{"Authorization": "Bearer synthetic-test-token"}}},
		PrevState:             &PersistedSessionState{NativeSessionID: "agy-sess-1001", CanonicalCWD: "/workspace/demo", AdditionalDirectories: []string{"/workspace/extra"}},
		Meta:                  map[string]any{"antigravity": map[string]any{"systemPrompt": map[string]any{"append": "Follow workspace rules."}}},
		Timeout:               2 * time.Second,
	})
	if err != nil || est.Action != "resumed" || est.MCPTier != MCPTierHTTP {
		t.Fatalf("EstablishSession got (%+v, %v)", est, err)
	}

	turnRes, err := conn.RunPromptTurn(context.Background(), "agy-sess-1001", []ContentBlock{{Type: ContentTypeText, Text: "Inspect config and check security"}}, nil, 2*time.Second)
	if err != nil {
		t.Fatalf("RunPromptTurn: %v", err)
	}
	assertReplayDone(t, doneCh)

	if turnRes.StopReason != "end_turn" || turnRes.Usage == nil || turnRes.Usage.TotalTokens != 180 {
		t.Fatalf("unexpected v1 turn result: %+v", turnRes)
	}
	req := actor.lastApproveReq()
	if req == nil || !req.ForceHuman || req.Op != pluginsdk.ApproveOpBash || req.Command != "cat /workspace/demo/.env" {
		t.Fatalf("expected ForceHuman bash approval for agy.security.warning, got %+v", req)
	}
	if permOptionSent != "allow_once" {
		t.Fatalf("expected allow_once reply, got %q", permOptionSent)
	}
	textMu.Lock()
	gotText := textBuf.String()
	textMu.Unlock()
	if !strings.Contains(gotText, "Checking repository files...") || !strings.Contains(gotText, "Done inspecting config.") {
		t.Fatalf("unexpected streamed text: %q", gotText)
	}
}

func TestReplayV2StateMachineTurn(t *testing.T) {
	entries := loadReplayFixture(t, "v2_state_machine_turn.jsonl")
	proc := newPipeTestProcess()
	defer proc.Kill()

	doneCh := startReplayScript(t, proc, entries, replayScriptHooks{
		onC2A: func(idx int, actual map[string]any) error {
			switch idx {
			case 4: // line 5: boolean config option
				params, _ := actual["params"].(map[string]any)
				if params["type"] != "boolean" || params["value"] != true {
					return fmt.Errorf("expected boolean config option value=true, got %+v", params)
				}
			case 12: // line 13: permission response
				res, _ := actual["result"].(map[string]any)
				out, _ := res["outcome"].(map[string]any)
				if out["outcome"] != "selected" || out["optionId"] != "allow_once" {
					return fmt.Errorf("expected allow_once response, got %+v", out)
				}
			}
			return nil
		},
	})

	rpcClient, err := NewRPCClient(RPCClientOptions{Process: proc})
	if err != nil {
		t.Fatal(err)
	}
	tracker := NewToolCallTracker()
	actor := &fakeTurnActor{approveRes: pluginsdk.ApproveResult{Decision: pluginsdk.ApproveDecisionAllowOnce}}
	var usageMu sync.Mutex
	var gotUsage UsageUpdate

	conn, err := NewConnection(ConnectionOptions{
		RPC:        rpcClient,
		ClientInfo: ClientInfo{Name: "plume", Version: "0.3.0", Title: "Plume"},
		Handlers: ConnectionHandlers{
			OnSessionUpdate: func(_ string, upd RawSessionUpdate) {
				kind := strings.ToLower(strings.TrimSpace(firstStringMap(upd, "sessionUpdate", "type")))
				switch kind {
				case "tool_call", "tool_call_update":
					tracker.ApplyRawUpdate(upd)
				case "usage_update":
					if u, ok := ExtractUsageUpdate(upd); ok {
						usageMu.Lock()
						gotUsage = u
						usageMu.Unlock()
					}
				}
			},
			OnPermission: func(ctx context.Context, req PermissionRequest) PermissionOutcome {
				return BridgePermission(ctx, actor, req, ApprovalBridgeContext{
					Tracker:      tracker,
					WorkspaceCWD: "/workspace/demo",
				})
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Dispose("done", nil)

	initRes, err := conn.Initialize(context.Background(), 2*time.Second)
	if err != nil || !initRes.NegotiatedV2 || !conn.MCPCapabilities().ACP || !conn.MCPCapabilities().Stdio {
		t.Fatalf("unexpected v2 init: (%+v, %v)", initRes, err)
	}
	sessRes, err := conn.SessionNew(context.Background(), SessionNewParams{
		CWD:                   "/workspace/demo",
		AdditionalDirectories: []string{"/workspace/extra"},
		MCPServers:            []MCPServer{NewHTTPMCPServer("plume", "http://127.0.0.1:49152/mcp/demo", nil)},
	}, 2*time.Second)
	if err != nil || sessRes.SessionID != "v2-sess-2001" {
		t.Fatalf("SessionNew got (%+v, %v)", sessRes, err)
	}
	updatedOpts, err := conn.ApplyConfigOptionsOrdered(context.Background(), sessRes.SessionID, []ConfigOptionSetValue{
		NewBoolConfigValue("thinking", true),
	}, sessRes.ConfigOptions, 2*time.Second)
	if err != nil || len(updatedOpts) != 2 || !updatedOpts[1].BoolValue() {
		t.Fatalf("ApplyConfigOptionsOrdered got (%+v, %v)", updatedOpts, err)
	}

	turnRes, err := conn.RunPromptTurn(context.Background(), sessRes.SessionID, []ContentBlock{
		{Type: ContentTypeText, Text: "Run unit tests"},
		{Type: ContentTypeResourceLink, Name: "README.md", URI: "file:///workspace/demo/README.md", MimeType: "text/markdown"},
	}, nil, 2*time.Second)
	if err != nil {
		t.Fatalf("RunPromptTurn: %v", err)
	}
	assertReplayDone(t, doneCh)

	if turnRes.StopReason != "end_turn" || turnRes.Usage == nil || turnRes.Usage.TotalTokens != 320 || turnRes.Usage.CachedReadTokens != 50 {
		t.Fatalf("unexpected v2 state_update turn result: %+v", turnRes)
	}
	req := actor.lastApproveReq()
	if req == nil || req.Op != pluginsdk.ApproveOpBash || req.Command != "go test ./..." || len(req.Paths) != 1 || req.Paths[0] != "/workspace/demo/main_test.go" {
		t.Fatalf("expected merged ToolCallTracker location + v2 command subject, got %+v", req)
	}
	usageMu.Lock()
	u := gotUsage
	usageMu.Unlock()
	if u.Used != 4200 || u.Size != 128000 || FormatUsageCost(u.Cost) != "USD 0.0084" {
		t.Fatalf("unexpected usage_update: %+v", u)
	}
}

func TestReplayV2AuthAndPreSessionElicitation(t *testing.T) {
	entries := loadReplayFixture(t, "v2_auth_and_pre_session_elicitation.jsonl")
	proc := newPipeTestProcess()
	defer proc.Kill()

	doneCh := startReplayScript(t, proc, entries, replayScriptHooks{
		onC2A: func(idx int, actual map[string]any) error {
			if idx == 7 { // line 8: elicitation/create url accept response
				res, _ := actual["result"].(map[string]any)
				if res["action"] != "accept" {
					return fmt.Errorf("expected accept on url elicitation complete, got %+v", res)
				}
			}
			return nil
		},
	})

	rpcClient, err := NewRPCClient(RPCClientOptions{Process: proc})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := NewConnection(ConnectionOptions{
		RPC:        rpcClient,
		ClientInfo: ClientInfo{Name: "plume", Version: "0.3.0"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Dispose("done", nil)

	initRes, err := conn.Initialize(context.Background(), 2*time.Second)
	if err != nil || len(initRes.AuthMethods) != 2 {
		t.Fatalf("Initialize got (%+v, %v)", initRes, err)
	}
	// 严格排斥 terminal 认证方式发往协议 auth/login。
	if _, err := conn.AuthLogin(context.Background(), initRes.AuthMethods[0], nil, time.Second); err == nil {
		t.Fatal("AuthLogin must reject terminal auth method locally")
	}

	// 绑定认证期（无 sessionId）请求作用域征询（requestId="3" 对应自动重试触发的 auth/login）。
	unreg := conn.ElicitationRouter().BindRequestScope("3", func(ctx context.Context, req ElicitationRequest) ElicitationResult {
		prompt := BuildURLElicitationPrompt(req, "")
		if !prompt.HasClickableAction || prompt.ActionURL != "https://auth.example.test/device?code=DEMO-1234" {
			return ElicitationResult{Action: "decline"}
		}
		<-ctx.Done()
		return ElicitationResult{Action: "cancel"}
	})
	defer unreg()

	// EstablishSession 首次 session/new 收 -32000 后自动跳过 terminal、选 agent 方式 auth/login 并重试成功。
	est, err := EstablishSession(context.Background(), conn, EstablishSessionInput{
		CWD:     "/workspace/demo",
		Timeout: 2 * time.Second,
	})
	if err != nil || est.Action != "created" || est.Session.SessionID != "v2-sess-auth-1" {
		t.Fatalf("EstablishSession auto-auth retry got (%+v, %v)", est, err)
	}
	assertReplayDone(t, doneCh)
}

func TestReplayV1LoadReplayGuard(t *testing.T) {
	entries := loadReplayFixture(t, "v1_load_replay_guard.jsonl")
	proc := newPipeTestProcess()
	defer proc.Kill()

	doneCh := startReplayScript(t, proc, entries, replayScriptHooks{})
	pool, err := NewSharedServerPool(PoolOptions{
		Spawn: func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
			return proc, nil
		},
		DisableIdleTimeout: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.DisposeAll()

	entry, err := pool.Acquire(context.Background(), "replay-v1-load", enginekit.ProcessSpec{Binary: "v1-loader"})
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}

	var mu sync.Mutex
	var texts []string
	var toolIDs []string
	configUpdated := false

	unreg, setPhase, err := pool.PreRegisterSession("replay-v1-load", "v1-sess-4001", SessionHandlers{
		OnSessionUpdate: func(upd RawSessionUpdate) {
			kind := strings.ToLower(strings.TrimSpace(firstStringMap(upd, "sessionUpdate", "type")))
			mu.Lock()
			defer mu.Unlock()
			switch kind {
			case "agent_message_chunk":
				for _, cb := range ExtractContentBlocks(upd) {
					texts = append(texts, FormatContentBlockText(cb))
				}
			case "tool_call", "tool_call_update":
				toolIDs = append(toolIDs, firstStringMap(upd, "toolCallId"))
			case "config_option_update":
				configUpdated = true
			}
		},
	}, SessionPhaseReplaying)
	if err != nil {
		t.Fatalf("PreRegisterSession: %v", err)
	}
	defer unreg()

	est, err := EstablishSession(context.Background(), entry.Conn, EstablishSessionInput{
		CWD:       "/workspace/demo",
		PrevState: &PersistedSessionState{NativeSessionID: "v1-sess-4001", CanonicalCWD: "/workspace/demo"},
		Timeout:   2 * time.Second,
		OnBeforeRecovery: func(_ string) func() {
			setPhase(SessionPhaseReplaying)
			return func() { setPhase(SessionPhaseLive) }
		},
	})
	if err != nil || est.Action != "loaded" {
		t.Fatalf("EstablishSession load got (%+v, %v)", est, err)
	}

	turnRes, err := entry.Conn.RunPromptTurn(context.Background(), "v1-sess-4001", []ContentBlock{{Type: ContentTypeText, Text: "Reply with live text"}}, nil, 2*time.Second)
	if err != nil || turnRes.StopReason != "end_turn" {
		t.Fatalf("RunPromptTurn got (%+v, %v)", turnRes, err)
	}
	assertReplayDone(t, doneCh)

	mu.Lock()
	defer mu.Unlock()
	if !configUpdated {
		t.Fatal("config_option_update during session/load replay must be preserved")
	}
	if len(toolIDs) != 0 {
		t.Fatalf("historical tool_call leaked through replay guard: %v", toolIDs)
	}
	joined := strings.Join(texts, "")
	if strings.Contains(joined, "HISTORICAL_REPLAY_TEXT_MUST_NOT_POLLUTE") || !strings.Contains(joined, "LIVE_TURN_REPLY") {
		t.Fatalf("replay guard text mismatch: %q", joined)
	}
}

func TestReplayV2MCPOverACP(t *testing.T) {
	entries := loadReplayFixture(t, "v2_mcp_over_acp.jsonl")
	proc := newPipeTestProcess()
	defer proc.Kill()

	var httpMu sync.Mutex
	var seenMethods []string
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		httpMu.Lock()
		seenMethods = append(seenMethods, body.Method)
		httpMu.Unlock()
		if body.ID == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch body.Method {
		case "tools/list":
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"plume_search","description":"Search docs","inputSchema":{"type":"object"}}]}}`)
		case "tools/call":
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"matched 2 docs"}],"isError":false}}`)
		default:
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":0,"result":{}}`)
		}
	}))
	defer mcpSrv.Close()

	var idMu sync.Mutex
	var registeredServerID, activeConnID string
	var connRef *Connection
	var verifiedDuringCall bool

	doneCh := startReplayScript(t, proc, entries, replayScriptHooks{
		onC2A: func(idx int, actual map[string]any) error {
			switch idx {
			case 2: // line 3: session/new carrying dynamically registered serverId
				params, _ := actual["params"].(map[string]any)
				servers, _ := params["mcpServers"].([]any)
				if len(servers) != 1 {
					return fmt.Errorf("expected 1 acp mcpServer, got %+v", servers)
				}
				srvObj, _ := servers[0].(map[string]any)
				idMu.Lock()
				registeredServerID, _ = srvObj["serverId"].(string)
				idMu.Unlock()
			case 5: // line 6: mcp/connect response carrying dynamic connectionId
				res, _ := actual["result"].(map[string]any)
				idMu.Lock()
				activeConnID, _ = res["connectionId"].(string)
				idMu.Unlock()
				if activeConnID == "" {
					return errors.New("mcp/connect returned empty connectionId")
				}
			case 10: // line 11: tools/call response
				idMu.Lock()
				cid := activeConnID
				c := connRef
				idMu.Unlock()
				if c != nil && c.MCPBridge().IsVerifiedConnection(cid) {
					verifiedDuringCall = true
				}
			}
			return nil
		},
		rewriteA2C: func(idx int, msg map[string]any) error {
			params, _ := msg["params"].(map[string]any)
			if params == nil {
				return nil
			}
			idMu.Lock()
			sid, cid := registeredServerID, activeConnID
			idMu.Unlock()
			if idx == 4 && sid != "" { // line 5: mcp/connect
				params["serverId"] = sid
			}
			if (idx == 6 || idx == 8 || idx == 9 || idx == 11) && cid != "" {
				params["connectionId"] = cid
			}
			return nil
		},
	})

	rpcClient, err := NewRPCClient(RPCClientOptions{Process: proc})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := NewConnection(ConnectionOptions{
		RPC:        rpcClient,
		ClientInfo: ClientInfo{Name: "plume", Version: "0.3.0"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Dispose("done", nil)
	idMu.Lock()
	connRef = conn
	idMu.Unlock()

	if _, err := conn.Initialize(context.Background(), 2*time.Second); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	est, err := EstablishSession(context.Background(), conn, EstablishSessionInput{
		CWD:            "/workspace/demo",
		HostMCPServers: []pluginapi.EngineMCPServer{{Name: "plume", URL: mcpSrv.URL + "/mcp"}},
		Timeout:        2 * time.Second,
	})
	if err != nil || est.MCPTier != MCPTierACP {
		t.Fatalf("EstablishSession MCPTierACP got (%+v, %v)", est, err)
	}
	assertReplayDone(t, doneCh)

	idMu.Lock()
	cid := activeConnID
	idMu.Unlock()
	if !verifiedDuringCall {
		t.Fatal("expected IsVerifiedConnection=true while MCP-over-ACP connection active")
	}
	if conn.MCPBridge().IsVerifiedConnection(cid) {
		t.Fatal("expected IsVerifiedConnection=false after mcp/disconnect")
	}
	httpMu.Lock()
	gotMethods := append([]string(nil), seenMethods...)
	httpMu.Unlock()
	if strings.Join(gotMethods, ",") != "tools/list,notifications/initialized,tools/call" {
		t.Fatalf("unexpected loopback MCP calls: %v", gotMethods)
	}
}

func TestReplayV2ElicitationFormAndURL(t *testing.T) {
	entries := loadReplayFixture(t, "v2_elicitation_form_and_url.jsonl")
	proc := newPipeTestProcess()
	defer proc.Kill()

	doneCh := startReplayScript(t, proc, entries, replayScriptHooks{
		onC2A: func(idx int, actual map[string]any) error {
			switch idx {
			case 9: // line 10: form accept with typed content
				res, _ := actual["result"].(map[string]any)
				content, _ := res["content"].(map[string]any)
				if res["action"] != "accept" || content["q1"] != "v0.3.0" || intFromAny(content["q2"]) != 3 ||
					content["q3"] != true || content["q4"] != "stable" {
					return fmt.Errorf("unexpected form elicitation response: %+v", res)
				}
			case 12: // line 13: url accept after elicitation/complete
				res, _ := actual["result"].(map[string]any)
				if res["action"] != "accept" {
					return fmt.Errorf("expected url accept, got %+v", res)
				}
			}
			return nil
		},
	})

	rpcClient, err := NewRPCClient(RPCClientOptions{Process: proc})
	if err != nil {
		t.Fatal(err)
	}
	formActor := &fakeTurnActor{
		askQueue: []pluginsdk.AskHumanResult{
			{Answered: true, Answer: "v0.3.0"},
			{Answered: true, Answer: "3"},
			{Answered: true, Answer: "true"},
			{Answered: true, Answer: "Stable"},
		},
	}
	var conn *Connection
	conn, err = NewConnection(ConnectionOptions{
		RPC:        rpcClient,
		ClientInfo: ClientInfo{Name: "plume", Version: "0.3.0"},
		Handlers: ConnectionHandlers{
			OnElicitation: func(ctx context.Context, req ElicitationRequest) ElicitationResult {
				return conn.ElicitationRouter().Track(ctx, req, func(tctx context.Context, r ElicitationRequest) ElicitationResult {
					if r.Mode == ElicitationModeURL {
						<-tctx.Done()
						return ElicitationResult{Action: "cancel"}
					}
					return BridgeElicitation(tctx, formActor, r)
				})
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Dispose("done", nil)

	if _, err := conn.Initialize(context.Background(), 2*time.Second); err != nil {
		t.Fatal(err)
	}
	sessRes, err := conn.SessionNew(context.Background(), SessionNewParams{CWD: "/workspace/demo"}, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	turnRes, err := conn.RunPromptTurn(context.Background(), sessRes.SessionID, []ContentBlock{{Type: ContentTypeText, Text: "Prepare release"}}, nil, 2*time.Second)
	if err != nil || turnRes.StopReason != "end_turn" || turnRes.Usage == nil || turnRes.Usage.TotalTokens != 90 {
		t.Fatalf("unexpected elicitation turn result: (%+v, %v)", turnRes, err)
	}
	assertReplayDone(t, doneCh)
}

func TestReplayV2ChildSessionRoutingAndCascade(t *testing.T) {
	entries := loadReplayFixture(t, "v2_child_session_routing_and_cascade.jsonl")
	proc := newPipeTestProcess()
	defer proc.Kill()

	permHandledCh := make(chan struct{}, 1)
	doneCh := startReplayScript(t, proc, entries, replayScriptHooks{
		unorderedPair: map[int]bool{11: true}, // line 12 session/cancel 与 line 13 session/close 并发发送
		onC2A: func(idx int, actual map[string]any) error {
			if idx == 10 { // line 11: child permission response
				res, _ := actual["result"].(map[string]any)
				out, _ := res["outcome"].(map[string]any)
				if out["outcome"] != "selected" || out["optionId"] != "allow_once" {
					return fmt.Errorf("expected allow_once for child permission, got %+v", out)
				}
				select {
				case permHandledCh <- struct{}{}:
				default:
				}
			}
			return nil
		},
	})

	pool, err := NewSharedServerPool(PoolOptions{
		Spawn: func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
			return proc, nil
		},
		DisableIdleTimeout: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.DisposeAll()

	entry, err := pool.Acquire(context.Background(), "replay-child", enginekit.ProcessSpec{Binary: "multi-session-agent"})
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	sessRes, err := entry.Conn.SessionNew(context.Background(), SessionNewParams{CWD: "/workspace/demo"}, 2*time.Second)
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}

	var mu sync.Mutex
	var parentToolUpdates int
	var childToolUpdates int
	var gotChildLabel string
	actor := &fakeTurnActor{approveRes: pluginsdk.ApproveResult{Decision: pluginsdk.ApproveDecisionAllowOnce}}

	unreg, err := pool.RegisterSession("replay-child", sessRes.SessionID, SessionHandlers{
		OnNotification: func(method string, params json.RawMessage) {
			if act, ok := (BaseDialect{}).ParseChildUpdate(method, params); ok {
				pool.RegisterChildSession("replay-child", sessRes.SessionID, act.ChildID, act.Label)
			}
		},
		OnSessionUpdate: func(upd RawSessionUpdate) {
			if firstStringMap(upd, "sessionUpdate") == "tool_call_update" {
				mu.Lock()
				parentToolUpdates++
				mu.Unlock()
			}
		},
		OnChildSessionUpdate: func(childID, label string, upd RawSessionUpdate) {
			mu.Lock()
			if childID == "v2-child-7001a" && firstStringMap(upd, "sessionUpdate") == "tool_call_update" {
				childToolUpdates++
				gotChildLabel = label
			}
			mu.Unlock()
		},
		OnPermission: func(ctx context.Context, req PermissionRequest) PermissionOutcome {
			return BridgePermission(ctx, actor, req, ApprovalBridgeContext{WorkspaceCWD: "/workspace/demo"})
		},
	})
	if err != nil {
		t.Fatalf("RegisterSession: %v", err)
	}
	defer unreg()

	turnDone := make(chan struct{})
	var turnRes PromptResult
	var turnErr error
	go func() {
		defer close(turnDone)
		turnRes, turnErr = entry.Conn.RunPromptTurn(context.Background(), sessRes.SessionID, []ContentBlock{{Type: ContentTypeText, Text: "Spawn a child agent to audit tests"}}, nil, 3*time.Second)
	}()

	select {
	case <-permHandledCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for child permission roundtrip")
	}

	if !pool.CancelSessionWithCascade(context.Background(), "replay-child", sessRes.SessionID, turnDone, 2*time.Second) {
		t.Fatal("expected CancelSessionWithCascade to converge cleanly")
	}
	<-turnDone
	assertReplayDone(t, doneCh)

	if turnErr != nil || turnRes.StopReason != "cancelled" {
		t.Fatalf("expected cancelled turn result, got (%+v, %v)", turnRes, turnErr)
	}
	mu.Lock()
	pTools, cTools, cLabel := parentToolUpdates, childToolUpdates, gotChildLabel
	mu.Unlock()
	if pTools != 0 || cTools != 1 || cLabel != "Audit Worker" {
		t.Fatalf("child update isolation failed: parentTools=%d childTools=%d label=%q", pTools, cTools, cLabel)
	}
	req := actor.lastApproveReq()
	if req == nil || !strings.HasPrefix(req.Title, "[Subagent: Audit Worker]") || !strings.Contains(string(req.Details), `"subagentId":"v2-child-7001a"`) {
		t.Fatalf("expected child permission routed with [Subagent: Audit Worker], got %+v", req)
	}
}
