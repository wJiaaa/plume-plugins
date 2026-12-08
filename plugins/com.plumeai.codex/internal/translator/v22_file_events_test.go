// v22_file_events_test.go 验证 v2.2 file_will_write / file_changed 事件与全部 5 态 PreImageState 严格解码契约。
package translator

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func decodeAndVerifyTurnEvent(t *testing.T, ev pluginapi.EngineTurnEvent) pluginapi.EngineTurnEvent {
	t.Helper()
	ev.TurnID = "turn-v22"
	ev.SessionID = "sess-v22"
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal EngineTurnEvent failed: %v", err)
	}
	decoded, err := pluginapi.DecodeEngineTurnEvent(raw)
	if err != nil {
		t.Fatalf("DecodeEngineTurnEvent rejected %s: %v", string(raw), err)
	}
	return decoded
}

func TestV22FileEventsAllFivePreImageStatesAndStrictWireDecode(t *testing.T) {
	var emitted []pluginapi.EngineTurnEvent
	tr := New(Options{
		Emit: func(ev pluginapi.EngineTurnEvent) error {
			emitted = append(emitted, decodeAndVerifyTurnEvent(t, ev))
			return nil
		},
	})

	changes := []any{
		// 1. present: 已有非空文件被修改。
		map[string]any{
			"path":       "src/present.go",
			"kind":       "update",
			"oldContent": "package a\n",
			"newContent": "package b\n",
		},
		// 2. missing: 新建空文件（即使新内容为空串，也必须标为 missing 而非 empty）。
		map[string]any{
			"path":       "src/new_empty.go",
			"kind":       "add",
			"newContent": "",
		},
		// 3. empty: 已存在的 0 字节空文件被写入内容。
		map[string]any{
			"path":       "src/was_empty.txt",
			"kind":       "update",
			"oldContent": "",
			"newContent": "now has content",
		},
		// 4. deleted: 文件被删除（DiffNew 须为空）。
		map[string]any{
			"path":       "src/obsolete.go",
			"kind":       "delete",
			"oldContent": "old code",
			"newContent": "should be cleared",
		},
		// 5. unknown: 仅提供 unified diff，无写前快照，绝不伪造前像。
		map[string]any{
			"path": "src/diff_only.go",
			"kind": "update",
			"diff": "@@ -1 +1 @@\n-old\n+new\n",
		},
	}

	if err := tr.HandleNotification("item/started", map[string]any{
		"item": map[string]any{
			"id":      "fc-all-5",
			"type":    "fileChange",
			"changes": changes,
		},
	}); err != nil {
		t.Fatalf("item/started failed: %v", err)
	}

	// patchUpdated 对同一路径不得重复发射 file_will_write。
	if err := tr.HandleNotification("item/fileChange/patchUpdated", map[string]any{
		"itemId":  "fc-all-5",
		"changes": changes,
	}); err != nil {
		t.Fatalf("patchUpdated failed: %v", err)
	}

	if err := tr.HandleNotification("item/completed", map[string]any{
		"item": map[string]any{
			"id":      "fc-all-5",
			"type":    "fileChange",
			"status":  "completed",
			"changes": changes,
		},
	}); err != nil {
		t.Fatalf("item/completed failed: %v", err)
	}

	willWriteByPath := make(map[string]pluginapi.EngineTurnEvent)
	changedByPath := make(map[string]pluginapi.EngineTurnEvent)
	willWriteCount := 0
	for _, ev := range emitted {
		switch ev.Kind {
		case "file_will_write":
			willWriteCount++
			willWriteByPath[ev.DiffPath] = ev
		case "file_changed":
			changedByPath[ev.DiffPath] = ev
		}
	}

	if willWriteCount != 5 {
		t.Fatalf("expected exactly 5 deduplicated file_will_write events, got %d", willWriteCount)
	}
	if len(changedByPath) != 5 {
		t.Fatalf("expected 5 file_changed events, got %d", len(changedByPath))
	}

	wantStates := map[string]pluginapi.EngineFilePreImageState{
		"src/present.go":    pluginapi.EngineFilePreImagePresent,
		"src/new_empty.go":  pluginapi.EngineFilePreImageMissing,
		"src/was_empty.txt": pluginapi.EngineFilePreImageEmpty,
		"src/obsolete.go":   pluginapi.EngineFilePreImageDeleted,
		"src/diff_only.go":  pluginapi.EngineFilePreImageUnknown,
	}
	for p, want := range wantStates {
		ww, ok := willWriteByPath[p]
		if !ok || ww.PreImageState != want {
			t.Fatalf("file_will_write(%s) = %+v, want state %q", p, ww, want)
		}
		ch, ok := changedByPath[p]
		if !ok || ch.PreImageState != want {
			t.Fatalf("file_changed(%s) = %+v, want state %q", p, ch, want)
		}
	}

	if changedByPath["src/present.go"].DiffOld != "package a\n" || changedByPath["src/present.go"].DiffNew != "package b\n" {
		t.Fatalf("unexpected present diff: %+v", changedByPath["src/present.go"])
	}
	if changedByPath["src/obsolete.go"].DiffOld != "old code" || changedByPath["src/obsolete.go"].DiffNew != "" {
		t.Fatalf("deleted file must clear DiffNew and keep DiffOld: %+v", changedByPath["src/obsolete.go"])
	}
	if changedByPath["src/was_empty.txt"].DiffOld != "" || changedByPath["src/was_empty.txt"].DiffNew != "now has content" {
		t.Fatalf("empty pre-image file unexpected diff: %+v", changedByPath["src/was_empty.txt"])
	}
}

