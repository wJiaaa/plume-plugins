package trace

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func makeTestEvent(sid string, seq int64, at int64, src pluginapi.TelemetrySource, summary string) pluginapi.TelemetryEvent {
	return pluginapi.TelemetryEvent{
		Seq:       seq,
		SessionID: sid,
		EngineID:  "plume.default-harness",
		At:        at,
		Source:    src,
		Status:    pluginapi.TelemetryStatusDone,
		Summary:   summary,
	}
}

func TestStoreAppendReloadCorruptAndDroppedCount(t *testing.T) {
	dir := t.TempDir()
	st := NewStore(StoreOptions{DataDir: dir, MaxMemSessions: 4})

	// 写入 seq 1、2、5（跳号 3、4 => dropped=2）。
	if _, err := st.Append(makeTestEvent("sess/a:1", 1, 1000, pluginapi.TelemetrySourceUser, "hello")); err != nil {
		t.Fatalf("append 1: %v", err)
	}
	if _, err := st.Append(makeTestEvent("sess/a:1", 2, 1100, pluginapi.TelemetrySourceRequest, "req-1")); err != nil {
		t.Fatalf("append 2: %v", err)
	}
	if _, err := st.Append(makeTestEvent("sess/a:1", 5, 1200, pluginapi.TelemetrySourceAssistant, "reply-1")); err != nil {
		t.Fatalf("append 5: %v", err)
	}

	snap, found, err := st.Events("sess/a:1")
	if err != nil || !found {
		t.Fatalf("events live: found=%v err=%v", found, err)
	}
	if len(snap.Events) != 3 || snap.DroppedCount != 2 {
		t.Fatalf("unexpected live snap: len=%d dropped=%d", len(snap.Events), snap.DroppedCount)
	}

	// 向文件末尾注入一条崩溃残行与一条无效 JSON 行，重启后须容错跳过并保留全部合法记录。
	fpath := st.sessionFilePath("sess/a:1")
	f, err := os.OpenFile(fpath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open jsonl: %v", err)
	}
	_, _ = f.WriteString("{corrupted-half-line\n{\"seq\":6,\"sessionId\":\"sess/a:1\"}\n")
	ev8 := makeTestEvent("sess/a:1", 8, 1500, pluginapi.TelemetrySourceLifecycle, "ended")
	raw8, _ := json.Marshal(ev8)
	_, _ = f.Write(append(raw8, '\n'))
	_ = f.Close()

	st2 := NewStore(StoreOptions{DataDir: dir, MaxMemSessions: 4})
	snap2, found2, err2 := st2.Events("sess/a:1")
	if err2 != nil || !found2 {
		t.Fatalf("events reload: found=%v err=%v", found2, err2)
	}
	if len(snap2.Events) != 4 {
		t.Fatalf("expected 4 valid events after skipping corrupt lines, got %d", len(snap2.Events))
	}
	// seq 1 -> 2 -> 5 (+2) -> 8 (+2) = 4
	if snap2.DroppedCount != 4 {
		t.Fatalf("expected droppedCount=4 after reload, got %d", snap2.DroppedCount)
	}
}

func TestStoreTruncateAndDelete(t *testing.T) {
	dir := t.TempDir()
	st := NewStore(StoreOptions{DataDir: dir})

	for i := int64(1); i <= 4; i++ {
		ev := makeTestEvent("s-trunc", i, i*1000, pluginapi.TelemetrySourceUser, fmt.Sprintf("msg-%d", i))
		if _, err := st.Append(ev); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}

	// 截断 cutoffMs=3000 须删除 At >= 3000（即 3000、4000），保留 1000、2000。
	_, changed, err := st.TruncateAfter("s-trunc", 3000)
	if err != nil || !changed {
		t.Fatalf("truncate 3000: changed=%v err=%v", changed, err)
	}
	snap, found, err := st.Events("s-trunc")
	if err != nil || !found || len(snap.Events) != 2 {
		t.Fatalf("after truncate 3000: found=%v len=%d err=%v", found, len(snap.Events), err)
	}

	// 新 Store 从磁盘冷读验证原子重写已落盘。
	stReload := NewStore(StoreOptions{DataDir: dir})
	snapReload, foundReload, err := stReload.Events("s-trunc")
	if err != nil || !foundReload || len(snapReload.Events) != 2 || snapReload.Events[1].At != 2000 {
		t.Fatalf("reload after truncate: found=%v len=%d err=%v", foundReload, len(snapReload.Events), err)
	}

	// 截断 cutoffMs=500 全部清空并删除文件。
	_, changedAll, err := stReload.TruncateAfter("s-trunc", 500)
	if err != nil || !changedAll {
		t.Fatalf("truncate all: changed=%v err=%v", changedAll, err)
	}
	if _, foundAfter, _ := stReload.Events("s-trunc"); foundAfter {
		t.Fatal("expected session file removed when all events truncated")
	}

	// DeleteSession 清理缓存与文件。
	if _, err := stReload.Append(makeTestEvent("s-del", 1, 1000, pluginapi.TelemetrySourceUser, "bye")); err != nil {
		t.Fatalf("append s-del: %v", err)
	}
	if _, err := stReload.DeleteSession("s-del"); err != nil {
		t.Fatalf("delete session: %v", err)
	}
	if _, foundDel, _ := stReload.Events("s-del"); foundDel {
		t.Fatal("expected deleted session not found")
	}
}

