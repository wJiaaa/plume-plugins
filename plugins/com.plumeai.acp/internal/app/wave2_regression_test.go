package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func TestCancelUnblocksPendingApproveAndVerificationImmediately(t *testing.T) {
	approveStarted := make(chan struct{})
	var approveOutcome acpkit.PermissionOutcome
	var verifyErr error

	srv := newParityTestServer(t, func(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
		p := NewPlugin(Options{})
		promptCtx, promptCancel := context.WithCancel(context.Background())
		defer promptCancel()
		interactCtx, interactCancel := context.WithCancel(promptCtx)
		defer interactCancel()
		promptDone := make(chan struct{})
		defer close(promptDone)

		rec := &activeTurnRecord{
			turnID:         run.Request.TurnID,
			sessionID:      run.Request.SessionID,
			promptDone:     promptDone,
			cancel:         promptCancel,
			interactCtx:    interactCtx,
			interactCancel: interactCancel,
		}
		st := newTurnStreamState(promptCtx, run, antigravity.DefaultDialect, acpkit.PermissionEvalContext{
			Dialect:        antigravity.DefaultDialect,
			WorkspaceCWD:   "/repo",
			PermissionMode: "ask",
		})
		st.interactCtx = interactCtx
		st.cancelCheck = rec.wasCancelled
		defer st.dispose()

		go func() {
			<-approveStarted
			p.triggerTurnCancel(rec, nil)
		}()

		// 1. 取消时挂起的 Approve 立即唤醒并返回 cancelled（绝不返回 reject_once）。
		approveOutcome = st.handlePermission(context.Background(), acpkit.PermissionRequest{
			ToolCall: &acpkit.PermissionToolCall{ToolCallID: "tc-1", Title: "Run cmd", Kind: "execute"},
			Options: []acpkit.PermissionOption{
				{OptionID: "allow_once", Name: "Allow", Kind: "allow_once"},
				{OptionID: "reject_once", Name: "Reject", Kind: "reject_once"},
			},
		})

		// 2. 已取消回合上的 #3501 验证卡立即返回 context.Canceled。
		_, verifyErr = p.handleVerificationRecovery(interactCtx, promptCtx, run, nil, "nat-1", "", acpkit.PromptResult{}, nil)
		return pluginapi.EngineTurnResult{StopReason: "aborted"}, nil
	})
	h := plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithApproveHandler(func(ctx context.Context, _ pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
			close(approveStarted)
			<-ctx.Done()
			return pluginsdk.ApproveResult{}, ctx.Err()
		}),
		plugintest.WithAskHumanHandler(func(ctx context.Context, _ pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error) {
			<-ctx.Done()
			return pluginsdk.AskHumanResult{}, ctx.Err()
		}),
	)

	start := time.Now()
	if _, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: "antigravity", Text: "go"}); err != nil {
		t.Fatalf("RunEngineTurn failed: %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("expected immediate cancel settlement without 15s hang, took %v", time.Since(start))
	}
	if approveOutcome.Outcome != "cancelled" {
		t.Fatalf("expected cancelled outcome on cancel, got %+v", approveOutcome)
	}
	if !errors.Is(verifyErr, context.Canceled) {
		t.Fatalf("expected context.Canceled from verification recovery, got %v", verifyErr)
	}
}

func TestPayloadSanitizationPassesStrictV21Decoders(t *testing.T) {
	hugeText := strings.Repeat("你好世界<>\"\\", 60000) // > 480 KiB raw & even larger JSON
	hugeInput, _ := json.Marshal(map[string]any{"blob": strings.Repeat("x", 300*1024)})
	ev := sanitizeTurnEvent(pluginapi.EngineTurnEvent{
		TurnID:     "turn-1",
		SessionID:  "sess-1",
		Kind:       "tool_done",
		ToolCallID: strings.Repeat("call_id_", 30),
		ToolName:   "bad\nname\t" + strings.Repeat("a", 150),
		ToolInput:  hugeInput,
		ToolOutput: hugeText,
		Text:       hugeText,
		DiffPath:   "/repo/a\x00.go",
		DiffOld:    hugeText,
		DiffNew:    hugeText,
	})
	rawEv, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	if _, err := pluginapi.DecodeEngineTurnEvent(rawEv); err != nil {
		t.Fatalf("sanitized EngineTurnEvent must pass strict v2.1 decoder: %v", err)
	}

	res := sanitizeTurnResult(pluginapi.EngineTurnResult{
		StopReason:   "error",
		Text:         hugeText,
		Thinking:     hugeText,
		ErrorMessage: hugeText,
	})
	rawRes, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	if _, err := pluginapi.DecodeEngineTurnResult(rawRes); err != nil {
		t.Fatalf("sanitized EngineTurnResult must pass strict v2.1 decoder: %v", err)
	}
}

