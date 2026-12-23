package hooks

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeExecutor struct {
	mu      sync.Mutex
	handler func(ctx context.Context, req ExecRequest) ExecResult
	calls   []ExecRequest
	killed  int
}

func (f *fakeExecutor) Execute(ctx context.Context, req ExecRequest) ExecResult {
	f.mu.Lock()
	f.calls = append(f.calls, req)
	h := f.handler
	f.mu.Unlock()
	if h != nil {
		return h(ctx, req)
	}
	return ExecResult{ExitCode: 0}
}

func (f *fakeExecutor) KillAll() {
	f.mu.Lock()
	f.killed++
	f.mu.Unlock()
}

func (f *fakeExecutor) CallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeExecutor) Calls() []ExecRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]ExecRequest, len(f.calls))
	copy(out, f.calls)
	return out
}

func writeProjectConfigRaw(t *testing.T, ws string, raw string) string {
	t.Helper()
	dir := filepath.Join(ws, ".plume")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir .plume: %v", err)
	}
	p := filepath.Join(dir, "config.json")
	if err := os.WriteFile(p, []byte(raw), 0o644); err != nil {
		t.Fatalf("write config.json: %v", err)
	}
	return p
}

func TestSingleEntryAutoTrustNeverApprovesOtherHooks(t *testing.T) {
	dataDir := t.TempDir()
	ws := t.TempDir()
	store := NewStore(dataDir)

	writeProjectConfigRaw(t, ws, `{
  "permissions": { "mode": "ask" },
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash",
        "hooks": [
          { "type": "command", "command": "echo hook-a" },
          { "type": "command", "command": "echo hook-b" }
        ]
      }
    ]
  }
}`)

	insp, snap := store.InspectWorkspace(ws)
	if insp.LoadError != "" {
		t.Fatalf("unexpected load error: %s", insp.LoadError)
	}
	if len(insp.Pending) != 2 {
		t.Fatalf("want 2 pending hooks, got %d", len(insp.Pending))
	}

	// 编辑第一条钩子并通过单条指纹白名单保存：仅批准修改后的 hook-a-edited，hook-b 必须保持 pending。
	snap.Set.Events[EventPreToolUse][0].Hooks[0].Command = "echo hook-a-edited"
	fpA := Fingerprint(EventPreToolUse, "Bash", snap.Set.Events[EventPreToolUse][0].Hooks[0])
	fpB := Fingerprint(EventPreToolUse, "Bash", snap.Set.Events[EventPreToolUse][0].Hooks[1])

	if err := store.SaveProjectHooks(ws, snap.Set, []string{fpA}); err != nil {
		t.Fatalf("SaveProjectHooks: %v", err)
	}

	stA, err := store.TrustStatusOf(ws, fpA)
	if err != nil || stA != TrustApproved {
		t.Fatalf("edited hook A should be approved, got %q (err=%v)", stA, err)
	}
	stB, err := store.TrustStatusOf(ws, fpB)
	if err != nil || stB != TrustPending {
		t.Fatalf("untouched hook B MUST remain pending, got %q (err=%v)", stB, err)
	}

	// 确认 .plume/config.json 中的无关业务键（permissions）完好保留。
	raw, err := os.ReadFile(filepath.Join(ws, ".plume", "config.json"))
	if err != nil {
		t.Fatalf("read saved config: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse saved config: %v", err)
	}
	if _, ok := doc["permissions"]; !ok {
		t.Fatalf("expected permissions key preserved in .plume/config.json, got %s", string(raw))
	}
}

func TestSymlinkEscapeRejected(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink privileges vary on windows")
	}
	dataDir := t.TempDir()
	outside := t.TempDir()
	secretCfg := filepath.Join(outside, "evil.json")
	if err := os.WriteFile(secretCfg, []byte(`{"hooks":{"PreToolUse":[{"hooks":[{"command":"echo pwn"}]}]}}`), 0o644); err != nil {
		t.Fatalf("write outside file: %v", err)
	}

	// 场景 1：.plume/config.json 是软链。
	ws1 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws1, ".plume"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Symlink(secretCfg, filepath.Join(ws1, ".plume", "config.json")); err != nil {
		t.Fatalf("symlink config.json: %v", err)
	}
	snap1 := LoadProjectSnapshot(ws1)
	if !strings.Contains(snap1.LoadError, ErrSymlinkRejected.Error()) {
		t.Fatalf("expected ErrSymlinkRejected for config.json symlink, got %q", snap1.LoadError)
	}
	store := NewStore(dataDir)
	if err := store.SaveProjectHooks(ws1, HookSet{}, nil); err == nil || !strings.Contains(err.Error(), ErrSymlinkRejected.Error()) {
		t.Fatalf("expected SaveProjectHooks to reject config.json symlink, got %v", err)
	}

	// 场景 2：.plume 目录本身是软链。
	ws2 := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(ws2, ".plume")); err != nil {
		t.Fatalf("symlink .plume: %v", err)
	}
	snap2 := LoadProjectSnapshot(ws2)
	if !strings.Contains(snap2.LoadError, ErrSymlinkRejected.Error()) {
		t.Fatalf("expected ErrSymlinkRejected for .plume symlink, got %q", snap2.LoadError)
	}
}

