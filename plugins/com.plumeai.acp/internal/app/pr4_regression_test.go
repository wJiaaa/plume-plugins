package app

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func TestToolStreamRetainsIntermediateOutputMultiDiffAndLateUpdateSteps(t *testing.T) {
	srv := newParityTestServer(t, func(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
		st := newTurnStreamState(ctx, run, antigravity.DefaultDialect, acpkit.PermissionEvalContext{})
		defer st.dispose()

		// 1. 中间帧带输出和多块 Diff，终态 completed 帧省略 output/content 时绝不丢失。
		st.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "tool_call", "toolCallId": "multi-edit", "toolName": "multi_replace_file_content", "kind": "edit", "status": "in_progress",
			"rawOutput": "applying 3 hunks",
			"content": []any{
				map[string]any{"type": "diff", "path": "/repo/a.go", "oldText": "old1", "newText": "new1"},
				map[string]any{"type": "diff", "path": "/repo/a.go", "oldText": "old2", "newText": "new2"},
				map[string]any{"type": "diff", "path": "/repo/b.go", "oldText": "bOld", "newText": "bNew"},
			},
		})
		st.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "tool_call_update", "toolCallId": "multi-edit", "status": "completed",
		})

		// 2. 延迟到达的 update_steps：首帧带 title="Run update_steps"，后续帧省略 title 仅带 steps。
		st.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "tool_call", "toolCallId": "steps-late", "title": "Run update_steps", "kind": "other", "status": "in_progress",
		})
		st.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "tool_call_update", "toolCallId": "steps-late", "status": "completed",
			"rawInput": map[string]any{
				"steps": []any{
					map[string]any{"title": "第一步", "status": "done"},
					map[string]any{"title": "第二步", "status": "in_progress"},
				},
			},
		})

		// 3. MCP 工具剥离 agy 注入的 toolSummary 避免污染入参。
		normMCP := antigravity.NormalizeToolUpdate(map[string]any{
			"toolCallId": "mcp-1", "title": "Run mcp_plume_search?", "kind": "other", "status": "completed",
			"rawInput": map[string]any{"query": "abc", "toolSummary": "Search plume"},
		})
		if _, hasDesc := normMCP.RawInput["description"]; hasDesc {
			t.Errorf("expected agy toolSummary stripped from MCP rawInput, got %#v", normMCP.RawInput)
		}
		return pluginapi.EngineTurnResult{StopReason: "done"}, nil
	})
	h := plugintest.New(t, srv, plugintest.WithAllCapabilities())
	_, evs, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: "antigravity", Text: "go"})
	if err != nil {
		t.Fatalf("RunEngineTurn failed: %v", err)
	}

	var multiDone, stepsDone *pluginapi.EngineTurnEvent
	for i := range evs {
		ev := &evs[i]
		if ev.Kind == "tool_done" && ev.ToolCallID == "multi-edit" {
			multiDone = ev
		}
		if ev.Kind == "tool_done" && ev.ToolCallID == "steps-late" {
			stepsDone = ev
		}
	}
	if multiDone == nil {
		t.Fatalf("missing multi-edit tool_done event")
	}
	if !strings.Contains(multiDone.ToolOutput, "applying 3 hunks") {
		t.Fatalf("expected cached intermediate output in tool_done, got %q", multiDone.ToolOutput)
	}
	if multiDone.DiffPath != "/repo/a.go" || !strings.Contains(multiDone.DiffNew, "new1") || !strings.Contains(multiDone.DiffNew, "new2") {
		t.Fatalf("expected merged multi-hunk diff for /repo/a.go, got path=%q old=%q new=%q", multiDone.DiffPath, multiDone.DiffOld, multiDone.DiffNew)
	}
	if !strings.Contains(multiDone.ToolOutput, "/repo/b.go") || !strings.Contains(multiDone.ToolOutput, "bNew") {
		t.Fatalf("expected secondary file diff summary preserved in ToolOutput, got %q", multiDone.ToolOutput)
	}
	if stepsDone == nil || stepsDone.ToolName != "todo_write" {
		t.Fatalf("expected late update_steps tool_done as todo_write, got %+v", stepsDone)
	}
	var parsedIn map[string]any
	if err := json.Unmarshal(stepsDone.ToolInput, &parsedIn); err != nil {
		t.Fatalf("unmarshal stepsDone.ToolInput: %v", err)
	}
	todos, _ := parsedIn["todos"].([]any)
	if len(todos) != 2 {
		t.Fatalf("expected 2 converted todos on late update_steps frame, got %#v", parsedIn)
	}
}

