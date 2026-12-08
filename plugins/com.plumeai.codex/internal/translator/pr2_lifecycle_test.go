// pr2_lifecycle_test.go 验证 PR-2 turn/completed 闭合挂起工具卡、patchUpdated、model/rerouted 与 hook 告警收集。
package translator

import (
	"testing"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func TestPR2TurnCompletedClosesUnfinishedToolCards(t *testing.T) {
	var events []pluginapi.EngineTurnEvent
	tr := New(Options{
		Emit: func(ev pluginapi.EngineTurnEvent) error {
			events = append(events, ev)
			return nil
		},
	})

	_ = tr.HandleNotification("item/started", map[string]any{
		"turnId": "t1",
		"item": map[string]any{
			"id":        "cmd-1",
			"type":      "commandExecution",
			"command":   "sleep 60",
			"processId": "proc-1",
		},
	})
	_ = tr.HandleNotification("item/started", map[string]any{
		"turnId": "t1",
		"item": map[string]any{
			"id":      "fc-1",
			"type":    "fileChange",
			"changes": []any{map[string]any{"path": "/repo/a.go", "kind": "update"}},
		},
	})
	_ = tr.HandleNotification("turn/completed", map[string]any{
		"turnId": "t1",
		"turn":   map[string]any{"id": "t1", "status": "interrupted"},
	})

	doneByID := map[string]pluginapi.EngineTurnEvent{}
	for _, ev := range events {
		if ev.Kind == "tool_done" {
			doneByID[ev.ToolCallID] = ev
		}
	}
	if ev, ok := doneByID["cmd-1"]; !ok || !ev.IsError {
		t.Fatalf("expected unfinished commandExecution closed with isError=true, got %+v", doneByID)
	}
	if ev, ok := doneByID["fc-1"]; !ok || !ev.IsError {
		t.Fatalf("expected unfinished fileChange closed with isError=true, got %+v", doneByID)
	}
}

func TestPR2PatchUpdatedModelReroutedAndHookNotices(t *testing.T) {
	var events []pluginapi.EngineTurnEvent
	var reroutedTo string
	tr := New(Options{
		Emit: func(ev pluginapi.EngineTurnEvent) error {
			events = append(events, ev)
			return nil
		},
		OnModelRerouted: func(_, toModel, _ string) {
			reroutedTo = toModel
		},
	})

	_ = tr.HandleNotification("item/fileChange/patchUpdated", map[string]any{
		"turnId": "t1",
		"itemId": "fc-2",
		"changes": []any{
			map[string]any{"path": "/repo/main.go", "kind": "update", "diff": "+x"},
		},
	})
	_ = tr.HandleNotification("model/rerouted", map[string]any{
		"turnId":    "t1",
		"fromModel": "gpt-5-codex",
		"toModel":   "gpt-5.4-codex",
		"reason":    "capacity",
	})
	_ = tr.HandleNotification("hook/completed", map[string]any{
		"turnId": "t1",
		"run": map[string]any{
			"eventName":     "PreToolUse",
			"status":        "blocked",
			"statusMessage": "policy denied",
		},
	})
	_ = tr.HandleNotification("configWarning", map[string]any{
		"summary": "Deprecated option foo",
	})

	if reroutedTo != "gpt-5.4-codex" || tr.ReroutedModel != "gpt-5.4-codex" {
		t.Fatalf("expected rerouted model gpt-5.4-codex, got cb=%q field=%q", reroutedTo, tr.ReroutedModel)
	}
	notices := tr.Notices()
	if len(notices) != 3 {
		t.Fatalf("expected 3 structured notices (reroute + hook + configWarning), got %+v", notices)
	}
	foundStart := 0
	for _, ev := range events {
		if ev.Kind == "tool_start" && ev.ToolCallID == "fc-2" {
			foundStart++
		}
	}
	if foundStart != 1 {
		t.Fatalf("expected exactly 1 tool_start on first patchUpdated for fc-2, got %d (%+v)", foundStart, events)
	}
	// 工具完成后迟到的 patchUpdated 不得复活已闭合卡片。
	_ = tr.HandleNotification("item/completed", map[string]any{
		"turnId": "t1",
		"item":   map[string]any{"id": "fc-2", "type": "fileChange", "status": "completed"},
	})
	beforeLate := len(events)
	_ = tr.HandleNotification("item/fileChange/patchUpdated", map[string]any{
		"turnId":  "t1",
		"itemId":  "fc-2",
		"changes": []any{map[string]any{"path": "/repo/main.go", "kind": "update", "diff": "+late"}},
	})
	if len(events) != beforeLate {
		t.Fatalf("late patchUpdated after item/completed must not emit new events, got %+v", events[beforeLate:])
	}
	// ResetForContinuation 必须清空 LastError。
	tr.LastError = &TurnError{Message: "transient error"}
	tr.ResetForContinuation("t1")
	if tr.LastError != nil {
		t.Fatalf("ResetForContinuation must clear LastError, got %+v", tr.LastError)
	}
}
