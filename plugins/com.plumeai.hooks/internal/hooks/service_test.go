package hooks

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func mustRawJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal json: %v", err)
	}
	return raw
}

func waitCondition(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestServiceInterceptorsAndLifecycleEvents(t *testing.T) {
	dataDir := t.TempDir()
	wsOld := t.TempDir()
	wsNew := t.TempDir()

	var (
		mu         sync.Mutex
		seenEvents []Event
		seenReason []string
	)
	exec := &fakeExecutor{
		handler: func(_ context.Context, req ExecRequest) ExecResult {
			mu.Lock()
			seenEvents = append(seenEvents, req.Event)
			var stdinObj map[string]any
			_ = json.Unmarshal(req.Stdin, &stdinObj)
			if r, ok := stdinObj["reason"].(string); ok && r != "" {
				seenReason = append(seenReason, r)
			}
			mu.Unlock()

			switch req.Event {
			case EventSessionStart:
				return ExecResult{Stdout: []byte(`{"additionalContext":"session-boot"}`)}
			case EventUserPromptSubmit:
				return ExecResult{Stdout: []byte(`{"additionalContext":"prompt-ctx"}`)}
			case EventPreToolUse:
				return ExecResult{Stdout: []byte(`{"hookSpecificOutput":{"permissionDecision":"ask","permissionDecisionReason":"double check","updatedInput":{"command":"echo patched"}}}`)}
			case EventPermissionRequest:
				return ExecResult{Stdout: []byte(`{"hookSpecificOutput":{"permissionDecision":"deny","permissionDecisionReason":"forbidden"}}`)}
			case EventPostToolUse:
				return ExecResult{Stdout: []byte(`{"additionalContext":"post-note"}`)}
			case EventPostToolUseFailure:
				return ExecResult{Stdout: []byte(`{"additionalContext":"fail-note"}`)}
			case EventStop:
				return ExecResult{Stdout: []byte(`{"decision":"block","reason":"more work"}`)}
			default:
				return ExecResult{ExitCode: 0}
			}
		},
	}

	svc, err := NewService(ServiceOptions{
		DataDir:  dataDir,
		Executor: exec,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if err := svc.Store().SaveUserHooks(HookSet{
		Events: map[Event][]MatcherGroup{
			EventSessionStart:       {{Hooks: []HookDefinition{{Command: "start"}}}},
			EventUserPromptSubmit:   {{Hooks: []HookDefinition{{Command: "prompt"}}}},
			EventPreToolUse:         {{Matcher: "Bash", Hooks: []HookDefinition{{Command: "pre"}}}},
			EventPermissionRequest:  {{Matcher: "Bash", Hooks: []HookDefinition{{Command: "perm"}}}},
			EventPostToolUse:        {{Matcher: "Bash", Hooks: []HookDefinition{{Command: "post"}}}},
			EventPostToolUseFailure: {{Matcher: "Bash", Hooks: []HookDefinition{{Command: "postfail"}}}},
			EventStop:               {{Hooks: []HookDefinition{{Command: "stop"}}}},
			EventStopFailure:        {{Hooks: []HookDefinition{{Command: "stopfail"}}}},
			EventSessionEnd:         {{Hooks: []HookDefinition{{Command: "end"}}}},
		},
	}); err != nil {
		t.Fatalf("SaveUserHooks: %v", err)
	}

	h := plugintest.New(t, svc.Server(),
		plugintest.WithAllCapabilities(),
		plugintest.WithSessionID("s-main"),
		plugintest.WithSessions(
			pluginsdk.SessionSummary{ID: "s-main", Title: "Main", CWD: wsOld},
			pluginsdk.SessionSummary{ID: "s-resume", Title: "Resume", CWD: wsOld},
		),
	)

	// 1. prompt.submit（首次正常发送 -> SessionStart + UserPromptSubmit 合并 appendContext）。
	pr, err := h.Intercept(pluginapi.HookInterceptRequest{
		Hook:      pluginapi.InterceptPromptSubmit,
		Phase:     pluginapi.PhaseBefore,
		SessionID: "s-main",
		Payload:   mustRawJSON(t, map[string]any{"sessionId": "s-main", "turnId": "t1", "cwd": wsOld, "text": "hello"}),
	})
	if err != nil {
		t.Fatalf("prompt.submit: %v", err)
	}
	var prPatch struct {
		AppendContext string `json:"appendContext"`
	}
	_ = json.Unmarshal(pr.Patch, &prPatch)
	if prPatch.AppendContext != "session-boot\n\nprompt-ctx" {
		t.Fatalf("unexpected appendContext: %q", prPatch.AppendContext)
	}

	// 2. prompt.submit（Continue: true -> 仅补跑 SessionStart("resume")，绝不触发 UserPromptSubmit）。
	cr, err := h.Intercept(pluginapi.HookInterceptRequest{
		Hook:      pluginapi.InterceptPromptSubmit,
		Phase:     pluginapi.PhaseBefore,
		SessionID: "s-resume",
		Payload:   mustRawJSON(t, map[string]any{"sessionId": "s-resume", "turnId": "t2", "cwd": wsOld, "text": "ignored", "continue": true}),
	})
	if err != nil {
		t.Fatalf("prompt.submit continue: %v", err)
	}
	var crPatch struct {
		AppendContext string `json:"appendContext"`
	}
	_ = json.Unmarshal(cr.Patch, &crPatch)
	if crPatch.AppendContext != "session-boot" {
		t.Fatalf("continue must only run SessionStart(resume), got appendContext=%q", crPatch.AppendContext)
	}

	// 3. tool.execute before (ask + updatedInput merge) & unmatched tool returns empty {}.
	tr, err := h.Intercept(pluginapi.HookInterceptRequest{
		Hook:      pluginapi.InterceptToolExecute,
		Phase:     pluginapi.PhaseBefore,
		SessionID: "s-main",
		Payload: mustRawJSON(t, map[string]any{
			"sessionId": "s-main", "turnId": "t1", "callId": "c1", "tool": "bash",
			"input": map[string]any{"command": "echo hi", "timeout": 10}, "cwd": wsOld,
		}),
	})
	if err != nil || tr.Action != "ask" {
		t.Fatalf("tool.execute before want ask, got %+v (err=%v)", tr, err)
	}
	var trPatch struct {
		Input map[string]any `json:"input"`
	}
	_ = json.Unmarshal(tr.Patch, &trPatch)
	if trPatch.Input["command"] != "echo patched" || trPatch.Input["timeout"] != float64(10) {
		t.Fatalf("updatedInput merge broken: %+v", trPatch.Input)
	}

	unmatched, err := h.Intercept(pluginapi.HookInterceptRequest{
		Hook:      pluginapi.InterceptToolExecute,
		Phase:     pluginapi.PhaseBefore,
		SessionID: "s-main",
		Payload:   mustRawJSON(t, map[string]any{"sessionId": "s-main", "tool": "read_file", "cwd": wsOld}),
	})
	if err != nil || unmatched.Action != "" || unmatched.Block {
		t.Fatalf("unmatched tool must return empty response, got %+v (err=%v)", unmatched, err)
	}

	// 4. tool.approve prompt (PermissionRequest deny for Bash, empty for Read).
	ar, err := h.Intercept(pluginapi.HookInterceptRequest{
		Hook:      pluginapi.InterceptToolApprove,
		Phase:     pluginapi.PhasePrompt,
		SessionID: "s-main",
		Payload: mustRawJSON(t, map[string]any{
			"sessionId": "s-main", "callId": "c1", "cwd": wsOld,
			"request": map[string]any{"toolName": "bash", "subject": "echo hi"},
		}),
	})
	if err != nil || ar.Action != "deny" || !ar.Block {
		t.Fatalf("tool.approve prompt want deny, got %+v (err=%v)", ar, err)
	}
	arNone, err := h.Intercept(pluginapi.HookInterceptRequest{
		Hook:      pluginapi.InterceptToolApprove,
		Phase:     pluginapi.PhasePrompt,
		SessionID: "s-main",
		Payload: mustRawJSON(t, map[string]any{
			"sessionId": "s-main", "callId": "c2", "cwd": wsOld,
			"request": map[string]any{"toolName": "read_file"},
		}),
	})
	if err != nil || arNone.Action == "allow" {
		t.Fatalf("unmatched tool.approve prompt must never return allow, got %+v (err=%v)", arNone, err)
	}

	// 5. tool.execute after (PostToolUse & PostToolUseFailure).
	afOK, err := h.Intercept(pluginapi.HookInterceptRequest{
		Hook:      pluginapi.InterceptToolExecute,
		Phase:     pluginapi.PhaseAfter,
		SessionID: "s-main",
		Payload: mustRawJSON(t, map[string]any{
			"sessionId": "s-main", "turnId": "t1", "callId": "c1", "tool": "bash", "cwd": wsOld,
			"output": map[string]any{"content": "ok", "isError": false},
		}),
	})
	if err != nil || !json.Valid(afOK.Patch) || string(afOK.Patch) != `{"appendContent":"post-note"}` {
		t.Fatalf("PostToolUse patch mismatch: %+v (err=%v)", afOK, err)
	}
	afErr, err := h.Intercept(pluginapi.HookInterceptRequest{
		Hook:      pluginapi.InterceptToolExecute,
		Phase:     pluginapi.PhaseAfter,
		SessionID: "s-main",
		Payload: mustRawJSON(t, map[string]any{
			"sessionId": "s-main", "turnId": "t1", "callId": "c2", "tool": "bash", "cwd": wsOld,
			"output": map[string]any{"content": "boom", "isError": true},
		}),
	})
	if err != nil || string(afErr.Patch) != `{"appendContent":"fail-note"}` {
		t.Fatalf("PostToolUseFailure patch mismatch: %+v (err=%v)", afErr, err)
	}

	// 6. step.end (NaturalFinish=true -> continue; NaturalFinish=false -> noop).
	se, err := h.Intercept(pluginapi.HookInterceptRequest{
		Hook:      pluginapi.InterceptStepEnd,
		Phase:     pluginapi.PhaseAfter,
		SessionID: "s-main",
		Payload:   mustRawJSON(t, map[string]any{"sessionId": "s-main", "turnId": "t1", "cwd": wsOld, "naturalFinish": true, "continueCount": 0, "maxContinues": 8}),
	})
	if err != nil || se.Action != "continue" {
		t.Fatalf("step.end want continue, got %+v (err=%v)", se, err)
	}
	seNotNat, err := h.Intercept(pluginapi.HookInterceptRequest{
		Hook:      pluginapi.InterceptStepEnd,
		Phase:     pluginapi.PhaseAfter,
		SessionID: "s-main",
		Payload:   mustRawJSON(t, map[string]any{"sessionId": "s-main", "turnId": "t1", "cwd": wsOld, "naturalFinish": false}),
	})
	if err != nil || seNotNat.Action != "" {
		t.Fatalf("non-natural step.end must be ignored, got %+v (err=%v)", seNotNat, err)
	}

	// 7. turn.finished（hook.event）+ turn.recovered（host.callback）对同一 (sessionId, turnId) 的 StopFailure 幂等去重。
	if err := h.EmitHook(pluginapi.HookEvent{
		Name:      pluginapi.EventTurnFinished,
		EventID:   "ev-fin-crash",
		SessionID: "s-main",
		TurnID:    "t-crash",
		Outcome:   pluginapi.OutcomeFailed,
		Payload:   mustRawJSON(t, pluginapi.TurnFinishedPayload{StopReason: StopFailureError}),
	}); err != nil {
		t.Fatalf("turn.finished: %v", err)
	}
	waitCondition(t, 2*time.Second, "turn.finished StopFailure dispatched", func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, ev := range seenEvents {
			if ev == EventStopFailure {
				return true
			}
		}
		return false
	})
	if err := h.InvokeHostCallback(context.Background(), pluginapi.HostCallbackRequest{
		Name:      pluginapi.CallbackTurnRecovered,
		EventID:   "cb-rec-crash",
		SessionID: "s-main",
		TurnID:    "t-crash",
		Payload:   mustRawJSON(t, pluginapi.TurnRecoveredPayload{StopReason: StopFailureInterrupted, CWD: wsOld}),
	}); err != nil {
		t.Fatalf("turn.recovered: %v", err)
	}

	// 8. session.archived(archived=false，且 cwd 已剥离) 严禁触发 SessionEnd(archived) 或清理会话状态。
	if err := h.EmitHook(pluginapi.HookEvent{
		Name:      pluginapi.EventSessionArchived,
		EventID:   "ev-unarch-main",
		SessionID: "s-main",
		Payload:   mustRawJSON(t, pluginapi.SessionArchivedPayload{Archived: false, CWD: ""}),
	}); err != nil {
		t.Fatalf("session.archived(false): %v", err)
	}
	if err := h.EmitHook(pluginapi.HookEvent{
		Name:      pluginapi.EventSessionWorkspaceChanged,
		EventID:   "ev-ws-moved",
		SessionID: "s-main",
		Payload:   mustRawJSON(t, pluginapi.SessionWorkspaceChangedPayload{PreviousCWD: wsOld, CWD: wsNew}),
	}); err != nil {
		t.Fatalf("session.workspace_changed: %v", err)
	}
	waitCondition(t, 2*time.Second, "session.workspace_changed processed", func() bool {
		return !svc.Engine().IsSessionStarted("s-main") && svc.lookupSessionCWD("s-main") == wsNew
	})

	mu.Lock()
	for _, r := range seenReason {
		if r == SessionEndArchived {
			mu.Unlock()
			t.Fatalf("archived=false must not fire SessionEnd(archived), got reasons=%v", seenReason)
		}
	}
	mu.Unlock()

	// 8b. session.archived(archived=true) 才触发 SessionEnd(archived) 并清理独立归档会话。
	svc.rememberSessionCWD("s-arch-target", wsNew)
	if err := h.EmitHook(pluginapi.HookEvent{
		Name:      pluginapi.EventSessionArchived,
		EventID:   "ev-arch-true",
		SessionID: "s-arch-target",
		Payload:   mustRawJSON(t, pluginapi.SessionArchivedPayload{Archived: true}),
	}); err != nil {
		t.Fatalf("session.archived(true): %v", err)
	}
	waitCondition(t, 2*time.Second, "session.archived(true) fires SessionEnd(archived)", func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, r := range seenReason {
			if r == SessionEndArchived {
				return true
			}
		}
		return false
	})
	if gotCWD := svc.lookupSessionCWD("s-arch-target"); gotCWD != "" {
		t.Fatalf("archived=true must forget session CWD, got %q", gotCWD)
	}

	// 9. app.quitting（host.callback）-> 对已知会话派发 SessionEnd("quit")。
	if err := h.InvokeHostCallback(context.Background(), pluginapi.HostCallbackRequest{
		Name:    pluginapi.CallbackAppQuitting,
		EventID: "cb-quit-1",
	}); err != nil {
		t.Fatalf("app.quitting: %v", err)
	}

	mu.Lock()
	stopFailCount := 0
	for _, ev := range seenEvents {
		if ev == EventStopFailure {
			stopFailCount++
		}
	}
	reasons := append([]string(nil), seenReason...)
	mu.Unlock()
	if stopFailCount != 1 {
		t.Fatalf("expected StopFailure deduplicated to 1 run, got %d", stopFailCount)
	}
	hasMoved, hasQuit, hasArchived := false, false, false
	for _, r := range reasons {
		if r == SessionEndMoved {
			hasMoved = true
		}
		if r == SessionEndQuit {
			hasQuit = true
		}
		if r == SessionEndArchived {
			hasArchived = true
		}
	}
	if !hasMoved || !hasQuit || !hasArchived {
		t.Fatalf("expected SessionEnd reasons moved, archived & quit, got %v", reasons)
	}
}

func TestServiceUIActionsRPCSessionDefenseConcurrentFingerprintAndShutdown(t *testing.T) {
	dataDir := t.TempDir()
	ws := t.TempDir()
	writeProjectConfigRaw(t, ws, `{
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash",
        "hooks": [
          { "type": "command", "name": "guard-1", "command": "echo check-1", "timeoutSeconds": 120 }
        ]
      }
    ]
  }
}`)

	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	clock := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}

	var outboundAfterShutdown atomic.Int32
	var shutdownStarted atomic.Bool

	svc, err := NewService(ServiceOptions{
		DataDir:  dataDir,
		Executor: &fakeExecutor{},
		Clock:    clock,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	h := plugintest.New(t, svc.Server(),
		plugintest.WithAllCapabilities(),
		plugintest.WithSessionID("s-split-2"),
		plugintest.WithSessions(
			pluginsdk.SessionSummary{ID: "s-split-1", Title: "Pane 1", CWD: ws},
			pluginsdk.SessionSummary{ID: "s-split-2", Title: "Pane 2", CWD: ws},
		),
		plugintest.WithCapabilityHandler(pluginapi.CapUIPublish, func(_ context.Context, _ pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			if shutdownStarted.Load() {
				outboundAfterShutdown.Add(1)
			}
			return pluginapi.CapabilityResult{}, nil
		}),
	)

	// 1. 验证 handleUIMount 仅将 TSX 槽位记录到 mountedSurfaces，不记录声明式槽位。
	for _, mreq := range []pluginapi.UIMountRequest{
		{SurfaceID: "surf-settings", SlotID: slotIDSettings, Kind: pluginapi.UISlotSettings, MountSeq: 1},
		{SurfaceID: "session:s-split-1:" + slotIDPendingBanner, SlotID: slotIDPendingBanner, Kind: pluginapi.UISlotComposerAbove, SessionID: "s-split-1", MountSeq: 1},
		{SurfaceID: "session:s-split-1:" + slotIDReplyAction, SlotID: slotIDReplyAction, Kind: pluginapi.UISlotReplyAction, SessionID: "s-split-1", MountSeq: 1},
	} {
		if err := h.MountUI(mreq); err != nil {
			t.Fatalf("MountUI(%s): %v", mreq.SlotID, err)
		}
	}
	svc.mu.Lock()
	mountedCount := len(svc.mountedSurfaces)
	_, hasSettings := svc.mountedSurfaces["surf-settings"]
	svc.mu.Unlock()
	if mountedCount != 1 || !hasSettings {
		t.Fatalf("mountedSurfaces must only track TSX slots, got %d (hasSettings=%v)", mountedCount, hasSettings)
	}

	// 2. 点击待审横幅 -> openModal("hooks-pending-modal") 带真实 sessionId；即便后续 RPC 传入被污染的槽位名也能准确回退到 s-split-1。
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: "session:s-split-1:" + slotIDPendingBanner,
		SlotID:    slotIDPendingBanner,
		ActionID:  actionReviewPending,
		Payload: mustRawJSON(t, uischema.ActionEvent{
			DocumentID:   slotIDPendingBanner,
			Slot:         uischema.SlotComposerAbove,
			Revision:     1,
			ActionID:     actionReviewPending,
			GestureToken: "tok-1",
		}),
	}); err != nil {
		t.Fatalf("TriggerUIAction banner: %v", err)
	}
	actions := h.HostActions()
	if len(actions) == 0 || actions[len(actions)-1].Kind != uischema.HostActionOpenModal || actions[len(actions)-1].Target != slotIDPendingModal {
		t.Fatalf("expected openModal(%s), got %+v", slotIDPendingModal, actions)
	}
	if gotSID, _ := actions[len(actions)-1].Payload["sessionId"].(string); gotSID != "s-split-1" {
		t.Fatalf("openModal payload must carry sessionId=s-split-1, got %#v", actions[len(actions)-1].Payload)
	}

	pendResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "surf-pending",
		Method:    rpcHooksPending,
		// 故意传入宿主旧路径污染值 "hooks-pending-modal"，验证防御兜底解析到 s-split-1。
		Args: mustRawJSON(t, map[string]any{"sessionId": slotIDPendingModal}),
	})
	if err != nil {
		t.Fatalf("hooks.pending: %v", err)
	}
	var pendBody struct {
		SessionID    string         `json:"sessionId"`
		WorkspaceDir string         `json:"workspaceDir"`
		Pending      []ResolvedHook `json:"pending"`
	}
	if err := json.Unmarshal(pendResp.Result, &pendBody); err != nil {
		t.Fatalf("unmarshal pending: %v", err)
	}
	if pendBody.SessionID != "s-split-1" || len(pendBody.Pending) != 1 || pendBody.Pending[0].Definition.EffectiveTimeoutSeconds() != 120 {
		t.Fatalf("unexpected hooks.pending response: %+v", pendBody)
	}

	// 3. 验证 hooks.runs 在分屏 + 污染 sessionId 下仍准确拉取触发来源会话 s-split-1 的记录。
	svc.Engine().Records().Append(RunRecord{Timestamp: 100, SessionID: "s-split-1", Event: EventPreToolUse, Scope: ScopeProject, Command: "echo s1", Status: RunStatusOK})
	svc.Engine().Records().Append(RunRecord{Timestamp: 200, SessionID: "s-split-2", Event: EventPreToolUse, Scope: ScopeProject, Command: "echo s2", Status: RunStatusOK})

	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: "session:s-split-1:" + slotIDReplyAction,
		SlotID:    slotIDReplyAction,
		ActionID:  slotIDReplyAction,
		Payload: mustRawJSON(t, uischema.ActionEvent{
			DocumentID:   slotIDReplyAction,
			Slot:         uischema.SlotReplyAction,
			Revision:     1,
			ActionID:     slotIDReplyAction,
			GestureToken: "tok-2",
		}),
	}); err != nil {
		t.Fatalf("TriggerUIAction reply_action: %v", err)
	}
	runsResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "surf-runs",
		Method:    rpcHooksRuns,
		Args:      mustRawJSON(t, map[string]any{"sessionId": slotIDRunsModal}),
	})
	if err != nil {
		t.Fatalf("hooks.runs: %v", err)
	}
	var page RecordPage
	_ = json.Unmarshal(runsResp.Result, &page)
	if page.SessionID != "s-split-1" || len(page.Items) != 1 || page.Items[0].Command != "echo s1" {
		t.Fatalf("hooks.runs must resolve s-split-1 via lastModalSession defense, got %+v", page)
	}

	// 4. 验证 hooks.openSettings 写入 focusWorkspace + 30s TTL 生效与过期。
	if _, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "surf-pending",
		Method:    rpcHooksOpenSettings,
		Args:      mustRawJSON(t, map[string]any{"workspaceDir": ws, "gestureToken": "tok-3"}),
	}); err != nil {
		t.Fatalf("hooks.openSettings: %v", err)
	}
	listResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "surf-settings",
		Method:    rpcHooksList,
		Args:      mustRawJSON(t, map[string]any{"scope": "user", "consumeFocus": true}),
	})
	if err != nil {
		t.Fatalf("hooks.list consumeFocus: %v", err)
	}
	var listBody listResponse
	_ = json.Unmarshal(listResp.Result, &listBody)
	if listBody.Scope != ScopeProject || listBody.WorkspaceDir != ws {
		t.Fatalf("consumeFocus within 30s TTL should select project ws, got scope=%q ws=%q", listBody.Scope, listBody.WorkspaceDir)
	}

	// 超过 30s TTL 后不再强制切换作用域。
	if _, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "surf-pending",
		Method:    rpcHooksOpenSettings,
		Args:      mustRawJSON(t, map[string]any{"workspaceDir": ws, "gestureToken": "tok-4"}),
	}); err != nil {
		t.Fatalf("hooks.openSettings 2: %v", err)
	}
	nowMu.Lock()
	now = now.Add(31 * time.Second)
	nowMu.Unlock()
	listExpired, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "surf-settings",
		Method:    rpcHooksList,
		Args:      mustRawJSON(t, map[string]any{"scope": "user", "consumeFocus": true}),
	})
	if err != nil {
		t.Fatalf("hooks.list expired: %v", err)
	}
	var expiredBody listResponse
	_ = json.Unmarshal(listExpired.Result, &expiredBody)
	if expiredBody.Scope != ScopeUser {
		t.Fatalf("expired focusWorkspace (>30s) must not override user scope, got %q", expiredBody.Scope)
	}

	// 5. 并发修改 .plume/config.json 后，携带旧 origFingerprint 的保存/切换/删除必须被拒绝。
	staleFP := pendBody.Pending[0].Fingerprint
	if err := os.WriteFile(filepath.Join(ws, ".plume", "config.json"), []byte(`{
  "hooks": {
    "PreToolUse": [
      { "matcher": "Bash", "hooks": [{ "type": "command", "command": "echo externally-modified" }] }
    ]
  }
}`), 0o644); err != nil {
		t.Fatalf("external edit: %v", err)
	}
	if _, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "surf-settings",
		Method:    rpcHooksToggle,
		Args: mustRawJSON(t, map[string]any{
			"scope": "project", "workspaceDir": ws, "event": EventPreToolUse,
			"groupIndex": 0, "hookIndex": 0, "origFingerprint": staleFP, "enabled": false,
		}),
	}); err == nil {
		t.Fatalf("stale origFingerprint toggle must fail with external modification error")
	}
	if _, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "surf-settings",
		Method:    rpcHooksDelete,
		Args: mustRawJSON(t, map[string]any{
			"scope": "project", "workspaceDir": ws, "event": EventPreToolUse,
			"groupIndex": 0, "hookIndex": 0, "origFingerprint": staleFP,
		}),
	}); err == nil {
		t.Fatalf("stale origFingerprint delete must fail with external modification error")
	}

	// 6. 验证 OnShutdown 期间零出站 Host RPC。
	shutdownStarted.Store(true)
	h.Close()
	svc.onSessionRecordAdded("s-split-1")
	time.Sleep(50 * time.Millisecond)
	if got := outboundAfterShutdown.Load(); got != 0 {
		t.Fatalf("OnShutdown must emit ZERO outbound host RPCs, got %d", got)
	}
}

