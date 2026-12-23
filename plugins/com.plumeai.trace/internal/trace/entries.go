// entries.go 负责将原始 TelemetryEvent 序列聚合归一化为面板展示与导出统一的 TraceEntry：
// 自动补全轮次编号、归并同 callId/requestId 的钩子轨迹、合并 tool-call 的终态与耗时。
package trace

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

// MaxSnippetRunes 定义历史还原与大字段裁剪的默认最大字符数。
const MaxSnippetRunes = 4096

// TraceEntry 描述归一化后的单条调用轨迹条目（供前端展示与 JSON/Markdown 导出共用）。
type TraceEntry struct {
	ID         string                          `json:"id"`
	Seq        int64                           `json:"seq"`
	Turn       int                             `json:"turn"`
	TS         int64                           `json:"ts"`
	EngineID   string                          `json:"engineId,omitempty"`
	Source     pluginapi.TelemetrySource       `json:"source"`
	Status     pluginapi.TelemetryStatus       `json:"status,omitempty"`
	Summary    string                          `json:"summary"`
	Detail     string                          `json:"detail,omitempty"`
	Input      string                          `json:"input,omitempty"`
	Output     string                          `json:"output,omitempty"`
	ToolName   string                          `json:"toolName,omitempty"`
	CallID     string                          `json:"callId,omitempty"`
	RequestID  string                          `json:"requestId,omitempty"`
	Provider   string                          `json:"provider,omitempty"`
	Model      string                          `json:"model,omitempty"`
	StartedAt  int64                           `json:"startedAt,omitempty"`
	FinishedAt int64                           `json:"finishedAt,omitempty"`
	DurationMs int64                           `json:"durationMs,omitempty"`
	Usage      *pluginapi.TelemetryUsage       `json:"usage,omitempty"`
	Hooks      []pluginapi.TelemetryHookTrace  `json:"hooks,omitempty"`
	Request    *pluginapi.TelemetryRequestMeta `json:"request,omitempty"`
}

type toolResultSummary struct {
	status     pluginapi.TelemetryStatus
	finishedAt int64
	durationMs int64
}

