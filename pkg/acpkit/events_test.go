// events_test.go 验证 ToolCallTracker 并发增量合并、UsageUpdate/Cost、resource_link 内容块、
// 5 态文件前像、v2 changes Diff、256 KiB 双预算截断以及 SubagentTranslator 中继工具更新。
package acpkit

import (
	"encoding/base64"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func TestToolCallTrackerIncrementalMergeAndPermissionOverlay(t *testing.T) {
	tr := NewToolCallTracker()

	// 1. 首次收到 tool_call 含名称、路径与 rawInput。
	first, ok := tr.ApplyRawUpdate(RawSessionUpdate{
		"toolCallId": "tc-1",
		"name":       "edit_file",
		"kind":       "edit",
		"status":     "pending",
		"locations":  []any{map[string]any{"path": "/work/main.go", "line": 12}},
		"rawInput":   map[string]any{"path": "/work/main.go"},
	})
	if !ok || first.Name != "edit_file" || len(first.Locations) != 1 || first.Locations[0].Path != "/work/main.go" {
		t.Fatalf("first ApplyRawUpdate failed: ok=%v tc=%+v", ok, first)
	}

	// 2. 增量更新仅带 status 与额外 rawInput，必须保留先前的 name/kind/locations。
	status := "in_progress"
	second := tr.ApplyUpdate(ToolCallUpdate{
		ToolCallID: "tc-1",
		Status:     &status,
		RawInput:   map[string]any{"diff": "+line"},
	})
	if second.Name != "edit_file" || second.Status != "in_progress" || len(second.Locations) != 1 || second.RawInput["path"] != "/work/main.go" || second.RawInput["diff"] != "+line" {
		t.Fatalf("incremental ApplyUpdate lost fields: %+v", second)
	}

	// 3. MergeWithRequest 将部分权限请求叠加到历史状态上，且不篡改历史表。
	merged := tr.MergeWithRequest(&ToolCall{ToolCallID: "tc-1", Title: "Approve edit"})
	if merged == nil || merged.Title != "Approve edit" || merged.Name != "edit_file" || len(merged.Locations) != 1 {
		t.Fatalf("MergeWithRequest mismatch: %+v", merged)
	}
	stored, _ := tr.Get("tc-1")
	if stored.Title != "" {
		t.Fatalf("MergeWithRequest must not mutate stored history: %+v", stored)
	}

	// 4. 并发更新与读取在 -race 下零数据竞态。
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			st := "running"
			for j := 0; j < 20; j++ {
				tr.ApplyUpdate(ToolCallUpdate{ToolCallID: "tc-race", Status: &st, RawInput: map[string]any{"k": idx}})
				_, _ = tr.Get("tc-race")
				_ = tr.MergeWithRequest(&ToolCall{ToolCallID: "tc-race", Title: "req"})
			}
		}(i)
	}
	wg.Wait()
}

func TestUsageUpdateCostAndResourceLinkContentBlocks(t *testing.T) {
	u, ok := ExtractUsageUpdate(RawSessionUpdate{
		"sessionUpdate": "usage_update",
		"used":          4096,
		"size":          128000,
		"cost":          map[string]any{"amount": 0.0125, "currency": "usd"},
	})
	if !ok || u.Used != 4096 || u.Size != 128000 || u.Cost == nil || u.Cost.Amount != 0.0125 {
		t.Fatalf("ExtractUsageUpdate failed: ok=%v u=%+v", ok, u)
	}
	ev := BuildUsageUpdateEvent("turn-1", "sess-1", u)
	if ev.Kind != "context_estimate" || ev.UsedTokens != 4096 || ev.WindowTokens != 128000 || ev.Text != "USD 0.0125" {
		t.Fatalf("BuildUsageUpdateEvent mismatch: %+v", ev)
	}
	if FormatUsageCost(&Cost{Amount: -1, Currency: "USD"}) != "" || FormatUsageCost(&Cost{Amount: 1, Currency: "US"}) != "" {
		t.Fatal("invalid Cost must format to empty string")
	}

	// 单对象 resource_link 与嵌套数组 content 提取。
	single := ExtractContentBlocks(RawSessionUpdate{
		"content": map[string]any{
			"type":     "resource_link",
			"name":     "spec.md",
			"title":    "Architecture Spec",
			"uri":      "file:///docs/spec.md",
			"mimeType": "text/markdown",
		},
	})
	if len(single) != 1 || single[0].Type != ContentTypeResourceLink {
		t.Fatalf("single resource_link extract failed: %+v", single)
	}
	formatted := FormatContentBlockText(single[0])
	if formatted != "[Architecture Spec](file:///docs/spec.md) (text/markdown)" {
		t.Fatalf("FormatContentBlockText(resource_link) = %q", formatted)
	}

	wrapped := ExtractContentBlocks(RawSessionUpdate{
		"content": []any{
			map[string]any{"type": "content", "content": map[string]any{"type": "text", "text": "hello"}},
			map[string]any{"type": "resource_link", "name": "log.txt", "uri": "file:///tmp/log.txt"},
		},
	})
	if len(wrapped) != 2 || FormatContentBlockText(wrapped[0]) != "hello" || FormatContentBlockText(wrapped[1]) != "[log.txt](file:///tmp/log.txt)" {
		t.Fatalf("wrapped content extract mismatch: %+v", wrapped)
	}
}

