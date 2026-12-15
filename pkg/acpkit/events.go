// events.go 实现符合 Plume 契约的 file_will_write / file_changed 事件构造器（支持 5 态前像枚举）、
// 按 toolCallId 合并的 ToolCallTracker、ACP 工具 Diff 提取合并、256 KiB UTF-8/JSON 双预算截断、
// UsageUpdate（含 Cost）与 resource_link 内容块处理以及回合事件/结果严格清洗。
package acpkit

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"strings"
	"sync"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	// MaxTurnEventDiffBytes 与 Plume pluginapi.MaxEngineDiffBytes（256 KiB）对齐。
	MaxTurnEventDiffBytes = pluginapi.MaxEngineDiffBytes
	diffTruncatedSuffix   = "\n...[truncated]"
)

// ToolCallTracker 维护单回合内按 toolCallId 聚合的 ToolCall 增量状态表，
// 供流式事件翻译与 approval.go 权限桥接共同读取完整合并后的工具调用事实。
type ToolCallTracker struct {
	mu    sync.RWMutex
	calls map[string]*ToolCall
}

// NewToolCallTracker 创建并发安全的工具调用增量状态表。
func NewToolCallTracker() *ToolCallTracker {
	return &ToolCallTracker{calls: make(map[string]*ToolCall)}
}

