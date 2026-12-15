// events_v2.go 实现 ACP v2 完整 session/update 形态解码（session_info_update、plan/plan_update/plan_removed、
// notice、terminal_update/terminal_output_chunk 跨帧 UTF-8 终端流解码器）、file:// URI 路径归一以及 v2 diff.changes 操作语义解析。
package acpkit

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	// PlanTypeItems、PlanTypeMarkdown 与 PlanTypeFile 标识 ACP v2 plan_update 内容形态。
	PlanTypeItems    = "items"
	PlanTypeMarkdown = "markdown"
	PlanTypeFile     = "file"

	// PlanStatusPending 等常量定义计划条目完整状态枚举。
	PlanStatusPending    = "pending"
	PlanStatusInProgress = "in_progress"
	PlanStatusCompleted  = "completed"
	PlanStatusCancelled  = "cancelled"

	// MaxTerminalChunkRawBytes 为单次 terminal_output_chunk 解码后的最大允许字节数（16 MiB）。
	MaxTerminalChunkRawBytes = 16 * 1024 * 1024
	// MaxTerminalTailBytes 为单个终端 ID 在内存中保留的尾部输出上限（256 KiB）。
	MaxTerminalTailBytes = 256 * 1024
)

// SessionInfoUpdate 描述 session_info_update 通知，精确区分标题显式 null 清空与字段省略。
type SessionInfoUpdate struct {
	HasTitle     bool
	Title        *string
	HasUpdatedAt bool
	UpdatedAt    *string
	Meta         map[string]any
}

// ExtractSessionInfoUpdate 解析 session_info_update 通知并保留原始 _meta（如 opencode/compaction、opencode/retry、kiro.usagePercentage）。
func ExtractSessionInfoUpdate(raw RawSessionUpdate) (SessionInfoUpdate, bool) {
	if len(raw) == 0 {
		return SessionInfoUpdate{}, false
	}
	kind := strings.ToLower(strings.TrimSpace(firstStringMap(raw, "sessionUpdate", "type")))
	if kind != "session_info_update" {
		return SessionInfoUpdate{}, false
	}
	var out SessionInfoUpdate
	if val, exists := raw["title"]; exists {
		out.HasTitle = true
		if val != nil {
			s := sanitizeDisplayField(strFromAny(val), 512)
			out.Title = &s
		}
	}
	if val, exists := raw["updatedAt"]; exists {
		out.HasUpdatedAt = true
		if val != nil {
			s := strings.TrimSpace(strFromAny(val))
			out.UpdatedAt = &s
		}
	}
	if meta, ok := raw["_meta"].(map[string]any); ok && len(meta) > 0 {
		out.Meta = maps.Clone(meta)
	}
	return out, true
}

// PlanEntry 描述单条结构化计划步骤。
type PlanEntry struct {
	Content  string         `json:"content"`
	Priority string         `json:"priority,omitempty"`
	Status   string         `json:"status"`
	Meta     map[string]any `json:"_meta,omitempty"`
}

// PlanUpdate 统一表达 v1 plan、v2 plan_update（items/markdown/file）与 plan_removed 事件。
type PlanUpdate struct {
	Removed bool           `json:"removed,omitempty"`
	PlanID  string         `json:"planId,omitempty"`
	Type    string         `json:"type,omitempty"`
	Entries []PlanEntry    `json:"entries,omitempty"`
	Content string         `json:"content,omitempty"`
	URI     string         `json:"uri,omitempty"`
	Meta    map[string]any `json:"_meta,omitempty"`
}