func TestFileDiffFiveStatePreImageV2ChangesAndDualTruncation(t *testing.T) {
	// v1 null oldText -> missing，v2 changes 列表提取。
	diffs := ExtractToolDiffs(map[string]any{
		"content": []any{
			map[string]any{"type": "diff", "path": "/a.go", "oldText": nil, "newText": "package a\n"},
			map[string]any{
				"type": "diff",
				"changes": []any{
					map[string]any{"path": "/b.go", "oldText": "", "newText": "non-empty"},
					map[string]any{"path": "/c.go", "deleted": true},
				},
			},
		},
	})
	if len(diffs) != 3 {
		t.Fatalf("expected 3 diffs, got %+v", diffs)
	}
	if diffs[0].PreImageState != pluginapi.EngineFilePreImageMissing {
		t.Fatalf("null oldText must infer missing, got %q", diffs[0].PreImageState)
	}
	if diffs[1].PreImageState != pluginapi.EngineFilePreImageEmpty {
		t.Fatalf("empty oldText must infer empty, got %q", diffs[1].PreImageState)
	}
	if diffs[2].PreImageState != pluginapi.EngineFilePreImageDeleted {
		t.Fatalf("deleted diff must infer deleted, got %q", diffs[2].PreImageState)
	}

	// JSON 转义膨胀文本（含双引号与换行）截断后同时满足原始字节与 JSON 编码字节 <= 预算。
	huge := strings.Repeat("\"line\"\n", 80000)
	trunc := TruncateDiffText(huge, MaxTurnEventDiffBytes)
	if len(trunc) > MaxTurnEventDiffBytes || jsonEncodedStringBytes(trunc) > MaxTurnEventDiffBytes {
		t.Fatalf("dual truncation violated: raw=%d json=%d limit=%d", len(trunc), jsonEncodedStringBytes(trunc), MaxTurnEventDiffBytes)
	}

	ev, err := BuildFileChangedEvent("t1", "s1", diffs[2])
	if err != nil || ev.PreImageState != pluginapi.EngineFilePreImageDeleted || ev.DiffNew != "" {
		t.Fatalf("BuildFileChangedEvent deleted mismatch: ev=%+v err=%v", ev, err)
	}
}

