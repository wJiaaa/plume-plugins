package translator

import (
	"encoding/json"
	"testing"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/bridge"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func TestTranslatorFullTurnStreamAndToolPartialDiff(t *testing.T) {
	var emitted []pluginapi.EngineTurnEvent
	tr := New(Options{
		ContextWindow: 200000,
		Emit: func(ev pluginapi.EngineTurnEvent) error {
			emitted = append(emitted, ev)
			return nil
		},
	})

	feed := func(raw string) {
		var hdr struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal([]byte(raw), &hdr); err != nil {
			t.Fatalf("unmarshal test event: %v", err)
		}
		if err := tr.HandleEvent(protocol.RawEvent{Type: hdr.Type, Raw: json.RawMessage(raw)}); err != nil {
			t.Fatalf("HandleEvent(%s): %v", hdr.Type, err)
		}
	}

	feed(`{"type":"turn_start"}`)
	feed(`{"type":"message_start","message":{"role":"assistant"}}`)
	feed(`{"type":"message_update","usage":{"input":1200,"output":20,"cacheRead":300,"cacheWrite":100,"totalTokens":1620},"assistantMessageEvent":{"type":"thinking_delta","contentIndex":0,"delta":"Let me check."}}`)
	feed(`{"type":"message_update","assistantMessageEvent":{"type":"toolcall_start","contentIndex":1,"id":"call-1","toolName":"bash"}}`)
	feed(`{"type":"message_update","assistantMessageEvent":{"type":"toolcall_delta","contentIndex":1,"delta":"{\"command\":\"ls\"}"}}`)
	feed(`{"type":"message_end","message":{"role":"assistant","usage":{"input":1200,"output":50,"cacheRead":300,"cacheWrite":100,"totalTokens":1650}}}`)
	feed(`{"type":"tool_execution_start","toolCallId":"call-1","toolName":"bash","args":{"command":"ls"}}`)
	feed(`{"type":"tool_execution_update","toolCallId":"call-1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"line1\n"}]}}`)
	feed(`{"type":"tool_execution_update","toolCallId":"call-1","toolName":"bash","partialResult":{"content":[{"type":"text","text":"line1\nline2\n"}]}}`)
	feed(`{"type":"tool_execution_end","toolCallId":"call-1","toolName":"bash","result":{"content":[{"type":"text","text":"line1\nline2\n"}]},"isError":false}`)

	if err := tr.EmitBridgeFileEvent(bridge.FileEvent{
		Kind:          "file_changed",
		ToolCallID:    "call-edit",
		DiffPath:      "/tmp/demo.go",
		DiffOld:       "old",
		DiffNew:       "new",
		PreImageState: "present",
	}); err != nil {
		t.Fatalf("EmitBridgeFileEvent: %v", err)
	}

	feed(`{"type":"turn_start"}`)
	feed(`{"type":"message_start","message":{"role":"assistant"}}`)
	feed(`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"All done."}}`)
	feed(`{"type":"message_end","message":{"role":"assistant","usage":{"input":1400,"output":30,"cacheRead":400,"cacheWrite":0,"totalTokens":1830}}}`)
	feed(`{"type":"auto_retry_start","attempt":1,"maxAttempts":3,"delayMs":1500,"errorMessage":"529 overloaded"}`)
	feed(`{"type":"compaction_end","reason":"threshold","result":{"summary":"Condensed summary"}}`)
	feed(`{"type":"agent_settled","aborted":false}`)

	if !tr.Settled() || tr.SettledAborted() {
		t.Fatalf("expected settled non-aborted state")
	}

	res := tr.Finalize(false, "")
	if res.StopReason != "done" || res.Text != "All done." || res.Thinking != "Let me check." {
		t.Fatalf("unexpected final result: %+v", res)
	}
	if res.InputTokens != 2600 || res.OutputTokens != 80 || res.CacheReadTokens != 700 || res.CacheWriteTokens != 100 {
		t.Fatalf("unexpected aggregated usage: %+v", res)
	}

	var toolDeltas []string
	var sawStepStart, sawFileChanged, sawRetry, sawCompaction, sawContext bool
	for _, ev := range emitted {
		switch ev.Kind {
		case "tool_output_delta":
			toolDeltas = append(toolDeltas, ev.ToolOutput)
		case "step_start":
			sawStepStart = true
		case "file_changed":
			sawFileChanged = ev.DiffPath == "/tmp/demo.go" && ev.DiffNew == "new"
		case "retry":
			sawRetry = ev.Attempt == 1 && ev.RetryAfterMs == 1500
		case "compaction":
			sawCompaction = ev.Text == "Condensed summary"
		case "context_estimate":
			sawContext = ev.WindowTokens == 200000 && ev.UsedTokens > 0
		}
	}
	if len(toolDeltas) != 2 || toolDeltas[0] != "line1\n" || toolDeltas[1] != "line2\n" {
		t.Fatalf("expected incremental tool_output_delta diff, got %#v", toolDeltas)
	}
	if !sawStepStart || !sawFileChanged || !sawRetry || !sawCompaction || !sawContext {
		t.Fatalf("missing expected translated events: step=%v file=%v retry=%v compact=%v ctx=%v",
			sawStepStart, sawFileChanged, sawRetry, sawCompaction, sawContext)
	}
}

