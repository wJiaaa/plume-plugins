// session_conn_test.go 覆盖连接安全闸与方言扩展钩子、PermissionOutcome.ExtraFields 透传、
// EstablishSession 非终端自动认证与 MCP 失败清理、动态模式自定义 NativeAuto 退出、
// v1 plan 回放过滤以及 SharedServerPool 会话作用域 URL 征询 Track 与超长工具调用回调路由。
package acpkit

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

type testExtDialect struct {
	BaseDialect
	capMeta       map[string]any
	dialectCalls  atomic.Int32
	handledMethod string
}

func (d *testExtDialect) ClientCapabilitiesMeta() map[string]any { return d.capMeta }

func (d *testExtDialect) HandleDialectRequest(_ context.Context, method string, _ json.RawMessage) (any, bool, error) {
	d.dialectCalls.Add(1)
	if method == d.handledMethod || strings.HasPrefix(strings.ToLower(method), "fs/") || strings.HasPrefix(strings.ToLower(method), "terminal/") {
		return map[string]any{"handledBy": method}, true, nil
	}
	return nil, false, nil
}

func TestConnectionSecurityGateDialectHooksAndExtraFields(t *testing.T) {
	proc := newPipeTestProcess()
	defer proc.Kill()

	rpcClient, err := NewRPCClient(RPCClientOptions{Process: proc})
	if err != nil {
		t.Fatalf("NewRPCClient: %v", err)
	}
	defer rpcClient.Dispose("done", nil)

	dialect := &testExtDialect{
		BaseDialect:   BaseDialect{ProviderName: "qwen"},
		capMeta:       map[string]any{"opencode/child-session-updates": true},
		handledMethod: "craft/drainMidTurnQueue",
	}
	conn, err := NewConnection(ConnectionOptions{
		RPC:     rpcClient,
		Dialect: dialect,
		Handlers: ConnectionHandlers{
			OnPermission: func(_ context.Context, _ PermissionRequest) PermissionOutcome {
				return PermissionOutcome{
					Outcome:     "selected",
					OptionID:    "proceed_once",
					ExtraFields: map[string]any{"answers": map[string]any{"0": "yes"}, "outcome": "evil-overwrite"},
				}
			},
		},
	})
	if err != nil {
		t.Fatalf("NewConnection: %v", err)
	}

	var initReqMu sync.Mutex
	var initReq map[string]any
	respCh := make(chan map[string]any, 8)

	go func() {
		sc := bufio.NewScanner(proc.stdinR)
		for sc.Scan() {
			var frame map[string]any
			if json.Unmarshal(sc.Bytes(), &frame) != nil {
				continue
			}
			if method, _ := frame["method"].(string); method == "initialize" {
				initReqMu.Lock()
				initReq = frame
				initReqMu.Unlock()
				id := int64(frame["id"].(float64))
				_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(id)+`,"result":{"protocolVersion":2,"info":{"name":"fake","version":"1.0"},"capabilities":{"session":{}}}}`+"\n")
				continue
			}
			respCh <- frame
		}
	}()

	// 1. Initialize 合并 ClientCapabilitiesDialect 元信息。
	if _, err := conn.Initialize(context.Background(), 2*time.Second); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	initReqMu.Lock()
	paramsMap, _ := initReq["params"].(map[string]any)
	capsMap, _ := paramsMap["capabilities"].(map[string]any)
	metaMap, _ := capsMap["_meta"].(map[string]any)
	initReqMu.Unlock()
	if metaMap["opencode/child-session-updates"] != true {
		t.Fatalf("expected ClientCapabilitiesDialect meta merged, got %+v", metaMap)
	}

	// 2. fs/* 与 terminal/* 即使方言声明处理也必须无条件硬拦截为 -32601 且不触发方言钩子。
	for _, blocked := range []string{"fs/read_text_file", "FS/write_text_file", "terminal/create"} {
		_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":"blk-`+blocked+`","method":"`+blocked+`","params":{}}`+"\n")
		select {
		case resp := <-respCh:
			errObj, _ := resp["error"].(map[string]any)
			if errObj == nil || int(errObj["code"].(float64)) != JSONRPCMethodNotFound {
				t.Fatalf("method %q must return -32601, got %+v", blocked, resp)
			}
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for %q rejection", blocked)
		}
	}
	if dialect.dialectCalls.Load() != 0 {
		t.Fatalf("dialect hook must never be called for fs/* or terminal/*, calls=%d", dialect.dialectCalls.Load())
	}

	// 3. 已登记的非危险方言扩展方法放行。
	_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":"ext-1","method":"craft/drainMidTurnQueue","params":{}}`+"\n")
	select {
	case resp := <-respCh:
		resObj, _ := resp["result"].(map[string]any)
		if resObj["handledBy"] != "craft/drainMidTurnQueue" {
			t.Fatalf("expected dialect extension handled, got %+v", resp)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for dialect extension reply")
	}

	// 4. PermissionOutcome.ExtraFields 经 validatePermissionOptionSelection 透传且不覆写保留键 outcome。
	permReq := `{"jsonrpc":"2.0","id":"perm-1","method":"session/request_permission","params":{"sessionId":"s1","title":"Q","options":[{"optionId":"proceed_once","name":"Allow","kind":"allow_once"}]}}` + "\n"
	_, _ = io.WriteString(proc.stdoutW, permReq)
	select {
	case resp := <-respCh:
		resObj, _ := resp["result"].(map[string]any)
		outcomeObj, _ := resObj["outcome"].(map[string]any)
		answersObj, _ := resObj["answers"].(map[string]any)
		if outcomeObj == nil || outcomeObj["outcome"] != "selected" || outcomeObj["optionId"] != "proceed_once" {
			t.Fatalf("unexpected permission outcome: %+v", resp)
		}
		if answersObj == nil || answersObj["0"] != "yes" {
			t.Fatalf("expected ExtraFields.answers preserved at top level, got %+v", resp)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for permission response")
	}
}

func TestEstablishSessionAutoAuthAndMCPCleanup(t *testing.T) {
	t.Run("auto_login_once_on_-32000_and_retry", func(t *testing.T) {
		proc := newPipeTestProcess()
		defer proc.Kill()

		rpcClient, _ := NewRPCClient(RPCClientOptions{Process: proc})
		defer rpcClient.Dispose("done", nil)
		conn, _ := NewConnection(ConnectionOptions{RPC: rpcClient})

		var authCalls atomic.Int32
		var newCalls atomic.Int32
		go func() {
			sc := bufio.NewScanner(proc.stdinR)
			for sc.Scan() {
				var frame struct {
					ID     int64          `json:"id"`
					Method string         `json:"method"`
					Params map[string]any `json:"params"`
				}
				if json.Unmarshal(sc.Bytes(), &frame) != nil {
					continue
				}
				switch frame.Method {
				case "initialize":
					_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"result":{"protocolVersion":2,"info":{"name":"a","version":"1"},"capabilities":{"auth":{},"session":{}},"authMethods":[{"type":"terminal","methodId":"cli-term","name":"CLI"},{"type":"agent","methodId":"oauth-agent","name":"OAuth"}]}}`+"\n")
				case "auth/login":
					authCalls.Add(1)
					if frame.Params["methodId"] != "oauth-agent" {
						_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"error":{"code":-32602,"message":"wrong methodId"}}`+"\n")
						continue
					}
					_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"result":{}}`+"\n")
				case "session/new":
					if newCalls.Add(1) == 1 {
						_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"error":{"code":-32000,"message":"auth required"}}`+"\n")
						continue
					}
					_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"result":{"sessionId":"s-authed"}}`+"\n")
				}
			}
		}()

		if _, err := conn.Initialize(context.Background(), 2*time.Second); err != nil {
			t.Fatalf("Initialize: %v", err)
		}
		res, err := EstablishSession(context.Background(), conn, EstablishSessionInput{
			CWD:     "/tmp",
			Timeout: 2 * time.Second,
		})
		if err != nil {
			t.Fatalf("EstablishSession failed: %v", err)
		}
		if res.Session.SessionID != "s-authed" || authCalls.Load() != 1 || newCalls.Load() != 2 {
			t.Fatalf("unexpected counts: sid=%q auth=%d new=%d", res.Session.SessionID, authCalls.Load(), newCalls.Load())
		}
	})

	t.Run("terminal_only_never_calls_auth_login_and_cleans_up_mcp", func(t *testing.T) {
		mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		defer mcpSrv.Close()

		proc := newPipeTestProcess()
		defer proc.Kill()

		rpcClient, _ := NewRPCClient(RPCClientOptions{Process: proc})
		defer rpcClient.Dispose("done", nil)
		conn, _ := NewConnection(ConnectionOptions{RPC: rpcClient})

		var authCalls atomic.Int32
		go func() {
			sc := bufio.NewScanner(proc.stdinR)
			for sc.Scan() {
				var frame struct {
					ID     int64  `json:"id"`
					Method string `json:"method"`
				}
				if json.Unmarshal(sc.Bytes(), &frame) != nil {
					continue
				}
				switch frame.Method {
				case "initialize":
					_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"result":{"protocolVersion":2,"info":{"name":"a","version":"1"},"capabilities":{"auth":{},"session":{"mcp":{"acp":{}}}},"authMethods":[{"type":"terminal","methodId":"cli-term","name":"CLI"}]}}`+"\n")
				case "auth/login", "authenticate":
					authCalls.Add(1)
					_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"result":{}}`+"\n")
				case "session/new":
					_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"error":{"code":-32000,"message":"auth required"}}`+"\n")
				}
			}
		}()

		if _, err := conn.Initialize(context.Background(), 2*time.Second); err != nil {
			t.Fatalf("Initialize: %v", err)
		}
		_, err := EstablishSession(context.Background(), conn, EstablishSessionInput{
			CWD: "/tmp",
			HostMCPServers: []pluginapi.EngineMCPServer{
				{Name: "plume", URL: mcpSrv.URL + "/mcp"},
			},
			Timeout: 2 * time.Second,
		})
		if err == nil || !strings.Contains(err.Error(), "terminal login") {
			t.Fatalf("expected terminal login error, got %v", err)
		}
		if authCalls.Load() != 0 {
			t.Fatalf("AuthLogin must never be called for terminal-only authMethods, calls=%d", authCalls.Load())
		}
		// 确认失败路径已注销本轮新注册的 Tier 2 MCP serverId（#97.2）。
		if _, cerr := conn.MCPBridge().HandleConnect(context.Background(), MCPConnectParams{ServerID: "plume-mcp-1"}); cerr == nil {
			t.Fatal("expected Tier 2 MCP server unregistered after EstablishSession error")
		}
	})

	t.Run("authenticate_before_session_and_resume_fatal_auth_cleans_mcp", func(t *testing.T) {
		mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		defer mcpSrv.Close()

		proc := newPipeTestProcess()
		defer proc.Kill()

		rpcClient, _ := NewRPCClient(RPCClientOptions{Process: proc})
		defer rpcClient.Dispose("done", nil)
		conn, _ := NewConnection(ConnectionOptions{RPC: rpcClient})

		var authCalls atomic.Int32
		go func() {
			sc := bufio.NewScanner(proc.stdinR)
			for sc.Scan() {
				var frame struct {
					ID     int64  `json:"id"`
					Method string `json:"method"`
				}
				if json.Unmarshal(sc.Bytes(), &frame) != nil {
					continue
				}
				switch frame.Method {
				case "initialize":
					_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"result":{"protocolVersion":2,"info":{"name":"a","version":"1"},"capabilities":{"auth":{},"session":{"mcp":{"acp":{}}}},"authMethods":[{"type":"agent","methodId":"key-auth","name":"Key"}]}}`+"\n")
				case "auth/login":
					authCalls.Add(1)
					_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"result":{}}`+"\n")
				case "session/resume":
					_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"error":{"code":-32001,"message":"fatal auth revoked"}}`+"\n")
				}
			}
		}()

		if _, err := conn.Initialize(context.Background(), 2*time.Second); err != nil {
			t.Fatalf("Initialize: %v", err)
		}
		_, err := EstablishSession(context.Background(), conn, EstablishSessionInput{
			CWD:                       "/tmp",
			AuthMethodID:              "key-auth",
			AuthenticateBeforeSession: true,
			HostMCPServers:            []pluginapi.EngineMCPServer{{Name: "plume", URL: mcpSrv.URL + "/mcp"}},
			PrevState:                 &PersistedSessionState{NativeSessionID: "old-1", CanonicalCWD: enginekit.CanonicalizeWorkspacePath("/tmp")},
			IsFatalAuthErr:            func(e error) bool { return strings.Contains(e.Error(), "fatal auth") },
			Timeout:                   2 * time.Second,
		})
		if err == nil || !strings.Contains(err.Error(), "fatal auth") {
			t.Fatalf("expected fatal auth error, got %v", err)
		}
		if authCalls.Load() != 1 {
			t.Fatalf("expected AuthenticateBeforeSession to call AuthLogin once, got %d", authCalls.Load())
		}
		if _, cerr := conn.MCPBridge().HandleConnect(context.Background(), MCPConnectParams{ServerID: "plume-mcp-1"}); cerr == nil {
			t.Fatal("expected Tier 2 MCP server unregistered when session/resume aborts on fatal auth")
		}
	})

	t.Run("engine_or_launch_fingerprint_mismatch_forces_new_session", func(t *testing.T) {
		proc := newPipeTestProcess()
		defer proc.Kill()

		rpcClient, _ := NewRPCClient(RPCClientOptions{Process: proc})
		defer rpcClient.Dispose("done", nil)
		conn, _ := NewConnection(ConnectionOptions{RPC: rpcClient})

		var resumeCalls atomic.Int32
		go func() {
			sc := bufio.NewScanner(proc.stdinR)
			for sc.Scan() {
				var frame struct {
					ID     int64  `json:"id"`
					Method string `json:"method"`
				}
				if json.Unmarshal(sc.Bytes(), &frame) != nil {
					continue
				}
				switch frame.Method {
				case "initialize":
					_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"result":{"protocolVersion":2,"info":{"name":"a","version":"1"},"capabilities":{"session":{}}}}`+"\n")
				case "session/resume":
					resumeCalls.Add(1)
					_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"result":{"sessionId":"old-1"}}`+"\n")
				case "session/new":
					_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"result":{"sessionId":"fresh-1"}}`+"\n")
				}
			}
		}()

		if _, err := conn.Initialize(context.Background(), 2*time.Second); err != nil {
			t.Fatalf("Initialize: %v", err)
		}
		cwd := enginekit.CanonicalizeWorkspacePath("/tmp")

		// 切引擎（gemini -> opencode）必须拒绝复用，改走 session/new。
		res1, err := EstablishSession(context.Background(), conn, EstablishSessionInput{
			EngineID:                "opencode",
			LaunchConfigFingerprint: "fp-1",
			CWD:                     "/tmp",
			PrevState: &PersistedSessionState{
				EngineID:                "gemini",
				LaunchConfigFingerprint: "fp-1",
				NativeSessionID:         "old-1",
				CanonicalCWD:            cwd,
			},
			Timeout: 2 * time.Second,
		})
		if err != nil || res1.Action != "created" || resumeCalls.Load() != 0 {
			t.Fatalf("engine switch must not reuse session: res=%+v resumeCalls=%d err=%v", res1, resumeCalls.Load(), err)
		}

		// 启动指纹变更必须拒绝复用。
		res2, err := EstablishSession(context.Background(), conn, EstablishSessionInput{
			EngineID:                "opencode",
			LaunchConfigFingerprint: "fp-2",
			CWD:                     "/tmp",
			PrevState: &PersistedSessionState{
				EngineID:                "opencode",
				LaunchConfigFingerprint: "fp-1",
				NativeSessionID:         "old-1",
				CanonicalCWD:            cwd,
			},
			Timeout: 2 * time.Second,
		})
		if err != nil || res2.Action != "created" || resumeCalls.Load() != 0 {
			t.Fatalf("fingerprint change must not reuse session: res=%+v resumeCalls=%d err=%v", res2, resumeCalls.Load(), err)
		}

		// 全部一致时允许走 session/resume。
		res3, err := EstablishSession(context.Background(), conn, EstablishSessionInput{
			EngineID:                "opencode",
			LaunchConfigFingerprint: "fp-2",
			CWD:                     "/tmp",
			AdditionalDirectories:   []string{"/tmp/root-b/", "/tmp/root-a", "/tmp/root-a"},
			PrevState: &PersistedSessionState{
				EngineID:                "opencode",
				LaunchConfigFingerprint: "fp-2",
				NativeSessionID:         "old-1",
				CanonicalCWD:            cwd,
				AdditionalDirectories:   []string{"/tmp/root-a", "/tmp/root-b"},
			},
			Timeout: 2 * time.Second,
		})
		if err != nil || res3.Action != "resumed" || resumeCalls.Load() != 1 {
			t.Fatalf("matching state (normalized AdditionalDirectories) should resume: res=%+v resumeCalls=%d err=%v", res3, resumeCalls.Load(), err)
		}

		// 增删多根工作区目录必须拒绝复用，改走 session/new。
		res4, err := EstablishSession(context.Background(), conn, EstablishSessionInput{
			EngineID:                "opencode",
			LaunchConfigFingerprint: "fp-2",
			CWD:                     "/tmp",
			AdditionalDirectories:   []string{"/tmp/root-a", "/tmp/root-b", "/tmp/root-c"},
			PrevState: &PersistedSessionState{
				EngineID:                "opencode",
				LaunchConfigFingerprint: "fp-2",
				NativeSessionID:         "old-1",
				CanonicalCWD:            cwd,
				AdditionalDirectories:   []string{"/tmp/root-a", "/tmp/root-b"},
			},
			Timeout: 2 * time.Second,
		})
		if err != nil || res4.Action != "created" || resumeCalls.Load() != 1 {
			t.Fatalf("changed AdditionalDirectories must not reuse session: res=%+v resumeCalls=%d err=%v", res4, resumeCalls.Load(), err)
		}
	})
}