func TestSubagentTranslatorRelayedToolCallUpdateAndCoalesce(t *testing.T) {
	var mu sync.Mutex
	var started, deltas, dones []string

	tr := NewSubagentTranslator("antigravity", 20*time.Millisecond, SubagentEmitter{
		OnStart: func(callID, _ string, _ map[string]any) {
			mu.Lock()
			started = append(started, callID)
			mu.Unlock()
		},
		OnDelta: func(callID, delta string) {
			mu.Lock()
			deltas = append(deltas, callID+":"+delta)
			mu.Unlock()
		},
		OnDone: func(callID, _, out string, _ bool) {
			mu.Lock()
			dones = append(dones, callID+":"+out)
			mu.Unlock()
		},
	})
	defer tr.Dispose()

	title := "Read Spec"
	status := "in_progress"
	handled := tr.HandleRelayedToolCallUpdate(BaseDialect{}, ToolCallUpdate{
		ToolCallID: "child42:call1",
		Title:      &title,
		Status:     &status,
		Content: []any{
			map[string]any{"type": "resource_link", "name": "spec.md", "uri": "file:///spec.md"},
		},
	})
	if !handled || tr.ActiveCount() != 1 {
		t.Fatalf("HandleRelayedToolCallUpdate failed: handled=%v count=%d", handled, tr.ActiveCount())
	}

	time.Sleep(50 * time.Millisecond)
	tr.FinishAll(false, "")

	mu.Lock()
	defer mu.Unlock()
	if len(started) != 1 || len(deltas) == 0 || len(dones) != 1 {
		t.Fatalf("unexpected subagent lifecycle: started=%v deltas=%v dones=%v", started, deltas, dones)
	}
	if !strings.Contains(dones[0], "[spec.md](file:///spec.md)") {
		t.Fatalf("expected resource_link in subagent output, got %q", dones[0])
	}
}

