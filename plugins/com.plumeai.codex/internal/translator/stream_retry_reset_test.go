// stream_retry_reset_test.go 覆盖显式重试、Codex 0.178+ 静默重试、耗尽保残文、空白门槛、steer 与 async 护栏回归测试。
package translator

import (
	"strings"
	"testing"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

// replayStreamEvents 模拟 Plume 宿主 TurnAcc 对单步流事件的聚合（含 tool 切步与 reset 守卫），返回每步最终正文与思考。
func replayStreamEvents(events []pluginapi.EngineTurnEvent) (stepsText []string, stepsThinking []string, resetCount int) {
	var curText, curThink strings.Builder
	hasTools := false
	flush := func() {
		if curText.Len() == 0 && curThink.Len() == 0 && !hasTools {
			return
		}
		stepsText = append(stepsText, curText.String())
		stepsThinking = append(stepsThinking, curThink.String())
		curText.Reset()
		curThink.Reset()
		hasTools = false
	}
	for _, ev := range events {
		switch ev.Kind {
		case "text":
			if hasTools {
				flush()
			}
			curText.WriteString(ev.Text)
		case "thinking":
			if hasTools {
				flush()
			}
			curThink.WriteString(ev.Text)
		case "tool_use_start", "tool_start", "tool_done":
			hasTools = true
		case "reset":
			resetCount++
			if !hasTools {
				curText.Reset()
				curThink.Reset()
			}
		}
	}
	flush()
	return stepsText, stepsThinking, resetCount
}

func TestCodexExplicitRetryLazyResetAndExhaustedPreservation(t *testing.T) {
	t.Run("explicit_retry_discards_abandoned_draft_on_next_attempt", func(t *testing.T) {
		var events []pluginapi.EngineTurnEvent
		tr := New(Options{Emit: func(ev pluginapi.EngineTurnEvent) error {
			events = append(events, ev)
			return nil
		}})
		tr.SetExpectedTurnID("turn-1")

		_ = tr.HandleNotification("item/started", map[string]any{
			"turnId": "turn-1",
			"item":   map[string]any{"id": "draft-1", "type": "agentMessage", "phase": "final_answer"},
		})
		_ = tr.HandleNotification("item/agentMessage/delta", map[string]any{
			"turnId": "turn-1", "itemId": "draft-1", "delta": "# 第六讲\n- **启动时，从 T₁ 的前沿开始。",
		})
		_ = tr.HandleNotification("error", map[string]any{
			"turnId":    "turn-1",
			"willRetry": true,
			"error": map[string]any{
				"message":        "Reconnecting... 1/5",
				"codexErrorInfo": map[string]any{"responseStreamDisconnected": map[string]any{}},
			},
		})
		// 仅收到 willRetry 时不可提前清屏。
		for _, ev := range events {
			if ev.Kind == "reset" {
				t.Fatalf("reset must be lazy and not fire immediately on willRetry: %+v", events)
			}
		}

		_ = tr.HandleNotification("item/started", map[string]any{
			"turnId": "turn-1",
			"item":   map[string]any{"id": "final-1", "type": "agentMessage", "phase": "final_answer"},
		})
		_ = tr.HandleNotification("item/agentMessage/delta", map[string]any{
			"turnId": "turn-1", "itemId": "final-1", "delta": "# 第六讲\n完整讲解。",
		})
		_ = tr.HandleNotification("item/completed", map[string]any{
			"turnId": "turn-1",
			"item":   map[string]any{"id": "final-1", "type": "agentMessage", "phase": "final_answer", "text": "# 第六讲\n完整讲解。"},
		})
		_ = tr.HandleNotification("turn/completed", map[string]any{
			"turn": map[string]any{"id": "turn-1", "status": "completed"},
		})

		stepsText, _, resets := replayStreamEvents(events)
		if resets != 1 {
			t.Fatalf("expected exactly 1 reset, got %d (%+v)", resets, events)
		}
		if len(stepsText) != 1 || stepsText[0] != "# 第六讲\n完整讲解。" {
			t.Fatalf("expected only final reply, got %#v", stepsText)
		}
		if res := tr.BuildResult("", ""); res.Text != "# 第六讲\n完整讲解。" {
			t.Fatalf("BuildResult.Text must match final reply, got %q", res.Text)
		}
	})

	t.Run("explicit_retry_exhausted_preserves_partial_reply", func(t *testing.T) {
		var events []pluginapi.EngineTurnEvent
		tr := New(Options{Emit: func(ev pluginapi.EngineTurnEvent) error {
			events = append(events, ev)
			return nil
		}})
		tr.SetExpectedTurnID("turn-1")

		_ = tr.HandleNotification("item/started", map[string]any{
			"turnId": "turn-1",
			"item":   map[string]any{"id": "draft-1", "type": "agentMessage"},
		})
		_ = tr.HandleNotification("item/agentMessage/delta", map[string]any{
			"turnId": "turn-1", "itemId": "draft-1", "delta": "Partial reply before drop",
		})
		_ = tr.HandleNotification("error", map[string]any{
			"turnId":    "turn-1",
			"willRetry": true,
			"error":     map[string]any{"message": "Reconnecting... 1/5"},
		})
		_ = tr.HandleNotification("turn/completed", map[string]any{
			"turn": map[string]any{"id": "turn-1", "status": "failed", "error": map[string]any{"message": "stream disconnected"}},
		})

		stepsText, _, resets := replayStreamEvents(events)
		if resets != 0 {
			t.Fatalf("exhausted retry must not emit reset, got %d", resets)
		}
		if len(stepsText) != 1 || stepsText[0] != "Partial reply before drop" {
			t.Fatalf("partial reply must be preserved on exhausted failure, got %#v", stepsText)
		}
	})
}

func TestCodexSilentRetryReplacementAndWhitespaceGuards(t *testing.T) {
	for _, tc := range []struct {
		name        string
		withStarted bool
	}{
		{name: "silent_retry_with_item_started", withStarted: true},
		{name: "silent_retry_delta_only", withStarted: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var events []pluginapi.EngineTurnEvent
			tr := New(Options{Emit: func(ev pluginapi.EngineTurnEvent) error {
				events = append(events, ev)
				return nil
			}})
			tr.SetExpectedTurnID("turn-1")

			_ = tr.HandleNotification("item/started", map[string]any{
				"turnId": "turn-1",
				"item":   map[string]any{"id": "draft-1", "type": "agentMessage"},
			})
			_ = tr.HandleNotification("item/agentMessage/delta", map[string]any{
				"turnId": "turn-1", "itemId": "draft-1", "delta": "Abandoned draft",
			})
			if tc.withStarted {
				_ = tr.HandleNotification("item/started", map[string]any{
					"turnId": "turn-1",
					"item":   map[string]any{"id": "retry-1", "type": "agentMessage"},
				})
			}
			_ = tr.HandleNotification("item/agentMessage/delta", map[string]any{
				"turnId": "turn-1", "itemId": "retry-1", "delta": "Replacement answer",
			})
			_ = tr.HandleNotification("item/completed", map[string]any{
				"turnId": "turn-1",
				"item":   map[string]any{"id": "retry-1", "type": "agentMessage", "text": "Replacement answer"},
			})

			stepsText, _, resets := replayStreamEvents(events)
			if resets != 1 {
				t.Fatalf("expected 1 reset for silent retry, got %d", resets)
			}
			if len(stepsText) != 1 || stepsText[0] != "Replacement answer" {
				t.Fatalf("expected only Replacement answer, got %#v", stepsText)
			}
		})
	}

	t.Run("whitespace_only_or_empty_retry_does_not_overwrite_partial_draft", func(t *testing.T) {
		var events []pluginapi.EngineTurnEvent
		tr := New(Options{Emit: func(ev pluginapi.EngineTurnEvent) error {
			events = append(events, ev)
			return nil
		}})
		tr.SetExpectedTurnID("turn-1")

		_ = tr.HandleNotification("item/started", map[string]any{
			"turnId": "turn-1",
			"item":   map[string]any{"id": "draft-1", "type": "agentMessage"},
		})
		_ = tr.HandleNotification("item/agentMessage/delta", map[string]any{
			"turnId": "turn-1", "itemId": "draft-1", "delta": "Incomplete 1",
		})
		_ = tr.HandleNotification("item/started", map[string]any{
			"turnId": "turn-1",
			"item":   map[string]any{"id": "draft-2", "type": "agentMessage"},
		})
		_ = tr.HandleNotification("item/agentMessage/delta", map[string]any{
			"turnId": "turn-1", "itemId": "draft-2", "delta": "\n  ",
		})
		_ = tr.HandleNotification("item/completed", map[string]any{
			"turnId": "turn-1",
			"item":   map[string]any{"id": "draft-2", "type": "agentMessage", "text": ""},
		})
		_ = tr.HandleNotification("turn/completed", map[string]any{
			"turn": map[string]any{"id": "turn-1", "status": "interrupted"},
		})

		stepsText, _, resets := replayStreamEvents(events)
		if resets != 0 {
			t.Fatalf("whitespace/empty retry must not reset valid partial draft, got resets=%d", resets)
		}
		if len(stepsText) != 1 || stepsText[0] != "Incomplete 1" {
			t.Fatalf("expected Incomplete 1 preserved verbatim, got %#v", stepsText)
		}
	})

	t.Run("leading_whitespace_then_real_text_triggers_reset_and_preserves_new_content", func(t *testing.T) {
		var events []pluginapi.EngineTurnEvent
		tr := New(Options{Emit: func(ev pluginapi.EngineTurnEvent) error {
			events = append(events, ev)
			return nil
		}})
		tr.SetExpectedTurnID("turn-1")

		_ = tr.HandleNotification("item/agentMessage/delta", map[string]any{
			"turnId": "turn-1", "itemId": "draft-1", "delta": "Old draft",
		})
		_ = tr.HandleNotification("item/agentMessage/delta", map[string]any{
			"turnId": "turn-1", "itemId": "draft-2", "delta": "\n",
		})
		_ = tr.HandleNotification("item/agentMessage/delta", map[string]any{
			"turnId": "turn-1", "itemId": "draft-2", "delta": "New reply",
		})
		_ = tr.HandleNotification("item/completed", map[string]any{
			"turnId": "turn-1",
			"item":   map[string]any{"id": "draft-2", "type": "agentMessage", "text": "\nNew reply"},
		})

		stepsText, _, resets := replayStreamEvents(events)
		if resets != 1 || len(stepsText) != 1 || stepsText[0] != "\nNew reply" {
			t.Fatalf("expected resets=1 and '\\nNew reply', got resets=%d steps=%#v", resets, stepsText)
		}
	})
}