// ApplyUpdate 将单条 ToolCallUpdate 增量合并至对应 toolCallId 并返回合并后的独立快照。
func (t *ToolCallTracker) ApplyUpdate(upd ToolCallUpdate) ToolCall {
	if t == nil {
		var tc ToolCall
		tc.ApplyUpdate(upd)
		return tc
	}
	id := strings.TrimSpace(upd.ToolCallID)
	if id == "" {
		var tc ToolCall
		tc.ApplyUpdate(upd)
		return tc
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.calls == nil {
		t.calls = make(map[string]*ToolCall)
	}
	cur, ok := t.calls[id]
	if !ok {
		cur = &ToolCall{ToolCallID: id}
		t.calls[id] = cur
	}
	cur.ApplyUpdate(upd)
	return cloneToolCall(*cur)
}

// ApplyRawUpdate 解码通用入站 tool_call / tool_call_update 映射并合并到状态表。
func (t *ToolCallTracker) ApplyRawUpdate(raw RawSessionUpdate) (ToolCall, bool) {
	if len(raw) == 0 {
		return ToolCall{}, false
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return ToolCall{}, false
	}
	upd, err := DecodeToolCallUpdate(b)
	if err != nil || strings.TrimSpace(upd.ToolCallID) == "" {
		return ToolCall{}, false
	}
	return t.ApplyUpdate(upd), true
}

// MergeWithRequest 将权限请求中携带的部分 ToolCall 与已累计历史增量合并，返回完整副本而不破坏历史记录。
func (t *ToolCallTracker) MergeWithRequest(incoming *ToolCall) *ToolCall {
	if incoming == nil {
		return nil
	}
	id := strings.TrimSpace(incoming.ToolCallID)
	if t == nil || id == "" {
		cp := cloneToolCall(*incoming)
		return &cp
	}
	t.mu.RLock()
	hist, ok := t.calls[id]
	var base ToolCall
	if ok && hist != nil {
		base = cloneToolCall(*hist)
	}
	t.mu.RUnlock()

	if !ok {
		cp := cloneToolCall(*incoming)
		return &cp
	}
	base.ApplyUpdate(toolCallToUpdate(*incoming))
	return &base
}

// Get 按 toolCallId 返回聚合后的 ToolCall 快照副本。
func (t *ToolCallTracker) Get(toolCallID string) (ToolCall, bool) {
	if t == nil {
		return ToolCall{}, false
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	cur, ok := t.calls[strings.TrimSpace(toolCallID)]
	if !ok || cur == nil {
		return ToolCall{}, false
	}
	return cloneToolCall(*cur), true
}

// Delete 移除已完成或不再需要的工具调用条目。
func (t *ToolCallTracker) Delete(toolCallID string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	delete(t.calls, strings.TrimSpace(toolCallID))
	t.mu.Unlock()
}

// Reset 清空状态表中全部工具调用记录。
func (t *ToolCallTracker) Reset() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.calls = make(map[string]*ToolCall)
	t.mu.Unlock()
}

// Snapshot 返回状态表中所有 ToolCall 的浅隔离副本映射。
func (t *ToolCallTracker) Snapshot() map[string]ToolCall {
	if t == nil {
		return nil
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make(map[string]ToolCall, len(t.calls))
	for k, v := range t.calls {
		if v != nil {
			out[k] = cloneToolCall(*v)
		}
	}
	return out
}

func cloneToolCall(src ToolCall) ToolCall {
	cp := src
	cp.RawInput = maps.Clone(src.RawInput)
	cp.Locations = append([]ToolLocation(nil), src.Locations...)
	cp.Content = append([]any(nil), src.Content...)
	cp.Meta = maps.Clone(src.Meta)
	return cp
}

func toolCallToUpdate(tc ToolCall) ToolCallUpdate {
	upd := ToolCallUpdate{
		ToolCallID:   tc.ToolCallID,
		RawInput:     tc.RawInput,
		RawOutput:    tc.RawOutput,
		HasLocations: len(tc.Locations) > 0,
		Locations:    tc.Locations,
		HasContent:   len(tc.Content) > 0,
		Content:      tc.Content,
		Meta:         tc.Meta,
	}
	if s := strings.TrimSpace(tc.Name); s != "" {
		upd.Name = &s
	}
	if s := strings.TrimSpace(tc.Title); s != "" {
		upd.Title = &s
	}
	if s := strings.TrimSpace(tc.Kind); s != "" {
		upd.Kind = &s
	}
	if s := strings.TrimSpace(tc.Status); s != "" {
		upd.Status = &s
	}
	return upd
}

// ExtractUsageUpdate 从通用入站 RawSessionUpdate 解析 usage_update（包含 used、size 与可选 cost）。
func ExtractUsageUpdate(raw RawSessionUpdate) (UsageUpdate, bool) {
	if len(raw) == 0 {
		return UsageUpdate{}, false
	}
	kind := strings.ToLower(strings.TrimSpace(firstStringMap(raw, "sessionUpdate", "type")))
	if kind != "usage_update" {
		return UsageUpdate{}, false
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return UsageUpdate{}, false
	}
	if u, err := DecodeUsageUpdate(b); err == nil {
		u.Used = max(0, u.Used)
		u.Size = max(0, u.Size)
		return u, true
	}
	return UsageUpdate{}, false
}

// FormatUsageCost 将 UsageUpdate.Cost 格式化为紧凑费用标签（如 "USD 0.0125"）；非法或缺失时返回空串。
func FormatUsageCost(c *Cost) string {
	if c == nil || math.IsNaN(c.Amount) || math.IsInf(c.Amount, 0) || c.Amount < 0 {
		return ""
	}
	cur := strings.ToUpper(strings.TrimSpace(c.Currency))
	if len(cur) != 3 {
		return ""
	}
	return fmt.Sprintf("%s %.4f", cur, c.Amount)
}

// BuildUsageUpdateEvent 将 UsageUpdate 转换为经过清洗的 context_estimate 流式事件。
func BuildUsageUpdateEvent(turnID, sessionID string, u UsageUpdate) pluginapi.EngineTurnEvent {
	ev := pluginapi.EngineTurnEvent{
		TurnID:       turnID,
		SessionID:    sessionID,
		Kind:         "context_estimate",
		UsedTokens:   u.Used,
		WindowTokens: u.Size,
	}
	if costText := FormatUsageCost(u.Cost); costText != "" {
		ev.Text = costText
	}
	return SanitizeTurnEvent(ev)
}

// ExtractContentBlocks 从通用 session/update 映射中提取单块或多块 ContentBlock（支持 text/image/audio/resource/resource_link）。
func ExtractContentBlocks(raw RawSessionUpdate) []ContentBlock {
	if len(raw) == 0 {
		return nil
	}
	contentVal, ok := raw["content"]
	if !ok || contentVal == nil {
		return nil
	}
	var out []ContentBlock
	decodeOne := func(item any) {
		b, err := json.Marshal(item)
		if err != nil {
			return
		}
		if cb, err := DecodeContentBlock(b); err == nil {
			out = append(out, cb)
		}
	}
	switch v := contentVal.(type) {
	case map[string]any:
		decodeOne(v)
	case []any:
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				if sub, hasSub := m["content"].(map[string]any); hasSub && strings.EqualFold(strFromAny(m["type"]), "content") {
					decodeOne(sub)
					continue
				}
				decodeOne(m)
			}
		}
	}
	return out
}

