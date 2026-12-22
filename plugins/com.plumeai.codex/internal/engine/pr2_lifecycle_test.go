// pr2_lifecycle_test.go 验证 PR-2 第三方配额判定、本地代理保留、后台终端清理、serverOverloaded 续跑与线程命名同步。
package engine

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func TestPR2RateLimitThirdPartyVsLocalProxyAndDeterministicCodex(t *testing.T) {
	// 场景 1：显式第三方 model_provider=bedrock 时标记 IsThirdParty=true，不报鉴权失效。
	shBedrock := newStubSessionHost()
	shBedrock.onRequest = func(method string, _ map[string]any) (json.RawMessage, error) {
		if method == protocol.MethodConfigRead {
			return json.RawMessage(`{"config":{"model_provider":"bedrock"}}`), nil
		}
		return json.RawMessage(`{}`), nil
	}
	disc1 := newTestDiscovery(&stubDiscoveryRuntime{found: true, path: "/usr/bin/codex", fp: "fp-b", ver: "0.174.0"}, shBedrock, nil)
	res1 := disc1.ReadRateLimits(context.Background())
	if !res1.IsThirdParty || res1.AuthRequired || res1.Error != "" {
		t.Fatalf("bedrock provider should be IsThirdParty=true without error: %+v", res1)
	}

	// 场景 2：自定义本地代理（openai_base_url 非空但 model_provider 为空）且返回有效 codex 桶时必须保留配额显示并确定性选 codex 桶。
	shProxy := newStubSessionHost()
	shProxy.onRequest = func(method string, _ map[string]any) (json.RawMessage, error) {
		switch method {
		case protocol.MethodConfigRead:
			return json.RawMessage(`{"config":{"model_provider":null,"openai_base_url":"http://127.0.0.1:3425/backend-api/codex"}}`), nil
		case protocol.MethodAccountRateLimitsRead:
			return json.RawMessage(`{"rateLimitsByLimitId":{"aaa_promo":{"limitId":"aaa_promo","primary":{"usedPercent":95}},"codex":{"limitId":"codex","primary":{"usedPercent":12}}}}`), nil
		}
		return json.RawMessage(`{}`), nil
	}
	disc2 := newTestDiscovery(&stubDiscoveryRuntime{found: true, path: "/usr/bin/codex", fp: "fp-p", ver: "0.174.0"}, shProxy, nil)
	for i := 0; i < 20; i++ {
		res2 := disc2.ReadRateLimits(context.Background())
		if res2.IsThirdParty || res2.Snapshot == nil || res2.Snapshot.Primary == nil || res2.Snapshot.Primary.UsedPercent != 12 {
			t.Fatalf("iteration %d: local proxy with valid codex bucket should stay visible at 12%%, got %+v", i, res2)
		}
	}

	// 场景 3：自定义 model_provider="custom"（如 ChatGPT 代理）但 account/rateLimits/read 返回有效配额时，不得前置短路误判为第三方。
	shCustom := newStubSessionHost()
	storeCustom := newMemKV()
	shCustom.onRequest = func(method string, _ map[string]any) (json.RawMessage, error) {
		switch method {
		case protocol.MethodConfigRead:
			return json.RawMessage(`{"config":{"model_provider":"custom"}}`), nil
		case protocol.MethodAccountRateLimitsRead:
			return json.RawMessage(`{"rateLimits":{"planType":"plus","primary":{"usedPercent":34,"windowDurationMins":300},"secondary":{"usedPercent":92,"windowDurationMins":10080}}}`), nil
		}
		return json.RawMessage(`{}`), nil
	}
	disc3 := newTestDiscovery(&stubDiscoveryRuntime{found: true, path: "/usr/bin/codex", fp: "fp-c", ver: "0.179.0"}, shCustom, storeCustom)
	res3 := disc3.ReadRateLimits(context.Background())
	if res3.IsThirdParty || res3.AuthRequired || res3.Error != "" || res3.Snapshot == nil || res3.Snapshot.Primary == nil || res3.Snapshot.Secondary == nil {
		t.Fatalf("custom model_provider with valid rate limits should stay visible, got %+v", res3)
	}
	if res3.Snapshot.Primary.UsedPercent != 34 || res3.Snapshot.Secondary.UsedPercent != 92 {
		t.Fatalf("unexpected custom provider windows: primary=%+v secondary=%+v", res3.Snapshot.Primary, res3.Snapshot.Secondary)
	}

	// 场景 4：显式第三方 model_provider=bedrock 且 account/rateLimits/read 报 401 时，仍降级为 IsThirdParty=true 且不报鉴权失效。
	shBedrockErr := newStubSessionHost()
	shBedrockErr.onRequest = func(method string, _ map[string]any) (json.RawMessage, error) {
		switch method {
		case protocol.MethodConfigRead:
			return json.RawMessage(`{"config":{"model_provider":"bedrock"}}`), nil
		case protocol.MethodAccountRateLimitsRead:
			return nil, &protocol.RPCError{Code: 401, Message: "HTTP 401 unauthorized"}
		}
		return json.RawMessage(`{}`), nil
	}
	disc4 := newTestDiscovery(&stubDiscoveryRuntime{found: true, path: "/usr/bin/codex", fp: "fp-be", ver: "0.179.0"}, shBedrockErr, nil)
	res4 := disc4.ReadRateLimits(context.Background())
	if !res4.IsThirdParty || res4.AuthRequired || res4.Error != "" {
		t.Fatalf("bedrock provider failing rateLimits/read should downgrade to IsThirdParty=true without auth error, got %+v", res4)
	}
}

