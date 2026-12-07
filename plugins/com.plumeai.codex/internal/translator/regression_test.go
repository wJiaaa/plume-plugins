// regression_test.go 覆盖 P1-9 与 P1-12 翻译器、RPCError.Data、UTF-8、Guardian、diff 与 token 计费修复。
package translator

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func TestFormatErrorMessagePreservesRPCErrorData(t *testing.T) {
	err1 := &protocol.RPCError{
		Code:    -32000,
		Message: "cannot steer",
		Data: map[string]any{
			"codexErrorInfo":    "activeTurnNotSteerable",
			"turnKind":          "compaction",
			"additionalDetails": "wait until compaction finishes",
		},
	}
	msg1 := FormatErrorMessage(err1)
	if !strings.Contains(msg1, "compaction") || !strings.Contains(msg1, "中途追问") {
		t.Fatalf("expected activeTurnNotSteerable with turnKind formatted, got %q", msg1)
	}

	err2 := &protocol.RPCError{
		Code:    -32000,
		Message: "upstream failed",
		Data: map[string]any{
			"codexErrorInfo": "httpConnectionFailed",
			"httpStatusCode": float64(401),
		},
	}
	msg2 := FormatErrorMessage(err2)
	if !strings.Contains(msg2, "401") || !strings.Contains(msg2, "codex login") {
		t.Fatalf("expected HTTP 401 auth formatting from RPCError.Data, got %q", msg2)
	}
}

func TestAgentMessageCompletedRuneSafeFallback(t *testing.T) {
	tr := New(Options{})
	_ = tr.HandleNotification("item/agentMessage/delta", map[string]any{
		"itemId": "m-utf8",
		"delta":  "你好",
	})
	// 非前缀回退且多字节偏移不对齐时绝不可截断 UTF-8 字符。
	_ = tr.HandleNotification("item/completed", map[string]any{
		"item": map[string]any{
			"id":   "m-utf8",
			"type": "agentMessage",
			"text": "a你b好世界",
		},
	})
	res := tr.BuildResult("done", "")
	if !utf8.ValidString(res.Text) {
		t.Fatalf("expected valid UTF-8 text, got %q", res.Text)
	}
	if !strings.HasSuffix(res.Text, "b好世界") {
		t.Fatalf("expected rune-safe suffix appended, got %q", res.Text)
	}
}

