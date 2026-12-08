// sleep_item_test.go 验证 Codex 翻译器对 sleep 与 extension(kind=clock.sleep) 项的工具卡翻译与中断态处理。
package translator

import (
	"encoding/json"
	"testing"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func TestTranslateSleepAndClockExtensionItems(t *testing.T) {
	var events []pluginapi.EngineTurnEvent
	tr := New(Options{
		Emit: func(ev pluginapi.EngineTurnEvent) error {
			events = append(events, ev)
			return nil
		},
	})

	// 1. Codex 0.174+ extension(kind=clock.sleep) 正常完成 -> sleep 工具卡。
	if err := tr.HandleNotification("item/started", map[string]any{
		"item": map[string]any{"type": "extension", "kind": "clock.sleep", "id": "slp-1", "durationMs": float64(15000)},
	}); err != nil {
		t.Fatalf("item/started clock.sleep: %v", err)
	}
	if err := tr.HandleNotification("item/completed", map[string]any{
		"item": map[string]any{"type": "extension", "kind": "clock.sleep", "id": "slp-1", "durationMs": float64(15000), "status": "completed"},
	}); err != nil {
		t.Fatalf("item/completed clock.sleep: %v", err)
	}

	// 2. 传统 type=sleep 被用户中断 -> isError=true。
	if err := tr.HandleNotification("item/completed", map[string]any{
		"item": map[string]any{"type": "sleep", "id": "slp-2", "duration_ms": float64(18000), "status": "interrupted"},
	}); err != nil {
		t.Fatalf("item/completed interrupted sleep: %v", err)
	}

	// 3. 非 clock.sleep 的未知 extension 仍静默忽略。
	if err := tr.HandleNotification("item/completed", map[string]any{
		"item": map[string]any{"type": "extension", "kind": "other.noop", "id": "ext-ignore"},
	}); err != nil {
		t.Fatalf("item/completed unknown extension: %v", err)
	}

	var done1, done2 *pluginapi.EngineTurnEvent
	var start1 *pluginapi.EngineTurnEvent
	for i := range events {
		ev := &events[i]
		if ev.ToolCallID == "slp-1" && ev.Kind == "tool_start" {
			start1 = ev
		}
		if ev.ToolCallID == "slp-1" && ev.Kind == "tool_done" {
			done1 = ev
		}
		if ev.ToolCallID == "slp-2" && ev.Kind == "tool_done" {
			done2 = ev
		}
		if ev.ToolCallID == "ext-ignore" {
			t.Fatalf("unexpected event for non-sleep extension: %+v", ev)
		}
	}
	if start1 == nil || start1.ToolName != "sleep" {
		t.Fatalf("expected sleep tool_start for slp-1, got %+v", start1)
	}
	var inp map[string]int
	if err := json.Unmarshal(start1.ToolInput, &inp); err != nil || inp["duration_ms"] != 15000 {
		t.Fatalf("expected duration_ms=15000 in sleep input, got %s", string(start1.ToolInput))
	}
	if done1 == nil || done1.IsError || done1.ToolOutput != "Waited 15s." {
		t.Fatalf("unexpected slp-1 tool_done: %+v", done1)
	}
	if done2 == nil || !done2.IsError || done2.ToolOutput != "Sleep interrupted." {
		t.Fatalf("unexpected slp-2 tool_done: %+v", done2)
	}
}