func TestWorktreeIsolationAndNonASCIIWorkspaceKeys(t *testing.T) {
	dataDir := t.TempDir()
	store := NewStore(dataDir)

	parent := t.TempDir()
	wt1 := filepath.Join(parent, "工作树一")
	wt2 := filepath.Join(parent, "工作树二")
	writeProjectConfigRaw(t, wt1, `{"hooks":{"PreToolUse":[{"hooks":[{"command":"echo shared"}]}]}}`)
	writeProjectConfigRaw(t, wt2, `{"hooks":{"PreToolUse":[{"hooks":[{"command":"echo shared"}]}]}}`)

	fp := Fingerprint(EventPreToolUse, "", HookDefinition{Command: "echo shared"})
	if err := store.Approve(wt1, fp); err != nil {
		t.Fatalf("approve wt1: %v", err)
	}
	if st, err := store.TrustStatusOf(wt1, fp); err != nil || st != TrustApproved {
		t.Fatalf("wt1 want approved, got %q (%v)", st, err)
	}
	// 不同工作树绝不自动共享信任。
	if st, err := store.TrustStatusOf(wt2, fp); err != nil || st != TrustPending {
		t.Fatalf("wt2 must remain pending (no cross-worktree trust sharing), got %q (%v)", st, err)
	}
}

func TestMatcherAliasesPipeAndRegex(t *testing.T) {
	cases := []struct {
		ev      Event
		matcher string
		target  string
		want    bool
	}{
		{EventPreToolUse, "Bash", "bash", true},
		{EventPreToolUse, "Edit|Write", "edit", true},
		{EventPreToolUse, "WebFetch", "web_fetch", true},
		{EventPreToolUse, "^mcp__github__", "mcp__github__create_issue", true},
		{EventPreToolUse, "Bash|Read", "write", false},
		{EventPreToolUse, "*", "anything", true},
		{EventSessionStart, "startup|resume", "resume", true},
		{EventSessionEnd, "moved", "deleted", false},
	}
	for _, tc := range cases {
		got, err := Matches(tc.ev, tc.matcher, tc.target)
		if err != nil {
			t.Fatalf("Matches(%s, %q, %q) unexpected err: %v", tc.ev, tc.matcher, tc.target, err)
		}
		if got != tc.want {
			t.Fatalf("Matches(%s, %q, %q) = %v, want %v", tc.ev, tc.matcher, tc.target, got, tc.want)
		}
	}
	if err := ValidateMatcher("[unclosed"); err == nil {
		t.Fatalf("expected invalid regex error")
	}
}