func TestClearBannerAndReplyActionDocumentsPassUISchemaValidation(t *testing.T) {
	dataDir := t.TempDir()
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, ".plume"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".plume", "config.json"), []byte(`{
  "hooks": {
    "SessionStart": [{ "hooks": [{ "type": "command", "command": "echo hi" }] }]
  }
}`), 0o644); err != nil {
		t.Fatal(err)
	}

	svc, err := NewService(ServiceOptions{DataDir: dataDir, Executor: &fakeExecutor{}})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	h := plugintest.New(t, svc.Server(),
		plugintest.WithCapabilities(pluginapi.CapSessionsRead, pluginapi.CapUIPublish, pluginapi.CapUIHostAction),
		plugintest.WithSessions(pluginsdk.SessionSummary{ID: "s-clear", Title: "Clear", CWD: ws}),
	)

	// 触发待审横幅发布 -> 批准后应发布合法且 Disabled=true 的隐藏文档。
	if err := h.EmitHook(pluginapi.HookEvent{
		Name:      pluginapi.EventSessionOpened,
		EventID:   "ev-open-clear",
		SessionID: "s-clear",
		Payload:   mustRawJSON(t, map[string]any{"cwd": ws}),
	}); err != nil {
		t.Fatalf("EmitHook session.opened: %v", err)
	}
	insp, _ := svc.store.InspectWorkspace(ws)
	if len(insp.Pending) != 1 {
		t.Fatalf("expected 1 pending hook, got %d", len(insp.Pending))
	}
	if _, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "surf-settings",
		Method:    rpcHooksTrust,
		Args: mustRawJSON(t, map[string]any{
			"workspaceDir": ws,
			"fingerprint":  insp.Pending[0].Fingerprint,
			"action":       "approve",
		}),
	}); err != nil {
		t.Fatalf("hooks.trust approve: %v", err)
	}

	// 记录一条运行记录后截断清空 -> 应发布合法且 Disabled=true 的 reply_action 隐藏文档。
	svc.engine.Records().Append(RunRecord{
		ID: "r-clear", Event: EventPreToolUse, SessionID: "s-clear", Timestamp: 1000, Status: RunStatusOK,
	})
	svc.publishReplyAction(context.Background(), svc.currentHost(), "s-clear")
	var afterEnabledIdx int
	waitCondition(t, 2*time.Second, "enabled reply_action publish before truncate", func() bool {
		pubs := h.PublishedUIs()
		for i := len(pubs) - 1; i >= 0; i-- {
			if pubs[i].SurfaceID != "session:s-clear:"+slotIDReplyAction {
				continue
			}
			doc, err := uischema.DecodeDocument(pubs[i].Document)
			if err != nil {
				t.Fatalf("published UI doc for %s invalid: %v", pubs[i].SurfaceID, err)
			}
			if !doc.Disabled {
				afterEnabledIdx = i + 1
				return true
			}
		}
		return false
	})
	if err := h.EmitHook(pluginapi.HookEvent{
		Name:      pluginapi.EventSessionTruncated,
		EventID:   "ev-trunc-clear",
		SessionID: "s-clear",
		Payload:   mustRawJSON(t, pluginapi.SessionTruncatedPayload{CutoffMs: 0}),
	}); err != nil {
		t.Fatalf("EmitHook session.truncated: %v", err)
	}

	waitCondition(t, 2*time.Second, "valid Disabled=true publishes for pending banner and reply_action after truncate", func() bool {
		pubs := h.PublishedUIs()
		var sawBannerDisabled, sawReplyDisabled bool
		for i, pub := range pubs {
			doc, err := uischema.DecodeDocument(pub.Document)
			if err != nil {
				t.Fatalf("published UI doc for %s invalid: %v", pub.SurfaceID, err)
			}
			if pub.SurfaceID == "session:s-clear:"+slotIDPendingBanner && doc.Disabled && len(doc.Nodes) == 0 {
				sawBannerDisabled = true
			}
			if i >= afterEnabledIdx && pub.SurfaceID == "session:s-clear:"+slotIDReplyAction && doc.Disabled && len(doc.Nodes) == 0 {
				sawReplyDisabled = true
			}
		}
		return sawBannerDisabled && sawReplyDisabled
	})
}

