package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/presets"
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
			engineID:       presets.EngineAntigravity,
			sessionID:      run.Request.SessionID,
			promptDone:     promptDone,
			cancel:         promptCancel,
			interactCtx:    interactCtx,
			interactCancel: interactCancel,
		}
		st := newTurnStreamState(promptCtx, run, presets.Default(), acpkit.ApprovalBridgeContext{
			Dialect:      antigravity.DefaultDialect,
			WorkspaceCWD: "/repo",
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
			ToolCall: &acpkit.ToolCall{ToolCallID: "tc-1", Title: "Run cmd", Kind: "execute"},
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
		t.Fatalf("expected immediate cancel settlement without hang, took %v", time.Since(start))
	}
	if approveOutcome.Outcome != "cancelled" {
		t.Fatalf("expected cancelled outcome on cancel, got %+v", approveOutcome)
	}
	if !errors.Is(verifyErr, context.Canceled) {
		t.Fatalf("expected context.Canceled from verification recovery, got %v", verifyErr)
	}
}

func TestPayloadSanitizationPassesStrictV21Decoders(t *testing.T) {
	hugeText := strings.Repeat("你好世界<>\"\\", 60000)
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
		t.Fatalf("sanitized EngineTurnEvent must pass strict decoder: %v", err)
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
		t.Fatalf("sanitized EngineTurnResult must pass strict decoder: %v", err)
	}
}

func TestStreamPlanCommandsCancelledToolDeltaAndResourceChunks(t *testing.T) {
	var updatedCmds []acpkit.SlashCommand
	srv := newParityTestServer(t, func(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
		st := newTurnStreamState(ctx, run, presets.Default(), acpkit.ApprovalBridgeContext{})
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

		// 3. 滚动输出按后缀-前缀重叠发射增量尾巴，完全无法对齐时不重复刷屏，cancelled 发射 tool_done(isError=true)。
		st.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "tool_call", "toolCallId": "tc-delta", "toolName": "bash", "status": "in_progress",
			"rawOutput": "line1\nline2\nline3\n",
		})
		st.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "tool_call_update", "toolCallId": "tc-delta", "status": "in_progress",
			"rawOutput": "line2\nline3\nline4\n",
		})
		st.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "tool_call_update", "toolCallId": "tc-delta", "status": "in_progress",
			"rawOutput": "completely-disjoint-frame",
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

	var sawPlanTodos, sawPlanCleared, sawCancelDone, sawBadTitle, sawOverlapDelta, sawDisjointDup bool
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
		if ev.Kind == "tool_output_delta" && ev.ToolCallID == "tc-delta" {
			if ev.ToolOutput == "line4\n" {
				sawOverlapDelta = true
			}
			if ev.ToolOutput == "completely-disjoint-frame" {
				sawDisjointDup = true
			}
		}
		if ev.Kind == "session_title" {
			sawBadTitle = true
		}
	}
	if !sawPlanTodos || !sawPlanCleared || !sawCancelDone || !sawOverlapDelta || sawDisjointDup || sawBadTitle {
		t.Fatalf("stream checks failed: planTodos=%v planCleared=%v cancelDone=%v overlapDelta=%v disjointDup=%v badTitle=%v",
			sawPlanTodos, sawPlanCleared, sawCancelDone, sawOverlapDelta, sawDisjointDup, sawBadTitle)
	}
}