func TestStreamPlanCommandsCancelledToolDeltaAndResourceChunks(t *testing.T) {
	var updatedCmds []acpkit.SlashCommand
	srv := newParityTestServer(t, func(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
		st := newTurnStreamState(ctx, run, antigravity.DefaultDialect, acpkit.PermissionEvalContext{})
		st.onCommandsUpdate = func(cmds []acpkit.SlashCommand) { updatedCmds = cmds }
		st.seedPeakTokens(10000)
		defer st.dispose()

		// 1. plan_update -> 合成 todo_write；plan_removed -> 清空 todos。
		st.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "plan_update",
			"entries": []any{
				map[string]any{"title": "Step A", "status": "done"},
				map[string]any{"title": "Step B", "status": "in_progress"},
			},
		})
		st.handleSessionUpdate(acpkit.RawSessionUpdate{"sessionUpdate": "plan_removed"})

		// 2. available_commands_update 更新缓存命令。
		st.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "available_commands_update",
			"availableCommands": []any{
				map[string]any{"name": "plan", "description": "Plan mode"},
				map[string]any{"name": "logout", "description": "Withheld"},
			},
		})

		// 3. cancelled 工具发出 tool_done(isError=true)，非前缀替换输出安全发射增量。
		st.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "tool_call", "toolCallId": "tc-delta", "toolName": "bash", "status": "in_progress",
			"rawOutput": "中文前缀",
		})
		st.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "tool_call_update", "toolCallId": "tc-delta", "status": "in_progress",
			"rawOutput": "完全替换的新内容",
		})
		st.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "tool_call_update", "toolCallId": "tc-delta", "status": "cancelled",
		})

		// 4. CleanSessionTitle 返回空串时绝不回落未清洗原始标题。
		st.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "session_info_update", "title": "<think>only thinking</think>",
		})

		// 5. resource 与 resource_link 块提取文本，负数用量忽略，压缩重置峰值。
		st.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "agent_message_chunk",
			"content":       map[string]any{"type": "resource", "resource": map[string]any{"text": "embedded-res"}},
		})
		st.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "agent_message_chunk",
			"content":       map[string]any{"type": "resource_link", "title": "doc-link"},
		})
		st.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "usage_update", "used": float64(-50), "size": float64(100000),
		})
		st.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "usage_update", "used": float64(2000), "size": float64(100000),
		})
		if !st.wasCompacted() || st.peakTokens() != 2000 {
			t.Errorf("expected mid-turn compaction to reset peak to 2000, compacted=%v peak=%d", st.wasCompacted(), st.peakTokens())
		}
		return pluginapi.EngineTurnResult{StopReason: "done", Text: st.text()}, nil
	})
	h := plugintest.New(t, srv, plugintest.WithAllCapabilities())
	res, events, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: "antigravity", Text: "go"})
	if err != nil {
		t.Fatalf("RunEngineTurn: %v", err)
	}
	if len(updatedCmds) != 1 || updatedCmds[0].Name != "plan" {
		t.Fatalf("expected available_commands_update cached without logout, got %+v", updatedCmds)
	}
	if !strings.Contains(res.Text, "embedded-res") || !strings.Contains(res.Text, "doc-link") {
		t.Fatalf("expected resource & resource_link text extracted, got %q", res.Text)
	}

	var sawPlanTodos, sawPlanCleared, sawCancelDone, sawBadTitle, sawReplacedDelta bool
	for _, ev := range events {
		if ev.Kind == "tool_done" && ev.ToolName == "todo_write" {
			if strings.Contains(string(ev.ToolInput), `"completed"`) {
				sawPlanTodos = true
			}
			if strings.Contains(string(ev.ToolInput), `"todos":[]`) {
				sawPlanCleared = true
			}
		}
		if ev.Kind == "tool_done" && ev.ToolCallID == "tc-delta" && ev.IsError {
			sawCancelDone = true
		}
		if ev.Kind == "tool_output_delta" && ev.ToolCallID == "tc-delta" && ev.ToolOutput == "完全替换的新内容" {
			sawReplacedDelta = true
		}
		if ev.Kind == "session_title" {
			sawBadTitle = true
		}
	}
	if !sawPlanTodos || !sawPlanCleared || !sawCancelDone || !sawReplacedDelta || sawBadTitle {
		t.Fatalf("stream checks failed: planTodos=%v planCleared=%v cancelDone=%v replacedDelta=%v badTitle=%v",
			sawPlanTodos, sawPlanCleared, sawCancelDone, sawReplacedDelta, sawBadTitle)
	}
}