func TestV22FileEventsDeclinedMoveAndLargeDiffTruncation(t *testing.T) {
	var emitted []pluginapi.EngineTurnEvent
	tr := New(Options{
		Emit: func(ev pluginapi.EngineTurnEvent) error {
			emitted = append(emitted, decodeAndVerifyTurnEvent(t, ev))
			return nil
		},
	})

	// 1. declined/failed 变更只发 file_will_write，不得发射 file_changed。
	_ = tr.HandleNotification("item/started", map[string]any{
		"item": map[string]any{
			"id":      "fc-declined",
			"type":    "fileChange",
			"changes": []any{map[string]any{"path": "a.go", "kind": "update"}},
		},
	})
	_ = tr.HandleNotification("item/completed", map[string]any{
		"item": map[string]any{
			"id":      "fc-declined",
			"type":    "fileChange",
			"status":  "declined",
			"changes": []any{map[string]any{"path": "a.go", "kind": "update"}},
		},
	})
	for _, ev := range emitted {
		if ev.Kind == "file_changed" && ev.DiffPath == "a.go" {
			t.Fatalf("declined fileChange must not emit file_changed: %+v", ev)
		}
	}

	// 2. 直接 item/completed（无 started）、重命名 movePath 与超 256 KiB Diff 安全截断。
	huge := strings.Repeat("x", pluginapi.MaxEngineDiffBytes+4096)
	_ = tr.HandleNotification("item/completed", map[string]any{
		"item": map[string]any{
			"id":     "fc-move-big",
			"type":   "fileChange",
			"status": "completed",
			"changes": []any{
				map[string]any{
					"path":       "old.txt",
					"kind":       map[string]any{"type": "update", "move_path": "new.txt"},
					"oldContent": huge,
					"newContent": huge,
				},
			},
		},
	})

	var sawOldDel, sawNewAdd bool
	for _, ev := range emitted {
		if ev.Kind != "file_changed" {
			continue
		}
		if ev.DiffPath == "old.txt" {
			sawOldDel = ev.PreImageState == pluginapi.EngineFilePreImageDeleted && len(ev.DiffOld) <= pluginapi.MaxEngineDiffBytes && ev.DiffNew == ""
		}
		if ev.DiffPath == "new.txt" {
			sawNewAdd = ev.PreImageState == pluginapi.EngineFilePreImageMissing && len(ev.DiffNew) <= pluginapi.MaxEngineDiffBytes && ev.DiffOld == ""
		}
	}
	if !sawOldDel || !sawNewAdd {
		t.Fatalf("expected movePath to emit deleted old.txt and missing new.txt within 256 KiB budget, got %+v", emitted)
	}
}