// BuildEntries 将会话遥测事件列表聚合为按轮次组织的调用轨迹条目：
// - 每次遇到 user 自动递增轮次号（当事件未自带正数 Turn 时）；
// - 将挂有 CallID 或 RequestID 的 hook 归并到对应 tool-call / request 条目并按洋葱顺序排列；
// - 无归属的独立 hook（如 prompt.submit）保留为独立条目；
// - 合并同 CallID 的 tool-call 状态更新及对应 tool-result 的终态/结束时刻/耗时，保证时间线准确反映执行时长与成败。
func BuildEntries(events []pluginapi.TelemetryEvent) []TraceEntry {
	if len(events) == 0 {
		return nil
	}

	hooksByCall := make(map[string][]pluginapi.TelemetryHookTrace)
	hooksByReq := make(map[string][]pluginapi.TelemetryHookTrace)
	resultByCall := make(map[string]toolResultSummary)

	for _, ev := range events {
		if ev.Source == pluginapi.TelemetrySourceHook && ev.HookTrace != nil {
			if ev.CallID != "" {
				hooksByCall[ev.CallID] = append(hooksByCall[ev.CallID], cloneHookTrace(*ev.HookTrace))
			} else if ev.RequestID != "" {
				hooksByReq[ev.RequestID] = append(hooksByReq[ev.RequestID], cloneHookTrace(*ev.HookTrace))
			}
			continue
		}
		if ev.Source == pluginapi.TelemetrySourceToolResult && ev.CallID != "" {
			fin := ev.FinishedAt
			if fin <= 0 {
				fin = ev.At
			}
			resultByCall[ev.CallID] = toolResultSummary{
				status:     ev.Status,
				finishedAt: fin,
				durationMs: ev.DurationMs,
			}
		}
	}

	entries := make([]TraceEntry, 0, len(events))
	toolCallIdx := make(map[string]int)
	seenIDs := make(map[string]int, len(events))
	turn := 0
	var fallbackSeq int64

	for _, ev := range events {
		if ev.Source == pluginapi.TelemetrySourceHook && ev.HookTrace != nil && (ev.CallID != "" || ev.RequestID != "") {
			continue
		}
		curTurn := ev.Turn
		if curTurn > 0 {
			if curTurn > turn {
				turn = curTurn
			}
		} else {
			if ev.Source == pluginapi.TelemetrySourceUser {
				turn++
			}
			if turn > 0 {
				curTurn = turn
			} else {
				curTurn = 1
			}
		}

		// 若同一 CallID 收到后续 tool-call 更新（如 running -> done），原地合并而非产生重复行。
		if ev.Source == pluginapi.TelemetrySourceToolCall && ev.CallID != "" {
			if idx, exists := toolCallIdx[ev.CallID]; exists {
				mergeToolCallUpdate(&entries[idx], ev)
				continue
			}
		}

		seq := ev.Seq
		if seq <= 0 {
			fallbackSeq++
			seq = fallbackSeq
		} else if seq > fallbackSeq {
			fallbackSeq = seq
		}

		baseID := fmt.Sprintf("trace-%d", seq)
		count := seenIDs[baseID]
		seenIDs[baseID] = count + 1
		id := baseID
		if count > 0 {
			id = fmt.Sprintf("%s-%d", baseID, count)
		}

		ent := TraceEntry{
			ID:         id,
			Seq:        seq,
			Turn:       curTurn,
			TS:         ev.At,
			EngineID:   ev.EngineID,
			Source:     ev.Source,
			Status:     ev.Status,
			Summary:    ev.Summary,
			Detail:     ev.Detail,
			Input:      ev.Input,
			Output:     ev.Output,
			ToolName:   ev.ToolName,
			CallID:     ev.CallID,
			RequestID:  ev.RequestID,
			Provider:   ev.Provider,
			Model:      ev.Model,
			StartedAt:  ev.StartedAt,
			FinishedAt: ev.FinishedAt,
			DurationMs: ev.DurationMs,
			Usage:      cloneUsage(ev.Usage),
			Request:    cloneRequestMeta(ev.Request),
		}

		switch ev.Source {
		case pluginapi.TelemetrySourceToolCall:
			if ev.CallID != "" {
				toolCallIdx[ev.CallID] = len(entries)
				if hs := hooksByCall[ev.CallID]; len(hs) > 0 {
					ent.Hooks = sortHookTraces(hs)
				}
				if res, ok := resultByCall[ev.CallID]; ok {
					applyToolResultToCall(&ent, res)
				}
			}
		case pluginapi.TelemetrySourceRequest:
			if ev.RequestID != "" {
				if hs := hooksByReq[ev.RequestID]; len(hs) > 0 {
					ent.Hooks = sortHookTraces(hs)
				}
			}
		case pluginapi.TelemetrySourceHook:
			if ev.HookTrace != nil {
				ent.Hooks = []pluginapi.TelemetryHookTrace{cloneHookTrace(*ev.HookTrace)}
			}
		}
		entries = append(entries, ent)
	}
	return entries
}

func mergeToolCallUpdate(dst *TraceEntry, ev pluginapi.TelemetryEvent) {
	if ev.Status != "" {
		dst.Status = ev.Status
	}
	if ev.Summary != "" {
		dst.Summary = ev.Summary
	}
	if ev.Detail != "" {
		dst.Detail = ev.Detail
	}
	if ev.Input != "" && dst.Input == "" {
		dst.Input = ev.Input
	}
	if ev.Output != "" {
		dst.Output = ev.Output
	}
	if ev.ToolName != "" && dst.ToolName == "" {
		dst.ToolName = ev.ToolName
	}
	if ev.StartedAt > 0 && (dst.StartedAt == 0 || ev.StartedAt < dst.StartedAt) {
		dst.StartedAt = ev.StartedAt
	}
	if ev.FinishedAt > 0 && ev.FinishedAt > dst.FinishedAt {
		dst.FinishedAt = ev.FinishedAt
	}
	if ev.DurationMs > 0 {
		dst.DurationMs = ev.DurationMs
	} else if dst.StartedAt > 0 && dst.FinishedAt > dst.StartedAt {
		dst.DurationMs = dst.FinishedAt - dst.StartedAt
	}
}

