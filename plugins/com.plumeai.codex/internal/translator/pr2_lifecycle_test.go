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

func TestHookCompletedExtractsEntryDetail(t *testing.T) {
	cases := []struct {
		name string
		run  map[string]any
		want string
	}{
		{
			name: "error entry overrides context and warning alongside statusMessage",
			run: map[string]any{
				"eventName":     "userPromptSubmit",
				"status":        "failed",
				"statusMessage": "Tracking ponytail mode...",
				"entries": []any{
					map[string]any{"kind": "context", "text": "injected ruleset"},
					map[string]any{"kind": "warning", "text": "minor warning"},
					map[string]any{"kind": "error", "text": "plugin contents changed; hook approval required"},
				},
			},
			want: "Codex hook userPromptSubmit failed (Tracking ponytail mode...): plugin contents changed; hook approval required",
		},
		{
			name: "warning entry without statusMessage",
			run: map[string]any{
				"eventName": "sessionStart",
				"status":    "failed",
				"entries": []any{
					map[string]any{"kind": "warning", "text": "hook timed out after 15s"},
				},
			},
			want: "Codex hook sessionStart failed: hook timed out after 15s",
		},
		{
			name: "duplicate statusMessage and error entry not repeated",
			run: map[string]any{
				"eventName":     "PreToolUse",
				"status":        "blocked",
				"statusMessage": "policy denied",
				"entries": []any{
					map[string]any{"kind": "error", "text": "policy denied"},
				},
			},
			want: "Codex hook PreToolUse blocked: policy denied",
		},
		{
			name: "context-only entry falls back to statusMessage",
			run: map[string]any{
				"eventName":     "userPromptSubmit",
				"status":        "failed",
				"statusMessage": "Tracking ponytail mode...",
				"entries": []any{
					map[string]any{"kind": "context", "text": "only context"},
				},
			},
			want: "Codex hook userPromptSubmit failed: Tracking ponytail mode...",
		},
		{
			name: "completed hook produces no warning",
			run: map[string]any{
				"eventName":     "userPromptSubmit",
				"status":        "completed",
				"statusMessage": "Tracking ponytail mode...",
				"entries": []any{
					map[string]any{"kind": "error", "text": "ignored"},
				},
			},
			want: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr := New(Options{})
			if err := tr.HandleNotification("hook/completed", map[string]any{
				"turnId": "t1",
				"run":    tc.run,
			}); err != nil {
				t.Fatalf("HandleNotification returned error: %v", err)
			}
			notices := tr.Notices()
			if tc.want == "" {
				if len(notices) != 0 {
					t.Fatalf("expected no notice, got %+v", notices)
				}
				return
			}
			if len(notices) != 1 || notices[0].Message != tc.want {
				t.Fatalf("expected notice %q, got %+v", tc.want, notices)
			}
		})
	}
}
