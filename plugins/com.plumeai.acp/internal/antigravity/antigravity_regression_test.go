package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/acp"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func TestToolPrefixStripUpdateStepsConversionAndWindowsShellUnwrap(t *testing.T) {
	// 1. "Run " / "Running " 前缀剥离并映射标准工具名及 KeepsTurnOpen。
	cases := []struct {
		raw  string
		want string
	}{
		{"Run update_steps", "todo_write"},
		{"Run invoke_subagent", "invoke_subagent"},
		{"Running schedule", "schedule"},
		{"Run ask_question", "ask_question"},
		{"Run manage_task", "manage_task"},
		{"Run mcp_plume_search?", "mcp__plume_search"},
	}
	for _, tc := range cases {
		if got := CanonicalizeToolName(tc.raw, "other", false); got != tc.want {
			t.Fatalf("CanonicalizeToolName(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
	if !KeepsTurnOpen("Running schedule", map[string]any{"DurationSeconds": 30}, "") {
		t.Fatal("Running schedule one-shot timer must keep turn open")
	}
	if KeepsTurnOpen("Running schedule", map[string]any{"CronExpression": "0 * * * *"}, "") {
		t.Fatal("Running schedule cron must NOT keep turn open")
	}

	// 2. update_steps -> todo_write 自动将 steps 转换为 Plume Todo 卡格式（done -> completed）。
	norm := NormalizeToolUpdate(map[string]any{
		"toolCallId": "tc-steps",
		"title":      "Run update_steps",
		"status":     "completed",
		"rawInput": map[string]any{
			"steps": []any{
				map[string]any{"title": "Read code", "status": "done"},
				map[string]any{"title": "Fix bug", "status": "in_progress"},
				map[string]any{"title": "Verify", "status": "pending"},
			},
		},
	})
	if norm.ToolName != "todo_write" {
		t.Fatalf("expected todo_write, got %q", norm.ToolName)
	}
	todos, ok := norm.RawInput["todos"].([]map[string]any)
	if !ok || len(todos) != 3 {
		t.Fatalf("expected 3 converted todos, got %#v", norm.RawInput["todos"])
	}
	if todos[0]["status"] != "completed" || todos[0]["content"] != "Read code" || todos[1]["status"] != "in_progress" {
		t.Fatalf("unexpected converted todos: %#v", todos)
	}

	// 3. cancelled/canceled 终态标记 IsError=true。
	normCancel := NormalizeToolUpdate(map[string]any{
		"toolCallId": "tc-c", "toolName": "bash", "status": "Cancelled",
	})
	if !normCancel.IsError {
		t.Fatal("cancelled tool call must set IsError=true")
	}

	// 4. Windows cmd.exe /c 与 powershell -NoProfile -Command 解包保留反斜杠。
	winCases := []struct {
		in   string
		want string
	}{
		{`cmd.exe /c dir C:\Users\alice\repo`, `dir C:\Users\alice\repo`},
		{`cmd /d /s /c "echo hi && type C:\temp\a.txt"`, `echo hi && type C:\temp\a.txt`},
		{`powershell.exe -NoProfile -NonInteractive -Command "Get-ChildItem C:\repo"`, `Get-ChildItem C:\repo`},
		{`pwsh -NoProfile -Command Get-Date`, `Get-Date`},
	}
	for _, tc := range winCases {
		in := NormalizeToolInput(map[string]any{"CommandLine": tc.in})
		if in["command"] != tc.want {
			t.Fatalf("NormalizeToolInput(%q) command = %q, want %q", tc.in, in["command"], tc.want)
		}
	}
}

func TestParseErrorOrQuotaNoticeRequiresWarningPrefix(t *testing.T) {
	// 普通助手正文提及 #3501、rate limit reached、request failed with status 500 绝不能误触发告警。
	proseSamples := []string{
		"To fix issue #3501, update the retry handler.",
		"If rate limit reached occurs, backoff exponentially.",
		"The server returned request failed with status 500 in the log.",
		"Verification required is a common status code.",
		"The model produced invalid output when parsing XML.",
	}
	for _, s := range proseSamples {
		if n := ParseErrorOrQuotaNotice(s); n != nil {
			t.Fatalf("normal prose %q must NOT trigger ParseErrorOrQuotaNotice, got %+v", s, n)
		}
		if r := ParseRetryNotice(s); r != nil {
			t.Fatalf("normal prose %q must NOT trigger ParseRetryNotice, got %+v", s, r)
		}
	}

	// 带 ⚠ 前缀的流式告警必须正常识别。
	if n := ParseErrorOrQuotaNotice("⚠ Verification required (#3501)"); n == nil || !n.IsVerificationRequired {
		t.Fatalf("expected prefixed #3501 notice, got %+v", n)
	}
	if n := ParseErrorOrQuotaNotice("⚠ Request failed with status 500"); n == nil || n.Code != "executor_error" {
		t.Fatalf("expected prefixed executor error, got %+v", n)
	}
	if r := ParseRetryNotice("⚠ Model produced invalid output. (2/3)"); r == nil || r.Attempt != 2 {
		t.Fatalf("expected prefixed retry notice, got %+v", r)
	}
	// RPC 错误文本（非助手正文）走 ParseRPCErrorNotice，不要求 ⚠ 前缀。
	if n := ParseRPCErrorNotice("VALIDATION_REQUIRED: error #3501"); n == nil || !n.IsVerificationRequired {
		t.Fatalf("expected ParseRPCErrorNotice to classify #3501 RPC error, got %+v", n)
	}
}

func TestElicitationCoerceIntegerAndNumber(t *testing.T) {
	qs := ParseElicitationQuestions(acp.ElicitationRequest{
		RequestedSchema: map[string]any{
			"properties": map[string]any{
				"q1": map[string]any{"type": "integer", "title": "Port"},
				"q2": map[string]any{"type": "number", "title": "Ratio"},
			},
		},
	})
	content := BuildElicitationContent(qs, map[string]ElicitationAnswer{
		"q1": {Custom: "8080"},
		"q2": {Custom: "0.75"},
	})
	if v, ok := content["q1"].(int64); !ok || v != 8080 {
		t.Fatalf("expected int64(8080), got %#v (%T)", content["q1"], content["q1"])
	}
	if v, ok := content["q2"].(float64); !ok || v != 0.75 {
		t.Fatalf("expected float64(0.75), got %#v (%T)", content["q2"], content["q2"])
	}
}

func TestSubagentTrackerOrderSerializationAndBoundedLinesAndNestedChildID(t *testing.T) {
	var mu sync.Mutex
	var events []string
	var finalOut string
	tracker := NewSubagentTracker(5*time.Millisecond, SubagentEmitter{
		OnStart: func(id, _ string, _ map[string]any) {
			mu.Lock()
			events = append(events, "start:"+id)
			mu.Unlock()
		},
		OnDelta: func(id, _ string) {
			mu.Lock()
			events = append(events, "delta:"+id)
			mu.Unlock()
		},
		OnDone: func(id, _, out string, _ bool) {
			mu.Lock()
			events = append(events, "done:"+id)
			finalOut = out
			mu.Unlock()
		},
	})
	defer tracker.Dispose()

	// 1. childSessionId 位于 update 内层时优先提取，不误用顶层父 sessionId。
	tracker.HandleChildUpdate(map[string]any{
		"sessionId": "parent-sess",
		"update": map[string]any{
			"childSessionId": "child-nested-1",
			"summary":        "working",
		},
	})
	// 2. 注入大量日志行验证输出总字节严格封顶。
	bigLine := strings.Repeat("Z", 4096)
	for i := 0; i < 80; i++ {
		tracker.HandleChildUpdate(map[string]any{
			"sessionId": "parent-sess",
			"update": map[string]any{
				"childSessionId": "child-nested-1",
				"summary":        fmt.Sprintf("line-%d-%s", i, bigLine),
			},
		})
	}
	// 3. 立即终结后绝不允许迟到 timer 再次发射 OnDelta。
	tracker.HandleChildUpdate(map[string]any{
		"sessionId": "parent-sess",
		"update": map[string]any{
			"childSessionId": "child-nested-1",
			"status":         "completed",
			"summary":        "done",
		},
	})
	time.Sleep(30 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if len(events) == 0 || events[0] != "start:subagent-child-nested-1" {
		t.Fatalf("expected nested childSessionId start, got %v", events)
	}
	if events[len(events)-1] != "done:subagent-child-nested-1" {
		t.Fatalf("OnDelta must never fire after OnDone, events=%v", events)
	}
	if len(finalOut) > 220*1024 {
		t.Fatalf("expected subagent output bounded well under 256 KiB, got %d bytes", len(finalOut))
	}
}

func TestDiscoveryUsageTimeoutNoStaleReuseAndCancelAborts(t *testing.T) {
	// 1. 模型 B 切换后未回报 usage_update，超时返回 0（不复用模型 A 的 1_000_000 窗口）。
	br := newMockDiscoveryBridge()
	origWrite := br.Write
	_ = origWrite
	// 使用自定义 mock bridge 构造不同家族的两个模型（m1=1M，m2 无 usage_update）。
	custom := &discoveryRegressionBridge{
		listeners: make(map[string]func(pluginapi.ProcessStdioEvent)),
	}
	res, err := DiscoverModels(context.Background(), DiscoverModelsOptions{
		Bridge:        custom,
		Force:         true,
		VersionResult: &VersionCheckResult{Found: true, Supported: true, Version: "1.6.0", Fingerprint: "fp-reg"},
		CommandsWait:  20 * time.Millisecond,
		UsageWait:     20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("DiscoverModels failed: %v", err)
	}
	if len(res.Catalog.Models) != 2 {
		t.Fatalf("expected 2 models, got %+v", res.Catalog.Models)
	}
	// 模型 1 是默认模型（1_000_000），模型 2 切入后没有新 usage_update（且非同家族时 fillFamilyContextWindows 会用 defaultWin 回填，
	// 但验证期间模型 2 在切换循环内不应拿到模型 1 的 stale size：若模型 1 先报告 200_000 而模型 2 在未发新 usage 前直接被设为 200_000 会被 fillFamilyContextWindows 掩盖，
	// 因此这里让 default model = m2 (无初始 usage)，m1 先报告 1_000_000，m3 无 usage 且不同家族，确认 m3 不偷 m1 的 1_000_000）。
	if res.Catalog.Models[0].ContextWindow != 1000000 || res.Catalog.Models[1].ContextWindow != 0 {
		t.Fatalf("expected m1=1000000 and m2=0 (no stale reuse), got %+v", res.Catalog.Models)
	}

	// 2. 探测中途 ctx 取消时必须返回错误，绝不把残缺目录当成功缓存。
	cancelBridge := &discoveryRegressionBridge{
		listeners:   make(map[string]func(pluginapi.ProcessStdioEvent)),
		blockOnSetM: true,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	store := &memStore{m: map[string]json.RawMessage{}}
	_, err = DiscoverModels(ctx, DiscoverModelsOptions{
		Bridge:        cancelBridge,
		Store:         store,
		Force:         true,
		VersionResult: &VersionCheckResult{Found: true, Supported: true, Version: "1.6.0", Fingerprint: "fp-cancel"},
		CommandsWait:  20 * time.Millisecond,
		UsageWait:     20 * time.Millisecond,
	})
	if err == nil || (!errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled)) {
		t.Fatalf("expected context cancel/deadline error, got %v", err)
	}
	if _, found, _ := store.Get(context.Background(), CatalogCacheStoreKey); found {
		t.Fatal("cancelled discovery must NOT cache partial catalog")
	}
}

type discoveryRegressionBridge struct {
	mu          sync.Mutex
	seq         int
	listeners   map[string]func(pluginapi.ProcessStdioEvent)
	blockOnSetM bool
}

func (b *discoveryRegressionBridge) Resolve(_ context.Context, _ pluginsdk.ProcessResolveRequest) (acp.ResolveResult, error) {
	return acp.ResolveResult{Found: true, Path: "/bin/agy", Fingerprint: "fp-reg"}, nil
}

func (b *discoveryRegressionBridge) Spawn(_ context.Context, _ pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
	b.mu.Lock()
	b.seq++
	id := fmt.Sprintf("dr-%d", b.seq)
	b.mu.Unlock()
	return pluginsdk.ProcessSpawnResult{ProcID: id, PID: b.seq, ResolvedCWD: "/tmp/empty"}, nil
}

func (b *discoveryRegressionBridge) Write(_ context.Context, procID string, data []byte) (pluginsdk.ProcessWriteResult, error) {
	var msg map[string]any
	if json.Unmarshal(data, &msg) != nil {
		return pluginsdk.ProcessWriteResult{BytesWritten: len(data)}, nil
	}
	b.mu.Lock()
	fn := b.listeners[procID]
	block := b.blockOnSetM
	b.mu.Unlock()
	if fn == nil {
		return pluginsdk.ProcessWriteResult{BytesWritten: len(data)}, nil
	}
	emit := func(s string) {
		fn(pluginapi.ProcessStdioEvent{ProcID: procID, Kind: "stdout", Text: s + "\n"})
	}
	switch msg["method"] {
	case "initialize":
		go emit(fmt.Sprintf(`{"jsonrpc":"2.0","id":%v,"result":{"protocolVersion":2}}`, msg["id"]))
	case "session/new":
		// 默认模型为 alpha-default（不上报 usage_update），模型 1=gemini-pro（上报 1M），模型 2=claude-opus（不上报 usage_update）。
		go emit(fmt.Sprintf(`{"jsonrpc":"2.0","id":%v,"result":{"sessionId":"s-reg","configOptions":[{"id":"model","category":"model","currentValue":"claude-opus","options":[{"value":"gemini-pro","name":"Gemini Pro"},{"value":"claude-opus","name":"Claude Opus"}]}]}}`, msg["id"]))
	case "session/set_config_option":
		params, _ := msg["params"].(map[string]any)
		val, _ := params["value"].(string)
		if block {
			return pluginsdk.ProcessWriteResult{BytesWritten: len(data)}, nil
		}
		go func() {
			emit(fmt.Sprintf(`{"jsonrpc":"2.0","id":%v,"result":{"configOptions":[]}}`, msg["id"]))
			if val == "gemini-pro" {
				emit(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-reg","update":{"sessionUpdate":"usage_update","size":1000000,"used":0}}}`)
			}
		}()
	}
	return pluginsdk.ProcessWriteResult{BytesWritten: len(data)}, nil
}

func (b *discoveryRegressionBridge) CloseStdin(_ context.Context, _ string) error { return nil }

func (b *discoveryRegressionBridge) Kill(_ context.Context, _ string, _ bool) (pluginsdk.ProcessKillResult, error) {
	return pluginsdk.ProcessKillResult{OK: true}, nil
}

func (b *discoveryRegressionBridge) OnEvent(procID string, fn func(pluginapi.ProcessStdioEvent)) func() {
	b.mu.Lock()
	b.listeners[procID] = fn
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		delete(b.listeners, procID)
		b.mu.Unlock()
	}
}
