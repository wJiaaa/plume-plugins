// subagent_observer_test.go 验证 PR-5 子代理载荷解析修复、迟到 label 重发以及本地只读观察器与空闲性能。
package antigravity

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSubagentTrackerToolCompletedDoesNotTerminateChildAndReadsContentText(t *testing.T) {
	var (
		mu      sync.Mutex
		starts  []string
		deltas  []string
		doneCnt int
		doneOut string
		doneErr bool
	)
	tracker := NewSubagentTracker(10*time.Millisecond, SubagentEmitter{
		OnStart: func(id, _ string, in map[string]any) {
			mu.Lock()
			starts = append(starts, fmt.Sprintf("%s:%v", id, in["label"]))
			mu.Unlock()
		},
		OnDelta: func(_, delta string) {
			mu.Lock()
			deltas = append(deltas, delta)
			mu.Unlock()
		},
		OnDone: func(_, _, out string, isErr bool) {
			mu.Lock()
			doneCnt++
			doneOut = out
			doneErr = isErr
			mu.Unlock()
		},
	})
	defer tracker.Dispose()

	// 1. type=="update" 内嵌 tool_call(status="completed") 绝不能提前终结子代理。
	tracker.HandleChildUpdate(map[string]any{
		"type":           "update",
		"rootSessionId":  "root-1",
		"childSessionId": "child-1",
		"label":          "Codebase Researcher",
		"update": map[string]any{
			"sessionUpdate": "tool_call",
			"toolCallId":    "child-1:s0:0",
			"name":          "read_file",
			"title":         "read_file main.go",
			"status":        "completed",
			"rawInput":      map[string]any{"path": "main.go"},
		},
	})

	mu.Lock()
	if doneCnt != 0 {
		mu.Unlock()
		t.Fatalf("tool_call status=completed must not close subagent, doneCnt=%d", doneCnt)
	}
	mu.Unlock()

	// 2. type=="update" agent_message_chunk 读取嵌套 update.content.text。
	tracker.HandleChildUpdate(map[string]any{
		"type":           "update",
		"rootSessionId":  "root-1",
		"childSessionId": "child-1",
		"label":          "Codebase Researcher",
		"update": map[string]any{
			"sessionUpdate": "agent_message_chunk",
			"content":       map[string]any{"type": "text", "text": "已完成代码扫描"},
		},
	})

	// 3. 只有顶层 type=="status" 终态才会结束子代理，并携带错误信息。
	tracker.HandleChildUpdate(map[string]any{
		"type":           "status",
		"rootSessionId":  "root-1",
		"childSessionId": "child-1",
		"state":          "failed",
		"error":          "子代理超时",
		"tokens":         1200,
	})

	mu.Lock()
	defer mu.Unlock()
	if doneCnt != 1 || !doneErr {
		t.Fatalf("expected 1 failed OnDone, got doneCnt=%d doneErr=%v", doneCnt, doneErr)
	}
	if !strings.Contains(doneOut, "read main.go") || !strings.Contains(doneOut, "已完成代码扫描") || !strings.Contains(doneOut, "子代理超时") {
		t.Fatalf("missing expected child output pieces: %q", doneOut)
	}
	if len(starts) != 1 || starts[0] != "subagent-child-1:Codebase Researcher" {
		t.Fatalf("unexpected starts: %v", starts)
	}
}