func TestInteractionApproveAlwaysAndElicitationStructuredAnswersAndSkip(t *testing.T) {
	var gotApprove pluginsdk.ApproveRequest
	var permOut acpkit.PermissionOutcome
	var gotAsks []pluginsdk.AskHumanRequest
	var elRes acpkit.ElicitationResult

	srv := newParityTestServer(t, func(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
		st := newTurnStreamState(ctx, run, presets.Default(), acpkit.ApprovalBridgeContext{
			Dialect:      antigravity.DefaultDialect,
			WorkspaceCWD: "/repo",
		})
		defer st.dispose()
		permOut = st.handlePermission(ctx, acpkit.PermissionRequest{
			ToolCall: &acpkit.ToolCall{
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
				"properties": map[string]any{
					"q1":       map[string]any{"type": "string", "title": "Mode", "enum": []any{"A", "B"}},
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
			return pluginsdk.ApproveResult{Decision: pluginapi.ApproveDecisionAlwaysAllow}, nil
		}),
		plugintest.WithAskHumanHandler(func(_ context.Context, req pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error) {
			gotAsks = append(gotAsks, req)
			askIdx++
			if askIdx == 1 {
				return pluginsdk.AskHumanResult{Answered: true, Answer: "CustomMode"}, nil
			}
			return pluginsdk.AskHumanResult{Skipped: true}, nil
		}),
	)
	if _, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: "antigravity", Text: "go"}); err != nil {
		t.Fatalf("RunEngineTurn: %v", err)
	}
	if gotApprove.Command != "go test ./..." || gotApprove.Op != pluginapi.ApproveOpBash || gotApprove.Enforcement != pluginsdk.EnforcementUnsandboxed {
		t.Fatalf("unexpected bridged ApproveRequest: %+v", gotApprove)
	}
	// Plume 独占永久授权：即便宿主返回 Always=true，也仅回传 allow_once。
	if permOut.Outcome != "selected" || permOut.OptionID != "allow_once" {
		t.Fatalf("expected allow_once sent to CLI even when host approved always, got %+v", permOut)
	}
	if len(gotAsks) != 2 || gotAsks[0].SelectionMode != "single" || !gotAsks[0].AllowCustomInput || !gotAsks[1].AllowSkip {
		t.Fatalf("unexpected AskHuman metadata: %+v", gotAsks)
	}
	if elRes.Action != "accept" || elRes.Content["q1_other"] != "CustomMode" {
		t.Fatalf("expected structured answer in q1_other + skipped optional q2, got %+v", elRes)
	}
	if _, hasQ2 := elRes.Content["q2"]; hasQ2 {
		t.Fatalf("skipped optional question q2 must be omitted, got %+v", elRes.Content)
	}
}

func TestSettingsWindowsPathsExtraRootsAndBriefingAfterSlash(t *testing.T) {
	if got := CanonicalizeWorkspaceCWD(`c:/repo/sub/../app/`); got != `C:\repo\app` {
		t.Fatalf("CanonicalizeWorkspaceCWD Windows normalization = %q, want C:\\repo\\app", got)
	}
	// NormalizeExtraRoots 严格过滤含通配符 * / ? 的非法路径并去重排序。
	roots := NormalizeExtraRoots("/repo", []string{"/repo", "/extra/b", "/extra/a*", "/extra/c?", "/extra/a"})
	if len(roots) != 2 || roots[0] != "/extra/a" || roots[1] != "/extra/b" {
		t.Fatalf("unexpected NormalizeExtraRoots: %v", roots)
	}
	if _, err := ValidateOverridePath("relative/agy"); err == nil {
		t.Fatal("expected relative override path rejected")
	}
	prev := defaultSettings()
	next := prev
	next.OverridePathGemini = "/usr/local/bin/gemini"
	changed := ChangedEngineIDs(prev, next)
	if len(changed) != 1 || changed[0] != presets.EngineGemini {
		t.Fatalf("expected only gemini marked changed, got %v", changed)
	}

	// 首轮为 /plan 跳过 Briefing，第二轮普通消息（!BriefingDelivered）仍递送 Briefing。
	p1, delivered1, _ := BuildContextPrefixText("/plan design", "brief-body", "sys-body", true, false, false, true, nil)
	if p1 != "" || delivered1 {
		t.Fatalf("slash command turn must not inject prefix, got p1=%q delivered=%v", p1, delivered1)
	}
	p2, delivered2, _ := BuildContextPrefixText("implement now", "brief-body", "sys-body", true, false, false, true, nil)
	if !delivered2 || !strings.Contains(p2, "brief-body") || !strings.Contains(p2, "sys-body") {
		t.Fatalf("first non-slash turn must deliver briefing and fallback sys prompt, got p2=%q delivered=%v", p2, delivered2)
	}
}

func TestSessionOptionsEstablishSessionFailFastAndMCPFingerprint(t *testing.T) {
	var (
		mu      sync.Mutex
		methods []string
	)
	proc := newFakeACPProcess("/repo", func(msg map[string]any, emit func(any)) {
		method, _ := msg["method"].(string)
		id := msg["id"]
		params, _ := msg["params"].(map[string]any)
		mu.Lock()
		methods = append(methods, method)
		mu.Unlock()
		switch method {
		case "session/resume":
			if params["sessionId"] == "unauth-sess" {
				go emit(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32001, "message": "HTTP 401 UNAUTHENTICATED"}})
				return
			}
			go emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{}})
		case "session/new":
			go emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"sessionId": "new-sess"}})
		case "session/set_mode":
			go emit(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32603, "message": "cannot set default mode"}})
		case "session/set_config_option":
			go emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"configOptions": []any{}}})
		}
	})
	rpc, err := acpkit.NewRPCClient(acpkit.RPCClientOptions{Process: proc})
	if err != nil {
		t.Fatalf("NewRPCClient: %v", err)
	}
	defer rpc.Dispose("done", nil)
	conn, err := acpkit.NewConnection(acpkit.ConnectionOptions{RPC: rpc, Dialect: antigravity.DefaultDialect})
	if err != nil {
		t.Fatalf("NewConnection: %v", err)
	}

	// 1. 401 快速失败不回退 session/load 或 session/new。
	_, err = establishSessionForPreset(context.Background(), establishSessionParams{
		Preset:     presets.Default(),
		Conn:       conn,
		LaunchFP:   "fp-launch",
		SessionCWD: "/repo",
		Persisted: &acpkit.PersistedSessionState{
			EngineID:                presets.EngineAntigravity,
			NativeSessionID:         "unauth-sess",
			CanonicalCWD:            "/repo",
			LaunchConfigFingerprint: "fp-launch",
			MCPFingerprint:          acpkit.ComputeMCPFingerprint(nil),
		},
	})
	if err == nil || !antigravity.IsUnauthorizedError(err) {
		t.Fatalf("expected fail-fast 401 error, got %v", err)
	}
	mu.Lock()
	called := append([]string(nil), methods...)
	methods = nil
	mu.Unlock()
	if len(called) != 1 || called[0] != "session/resume" {
		t.Fatalf("401 on resume must NOT fall back to load/new, called=%v", called)
	}

	// 2. MCPFingerprint 变化 -> 直接走 session/new。
	outNew, err := establishSessionForPreset(context.Background(), establishSessionParams{
		Preset:     presets.Default(),
		Conn:       conn,
		LaunchFP:   "fp-launch",
		SessionCWD: "/repo",
		HostMCP:    []pluginapi.EngineMCPServer{{Name: "srv", URL: "http://127.0.0.1:9999/mcp"}},
		Persisted: &acpkit.PersistedSessionState{
			EngineID:                presets.EngineAntigravity,
			NativeSessionID:         "old-sess",
			CanonicalCWD:            "/repo",
			LaunchConfigFingerprint: "fp-launch",
			MCPFingerprint:          "stale-fp",
		},
	})
	if err != nil || outNew.Result.Action != "created" || outNew.Result.Session.SessionID != "new-sess" {
		t.Fatalf("MCPFingerprint drift must re-establish via session/new, out=%+v err=%v", outNew, err)
	}

	// 3. applySessionOptionsForPreset: SessionSetMode("default") 失败绝不吞错。
	_, err = applySessionOptionsForPreset(context.Background(), applyOptionsInput{
		Preset: presets.Default(),
		Conn:   conn,
		SessionRes: &acpkit.SessionNewResult{
			SessionID: "s-1",
			Modes: &acpkit.SessionModes{
				CurrentModeID:  "plan",
				AvailableModes: []acpkit.SessionMode{{ID: "default"}, {ID: "plan"}},
			},
		},
		PermissionMode: "ask",
	})
	if err == nil {
		t.Fatal("applySessionOptionsForPreset must NOT swallow SessionSetMode(default) error")
	}

	// 4. 空 ConfigOptions 下发 model 且不盲发 thought_level；带 thought_level 选项时显式下发。
	mu.Lock()
	methods = nil
	mu.Unlock()
	if _, err := applySessionOptionsForPreset(context.Background(), applyOptionsInput{
		Preset: presets.Default(),
		Conn:   conn,
		SessionRes: &acpkit.SessionNewResult{
			SessionID: "s-with-think",
			ConfigOptions: []acpkit.ConfigOption{
				{ConfigID: "model", Category: "model", CurrentValue: "m1"},
				{ConfigID: "thought_level", Category: "thought_level", CurrentValue: "low", Options: []acpkit.ConfigOptionValue{{Value: "low"}, {Value: "high"}}},
			},
		},
		ModelID:        "m2",
		ThinkingEffort: "high",
	}); err != nil {
		t.Fatalf("applySessionOptionsForPreset model+thinking failed: %v", err)
	}
	mu.Lock()
	called = append([]string(nil), methods...)
	mu.Unlock()
	if len(called) != 2 || called[0] != "session/set_config_option" || called[1] != "session/set_config_option" {
		t.Fatalf("expected 2 set_config_option calls (model + thought_level), got %v", called)
	}
}