func TestGuardianTimedOutAndManifestRegistration(t *testing.T) {
	var events []pluginapi.EngineTurnEvent
	tr := New(Options{
		Emit: func(ev pluginapi.EngineTurnEvent) error {
			events = append(events, ev)
			return nil
		},
	})
	if err := tr.HandleNotification("item/autoApprovalReview/completed", map[string]any{
		"reviewId": "rev-to",
		"review":   map[string]any{"status": "timedOut", "riskLevel": "medium"},
		"action":   map[string]any{"type": "command", "command": "curl https://example.com"},
	}); err != nil {
		t.Fatal(err)
	}
	var startEv, doneEv *pluginapi.EngineTurnEvent
	for i := range events {
		if events[i].Kind == "tool_start" && events[i].ToolName == "guardian_review" {
			startEv = &events[i]
		}
		if events[i].Kind == "tool_done" && events[i].ToolName == "guardian_review" {
			doneEv = &events[i]
		}
	}
	if startEv == nil || doneEv == nil || !doneEv.IsError || !strings.Contains(doneEv.ToolOutput, "已超时") {
		t.Fatalf("expected guardian_review timedOut events, got %+v", events)
	}
	var inMap map[string]any
	if json.Unmarshal(startEv.ToolInput, &inMap) != nil || inMap["summary"] != "curl https://example.com" || inMap["action"] != "curl https://example.com" {
		t.Fatalf("expected summary & action in toolInput, got %s", string(startEv.ToolInput))
	}

	rawManifest, err := os.ReadFile(filepath.Join("..", "..", "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	if !strings.Contains(string(rawManifest), `"guardian_review"`) {
		t.Fatal("manifest.json must register guardian_review tool_line slot")
	}
}

func TestFileChangePreservesDiffContextSpaceToolNameAndDiffFields(t *testing.T) {
	var events []pluginapi.EngineTurnEvent
	tr := New(Options{
		Emit: func(ev pluginapi.EngineTurnEvent) error {
			events = append(events, ev)
			return nil
		},
	})
	// item/started 尚无 changes 时启动为 edit；completed 到达 add 变更时 tool_done 须与 tool_start 名称一致并带 DiffPath/DiffOld/DiffNew。
	_ = tr.HandleNotification("item/started", map[string]any{
		"item": map[string]any{"id": "fc-x", "type": "fileChange"},
	})
	_ = tr.HandleNotification("item/completed", map[string]any{
		"item": map[string]any{
			"id":     "fc-x",
			"type":   "fileChange",
			"status": "completed",
			"changes": []any{
				map[string]any{
					"path":       "pkg/foo.go",
					"kind":       "add",
					"diff":       "\n context line\n-old\n+new\n",
					"oldContent": "old\n",
					"newContent": "new\n",
				},
			},
		},
	})

	var startName, doneName string
	var doneEv *pluginapi.EngineTurnEvent
	for i := range events {
		if events[i].Kind == "tool_start" {
			startName = events[i].ToolName
		}
		if events[i].Kind == "tool_done" {
			doneName = events[i].ToolName
			doneEv = &events[i]
		}
	}
	if startName == "" || startName != doneName {
		t.Fatalf("tool_start (%q) and tool_done (%q) toolName must match", startName, doneName)
	}
	if doneEv == nil || !strings.Contains(doneEv.ToolOutput, "\n context line\n") {
		t.Fatalf("expected leading space preserved on unified diff context line, got %+v", doneEv)
	}
	if doneEv.DiffPath != "pkg/foo.go" || doneEv.DiffOld != "old\n" || doneEv.DiffNew != "new\n" {
		t.Fatalf("expected DiffPath/DiffOld/DiffNew populated, got path=%q old=%q new=%q", doneEv.DiffPath, doneEv.DiffOld, doneEv.DiffNew)
	}
}

func TestTokenUsageBaselineAnchorSubfieldChangeAndReasoning(t *testing.T) {
	// 1. 复用线程首条通知缺少 last 时，仅锚定 total 基线，绝不把 500k 历史总量算作本轮消耗。
	tr := New(Options{})
	_ = tr.HandleNotification("thread/tokenUsage/updated", map[string]any{
		"tokenUsage": map[string]any{
			"total": map[string]any{"totalTokens": float64(500000), "inputTokens": float64(480000), "outputTokens": float64(20000)},
		},
	})
	if res0 := tr.BuildResult("done", ""); res0.InputTokens != 0 || res0.OutputTokens != 0 {
		t.Fatalf("first total-only notification must only anchor baseline, got %+v", res0)
	}

	// 2. 第二条通知 total 增量 +120 input / +30 output（含 20 reasoning）。
	_ = tr.HandleNotification("thread/tokenUsage/updated", map[string]any{
		"tokenUsage": map[string]any{
			"total": map[string]any{
				"totalTokens":           float64(500150),
				"inputTokens":           float64(480120),
				"outputTokens":          float64(20030),
				"reasoningOutputTokens": float64(20),
			},
		},
	})
	// 3. totalTokens 相同但 cachedInputTokens 从 0 变为 40（子字段变化），须重分类而不虚增总量。
	_ = tr.HandleNotification("thread/tokenUsage/updated", map[string]any{
		"tokenUsage": map[string]any{
			"total": map[string]any{
				"totalTokens":           float64(500150),
				"inputTokens":           float64(480120),
				"cachedInputTokens":     float64(40),
				"outputTokens":          float64(20030),
				"reasoningOutputTokens": float64(20),
			},
		},
	})
	res := tr.BuildResult("done", "")
	if res.InputTokens != 80 || res.CacheReadTokens != 40 || res.OutputTokens != 30 {
		t.Fatalf("expected input=80 cacheRead=40 output=30, got %+v", res)
	}
}