func TestStoreTruncatePreservesSeqBaselineInMemoryAndOnDisk(t *testing.T) {
	dir := t.TempDir()
	st := NewStore(StoreOptions{DataDir: dir})

	// 1. 追加 seq 1..10，截断 6..10 后追加连续 seq 11，内存与重启冷读均不得误报丢帧。
	for i := int64(1); i <= 10; i++ {
		if _, err := st.Append(makeTestEvent("s-seq", i, i*1000, pluginapi.TelemetrySourceUser, fmt.Sprintf("e-%d", i))); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	if _, changed, err := st.TruncateAfter("s-seq", 5500); err != nil || !changed {
		t.Fatalf("truncate 5500: changed=%v err=%v", changed, err)
	}
	if _, err := st.Append(makeTestEvent("s-seq", 11, 11000, pluginapi.TelemetrySourceAssistant, "e-11")); err != nil {
		t.Fatalf("append 11: %v", err)
	}
	snapLive, foundLive, err := st.Events("s-seq")
	if err != nil || !foundLive || len(snapLive.Events) != 6 || snapLive.DroppedCount != 0 {
		t.Fatalf("live after truncate+append11: found=%v len=%d dropped=%d err=%v", foundLive, len(snapLive.Events), snapLive.DroppedCount, err)
	}

	stReload := NewStore(StoreOptions{DataDir: dir})
	snapDisk, foundDisk, err := stReload.Events("s-seq")
	if err != nil || !foundDisk || len(snapDisk.Events) != 6 || snapDisk.DroppedCount != 0 {
		t.Fatalf("reload after truncate+append11: found=%v len=%d dropped=%d err=%v", foundDisk, len(snapDisk.Events), snapDisk.DroppedCount, err)
	}

	// 2. 真实跳号（11 -> 14，缺 12、13）仍须准确统计 dropped=2；二次截断移除 14 后再追加 15 须恢复 dropped=0。
	if _, err := stReload.Append(makeTestEvent("s-seq", 14, 14000, pluginapi.TelemetrySourceAssistant, "e-14")); err != nil {
		t.Fatalf("append 14: %v", err)
	}
	snapGap, _, err := stReload.Events("s-seq")
	if err != nil || snapGap.DroppedCount != 2 {
		t.Fatalf("expected dropped=2 on real gap 11->14, got %+v err=%v", snapGap, err)
	}
	if _, changed, err := stReload.TruncateAfter("s-seq", 12000); err != nil || !changed {
		t.Fatalf("second truncate 12000: changed=%v err=%v", changed, err)
	}
	stReload2 := NewStore(StoreOptions{DataDir: dir})
	if _, err := stReload2.Append(makeTestEvent("s-seq", 15, 15000, pluginapi.TelemetrySourceAssistant, "e-15")); err != nil {
		t.Fatalf("append 15: %v", err)
	}
	snapAfter2, foundAfter2, err := stReload2.Events("s-seq")
	if err != nil || !foundAfter2 || len(snapAfter2.Events) != 7 || snapAfter2.DroppedCount != 0 {
		t.Fatalf("after second truncate+append15: found=%v len=%d dropped=%d err=%v", foundAfter2, len(snapAfter2.Events), snapAfter2.DroppedCount, err)
	}

	// 3. 全量截断清空全部事件后：Events 返回 found=false，重启追加 seq 16 无误报，追加 seq 19 精准统计 dropped=2。
	if _, changed, err := stReload2.TruncateAfter("s-seq", 500); err != nil || !changed {
		t.Fatalf("truncate all: changed=%v err=%v", changed, err)
	}
	stReload3 := NewStore(StoreOptions{DataDir: dir})
	if _, foundEmpty, err := stReload3.Events("s-seq"); err != nil || foundEmpty {
		t.Fatalf("expected found=false after truncating all events, got found=%v err=%v", foundEmpty, err)
	}
	if _, err := stReload3.Append(makeTestEvent("s-seq", 16, 16000, pluginapi.TelemetrySourceUser, "e-16")); err != nil {
		t.Fatalf("append 16: %v", err)
	}
	if _, err := stReload3.Append(makeTestEvent("s-seq", 19, 19000, pluginapi.TelemetrySourceAssistant, "e-19")); err != nil {
		t.Fatalf("append 19: %v", err)
	}
	stReload4 := NewStore(StoreOptions{DataDir: dir})
	snapFull, foundFull, err := stReload4.Events("s-seq")
	if err != nil || !foundFull || len(snapFull.Events) != 2 || snapFull.DroppedCount != 2 {
		t.Fatalf("after full truncate+16+19: found=%v len=%d dropped=%d err=%v", foundFull, len(snapFull.Events), snapFull.DroppedCount, err)
	}
}

func TestStoreDiskQuotaGCAndMemoryLRU(t *testing.T) {
	dir := t.TempDir()
	st := NewStore(StoreOptions{
		DataDir:         dir,
		MaxMemSessions:  2,
		MaxDiskSessions: 3,
		MaxDiskBytes:    10 * 1024 * 1024,
	})

	baseTime := time.Now().Add(-10 * time.Minute)
	for i := 1; i <= 5; i++ {
		sid := fmt.Sprintf("s-%d", i)
		if _, err := st.Append(makeTestEvent(sid, 1, int64(i*1000), pluginapi.TelemetrySourceUser, sid)); err != nil {
			t.Fatalf("append %s: %v", sid, err)
		}
		// 显式拉开 mtime 顺序，确保 LRU 淘汰最老文件可确定验证。
		mt := baseTime.Add(time.Duration(i) * time.Minute)
		_ = os.Chtimes(st.sessionFilePath(sid), mt, mt)
	}
	if err := st.EnforceQuota(); err != nil {
		t.Fatalf("enforce quota: %v", err)
	}

	entries, err := os.ReadDir(st.SessionsDir())
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	jsonlCount := 0
	for _, de := range entries {
		if filepath.Ext(de.Name()) == ".jsonl" {
			jsonlCount++
		}
	}
	if jsonlCount > 3 {
		t.Fatalf("expected <= 3 session files after quota GC, got %d", jsonlCount)
	}
	// 最新的 s-4 / s-5 必须保留，最旧的 s-1 必须被回收。
	if _, foundOld, _ := st.Events("s-1"); foundOld {
		t.Fatal("expected oldest session s-1 evicted by disk quota GC")
	}
	if _, foundNew, _ := st.Events("s-5"); !foundNew {
		t.Fatal("expected newest session s-5 retained")
	}

	// 验证磁盘字节配额也能回收超额旧文件。
	stBytes := NewStore(StoreOptions{
		DataDir:         t.TempDir(),
		MaxMemSessions:  2,
		MaxDiskSessions: 50,
		MaxDiskBytes:    600,
	})
	bigText := fmt.Sprintf("%-350s", "payload")
	for i := 1; i <= 4; i++ {
		sid := fmt.Sprintf("b-%d", i)
		ev := makeTestEvent(sid, 1, int64(i*1000), pluginapi.TelemetrySourceAssistant, "big")
		ev.Output = bigText
		if _, err := stBytes.Append(ev); err != nil {
			t.Fatalf("append bytes %s: %v", sid, err)
		}
		mt := baseTime.Add(time.Duration(i) * time.Minute)
		_ = os.Chtimes(stBytes.sessionFilePath(sid), mt, mt)
	}
	if err := stBytes.EnforceQuota(); err != nil {
		t.Fatalf("enforce bytes quota: %v", err)
	}
	var totalBytes int64
	deList, _ := os.ReadDir(stBytes.SessionsDir())
	for _, de := range deList {
		if info, err := de.Info(); err == nil {
			totalBytes += info.Size()
		}
	}
	if totalBytes > 600 {
		t.Fatalf("expected total disk bytes <= 600 after GC, got %d", totalBytes)
	}
}

func TestBuildEntriesAggregationAndToolMerge(t *testing.T) {
	events := []pluginapi.TelemetryEvent{
		{
			Seq: 1, SessionID: "s1", At: 1000, Source: pluginapi.TelemetrySourceUser,
			Status: pluginapi.TelemetryStatusDone, Summary: "turn 1 prompt",
		},
		{
			Seq: 2, SessionID: "s1", At: 1050, Source: pluginapi.TelemetrySourceHook,
			Status: pluginapi.TelemetryStatusDone, Summary: "prompt.submit",
			HookTrace: &pluginapi.TelemetryHookTrace{
				Hook: "prompt.submit", Inner: "ran",
				Layers: []pluginapi.TelemetryHookPass{{Plugin: "p.guard", Order: 10, Outcome: "next"}},
			},
		},
		{
			Seq: 3, SessionID: "s1", At: 1100, Source: pluginapi.TelemetrySourceRequest,
			Status: pluginapi.TelemetryStatusDone, Summary: "gpt-5 request", RequestID: "req-1",
			Provider: "openai", Model: "gpt-5", StartedAt: 1100, FinishedAt: 1400, DurationMs: 300,
			Usage:   &pluginapi.TelemetryUsage{Input: 100, Output: 50, CostUSD: 0.01},
			Request: &pluginapi.TelemetryRequestMeta{MessageCount: 4, ToolCount: 2, ToolNames: []string{"bash", "read"}, StopReason: "tool_use"},
		},
		{
			Seq: 4, SessionID: "s1", At: 1110, Source: pluginapi.TelemetrySourceHook,
			Status: pluginapi.TelemetryStatusDone, Summary: "model.context", RequestID: "req-1",
			HookTrace: &pluginapi.TelemetryHookTrace{Hook: "model.context", Inner: "ran"},
		},
		{
			Seq: 5, SessionID: "s1", At: 1500, Source: pluginapi.TelemetrySourceToolCall,
			Status: pluginapi.TelemetryStatusRunning, Summary: "tool bash", ToolName: "bash", CallID: "call-1", StartedAt: 1500,
		},
		{
			Seq: 6, SessionID: "s1", At: 1520, Source: pluginapi.TelemetrySourceHook,
			Status: pluginapi.TelemetryStatusDone, Summary: "tool.approve", CallID: "call-1",
			HookTrace: &pluginapi.TelemetryHookTrace{Hook: "tool.approve", Inner: "ran"},
		},
		{
			Seq: 7, SessionID: "s1", At: 1530, Source: pluginapi.TelemetrySourceHook,
			Status: pluginapi.TelemetryStatusDone, Summary: "tool.execute", CallID: "call-1",
			HookTrace: &pluginapi.TelemetryHookTrace{Hook: "tool.execute", Inner: "ran"},
		},
		{
			Seq: 8, SessionID: "s1", At: 1850, Source: pluginapi.TelemetrySourceToolResult,
			Status: pluginapi.TelemetryStatusError, Summary: "bash failed", ToolName: "bash", CallID: "call-1", DurationMs: 350,
		},
	}

	entries := BuildEntries(events)
	// 8 条事件中 3 条挂钩 hook 被合并（seq 4/6/7），应剩余 5 条。
	if len(entries) != 5 {
		t.Fatalf("expected 5 aggregated entries, got %d: %+v", len(entries), entries)
	}
	if entries[0].Turn != 1 || entries[1].Source != pluginapi.TelemetrySourceHook {
		t.Fatalf("unexpected standalone hook or turn: %+v", entries[:2])
	}
	if len(entries[2].Hooks) != 1 || entries[2].Hooks[0].Hook != "model.context" {
		t.Fatalf("expected model.context hook attached to request: %+v", entries[2].Hooks)
	}
	if entries[2].Request == nil || entries[2].Request.ToolCount != 2 {
		t.Fatalf("expected request metadata preserved: %+v", entries[2].Request)
	}
	toolCall := entries[3]
	if toolCall.Source != pluginapi.TelemetrySourceToolCall {
		t.Fatalf("expected tool-call at index 3, got %s", toolCall.Source)
	}
	// tool.execute 须排在 tool.approve 之前。
	if len(toolCall.Hooks) != 2 || toolCall.Hooks[0].Hook != "tool.execute" || toolCall.Hooks[1].Hook != "tool.approve" {
		t.Fatalf("expected sorted tool hooks [tool.execute, tool.approve], got %+v", toolCall.Hooks)
	}
	// tool-call 须吸收 tool-result 的终态与耗时。
	if toolCall.Status != pluginapi.TelemetryStatusError || toolCall.DurationMs != 350 || toolCall.FinishedAt != 1850 {
		t.Fatalf("expected tool-call merged status/duration/finishedAt, got status=%s dur=%d fin=%d",
			toolCall.Status, toolCall.DurationMs, toolCall.FinishedAt)
	}
}

func TestBuildEntriesExplicitTurnMixedWithZeroTurnEvents(t *testing.T) {
	// 验证带显式 Turn 的 lifecycle/user/request 与缺省 Turn=0 的 tool-call/tool-result/turn-end 混排时，
	// user 绝不会把轮次重复加一导致同一轮被撕成交替的「第 1 轮 / 第 2 轮」。
	events := []pluginapi.TelemetryEvent{
		{Seq: 1, SessionID: "s1", At: 1000, Turn: 1, Source: pluginapi.TelemetrySourceLifecycle, Status: pluginapi.TelemetryStatusRunning, Summary: "turn start"},
		{Seq: 2, SessionID: "s1", At: 1001, Turn: 1, Source: pluginapi.TelemetrySourceUser, Status: pluginapi.TelemetryStatusDone, Summary: "turn 1 prompt"},
		{Seq: 3, SessionID: "s1", At: 1002, Turn: 1, Source: pluginapi.TelemetrySourceSystem, Status: pluginapi.TelemetryStatusDone, Summary: "system"},
		{Seq: 4, SessionID: "s1", At: 1010, Turn: 1, Source: pluginapi.TelemetrySourceRequest, Status: pluginapi.TelemetryStatusDone, Summary: "req 1"},
		{Seq: 5, SessionID: "s1", At: 1020, Turn: 0, Source: pluginapi.TelemetrySourceToolCall, Status: pluginapi.TelemetryStatusRunning, Summary: "tool read", CallID: "c1"},
		{Seq: 6, SessionID: "s1", At: 1030, Turn: 0, Source: pluginapi.TelemetrySourceToolResult, Status: pluginapi.TelemetryStatusDone, Summary: "read done", CallID: "c1"},
		{Seq: 7, SessionID: "s1", At: 1040, Turn: 1, Source: pluginapi.TelemetrySourceRequest, Status: pluginapi.TelemetryStatusDone, Summary: "req 2"},
		{Seq: 8, SessionID: "s1", At: 1050, Turn: 0, Source: pluginapi.TelemetrySourceLifecycle, Status: pluginapi.TelemetryStatusDone, Summary: "turn end: done"},
		{Seq: 9, SessionID: "s1", At: 2000, Turn: 2, Source: pluginapi.TelemetrySourceLifecycle, Status: pluginapi.TelemetryStatusRunning, Summary: "turn start"},
		{Seq: 10, SessionID: "s1", At: 2001, Turn: 2, Source: pluginapi.TelemetrySourceUser, Status: pluginapi.TelemetryStatusDone, Summary: "turn 2 prompt"},
		{Seq: 11, SessionID: "s1", At: 2020, Turn: 0, Source: pluginapi.TelemetrySourceToolCall, Status: pluginapi.TelemetryStatusRunning, Summary: "tool bash", CallID: "c2"},
		{Seq: 12, SessionID: "s1", At: 2030, Turn: 0, Source: pluginapi.TelemetrySourceLifecycle, Status: pluginapi.TelemetryStatusDone, Summary: "turn end: done"},
	}
	entries := BuildEntries(events)
	if len(entries) != 12 {
		t.Fatalf("expected 12 entries, got %d", len(entries))
	}
	for i := 0; i < 8; i++ {
		if entries[i].Turn != 1 {
			t.Fatalf("entry %d (%s) should stay in turn 1, got turn %d", i, entries[i].Source, entries[i].Turn)
		}
	}
	for i := 8; i < 12; i++ {
		if entries[i].Turn != 2 {
			t.Fatalf("entry %d (%s) should stay in turn 2, got turn %d", i, entries[i].Source, entries[i].Turn)
		}
	}

	// 纯 Turn=0（如历史消息还原）时，每次 user 仍须正常递增轮次号。
	histLike := []pluginapi.TelemetryEvent{
		{Seq: 1, SessionID: "s2", At: 1000, Source: pluginapi.TelemetrySourceUser, Summary: "u1"},
		{Seq: 2, SessionID: "s2", At: 1010, Source: pluginapi.TelemetrySourceAssistant, Summary: "a1"},
		{Seq: 3, SessionID: "s2", At: 2000, Source: pluginapi.TelemetrySourceUser, Summary: "u2"},
		{Seq: 4, SessionID: "s2", At: 2010, Source: pluginapi.TelemetrySourceAssistant, Summary: "a2"},
	}
	histEntries := BuildEntries(histLike)
	if histEntries[0].Turn != 1 || histEntries[1].Turn != 1 || histEntries[2].Turn != 2 || histEntries[3].Turn != 2 {
		t.Fatalf("expected zero-turn events grouped as [1,1,2,2], got %+v", histEntries)
	}
}

func TestStoreOutOfOrderReconciliationAndRestartEpoch(t *testing.T) {
	dir := t.TempDir()
	st := NewStore(StoreOptions{DataDir: dir})

	// 1. 中段乱序 [1, 2, 4, 3, 5]：迟到的 seq=3 必须回补 droppedCount 至 0 并按 Seq 归位（内存与冷读一致）。
	for _, seq := range []int64{1, 2, 4, 3, 5} {
		if _, err := st.Append(makeTestEvent("s-ooo", seq, 1000+seq, pluginapi.TelemetrySourceRequest, fmt.Sprintf("e-%d", seq))); err != nil {
			t.Fatalf("append %d: %v", seq, err)
		}
	}
	for label, loader := range map[string]*Store{
		"live":   st,
		"reload": NewStore(StoreOptions{DataDir: dir}),
	} {
		snap, found, err := loader.Events("s-ooo")
		if err != nil || !found {
			t.Fatalf("%s events: found=%v err=%v", label, found, err)
		}
		if snap.DroppedCount != 0 || len(snap.Events) != 5 {
			t.Fatalf("%s expected 5 events and droppedCount=0, got len=%d dropped=%d", label, len(snap.Events), snap.DroppedCount)
		}
		for i, ev := range snap.Events {
			if ev.Seq != int64(i+1) {
				t.Fatalf("%s event[%d] seq=%d want=%d", label, i, ev.Seq, i+1)
			}
		}
	}

	// 2. 起跑乱序 [2, 1, 3]：seq=1 晚于 seq=2 到达时同样归位为 [1, 2, 3] 且零误报。
	for _, seq := range []int64{2, 1, 3} {
		if _, err := st.Append(makeTestEvent("s-start", seq, 2000+seq, pluginapi.TelemetrySourceRequest, fmt.Sprintf("s-%d", seq))); err != nil {
			t.Fatalf("append start %d: %v", seq, err)
		}
	}
	startSnap, found, err := NewStore(StoreOptions{DataDir: dir}).Events("s-start")
	if err != nil || !found || startSnap.DroppedCount != 0 || len(startSnap.Events) != 3 {
		t.Fatalf("unexpected start reorder snap: found=%v len=%d dropped=%d err=%v", found, len(startSnap.Events), startSnap.DroppedCount, err)
	}
	if startSnap.Events[0].Seq != 1 || startSnap.Events[1].Seq != 2 || startSnap.Events[2].Seq != 3 {
		t.Fatalf("expected start events sorted [1,2,3], got [%d,%d,%d]", startSnap.Events[0].Seq, startSnap.Events[1].Seq, startSnap.Events[2].Seq)
	}

	// 3. 宿主重启新纪元：旧纪元 [1, 2, 5] 真实丢 3、4（dropped=2），重启后新纪元 [1, 2, 3] 绝不能误消旧纪元的缺口。
	for _, seq := range []int64{1, 2, 5} {
		if _, err := st.Append(makeTestEvent("s-restart", seq, 3000+seq, pluginapi.TelemetrySourceRequest, fmt.Sprintf("old-%d", seq))); err != nil {
			t.Fatalf("append old %d: %v", seq, err)
		}
	}
	for _, seq := range []int64{1, 2, 3} {
		if _, err := st.Append(makeTestEvent("s-restart", seq, 4000+seq, pluginapi.TelemetrySourceRequest, fmt.Sprintf("new-%d", seq))); err != nil {
			t.Fatalf("append new %d: %v", seq, err)
		}
	}
	restartSnap, found, err := NewStore(StoreOptions{DataDir: dir}).Events("s-restart")
	if err != nil || !found || restartSnap.DroppedCount != 2 || len(restartSnap.Events) != 6 {
		t.Fatalf("expected restart snap len=6 dropped=2, got found=%v len=%d dropped=%d err=%v", found, len(restartSnap.Events), restartSnap.DroppedCount, err)
	}
}