func applyToolResultToCall(call *TraceEntry, res toolResultSummary) {
	if (call.Status == "" || call.Status == pluginapi.TelemetryStatusRunning) && res.status != "" {
		call.Status = res.status
	}
	start := call.StartedAt
	if start <= 0 {
		start = call.TS
	}
	if call.DurationMs <= 0 && res.durationMs > 0 {
		call.DurationMs = res.durationMs
	}
	if call.FinishedAt <= 0 {
		if res.finishedAt > 0 && res.finishedAt >= start {
			call.FinishedAt = res.finishedAt
		} else if start > 0 && call.DurationMs > 0 {
			call.FinishedAt = start + call.DurationMs
		}
	}
	if call.DurationMs <= 0 && start > 0 && call.FinishedAt > start {
		call.DurationMs = call.FinishedAt - start
	}
}

func sortHookTraces(in []pluginapi.TelemetryHookTrace) []pluginapi.TelemetryHookTrace {
	out := make([]pluginapi.TelemetryHookTrace, len(in))
	for i, hk := range in {
		out[i] = cloneHookTrace(hk)
	}
	rank := func(hook string) int {
		switch hook {
		case "tool.execute":
			return 0
		case "tool.approve":
			return 1
		case "model.context":
			return 2
		default:
			return 3
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return rank(out[i].Hook) < rank(out[j].Hook)
	})
	return out
}

func cloneHookTrace(in pluginapi.TelemetryHookTrace) pluginapi.TelemetryHookTrace {
	out := in
	if len(in.Layers) > 0 {
		out.Layers = make([]pluginapi.TelemetryHookPass, len(in.Layers))
		copy(out.Layers, in.Layers)
	}
	return out
}

func cloneUsage(in *pluginapi.TelemetryUsage) *pluginapi.TelemetryUsage {
	if in == nil {
		return nil
	}
	cp := *in
	return &cp
}

func cloneRequestMeta(in *pluginapi.TelemetryRequestMeta) *pluginapi.TelemetryRequestMeta {
	if in == nil {
		return nil
	}
	cp := *in
	if len(in.ToolNames) > 0 {
		cp.ToolNames = make([]string, len(in.ToolNames))
		copy(cp.ToolNames, in.ToolNames)
	}
	return &cp
}

// ClipRunes 将字符串按 UTF-8 字符数截断至 maxRunes（含尾部省略号）。
func ClipRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	if maxRunes == 1 {
		return "…"
	}
	n := 0
	for idx := range s {
		if n == maxRunes-1 {
			return s[:idx] + "…"
		}
		n++
	}
	return s
}

func firstLineSummary(text string, maxRunes int) string {
	line := strings.TrimSpace(text)
	if idx := strings.IndexAny(line, "\r\n"); idx >= 0 {
		line = strings.TrimSpace(line[:idx])
	}
	return ClipRunes(line, maxRunes)
}

// paginateEntriesByBudget 在严格字节预算内切片返回条目，确保单次 trace.snapshot 响应永不超出 256 KiB 上限。
func paginateEntriesByBudget(entries []TraceEntry, offset, limit, maxBytes int) ([]TraceEntry, int, bool) {
	total := len(entries)
	if offset >= total {
		return []TraceEntry{}, total, false
	}
	end := total
	if limit > 0 && offset+limit < end {
		end = offset + limit
	}
	page := make([]TraceEntry, 0, min(end-offset, 128))
	usedBytes := 512 // 预留外层元数据字段开销
	for i := offset; i < end; i++ {
		cand := entries[i]
		raw, err := json.Marshal(cand)
		if err != nil {
			continue
		}
		if len(raw) > maxSingleEntryBytes {
			cand = clampOversizedEntry(cand)
			raw, err = json.Marshal(cand)
			if err != nil {
				continue
			}
		}
		if len(page) > 0 && usedBytes+len(raw)+1 > maxBytes {
			break
		}
		page = append(page, cand)
		usedBytes += len(raw) + 1
	}
	nextOffset := offset + len(page)
	return page, nextOffset, nextOffset < total
}

func clampOversizedEntry(e TraceEntry) TraceEntry {
	const fieldCap = 12 * 1024
	e.Input = ClipRunes(e.Input, fieldCap)
	e.Output = ClipRunes(e.Output, fieldCap)
	e.Detail = ClipRunes(e.Detail, fieldCap)
	return e
}
