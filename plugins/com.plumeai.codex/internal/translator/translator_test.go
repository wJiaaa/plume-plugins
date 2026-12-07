// translator_test.go 验证流式思考/正文去重、各类工具卡生命周期、token 计费去重与 256 KiB 载荷预算。
package translator

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func TestTranslatorTextThinkingToolsAndTokenDedup(t *testing.T) {
	var events []pluginapi.EngineTurnEvent
	tr := New(Options{
		Emit: func(ev pluginapi.EngineTurnEvent) error {
			events = append(events, ev)
			return nil
		},
		IgnoredTurnIDs: map[string]bool{"turn-old": true},
	})
	tr.SetExpectedTurnID("turn-1")

	// 旧回合与串扰回合通知必须全部忽略。
	_ = tr.HandleNotification("item/agentMessage/delta", map[string]any{"turnId": "turn-old", "delta": "stale"})
	_ = tr.HandleNotification("item/agentMessage/delta", map[string]any{"turnId": "turn-other", "delta": "foreign"})

	// 流式思考 + 分段 + 正文增量与 completed 去重。
	_ = tr.HandleNotification("item/reasoning/summaryTextDelta", map[string]any{"turnId": "turn-1", "itemId": "r1", "delta": "step 1"})
	_ = tr.HandleNotification("item/reasoning/summaryPartAdded", map[string]any{"turnId": "turn-1", "itemId": "r1"})
	_ = tr.HandleNotification("item/reasoning/summaryTextDelta", map[string]any{"turnId": "turn-1", "itemId": "r1", "delta": "step 2"})
	_ = tr.HandleNotification("item/completed", map[string]any{
		"turnId": "turn-1",
		"item":   map[string]any{"id": "r1", "type": "reasoning", "summary": []any{"step 1", "step 2"}},
	})

	_ = tr.HandleNotification("item/agentMessage/delta", map[string]any{"turnId": "turn-1", "itemId": "m1", "delta": "Hello "})
	_ = tr.HandleNotification("item/completed", map[string]any{
		"turnId": "turn-1",
		"item":   map[string]any{"id": "m1", "type": "agentMessage", "text": "Hello world"},
	})

	// 命令工具 started -> outputDelta (含 ANSI) -> oversized completed 收口。
	_ = tr.HandleNotification("item/started", map[string]any{
		"turnId": "turn-1",
		"item":   map[string]any{"id": "cmd-1", "type": "commandExecution", "command": "/bin/zsh -lc 'echo hi'"},
	})
	_ = tr.HandleNotification("item/commandExecution/outputDelta", map[string]any{
		"turnId": "turn-1", "itemId": "cmd-1", "delta": "\x1b[32mhi\x1b[0m\n",
	})
	_ = tr.HandleOversizedNotification(protocol.OversizedNotification{
		Method: "item/completed", TurnID: "turn-1", ItemID: "cmd-1", ItemStatus: "completed", Length: 999999,
	})

	// 文件新增 -> write 工具卡，tokenUsage 重复发射去重并扣除 cachedInputTokens。
	_ = tr.HandleNotification("item/completed", map[string]any{
		"turnId": "turn-1",
		"item": map[string]any{
			"id":      "fc-1",
			"type":    "fileChange",
			"status":  "completed",
			"changes": []any{map[string]any{"kind": "add", "path": "a.go"}},
		},
	})
	usageParams := map[string]any{
		"turnId": "turn-1",
		"tokenUsage": map[string]any{
			"last": map[string]any{
				"totalTokens":       float64(150),
				"inputTokens":       float64(100),
				"cachedInputTokens": float64(40),
				"outputTokens":      float64(50),
			},
			"total": map[string]any{
				"totalTokens":       float64(150),
				"inputTokens":       float64(100),
				"cachedInputTokens": float64(40),
				"outputTokens":      float64(50),
			},
		},
	}
	_ = tr.HandleNotification("thread/tokenUsage/updated", usageParams)
	_ = tr.HandleNotification("thread/tokenUsage/updated", usageParams) // 重复快照必须去重。

	_ = tr.HandleNotification("turn/completed", map[string]any{
		"turn": map[string]any{"id": "turn-1", "status": "completed"},
	})

	res := tr.BuildResult("", "")
	if res.StopReason != "done" || res.Text != "Hello world" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.Thinking != "step 1\n\nstep 2" {
		t.Fatalf("unexpected thinking: %q", res.Thinking)
	}
	// uncached input = 100 - 40 = 60, cacheRead = 40, output = 50，且重复推送不翻倍。
	if res.InputTokens != 60 || res.CacheReadTokens != 40 || res.OutputTokens != 50 {
		t.Fatalf("unexpected token accounting: in=%d cacheRead=%d out=%d", res.InputTokens, res.CacheReadTokens, res.OutputTokens)
	}

	// 验证命令输出已剥离 ANSI、超限工具卡已收口、新增文件映射为 write 工具。
	var sawAnsiStripped, sawOversizedDone, sawWriteTool bool
	for _, ev := range events {
		if ev.Kind == "tool_output_delta" && ev.ToolCallID == "cmd-1" && ev.ToolOutput == "hi\n" {
			sawAnsiStripped = true
		}
		if ev.Kind == "tool_done" && ev.ToolCallID == "cmd-1" && ev.ToolOutput == oversizedResultOmitted {
			sawOversizedDone = true
		}
		if ev.Kind == "tool_start" && ev.ToolCallID == "fc-1" && ev.ToolName == "write" {
			sawWriteTool = true
		}
	}
	if !sawAnsiStripped || !sawOversizedDone || !sawWriteTool {
		t.Fatalf("missing expected tool events: ansi=%v oversized=%v write=%v", sawAnsiStripped, sawOversizedDone, sawWriteTool)
	}
}

func TestTranslatorPayloadBudgetAndShellUnwrap(t *testing.T) {
	if got, _ := UnwrapShellCommand(`/bin/zsh -lc "echo hello"`); got != "echo hello" {
		t.Fatalf("UnwrapShellCommand got %q", got)
	}
	tr := New(Options{})
	_ = tr.HandleNotification("item/agentMessage/delta", map[string]any{"itemId": "m1", "delta": strings.Repeat("中", 90000)})
	_ = tr.HandleNotification("item/reasoning/summaryTextDelta", map[string]any{"itemId": "r1", "delta": strings.Repeat("思", 90000)})
	res := tr.BuildResult("done", "")
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > maxResultJSONBytes {
		t.Fatalf("EngineTurnResult exceeded budget: %d > %d", len(raw), maxResultJSONBytes)
	}
}