func TestInteractionApproveAlwaysAndElicitationStructuredAnswersAndSkip(t *testing.T) {
	var gotApprove pluginsdk.ApproveRequest
	var gotAsks []pluginsdk.AskHumanRequest
	var elRes acpkit.ElicitationResult

	srv := newParityTestServer(t, func(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
		st := newTurnStreamState(ctx, run, antigravity.DefaultDialect, acpkit.PermissionEvalContext{
			Dialect:        antigravity.DefaultDialect,
			WorkspaceCWD:   "/repo",
			PermissionMode: "ask",
		})
		defer st.dispose()
		_ = st.handlePermission(ctx, acpkit.PermissionRequest{
			ToolCall: &acpkit.PermissionToolCall{
				ToolCallID: "tc-perm", Title: "Run tests", Kind: "execute",
				RawInput: map[string]any{"command": "go test ./..."},
			},
			Options: []acpkit.PermissionOption{
				{OptionID: "allow_once", Name: "Allow once", Kind: "allow_once"},
				{OptionID: "allow_always", Name: "Allow always", Kind: "allow_always"},
			},
		})

		elRes = st.handleElicitation(ctx, acpkit.ElicitationRequest{
			RequestedSchema: map[string]any{
				"required": []any{"q1"},
				"properties": map[string]any{
					"q1":       map[string]any{"type": "array", "title": "Tags", "items": map[string]any{"enum": []any{"A", "B"}}},
					"q1_other": map[string]any{"type": "string"},
					"q2":       map[string]any{"type": "string", "title": "Optional note"},
				},
			},
		})
		return pluginapi.EngineTurnResult{StopReason: "done"}, nil
	})

	askIdx := 0
	h := plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithApproveHandler(func(_ context.Context, req pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
			gotApprove = req
			return pluginsdk.ApproveResult{Approved: true, Always: true}, nil
		}),
		plugintest.WithAskHumanHandler(func(_ context.Context, req pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error) {
			gotAsks = append(gotAsks, req)
			askIdx++
			if askIdx == 1 {
				return pluginsdk.AskHumanResult{Answered: true, Answers: []string{"A", "CustomTag"}}, nil
			}
			return pluginsdk.AskHumanResult{Skipped: true}, nil
		}),
	)
	if _, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: "antigravity", Text: "go"}); err != nil {
		t.Fatalf("RunEngineTurn: %v", err)
	}
	if !gotApprove.AllowAlways || gotApprove.Subject != "go test ./..." || gotApprove.Reason == "" {
		t.Fatalf("expected AllowAlways+Subject+Reason populated, got %+v", gotApprove)
	}
	if len(gotAsks) != 2 || gotAsks[0].SelectionMode != "multi" || !gotAsks[0].AllowCustomInput || !gotAsks[1].AllowSkip {
		t.Fatalf("unexpected AskHuman metadata: %+v", gotAsks)
	}
	if elRes.Action != "accept" || elRes.Content["q1_other"] != "CustomTag" {
		t.Fatalf("expected structured multi-select answers + skipped optional q2, got %+v", elRes)
	}
	if _, hasQ2 := elRes.Content["q2"]; hasQ2 {
		t.Fatalf("skipped optional question q2 must be omitted, got %+v", elRes.Content)
	}
}

