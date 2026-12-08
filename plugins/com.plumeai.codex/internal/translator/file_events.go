// file_events.go 实现符合 Plume v2.2 契约的 file_will_write 与 file_changed 事件构造、
// 5 态前像枚举（present/missing/empty/deleted/unknown）推断及 256 KiB Diff 安全预算截断。
package translator

import (
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	maxEventDiffPathBytes = 4096
	fileDiffTruncSuffix   = "\n[...diff truncated]"
)

type parsedFileChange struct {
	path             string
	movePath         string
	kind             string
	oldText          string
	hasOld           bool
	oldExplicitlyNil bool
	newText          string
	hasNew           bool
	deleted          bool
	created          bool
	explicitState    pluginapi.EngineFilePreImageState
}

func (t *TurnTranslator) emitFileWillWriteForChanges(itemID string, changes []any) error {
	if len(changes) == 0 {
		return nil
	}
	t.rememberItemFileChanges(itemID, changes)
	for _, entry := range parseFileChangeEntries(changes) {
		state := inferFileChangePreImageState(entry)
		if err := t.emitFileWillWriteOnce(itemID, entry.path, state); err != nil {
			return err
		}
		if entry.movePath != "" && entry.movePath != entry.path {
			if err := t.emitFileWillWriteOnce(itemID, entry.movePath, pluginapi.EngineFilePreImageMissing); err != nil {
				return err
			}
		}
	}
	return nil
}

func (t *TurnTranslator) emitFileChangedForChanges(itemID string, changes []any) error {
	effective := changes
	if len(effective) == 0 && t.cachedFileChanges != nil {
		effective = t.cachedFileChanges[itemID]
	}
	if len(effective) == 0 {
		return nil
	}
	for _, entry := range parseFileChangeEntries(effective) {
		state := inferFileChangePreImageState(entry)
		if entry.movePath != "" && entry.movePath != entry.path {
			// 重命名/移动：原路径标注为 deleted，新路径标注为新建或目标写入。
			if err := t.emitFileWillWriteOnce(itemID, entry.path, pluginapi.EngineFilePreImageDeleted); err != nil {
				return err
			}
			if err := t.emitFileChangedEvent(itemID, entry.path, entry.oldText, "", pluginapi.EngineFilePreImageDeleted); err != nil {
				return err
			}
			if err := t.emitFileWillWriteOnce(itemID, entry.movePath, pluginapi.EngineFilePreImageMissing); err != nil {
				return err
			}
			if err := t.emitFileChangedEvent(itemID, entry.movePath, "", entry.newText, pluginapi.EngineFilePreImageMissing); err != nil {
				return err
			}
			continue
		}
		if err := t.emitFileWillWriteOnce(itemID, entry.path, state); err != nil {
			return err
		}
		diffOld := entry.oldText
		diffNew := entry.newText
		if state == pluginapi.EngineFilePreImageDeleted {
			diffNew = ""
		}
		if state == pluginapi.EngineFilePreImageMissing {
			diffOld = ""
		}
		if err := t.emitFileChangedEvent(itemID, entry.path, diffOld, diffNew, state); err != nil {
			return err
		}
	}
	return nil
}

func (t *TurnTranslator) rememberItemFileChanges(itemID string, changes []any) {
	if itemID == "" || len(changes) == 0 {
		return
	}
	if t.cachedFileChanges == nil {
		t.cachedFileChanges = make(map[string][]any)
	}
	t.cachedFileChanges[itemID] = append([]any(nil), changes...)
}

func (t *TurnTranslator) emitFileWillWriteOnce(itemID, diffPath string, state pluginapi.EngineFilePreImageState) error {
	cleanPath := sanitizeEventDiffPath(diffPath)
	if cleanPath == "" {
		return nil
	}
	if !pluginapi.ValidEngineFilePreImageState(state) {
		state = pluginapi.EngineFilePreImageUnknown
	}
	key := itemID + "\x00" + cleanPath
	if t.fileWillWriteEmitted == nil {
		t.fileWillWriteEmitted = make(map[string]bool)
	}
	if t.fileWillWriteEmitted[key] {
		return nil
	}
	t.fileWillWriteEmitted[key] = true
	return t.emit(pluginapi.EngineTurnEvent{
		Kind:          "file_will_write",
		ToolCallID:    itemID,
		DiffPath:      cleanPath,
		PreImageState: state,
	})
}

func (t *TurnTranslator) emitFileChangedEvent(itemID, diffPath, diffOld, diffNew string, state pluginapi.EngineFilePreImageState) error {
	cleanPath := sanitizeEventDiffPath(diffPath)
	if cleanPath == "" {
		return nil
	}
	if !pluginapi.ValidEngineFilePreImageState(state) {
		state = pluginapi.EngineFilePreImageUnknown
	}
	ev := pluginapi.EngineTurnEvent{
		Kind:          "file_changed",
		ToolCallID:    itemID,
		DiffPath:      cleanPath,
		PreImageState: state,
	}
	if diffOld != "" {
		ev.DiffOld = truncateDiffSide(diffOld)
	}
	if diffNew != "" {
		ev.DiffNew = truncateDiffSide(diffNew)
	}
	return t.emit(ev)
}

