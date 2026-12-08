// subagents_test.go 验证 Codex 原生 collabAgentToolCall、subAgentActivity 与子线程通知流统一翻译为 subagent 事件。
package translator

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func TestCodexNativeSubagentLifecycleFromCollabAndChildNotifications(t *testing.T) {
	var events []pluginapi.EngineTurnEvent
	tr := New(Options{
		Emit: func(ev pluginapi.EngineTurnEvent) error {
			events = append(events, ev)
			return nil
		},
	})

	// 1. 父线程 spawnAgent 派发子线程。
	if err := tr.HandleNotification("item/completed", map[string]any{
		"item": map[string]any{
			"id":                "call_spawn_1",
			"type":              "collabAgentToolCall",
			"tool":              "spawnAgent",
			"status":            "completed",
			"prompt":            "Inspect mcpbridge initialization\nReport findings.",
			"model":             "gpt-5.4",
			"reasoningEffort":   "medium",
			"receiverThreadIds": []any{"thr-child-1"},
			"agentsStates": map[string]any{
				"thr-child-1": map[string]any{"status": "running"},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 2. 子线程 thread/started 补齐角色/昵称 + 执行命令 + 输出消息 + subAgentActivity。
	_ = tr.HandleChildNotification("thr-child-1", "thread/started", map[string]any{
		"thread": map[string]any{
			"id":            "thr-child-1",
			"agentNickname": "Gauss",
			"agentRole":     "explorer",
		},
	})
	_ = tr.HandleChildNotification("thr-child-1", "item/started", map[string]any{
		"item": map[string]any{
			"id":      "cmd-1",
			"type":    "commandExecution",
			"command": []any{"/bin/zsh", "-lc", "rg handleInitialize internal/"},
		},
	})
	_ = tr.HandleChildNotification("thr-child-1", "item/completed", map[string]any{
		"item": map[string]any{
			"id":   "msg-1",
			"type": "agentMessage",
			"text": "Found handleInitialize in protocol.go.",
		},
	})
	_ = tr.HandleNotification("item/updated", map[string]any{
		"item": map[string]any{
			"id":       "act-1",
			"type":     "subAgentActivity",
			"threadId": "thr-child-1",
			"activity": "Summarizing findings",
			"status":   "running",
		},
	})

	// 3. 父线程 wait 收到终态与最终回复。
	if err := tr.HandleNotification("item/completed", map[string]any{
		"item": map[string]any{
			"id":                "call_wait_1",
			"type":              "collabAgentToolCall",
			"tool":              "wait",
			"status":            "completed",
			"receiverThreadIds": []any{"thr-child-1"},
			"agentsStates": map[string]any{
				"thr-child-1": map[string]any{
					"status":  "completed",
					"message": "Found handleInitialize in protocol.go.",
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	var sawCollabRaw, sawSubagentStart, sawDeltaCmd, sawDeltaAct, sawDone bool
	var doneEvent pluginapi.EngineTurnEvent
	for _, ev := range events {
		if ev.ToolName == "collab_agent" {
			sawCollabRaw = true
		}
		if ev.ToolName == "subagent" && ev.ToolCallID == "subagent-thr-child-1" {
			if ev.Kind == "tool_start" {
				sawSubagentStart = true
			}
			if ev.Kind == "tool_output_delta" && strings.Contains(ev.ToolOutput, "rg handleInitialize") {
				sawDeltaCmd = true
			}
			if ev.Kind == "tool_output_delta" && strings.Contains(ev.ToolOutput, "Summarizing findings") {
				sawDeltaAct = true
			}
			if ev.Kind == "tool_done" {
				sawDone = true
				doneEvent = ev
			}
		}
	}
	if sawCollabRaw {
		t.Fatalf("expected spawnAgent/wait with receivers not to emit duplicate collab_agent cards, events=%+v", events)
	}
	if !sawSubagentStart || !sawDeltaCmd || !sawDeltaAct || !sawDone {
		t.Fatalf("missing subagent events: start=%v cmd=%v act=%v done=%v events=%+v",
			sawSubagentStart, sawDeltaCmd, sawDeltaAct, sawDone, events)
	}
	if doneEvent.IsError || doneEvent.ToolOutput != "Found handleInitialize in protocol.go." {
		t.Fatalf("unexpected subagent done event: %+v", doneEvent)
	}
	var in map[string]any
	if err := json.Unmarshal(doneEvent.ToolInput, &in); err != nil {
		t.Fatal(err)
	}
	if in["provider"] != "codex" || in["agent"] != "explorer" || in["model"] != "gpt-5.4" || in["toolCalls"] != float64(1) {
		t.Fatalf("unexpected subagent done toolInput: %+v", in)
	}
}

func TestCloseUnfinishedToolsClosesRunningCodexSubagents(t *testing.T) {
	var events []pluginapi.EngineTurnEvent
	tr := New(Options{
		Emit: func(ev pluginapi.EngineTurnEvent) error {
			events = append(events, ev)
			return nil
		},
	})
	_ = tr.HandleNotification("item/completed", map[string]any{
		"item": map[string]any{
			"id":                "call_spawn_2",
			"type":              "collabAgentToolCall",
			"tool":              "spawnAgent",
			"status":            "completed",
			"prompt":            "Long background scan",
			"receiverThreadIds": []any{"thr-bg-1"},
			"agentsStates":      map[string]any{"thr-bg-1": map[string]any{"status": "running"}},
		},
	})
	if err := tr.CloseUnfinishedTools(true, nil); err != nil {
		t.Fatal(err)
	}
	var done *pluginapi.EngineTurnEvent
	for i := range events {
		if events[i].Kind == "tool_done" && events[i].ToolCallID == "subagent-thr-bg-1" {
			done = &events[i]
		}
	}
	if done == nil {
		t.Fatalf("expected unfinished subagent closed on abort, events=%+v", events)
	}
	var in map[string]any
	_ = json.Unmarshal(done.ToolInput, &in)
	if in["status"] != "stopped" {
		t.Fatalf("expected stopped status on aborted turn, got %+v", in)
	}
}