// FormatContentBlockText 将 ContentBlock（含 text、resource 与 resource_link）规范化为可展示文本片段。
func FormatContentBlockText(b ContentBlock) string {
	switch strings.TrimSpace(b.Type) {
	case ContentTypeText:
		return enginekit.SanitizeUTF8(b.Text)
	case ContentTypeResource:
		if b.Resource == nil {
			return ""
		}
		if b.Resource.Text != "" {
			return enginekit.SanitizeUTF8(b.Resource.Text)
		}
		if uri := sanitizeDisplayField(b.Resource.URI, 512); uri != "" {
			return "[" + uri + "](" + uri + ")"
		}
		return ""
	case ContentTypeResourceLink:
		label := sanitizeDisplayField(b.Title, 128)
		if label == "" {
			label = sanitizeDisplayField(b.Name, 128)
		}
		uri := sanitizeDisplayField(b.URI, 1024)
		if uri == "" {
			return label
		}
		if label == "" {
			label = uri
		}
		line := "[" + label + "](" + uri + ")"
		if mime := sanitizeDisplayField(b.MimeType, 64); mime != "" {
			line += " (" + mime + ")"
		}
		return line
	default:
		return ""
	}
}

// FileDiff 描述从 ACP 工具更新中提取的单文件写前/写后快照及前像状态。
type FileDiff struct {
	Path          string
	OldText       string
	HasOld        bool
	NewText       string
	HasNew        bool
	Deleted       bool
	PreImageState pluginapi.EngineFilePreImageState
}

// InferPreImageState 按真实语义推断 5 态前像枚举（present/missing/empty/deleted/unknown），绝不伪造快照：
// - 若显式提供合法 PreImageState 则原样保留；
// - Deleted==true 对应 deleted；
// - HasOld==true 且 OldText=="" 对应 empty，OldText!="" 对应 present；
// - HasOld==false 且 HasNew==true 时若明确标记新建则为 missing，否则返回 unknown。
func InferPreImageState(diff FileDiff) pluginapi.EngineFilePreImageState {
	if pluginapi.ValidEngineFilePreImageState(diff.PreImageState) {
		return diff.PreImageState
	}
	if diff.Deleted {
		return pluginapi.EngineFilePreImageDeleted
	}
	if diff.HasOld {
		if diff.OldText == "" {
			return pluginapi.EngineFilePreImageEmpty
		}
		return pluginapi.EngineFilePreImagePresent
	}
	return pluginapi.EngineFilePreImageUnknown
}

// BuildFileWillWriteEvent 构造符合 Plume 校验契约的 file_will_write 写前事件。
func BuildFileWillWriteEvent(turnID, sessionID, diffPath string, state pluginapi.EngineFilePreImageState) (pluginapi.EngineTurnEvent, error) {
	cleanedPath, err := validateDiffPath(diffPath)
	if err != nil {
		return pluginapi.EngineTurnEvent{}, err
	}
	if state == "" {
		state = pluginapi.EngineFilePreImageUnknown
	}
	if !pluginapi.ValidEngineFilePreImageState(state) {
		return pluginapi.EngineTurnEvent{}, errors.New("acpkit: invalid PreImageState for file_will_write")
	}
	return pluginapi.EngineTurnEvent{
		TurnID:        turnID,
		SessionID:     sessionID,
		Kind:          "file_will_write",
		DiffPath:      cleanedPath,
		PreImageState: state,
	}, nil
}

// BuildFileChangedEvent 构造符合 Plume 校验契约的 file_changed 事件（自动执行 256 KiB 双预算截断与 5 态前像标注）。
func BuildFileChangedEvent(turnID, sessionID string, diff FileDiff) (pluginapi.EngineTurnEvent, error) {
	cleanedPath, err := validateDiffPath(diff.Path)
	if err != nil {
		return pluginapi.EngineTurnEvent{}, err
	}
	state := InferPreImageState(diff)
	oldText := TruncateDiffText(enginekit.SanitizeUTF8(diff.OldText), MaxTurnEventDiffBytes)
	newText := TruncateDiffText(enginekit.SanitizeUTF8(diff.NewText), MaxTurnEventDiffBytes)
	if state == pluginapi.EngineFilePreImageDeleted {
		newText = ""
	}
	return pluginapi.EngineTurnEvent{
		TurnID:        turnID,
		SessionID:     sessionID,
		Kind:          "file_changed",
		DiffPath:      cleanedPath,
		DiffOld:       oldText,
		DiffNew:       newText,
		PreImageState: state,
	}, nil
}