func TestElicitationShowsTitleSubmitsConstAndHandlesDoubleUnderscoreOther(t *testing.T) {
	var seenAskReqs []pluginsdk.AskHumanRequest
	var elResult acpkit.ElicitationResult

	srv := newParityTestServer(t, func(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
		st := newTurnStreamState(ctx, run, antigravity.DefaultDialect, acpkit.PermissionEvalContext{})
		defer st.dispose()

		elResult = st.handleElicitation(ctx, acpkit.ElicitationRequest{
			SessionID: "nat-1",
			RequestedSchema: map[string]any{
				"required": []any{"q1"},
				"properties": map[string]any{
					"q1": map[string]any{
						"title": "选择运行模式",
						"oneOf": []any{
							map[string]any{"const": "mode_fast", "title": "快速模式"},
							map[string]any{"const": "mode_safe", "title": "安全模式"},
						},
					},
					"q2": map[string]any{
						"title":    "额外标签",
						"type":     "array",
						"maxItems": 2,
						"items": map[string]any{
							"anyOf": []any{
								map[string]any{"const": "tag_a", "title": "标签A"},
								map[string]any{"const": "tag_b", "title": "标签B"},
								map[string]any{"const": "tag_c", "title": "标签C"},
							},
						},
					},
					"q2__other": map[string]any{"type": "string"},
				},
			},
		})
		return pluginapi.EngineTurnResult{StopReason: "done"}, nil
	})

	callIdx := 0
	h := plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithAskHumanHandler(func(_ context.Context, req pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error) {
			seenAskReqs = append(seenAskReqs, req)
			callIdx++
			if callIdx == 1 {
				// 用户看到的是中文 title "安全模式"，不是机器值 "mode_safe"。
				return pluginsdk.AskHumanResult{Answered: true, Answer: "安全模式"}, nil
			}
			// 多选 3 项 + 1 自定义项，受 maxItems=2 限制应截为前 2 个 const 并写 q2__other。
			return pluginsdk.AskHumanResult{Answered: true, Answers: []string{"标签A", "标签B", "标签C", "补充项"}}, nil
		}),
	)

	if _, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: "antigravity", Text: "go"}); err != nil {
		t.Fatalf("RunEngineTurn failed: %v", err)
	}
	if len(seenAskReqs) != 2 {
		t.Fatalf("expected 2 AskHuman calls (q2__other folded), got %d", len(seenAskReqs))
	}
	if seenAskReqs[0].Options[0] != "快速模式" || seenAskReqs[0].Options[1] != "安全模式" {
		t.Fatalf("expected human titles shown to user, got %v", seenAskReqs[0].Options)
	}
	if elResult.Action != "accept" {
		t.Fatalf("expected accept, got %+v", elResult)
	}
	if elResult.Content["q1"] != "mode_safe" {
		t.Fatalf("expected canonical const 'mode_safe' submitted for q1, got %#v", elResult.Content)
	}
	q2Vals, _ := elResult.Content["q2"].([]string)
	if len(q2Vals) != 2 || q2Vals[0] != "tag_a" || q2Vals[1] != "tag_b" {
		t.Fatalf("expected maxItems=2 canonical values [tag_a tag_b], got %#v", elResult.Content["q2"])
	}
	if elResult.Content["q2__other"] != "补充项" {
		t.Fatalf("expected q2__other populated, got %#v", elResult.Content)
	}
}

func TestPromptBlocksMagicSniffUTF16AndRejectsGIF(t *testing.T) {
	// 构造 UTF-16LE 带 BOM 的文本。
	runes := utf16.Encode([]rune("你好 UTF16"))
	utf16Bytes := make([]byte, 2+len(runes)*2)
	utf16Bytes[0], utf16Bytes[1] = 0xff, 0xfe
	for i, r := range runes {
		binary.LittleEndian.PutUint16(utf16Bytes[2+i*2:], r)
	}
	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x00, 0x01}
	gifBytes := []byte("GIF89a\x01\x00\x01\x00")

	var gotBlocks []acpkit.ContentBlock
	srv := newParityTestServer(t, func(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
		var err error
		gotBlocks, err = BuildPromptBlocksWithCaps(ctx, run.Host, "check", "", []pluginapi.MediaRef{
			{MediaURI: "media://s/raw-no-mime", MimeType: ""},
			{MediaURI: "media://s/anim.gif", MimeType: "image/gif"},
			{MediaURI: "media://s/utf16.txt", MimeType: "text/plain"},
		}, PromptAttachmentCapabilities{Image: true, EmbeddedContext: true}, true)
		if err != nil {
			t.Errorf("BuildPromptBlocksWithCaps failed: %v", err)
		}
		return pluginapi.EngineTurnResult{StopReason: "done"}, nil
	})
	h := plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithCapabilityHandler(pluginapi.CapMediaRW, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			var body map[string]any
			_ = json.Unmarshal(req.Payload, &body)
			uri, _ := body["uri"].(string)
			var data []byte
			var mime string
			switch {
			case strings.HasSuffix(uri, "raw-no-mime"):
				data, mime = pngBytes, "application/octet-stream"
			case strings.HasSuffix(uri, "anim.gif"):
				data, mime = gifBytes, "image/gif"
			default:
				data, mime = utf16Bytes, "text/plain"
			}
			raw, _ := json.Marshal(map[string]any{
				"mimeType":   mime,
				"dataBase64": base64.StdEncoding.EncodeToString(data),
				"size":       len(data),
				"eof":        true,
			})
			return pluginapi.CapabilityResult{Data: raw}, nil
		}),
	)

	if _, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: "antigravity", Text: "go"}); err != nil {
		t.Fatalf("RunEngineTurn failed: %v", err)
	}
	var sawPNG, sawUTF16, sawGIF bool
	for _, b := range gotBlocks {
		if b.Type == "image" && b.MimeType == "image/png" {
			sawPNG = true
		}
		if b.Type == "image" && b.MimeType == "image/gif" {
			sawGIF = true
		}
		if b.Type == "resource" && b.Resource != nil && b.Resource.Text == "你好 UTF16" {
			sawUTF16 = true
		}
	}
	if !sawPNG || !sawUTF16 || sawGIF {
		t.Fatalf("expected png(sniffed)=true utf16=true gif=false, got png=%v utf16=%v gif=%v blocks=%+v", sawPNG, sawUTF16, sawGIF, gotBlocks)
	}
}