func TestPR2ServerOverloadedAutoContinuationAndTitleNameSync(t *testing.T) {
	sh := newStubSessionHost()
	var (
		mu          sync.Mutex
		turnStarts  []map[string]any
		threadNames []map[string]any
		attempt     int
	)
	sh.onRequest = func(method string, params map[string]any) (json.RawMessage, error) {
		switch method {
		case protocol.MethodThreadStart:
			if eph, _ := params["ephemeral"].(bool); eph {
				return json.RawMessage(`{"thread":{"id":"thr-title-eph"}}`), nil
			}
			return json.RawMessage(`{"thread":{"id":"thr-ov","model":"gpt-5-codex"}}`), nil
		case protocol.MethodThreadNameSet:
			mu.Lock()
			threadNames = append(threadNames, cloneMapViaJSON(params))
			mu.Unlock()
			return json.RawMessage(`{}`), nil
		case protocol.MethodTurnStart:
			tid, _ := params["threadId"].(string)
			if tid == "thr-title-eph" {
				go func() {
					sh.emitNotif(tid, "item/agentMessage/delta", map[string]any{"turnId": "ct-title", "itemId": "m-t", "delta": "修复认证流程"})
					sh.emitNotif(tid, "turn/completed", map[string]any{"turnId": "ct-title", "turn": map[string]any{"id": "ct-title", "status": "completed"}})
				}()
				return json.RawMessage(`{"turn":{"id":"ct-title"}}`), nil
			}
			mu.Lock()
			attempt++
			cur := attempt
			turnStarts = append(turnStarts, cloneMapViaJSON(params))
			mu.Unlock()
			if cur == 1 {
				go func() {
					sh.emitNotif(tid, "turn/started", map[string]any{"threadId": tid, "turn": map[string]any{"id": "ct-ov-1"}})
					sh.emitNotif(tid, "turn/completed", map[string]any{
						"threadId": tid,
						"turn": map[string]any{
							"id":     "ct-ov-1",
							"status": "failed",
							"error": map[string]any{
								"message":        "server overloaded",
								"codexErrorInfo": "serverOverloaded",
							},
						},
					})
				}()
				return json.RawMessage(`{"turn":{"id":"ct-ov-1"}}`), nil
			}
			go func() {
				sh.emitNotif(tid, "turn/started", map[string]any{"threadId": tid, "turn": map[string]any{"id": "ct-ov-2"}})
				sh.emitNotif(tid, "item/agentMessage/delta", map[string]any{"threadId": tid, "turnId": "ct-ov-2", "itemId": "m-2", "delta": "recovered"})
				sh.emitNotif(tid, "turn/completed", map[string]any{"threadId": tid, "turn": map[string]any{"id": "ct-ov-2", "status": "completed"}})
			}()
			return json.RawMessage(`{"turn":{"id":"ct-ov-2"}}`), nil
		}
		return json.RawMessage(`{}`), nil
	}

	disc := newTestDiscovery(&stubDiscoveryRuntime{found: true, path: "/usr/bin/codex", fp: "fp-ov", ver: "0.174.0"}, sh, nil)
	coord := NewSessionCoordinator(SessionOptions{
		Host:                   sh,
		Discovery:              disc,
		OverloadRetryBaseDelay: 5 * time.Millisecond,
	})
	store := newMemKV()

	run := &fakeTurnRun{
		req: pluginapi.EngineTurnRequest{
			TurnID:    "t-ov",
			SessionID: "s-ov",
			EngineID:  "codex",
			ModelID:   "gpt-5-codex",
			Text:      "solve task",
			CWD:       "/repo",
		},
		store: store,
	}
	res := coord.RunTurn(context.Background(), run)
	if res.StopReason != "done" || res.Text != "recovered" {
		t.Fatalf("expected serverOverloaded auto continuation to recover, got %+v", res)
	}
	mu.Lock()
	if len(turnStarts) != 2 {
		mu.Unlock()
		t.Fatalf("expected 2 turn/start calls, got %d", len(turnStarts))
	}
	if retryInputs, _ := turnStarts[1]["input"].([]any); len(retryInputs) != 0 {
		mu.Unlock()
		t.Fatalf("expected empty input:[] on serverOverloaded continuation, got %+v", turnStarts[1]["input"])
	}
	mu.Unlock()

	// 验证 title 动作生成标题后通过 thread/name/set 同步回原会话绑定线程。
	titleRun := &fakeTurnRun{
		req: pluginapi.EngineTurnRequest{
			TurnID:    "t-title",
			SessionID: "s-ov",
			EngineID:  "codex",
			Action:    "title",
			Text:      "请帮我修复认证流程",
			CWD:       "/repo",
		},
		store: store,
	}
	titleRes := coord.RunTurn(context.Background(), titleRun)
	if titleRes.Text != "修复认证流程" {
		t.Fatalf("unexpected title result: %+v", titleRes)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(threadNames) != 1 || threadNames[0]["threadId"] != "thr-ov" || threadNames[0]["name"] != "修复认证流程" {
		t.Fatalf("expected thread/name/set synced to thr-ov, got %+v", threadNames)
	}
}

func TestPR2CancelTerminatesBackgroundTerminalsAndSkillsInvalidate(t *testing.T) {
	sh := newStubSessionHost()
	var (
		mu             sync.Mutex
		terminatedPIDs []string
		skillsParams   []map[string]any
		turnStarted    = make(chan struct{})
	)
	sh.onRequest = func(method string, params map[string]any) (json.RawMessage, error) {
		switch method {
		case protocol.MethodThreadStart:
			return json.RawMessage(`{"thread":{"id":"thr-bg","model":"gpt-5-codex"}}`), nil
		case protocol.MethodTurnStart:
			go func() {
				sh.emitNotif("thr-bg", "turn/started", map[string]any{"threadId": "thr-bg", "turn": map[string]any{"id": "ct-bg"}})
				sh.emitNotif("thr-bg", "item/started", map[string]any{
					"threadId": "thr-bg",
					"turnId":   "ct-bg",
					"item":     map[string]any{"id": "cmd-bg", "type": "commandExecution", "command": "sleep 60", "processId": "p-99"},
				})
				close(turnStarted)
			}()
			return json.RawMessage(`{"turn":{"id":"ct-bg"}}`), nil
		case protocol.MethodTurnInterrupt:
			go func() {
				sh.emitNotif("thr-bg", "turn/completed", map[string]any{
					"threadId": "thr-bg",
					"turn":     map[string]any{"id": "ct-bg", "status": "interrupted"},
				})
			}()
			return json.RawMessage(`{}`), nil
		case protocol.MethodThreadBackgroundTerminalsList:
			return json.RawMessage(`{"data":[{"itemId":"cmd-bg","processId":"p-99","command":"sleep 60","cwd":"/repo"}],"nextCursor":null}`), nil
		case protocol.MethodThreadBackgroundTerminalsTerminate:
			mu.Lock()
			if pid, ok := params["processId"].(string); ok {
				terminatedPIDs = append(terminatedPIDs, pid)
			}
			mu.Unlock()
			return json.RawMessage(`{}`), nil
		case protocol.MethodSkillsList:
			mu.Lock()
			skillsParams = append(skillsParams, cloneMapViaJSON(params))
			mu.Unlock()
			return json.RawMessage(`{"data":[{"skills":[{"name":"lint","description":"run lint","enabled":true}]}]}`), nil
		}
		return json.RawMessage(`{}`), nil
	}

	disc := newTestDiscovery(&stubDiscoveryRuntime{found: true, path: "/usr/bin/codex", fp: "fp-bg", ver: "0.174.0"}, sh, nil)
	_ = disc.ListCommands(context.Background())
	disc.InvalidateCommandsCache()
	_ = disc.ListCommands(context.Background())

	coord := NewSessionCoordinator(SessionOptions{Host: sh, Discovery: disc})
	run := &fakeTurnRun{
		req: pluginapi.EngineTurnRequest{
			TurnID:    "t-bg",
			SessionID: "s-bg",
			EngineID:  "codex",
			ModelID:   "gpt-5-codex",
			Text:      "run long cmd",
			CWD:       "/repo",
		},
		store: newMemKV(),
	}

	done := make(chan pluginapi.EngineTurnResult, 1)
	go func() { done <- coord.RunTurn(context.Background(), run) }()
	<-turnStarted
	coord.CancelTurn(pluginapi.EngineTurnCancelBody{TurnID: "t-bg", SessionID: "s-bg"})
	res := <-done
	if res.StopReason != "aborted" {
		t.Fatalf("expected aborted stop reason, got %+v", res)
	}

	// 等待异步中断协程完成后台终端回收。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(terminatedPIDs)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(terminatedPIDs) != 1 || terminatedPIDs[0] != "p-99" {
		t.Fatalf("expected background terminal p-99 terminated on cancel, got %v", terminatedPIDs)
	}
	if len(skillsParams) != 2 || skillsParams[1]["forceReload"] != true {
		t.Fatalf("expected forceReload=true after InvalidateCommandsCache, got %+v", skillsParams)
	}
	run.mu.Lock()
	defer run.mu.Unlock()
	closedBG := false
	for _, ev := range run.evs {
		if ev.Kind == "tool_done" && ev.ToolCallID == "cmd-bg" && ev.IsError && strings.Contains(ev.ToolOutput, "interrupted") {
			closedBG = true
		}
	}
	if !closedBG {
		t.Fatalf("expected open commandExecution closed on interrupt, got events=%+v", run.evs)
	}
}