func TestHooksListUsesProjectsListCapability(t *testing.T) {
	wsA := t.TempDir()
	wsB := t.TempDir()
	svc, err := NewService(ServiceOptions{DataDir: t.TempDir(), Executor: &fakeExecutor{}})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	var projectsListCalls atomic.Int32
	h := plugintest.New(t, svc.Server(),
		plugintest.WithCapabilities(pluginapi.CapProjectsList, pluginapi.CapSessionsRead, pluginapi.CapUIPublish, pluginapi.CapUIHostAction),
		plugintest.WithCapabilityHandler(pluginapi.CapProjectsList, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			if req.Action != "list" && req.Action != "" {
				return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "unexpected projects.list action")
			}
			projectsListCalls.Add(1)
			raw, _ := json.Marshal(pluginapi.ProjectsListResponse{
				Projects: []pluginapi.ProjectInfo{
					{ID: "p-a", Name: "Alpha", Path: wsA},
					{ID: "p-b", Name: "Beta", Path: wsB},
				},
				Total: 2,
			})
			return pluginapi.CapabilityResult{Data: raw}, nil
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsRead, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			if req.Action == "projects" {
				t.Errorf("retired sessions.read action %q must not be called", req.Action)
				return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "unknown sessions.read action projects")
			}
			return pluginapi.CapabilityResult{Data: json.RawMessage(`{}`)}, nil
		}),
	)

	resp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "hooks-settings",
		Method:    rpcHooksList,
		Args:      json.RawMessage(`{"scope":"project"}`),
	})
	if err != nil {
		t.Fatalf("hooks.list: %v", err)
	}
	var out struct {
		Projects []ProjectChoice `json:"projects"`
	}
	if err := json.Unmarshal(resp.Result, &out); err != nil {
		t.Fatalf("unmarshal hooks.list: %v", err)
	}
	if projectsListCalls.Load() == 0 || len(out.Projects) != 2 || out.Projects[0].RootPath != wsA {
		t.Fatalf("expected projects from projects.list (calls=%d), got %+v", projectsListCalls.Load(), out.Projects)
	}
}
