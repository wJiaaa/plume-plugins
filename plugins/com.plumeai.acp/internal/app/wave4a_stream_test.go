// wave4a_stream_test.go 覆盖 PR-4 Wave 4A 提示词/流式事件核心契约：
// 1. FileRefs 零 media.rw/read 假报错、ResolvePromptCapabilities 默认 Image:false、@path -> resource_link 边界安全；
// 2. 滚动输出重叠求差去重、工具光栅图占位/拦截 SVG、file_will_write(unknown) 不覆确定态、Antigravity 唤醒分段；
// 3. v2 PlanUpdate/NoticeUpdate/TerminalStreamDecoder/title:null、OpenCode compaction/retry/child、Kiro 真实窗口、Qwen preparing。
package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/presets"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func TestWave4AFileRefsZeroMediaReadAndAtMentionResourceLinks(t *testing.T) {
	if caps := ResolvePromptCapabilities(&acpkit.InitializeResult{}); caps.Image || caps.Audio || caps.EmbeddedContext {
		t.Fatalf("expected all prompt capabilities false by default, got %+v", caps)
	}

	ws := t.TempDir()
	extra := t.TempDir()
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	mainFile := filepath.Join(ws, "src", "main.go")
	extraDoc := filepath.Join(extra, "doc.md")
	secretFile := filepath.Join(outside, "secret.txt")
	bigFile := filepath.Join(ws, "big.bin")
	_ = os.WriteFile(mainFile, []byte("package main\n"), 0o644)
	_ = os.WriteFile(extraDoc, []byte("# doc\n"), 0o644)
	_ = os.WriteFile(secretFile, []byte("top-secret\n"), 0o644)
	_ = os.WriteFile(bigFile, make([]byte, MaxAttachmentTextBytes+16), 0o644)
	_ = os.Symlink(secretFile, filepath.Join(ws, "escape.txt"))

	var mediaCalls atomic.Int32
	var gotBlocks []acpkit.ContentBlock

	srv := newParityTestServer(t, func(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
		var err error
		gotBlocks, err = BuildPromptBlocksWithOptions(ctx, PromptBuildOptions{
			Host:     run.Host,
			UserText: "请看 @src/main.go, (@" + extraDoc + "). 重复 @src/main.go 和 @escape.txt 以及 @big.bin",
			Attachments: []pluginapi.MediaRef{
				{URI: mainFile, MediaURI: ""},
				{URI: "/nonexistent/ref.go", MediaURI: ""},
			},
			Caps:              PromptAttachmentCapabilities{Image: false, ResourceLinks: false},
			IsUserMessage:     true,
			LinksFileMentions: true,
			CanonicalCWD:      ws,
			ExtraRoots:        []string{extra},
		})
		if err != nil {
			t.Errorf("BuildPromptBlocksWithOptions: %v", err)
		}
		return pluginapi.EngineTurnResult{StopReason: "done"}, nil
	})
	h := plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithCapabilityHandler(pluginapi.CapMediaRW, func(_ context.Context, _ pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			mediaCalls.Add(1)
			return pluginapi.CapabilityResult{}, errors.New("must not be called for FileRefs")
		}),
	)
	if _, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: presets.EngineAntigravity, Text: "go"}); err != nil {
		t.Fatalf("RunEngineTurn: %v", err)
	}

	if mediaCalls.Load() != 0 {
		t.Fatalf("FileRefs (MediaURI==\"\") must NEVER call media.rw/read, got %d calls", mediaCalls.Load())
	}
	var linkURIs []string
	for _, b := range gotBlocks {
		if b.Type == "text" && strings.Contains(b.Text, "读取失败") {
			t.Fatalf("FileRefs must NEVER inject read failure fallback text: %q", b.Text)
		}
		if b.Type == "resource_link" {
			linkURIs = append(linkURIs, b.URI)
		}
	}
	if len(linkURIs) != 2 {
		t.Fatalf("expected exactly 2 deduplicated in-boundary resource_links (main.go + extra/doc.md), got %v", linkURIs)
	}
	joined := strings.Join(linkURIs, " ")
	if !strings.Contains(joined, "main.go") || !strings.Contains(joined, "doc.md") {
		t.Fatalf("missing expected resource_link targets: %v", linkURIs)
	}
	if strings.Contains(joined, "secret.txt") || strings.Contains(joined, "escape.txt") || strings.Contains(joined, "big.bin") {
		t.Fatalf("escaped symlink or >1MiB file leaked into resource_links: %v", linkURIs)
	}
}

