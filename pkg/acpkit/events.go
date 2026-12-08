// events.go 实现符合 Plume v2.2 契约的 file_will_write / file_changed 事件构造器（支持 5 态前像枚举）、
// ACP 工具 Diff 提取合并、256 KiB UTF-8/JSON 双预算截断以及回合事件/结果严格清洗。
package acpkit

import (
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	// MaxTurnEventDiffBytes 与 Plume v2.2 pluginapi.MaxEngineDiffBytes（256 KiB）对齐。
	MaxTurnEventDiffBytes = pluginapi.MaxEngineDiffBytes
	diffTruncatedSuffix   = "\n...[truncated]"
)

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

// BuildFileWillWriteEvent 构造符合 Plume v2.2 校验契约的 file_will_write 写前事件。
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

// BuildFileChangedEvent 构造符合 Plume v2.2 校验契约的 file_changed 事件（自动执行 256 KiB 双预算截断与 5 态前像标注）。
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
// 兼容扁平与嵌套 content 块并在块缺省路径时按序回退 fallbackPaths。
func ExtractToolDiffs(update map[string]any, fallbackPaths ...string) []FileDiff {
	if len(update) == 0 {
		return nil
	}
	fallbackPath := ""
	for _, fp := range fallbackPaths {
		if trimmed := strings.TrimSpace(fp); trimmed != "" {
			fallbackPath = trimmed
			break
		}
	}
	var out []FileDiff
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
			p := strings.TrimSpace(firstStringMap(m, "path", "filePath", "file_path"))
			if p == "" {
				p = fallbackPath
			}
			if p == "" {
				continue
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
				continue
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
		return truncateUTF8ByBytes(text, maxBytes)
	}
	// 先按原始字节粗截断，再按 JSON 编码体积二分收敛，保证绝不切破多字节 UTF-8。
	cand := truncateUTF8ByBytes(text, budget)
	for len(cand) > 0 && jsonEncodedStringBytes(cand)+suffixBytes > maxBytes {
		cut := len(cand) - max(1, (jsonEncodedStringBytes(cand)+suffixBytes-maxBytes)/2)
		if cut < 0 {
			cut = 0
		}
		cand = truncateUTF8ByBytes(cand, cut)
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
		ev.DiffPath = truncateUTF8ByBytes(ev.DiffPath, 4096)
	}
	ev.DiffOld = TruncateDiffText(enginekit.SanitizeUTF8(ev.DiffOld), MaxTurnEventDiffBytes)
	ev.DiffNew = TruncateDiffText(enginekit.SanitizeUTF8(ev.DiffNew), MaxTurnEventDiffBytes)
	if ev.PreImageState != "" && !pluginapi.ValidEngineFilePreImageState(ev.PreImageState) {
		ev.PreImageState = pluginapi.EngineFilePreImageUnknown
	}
	if ev.PreImageState != "" && ev.DiffPath == "" {
		ev.PreImageState = ""
	}
	if ev.Attempt < 0 {
		ev.Attempt = 0
	}
	if ev.MaxAttempts < 0 {
		ev.MaxAttempts = 0
	}
	if ev.RetryAfterMs < 0 {
		ev.RetryAfterMs = 0
	}
	if ev.UsedTokens < 0 {
		ev.UsedTokens = 0
	}
	if ev.WindowTokens < 0 {
		ev.WindowTokens = 0
	}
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
	if res.InputTokens < 0 {
		res.InputTokens = 0
	}
	if res.OutputTokens < 0 {
		res.OutputTokens = 0
	}
	if res.CacheReadTokens < 0 {
		res.CacheReadTokens = 0
	}
	if res.CacheWriteTokens < 0 {
		res.CacheWriteTokens = 0
	}
	return res
}

func validateDiffPath(raw string) (string, error) {
	p := strings.TrimSpace(enginekit.SanitizeUTF8(raw))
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

func truncateUTF8ByBytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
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
		out = truncateUTF8ByBytes(out, maxBytes)
	}
	return out
}