// ExtractPlanUpdate 统一解码 v1 plan、v2 plan_update 与 plan_removed 通知。
func ExtractPlanUpdate(raw RawSessionUpdate) (PlanUpdate, bool) {
	if len(raw) == 0 {
		return PlanUpdate{}, false
	}
	kind := strings.ToLower(strings.TrimSpace(firstStringMap(raw, "sessionUpdate", "type")))
	switch kind {
	case "plan_removed":
		out := PlanUpdate{
			Removed: true,
			PlanID:  strings.TrimSpace(firstStringMap(raw, "planId", "id")),
		}
		if meta, ok := raw["_meta"].(map[string]any); ok && len(meta) > 0 {
			out.Meta = maps.Clone(meta)
		}
		return out, true
	case "plan_update":
		planObj, ok := raw["plan"].(map[string]any)
		if !ok {
			planObj = raw
		}
		out := PlanUpdate{
			PlanID: strings.TrimSpace(firstStringMap(planObj, "planId", "id")),
			Type:   strings.ToLower(strings.TrimSpace(firstStringMap(planObj, "type"))),
		}
		if meta, ok := raw["_meta"].(map[string]any); ok && len(meta) > 0 {
			out.Meta = maps.Clone(meta)
		}
		if pMeta, ok := planObj["_meta"].(map[string]any); ok && len(pMeta) > 0 {
			if out.Meta == nil {
				out.Meta = make(map[string]any, len(pMeta))
			}
			maps.Copy(out.Meta, pMeta)
		}
		switch out.Type {
		case PlanTypeMarkdown:
			out.Content = enginekit.SanitizeUTF8(strFromAny(planObj["content"]))
		case PlanTypeFile:
			out.URI = strings.TrimSpace(strFromAny(planObj["uri"]))
		default:
			if out.Type == "" {
				out.Type = PlanTypeItems
			}
			out.Entries = parsePlanEntries(planObj)
		}
		return out, true
	case "plan":
		out := PlanUpdate{
			PlanID:  strings.TrimSpace(firstStringMap(raw, "planId", "id")),
			Type:    PlanTypeItems,
			Entries: parsePlanEntries(raw),
		}
		if meta, ok := raw["_meta"].(map[string]any); ok && len(meta) > 0 {
			out.Meta = maps.Clone(meta)
		}
		return out, true
	default:
		return PlanUpdate{}, false
	}
}

func parsePlanEntries(obj map[string]any) []PlanEntry {
	var rawList []any
	for _, key := range []string{"entries", "steps", "items", "todos"} {
		if arr, ok := obj[key].([]any); ok {
			rawList = arr
			break
		}
	}
	if len(rawList) == 0 {
		return nil
	}
	out := make([]PlanEntry, 0, len(rawList))
	for _, item := range rawList {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		content := strings.TrimSpace(enginekit.SanitizeUTF8(firstStringMap(m, "content", "title", "text", "description")))
		if content == "" {
			continue
		}
		entry := PlanEntry{
			Content:  content,
			Priority: strings.ToLower(strings.TrimSpace(firstStringMap(m, "priority"))),
			Status:   normalizePlanStatus(firstStringMap(m, "status", "state")),
		}
		if meta, ok := m["_meta"].(map[string]any); ok && len(meta) > 0 {
			entry.Meta = maps.Clone(meta)
		}
		out = append(out, entry)
	}
	return out
}

func normalizePlanStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "in_progress", "in-progress", "running", "active":
		return PlanStatusInProgress
	case "completed", "done":
		return PlanStatusCompleted
	case "cancelled", "canceled", "skipped":
		return PlanStatusCancelled
	default:
		return PlanStatusPending
	}
}

// NoticeUpdate 描述 ACP v2 notice 系统提示/告警通知。
type NoticeUpdate struct {
	Severity    string         `json:"severity"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description,omitempty"`
	Meta        map[string]any `json:"_meta,omitempty"`
}

// ExtractNoticeUpdate 解码 sessionUpdate == "notice" 并清洗长度上限。
func ExtractNoticeUpdate(raw RawSessionUpdate) (NoticeUpdate, bool) {
	if len(raw) == 0 {
		return NoticeUpdate{}, false
	}
	kind := strings.ToLower(strings.TrimSpace(firstStringMap(raw, "sessionUpdate", "type")))
	if kind != "notice" {
		return NoticeUpdate{}, false
	}
	sev := strings.ToLower(strings.TrimSpace(firstStringMap(raw, "severity", "level")))
	switch sev {
	case "warning", "warn":
		sev = "warning"
	case "error", "err", "critical":
		sev = "error"
	default:
		sev = "info"
	}
	out := NoticeUpdate{
		Severity:    sev,
		Title:       sanitizeDisplayField(firstStringMap(raw, "title"), 256),
		Description: sanitizeNoticeBody(firstStringMap(raw, "description", "message", "text"), 4096),
	}
	if meta, ok := raw["_meta"].(map[string]any); ok && len(meta) > 0 {
		out.Meta = maps.Clone(meta)
	}
	return out, true
}

