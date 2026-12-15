// track_b_protocol_test.go 覆盖 Track B 协议层与方言补齐项：
// initialize 双写 v2+v1 与 -32602 回退 v1、自动认证 4 道防线、Qwen 审批/绕过与 -32001 目录未信任提示、
// 旧版 session/elicitation 外层包装、v2 state_update(idle).error、RPCError 诊断、工具归一化与 Track C 方言钩子。
package acpkit

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

type trackBStubDialect struct {
	BaseDialect
	initVer          int
	disableAutoAuth  bool
	authErrDecider   func(error) (bool, bool)
	unadvertisedHTTP bool
	compactMethod    string
	compactSlash     string
	forbidsSetMode   bool
	forbidsSetModel  bool
	legacySetModelOK bool
}

func (d trackBStubDialect) InitProtocolVersion() int         { return d.initVer }
func (d trackBStubDialect) DisableAutoAuthenticate() bool    { return d.disableAutoAuth }
func (d trackBStubDialect) AcceptsUnadvertisedHTTPMCP() bool { return d.unadvertisedHTTP }
func (d trackBStubDialect) CompactMethod() string            { return d.compactMethod }
func (d trackBStubDialect) CompactSlashCommand() string      { return d.compactSlash }
func (d trackBStubDialect) ForbidsSetMode() bool             { return d.forbidsSetMode }
func (d trackBStubDialect) ForbidsSetModel() bool            { return d.forbidsSetModel }
func (d trackBStubDialect) SupportsLegacySetModel(_ *InitializeResult) bool {
	return d.legacySetModelOK
}
func (d trackBStubDialect) IsAuthRequiredError(err error) (bool, bool) {
	if d.authErrDecider != nil {
		return d.authErrDecider(err)
	}
	return false, false
}