func truncateDiffSide(raw string) string {
	clean := SanitizeUTF8(raw)
	if len(clean) <= pluginapi.MaxEngineDiffBytes {
		return clean
	}
	return TruncateUTF8Bytes(clean, pluginapi.MaxEngineDiffBytes, fileDiffTruncSuffix)
}

func sanitizeEventDiffPath(raw string) string {
	clean := strings.ReplaceAll(strings.TrimSpace(SanitizeUTF8(raw)), "\x00", "")
	if clean == "" {
		return ""
	}
	if len(clean) > maxEventDiffPathBytes {
		clean = TruncateUTF8Bytes(clean, maxEventDiffPathBytes, "")
	}
	return strings.TrimSpace(clean)
}

func parseFileChangeEntries(changes []any) []parsedFileChange {
	out := make([]parsedFileChange, 0, len(changes))
	for _, raw := range changes {
		rec, ok := raw.(map[string]any)
		if !ok || rec == nil {
			continue
		}
		p := sanitizeEventDiffPath(asString(rec["path"]))
		if p == "" {
			continue
		}
		kindType, movePath := parseChangeKindAndMove(rec["kind"])
		if movePath == "" {
			movePath = firstNonEmptyStr(asString(rec["movePath"]), asString(rec["move_path"]))
		}
		movePath = sanitizeEventDiffPath(movePath)

		entry := parsedFileChange{
			path:     p,
			movePath: movePath,
			kind:     strings.ToLower(strings.TrimSpace(kindType)),
		}
		if st := pluginapi.EngineFilePreImageState(strings.TrimSpace(firstNonEmptyStr(
			asString(rec["preImageState"]),
			asString(rec["pre_image_state"]),
		))); pluginapi.ValidEngineFilePreImageState(st) {
			entry.explicitState = st
		}
		if b, ok := rec["deleted"].(bool); ok && b {
			entry.deleted = true
		}
		if b, ok := rec["created"].(bool); ok && b {
			entry.created = true
		}
		if val, found, isNil := lookupOptionalStringField(rec, "oldContent", "old_content", "oldText", "old_text", "before", "original"); found {
			if isNil {
				entry.oldExplicitlyNil = true
			} else {
				entry.hasOld = true
				entry.oldText = val
			}
		}
		if val, found, isNil := lookupOptionalStringField(rec, "newContent", "new_content", "newText", "new_text", "after", "modified", "content"); found && !isNil {
			entry.hasNew = true
			entry.newText = val
		}
		out = append(out, entry)
	}
	return out
}

func parseChangeKindAndMove(raw any) (kindType, movePath string) {
	if s, ok := raw.(string); ok {
		return s, ""
	}
	if rec, ok := raw.(map[string]any); ok && rec != nil {
		return asString(rec["type"]), firstNonEmptyStr(asString(rec["move_path"]), asString(rec["movePath"]))
	}
	return "", ""
}

func lookupOptionalStringField(rec map[string]any, keys ...string) (val string, found bool, isNil bool) {
	for _, k := range keys {
		raw, exists := rec[k]
		if !exists {
			continue
		}
		if raw == nil {
			return "", true, true
		}
		if s, ok := raw.(string); ok {
			return s, true, false
		}
	}
	return "", false, false
}

// inferFileChangePreImageState 按真实语义区分 5 态前像枚举，绝不伪造快照：
// - 显式合法 preImageState 原样保留；
// - delete/remove 或 deleted=true -> deleted；
// - add/create 或 created=true 或显式 old=null+new -> missing（即使新文件为空内容也与 empty 严格区分）；
// - 提供了写前快照且旧内容为空串 -> empty；旧内容非空 -> present；
// - 其余（如仅携带 unified diff 且无写前快照）-> unknown。
func inferFileChangePreImageState(entry parsedFileChange) pluginapi.EngineFilePreImageState {
	if pluginapi.ValidEngineFilePreImageState(entry.explicitState) {
		return entry.explicitState
	}
	if entry.deleted || entry.kind == "delete" || entry.kind == "deleted" || entry.kind == "remove" || entry.kind == "removed" {
		return pluginapi.EngineFilePreImageDeleted
	}
	if entry.created || entry.kind == "add" || entry.kind == "create" || entry.kind == "created" {
		return pluginapi.EngineFilePreImageMissing
	}
	if entry.oldExplicitlyNil && entry.hasNew {
		return pluginapi.EngineFilePreImageMissing
	}
	if entry.hasOld {
		if entry.oldText == "" {
			return pluginapi.EngineFilePreImageEmpty
		}
		return pluginapi.EngineFilePreImagePresent
	}
	return pluginapi.EngineFilePreImageUnknown
}
