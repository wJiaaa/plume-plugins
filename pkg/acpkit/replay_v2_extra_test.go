// replay_v2_extra_test.go 承接 ACP v2 MCP-over-ACP、Elicitation form/url 与子会话路由级联回放测试，
// 保持单测试文件严格 ≤ 650 行。
package acpkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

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
			{Outcome: pluginsdk.AskHumanOutcomeAnswered, Answers: []pluginsdk.AskHumanAnswer{{QuestionID: "q1", CustomText: "v0.3.0"}}},
			{Outcome: pluginsdk.AskHumanOutcomeAnswered, Answers: []pluginsdk.AskHumanAnswer{{QuestionID: "q1", CustomText: "3"}}},
			{Outcome: pluginsdk.AskHumanOutcomeAnswered, Answers: []pluginsdk.AskHumanAnswer{{QuestionID: "q1", Selected: []int{0}}}},
			{Outcome: pluginsdk.AskHumanOutcomeAnswered, Answers: []pluginsdk.AskHumanAnswer{{QuestionID: "q1", Selected: []int{1}}}},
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

	if res := pool.CancelSessionWithCascade(context.Background(), "replay-child", sessRes.SessionID, turnDone, 2*time.Second); !res.Converged() {
		t.Fatalf("expected CancelSessionWithCascade to converge cleanly, got %+v", res)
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