func sanitizeNoticeBody(s string, maxBytes int) string {
	clean := strings.TrimSpace(enginekit.SanitizeUTF8(s))
	if len(clean) > maxBytes {
		clean = truncateUTF8(clean, maxBytes)
	}
	return clean
}

// TerminalExitStatus 描述 Agent 侧终端进程退出状态。
type TerminalExitStatus struct {
	ExitCode *int   `json:"exitCode,omitempty"`
	Signal   string `json:"signal,omitempty"`
}

// TerminalUpdateResult 表示经 TerminalStreamDecoder 处理单条终端事件后的增量输出与尾部快照。
type TerminalUpdateResult struct {
	TerminalID string
	Command    string
	CWD        string
	Delta      string
	Tail       string
	Truncated  bool
	ExitStatus *TerminalExitStatus
}

type terminalStreamState struct {
	command            string
	cwd                string
	pendingOutputBytes []byte
	tail               []byte
	truncated          bool
	exitStatus         *TerminalExitStatus
}

// TerminalStreamDecoder 解码 Agent 侧 terminal_update 与 terminal_output_chunk：
// 严格执行 16 MiB 单帧上限、跨帧多字节 UTF-8 残余拼接与 256 KiB 头部截断尾部缓冲。
type TerminalStreamDecoder struct {
	mu      sync.Mutex
	streams map[string]*terminalStreamState
}

// NewTerminalStreamDecoder 创建并发安全的终端流解码器。
func NewTerminalStreamDecoder() *TerminalStreamDecoder {
	return &TerminalStreamDecoder{streams: make(map[string]*terminalStreamState)}
}

