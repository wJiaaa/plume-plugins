// pool_events_subagent_test.go 覆盖 SharedServerPool 早期事件 FIFO 回放、空闲回收、
// 5 态前像文件事件构造、子代理翻译器以及通知严格单播隔离。
package acpkit

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func startFakeInitResponder(proc *pipeTestProcess) {
	go func() {
		sc := bufio.NewScanner(proc.stdinR)
		for sc.Scan() {
			var req struct {
				ID     int64  `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(sc.Bytes(), &req) != nil || req.ID == 0 {
				continue
			}
			if req.Method == "initialize" {
				resp := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"protocolVersion":2,"info":{"name":"srv","version":"2.0.0"},"capabilities":{"session":{}}}}`, req.ID)
				_, _ = io.WriteString(proc.stdoutW, resp+"\n")
			}
		}
	}()
}

func TestSharedServerPoolEarlyReplayAndIdleRetirement(t *testing.T) {
	var procMu sync.Mutex
	var lastProc *pipeTestProcess
	var lastSpec enginekit.ProcessSpec

	retiredCh := make(chan string, 1)
	pool, err := NewSharedServerPool(PoolOptions{
		Spawn: func(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
			p := newPipeTestProcess()
			startFakeInitResponder(p)
			procMu.Lock()
			lastProc = p
			lastSpec = spec
			procMu.Unlock()
			return p, nil
		},
		IdleTimeout: 70 * time.Millisecond,
		OnRetire:    func(_, reason string) { retiredCh <- reason },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.DisposeAll()

	entry, err := pool.Acquire(context.Background(), "prof-1", enginekit.ProcessSpec{
		Binary: "agy",
		Args:   []string{"acp"},
	})
	if err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}
	if entry.Conn == nil || !entry.Conn.NegotiatedV2() {
		t.Fatalf("expected initialized v2 entry, got %+v", entry)
	}
	procMu.Lock()
	proc := lastProc
	gotSpec := lastSpec
	procMu.Unlock()
	if gotSpec.Binary != "agy" || fmt.Sprint(gotSpec.Args) != "[acp]" {
		t.Fatalf("unexpected spawn spec: %+v", gotSpec)
	}

	// 在 RegisterSession 之前先到达 2 条早期 session/update。
	_, _ = io.WriteString(proc.stdoutW,
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-early","update":{"seq":1,"sessionUpdate":"available_commands_update"}}}`+"\n"+
			`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-early","update":{"seq":2,"sessionUpdate":"usage_update"}}}`+"\n",
	)
	time.Sleep(25 * time.Millisecond)

	var mu sync.Mutex
	var received []int
	unreg, err := pool.RegisterSession("prof-1", "s-early", SessionHandlers{
		OnSessionUpdate: func(upd RawSessionUpdate) {
			mu.Lock()
			received = append(received, intFromAny(upd["seq"]))
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("RegisterSession failed: %v", err)
	}
	_, _ = io.WriteString(proc.stdoutW,
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-early","update":{"seq":3,"sessionUpdate":"agent_message_chunk"}}}`+"\n",
	)

	waitCond(t, time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(received) == 3
	}, "all 3 updates delivered in FIFO order")
	mu.Lock()
	gotSeq := append([]int(nil), received...)
	mu.Unlock()
	if fmt.Sprint(gotSeq) != "[1 2 3]" {
		t.Fatalf("early replay order broken: got %v, want [1 2 3]", gotSeq)
	}

	// 活跃会话期间不触发空闲回收；注销后回收。
	select {
	case r := <-retiredCh:
		t.Fatalf("retired while session active: %s", r)
	case <-time.After(100 * time.Millisecond):
	}
	unreg()
	select {
	case r := <-retiredCh:
		if r != "idle_timeout" {
			t.Fatalf("expected idle_timeout, got %q", r)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("expected idle retirement after unregistering session")
	}
}

func TestFileEventsAllFivePreImageStatesAndDiffTruncation(t *testing.T) {
	states := []struct {
		name  string
		diff  FileDiff
		want  pluginapi.EngineFilePreImageState
		wantN string
	}{
		{
			name:  "present",
			diff:  FileDiff{Path: "a.go", OldText: "old", HasOld: true, NewText: "new", HasNew: true},
			want:  pluginapi.EngineFilePreImagePresent,
			wantN: "new",
		},
		{
			name:  "missing",
			diff:  FileDiff{Path: "new.go", NewText: "hello", HasNew: true, PreImageState: pluginapi.EngineFilePreImageMissing},
			want:  pluginapi.EngineFilePreImageMissing,
			wantN: "hello",
		},
		{
			name:  "empty",
			diff:  FileDiff{Path: "empty.go", OldText: "", HasOld: true, NewText: "filled", HasNew: true},
			want:  pluginapi.EngineFilePreImageEmpty,
			wantN: "filled",
		},
		{
			name:  "deleted",
			diff:  FileDiff{Path: "gone.go", OldText: "bye", HasOld: true, NewText: "ignored", Deleted: true},
			want:  pluginapi.EngineFilePreImageDeleted,
			wantN: "",
		},
		{
			name:  "unknown",
			diff:  FileDiff{Path: "opaque.go", NewText: "after", HasNew: true},
			want:  pluginapi.EngineFilePreImageUnknown,
			wantN: "after",
		},
	}

	for _, tc := range states {
		t.Run(tc.name, func(t *testing.T) {
			willEv, err := BuildFileWillWriteEvent("turn-1", "sess-1", tc.diff.Path, tc.want)
			if err != nil {
				t.Fatalf("BuildFileWillWriteEvent: %v", err)
			}
			rawWill, err := json.Marshal(willEv)
			if err != nil {
				t.Fatal(err)
			}
			decodedWill, err := pluginapi.DecodeEngineTurnEvent(rawWill)
			if err != nil || decodedWill.PreImageState != tc.want {
				t.Fatalf("DecodeEngineTurnEvent(file_will_write) got (%+v, %v)", decodedWill, err)
			}

			chgEv, err := BuildFileChangedEvent("turn-1", "sess-1", tc.diff)
			if err != nil {
				t.Fatalf("BuildFileChangedEvent: %v", err)
			}
			rawChg, err := json.Marshal(chgEv)
			if err != nil {
				t.Fatal(err)
			}
			decodedChg, err := pluginapi.DecodeEngineTurnEvent(rawChg)
			if err != nil || decodedChg.PreImageState != tc.want || decodedChg.DiffNew != tc.wantN {
				t.Fatalf("DecodeEngineTurnEvent(file_changed) got (%+v, %v)", decodedChg, err)
			}
		})
	}

	// 验证 ExtractToolDiffs 识别 oldText:null 为 missing，且 MergeToolDiffs 保留最早前像与最新写后。
	d1 := ExtractToolDiffs(map[string]any{
		"content": []any{
			map[string]any{"type": "diff", "path": "x.go", "oldText": nil, "newText": "v1"},
		},
	})
	d2 := ExtractToolDiffs(map[string]any{
		"content": []any{
			map[string]any{"type": "diff", "path": "x.go", "oldText": "v1", "newText": "v2"},
		},
	})
	merged := MergeToolDiffs(d1, d2)
	if len(merged) != 1 || merged[0].PreImageState != pluginapi.EngineFilePreImageMissing || merged[0].NewText != "v2" {
		t.Fatalf("unexpected merged diff: %+v", merged)
	}

	// 验证 256 KiB UTF-8/JSON 双预算截断。
	huge := strings.Repeat("\n\"", 150*1024)
	trunc := TruncateDiffText(huge, MaxTurnEventDiffBytes)
	if len(trunc) > MaxTurnEventDiffBytes || jsonEncodedStringBytes(trunc) > MaxTurnEventDiffBytes {
		t.Fatalf("TruncateDiffText exceeded 256 KiB budget: raw=%d json=%d", len(trunc), jsonEncodedStringBytes(trunc))
	}
}

func TestSubagentTranslatorCoalescingRelayedAndTerminalOrder(t *testing.T) {
	var mu sync.Mutex
	var events []string
	var startCalls int
	deltaAfterDone := false
	doneSeen := false

	tr := NewSubagentTranslator("acp", 20*time.Millisecond, SubagentEmitter{
		OnStart: func(id, name string, input map[string]any) {
			mu.Lock()
			startCalls++
			events = append(events, "start:"+id+":"+name)
			mu.Unlock()
		},
		OnDelta: func(id, delta string) {
			mu.Lock()
			if doneSeen {
				deltaAfterDone = true
			}
			events = append(events, "delta:"+strings.TrimSpace(delta))
			mu.Unlock()
		},
		OnDone: func(id, name, out string, isErr bool) {
			mu.Lock()
			doneSeen = true
			events = append(events, fmt.Sprintf("done:%s:%v:%s", id, isErr, out))
			mu.Unlock()
		},
	})
	defer tr.Dispose()

	// 1. 嵌套 SessionUpdate 内部工具 completed 绝不可把子代理误判为终态。
	act, ok := ParseChildActivityPayload(map[string]any{
		"childSessionId": "child-1",
		"type":           "update",
		"update": map[string]any{
			"sessionUpdate": "tool_call_update",
			"toolCallId":    "t1",
			"title":         "Read file",
			"status":        "completed",
		},
	})
	if !ok || act.Status != "" || !act.IsToolCall {
		t.Fatalf("nested tool completed must not produce terminal subagent status: %+v", act)
	}
	tr.HandleActivity(act)

	// 2. 中继 `<childId>:<callId>` 工具事件被正确吸收。
	if !tr.HandleRelayedToolUpdate(BaseDialect{}, map[string]any{
		"toolCallId": "child-1:call-2",
		"title":      "Search symbols",
		"status":     "running",
	}) {
		t.Fatal("expected relayed tool update to be absorbed")
	}

	waitCond(t, time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, e := range events {
			if strings.HasPrefix(e, "delta:") {
				return true
			}
		}
		return false
	}, "coalesced delta emitted")

	// 3. 并发发送状态终结与额外输出，绝不允许 done 之后再出 delta。
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			tr.HandleActivity(ChildActivity{ChildID: "child-1", Line: fmt.Sprintf("extra-%d", idx)})
		}(i)
	}
	tr.HandleActivity(ChildActivity{ChildID: "child-1", Status: "completed", Line: "All done"})
	tr.FinishAll(false, "")
	wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	if startCalls != 1 || !doneSeen || deltaAfterDone {
		t.Fatalf("invalid subagent lifecycle: starts=%d done=%v deltaAfterDone=%v events=%v", startCalls, doneSeen, deltaAfterDone, events)
	}
}