func TestReplayFilterPlanAndCustomNativeAutoModeExit(t *testing.T) {
	// #97.1: v1 plan 回放必须被过滤，current_mode_update 等元数据放行。
	if !IsReplayFilteredUpdate(RawSessionUpdate{"sessionUpdate": "plan"}) {
		t.Fatal("v1 plan update must be filtered during replay")
	}
	if !IsReplayFilteredUpdate(RawSessionUpdate{"sessionUpdate": "plan_update"}) {
		t.Fatal("v2 plan_update must be filtered during replay")
	}
	if IsReplayFilteredUpdate(RawSessionUpdate{"sessionUpdate": "current_mode_update"}) {
		t.Fatal("current_mode_update must NOT be filtered during replay")
	}

	// #97.3: 当前处于自定义 NativeAutoModeID（非字面 "auto"）且无 PreferredDefaultModeID/hintDefault 时，
	// 切回 PermissionMode="ask" 必须排除该自定义 auto 并选中真实默认模式（"build"）。
	sess := &SessionNewResult{
		SessionID: "s1",
		Modes: &SessionModes{
			CurrentModeID: "smart-auto",
			AvailableModes: []SessionMode{
				{ID: "smart-auto"},
				{ID: "plan"},
				{ID: "build"},
			},
		},
	}
	got := ResolveDesiredACPMode(sess, ResolveModeOptions{
		NativeAutoModeID: "smart-auto",
		PermissionMode:   "ask",
	})
	if got.ModeID != "build" || !got.Changed || got.NativeAutoActive {
		t.Fatalf("expected clean exit from custom NativeAutoModeID to build, got %+v", got)
	}
}