func TestSubagentTranslatorHandleChildSessionUpdate(t *testing.T) {
	var mu sync.Mutex
	var startLabels []string
	var dones []string

	tr := NewSubagentTranslator("opencode", 15*time.Millisecond, SubagentEmitter{
		OnStart: func(_, _ string, in map[string]any) {
			mu.Lock()
			startLabels = append(startLabels, strFromAny(in["label"]))
			mu.Unlock()
		},
		OnDone: func(callID, _, out string, isErr bool) {
			mu.Lock()
			dones = append(dones, callID+":"+out)
			if isErr {
				dones = append(dones, "ERR")
			}
			mu.Unlock()
		},
	})
	defer tr.Dispose()

	// 内部工具 completed 绝不能提前把子代理标记为终态。
	if !tr.HandleChildSessionUpdate("child-sess-9", "Research Worker", RawSessionUpdate{
		"sessionUpdate": "tool_call_update",
		"toolCallId":    "inner-1",
		"title":         "grep symbols",
		"status":        "completed",
	}) {
		t.Fatal("expected tool_call_update handled")
	}
	if !tr.HandleChildSessionUpdate("child-sess-9", "Research Worker", RawSessionUpdate{
		"sessionUpdate": "agent_message_chunk",
		"content":       map[string]any{"type": "text", "text": "found 3 matches"},
	}) {
		t.Fatal("expected agent_message_chunk handled")
	}
	mu.Lock()
	doneBeforeIdle := len(dones)
	mu.Unlock()
	if doneBeforeIdle != 0 {
		t.Fatalf("inner tool completed must not terminate child subagent early, dones=%v", dones)
	}

	// state_update idle 驱动子代理正常完成。
	if !tr.HandleChildSessionUpdate("child-sess-9", "Research Worker", RawSessionUpdate{
		"sessionUpdate": "state_update",
		"state":         "idle",
		"stopReason":    "end_turn",
		"usage":         map[string]any{"totalTokens": 120},
	}) {
		t.Fatal("expected state_update idle handled")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(startLabels) != 1 || startLabels[0] != "Research Worker" {
		t.Fatalf("unexpected child start labels: %v", startLabels)
	}
	if len(dones) != 1 || !strings.Contains(dones[0], "grep symbols") || !strings.Contains(dones[0], "found 3 matches") {
		t.Fatalf("unexpected child done output: %v", dones)
	}
}

func TestWave3CSessionInfoPlanNoticeTerminalAndFileURIDiffs(t *testing.T) {
	// 1. ExtractSessionInfoUpdate 区分显式 title: null 与省略，保留 _meta。
	siNull, ok := ExtractSessionInfoUpdate(RawSessionUpdate{
		"sessionUpdate": "session_info_update",
		"title":         nil,
		"_meta":         map[string]any{"opencode/compaction": true, "kiro.usagePercentage": 42.5},
	})
	if !ok || !siNull.HasTitle || siNull.Title != nil || siNull.Meta["opencode/compaction"] != true {
		t.Fatalf("session_info_update null title mismatch: ok=%v got=%+v", ok, siNull)
	}
	siOmit, ok := ExtractSessionInfoUpdate(RawSessionUpdate{
		"sessionUpdate": "session_info_update",
		"_meta":         map[string]any{"opencode/retry": 2},
	})
	if !ok || siOmit.HasTitle || siOmit.Meta["opencode/retry"] != 2 {
		t.Fatalf("session_info_update omitted title mismatch: ok=%v got=%+v", ok, siOmit)
	}

	// 2. ExtractPlanUpdate 覆盖 v1 plan、v2 items/markdown/file 与 plan_removed。
	pV1, ok := ExtractPlanUpdate(RawSessionUpdate{
		"sessionUpdate": "plan",
		"steps": []any{
			map[string]any{"content": "Step 1", "status": "completed"},
			map[string]any{"content": "Step 2", "status": "canceled"},
		},
	})
	if !ok || pV1.Type != PlanTypeItems || len(pV1.Entries) != 2 || pV1.Entries[1].Status != PlanStatusCancelled {
		t.Fatalf("v1 plan extract mismatch: ok=%v got=%+v", ok, pV1)
	}
	pMD, ok := ExtractPlanUpdate(RawSessionUpdate{
		"sessionUpdate": "plan_update",
		"plan":          map[string]any{"planId": "p-md", "type": "markdown", "content": "# Plan\n- item"},
	})
	if !ok || pMD.PlanID != "p-md" || pMD.Type != PlanTypeMarkdown || !strings.Contains(pMD.Content, "# Plan") {
		t.Fatalf("v2 markdown plan mismatch: ok=%v got=%+v", ok, pMD)
	}
	pFile, ok := ExtractPlanUpdate(RawSessionUpdate{
		"sessionUpdate": "plan_update",
		"plan":          map[string]any{"planId": "p-file", "type": "file", "uri": "file:///workspace/PLAN.md"},
	})
	if !ok || pFile.Type != PlanTypeFile || pFile.URI != "file:///workspace/PLAN.md" {
		t.Fatalf("v2 file plan mismatch: ok=%v got=%+v", ok, pFile)
	}
	pRem, ok := ExtractPlanUpdate(RawSessionUpdate{"sessionUpdate": "plan_removed", "planId": "p-md"})
	if !ok || !pRem.Removed || pRem.PlanID != "p-md" {
		t.Fatalf("plan_removed mismatch: ok=%v got=%+v", ok, pRem)
	}

	// 3. ExtractNoticeUpdate。
	notice, ok := ExtractNoticeUpdate(RawSessionUpdate{
		"sessionUpdate": "notice",
		"severity":      "warn",
		"title":         "Rate limit",
		"description":   "Retrying in 2s",
	})
	if !ok || notice.Severity != "warning" || notice.Title != "Rate limit" || notice.Description != "Retrying in 2s" {
		t.Fatalf("ExtractNoticeUpdate mismatch: ok=%v got=%+v", ok, notice)
	}

	// 4. TerminalStreamDecoder：跨帧多字节 UTF-8 切分无乱码、exitStatus 刷尾、16 MiB 超限拒收、256 KiB 尾部截断。
	dec := NewTerminalStreamDecoder()
	fullUTF8 := []byte("你好🚀世界\n")
	parts := [][]byte{fullUTF8[:2], fullUTF8[2:5], fullUTF8[5:]}
	var joined strings.Builder
	for _, chunk := range parts {
		res, handled, err := dec.ConsumeRaw(RawSessionUpdate{
			"sessionUpdate": "terminal_output_chunk",
			"terminalId":    "term-1",
			"data":          base64.StdEncoding.EncodeToString(chunk),
		})
		if err != nil || !handled {
			t.Fatalf("terminal chunk failed: handled=%v err=%v", handled, err)
		}
		joined.WriteString(res.Delta)
	}
	if joined.String() != string(fullUTF8) {
		t.Fatalf("cross-frame UTF-8 corrupted: got %q want %q", joined.String(), string(fullUTF8))
	}

	resIncomplete, _, err := dec.ConsumeRaw(RawSessionUpdate{
		"sessionUpdate": "terminal_output_chunk",
		"terminalId":    "term-1",
		"data":          base64.StdEncoding.EncodeToString([]byte{0xE4, 0xBD}),
	})
	if err != nil || resIncomplete.Delta != "" {
		t.Fatalf("incomplete UTF-8 must buffer instead of emitting broken rune: delta=%q err=%v", resIncomplete.Delta, err)
	}
	resExit, _, err := dec.ConsumeRaw(RawSessionUpdate{
		"sessionUpdate": "terminal_update",
		"terminalId":    "term-1",
		"exitStatus":    map[string]any{"exitCode": 0},
	})
	if err != nil || resExit.ExitStatus == nil || *resExit.ExitStatus.ExitCode != 0 || resExit.Delta == "" {
		t.Fatalf("exitStatus must flush trailing pending bytes: %+v err=%v", resExit, err)
	}

	// 精确 16 MiB 合法帧必须通过（不受 DecodedLen off-by-2 误拒），16 MiB + 1 字节必须拒绝。
	exact16MiB := make([]byte, MaxTerminalChunkRawBytes)
	exactRes, _, err := dec.ConsumeRaw(RawSessionUpdate{
		"sessionUpdate": "terminal_output_chunk",
		"terminalId":    "term-16m",
		"data":          base64.StdEncoding.EncodeToString(exact16MiB),
	})
	if err != nil || !exactRes.Truncated || len(exactRes.Tail) > MaxTerminalTailBytes {
		t.Fatalf("exact 16 MiB terminal chunk must be accepted: truncated=%v len=%d err=%v", exactRes.Truncated, len(exactRes.Tail), err)
	}
	oversizeB64 := base64.StdEncoding.EncodeToString(make([]byte, MaxTerminalChunkRawBytes+1))
	if _, _, err := dec.ConsumeRaw(RawSessionUpdate{
		"sessionUpdate": "terminal_output_chunk",
		"terminalId":    "term-big",
		"data":          oversizeB64,
	}); err == nil {
		t.Fatal("terminal chunk exceeding 16 MiB must fail")
	}

	bigChunk := []byte(strings.Repeat("中", (MaxTerminalTailBytes/3)+200))
	resTail, _, err := dec.ConsumeRaw(RawSessionUpdate{
		"sessionUpdate": "terminal_output_chunk",
		"terminalId":    "term-tail",
		"data":          base64.StdEncoding.EncodeToString(bigChunk),
	})
	if err != nil || !resTail.Truncated || len(resTail.Tail) > MaxTerminalTailBytes || !utf8.ValidString(resTail.Tail) {
		t.Fatalf("terminal tail truncation violated: truncated=%v len=%d valid=%v err=%v", resTail.Truncated, len(resTail.Tail), utf8.ValidString(resTail.Tail), err)
	}

	// 5. v2 diff.changes（move/delete/add/modify/copy）与 Kiro file:// URI 路径归一。
	v2Diffs := ExtractToolDiffs(map[string]any{
		"content": []any{
			map[string]any{
				"type": "diff",
				"changes": []any{
					map[string]any{"operation": "move", "oldPath": "file:///tmp/old.go", "path": "file:///tmp/new.go"},
					map[string]any{"operation": "delete", "path": "file:///tmp/del.go"},
					map[string]any{"operation": "add", "path": "file:///C:/repo/add.go", "newText": "package add"},
					map[string]any{"operation": "modify", "path": "file:///tmp/mod%20file.go"},
					map[string]any{"operation": "modify"},
				},
			},
		},
	}, "file:///tmp/fallback.go")
	if len(v2Diffs) != 6 {
		t.Fatalf("expected 6 normalized v2 change diffs, got %+v", v2Diffs)
	}
	if v2Diffs[0].Path != "/tmp/old.go" || !v2Diffs[0].Deleted || v2Diffs[1].Path != "/tmp/new.go" || v2Diffs[1].PreImageState != pluginapi.EngineFilePreImageMissing {
		t.Fatalf("move diff mismatch: %+v %+v", v2Diffs[0], v2Diffs[1])
	}
	if v2Diffs[2].Path != "/tmp/del.go" || !v2Diffs[2].Deleted || v2Diffs[3].Path != "C:/repo/add.go" || v2Diffs[4].Path != "/tmp/mod file.go" || v2Diffs[5].Path != "/tmp/fallback.go" {
		t.Fatalf("file:// URI normalization mismatch: %+v", v2Diffs[2:])
	}
	evURI, err := BuildFileWillWriteEvent("t1", "s1", "file:///tmp/kiro.go", pluginapi.EngineFilePreImagePresent)
	if err != nil || evURI.DiffPath != "/tmp/kiro.go" {
		t.Fatalf("BuildFileWillWriteEvent must normalize file:// URI: ev=%+v err=%v", evURI, err)
	}
}

func TestSubagentTranslatorDeduplicatesStatusTransitionsAndUpgradesMeta(t *testing.T) {
	var (
		mu      sync.Mutex
		starts  []map[string]any
		updates []map[string]any
		deltas  []string
		dones   []string
	)
	deltaCh := make(chan struct{}, 8)

	tr := NewSubagentTranslator("antigravity", 15*time.Millisecond, SubagentEmitter{
		OnStart: func(_, _ string, in map[string]any) {
			mu.Lock()
			starts = append(starts, in)
			mu.Unlock()
		},
		OnUpdateStart: func(_, _ string, in map[string]any) {
			mu.Lock()
			updates = append(updates, in)
			mu.Unlock()
		},
		OnDelta: func(_, delta string) {
			mu.Lock()
			deltas = append(deltas, delta)
			mu.Unlock()
			select {
			case deltaCh <- struct{}{}:
			default:
			}
		},
		OnDone: func(_, _, out string, _ bool) {
			mu.Lock()
			dones = append(dones, out)
			mu.Unlock()
		},
	})
	defer tr.Dispose()

	// 1. 同一窗口内 3 条命令各自 pending -> in_progress -> completed，必须原地折叠为 3 条记录。
	cmds := []struct {
		id  string
		cmd string
	}{
		{"c1", "git rev-parse HEAD"},
		{"c2", "git grep -n progress"},
		{"c3", "git show HEAD:opsx.mjs"},
	}
	for _, item := range cmds {
		for _, st := range []string{"pending", "in_progress", "completed"} {
			tr.HandleActivity(ChildActivity{
				ChildID:     "d7daf9d7-1234",
				Line:        "[" + st + "] " + item.cmd,
				ToolCallKey: "d7daf9d7-1234:" + item.id,
				IsToolCall:  true,
			})
		}
	}

	select {
	case <-deltaCh:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for coalesced delta")
	}

	// 2. 迟到的派发元数据必须覆盖占位 label，并同步补齐 agent/description/prompt/model/childSessionId。
	tr.HandleActivity(ChildActivity{
		ChildID:     "d7daf9d7-1234",
		Label:       "业务规则复核",
		Agent:       "业务规则复核",
		Description: "审查重要业务规则与场景对照",
		Prompt:      "审查重要业务规则与场景对照\n核验全部边界条件",
		Model:       "gemini-pro",
	})
	tr.FinishAll(false, "")

	mu.Lock()
	defer mu.Unlock()
	if len(starts) != 1 || starts[0]["childSessionId"] != "d7daf9d7-1234" {
		t.Fatalf("expected initial start with childSessionId, got %+v", starts)
	}
	if len(updates) == 0 {
		t.Fatal("expected metadata upgrade emitted via OnUpdateStart")
	}
	lastUpd := updates[len(updates)-1]
	if lastUpd["label"] != "业务规则复核" || lastUpd["agent"] != "业务规则复核" ||
		lastUpd["description"] != "审查重要业务规则与场景对照" || lastUpd["model"] != "gemini-pro" ||
		lastUpd["activity"] != "git show HEAD:opsx.mjs" || lastUpd["toolCalls"] != 3 {
		t.Fatalf("unexpected upgraded subagent tool input: %+v", lastUpd)
	}
	if len(deltas) == 0 {
		t.Fatal("expected coalesced delta")
	}
	deltaLines := strings.Split(strings.TrimSpace(deltas[0]), "\n")
	if len(deltaLines) != 3 {
		t.Fatalf("expected 3 deduplicated lines in delta instead of 9, got %d: %q", len(deltaLines), deltaLines)
	}
	if len(dones) != 1 {
		t.Fatalf("expected 1 done event, got %d", len(dones))
	}
	doneLines := strings.Split(strings.TrimSpace(dones[0]), "\n")
	if len(doneLines) != 3 || doneLines[0] != "[completed] git rev-parse HEAD" || doneLines[2] != "[completed] git show HEAD:opsx.mjs" {
		t.Fatalf("expected 3 deduplicated final lines, got %q", doneLines)
	}
}