func TestSettingsFullPermissionModeWindowsPathsAndBriefingAfterSlash(t *testing.T) {
	// EffectivePermissionMode("follow", "full") 必须保留 "full"，显式锁定 ask/auto 时仍遵守插件策略。
	if got := EffectivePermissionMode("follow", "full"); got != "full" {
		t.Fatalf("EffectivePermissionMode(follow, full) = %q, want full", got)
	}
	if got := EffectivePermissionMode("auto", "full"); got != "auto" {
		t.Fatalf("EffectivePermissionMode(auto, full) = %q, want auto", got)
	}
	if got := EffectivePermissionMode("ask", "full"); got != "ask" {
		t.Fatalf("EffectivePermissionMode(ask, full) = %q, want ask", got)
	}

	// P1-14: USERPROFILE + Windows CWD + ~\ & // blocked roots
	t.Setenv("USERPROFILE", `C:\Users\Alice`)
	if !isRootOrHome(`c:/users/alice/`) {
		t.Fatal("isRootOrHome must recognize USERPROFILE case-insensitively on Windows paths")
	}
	if got := CanonicalizeWorkspaceCWD(`c:/repo/sub/../app/`); got != `C:\repo\app` {
		t.Fatalf("CanonicalizeWorkspaceCWD Windows normalization = %q, want C:\\repo\\app", got)
	}
	roots, err := ParseExtraBlockedRootsInput("~/.ssh\n~\\secrets\n//fileserver/vault")
	if err != nil || len(roots) != 3 {
		t.Fatalf("ParseExtraBlockedRootsInput must accept ~\\ and // UNC, got roots=%v err=%v", roots, err)
	}

	// P1-5: 首轮为 /plan 跳过 Briefing，第二轮普通消息（!isFirstTurn && !BriefingDelivered）仍递送 Briefing。
	p1, delivered1, _ := BuildContextPrefixText("/plan design", "brief-body", "sys-body", true, false, nil)
	if p1 != "" || delivered1 {
		t.Fatalf("slash command turn must not inject prefix, got p1=%q delivered=%v", p1, delivered1)
	}
	p2, delivered2, _ := BuildContextPrefixText("implement now", "brief-body", "sys-body", true, false, nil)
	if !delivered2 || !strings.Contains(p2, "brief-body") || !strings.Contains(p2, "sys-body") {
		t.Fatalf("first non-slash turn must deliver briefing and fallback sys prompt, got p2=%q delivered=%v", p2, delivered2)
	}
}