func TestTranslatorThirdPartyUnknownToolPassthrough(t *testing.T) {
	var emitted []pluginapi.EngineTurnEvent
	tr := New(Options{
		Emit: func(ev pluginapi.EngineTurnEvent) error {
			emitted = append(emitted, ev)
			return nil
		},
	})
	for _, raw := range []string{
		`{"type":"tool_execution_start","toolCallId":"ext-1","toolName":"magpie_query_vault","args":{"query":"auth"}}`,
		`{"type":"tool_execution_update","toolCallId":"ext-1","toolName":"magpie_query_vault","partialResult":{"content":[{"type":"text","text":"hit 1\n"}]}}`,
		`{"type":"tool_execution_end","toolCallId":"ext-1","toolName":"magpie_query_vault","result":{"content":[{"type":"text","text":"hit 1\nhit 2"}]},"isError":false}`,
		`{"type":"agent_settled","aborted":false}`,
	} {
		var hdr struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal([]byte(raw), &hdr)
		if err := tr.HandleEvent(protocol.RawEvent{Type: hdr.Type, Raw: json.RawMessage(raw)}); err != nil {
			t.Fatalf("HandleEvent: %v", err)
		}
	}
	if len(emitted) != 3 {
		t.Fatalf("expected 3 tool events for unknown extension tool, got %d: %+v", len(emitted), emitted)
	}
	if emitted[0].Kind != "tool_start" || emitted[0].ToolName != "magpie_query_vault" {
		t.Fatalf("unexpected tool_start: %+v", emitted[0])
	}
	if emitted[1].Kind != "tool_output_delta" || emitted[1].ToolOutput != "hit 1\n" {
		t.Fatalf("unexpected tool_output_delta: %+v", emitted[1])
	}
	if emitted[2].Kind != "tool_done" || emitted[2].ToolName != "magpie_query_vault" || emitted[2].ToolOutput != "hit 1\nhit 2" {
		t.Fatalf("unexpected tool_done: %+v", emitted[2])
	}
}

func TestTranslatorAutoRetryLazyResetAndExhaustedPreservation(t *testing.T) {
	feedAll := func(t *testing.T, tr *Translator, raws []string) {
		t.Helper()
		for _, raw := range raws {
			var hdr struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal([]byte(raw), &hdr); err != nil {
				t.Fatalf("unmarshal %s: %v", raw, err)
			}
			if err := tr.HandleEvent(protocol.RawEvent{Type: hdr.Type, Raw: json.RawMessage(raw)}); err != nil {
				t.Fatalf("HandleEvent(%s): %v", hdr.Type, err)
			}
		}
	}

	t.Run("mid_stream_auto_retry_resets_partial_output_lazily", func(t *testing.T) {
		var emitted []pluginapi.EngineTurnEvent
		tr := New(Options{Emit: func(ev pluginapi.EngineTurnEvent) error {
			emitted = append(emitted, ev)
			return nil
		}})
		feedAll(t, tr, []string{
			`{"type":"turn_start"}`,
			`{"type":"message_start","message":{"role":"assistant"}}`,
			`{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","contentIndex":0,"delta":"old think"}}`,
			`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":1,"delta":"half reply"}}`,
			`{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"stream dropped"}}`,
			`{"type":"auto_retry_start","attempt":1,"maxAttempts":3,"delayMs":500,"errorMessage":"stream dropped"}`,
		})
		for _, ev := range emitted {
			if ev.Kind == "reset" {
				t.Fatalf("reset must not fire before next attempt outputs content: %+v", emitted)
			}
		}
		feedAll(t, tr, []string{
			`{"type":"message_start","message":{"role":"assistant"}}`,
			`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"full recovered reply"}}`,
			`{"type":"message_end","message":{"role":"assistant","stopReason":"stop"}}`,
			`{"type":"auto_retry_end","success":true}`,
			`{"type":"agent_settled","aborted":false}`,
		})
		res := tr.Finalize(false, "")
		if res.StopReason != "done" || res.Text != "full recovered reply" || res.Thinking != "" {
			t.Fatalf("expected only recovered reply after reset, got %+v", res)
		}
		resets := 0
		for _, ev := range emitted {
			if ev.Kind == "reset" {
				resets++
			}
		}
		if resets != 1 {
			t.Fatalf("expected 1 reset event, got %d (%+v)", resets, emitted)
		}
	})

	t.Run("exhausted_auto_retry_preserves_partial_output", func(t *testing.T) {
		var emitted []pluginapi.EngineTurnEvent
		tr := New(Options{Emit: func(ev pluginapi.EngineTurnEvent) error {
			emitted = append(emitted, ev)
			return nil
		}})
		feedAll(t, tr, []string{
			`{"type":"turn_start"}`,
			`{"type":"message_start","message":{"role":"assistant"}}`,
			`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"partial kept"}}`,
			`{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"stream dropped"}}`,
			`{"type":"auto_retry_start","attempt":1,"maxAttempts":1,"delayMs":500,"errorMessage":"stream dropped"}`,
			`{"type":"auto_retry_end","success":false,"finalError":"stream dropped"}`,
			`{"type":"agent_settled","aborted":false}`,
		})
		for _, ev := range emitted {
			if ev.Kind == "reset" {
				t.Fatalf("exhausted retry must not emit reset: %+v", emitted)
			}
		}
		if res := tr.Finalize(false, ""); res.Text != "partial kept" {
			t.Fatalf("expected partial text preserved, got %+v", res)
		}
	})
}
