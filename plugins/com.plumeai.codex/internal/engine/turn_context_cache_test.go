// turn_context_cache_test.go 验证 Codex 在 Turn 2+ 动态 TurnContext 与静态增量变化时热复用线程不触发 thread/resume 击穿缓存。
package engine

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func TestCodexHotReuseFreezesDeveloperInstructionsAndDeliversTurnContext(t *testing.T) {
	sh := newStubSessionHost()
	var (
		mu            sync.Mutex
		threadStarts  []map[string]any
		threadResumes []map[string]any
		turnStarts    []map[string]any
		turnSeq       int
	)
	sh.onRequest = func(method string, params map[string]any) (json.RawMessage, error) {
		raw, _ := json.Marshal(params)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		mu.Lock()
		defer mu.Unlock()
		switch method {
		case protocol.MethodThreadStart:
			threadStarts = append(threadStarts, m)
			return json.RawMessage(`{"thread":{"id":"thr-cache-1","model":"gpt-5-codex"}}`), nil
		case protocol.MethodThreadResume:
			threadResumes = append(threadResumes, m)
			return json.RawMessage(`{"thread":{"id":"thr-cache-1","model":"gpt-5-codex"}}`), nil
		case protocol.MethodTurnStart:
			turnSeq++
			turnStarts = append(turnStarts, m)
			tid := "codex-turn-" + string(rune('0'+turnSeq))
			go func(turnID string) {
				sh.emitNotif("thr-cache-1", "turn/started", map[string]any{"threadId": "thr-cache-1", "turn": map[string]any{"id": turnID}})
				sh.emitNotif("thr-cache-1", "item/agentMessage/delta", map[string]any{"threadId": "thr-cache-1", "turnId": turnID, "itemId": "m1", "delta": "ok"})
				sh.emitNotif("thr-cache-1", "turn/completed", map[string]any{"threadId": "thr-cache-1", "turn": map[string]any{"id": turnID, "status": "completed"}})
			}(tid)
			return json.RawMessage(`{"turn":{"id":"` + tid + `"}}`), nil
		}
		return json.RawMessage(`{}`), nil
	}

	disc := newTestDiscovery(&stubDiscoveryRuntime{found: true, path: "/usr/bin/codex", fp: "fp-1", ver: "0.174.0"}, sh, nil)
	coord := NewSessionCoordinator(SessionOptions{Host: sh, Discovery: disc})
	store := newMemKV()

	// Turn 1: 首轮写入静态 developerInstructions，并通过 additionalContext 携带 Turn 1 动态 TurnContext。
	res1 := coord.RunTurn(context.Background(), &fakeTurnRun{
		req: pluginapi.EngineTurnRequest{
			TurnID:             "t-1",
			SessionID:          "s-cache",
			EngineID:           "codex",
			ModelID:            "gpt-5-codex",
			Text:               "first question",
			CWD:                "/repo",
			PermissionMode:     "auto",
			SystemPromptAppend: "STATIC_CODEX_RULES",
			TurnContext:        "<panel>file_a.go</panel>",
		},
		store: store,
	})
	if res1.StopReason != "done" {
		t.Fatalf("turn 1 failed: %+v", res1)
	}

	// Turn 2: 更换面板并出现工作区撤回通知，甚至静态段追加新段落——必须热复用线程（零 thread/resume）且不重复发送静态前缀。
	res2 := coord.RunTurn(context.Background(), &fakeTurnRun{
		req: pluginapi.EngineTurnRequest{
			TurnID:             "t-2",
			SessionID:          "s-cache",
			EngineID:           "codex",
			ModelID:            "gpt-5-codex",
			Text:               "second question",
			CWD:                "/repo",
			PermissionMode:     "auto",
			SystemPromptAppend: "STATIC_CODEX_RULES\n\nEXTRA_STATIC_DELTA",
			TurnContext:        "<panel>file_b.go</panel>\n\n<workspace_reverted_notice>foo.go</workspace_reverted_notice>",
		},
		store: store,
	})
	if res2.StopReason != "done" {
		t.Fatalf("turn 2 failed: %+v", res2)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(threadStarts) != 1 {
		t.Fatalf("expected 1 thread/start, got %d", len(threadStarts))
	}
	if len(threadResumes) != 0 {
		t.Fatalf("Turn 2 dynamic/static delta must hot-reuse thread with 0 thread/resume calls, got %d", len(threadResumes))
	}
	if threadStarts[0]["developerInstructions"] != "STATIC_CODEX_RULES" {
		t.Fatalf("thread/start developerInstructions must stay pure static, got %+v", threadStarts[0]["developerInstructions"])
	}
	if len(turnStarts) != 2 {
		t.Fatalf("expected 2 turn/start calls, got %d", len(turnStarts))
	}
	addCtx2, _ := turnStarts[1]["additionalContext"].(map[string]any)
	entry2, _ := addCtx2["plume_instructions_01"].(map[string]any)
	val2, _ := entry2["value"].(string)
	if strings.Contains(val2, "STATIC_CODEX_RULES") {
		t.Fatalf("turn 2 additionalContext must not repeat frozen static prefix: %q", val2)
	}
	for _, want := range []string{"EXTRA_STATIC_DELTA", "file_b.go", "foo.go"} {
		if !strings.Contains(val2, want) {
			t.Fatalf("turn 2 additionalContext missing %q: %q", want, val2)
		}
	}
}