func TestSharedServerPoolNotificationUnicastIsolation(t *testing.T) {
	var proc *pipeTestProcess
	pool, err := NewSharedServerPool(PoolOptions{
		Spawn: func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
			proc = newPipeTestProcess()
			startFakeInitResponder(proc)
			return proc, nil
		},
		DisableIdleTimeout: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.DisposeAll()

	if _, err := pool.Acquire(context.Background(), "prof-iso", enginekit.ProcessSpec{Binary: "agy"}); err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}

	var mu sync.Mutex
	var gotA, gotB []string
	unregA, err := pool.RegisterSession("prof-iso", "sess-A", SessionHandlers{
		OnNotification: func(method string, params json.RawMessage) {
			mu.Lock()
			gotA = append(gotA, method+":"+string(params))
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer unregA()

	unregB, err := pool.RegisterSession("prof-iso", "sess-B", SessionHandlers{
		OnNotification: func(method string, params json.RawMessage) {
			mu.Lock()
			gotB = append(gotB, method+":"+string(params))
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer unregB()

	// 1. 按 rootSessionId 单播给 sess-A；2. 按 parentSessionId 单播给 sess-B；
	// 3. 按 sessionId 单播给 sess-A；4. 无法归属与未知会话通知必须丢弃，绝不广播。
	_, _ = io.WriteString(proc.stdoutW,
		`{"jsonrpc":"2.0","method":"antigravity/session/child_update","params":{"rootSessionId":"sess-A","childSessionId":"child-a1","summary":"A-root"}}`+"\n"+
			`{"jsonrpc":"2.0","method":"antigravity/session/child_update","params":{"parentSessionId":"sess-B","childSessionId":"child-b1","summary":"B-parent"}}`+"\n"+
			`{"jsonrpc":"2.0","method":"session/child_update","params":{"sessionId":"sess-A","childSessionId":"child-a2","summary":"A-sid"}}`+"\n"+
			`{"jsonrpc":"2.0","method":"antigravity/session/child_update","params":{"childSessionId":"child-orphan","summary":"NO-TARGET"}}`+"\n"+
			`{"jsonrpc":"2.0","method":"antigravity/session/child_update","params":{"rootSessionId":"sess-unknown","childSessionId":"child-x","summary":"UNKNOWN"}}`+"\n",
	)

	waitCond(t, time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(gotA) == 2 && len(gotB) == 1
	}, "unicast notifications delivered strictly to owners")

	mu.Lock()
	defer mu.Unlock()
	if len(gotA) != 2 || !strings.Contains(gotA[0], "A-root") || !strings.Contains(gotA[1], "A-sid") {
		t.Fatalf("sess-A received unexpected notifications: %v", gotA)
	}
	if len(gotB) != 1 || !strings.Contains(gotB[0], "B-parent") {
		t.Fatalf("sess-B received unexpected notifications: %v", gotB)
	}
	for _, msg := range append(append([]string(nil), gotA...), gotB...) {
		if strings.Contains(msg, "NO-TARGET") || strings.Contains(msg, "UNKNOWN") {
			t.Fatalf("unattributable notification leaked into active session: %s", msg)
		}
	}
}