// ExtractToolDiffs 从 ACP tool_call / tool_call_update 载荷中提取全部结构化文件 Diff，
// 兼容扁平、嵌套 content 块与 v2 changes 列表，并在块缺省路径时按序回退 fallbackPaths。
func ExtractToolDiffs(update map[string]any, fallbackPaths ...string) []FileDiff {
	if len(update) == 0 {
		return nil
	}
	fallbackPath := ""
	for _, fp := range fallbackPaths {
		if trimmed := normalizeFileURIPath(fp); trimmed != "" {
			fallbackPath = trimmed
			break
		}
	}
	var out []FileDiff
	appendDiffMap := func(m map[string]any) {
		p := normalizeFileURIPath(firstStringMap(m, "path", "filePath", "file_path"))
		if p == "" {
			p = normalizeFileURIPath(fallbackPath)
		}
		if p == "" {
			return
		}
		oldRaw, hasOld := lookupAny(m, "oldText", "old_text", "before", "old")
		newRaw, hasNew := lookupAny(m, "newText", "new_text", "after", "new")
		fd := FileDiff{Path: p}
		if hasOld && oldRaw != nil {
			fd.HasOld = true
			fd.OldText = TruncateDiffText(strFromAny(oldRaw), MaxTurnEventDiffBytes)
		}
		if hasNew && newRaw != nil {
			fd.HasNew = true
			fd.NewText = TruncateDiffText(strFromAny(newRaw), MaxTurnEventDiffBytes)
		}
		if del, ok := m["deleted"].(bool); ok && del {
			fd.Deleted = true
		}
		explicitState := pluginapi.EngineFilePreImageState(strings.TrimSpace(strFromAny(m["preImageState"])))
		if !fd.HasOld && !fd.HasNew && !fd.Deleted && !pluginapi.ValidEngineFilePreImageState(explicitState) {
			return
		}
		switch {
		case pluginapi.ValidEngineFilePreImageState(explicitState):
			fd.PreImageState = explicitState
		case fd.Deleted:
			fd.PreImageState = pluginapi.EngineFilePreImageDeleted
		case !fd.HasOld && hasOld && oldRaw == nil && fd.HasNew:
			// ACP 明确传 oldText: null 且给出 newText，语义为新建文件前像缺失（missing）。
			fd.PreImageState = pluginapi.EngineFilePreImageMissing
		default:
			fd.PreImageState = InferPreImageState(fd)
		}
		out = append(out, fd)
	}
	extractContent := func(raw any) {
		items, ok := raw.([]any)
		if !ok {
			return
		}
		for _, item := range items {
			entry, ok := item.(map[string]any)
			if !ok {
				continue
			}
			var m map[string]any
			if strings.EqualFold(strings.TrimSpace(strFromAny(entry["type"])), "diff") {
				m = entry
			} else if sub, ok := entry["content"].(map[string]any); ok && strings.EqualFold(strings.TrimSpace(strFromAny(sub["type"])), "diff") {
				m = sub
			}
			if m == nil {
				continue
			}
			if changes, ok := m["changes"].([]any); ok && len(changes) > 0 {
				out = append(out, extractV2DiffChanges(changes, fallbackPath, appendDiffMap)...)
				continue
			}
			appendDiffMap(m)
		}
	}
	extractContent(update["content"])
	if rawOut, ok := update["rawOutput"].(map[string]any); ok {
		extractContent(rawOut["content"])
	}
	return out
}

// MergeToolDiffs 将同一工具调用多次增量上报的 FileDiff 按路径合并：保留最早有效前像与最新写后快照。
func MergeToolDiffs(existing, incoming []FileDiff) []FileDiff {
	if len(incoming) == 0 {
		return existing
	}
	out := append([]FileDiff(nil), existing...)
	index := make(map[string]int, len(out))
	for i, d := range out {
		index[d.Path] = i
	}
	for _, inc := range incoming {
		if strings.TrimSpace(inc.Path) == "" {
			continue
		}
		if idx, exists := index[inc.Path]; exists {
			cur := out[idx]
			if !cur.HasOld && inc.HasOld {
				cur.OldText = inc.OldText
				cur.HasOld = true
			}
			if cur.PreImageState == "" || cur.PreImageState == pluginapi.EngineFilePreImageUnknown {
				if inc.PreImageState != "" {
					cur.PreImageState = inc.PreImageState
				}
			}
			if inc.HasNew {
				cur.NewText = inc.NewText
				cur.HasNew = true
			}
			if inc.Deleted {
				cur.Deleted = true
				cur.PreImageState = pluginapi.EngineFilePreImageDeleted
			}
			out[idx] = cur
			continue
		}
		index[inc.Path] = len(out)
		out = append(out, inc)
	}
	return out
}