func TestPoolSessionURLElicitationTrackAndOversizedToolCall(t *testing.T) {
	proc := newPipeTestProcess()
	defer proc.Kill()

	pool, err := NewSharedServerPool(PoolOptions{
		Spawn: func(context.Context, enginekit.ProcessSpec) (enginekit.Process, error) {
			return proc, nil
		},
		MaxNDJSONLineBytes: 512,
		DisableIdleTimeout: true,
	})
	if err != nil {
		t.Fatalf("NewSharedServerPool: %v", err)
	}
	defer pool.DisposeAll()

	respCh := make(chan map[string]any, 4)
	go func() {
		sc := bufio.NewScanner(proc.stdinR)
		for sc.Scan() {
			var frame map[string]any
			if json.Unmarshal(sc.Bytes(), &frame) != nil {
				continue
			}
			if method, _ := frame["method"].(string); method == "initialize" {
				id := int64(frame["id"].(float64))
				_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(id)+`,"result":{"protocolVersion":2,"info":{"name":"p","version":"1"},"capabilities":{"session":{}}}}`+"\n")
				continue
			}
			respCh <- frame
		}
	}()

	if _, err := pool.Acquire(context.Background(), "prof-1", enginekit.ProcessSpec{Binary: "fake"}); err != nil {
		t.Fatalf("Acquire: %v", err)
	}

	elicitStarted := make(chan struct{}, 1)
	oversizedCh := make(chan string, 2)
	unreg, err := pool.RegisterSession("prof-1", "sess-pool-1", SessionHandlers{
		OnElicitation: func(ctx context.Context, _ ElicitationRequest) ElicitationResult {
			select {
			case elicitStarted <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return ElicitationResult{Action: "cancel"}
		},
		OnOversizedToolCall: func(toolCallID string) {
			oversizedCh <- toolCallID
		},
	})
	if err != nil {
		t.Fatalf("RegisterSession: %v", err)
	}
	defer unreg()

	// #97.4: 会话作用域 url 征询经 ElicitationRouter.Track 追踪，在途收到 elicitation/complete 后唤醒取消并归一 accept。
	_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":"el-1","method":"elicitation/create","params":{"mode":"url","sessionId":"sess-pool-1","elicitationId":"url-el-1","url":"https://auth.example.test/login","message":"sign in"}}`+"\n")
	select {
	case <-elicitStarted:
	case <-time.After(time.Second):
		t.Fatal("session-scoped url elicitation handler never started")
	}
	_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","method":"elicitation/complete","params":{"elicitationId":"url-el-1"}}`+"\n")
	select {
	case resp := <-respCh:
		resObj, _ := resp["result"].(map[string]any)
		if resObj["action"] != "accept" {
			t.Fatalf("expected tracked url elicitation normalized to accept, got %+v", resp)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for url elicitation response after elicitation/complete")
	}

	// 超长通知带 sessionId + toolCallId 必须路由到对应会话的 OnOversizedToolCall。
	_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-pool-1","update":{"sessionUpdate":"tool_call_update","toolCallId":"tc-pool-over","rawOutput":"`+strings.Repeat("X", 800)+`"}}}`+"\n")
	select {
	case gotID := <-oversizedCh:
		if gotID != "tc-pool-over" {
			t.Fatalf("expected tc-pool-over, got %q", gotID)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for pool OnOversizedToolCall")
	}
}