func TestPR2ThreadFallbackPreservesMCPConfigBeforeApprovalsReviewer(t *testing.T) {
	sh := newStubSessionHost()
	var attempts []map[string]any
	sh.onRequest = func(method string, params map[string]any) (json.RawMessage, error) {
		if method == protocol.MethodThreadStart {
			attempts = append(attempts, cloneMapViaJSON(params))
			if params["approvalsReviewer"] != nil {
				return nil, &protocol.RPCError{Code: -32602, Message: "invalid params"}
			}
			return json.RawMessage(`{"thread":{"id":"thr-mcp","model":"gpt-5-codex"}}`), nil
		}
		return json.RawMessage(`{}`), nil
	}
	coord := NewSessionCoordinator(SessionOptions{Host: sh})
	raw, err := coord.requestThreadWithConfigFallback(context.Background(), protocol.MethodThreadStart, map[string]any{
		"cwd":               "/repo",
		"threadSource":      "user",
		"approvalsReviewer": "user",
		"config":            map[string]any{"mcp_servers.plume.url": "http://127.0.0.1:9999"},
	}, "0.160.0")
	if err != nil || len(raw) == 0 {
		t.Fatalf("expected fallback to succeed preserving config, got err=%v", err)
	}
	last := attempts[len(attempts)-1]
	if last["config"] == nil {
		t.Fatalf("generic -32602 fallback must strip threadSource/approvalsReviewer BEFORE config (MCP), attempts=%+v", attempts)
	}
}