func TestSessionOptionsDriftAndEstablishSessionFailFastAndMCPFingerprint(t *testing.T) {
	// 1. buildOrderedConfigUpdates 切换模型时即使旧模型 thought_level 相同或缺失，仍追加 thought_level。
	opts := []acpkit.ConfigOption{
		{ID: "model", Category: "model", CurrentValue: "m1"},
		{ID: "thought_level", Category: "thought_level", CurrentValue: "high"},
	}
	updates := buildOrderedConfigUpdates(opts, "default", "m2", "high")
	if len(updates) != 2 || updates[0].Category != "model" || updates[1].Category != "thought_level" {
		t.Fatalf("expected model + thought_level updates on model switch, got %+v", updates)
	}

	// 2. establishSession: 401 快速失败不回退 SessionLoad/SessionNew；MCPFingerprint 变更走 SessionNew。
	var methods []string
	var mu sync.Mutex
	br := &sessionTestBridge{
		listeners: make(map[string]func(pluginapi.ProcessStdioEvent)),
		onRPC: func(method string, id any, params map[string]any) (string, bool) {
			mu.Lock()
			methods = append(methods, method)
			mu.Unlock()
			switch method {
			case "session/resume":
				if params["sessionId"] == "unauth-sess" {
					return fmt.Sprintf(`{"jsonrpc":"2.0","id":%v,"error":{"code":-32001,"message":"HTTP 401 UNAUTHENTICATED"}}`, id), true
				}
				return fmt.Sprintf(`{"jsonrpc":"2.0","id":%v,"result":{}}`, id), true
			case "session/new":
				return fmt.Sprintf(`{"jsonrpc":"2.0","id":%v,"result":{"sessionId":"new-sess"}}`, id), true
			case "session/set_mode":
				return fmt.Sprintf(`{"jsonrpc":"2.0","id":%v,"error":{"code":-32603,"message":"cannot set default mode"}}`, id), true
			case "session/set_config_option":
				return fmt.Sprintf(`{"jsonrpc":"2.0","id":%v,"result":{"configOptions":[]}}`, id), true
			}
			return "", false
		},
	}
	rpc, _ := acpkit.NewRPCClient(acpkit.RPCClientOptions{Bridge: br, ProcID: "ps-1"})
	defer rpc.Dispose("done", nil)
	conn, _ := acpkit.NewConnection(acpkit.ConnectionOptions{RPC: rpc, Dialect: antigravity.DefaultDialect})

	_, _, err := establishSession(context.Background(), conn, &acpkit.PersistedSessionState{
		NativeSessionID: "unauth-sess", CanonicalCWD: "/repo", MCPFingerprint: "fp1",
	}, "/repo", "/repo", nil, nil, "fp1", SystemPromptDelivery{}, false)
	if err == nil || !antigravity.IsUnauthorizedError(err) {
		t.Fatalf("expected fail-fast 401 error, got %v", err)
	}
	if len(methods) != 1 || methods[0] != "session/resume" {
		t.Fatalf("401 on resume must NOT fall back to load/new, called=%v", methods)
	}

	// MCPFingerprint 变化 -> 直接走 session/new。
	methods = nil
	resNew, isFirst, err := establishSession(context.Background(), conn, &acpkit.PersistedSessionState{
		NativeSessionID: "old-sess", CanonicalCWD: "/repo", MCPFingerprint: "fp1",
	}, "/repo", "/repo", nil, nil, "fp2", SystemPromptDelivery{}, false)
	if err != nil || !isFirst || resNew.SessionID != "new-sess" || len(methods) != 1 || methods[0] != "session/new" {
		t.Fatalf("MCPFingerprint drift must re-establish via session/new, res=%+v isFirst=%v methods=%v err=%v", resNew, isFirst, methods, err)
	}

	// applySessionOptions: SessionSetMode("default") 失败绝不吞错。
	err = applySessionOptions(context.Background(), conn, &acpkit.SessionNewResult{
		SessionID: "s-1",
		Modes:     &acpkit.SessionModes{CurrentModeID: "plan"},
	}, false, "", "")
	if err == nil {
		t.Fatal("applySessionOptions must NOT swallow SessionSetMode(default) error")
	}

	// applySessionOptions: ConfigOptions 为空时下发 model 与 thought_level。
	methods = nil
	if err := applySessionOptions(context.Background(), conn, &acpkit.SessionNewResult{SessionID: "s-empty"}, false, "m2", "high"); err != nil {
		t.Fatalf("empty ConfigOptions fallback failed: %v", err)
	}
	if len(methods) != 2 || methods[0] != "session/set_config_option" || methods[1] != "session/set_config_option" {
		t.Fatalf("expected both model and thought_level applied when ConfigOptions empty, methods=%v", methods)
	}
}