func TestSubagentTrackerLateLabelReEmitsToolStart(t *testing.T) {
	var (
		mu      sync.Mutex
		starts  []string
		updates []string
	)
	tracker := NewSubagentTracker(10*time.Millisecond, SubagentEmitter{
		OnStart: func(id, _ string, in map[string]any) {
			mu.Lock()
			starts = append(starts, fmt.Sprintf("%s:%v", id, in["label"]))
			mu.Unlock()
		},
		OnUpdateStart: func(id, _ string, in map[string]any) {
			mu.Lock()
			updates = append(updates, fmt.Sprintf("%s:%v", id, in["label"]))
			mu.Unlock()
		},
	})
	defer tracker.Dispose()

	// 先由中继工具触发默认占位名。
	tracker.HandleRelayedToolUpdate(map[string]any{
		"sessionUpdate": "tool_call",
		"toolCallId":    "abcd1234-5678:c1",
		"name":          "read_file",
		"rawInput":      map[string]any{"path": "a.go"},
	})
	// 后到真实 label 应重发 OnUpdateStart 刷新卡片标题。
	tracker.HandleChildUpdate(map[string]any{
		"type":           "status",
		"childSessionId": "abcd1234-5678",
		"label":          "Database Debugger",
		"state":          "working",
	})

	mu.Lock()
	defer mu.Unlock()
	if len(starts) != 1 || starts[0] != "subagent-abcd1234-5678:Subagent abcd1234" {
		t.Fatalf("unexpected initial start: %v", starts)
	}
	if len(updates) != 1 || updates[0] != "subagent-abcd1234-5678:Database Debugger" {
		t.Fatalf("expected late label update re-emit, got %v", updates)
	}
}