func TestPR2ServerOverloadedMidStreamContinuationResetsPartialDraft(t *testing.T) {
	sh := newStubSessionHost()
	var (
		mu      sync.Mutex
		attempt int
	)
	sh.onRequest = func(method string, params map[string]any) (json.RawMessage, error) {
		switch method {
		case protocol.MethodThreadStart:
			return json.RawMessage(`{"thread":{"id":"thr-ov-mid","model":"gpt-5-codex"}}`), nil
		case protocol.MethodTurnStart:
			tid, _ := params["threadId"].(string)
			mu.Lock()
			attempt++
			cur := attempt
			mu.Unlock()
			if cur == 1 {
				go func() {
					sh.emitNotif(tid, "turn/started", map[string]any{"threadId": tid, "turn": map[string]any{"id": "ct-mid-1"}})
					sh.emitNotif(tid, "item/agentMessage/delta", map[string]any{"threadId": tid, "turnId": "ct-mid-1", "itemId": "m-half", "delta": "半截输出"})
					sh.emitNotif(tid, "turn/completed", map[string]any{
						"threadId": tid,
						"turn": map[string]any{
							"id":     "ct-mid-1",
							"status": "failed",
							"error": map[string]any{
								"message":        "server overloaded",
								"codexErrorInfo": "serverOverloaded",
							},
						},
					})
				}()
				return json.RawMessage(`{"turn":{"id":"ct-mid-1"}}`), nil
			}
			go func() {
				sh.emitNotif(tid, "turn/started", map[string]any{"threadId": tid, "turn": map[string]any{"id": "ct-mid-2"}})
				sh.emitNotif(tid, "item/agentMessage/delta", map[string]any{"threadId": tid, "turnId": "ct-mid-2", "itemId": "m-full", "delta": "完整恢复回复"})
				sh.emitNotif(tid, "item/completed", map[string]any{
					"threadId": tid,
					"turnId":   "ct-mid-2",
					"item":     map[string]any{"id": "m-full", "type": "agentMessage", "phase": "final_answer", "text": "完整恢复回复"},
				})
				sh.emitNotif(tid, "turn/completed", map[string]any{"threadId": tid, "turn": map[string]any{"id": "ct-mid-2", "status": "completed"}})
			}()
			return json.RawMessage(`{"turn":{"id":"ct-mid-2"}}`), nil
		}
		return json.RawMessage(`{}`), nil
	}

	disc := newTestDiscovery(&stubDiscoveryRuntime{found: true, path: "/usr/bin/codex", fp: "fp-mid", ver: "0.178.0"}, sh, nil)
	coord := NewSessionCoordinator(SessionOptions{
		Host:                   sh,
		Discovery:              disc,
		OverloadRetryBaseDelay: 5 * time.Millisecond,
	})
	run := &fakeTurnRun{
		req: pluginapi.EngineTurnRequest{
			TurnID:    "t-ov-mid",
			SessionID: "s-ov-mid",
			EngineID:  "codex",
			ModelID:   "gpt-5-codex",
			Text:      "solve task",
			CWD:       "/repo",
		},
		store: newMemKV(),
	}
	res := coord.RunTurn(context.Background(), run)
	if res.StopReason != "done" || res.Text != "完整恢复回复" {
		t.Fatalf("expected clean recovered text without partial draft, got %+v", res)
	}
	run.mu.Lock()
	defer run.mu.Unlock()
	resets := 0
	for _, ev := range run.evs {
		if ev.Kind == "reset" {
			resets++
		}
	}
	if resets != 1 {
		t.Fatalf("expected 1 reset event emitted on continuation recovery, got %d (%+v)", resets, run.evs)
	}
}