func TestSteerModeDriftRejectionAndCancelAndUsageReentrancy(t *testing.T) {
	p := NewPlugin(Options{})
	interactCtx, interactCancel := context.WithCancel(context.Background())
	defer interactCancel()
	var promptCanceled atomic.Bool

	br := &sessionTestBridge{
		listeners: make(map[string]func(pluginapi.ProcessStdioEvent)),
		onRPC: func(method string, _ any, _ map[string]any) (string, bool) {
			return "", false
		},
	}
	rpc, _ := acpkit.NewRPCClient(acpkit.RPCClientOptions{Bridge: br, ProcID: "ps-steer"})
	defer rpc.Dispose("done", nil)
	conn, _ := acpkit.NewConnection(acpkit.ConnectionOptions{RPC: rpc, Dialect: antigravity.DefaultDialect})

	rec := &activeTurnRecord{
		turnID:          "t-steer",
		sessionID:       "s-steer",
		nativeSessionID: "nat-steer",
		permissionMode:  "ask",
		readOnly:        false,
		conn:            conn,
		promptDone:      make(chan struct{}),
		interactCtx:     interactCtx,
		interactCancel:  interactCancel,
		promptCtx:       interactCtx,
		flight:          newTurnFlight(),
	}
	p.registerActiveTurn(rec)

	// 1. 权限模式或只读模式变更时拒绝 steer。
	res1, _ := p.steerTurn(context.Background(), pluginapi.EngineTurnSteerRequest{
		TurnID: "t-steer", Text: "next", PermissionMode: "auto",
	}, nil)
	if res1.Accepted {
		t.Fatalf("expected steer rejected when permissionMode changed, got %+v", res1)
	}
	ro := true
	res2, _ := p.steerTurn(context.Background(), pluginapi.EngineTurnSteerRequest{
		TurnID: "t-steer", Text: "next", ReadOnly: &ro,
	}, nil)
	if res2.Accepted {
		t.Fatalf("expected steer rejected when readOnly changed, got %+v", res2)
	}

	// 2. 同模式下受理 steer，且 CancelTurn 取消在途 steer。
	res3, _ := p.steerTurn(context.Background(), pluginapi.EngineTurnSteerRequest{
		TurnID: "t-steer", Text: "keep going", PermissionMode: "ask",
	}, nil)
	if !res3.Accepted {
		t.Fatalf("expected matching-mode steer accepted, got %+v", res3)
	}
	p.triggerTurnCancel(rec, nil)
	doneCh := make(chan struct{})
	go func() {
		if rec.flight.waitSteersDone(2 * time.Second) {
			promptCanceled.Store(true)
		}
		close(doneCh)
	}()
	select {
	case <-doneCh:
		if !promptCanceled.Load() {
			t.Fatal("expected steer goroutine settled on cancel")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight steer was not cancelled by triggerTurnCancel")
	}

	// 3. executeManualUsageQuery 重入保护。
	p.mu.Lock()
	p.usageLoading = true
	p.mu.Unlock()
	reRes := p.executeManualUsageQuery(context.Background(), nil)
	if reRes.OK || !strings.Contains(reRes.Error, "正在进行") {
		t.Fatalf("expected re-entrancy guard error, got %+v", reRes)
	}
}

type sessionTestBridge struct {
	mu        sync.Mutex
	listeners map[string]func(pluginapi.ProcessStdioEvent)
	onRPC     func(method string, id any, params map[string]any) (string, bool)
}

func (b *sessionTestBridge) Resolve(_ context.Context, _ pluginsdk.ProcessResolveRequest) (enginekit.ResolveResult, error) {
	return enginekit.ResolveResult{Found: true}, nil
}

func (b *sessionTestBridge) Spawn(_ context.Context, _ pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
	return pluginsdk.ProcessSpawnResult{ProcID: "ps-1"}, nil
}

func (b *sessionTestBridge) Write(_ context.Context, procID string, data []byte) (pluginsdk.ProcessWriteResult, error) {
	var msg map[string]any
	if json.Unmarshal(data, &msg) == nil && b.onRPC != nil {
		method, _ := msg["method"].(string)
		params, _ := msg["params"].(map[string]any)
		if resp, ok := b.onRPC(method, msg["id"], params); ok {
			b.mu.Lock()
			fn := b.listeners[procID]
			b.mu.Unlock()
			if fn != nil {
				go fn(pluginapi.ProcessStdioEvent{ProcID: procID, Kind: "stdout", Text: resp + "\n"})
			}
		}
	}
	return pluginsdk.ProcessWriteResult{BytesWritten: len(data)}, nil
}

func (b *sessionTestBridge) CloseStdin(_ context.Context, _ string) error { return nil }

func (b *sessionTestBridge) Kill(_ context.Context, _ string, _ bool) (pluginsdk.ProcessKillResult, error) {
	return pluginsdk.ProcessKillResult{OK: true}, nil
}

func (b *sessionTestBridge) OnEvent(procID string, fn func(pluginapi.ProcessStdioEvent)) func() {
	b.mu.Lock()
	b.listeners[procID] = fn
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		delete(b.listeners, procID)
		b.mu.Unlock()
	}
}