func TestInitializeDualWriteAndV1FallbackOn32602(t *testing.T) {
	proc := newPipeTestProcess()
	defer proc.Kill()

	rpcClient, _ := NewRPCClient(RPCClientOptions{Process: proc})
	defer rpcClient.Dispose("done", nil)
	conn, _ := NewConnection(ConnectionOptions{RPC: rpcClient})

	var mu sync.Mutex
	var seenVersions []int
	go func() {
		sc := bufio.NewScanner(proc.stdinR)
		for sc.Scan() {
			var frame struct {
				ID     int64          `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if json.Unmarshal(sc.Bytes(), &frame) != nil || frame.Method != "initialize" {
				continue
			}
			pv := intFromAny(frame.Params["protocolVersion"])
			mu.Lock()
			seenVersions = append(seenVersions, pv)
			mu.Unlock()
			if pv >= ProtocolVersionV2 {
				_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"error":{"code":-32602,"message":"unsupported protocolVersion 2"}}`+"\n")
				continue
			}
			_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"result":{"protocolVersion":1,"agentInfo":{"name":"strict-v1","version":"1.0"},"agentCapabilities":{"loadSession":true}}}`+"\n")
		}
	}()

	res, err := conn.Initialize(context.Background(), 2*time.Second)
	if err != nil {
		t.Fatalf("Initialize with v1 fallback failed: %v", err)
	}
	if res.ProtocolVersion != ProtocolVersionV1 || res.NegotiatedV2 || res.AgentInfo.Name != "strict-v1" {
		t.Fatalf("unexpected fallback init result: %+v", res)
	}
	mu.Lock()
	gotVers := append([]int(nil), seenVersions...)
	mu.Unlock()
	if !slices.Equal(gotVers, []int{2, 1}) {
		t.Fatalf("expected initialize attempts [2 1], got %v", gotVers)
	}
}

func TestInitializeDialectSpecifiedV1SkipsV2(t *testing.T) {
	proc := newPipeTestProcess()
	defer proc.Kill()

	rpcClient, _ := NewRPCClient(RPCClientOptions{Process: proc})
	defer rpcClient.Dispose("done", nil)
	conn, _ := NewConnection(ConnectionOptions{
		RPC:     rpcClient,
		Dialect: trackBStubDialect{initVer: ProtocolVersionV1},
	})

	var calls atomic.Int32
	var gotVer atomic.Int32
	go func() {
		sc := bufio.NewScanner(proc.stdinR)
		for sc.Scan() {
			var frame struct {
				ID     int64          `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if json.Unmarshal(sc.Bytes(), &frame) != nil || frame.Method != "initialize" {
				continue
			}
			calls.Add(1)
			gotVer.Store(int32(intFromAny(frame.Params["protocolVersion"])))
			_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"result":{"protocolVersion":1,"agentInfo":{"name":"v1-only","version":"1.0"},"agentCapabilities":{}}}`+"\n")
		}
	}()

	if _, err := conn.Initialize(context.Background(), 2*time.Second); err != nil {
		t.Fatalf("Initialize failed: %v", err)
	}
	if calls.Load() != 1 || gotVer.Load() != ProtocolVersionV1 {
		t.Fatalf("dialect InitProtocolVersion(1) got calls=%d ver=%d", calls.Load(), gotVer.Load())
	}
}

func TestAuthFourDefensesTerminalMetaEnvVarDisableAndNonAuth32000(t *testing.T) {
	// 防线 1 & 2: _meta.type=="terminal"、_meta["terminal-auth"]!=nil 与 type=="env_var" 全部被拦截，绝不进入自动 authenticate。
	rawInit := json.RawMessage(`{
		"protocolVersion": 1,
		"agentInfo": {"name": "qwen", "version": "1.0.0"},
		"agentCapabilities": {},
		"authMethods": [
			{"id": "openai", "name": "OpenAI", "_meta": {"type": "terminal"}},
			{"id": "qwen-oauth", "name": "Qwen OAuth", "_meta": {"terminal-auth": {"command": "qwen"}}},
			{"id": "api-key", "type": "env_var", "name": "API Key"}
		]
	}`)
	initRes, err := DecodeInitializeResponse(rawInit)
	if err != nil {
		t.Fatalf("DecodeInitializeResponse: %v", err)
	}
	if !initRes.AuthMethods[0].IsTerminal() || !initRes.AuthMethods[1].IsTerminal() {
		t.Fatalf("terminal meta flags must mark IsTerminal=true: %+v", initRes.AuthMethods)
	}
	if initRes.AuthMethods[2].IsAutoLoginEligible() {
		t.Fatalf("env_var auth method must not be auto-login eligible: %+v", initRes.AuthMethods[2])
	}
	if _, found, terminalOnly := selectNonTerminalAuthMethod(&initRes, ""); found || !terminalOnly {
		t.Fatalf("expected found=false terminalOnly=true, got found=%v terminalOnly=%v", found, terminalOnly)
	}
	if _, _, err := EncodeAuthLoginRequest(NewWireCodecForVersion(1), initRes.AuthMethods[2], nil); err == nil {
		t.Fatal("EncodeAuthLoginRequest must reject env_var auth method")
	}

	// 防线 3: -32000 非认证语义（Kiro 模型不可用、Qwen workspace_change_in_progress）绝不判为 ErrCatAuthRequired。
	kiroModelErr := &RPCError{Code: JSONRPCAuthRequired, Message: "Selected model is unavailable"}
	if got := ClassifyError(kiroModelErr, 0); got == ErrCatAuthRequired {
		t.Fatalf("kiro model unavailable -32000 must not classify as auth_required, got %q", got)
	}
	qwenBusyErr := &RPCError{Code: JSONRPCAuthRequired, Message: "workspace_change_in_progress"}
	if got := ClassifyError(qwenBusyErr, 0); got != ErrCatRetryable {
		t.Fatalf("qwen workspace_change_in_progress -32000 = %q, want retryable", got)
	}

	// 防线 4: OpenCode 方言 DisableAutoAuthenticate=true 时收到真实 -32000 认证错误也不发 authenticate。
	proc := newPipeTestProcess()
	defer proc.Kill()
	rpcClient, _ := NewRPCClient(RPCClientOptions{Process: proc})
	defer rpcClient.Dispose("done", nil)
	conn, _ := NewConnection(ConnectionOptions{
		RPC:     rpcClient,
		Dialect: trackBStubDialect{disableAutoAuth: true},
	})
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
				_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"result":{"protocolVersion":1,"agentInfo":{"name":"opencode","version":"2.0"},"agentCapabilities":{},"authMethods":[{"id":"agent-auth","type":"agent","name":"Agent"}]}}`+"\n")
			case "authenticate", "auth/login":
				authCalls.Add(1)
				_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"result":{}}`+"\n")
			case "session/new":
				_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"error":{"code":-32000,"message":"authentication required"}}`+"\n")
			}
		}
	}()
	if _, err := conn.Initialize(context.Background(), 2*time.Second); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if _, err := EstablishSession(context.Background(), conn, EstablishSessionInput{CWD: "/tmp", Timeout: 2 * time.Second}); err == nil {
		t.Fatal("expected EstablishSession error when auto-authenticate disabled")
	}
	if authCalls.Load() != 0 {
		t.Fatalf("DisableAutoAuthenticate must never call authenticate/auth/login, calls=%d", authCalls.Load())
	}
}