// ConsumeRaw 消费单条 terminal_update 或 terminal_output_chunk；非终端事件返回 (zero, false, nil)。
func (d *TerminalStreamDecoder) ConsumeRaw(raw RawSessionUpdate) (TerminalUpdateResult, bool, error) {
	if d == nil || len(raw) == 0 {
		return TerminalUpdateResult{}, false, nil
	}
	kind := strings.ToLower(strings.TrimSpace(firstStringMap(raw, "sessionUpdate", "type")))
	if kind != "terminal_update" && kind != "terminal_output_chunk" {
		return TerminalUpdateResult{}, false, nil
	}
	termID := strings.TrimSpace(firstStringMap(raw, "terminalId", "id"))
	if termID == "" {
		return TerminalUpdateResult{}, true, errors.New("acpkit: terminal update missing terminalId")
	}

	var b64Data string
	var exitSt *TerminalExitStatus
	if kind == "terminal_output_chunk" {
		b64Data = strings.TrimSpace(strFromAny(raw["data"]))
	} else {
		if outObj, ok := raw["output"].(map[string]any); ok {
			b64Data = strings.TrimSpace(strFromAny(outObj["data"]))
		}
		if esObj, ok := raw["exitStatus"].(map[string]any); ok {
			exitSt = decodeTerminalExitStatus(esObj)
		}
	}

	var decoded []byte
	if b64Data != "" {
		if len(b64Data) > base64.StdEncoding.EncodedLen(MaxTerminalChunkRawBytes) {
			return TerminalUpdateResult{}, true, fmt.Errorf("acpkit: terminal chunk exceeds %d bytes", MaxTerminalChunkRawBytes)
		}
		var err error
		decoded, err = decodeTerminalBase64(b64Data)
		if err != nil {
			return TerminalUpdateResult{}, true, fmt.Errorf("acpkit: invalid terminal base64 chunk: %w", err)
		}
		if len(decoded) > MaxTerminalChunkRawBytes {
			return TerminalUpdateResult{}, true, fmt.Errorf("acpkit: terminal chunk exceeds %d bytes", MaxTerminalChunkRawBytes)
		}
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.streams == nil {
		d.streams = make(map[string]*terminalStreamState)
	}
	st, ok := d.streams[termID]
	if !ok {
		st = &terminalStreamState{}
		d.streams[termID] = st
	}
	if cmd := strings.TrimSpace(strFromAny(raw["command"])); cmd != "" {
		st.command = cmd
	}
	if cwd := strings.TrimSpace(strFromAny(raw["cwd"])); cwd != "" {
		st.cwd = normalizeFileURIPath(cwd)
	}

	var delta string
	if len(decoded) > 0 {
		combined := make([]byte, 0, len(st.pendingOutputBytes)+len(decoded))
		combined = append(combined, st.pendingOutputBytes...)
		combined = append(combined, decoded...)
		complete, rem := splitCompleteUTF8Prefix(combined)
		st.pendingOutputBytes = append(st.pendingOutputBytes[:0], rem...)
		if len(complete) > 0 {
			delta = enginekit.SanitizeUTF8(string(complete))
			st.appendTail(delta)
		}
	}
	if exitSt != nil {
		st.exitStatus = exitSt
		if len(st.pendingOutputBytes) > 0 {
			flushed := enginekit.SanitizeUTF8(string(st.pendingOutputBytes))
			st.pendingOutputBytes = nil
			delta += flushed
			st.appendTail(flushed)
		}
	}

	res := TerminalUpdateResult{
		TerminalID: termID,
		Command:    st.command,
		CWD:        st.cwd,
		Delta:      delta,
		Tail:       string(st.tail),
		Truncated:  st.truncated,
	}
	if st.exitStatus != nil {
		cp := *st.exitStatus
		if st.exitStatus.ExitCode != nil {
			code := *st.exitStatus.ExitCode
			cp.ExitCode = &code
		}
		res.ExitStatus = &cp
	}
	return res, true, nil
}

// Tail 返回指定终端当前缓冲的尾部输出文本。
func (d *TerminalStreamDecoder) Tail(terminalID string) (string, bool) {
	if d == nil {
		return "", false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	st, ok := d.streams[strings.TrimSpace(terminalID)]
	if !ok || st == nil {
		return "", false
	}
	return string(st.tail), true
}

// Delete 移除已完成终端的流式状态释放缓冲。
func (d *TerminalStreamDecoder) Delete(terminalID string) {
	if d == nil {
		return
	}
	d.mu.Lock()
	delete(d.streams, strings.TrimSpace(terminalID))
	d.mu.Unlock()
}

// Reset 清空所有终端流状态。
func (d *TerminalStreamDecoder) Reset() {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.streams = make(map[string]*terminalStreamState)
	d.mu.Unlock()
}

func (st *terminalStreamState) appendTail(s string) {
	if s == "" {
		return
	}
	st.tail = append(st.tail, s...)
	if len(st.tail) <= MaxTerminalTailBytes {
		return
	}
	st.truncated = true
	drop := len(st.tail) - MaxTerminalTailBytes
	for drop < len(st.tail) && !utf8.RuneStart(st.tail[drop]) {
		drop++
	}
	trimmed := make([]byte, len(st.tail)-drop)
	copy(trimmed, st.tail[drop:])
	st.tail = trimmed
}

func decodeTerminalBase64(s string) ([]byte, error) {
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.RawStdEncoding.DecodeString(s)
}

func decodeTerminalExitStatus(m map[string]any) *TerminalExitStatus {
	out := &TerminalExitStatus{Signal: strings.TrimSpace(strFromAny(m["signal"]))}
	if rawCode, ok := m["exitCode"]; ok && rawCode != nil {
		switch x := rawCode.(type) {
		case float64:
			v := int(x)
			out.ExitCode = &v
		case int:
			v := x
			out.ExitCode = &v
		case json.Number:
			if n, err := x.Int64(); err == nil {
				v := int(n)
				out.ExitCode = &v
			}
		}
	}
	return out
}

// splitCompleteUTF8Prefix 将字节切片拆分为可安全解码的完整前缀与尾部至多 3 字节未完结多字节 UTF-8 残余。
func splitCompleteUTF8Prefix(b []byte) (complete, rem []byte) {
	n := len(b)
	if n == 0 {
		return nil, nil
	}
	// 仅末尾至多 3 字节可能属于被跨帧切分的未完结 UTF-8 序列起始。
	start := max(0, n-3)
	for i := n - 1; i >= start; i-- {
		if utf8.RuneStart(b[i]) {
			if utf8.FullRune(b[i:]) {
				return b, nil
			}
			return b[:i], b[i:]
		}
	}
	return b, nil
}

// normalizeFileURIPath 将 file:// URI 归一为本地路径（兼容 POSIX 与 Windows /C:/...，非 file:// 原样返回）。
func normalizeFileURIPath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) < len("file://") || !strings.EqualFold(trimmed[:len("file://")], "file://") {
		return trimmed
	}
	u, err := url.Parse(trimmed)
	if err != nil || !strings.EqualFold(u.Scheme, "file") {
		return trimmed
	}
	p := u.Path
	if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
		p = "//" + u.Host + p
	}
	// Windows 风格 file:///C:/foo 去除前导斜杠变为 C:/foo。
	if len(p) >= 3 && p[0] == '/' && isASCIIAlpha(p[1]) && p[2] == ':' {
		p = p[1:]
	}
	if p == "" {
		return trimmed
	}
	return p
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// extractV2DiffChanges 按 ACP v2 diff.changes 的 operation（move/delete/add/modify/copy）提取标准化 FileDiff。
func extractV2DiffChanges(changes []any, fallbackPath string, appendLegacy func(map[string]any)) []FileDiff {
	var out []FileDiff
	for _, ch := range changes {
		cm, ok := ch.(map[string]any)
		if !ok {
			continue
		}
		op := strings.ToLower(strings.TrimSpace(firstStringMap(cm, "operation")))
		if op == "" {
			appendLegacy(cm)
			continue
		}
		dstPath := normalizeFileURIPath(firstStringMap(cm, "path", "filePath", "file_path"))
		oldPath := normalizeFileURIPath(firstStringMap(cm, "oldPath", "old_path", "from"))
		oldRaw, hasOld := lookupAny(cm, "oldText", "old_text", "before", "old")
		newRaw, hasNew := lookupAny(cm, "newText", "new_text", "after", "new")

		makeDiff := func(p string, deleted bool, defState pluginapi.EngineFilePreImageState) FileDiff {
			fd := FileDiff{Path: p, Deleted: deleted}
			if hasOld && oldRaw != nil {
				fd.HasOld = true
				fd.OldText = TruncateDiffText(strFromAny(oldRaw), MaxTurnEventDiffBytes)
			}
			if hasNew && newRaw != nil {
				fd.HasNew = true
				fd.NewText = TruncateDiffText(strFromAny(newRaw), MaxTurnEventDiffBytes)
			}
			explicit := pluginapi.EngineFilePreImageState(strings.TrimSpace(strFromAny(cm["preImageState"])))
			switch {
			case pluginapi.ValidEngineFilePreImageState(explicit):
				fd.PreImageState = explicit
			case deleted:
				fd.PreImageState = pluginapi.EngineFilePreImageDeleted
			case defState != "" && !fd.HasOld:
				fd.PreImageState = defState
			default:
				fd.PreImageState = InferPreImageState(fd)
			}
			return fd
		}

		switch op {
		case "move":
			if oldPath != "" {
				out = append(out, FileDiff{Path: oldPath, Deleted: true, PreImageState: pluginapi.EngineFilePreImageDeleted})
			}
			if dstPath != "" {
				out = append(out, makeDiff(dstPath, false, pluginapi.EngineFilePreImageMissing))
			}
		case "delete":
			target := dstPath
			if target == "" {
				target = oldPath
			}
			if target == "" {
				target = fallbackPath
			}
			if target != "" {
				out = append(out, makeDiff(target, true, pluginapi.EngineFilePreImageDeleted))
			}
		case "add":
			target := dstPath
			if target == "" {
				target = fallbackPath
			}
			if target != "" {
				out = append(out, makeDiff(target, false, pluginapi.EngineFilePreImageMissing))
			}
		case "modify", "copy":
			target := dstPath
			if target == "" {
				target = fallbackPath
			}
			if target != "" {
				out = append(out, makeDiff(target, false, pluginapi.EngineFilePreImageUnknown))
			}
		default:
			appendLegacy(cm)
		}
	}
	return out
}