func TestWave4ARollingOutputDeltaToolImagesAndPreImageUnknownGuard(t *testing.T) {
	if got := rollingOutputDelta("", "alpha"); got != "alpha" {
		t.Fatalf("first frame delta = %q, want alpha", got)
	}
	if got := rollingOutputDelta("alpha", "alpha beta"); got != " beta" {
		t.Fatalf("prefix growth delta = %q, want ' beta'", got)
	}
	if got := rollingOutputDelta("1111\n2222\n3333\n", "2222\n3333\n4444\n"); got != "4444\n" {
		t.Fatalf("sliding overlap delta = %q, want '4444\\n'", got)
	}
	if got := rollingOutputDelta("completely old block", "totally different frame"); got != "" {
		t.Fatalf("disjoint rolling output must return empty string (never re-emit), got %q", got)
	}

	pngB64 := base64.StdEncoding.EncodeToString([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 1})
	svgB64 := base64.StdEncoding.EncodeToString([]byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`))

	srv := newParityTestServer(t, func(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
		st := newTurnStreamState(ctx, run, presets.Default(), acpkit.ApprovalBridgeContext{})
		defer st.dispose()

		st.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "agent_message_chunk", "content": map[string]any{"text": "第一段"},
		})
		st.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "usage_update", "used": 100, "size": 500000,
		})
		st.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "agent_message_chunk", "content": map[string]any{"text": "第二段"},
		})

		st.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "tool_call", "toolCallId": "tc-img", "toolName": "screenshot", "status": "completed",
			"content": []any{
				map[string]any{"type": "image", "mimeType": "image/png", "data": pngB64},
				map[string]any{"type": "image", "mimeType": "image/svg+xml", "data": svgB64},
			},
		})

		st.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "tool_call", "toolCallId": "tc-ww1", "toolName": "edit_file", "kind": "edit", "status": "in_progress",
			"content": []any{map[string]any{"type": "diff", "path": "/repo/a.go", "oldText": "v1", "newText": "v2"}},
		})
		st.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "tool_call_update", "toolCallId": "tc-ww1", "status": "in_progress",
			"rawInput": map[string]any{"path": "/repo/a.go"},
			"content":  []any{map[string]any{"type": "diff", "path": "/repo/a.go", "newText": "v3"}},
		})
		st.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "tool_call", "toolCallId": "tc-ww2", "toolName": "edit_file", "kind": "edit", "status": "in_progress",
			"rawInput": map[string]any{"path": "/repo/b.go"},
		})
		st.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "tool_call_update", "toolCallId": "tc-ww2", "status": "completed",
			"content": []any{map[string]any{"type": "diff", "path": "/repo/b.go", "oldText": "x", "newText": "y"}},
		})
		return pluginapi.EngineTurnResult{StopReason: "done", Text: st.text()}, nil
	})

	h := plugintest.New(t, srv, plugintest.WithAllCapabilities())
	res, evs, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: presets.EngineAntigravity, Text: "go"})
	if err != nil {
		t.Fatalf("RunEngineTurn: %v", err)
	}
	if res.Text != "第一段\n\n第二段" {
		t.Fatalf("expected wake-up paragraph break between segments, got %q", res.Text)
	}

	var imgOut string
	wwStatesA := []pluginapi.EngineFilePreImageState{}
	wwStatesB := []pluginapi.EngineFilePreImageState{}
	for _, ev := range evs {
		if ev.Kind == "tool_done" && ev.ToolCallID == "tc-img" {
			imgOut = ev.ToolOutput
		}
		if ev.Kind == "file_will_write" && ev.DiffPath == "/repo/a.go" {
			wwStatesA = append(wwStatesA, ev.PreImageState)
		}
		if ev.Kind == "file_will_write" && ev.DiffPath == "/repo/b.go" {
			wwStatesB = append(wwStatesB, ev.PreImageState)
		}
	}
	if !strings.Contains(imgOut, "[image output: image/png") ||
		!strings.Contains(imgOut, "[image blocked: SVG is not permitted]") ||
		strings.Contains(imgOut, "iVBOR") || strings.Contains(imgOut, "PHN2Zy") {
		t.Fatalf("expected clean PNG placeholder + SVG block note without raw base64 leak, got %q", imgOut)
	}
	if len(wwStatesA) != 1 || wwStatesA[0] != pluginapi.EngineFilePreImagePresent {
		t.Fatalf("file_will_write(unknown) must NOT overwrite concrete state, got %v", wwStatesA)
	}
	if len(wwStatesB) != 2 || wwStatesB[0] != pluginapi.EngineFilePreImageUnknown || wwStatesB[1] != pluginapi.EngineFilePreImagePresent {
		t.Fatalf("expected unknown -> present upgrade for /repo/b.go, got %v", wwStatesB)
	}
}

func TestWave4AStreamV2PlanNoticeTerminalAndSlotExtensions(t *testing.T) {
	srv := newParityTestServer(t, func(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
		st := newTurnStreamState(ctx, run, presets.Default(), acpkit.ApprovalBridgeContext{})
		defer st.dispose()
		st.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "plan",
			"entries": []any{
				map[string]any{"content": "Build", "status": "completed"},
				map[string]any{"content": "Drop", "status": "cancelled"},
			},
		})
		st.handleSessionUpdate(acpkit.RawSessionUpdate{"sessionUpdate": "plan_update", "plan": map[string]any{"type": "markdown", "content": "## Plan MD"}})
		st.handleSessionUpdate(acpkit.RawSessionUpdate{"sessionUpdate": "plan_update", "plan": map[string]any{"type": "file", "uri": "file:///repo/PLAN.md"}})
		st.handleSessionUpdate(acpkit.RawSessionUpdate{"sessionUpdate": "notice", "title": "Quota", "description": "80% used"})
		st.handleSessionUpdate(acpkit.RawSessionUpdate{"sessionUpdate": "terminal_output_chunk", "terminalId": "term-1", "data": base64.StdEncoding.EncodeToString([]byte("hello term\n"))})
		st.handleSessionUpdate(acpkit.RawSessionUpdate{"sessionUpdate": "session_info_update", "title": "Initial Title"})
		if st.cachedSessionTitle() != "Initial Title" {
			t.Errorf("expected cached title set, got %q", st.cachedSessionTitle())
		}
		st.handleSessionUpdate(acpkit.RawSessionUpdate{"sessionUpdate": "session_info_update", "title": nil})
		if st.cachedSessionTitle() != "" {
			t.Errorf("explicit title:null must clear cached title, got %q", st.cachedSessionTitle())
		}

		ocPreset, _ := presets.ByID(presets.EngineOpenCode)
		stOC := newTurnStreamState(ctx, run, ocPreset, acpkit.ApprovalBridgeContext{})
		defer stOC.dispose()
		stOC.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "session_info_update",
			"_meta": map[string]any{
				"opencode/compaction": map[string]any{"status": "completed", "summary": "OC compacted"},
				"opencode/retry":      map[string]any{"message": "retrying 429", "attempt": 2},
			},
		})
		stOC.handleNotification("opencode/session/child_update", json.RawMessage(`{"childSessionId":"c-rep","title":"Explorer","line":"old","_meta":{"isReplay":true}}`))
		stOC.handleChildSessionUpdate("c-live", "Explorer", acpkit.RawSessionUpdate{
			"sessionUpdate": "agent_message_chunk", "content": map[string]any{"text": "Explorer: found match"},
		})
		stOC.finishAll()

		kiroPreset, _ := presets.ByID(presets.EngineKiro)
		stKiro := newTurnStreamState(ctx, run, kiroPreset, acpkit.ApprovalBridgeContext{})
		defer stKiro.dispose()
		stKiro.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "session_info_update",
			"_meta":         map[string]any{"kiro": map[string]any{"usagePercentage": 50.0}},
		})
		stKiro.seedContextWindow(200000)
		stKiro.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "session_info_update",
			"_meta":         map[string]any{"usagePercentage": 25.0},
		})

		qwenPreset, _ := presets.ByID(presets.EngineQwen)
		stQwen := newTurnStreamState(ctx, run, qwenPreset, acpkit.ApprovalBridgeContext{})
		defer stQwen.dispose()
		stQwen.handleSessionUpdate(acpkit.RawSessionUpdate{
			"sessionUpdate": "tool_call", "toolCallId": "qwen-prep", "toolName": "bash", "status": "in_progress",
			"rawInput": map[string]any{},
			"_meta":    map[string]any{"phase": "preparing"},
		})
		return pluginapi.EngineTurnResult{StopReason: "done"}, nil
	})

	h := plugintest.New(t, srv, plugintest.WithAllCapabilities())
	_, evs, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{EngineID: presets.EngineAntigravity, Text: "go"})
	if err != nil {
		t.Fatalf("RunEngineTurn: %v", err)
	}

	var sawSkippedPlan, sawPlanMD, sawPlanFile, sawNotice, sawTerm, sawOCComp, sawOCRetry, sawKiroRealEst, sawKiroFake100, sawQwenPrep bool
	for _, ev := range evs {
		switch ev.Kind {
		case "tool_done":
			if ev.ToolName == "todo_write" && strings.Contains(string(ev.ToolInput), `"skipped"`) {
				sawSkippedPlan = true
			}
			if ev.ToolCallID == "qwen-prep" {
				sawQwenPrep = true
			}
		case "tool_start":
			if ev.ToolCallID == "qwen-prep" {
				sawQwenPrep = true
			}
		case "warning":
			if strings.Contains(ev.Text, "## Plan MD") {
				sawPlanMD = true
			}
			if strings.Contains(ev.Text, "/repo/PLAN.md") {
				sawPlanFile = true
			}
			if strings.Contains(ev.Text, "Quota: 80% used") {
				sawNotice = true
			}
		case "tool_output_delta":
			if ev.ToolCallID == "term-1" && strings.Contains(ev.ToolOutput, "hello term") {
				sawTerm = true
			}
		case "compaction":
			if ev.Text == "OC compacted" {
				sawOCComp = true
			}
		case "retry":
			if ev.Text == "retrying 429" && ev.Attempt == 2 {
				sawOCRetry = true
			}
		case "context_estimate":
			if ev.WindowTokens == 100 {
				sawKiroFake100 = true
			}
			if ev.WindowTokens == 200000 && ev.UsedTokens == 50000 {
				sawKiroRealEst = true
			}
		}
	}
	if !sawSkippedPlan || !sawPlanMD || !sawPlanFile || !sawNotice || !sawTerm || !sawOCComp || !sawOCRetry || !sawKiroRealEst || sawKiroFake100 || sawQwenPrep {
		t.Fatalf("v2/slot checks failed: skipped=%v md=%v file=%v notice=%v term=%v ocComp=%v ocRetry=%v kiroEst=%v kiroFake100=%v qwenPrep=%v",
			sawSkippedPlan, sawPlanMD, sawPlanFile, sawNotice, sawTerm, sawOCComp, sawOCRetry, sawKiroRealEst, sawKiroFake100, sawQwenPrep)
	}
}