func TestQwenChooserBypassDirectoryTrustAndTrackCDialectHooks(t *testing.T) {
	// 1. Qwen 双 allow_always 常规审批不误转 Chooser，exit_plan_mode 4 选 1 保留 Chooser。
	dualAlways := []PermissionOption{
		{OptionID: "once", Kind: "allow_once", Name: "Allow once"},
		{OptionID: "proj", Kind: "allow_always", Name: "Always (Project)"},
		{OptionID: "user", Kind: "allow_always", Name: "Always (User)"},
		{OptionID: "deny", Kind: "reject_once", Name: "Reject"},
	}
	if IsChooserRequest(dualAlways) {
		t.Fatal("dual allow_always must NOT be treated as chooser")
	}
	exitPlan := []PermissionOption{
		{OptionID: "opt1", Kind: "allow_once", Name: "Approve and execute"},
		{OptionID: "opt2", Kind: "allow_once", Name: "Approve with edits"},
		{OptionID: "opt3", Kind: "allow_once", Name: "Approve in auto mode"},
		{OptionID: "opt4", Kind: "reject_once", Name: "Keep planning"},
	}
	if !IsChooserRequest(exitPlan) {
		t.Fatal("exit_plan_mode with multiple allow_once must remain a chooser")
	}

	// 2. isDangerousBypassModeID 拦截 auto-edit。
	if !isDangerousBypassModeID("auto-edit") {
		t.Fatal("auto-edit must be classified as dangerous bypass mode")
	}

	// 3. Qwen -32001 directory_not_trusted 识别与友好引导。
	untrustedErr := &RPCError{
		Code:    JSONRPCDirectoryNotTrusted,
		Message: "Directory not trusted",
		Data:    map[string]any{"errorKind": "directory_not_trusted", "details": "trust required"},
	}
	if !IsDirectoryNotTrustedError(untrustedErr) || ClassifyError(untrustedErr, 0) != ErrCatTerminal {
		t.Fatalf("directory_not_trusted classification failed: isUntrusted=%v cat=%q", IsDirectoryNotTrustedError(untrustedErr), ClassifyError(untrustedErr, 0))
	}
	hint := FormatDirectoryNotTrustedHint(untrustedErr, "/work/repo")
	if !strings.Contains(hint, "/work/repo") || !strings.Contains(strings.ToLower(hint), "trust") {
		t.Fatalf("unexpected directory trust hint: %q", hint)
	}

	// 4. ModePolicyDialect / ModelPolicyDialect / MCPPolicyDialect / CompactionDialect 钩子。
	kiroDialect := trackBStubDialect{
		BaseDialect:      BaseDialect{ProviderName: "kiro"},
		forbidsSetMode:   true,
		forbidsSetModel:  true,
		legacySetModelOK: true,
		unadvertisedHTTP: true,
		compactMethod:    "_kiro/session/compact",
	}
	sessRes := &SessionNewResult{
		SessionID: "s1",
		Modes:     &SessionModes{CurrentModeID: "agent", AvailableModes: []SessionMode{{ID: "agent"}, {ID: "plan"}}},
	}
	if modeRes := ResolveDesiredACPMode(sessRes, ResolveModeOptions{Dialect: kiroDialect, ReadOnly: true}); modeRes.ModeID != "" || modeRes.Changed {
		t.Fatalf("ForbidsSetMode dialect must suppress ResolveDesiredACPMode: %+v", modeRes)
	}

	proc := newPipeTestProcess()
	defer proc.Kill()
	rpcClient, _ := NewRPCClient(RPCClientOptions{Process: proc})
	defer rpcClient.Dispose("done", nil)
	conn, _ := NewConnection(ConnectionOptions{RPC: rpcClient, Dialect: kiroDialect})

	var compactSeen atomic.Bool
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
				_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"result":{"protocolVersion":1,"agentInfo":{"name":"kiro","version":"1.0"},"agentCapabilities":{"mcpCapabilities":{"http":false}}}}`+"\n")
			case "_kiro/session/compact":
				if frame.Params["sessionId"] == "s1" {
					compactSeen.Store(true)
				}
				_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"result":{"compacted":true}}`+"\n")
			}
		}
	}()
	if _, err := conn.Initialize(context.Background(), 2*time.Second); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if err := conn.SessionSetMode(context.Background(), "s1", "plan", time.Second); err == nil {
		t.Fatal("SessionSetMode must be rejected when ForbidsSetMode is true")
	}
	if err := conn.SessionSetModel(context.Background(), "s1", "m1", time.Second); err == nil {
		t.Fatal("SessionSetModel must be rejected when ForbidsSetModel is true")
	}
	if _, err := conn.SessionCompact(context.Background(), "s1", nil, 2*time.Second); err != nil || !compactSeen.Load() {
		t.Fatalf("SessionCompact via _kiro/session/compact failed: seen=%v err=%v", compactSeen.Load(), err)
	}
	// AcceptsUnadvertisedHTTPMCP 即使能力位 http=false 也保持 Tier 1 HTTP MCP。
	_, buildRes, err := BuildSessionMCPServers(conn, []pluginapi.EngineMCPServer{{Name: "plume", URL: "http://127.0.0.1:9999/mcp"}}, "")
	if err != nil || buildRes.Tier != MCPTierHTTP {
		t.Fatalf("AcceptsUnadvertisedHTTPMCP expected HTTP tier, got tier=%q err=%v", buildRes.Tier, err)
	}
}