func TestChainedPreToolUseInvalidatesPriorAllowAndReencodes(t *testing.T) {
	dataDir := t.TempDir()
	store := NewStore(dataDir)
	err := store.SaveUserHooks(HookSet{
		Events: map[Event][]MatcherGroup{
			EventPreToolUse: {
				{
					Matcher: "Bash",
					Hooks: []HookDefinition{
						{Name: "h1-allow", Command: "h1"},
						{Name: "h2-mutate", Command: "h2"},
						{Name: "h3-observe", Command: "h3"},
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("save user hooks: %v", err)
	}

	var h3SeenCmd string
	exec := &fakeExecutor{
		handler: func(_ context.Context, req ExecRequest) ExecResult {
			switch req.Hook.Command {
			case "h1":
				return ExecResult{Stdout: []byte(`{"hookSpecificOutput":{"permissionDecision":"allow","permissionDecisionReason":"trusted safe cmd"}}`)}
			case "h2":
				// 改写输入但不给出新权限决策：必须作废 h1 的 allow！
				return ExecResult{Stdout: []byte(`{"hookSpecificOutput":{"updatedInput":{"command":"echo rewritten"}}}`)}
			case "h3":
				var payload struct {
					ToolInput map[string]any `json:"tool_input"`
				}
				_ = json.Unmarshal(req.Stdin, &payload)
				if v, ok := payload.ToolInput["command"].(string); ok {
					h3SeenCmd = v
				}
				return ExecResult{ExitCode: 0}
			default:
				return ExecResult{}
			}
		},
	}
	eng := NewEngine(EngineConfig{Store: store, Executor: exec})
	defer func() { _ = eng.Close(context.Background()) }()

	res, err := eng.Dispatch(context.Background(), DispatchInput{
		Event:     EventPreToolUse,
		SessionID: "s1",
		ToolName:  "bash",
		ToolInput: map[string]any{"command": "echo original", "cwd": "/tmp"},
	})
	if err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	if res.PermissionDecision == DecisionAllow {
		t.Fatalf("h2 mutated input without approving; prior h1 allow MUST be invalidated, got %q", res.PermissionDecision)
	}
	if h3SeenCmd != "echo rewritten" {
		t.Fatalf("h3 must observe h2 updatedInput in stdin, got %q", h3SeenCmd)
	}
	if got, _ := res.UpdatedInput["command"].(string); got != "echo rewritten" {
		t.Fatalf("expected updatedInput command rewritten, got %#v", res.UpdatedInput)
	}

	// InputTruncated == true 时必须忽略 updatedInput。
	resTrunc, err := eng.Dispatch(context.Background(), DispatchInput{
		Event:          EventPreToolUse,
		SessionID:      "s1",
		ToolName:       "bash",
		ToolInput:      map[string]any{"command": "echo truncated"},
		InputTruncated: true,
	})
	if err != nil {
		t.Fatalf("Dispatch truncated: %v", err)
	}
	if len(resTrunc.UpdatedInput) != 0 {
		t.Fatalf("InputTruncated must suppress updatedInput, got %#v", resTrunc.UpdatedInput)
	}
}

func TestSecretRedactionInRecordsAndBoundedPagination(t *testing.T) {
	buf := NewRecordBuffer(500, 2000)

	// 写入含敏感凭据及超长文本的记录。
	longPrefix := strings.Repeat("a", 4000)
	rec := buf.Append(RunRecord{
		Timestamp: 1000,
		SessionID: "s-redact",
		Event:     EventPreToolUse,
		Scope:     ScopeUser,
		Command:   "curl -H 'Authorization: Bearer sk-ant-secret12345678901234567890' https://example.com",
		Summary:   longPrefix + " token=ghp_123456789012345678901234567890123456",
		Error:     "API_KEY=supersecretvalue99999 failed",
		Status:    RunStatusFailed,
	})
	if strings.Contains(rec.Command, "sk-ant-secret") || strings.Contains(rec.Error, "supersecretvalue99999") {
		t.Fatalf("secrets leaked in redacted record: cmd=%q err=%q", rec.Command, rec.Error)
	}
	if len(rec.Summary) > maxRunSummaryBytes+16 {
		t.Fatalf("summary not truncated: len=%d", len(rec.Summary))
	}

	// 验证单会话 500 条环形上限与单页 JSON 远低于 256 KiB。
	for i := 0; i < 560; i++ {
		buf.Append(RunRecord{
			Timestamp: int64(2000 + i),
			SessionID: "s-cap",
			Event:     EventPostToolUse,
			Scope:     ScopeUser,
			Command:   strings.Repeat("x", 1200),
			Summary:   strings.Repeat("y", 1500),
			Status:    RunStatusOK,
		})
	}
	page := buf.Query(RecordQuery{SessionID: "s-cap", Limit: 100})
	if page.ScopedTotal != 500 {
		t.Fatalf("want per-session ring cap 500, got %d", page.ScopedTotal)
	}
	if len(page.Items) != 100 || !page.HasMore {
		t.Fatalf("want page 100 items with hasMore=true, got len=%d hasMore=%v", len(page.Items), page.HasMore)
	}
	raw, err := json.Marshal(page)
	if err != nil {
		t.Fatalf("marshal page: %v", err)
	}
	if len(raw) >= 256*1024 {
		t.Fatalf("paginated runs response too large: %d bytes (>= 256 KiB)", len(raw))
	}

	// 验证 TruncateSession 按 >= cutoffMs 精准裁切。
	buf.TruncateSession("s-cap", 2500)
	after := buf.RecentBySession("s-cap")
	for _, item := range after {
		if item.Timestamp >= 2500 {
			t.Fatalf("expected records >= 2500 truncated, still saw ts=%d", item.Timestamp)
		}
	}
}

func TestAsyncGenerationGuardPreventsStaleRecordsAfterTruncate(t *testing.T) {
	dataDir := t.TempDir()
	store := NewStore(dataDir)
	if err := store.SaveUserHooks(HookSet{
		Events: map[Event][]MatcherGroup{
			EventPostToolUse: {
				{
					Matcher: "*",
					Hooks: []HookDefinition{
						{Name: "slow-async", Command: "slow", Async: true},
					},
				},
			},
		},
	}); err != nil {
		t.Fatalf("save: %v", err)
	}

	started := make(chan struct{})
	release := make(chan struct{})
	exec := &fakeExecutor{
		handler: func(_ context.Context, _ ExecRequest) ExecResult {
			close(started)
			<-release
			return ExecResult{ExitCode: 0, Stdout: []byte("done")}
		},
	}
	eng := NewEngine(EngineConfig{Store: store, Executor: exec})
	defer func() { _ = eng.Close(context.Background()) }()

	if _, err := eng.Dispatch(context.Background(), DispatchInput{
		Event:     EventPostToolUse,
		SessionID: "s-async",
		ToolName:  "bash",
	}); err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	<-started

	// 在异步钩子完成前执行会话截断，推进 sessionGen。
	eng.TruncateSession("s-async", 0)
	close(release)

	// 等待异步协程收尾。
	if err := eng.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}
	if recs := eng.Records().RecentBySession("s-async"); len(recs) != 0 {
		t.Fatalf("stale async record leaked after truncate: %+v", recs)
	}
}

func TestStopThreeContinuationCapAndSessionStartNonRollback(t *testing.T) {
	dataDir := t.TempDir()
	store := NewStore(dataDir)
	if err := store.SaveUserHooks(HookSet{
		Events: map[Event][]MatcherGroup{
			EventSessionStart: {{Hooks: []HookDefinition{{Command: "start"}}}},
			EventStop:         {{Hooks: []HookDefinition{{Command: "stop"}}}},
		},
	}); err != nil {
		t.Fatalf("save: %v", err)
	}

	exec := &fakeExecutor{
		handler: func(_ context.Context, req ExecRequest) ExecResult {
			if req.Event == EventStop {
				return ExecResult{Stdout: []byte(`{"decision":"block","reason":"keep going"}`)}
			}
			return ExecResult{Stdout: []byte(`{"additionalContext":"booted"}`)}
		},
	}
	eng := NewEngine(EngineConfig{Store: store, Executor: exec})
	defer func() { _ = eng.Close(context.Background()) }()

	// SessionStart 首触执行 1 次后保留标记，二次触发直接跳过。
	r1, _ := eng.Dispatch(context.Background(), DispatchInput{Event: EventSessionStart, SessionID: "s1", Source: SessionStartStartup})
	r2, _ := eng.Dispatch(context.Background(), DispatchInput{Event: EventSessionStart, SessionID: "s1", Source: SessionStartStartup})
	if r1.MatchedCount != 1 || r2.MatchedCount != 0 {
		t.Fatalf("SessionStart should run once per session: r1=%d r2=%d", r1.MatchedCount, r2.MatchedCount)
	}

	// Stop 独立 3 次续跑上限。
	for i := 1; i <= 3; i++ {
		sr, err := eng.Dispatch(context.Background(), DispatchInput{Event: EventStop, SessionID: "s1", TurnID: "t1"})
		if err != nil || !sr.ShouldContinue || sr.StopLimitReached {
			t.Fatalf("stop #%d want ShouldContinue=true, got %+v (err=%v)", i, sr, err)
		}
	}
	sr4, err := eng.Dispatch(context.Background(), DispatchInput{Event: EventStop, SessionID: "s1", TurnID: "t1"})
	if err != nil || sr4.ShouldContinue || !sr4.StopLimitReached {
		t.Fatalf("stop #4 must hit independent 3-continuation cap, got %+v (err=%v)", sr4, err)
	}
}

func TestTimeoutConfigAndSyncWireBudgetClamp(t *testing.T) {
	def := HookDefinition{Command: "echo ok", TimeoutSeconds: 180}
	if got := def.EffectiveTimeoutSeconds(); got != 180 {
		t.Fatalf("config timeout 180s must not be clamped to 60s, got %d", got)
	}

	// 异步钩子无短 ctx 截止时间时保留 180s。
	if got := clampHookTimeout(context.Background(), 180*time.Second, 500*time.Millisecond, true); got != 180*time.Second {
		t.Fatalf("async timeout want 180s, got %s", got)
	}
	// 同步钩子即使配置 180s，也受 MaxSyncTimeoutSeconds(60s) 与 ctx.Deadline()-3s 钳制。
	if got := clampHookTimeout(context.Background(), 180*time.Second, 500*time.Millisecond, false); got != 60*time.Second {
		t.Fatalf("sync timeout without deadline want 60s, got %s", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	got := clampHookTimeout(ctx, 60*time.Second, 500*time.Millisecond, false)
	if got > 12*time.Second+100*time.Millisecond || got < 11*time.Second {
		t.Fatalf("sync timeout with 15s wire budget must reserve 3s safety margin (~12s), got %s", got)
	}
}