func TestChildObserverTailsSubagentSwarmTranscriptAndSkipsSymlinks(t *testing.T) {
	geminiDir := t.TempDir()
	rootID := "root-session-1234"
	subID := "sub-worker-1111"
	swarmID := "swarm-worker-2222"
	oldKilledID := "old-killed-3333"

	brainDir := filepath.Join(geminiDir, "antigravity-cli", "brain")
	subDir := filepath.Join(brainDir, rootID, ".system_generated", "subagents")
	swarmDir := filepath.Join(brainDir, rootID, ".system_generated", "swarm")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(swarmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// 预先写入一个历史已终结子代理，SeedExisting 应跳过不重放。
	if err := os.WriteFile(filepath.Join(subDir, oldKilledID+".json"), []byte(`{"conversationId":"old-killed-3333","subagentDescriptor":{"role":"Old Worker"},"state":"SUBAGENT_STATE_KILLED"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	var (
		mu     sync.Mutex
		events []map[string]any
	)
	obs := NewChildObserver(geminiDir, rootID, 50*time.Millisecond, func(ev map[string]any) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})
	obs.SeedExisting()

	// 创建新子代理元数据与 transcript.jsonl。
	if err := os.WriteFile(filepath.Join(subDir, subID+".json"), []byte(`{"conversationId":"sub-worker-1111","subagentDescriptor":{"role":"API Auditor"},"state":"SUBAGENT_STATE_ALIVE"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// 放置符号链接指向临时外部文件，验证安全跳过不读取。
	outsideFile := filepath.Join(t.TempDir(), "secret.json")
	_ = os.WriteFile(outsideFile, []byte(`{"subagentDescriptor":{"role":"LEAKED"},"state":"SUBAGENT_STATE_ALIVE"}`), 0o644)
	_ = os.Symlink(outsideFile, filepath.Join(subDir, "symlink-child-9999.json"))

	// 写入 swarm/members.json（包含 coordinator 应被跳过 + 1 个 worker）。
	membersJSON := fmt.Sprintf(`{"members":{"coordinator":{"conversation_id":%q,"role":"coordinator","phase":"RUNNING"},"worker-a":{"conversation_id":%q,"role":"worker","phase":"RUNNING","wake_mode":"working","applied_model":"gemini-3-pro"}}}`, rootID, swarmID)
	if err := os.WriteFile(filepath.Join(swarmDir, "members.json"), []byte(membersJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	subLogDir := filepath.Join(brainDir, subID, ".system_generated", "logs")
	if err := os.MkdirAll(subLogDir, 0o755); err != nil {
		t.Fatal(err)
	}
	txPath := filepath.Join(subLogDir, "transcript.jsonl")
	line1 := `{"step_index":1,"type":"PLANNER_RESPONSE","status":"RUNNING","input_tokens":100,"output_tokens":20,"tool_calls":[{"name":"read_file","args":{"Path":"\"/repo/a.go\""}}],"content":"检查完成"}` + "\n"
	if err := os.WriteFile(txPath, []byte(line1), 0o644); err != nil {
		t.Fatal(err)
	}

	obs.PollOnce()

	// 模拟子代理终结。
	if err := os.WriteFile(filepath.Join(subDir, subID+".json"), []byte(`{"conversationId":"sub-worker-1111","subagentDescriptor":{"role":"API Auditor"},"state":"SUBAGENT_STATE_KILLED"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	obs.PollOnce()

	mu.Lock()
	defer mu.Unlock()
	var sawSubTool, sawSubMsg, sawSubStopped, sawSwarmWorker, sawOldOrSymlink bool
	for _, ev := range events {
		cid := firstString(ev, "childSessionId")
		if cid == oldKilledID || cid == "symlink-child-9999" || cid == rootID {
			sawOldOrSymlink = true
		}
		if cid == subID {
			if ev["type"] == "update" {
				upd, _ := ev["update"].(map[string]any)
				if upd["sessionUpdate"] == "tool_call" && upd["name"] == "read_file" {
					sawSubTool = true
				}
				if upd["sessionUpdate"] == "agent_message_chunk" {
					if c, _ := upd["content"].(map[string]any); c["text"] == "检查完成" {
						sawSubMsg = true
					}
				}
			}
			if ev["type"] == "status" && ev["state"] == "stopped" && ev["label"] == "API Auditor" {
				sawSubStopped = true
			}
		}
		if cid == swarmID && ev["type"] == "status" && ev["label"] == "worker-a (gemini-3-pro)" && ev["state"] == "working" {
			sawSwarmWorker = true
		}
	}
	if sawOldOrSymlink {
		t.Fatalf("observer must ignore seeded terminal, coordinator, and symlink files: %+v", events)
	}
	if !sawSubTool || !sawSubMsg || !sawSubStopped || !sawSwarmWorker {
		t.Fatalf("missing expected observer events: subTool=%v subMsg=%v subStopped=%v swarm=%v events=%+v",
			sawSubTool, sawSubMsg, sawSubStopped, sawSwarmWorker, events)
	}
}

func BenchmarkChildObserverPollIdle16Children(b *testing.B) {
	geminiDir := b.TempDir()
	rootID := "bench-root-1"
	brainDir := filepath.Join(geminiDir, "antigravity-cli", "brain")
	subDir := filepath.Join(brainDir, rootID, ".system_generated", "subagents")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		b.Fatal(err)
	}
	for i := 0; i < 16; i++ {
		cid := fmt.Sprintf("bench-child-%02d", i)
		if err := os.WriteFile(filepath.Join(subDir, cid+".json"), []byte(fmt.Sprintf(`{"conversationId":%q,"subagentDescriptor":{"role":"Worker %d"},"state":"SUBAGENT_STATE_ALIVE"}`, cid, i)), 0o644); err != nil {
			b.Fatal(err)
		}
		logDir := filepath.Join(brainDir, cid, ".system_generated", "logs")
		if err := os.MkdirAll(logDir, 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(`{"step_index":0,"type":"PLANNER_RESPONSE","content":"init"}`+"\n"), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	obs := NewChildObserver(geminiDir, rootID, time.Second, func(map[string]any) {})
	obs.PollOnce() // 预热 stat 缓存与 offset
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		obs.PollOnce()
	}
}

func TestChildObserverParentDirectivesKillAndIdle(t *testing.T) {
	geminiDir := t.TempDir()
	rootID := "root-dir-1111"
	childA := "11111111-2222-3333-4444-555555555551"
	childB := "11111111-2222-3333-4444-555555555552"

	brainDir := filepath.Join(geminiDir, "antigravity-cli", "brain")
	subDir := filepath.Join(brainDir, rootID, ".system_generated", "subagents")
	parentLogDir := filepath.Join(brainDir, rootID, ".system_generated", "logs")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(parentLogDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(subDir, childA+".json"), []byte(`{"conversationId":"11111111-2222-3333-4444-555555555551","subagentDescriptor":{"role":"Worker A"},"state":"SUBAGENT_STATE_ALIVE"}`), 0o644)
	_ = os.WriteFile(filepath.Join(subDir, childB+".json"), []byte(`{"conversationId":"11111111-2222-3333-4444-555555555552","subagentDescriptor":{"role":"Worker B"},"state":"SUBAGENT_STATE_ALIVE"}`), 0o644)

	var (
		mu     sync.Mutex
		events []map[string]any
	)
	obs := NewChildObserver(geminiDir, rootID, 50*time.Millisecond, func(ev map[string]any) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})
	obs.PollOnce()

	// 父会话 transcript 写入：childA 进入 idle，childB 被 manage_subagents(kill) 终止。
	parentTx := filepath.Join(parentLogDir, "transcript.jsonl")
	lines := fmt.Sprintf(`{"type":"SYSTEM_MESSAGE","content":"Subagent %s has gone idle."}`+"\n"+
		`{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"manage_subagents","args":{"Action":"\"kill\"","ConversationIds":"[\"%s\"]"}}]}`+"\n",
		childA, childB)
	if err := os.WriteFile(parentTx, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	obs.PollOnce()

	mu.Lock()
	defer mu.Unlock()
	var sawAIdle, sawBStopped bool
	for _, ev := range events {
		if ev["type"] != "status" {
			continue
		}
		cid := firstString(ev, "childSessionId")
		if cid == childA && ev["state"] == "idle" {
			sawAIdle = true
		}
		if cid == childB && ev["state"] == "stopped" {
			sawBStopped = true
		}
	}
	if !sawAIdle || !sawBStopped {
		t.Fatalf("expected parent directives idle(A)=%v stopped(B)=%v, events=%+v", sawAIdle, sawBStopped, events)
	}
}

func TestSubagentTrackerEmitsRichNativeMetadataAndToolCount(t *testing.T) {
	var (
		mu         sync.Mutex
		lastStart  map[string]any
		lastUpdate map[string]any
		doneCount  int
	)
	tracker := NewSubagentTracker(10*time.Millisecond, SubagentEmitter{
		OnStart: func(_, _ string, in map[string]any) {
			mu.Lock()
			lastStart = in
			mu.Unlock()
		},
		OnUpdateStart: func(_, _ string, in map[string]any) {
			mu.Lock()
			lastUpdate = in
			mu.Unlock()
		},
		OnDone: func(_, _, _ string, _ bool) {
			mu.Lock()
			doneCount++
			mu.Unlock()
		},
	})
	defer tracker.Dispose()

	tracker.HandleChildUpdate(map[string]any{
		"type":           "update",
		"childSessionId": "child-rich-1",
		"label":          "worker-a (gemini-3-pro)",
		"agent":          "worker-a",
		"model":          "gemini-3-pro",
		"description":    "Inspect MCP protocol",
		"prompt":         "Read protocol.go and summarize",
		"update": map[string]any{
			"sessionUpdate": "tool_call",
			"toolCallId":    "child-rich-1:s0:0",
			"name":          "read_file",
			"rawInput":      map[string]any{"path": "protocol.go"},
		},
	})
	tracker.HandleChildUpdate(map[string]any{
		"type":           "status",
		"childSessionId": "child-rich-1",
		"state":          "stopped",
	})

	mu.Lock()
	defer mu.Unlock()
	if lastStart["provider"] != "antigravity" || lastStart["agent"] != "worker-a" ||
		lastStart["model"] != "gemini-3-pro" || lastStart["prompt"] != "Read protocol.go and summarize" ||
		lastStart["toolCalls"] != 1 {
		t.Fatalf("unexpected enriched start payload: %+v", lastStart)
	}
	if lastUpdate["status"] != "stopped" || doneCount != 1 {
		t.Fatalf("expected stopped update before done, got update=%+v doneCount=%d", lastUpdate, doneCount)
	}
}