func TestLegacyElicitationWrapperStateUpdateErrorDiagnosticsAndToolsNormalize(t *testing.T) {
	// 1. 旧版 session/elicitation 补外层 action 包装，新版 elicitation/create 保持扁平。
	proc := newPipeTestProcess()
	defer proc.Kill()
	rpcClient, _ := NewRPCClient(RPCClientOptions{Process: proc})
	defer rpcClient.Dispose("done", nil)
	conn, _ := NewConnection(ConnectionOptions{
		RPC: rpcClient,
		Handlers: ConnectionHandlers{
			OnElicitation: func(_ context.Context, _ ElicitationRequest) ElicitationResult {
				return ElicitationResult{Action: "accept", Content: map[string]any{"q1": "yes"}}
			},
		},
	})
	_ = conn
	respCh := make(chan map[string]any, 4)
	go func() {
		sc := bufio.NewScanner(proc.stdinR)
		for sc.Scan() {
			var frame map[string]any
			if json.Unmarshal(sc.Bytes(), &frame) == nil {
				respCh <- frame
			}
		}
	}()
	schema := `{"mode":"form","sessionId":"s1","message":"pick","requestedSchema":{"type":"object","properties":{"q1":{"type":"string"}}}}`
	_, _ = io.WriteString(proc.stdoutW,
		`{"jsonrpc":"2.0","id":"new-1","method":"elicitation/create","params":`+schema+`}`+"\n"+
			`{"jsonrpc":"2.0","id":"old-1","method":"session/elicitation","params":`+schema+`}`+"\n",
	)
	got := map[string]map[string]any{}
	for len(got) < 2 {
		select {
		case f := <-respCh:
			got[strFromAny(f["id"])] = f
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for elicitation responses, got %+v", got)
		}
	}
	newRes, _ := got["new-1"]["result"].(map[string]any)
	if newRes["action"] != "accept" {
		t.Fatalf("elicitation/create must return flat action, got %+v", newRes)
	}
	oldRes, _ := got["old-1"]["result"].(map[string]any)
	wrapped, _ := oldRes["action"].(map[string]any)
	if wrapped == nil || wrapped["action"] != "accept" {
		t.Fatalf("legacy session/elicitation must wrap outer action object, got %+v", oldRes)
	}

	// 2. v2 state_update(idle).error 解码并驱动 TurnTracker 错误终结。
	upd, err := DecodeStateUpdate(json.RawMessage(`{"state":"idle","error":{"code":-32003,"message":"overloaded","data":{"errorKind":"rate_limit"}}}`))
	if err != nil || upd.Error == nil || upd.Error.Code != -32003 {
		t.Fatalf("DecodeStateUpdate error failed: upd=%+v err=%v", upd, err)
	}
	tr := NewTurnTracker(true)
	tr.OnPromptResponse(PromptResult{}, nil)
	tr.ObserveStateUpdate(upd)
	_, waitErr := tr.Wait(context.Background())
	var rpcErr *RPCError
	if !errors.As(waitErr, &rpcErr) || rpcErr.Code != -32003 || !strings.Contains(waitErr.Error(), "errorKind=rate_limit") {
		t.Fatalf("TurnTracker idle.error mismatch: err=%v", waitErr)
	}

	// 3. ClassifyError 自动解包 *RPCError 补 -32002 / -32003 / 401 / 429 / 503 / session_busy。
	cases := []struct {
		err  error
		want ErrorCategory
	}{
		{&RPCError{Code: JSONRPCResourceNotFound, Message: "missing"}, ErrCatSessionInvalid},
		{&RPCError{Code: JSONRPCSessionBusy, Message: "busy"}, ErrCatRetryable},
		{errors.New("HTTP 401 Unauthorized"), ErrCatAuthRequired},
		{errors.New("HTTP 429 Too Many Requests"), ErrCatRetryable},
		{errors.New("status 503 service unavailable"), ErrCatRetryable},
		{&RPCError{Code: -32003, Message: "reject", Data: map[string]any{"reason": "session_busy"}}, ErrCatRetryable},
		{errors.New("cwd mismatch with stored session"), ErrCatSessionInvalid},
	}
	for _, tc := range cases {
		if c := ClassifyError(tc.err, 0); c != tc.want {
			t.Fatalf("ClassifyError(%v) = %q, want %q", tc.err, c, tc.want)
		}
	}

	// 4. 子代理终态补 interrupted/stopped 与对象型 error:{message}。
	act, ok := ParseChildActivityPayload(map[string]any{
		"childSessionId": "child-1",
		"status":         "interrupted",
		"error":          map[string]any{"message": "user interrupted"},
	})
	if !ok || !act.IsError || !strings.Contains(act.Line, "user interrupted") || !isTerminalSubagentStatus("interrupted") || !isTerminalSubagentStatus("stopped") {
		t.Fatalf("child activity interrupted/object-error failed: ok=%v act=%+v", ok, act)
	}

	// 5. OpenCode 2.x 工具归一化别名与 effort/reasoning_effort 配置排序、AdditionalDirectories 过滤通配符。
	if CanonicalizeToolName("patch", "", true) != "edit" ||
		CanonicalizeToolName("webfetch", "", true) != "web_fetch" ||
		CanonicalizeToolName("websearch", "", true) != "web_search" {
		t.Fatal("OpenCode 2.x tool name aliases failed")
	}
	normIn := NormalizeToolInput(map[string]any{"workdir": "/repo", "cmd": "ls", "filepath": "a.go"})
	if normIn["cwd"] != "/repo" || normIn["command"] != "ls" || normIn["path"] != "a.go" {
		t.Fatalf("OpenCode 2.x tool input aliases failed: %+v", normIn)
	}
	ordered := PlanOrderedConfigUpdates(nil, []ConfigOptionSetValue{
		NewSelectConfigValue("zeta", "1"),
		NewSelectConfigValue("reasoning_effort", "high"),
		NewSelectConfigValue("effort", "medium"),
		NewSelectConfigValue("model", "m2"),
	})
	if ordered[0].ConfigID != "model" || ordered[3].ConfigID != "zeta" {
		t.Fatalf("effort/reasoning_effort order failed: %+v", ordered)
	}
	dirs := NormalizeAdditionalDirectories([]string{"/tmp/ok", "/tmp/bad*", "/tmp/bad?dir", "/tmp/ok"})
	if len(dirs) != 1 || !strings.HasSuffix(dirs[0], "/tmp/ok") {
		t.Fatalf("NormalizeAdditionalDirectories must drop * and ?: %v", dirs)
	}
}