// TruncateDiffText 按原始 UTF-8 字节上限与 JSON 编码字节上限双重约束安全截断 Diff 文本。
func TruncateDiffText(text string, maxBytes int) string {
	if maxBytes <= 0 {
		maxBytes = MaxTurnEventDiffBytes
	}
	if len(text) <= maxBytes && jsonEncodedStringBytes(text) <= maxBytes {
		return text
	}
	suffixBytes := jsonEncodedStringBytes(diffTruncatedSuffix)
	budget := maxBytes - suffixBytes
	if budget <= 0 {
		return truncateUTF8(text, maxBytes)
	}
	// 先按原始字节粗截断，再按 JSON 编码体积收敛，保证绝不切破多字节 UTF-8。
	cand := truncateUTF8(text, budget)
	for len(cand) > 0 && jsonEncodedStringBytes(cand)+suffixBytes > maxBytes {
		cut := max(0, len(cand)-max(1, (jsonEncodedStringBytes(cand)+suffixBytes-maxBytes)/2))
		cand = truncateUTF8(cand, cut)
	}
	return cand + diffTruncatedSuffix
}

// SanitizeTurnEvent 清洗回合流式事件中所有文本、Diff 与数值字段，确保可通过宿主 DecodeEngineTurnEvent 严格校验。
func SanitizeTurnEvent(ev pluginapi.EngineTurnEvent) pluginapi.EngineTurnEvent {
	ev.Text = enginekit.SanitizeUTF8(ev.Text)
	ev.ToolOutput = enginekit.SanitizeUTF8(ev.ToolOutput)
	ev.ToolName = sanitizeDisplayField(ev.ToolName, 128)
	ev.DiffPath = strings.ReplaceAll(strings.TrimSpace(enginekit.SanitizeUTF8(ev.DiffPath)), "\x00", "")
	if len(ev.DiffPath) > 4096 {
		ev.DiffPath = truncateUTF8(ev.DiffPath, 4096)
	}
	ev.DiffOld = TruncateDiffText(enginekit.SanitizeUTF8(ev.DiffOld), MaxTurnEventDiffBytes)
	ev.DiffNew = TruncateDiffText(enginekit.SanitizeUTF8(ev.DiffNew), MaxTurnEventDiffBytes)
	if ev.PreImageState != "" && !pluginapi.ValidEngineFilePreImageState(ev.PreImageState) {
		ev.PreImageState = pluginapi.EngineFilePreImageUnknown
	}
	if ev.PreImageState != "" && ev.DiffPath == "" {
		ev.PreImageState = ""
	}
	ev.Attempt = max(0, ev.Attempt)
	ev.MaxAttempts = max(0, ev.MaxAttempts)
	ev.RetryAfterMs = max(0, ev.RetryAfterMs)
	ev.UsedTokens = max(0, ev.UsedTokens)
	ev.WindowTokens = max(0, ev.WindowTokens)
	return ev
}

// SanitizeTurnResult 清洗回合终态结果，保障 stopReason 合法且用量统计非负。
func SanitizeTurnResult(res pluginapi.EngineTurnResult) pluginapi.EngineTurnResult {
	if !pluginapi.ValidEngineStopReason(res.StopReason) {
		if strings.TrimSpace(res.ErrorMessage) != "" {
			res.StopReason = "error"
		} else {
			res.StopReason = "done"
		}
	}
	res.ErrorMessage = enginekit.SanitizeUTF8(res.ErrorMessage)
	res.Text = enginekit.SanitizeUTF8(res.Text)
	res.Thinking = enginekit.SanitizeUTF8(res.Thinking)
	res.InputTokens = max(0, res.InputTokens)
	res.OutputTokens = max(0, res.OutputTokens)
	res.CacheReadTokens = max(0, res.CacheReadTokens)
	res.CacheWriteTokens = max(0, res.CacheWriteTokens)
	return res
}

func validateDiffPath(raw string) (string, error) {
	p := normalizeFileURIPath(enginekit.SanitizeUTF8(raw))
	if p == "" {
		return "", errors.New("acpkit: diffPath must be non-empty")
	}
	if strings.ContainsRune(p, '\x00') {
		return "", errors.New("acpkit: diffPath must not contain NUL byte")
	}
	if len(p) > 4096 {
		return "", errors.New("acpkit: diffPath exceeds 4096 bytes")
	}
	return p, nil
}

func lookupAny(m map[string]any, keys ...string) (any, bool) {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			return v, true
		}
	}
	return nil, false
}

func jsonEncodedStringBytes(s string) int {
	b, err := json.Marshal(s)
	if err != nil {
		return len(s)
	}
	if len(b) >= 2 {
		return len(b) - 2
	}
	return len(b)
}

func sanitizeDisplayField(s string, maxBytes int) string {
	clean := strings.TrimSpace(enginekit.SanitizeUTF8(s))
	var b strings.Builder
	b.Grow(len(clean))
	for _, r := range clean {
		if r < 0x20 || r == 0x7f {
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	if len(out) > maxBytes {
		out = truncateUTF8(out, maxBytes)
	}
	return out
}