func TestCodexRetryPreservesCommentaryToolsSteerAsyncOversizedAndReasoning(t *testing.T) {
	t.Run("preserves_completed_commentary_in_same_step_without_tools", func(t *testing.T) {
		var events []pluginapi.EngineTurnEvent
		tr := New(Options{Emit: func(ev pluginapi.EngineTurnEvent) error {
			events = append(events, ev)
			return nil
		}})
		tr.SetExpectedTurnID("turn-1")

		_ = tr.HandleNotification("item/completed", map[string]any{
			"turnId": "turn-1",
			"item":   map[string]any{"id": "c-1", "type": "agentMessage", "phase": "commentary", "text": "Checking files."},
		})
		_ = tr.HandleNotification("item/agentMessage/delta", map[string]any{
			"turnId": "turn-1", "itemId": "draft-1", "delta": "Broken partial",
		})
		_ = tr.HandleNotification("error", map[string]any{
			"turnId": "turn-1", "willRetry": true, "error": map[string]any{"message": "Reconnecting... 1/5"},
		})
		_ = tr.HandleNotification("item/agentMessage/delta", map[string]any{
			"turnId": "turn-1", "itemId": "final-1", "delta": "Final answer",
		})
		_ = tr.HandleNotification("item/completed", map[string]any{
			"turnId": "turn-1",
			"item":   map[string]any{"id": "final-1", "type": "agentMessage", "phase": "final_answer", "text": "Final answer"},
		})

		stepsText, _, resets := replayStreamEvents(events)
		if resets != 1 || len(stepsText) != 1 || stepsText[0] != "Checking files.\n\nFinal answer" {
			t.Fatalf("expected commentary preserved with final answer, got resets=%d steps=%#v", resets, stepsText)
		}
	})

	t.Run("post_tool_retry_has_no_leading_newlines_and_no_commentary_replay", func(t *testing.T) {
		var events []pluginapi.EngineTurnEvent
		tr := New(Options{Emit: func(ev pluginapi.EngineTurnEvent) error {
			events = append(events, ev)
			return nil
		}})
		tr.SetExpectedTurnID("turn-1")

		_ = tr.HandleNotification("item/completed", map[string]any{
			"turnId": "turn-1",
			"item":   map[string]any{"id": "c-1", "type": "agentMessage", "phase": "commentary", "text": "核对电路图。"},
		})
		_ = tr.HandleNotification("item/started", map[string]any{
			"turnId": "turn-1",
			"item":   map[string]any{"id": "cmd-1", "type": "commandExecution", "command": "ls"},
		})
		_ = tr.HandleNotification("item/completed", map[string]any{
			"turnId": "turn-1",
			"item":   map[string]any{"id": "cmd-1", "type": "commandExecution", "status": "completed", "output": "ok"},
		})
		_ = tr.HandleNotification("item/agentMessage/delta", map[string]any{
			"turnId": "turn-1", "itemId": "draft-1", "delta": "# 第六讲\n- **半截",
		})
		_ = tr.HandleNotification("item/agentMessage/delta", map[string]any{
			"turnId": "turn-1", "itemId": "final-1", "delta": "# 第六讲\n完整版",
		})
		_ = tr.HandleNotification("item/completed", map[string]any{
			"turnId": "turn-1",
			"item":   map[string]any{"id": "final-1", "type": "agentMessage", "phase": "final_answer", "text": "# 第六讲\n完整版"},
		})

		stepsText, _, resets := replayStreamEvents(events)
		if resets != 1 {
			t.Fatalf("expected 1 reset, got %d", resets)
		}
		if len(stepsText) != 2 || stepsText[0] != "核对电路图。" || stepsText[1] != "# 第六讲\n完整版" {
			t.Fatalf("expected clean 2 steps without leading newlines or commentary replay, got %#v", stepsText)
		}
	})

	t.Run("steer_userMessage_prevents_discarding_cut_off_reply", func(t *testing.T) {
		var events []pluginapi.EngineTurnEvent
		tr := New(Options{Emit: func(ev pluginapi.EngineTurnEvent) error {
			events = append(events, ev)
			return nil
		}})
		tr.SetExpectedTurnID("turn-1")

		_ = tr.HandleNotification("item/started", map[string]any{
			"turnId": "turn-1",
			"item":   map[string]any{"id": "cut-1", "type": "agentMessage"},
		})
		_ = tr.HandleNotification("item/agentMessage/delta", map[string]any{
			"turnId": "turn-1", "itemId": "cut-1", "delta": "假设指令存",
		})
		_ = tr.HandleNotification("item/started", map[string]any{
			"turnId": "turn-1",
			"item":   map[string]any{"id": "steer-user", "type": "userMessage", "content": []any{}},
		})
		_ = tr.HandleNotification("item/completed", map[string]any{
			"turnId": "turn-1",
			"item":   map[string]any{"id": "steer-user", "type": "userMessage", "content": []any{}},
		})
		_ = tr.HandleNotification("item/started", map[string]any{
			"turnId": "turn-1",
			"item":   map[string]any{"id": "next-1", "type": "agentMessage"},
		})
		_ = tr.HandleNotification("item/agentMessage/delta", map[string]any{
			"turnId": "turn-1", "itemId": "next-1", "delta": "精简版讲解",
		})

		stepsText, _, resets := replayStreamEvents(events)
		if resets != 0 {
			t.Fatalf("steer must never reset cut-off reply, got resets=%d", resets)
		}
		if len(stepsText) != 1 || !strings.Contains(stepsText[0], "假设指令存") || !strings.Contains(stepsText[0], "精简版讲解") {
			t.Fatalf("expected both pre-steer and post-steer text preserved, got %#v", stepsText)
		}
	})

	t.Run("async_delivery_does_not_supersede_active_reply", func(t *testing.T) {
		var events []pluginapi.EngineTurnEvent
		tr := New(Options{Emit: func(ev pluginapi.EngineTurnEvent) error {
			events = append(events, ev)
			return nil
		}})
		tr.SetExpectedTurnID("turn-1")

		_ = tr.HandleNotification("item/started", map[string]any{
			"turnId": "turn-1",
			"item":   map[string]any{"id": "ans-1", "type": "agentMessage"},
		})
		_ = tr.HandleNotification("item/agentMessage/delta", map[string]any{
			"turnId": "turn-1", "itemId": "ans-1", "delta": "Model prefix",
		})
		_ = tr.HandleNotification("item/started", map[string]any{
			"turnId": "turn-1",
			"item":   map[string]any{"id": "async-1", "type": "agentMessage", "delivery": "async"},
		})
		_ = tr.HandleNotification("item/completed", map[string]any{
			"turnId": "turn-1",
			"item":   map[string]any{"id": "async-1", "type": "agentMessage", "delivery": "async", "text": "Async note"},
		})
		_ = tr.HandleNotification("item/agentMessage/delta", map[string]any{
			"turnId": "turn-1", "itemId": "ans-1", "delta": " and suffix",
		})
		_ = tr.HandleNotification("item/completed", map[string]any{
			"turnId": "turn-1",
			"item":   map[string]any{"id": "ans-1", "type": "agentMessage", "text": "Model prefix and suffix"},
		})

		_, _, resets := replayStreamEvents(events)
		if resets != 0 {
			t.Fatalf("async delivery must not trigger reset, got resets=%d", resets)
		}
	})

	t.Run("oversized_agentMessage_completed_is_committed_not_discarded", func(t *testing.T) {
		var events []pluginapi.EngineTurnEvent
		tr := New(Options{Emit: func(ev pluginapi.EngineTurnEvent) error {
			events = append(events, ev)
			return nil
		}})
		tr.SetExpectedTurnID("turn-1")

		_ = tr.HandleNotification("item/agentMessage/delta", map[string]any{
			"turnId": "turn-1", "itemId": "big-1", "delta": "Huge completed text",
		})
		_ = tr.HandleOversizedNotification(protocol.OversizedNotification{
			Method: "item/completed", TurnID: "turn-1", ItemID: "big-1", ItemType: "agentMessage", Length: 999999,
		})
		_ = tr.HandleNotification("item/agentMessage/delta", map[string]any{
			"turnId": "turn-1", "itemId": "follow-2", "delta": "Follow-up note",
		})

		stepsText, _, resets := replayStreamEvents(events)
		if resets != 0 {
			t.Fatalf("oversized completed agentMessage must not be treated as abandoned, got resets=%d", resets)
		}
		if len(stepsText) != 1 || stepsText[0] != "Huge completed text\n\nFollow-up note" {
			t.Fatalf("expected both committed messages preserved, got %#v", stepsText)
		}
	})

	t.Run("explicit_retry_resets_abandoned_reasoning_while_silent_multi_reasoning_stays", func(t *testing.T) {
		var events []pluginapi.EngineTurnEvent
		tr := New(Options{Emit: func(ev pluginapi.EngineTurnEvent) error {
			events = append(events, ev)
			return nil
		}})
		tr.SetExpectedTurnID("turn-1")

		// 静默多条 reasoning 不互相覆盖。
		_ = tr.HandleNotification("item/reasoning/summaryTextDelta", map[string]any{
			"turnId": "turn-1", "itemId": "r-1", "delta": "first thought",
		})
		_ = tr.HandleNotification("item/reasoning/summaryTextDelta", map[string]any{
			"turnId": "turn-1", "itemId": "r-2", "delta": "second thought",
		})
		if _, _, resets := replayStreamEvents(events); resets != 0 {
			t.Fatalf("silent second reasoning must not reset first reasoning, got resets=%d", resets)
		}

		// 显式 willRetry 后，新采样（无论先吐 thinking 还是 text）必须清空未完成的旧 thinking。
		_ = tr.HandleNotification("error", map[string]any{
			"turnId": "turn-1", "willRetry": true, "error": map[string]any{"message": "Reconnecting... 1/5"},
		})
		_ = tr.HandleNotification("item/reasoning/summaryTextDelta", map[string]any{
			"turnId": "turn-1", "itemId": "r-3", "delta": "fresh thought",
		})
		_ = tr.HandleNotification("item/agentMessage/delta", map[string]any{
			"turnId": "turn-1", "itemId": "m-3", "delta": "fresh reply",
		})

		stepsText, stepsThinking, resets := replayStreamEvents(events)
		if resets != 1 {
			t.Fatalf("expected 1 reset after explicit retry reasoning replacement, got %d", resets)
		}
		if len(stepsThinking) != 1 || stepsThinking[0] != "fresh thought" {
			t.Fatalf("expected only fresh thought after reset, got %#v", stepsThinking)
		}
		if len(stepsText) != 1 || stepsText[0] != "fresh reply" {
			t.Fatalf("expected only fresh reply after reset, got %#v", stepsText)
		}
	})
}