func TestSteerModeDriftRejectionAndCancelAndUsageReentrancy(t *testing.T) {
	p := NewPlugin(Options{})
	interactCtx, interactCancel := context.WithCancel(context.Background())
	defer interactCancel()
	var promptCanceled atomic.Bool

	var (
		steerMu     sync.Mutex
		steerReqID  any
		steerEmitFn func(any)
	)
	proc := newFakeACPProcess("/repo", func(msg map[string]any, emit func(any)) {
		switch msg["method"] {
		case "session/prompt":
			steerMu.Lock()
			steerReqID = msg["id"]
			steerEmitFn = emit
			steerMu.Unlock()
		case "session/cancel":
			steerMu.Lock()
			rid, fn := steerReqID, steerEmitFn
			steerReqID = nil
			steerMu.Unlock()
			if rid != nil && fn != nil {
				go fn(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"stopReason": "cancelled"}})
			}
		}
	})
	rpc, err := acpkit.NewRPCClient(acpkit.RPCClientOptions{Process: proc})
	if err != nil {
		t.Fatalf("NewRPCClient: %v", err)
	}
	defer rpc.Dispose("done", nil)
	conn, err := acpkit.NewConnection(acpkit.ConnectionOptions{RPC: rpc, Dialect: antigravity.DefaultDialect})
	if err != nil {
		t.Fatalf("NewConnection: %v", err)
	}

	rec := &activeTurnRecord{
		turnID:          "t-steer",
		engineID:        presets.EngineAntigravity,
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
		TurnID: "t-steer", EngineID: presets.EngineAntigravity, Text: "next", PermissionMode: "auto",
	}, nil)
	if res1.Accepted {
		t.Fatalf("expected steer rejected when permissionMode changed, got %+v", res1)
	}
	ro := true
	res2, _ := p.steerTurn(context.Background(), pluginapi.EngineTurnSteerRequest{
		TurnID: "t-steer", EngineID: presets.EngineAntigravity, Text: "next", ReadOnly: &ro,
	}, nil)
	if res2.Accepted {
		t.Fatalf("expected steer rejected when readOnly changed, got %+v", res2)
	}

	// 2. 同模式下受理 steer，且 CancelTurn 取消在途 steer。
	res3, _ := p.steerTurn(context.Background(), pluginapi.EngineTurnSteerRequest{
		TurnID: "t-steer", EngineID: presets.EngineAntigravity, Text: "keep going", PermissionMode: "ask",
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
	if reRes.OK || !strings.Contains(strings.ToLower(reRes.Error), "in progress") {
		t.Fatalf("expected re-entrancy guard error, got %+v", reRes)
	}
}
