// pr1_turn_protocol_test.go 验证 PR-1 additionalContext 透传与降级、approvalsReviewer、线程 effort 与文件审批路径水合。
package engine

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

type approveTurnRun struct {
	*fakeTurnRun
	approveFn func(context.Context, pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error)
}

func (r *approveTurnRun) Approve(ctx context.Context, req pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
	if r.approveFn != nil {
		return r.approveFn(ctx, req)
	}
	return r.fakeTurnRun.Approve(ctx, req)
}

func emitStubServerReq(sh *stubSessionHost, tid, method string, params map[string]any, id protocol.RPCID) (any, error) {
	sh.mu.Lock()
	sub := sh.subs[tid]
	sh.mu.Unlock()
	if sub.OnServerRequest != nil {
		return sub.OnServerRequest(context.Background(), method, params, id)
	}
	return nil, nil
}

func TestPR1TurnProtocolAndFileChangeApprovalHydration(t *testing.T) {
	sh := newStubSessionHost()
	var (
		mu             sync.Mutex
		threadStarts   []map[string]any
		turnStarts     []map[string]any
		capturedAppReq pluginsdk.ApproveRequest
		gotApprove     bool
	)

	sh.onRequest = func(method string, params map[string]any) (json.RawMessage, error) {
		switch method {
		case protocol.MethodThreadStart:
			mu.Lock()
			threadStarts = append(threadStarts, cloneMapViaJSON(params))
			mu.Unlock()
			return json.RawMessage(`{"thread":{"id":"thr-pr1","model":"gpt-5-codex"}}`), nil
		case protocol.MethodTurnStart:
			mu.Lock()
			turnStarts = append(turnStarts, cloneMapViaJSON(params))
			mu.Unlock()
			go func() {
				sh.emitNotif("thr-pr1", "turn/started", map[string]any{
					"threadId": "thr-pr1",
					"turn":     map[string]any{"id": "ct-1"},
				})
				// 模拟真实 Codex 0.174 顺序：先发 item/started(fileChange)，紧接着发无 paths 的 requestApproval。
				sh.emitNotif("thr-pr1", "item/started", map[string]any{
					"threadId": "thr-pr1",
					"turnId":   "ct-1",
					"item": map[string]any{
						"id":   "fc-1",
						"type": "fileChange",
						"changes": []any{
							map[string]any{
								"path": "/repo/.env",
								"kind": "update",
								"diff": "@@ -1 +1 @@\n-OLD=1\n+NEW=2",
							},
						},
					},
				})
				// 紧接发反向审批请求，载荷中不含 paths/changes（对齐 FileChangeRequestApprovalParams）。
				_, _ = emitStubServerReq(sh, "thr-pr1", protocol.MethodFileChangeRequestApproval, map[string]any{
					"threadId": "thr-pr1",
					"turnId":   "ct-1",
					"itemId":   "fc-1",
					"reason":   "Apply patch",
				}, protocol.IntRPCID(99))
				sh.emitNotif("thr-pr1", "turn/completed", map[string]any{
					"threadId": "thr-pr1",
					"turn":     map[string]any{"id": "ct-1", "status": "completed"},
				})
			}()
			return json.RawMessage(`{"turn":{"id":"ct-1"}}`), nil
		}
		return json.RawMessage(`{}`), nil
	}

	disc := newTestDiscovery(&stubDiscoveryRuntime{found: true, path: "/usr/bin/codex", fp: "fp-1", ver: "0.174.0"}, sh, nil)
	coord := NewSessionCoordinator(SessionOptions{Host: sh, Discovery: disc})

	run := &approveTurnRun{
		fakeTurnRun: &fakeTurnRun{
			req: pluginapi.EngineTurnRequest{
				TurnID:             "t-pr1",
				SessionID:          "s-pr1",
				EngineID:           "codex",
				ModelID:            "gpt-5-codex",
				Text:               "check plan",
				CWD:                "/repo",
				PermissionMode:     "auto",
				ReadOnly:           true,
				ThinkingEffort:     "xhigh",
				SystemPromptAppend: "Plume strict instructions.",
			},
			store: newMemKV(),
		},
		approveFn: func(_ context.Context, req pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
			mu.Lock()
			capturedAppReq = req
			gotApprove = true
			mu.Unlock()
			return pluginsdk.ApproveResult{Decision: pluginsdk.ApproveDecisionDenied}, nil
		},
	}

	res := coord.RunTurn(context.Background(), run)
	if res.StopReason != "done" {
		t.Fatalf("unexpected stopReason: %+v", res)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(threadStarts) != 1 || len(turnStarts) != 1 {
		t.Fatalf("expected 1 thread/start and 1 turn/start, got %d / %d", len(threadStarts), len(turnStarts))
	}
	if threadStarts[0]["approvalsReviewer"] != "user" {
		t.Fatalf("thread/start missing approvalsReviewer=user: %+v", threadStarts[0])
	}
	cfg, _ := threadStarts[0]["config"].(map[string]any)
	if cfg == nil || cfg["model_reasoning_effort"] != "xhigh" {
		t.Fatalf("thread/start missing config.model_reasoning_effort=xhigh: %+v", threadStarts[0])
	}
	if turnStarts[0]["approvalsReviewer"] != "user" {
		t.Fatalf("turn/start missing approvalsReviewer=user: %+v", turnStarts[0])
	}
	collab, _ := turnStarts[0]["collaborationMode"].(map[string]any)
	settingsMap, _ := collab["settings"].(map[string]any)
	if settingsMap == nil || settingsMap["developer_instructions"] != nil {
		t.Fatalf("collaborationMode.settings.developer_instructions must be nil: %+v", collab)
	}
	addCtx, _ := turnStarts[0]["additionalContext"].(map[string]any)
	if len(addCtx) != 1 {
		t.Fatalf("expected 1 additionalContext map entry, got %+v", turnStarts[0]["additionalContext"])
	}
	entry, _ := addCtx["plume_instructions_01"].(map[string]any)
	if entry["kind"] != "application" || entry["value"] != "Plume strict instructions." {
		t.Fatalf("unexpected additionalContext entry: %+v", entry)
	}
	if !gotApprove {
		t.Fatal("expected fileChange approval callback to be invoked")
	}
	if capturedAppReq.Op != pluginsdk.ApproveOpWrite || capturedAppReq.Enforcement != pluginsdk.EnforcementSandboxed ||
		!slices.Contains(capturedAppReq.Paths, "/repo/.env") || !strings.Contains(capturedAppReq.Description, "/repo/.env") {
		t.Fatalf("expected hydrated .env path in structured write approval, got op=%q enf=%q paths=%v desc=%q diffPath=%q",
			capturedAppReq.Op, capturedAppReq.Enforcement, capturedAppReq.Paths, capturedAppReq.Description, capturedAppReq.DiffPath)
	}
}

func TestPR1AdditionalContextFallbackOnLegacyCLI(t *testing.T) {
	sh := newStubSessionHost()
	var (
		mu         sync.Mutex
		turnStarts []map[string]any
		turnSeq    int
	)
	sh.onRequest = func(method string, params map[string]any) (json.RawMessage, error) {
		switch method {
		case protocol.MethodThreadStart:
			return json.RawMessage(`{"thread":{"id":"thr-legacy","model":"gpt-5-codex"}}`), nil
		case protocol.MethodTurnStart:
			mu.Lock()
			turnStarts = append(turnStarts, cloneMapViaJSON(params))
			if params["additionalContext"] != nil {
				mu.Unlock()
				return nil, &protocol.RPCError{Code: -32602, Message: "invalid params: unknown field `additionalContext`"}
			}
			turnSeq++
			ctid := "ct-leg-" + string(rune('0'+turnSeq))
			mu.Unlock()
			go func() {
				sh.emitNotif("thr-legacy", "turn/started", map[string]any{"threadId": "thr-legacy", "turn": map[string]any{"id": ctid}})
				sh.emitNotif("thr-legacy", "turn/completed", map[string]any{"threadId": "thr-legacy", "turn": map[string]any{"id": ctid, "status": "completed"}})
			}()
			return json.RawMessage(`{"turn":{"id":"` + ctid + `"}}`), nil
		}
		return json.RawMessage(`{}`), nil
	}

	disc := newTestDiscovery(&stubDiscoveryRuntime{found: true, path: "/usr/bin/codex", fp: "fp-leg", ver: "0.165.0"}, sh, nil)
	coord := NewSessionCoordinator(SessionOptions{Host: sh, Discovery: disc})
	store := newMemKV()

	for i := 1; i <= 2; i++ {
		res := coord.RunTurn(context.Background(), &fakeTurnRun{
			req: pluginapi.EngineTurnRequest{
				TurnID:             "t-leg-" + string(rune('0'+i)),
				SessionID:          "s-leg",
				EngineID:           "codex",
				ModelID:            "gpt-5-codex",
				Text:               "hello",
				CWD:                "/repo",
				SystemPromptAppend: "Legacy prompt",
			},
			store: store,
		})
		if res.StopReason != "done" {
			t.Fatalf("turn %d failed: %+v", i, res)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	// 第 1 轮先尝试带 additionalContext 被拒后重试；第 2 轮已缓存不支持，直接不再发送 additionalContext。
	if len(turnStarts) != 3 {
		t.Fatalf("expected 3 turn/start calls (1 rejected + 1 retry + 1 cached skip), got %d", len(turnStarts))
	}
	if turnStarts[0]["additionalContext"] == nil || turnStarts[1]["additionalContext"] != nil || turnStarts[2]["additionalContext"] != nil {
		t.Fatalf("unexpected additionalContext fallback sequence: %+v", turnStarts)
	}
	// 非 plan 模式降级后必须剥离 collaborationMode 以恢复线程级 developerInstructions。
	if turnStarts[1]["collaborationMode"] != nil || turnStarts[2]["collaborationMode"] != nil {
		t.Fatalf("non-plan fallback must strip collaborationMode to preserve thread developerInstructions, got %+v", turnStarts[1:])
	}
}

func TestPR1UnrelatedInvalidParamsDoesNotPoisonAdditionalContextCache(t *testing.T) {
	sh := newStubSessionHost()
	var (
		mu         sync.Mutex
		turnStarts []map[string]any
		turn1Fails = true
	)
	sh.onRequest = func(method string, params map[string]any) (json.RawMessage, error) {
		switch method {
		case protocol.MethodThreadStart:
			return json.RawMessage(`{"thread":{"id":"thr-nopois","model":"gpt-5-codex"}}`), nil
		case protocol.MethodTurnStart:
			mu.Lock()
			turnStarts = append(turnStarts, cloneMapViaJSON(params))
			fail := turn1Fails
			mu.Unlock()
			if fail {
				return nil, &protocol.RPCError{Code: -32602, Message: "invalid params: invalid cwd"}
			}
			go func() {
				sh.emitNotif("thr-nopois", "turn/started", map[string]any{"threadId": "thr-nopois", "turn": map[string]any{"id": "ct-ok"}})
				sh.emitNotif("thr-nopois", "turn/completed", map[string]any{"threadId": "thr-nopois", "turn": map[string]any{"id": "ct-ok", "status": "completed"}})
			}()
			return json.RawMessage(`{"turn":{"id":"ct-ok"}}`), nil
		}
		return json.RawMessage(`{}`), nil
	}
	disc := newTestDiscovery(&stubDiscoveryRuntime{found: true, path: "/usr/bin/codex", fp: "fp-np", ver: "0.174.0"}, sh, nil)
	coord := NewSessionCoordinator(SessionOptions{Host: sh, Discovery: disc})
	store := newMemKV()

	// 第 1 轮因无关错误（invalid cwd）彻底失败，不得污染 0.174.0 的 additionalContext 能力缓存。
	res1 := coord.RunTurn(context.Background(), &fakeTurnRun{
		req: pluginapi.EngineTurnRequest{
			TurnID: "t-np-1", SessionID: "s-np", EngineID: "codex", ModelID: "gpt-5-codex",
			Text: "hi", CWD: "/bad", SystemPromptAppend: "Keep me",
		},
		store: store,
	})
	if res1.StopReason != "error" {
		t.Fatalf("expected error on unrelated invalid cwd, got %+v", res1)
	}
	mu.Lock()
	turn1Fails = false
	beforeTurn2 := len(turnStarts)
	mu.Unlock()

	res2 := coord.RunTurn(context.Background(), &fakeTurnRun{
		req: pluginapi.EngineTurnRequest{
			TurnID: "t-np-2", SessionID: "s-np", EngineID: "codex", ModelID: "gpt-5-codex",
			Text: "hi2", CWD: "/good", SystemPromptAppend: "Keep me",
		},
		store: store,
	})
	if res2.StopReason != "done" {
		t.Fatalf("turn 2 failed: %+v", res2)
	}
	mu.Lock()
	defer mu.Unlock()
	if turnStarts[beforeTurn2]["additionalContext"] == nil {
		t.Fatalf("unrelated -32602 failure must NOT poison additionalContext cache on turn 2: %+v", turnStarts[beforeTurn2])
	}
}

func TestFullModeTurnStartAlwaysUsesOnRequestAndNeverFallsBackToNever(t *testing.T) {
	sh := newStubSessionHost()
	var (
		mu         sync.Mutex
		turnStarts []map[string]any
		firstFail  = true
	)
	sh.onRequest = func(method string, params map[string]any) (json.RawMessage, error) {
		switch method {
		case protocol.MethodThreadStart:
			return json.RawMessage(`{"thread":{"id":"thr-full","model":"gpt-5-codex"}}`), nil
		case protocol.MethodTurnStart:
			mu.Lock()
			turnStarts = append(turnStarts, cloneMapViaJSON(params))
			fail := firstFail
			firstFail = false
			mu.Unlock()
			if fail {
				return nil, &protocol.RPCError{Code: -32602, Message: "invalid params: unknown field approvalsReviewer"}
			}
			go func() {
				sh.emitNotif("thr-full", "turn/started", map[string]any{"threadId": "thr-full", "turn": map[string]any{"id": "ct-full"}})
				sh.emitNotif("thr-full", "turn/completed", map[string]any{"threadId": "thr-full", "turn": map[string]any{"id": "ct-full", "status": "completed"}})
			}()
			return json.RawMessage(`{"turn":{"id":"ct-full"}}`), nil
		}
		return json.RawMessage(`{}`), nil
	}
	disc := newTestDiscovery(&stubDiscoveryRuntime{found: true, path: "/usr/bin/codex", fp: "fp-full", ver: "0.174.0"}, sh, nil)
	coord := NewSessionCoordinator(SessionOptions{Host: sh, Discovery: disc})

	res := coord.RunTurn(context.Background(), &fakeTurnRun{
		req: pluginapi.EngineTurnRequest{
			TurnID: "t-full", SessionID: "s-full", EngineID: "codex", ModelID: "gpt-5-codex",
			PermissionMode: "bypass", Text: "run", CWD: "/repo",
		},
		store: newMemKV(),
	})
	if res.StopReason != "done" {
		t.Fatalf("full mode turn failed: %+v", res)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(turnStarts) != 2 {
		t.Fatalf("expected 2 turn/start attempts, got %d", len(turnStarts))
	}
	for i, ts := range turnStarts {
		if ts["approvalPolicy"] != "on-request" {
			t.Fatalf("attempt %d: full mode must send approvalPolicy=on-request (never 'never'), got %#v", i, ts["approvalPolicy"])
		}
		sp, _ := ts["sandboxPolicy"].(map[string]any)
		if sp == nil || sp["type"] != "dangerFullAccess" {
			t.Fatalf("attempt %d: full mode must preserve dangerFullAccess sandbox, got %#v", i, ts["sandboxPolicy"])
		}
	}
}

func cloneMapViaJSON(in map[string]any) map[string]any {
	raw, _ := json.Marshal(in)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return out
}
