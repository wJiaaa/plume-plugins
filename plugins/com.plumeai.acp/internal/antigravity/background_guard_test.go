// background_guard_test.go 验证两级后台/周期任务守卫（turn 与 transport 作用域）、
// 非命令工具防误报、启动器 completed 不提前释放、回放帧隔离与数值退出码释放逻辑。
package antigravity

import "testing"

func TestBackgroundTaskGuardNonCommandToolsNeverArm(t *testing.T) {
	g := NewBackgroundTaskGuard()
	for _, tc := range []BackgroundGuardEvent{
		{ToolCallID: "r1", RawToolName: "read_file", CanonicalToolName: "read", Kind: "read", OutputText: "Tool is running as a background task with task id: t-1"},
		{ToolCallID: "e1", RawToolName: "edit_file", CanonicalToolName: "edit", Kind: "edit", OutputText: "Task ID: t-2"},
		{ToolCallID: "m1", RawToolName: "call_mcp_tool", CanonicalToolName: "mcp__docs__read", Kind: "other", OutputText: "Tool is running as a background task"},
		{ToolCallID: "g1", RawToolName: "grep_search", CanonicalToolName: "grep", Kind: "search", OutputText: "task id: 999"},
	} {
		g.ObserveToolEvent("sess-1", tc)
	}
	if got := g.Scope("sess-1"); got != BackgroundGuardNone {
		t.Fatalf("non-command tools quoting background text must never arm guard, got %q", got)
	}
}

func TestBackgroundTaskGuardTurnScopeLifecycle(t *testing.T) {
	g := NewBackgroundTaskGuard()

	// 命令工具输出命中后台标记后建立 turn 保护。
	g.ObserveToolEvent("sess-1", BackgroundGuardEvent{
		ToolCallID:        "cmd-1",
		RawToolName:       "run_command",
		CanonicalToolName: "bash",
		Kind:              "execute",
		Status:            "in_progress",
		OutputText:        "Tool is running as a background task with task id: bg-42",
	})
	if got := g.Scope("sess-1"); got != BackgroundGuardTurn {
		t.Fatalf("expected turn scope, got %q", got)
	}

	// 启动器上报 completed（无数值 exit_code）绝不能提前释放 turn 保护。
	g.ObserveToolEvent("sess-1", BackgroundGuardEvent{
		ToolCallID:        "cmd-1",
		RawToolName:       "run_command",
		CanonicalToolName: "bash",
		Kind:              "execute",
		Status:            "completed",
	})
	if got := g.Scope("sess-1"); got != BackgroundGuardTurn {
		t.Fatalf("launcher completed must keep turn guard armed, got %q", got)
	}

	// 正常 end_turn 释放 turn 保护。
	g.OnCleanTurnEnd("sess-1")
	if got := g.Scope("sess-1"); got != BackgroundGuardNone {
		t.Fatalf("OnCleanTurnEnd should release turn scope, got %q", got)
	}

	// invoke_subagent 与一次性 schedule 同样建立 turn 保护；干净用户取消后在下一回合开始前释放。
	g.ObserveToolEvent("sess-1", BackgroundGuardEvent{
		ToolCallID:        "sub-1",
		RawToolName:       "invoke_subagent",
		CanonicalToolName: "invoke_subagent",
		Status:            "completed",
	})
	if got := g.Scope("sess-1"); got != BackgroundGuardTurn {
		t.Fatalf("invoke_subagent should arm turn guard, got %q", got)
	}
	g.MarkTurnClearOnNextStart("sess-1")
	if got := g.Scope("sess-1"); got != BackgroundGuardTurn {
		t.Fatalf("turn guard should remain until next turn starts, got %q", got)
	}
	g.OnTurnStart("sess-1")
	if got := g.Scope("sess-1"); got != BackgroundGuardNone {
		t.Fatalf("OnTurnStart after clean cancel should release turn guard, got %q", got)
	}

	// 启动器失败（failed/error）应立刻撤销保护。
	g.ObserveToolEvent("sess-1", BackgroundGuardEvent{
		ToolCallID:        "sched-1",
		RawToolName:       "schedule",
		CanonicalToolName: "schedule",
		Status:            "in_progress",
	})
	if got := g.Scope("sess-1"); got != BackgroundGuardTurn {
		t.Fatalf("one-shot schedule should arm turn guard, got %q", got)
	}
	g.ObserveToolEvent("sess-1", BackgroundGuardEvent{
		ToolCallID:        "sched-1",
		RawToolName:       "schedule",
		CanonicalToolName: "schedule",
		Status:            "failed",
	})
	if got := g.Scope("sess-1"); got != BackgroundGuardNone {
		t.Fatalf("failed launcher must revoke turn guard, got %q", got)
	}
}

func TestBackgroundTaskGuardTransportScopeAndReplayIsolation(t *testing.T) {
	g := NewBackgroundTaskGuard()

	// 历史回放帧绝不能建立任何保护。
	g.ObserveToolEvent("sess-1", BackgroundGuardEvent{
		ToolCallID:        "hist-daemon",
		RawToolName:       "run_command",
		CanonicalToolName: "bash",
		RawInput:          map[string]any{"IsDaemon": true},
		IsReplay:          true,
	})
	g.ObserveToolEvent("sess-1", BackgroundGuardEvent{
		ToolCallID:        "hist-cron",
		RawToolName:       "schedule",
		CanonicalToolName: "schedule",
		RawInput:          map[string]any{"CronExpression": "*/5 * * * *"},
		IsReplay:          true,
	})
	if got := g.Scope("sess-1"); got != BackgroundGuardNone {
		t.Fatalf("replay frames must never arm guard, got %q", got)
	}

	// IsDaemon=true 建立 transport 级保护，跨回合 end_turn 依然保持，直至收到显式数值 exit_code。
	g.ObserveToolEvent("sess-1", BackgroundGuardEvent{
		ToolCallID:        "daemon-1",
		RawToolName:       "run_command",
		CanonicalToolName: "bash",
		Status:            "completed",
		RawInput:          map[string]any{"IsDaemon": true},
	})
	g.OnCleanTurnEnd("sess-1")
	g.MarkTurnClearOnNextStart("sess-1")
	g.OnTurnStart("sess-1")
	if got := g.Scope("sess-1"); got != BackgroundGuardTransport {
		t.Fatalf("transport scope must survive turn end and next turn start, got %q", got)
	}

	g.ObserveToolEvent("sess-1", BackgroundGuardEvent{
		ToolCallID:         "daemon-1",
		RawToolName:        "run_command",
		CanonicalToolName:  "bash",
		Status:             "completed",
		HasNumericExitCode: true,
	})
	if got := g.Scope("sess-1"); got != BackgroundGuardNone {
		t.Fatalf("numeric exit_code must release transport daemon guard, got %q", got)
	}

	// 非空 CronExpression 建立 transport 级保护，直至连接关闭 ResetAll。
	g.ObserveToolEvent("sess-1", BackgroundGuardEvent{
		ToolCallID:        "cron-1",
		RawToolName:       "schedule",
		CanonicalToolName: "schedule",
		RawInput:          map[string]any{"CronExpression": "0 9 * * *"},
	})
	g.OnCleanTurnEnd("sess-1")
	if got := g.Scope("sess-1"); got != BackgroundGuardTransport {
		t.Fatalf("cron schedule must keep transport scope across turns, got %q", got)
	}
	g.ResetAll()
	if got := g.Scope("sess-1"); got != BackgroundGuardNone {
		t.Fatalf("ResetAll on transport close must clear transport scope, got %q", got)
	}
}
