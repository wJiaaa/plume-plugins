// usage_parse.go 实现 `/usage` stdout 结构化 JSON 与纯文本解析、epoch-0 重置时间过滤及熔断信号检测。
package quota

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
)

var textUsagePctRe = regexp.MustCompile(`(?i)(5\s*h(?:our)?|weekly|7\s*d(?:ay)?|daily|session|quota)[^\n%]{0,40}?(\d{1,3}(?:\.\d+)?)\s*%`)

// ParseUsageOutput 解析 `agy usage --json` 或 `agy -p /usage --output-format json` stdout，并执行非零回合/会话创建熔断检查。
func ParseUsageOutput(rawStdout string, nowMs int64) UsageResult {
	trimmed := strings.TrimSpace(rawStdout)
	if trimmed == "" {
		return UsageResult{Error: "未收到配额输出，请确认 agy 版本支持 /usage 且已完成登录。"}
	}
	if nowMs <= 0 {
		nowMs = time.Now().UnixMilli()
	}

	if obj, ok := unmarshalUsageJSON(trimmed); ok {
		if tripped, reason := detectUsageCircuitTrip(obj); tripped {
			return UsageResult{CircuitBroken: true, CircuitReason: reason, Error: reason}
		}
		if st := strings.TrimSpace(firstStr(obj, "status")); st != "" && !strings.EqualFold(st, "SUCCESS") {
			if errText := firstStr(obj, "error", "message"); errText != "" {
				if antigravity.IsUnauthorizedError(errText) {
					return UsageResult{Error: "配额查询未认证，请先执行 agy acp --login 登录后重试。"}
				}
				return UsageResult{Error: sanitizeMsg(antigravity.RedactVerificationTokens(errText), 240)}
			}
			return UsageResult{Error: fmt.Sprintf("配额查询返回非成功状态（%s），请稍后重试。", sanitizeMsg(st, 40))}
		}
		windows, plan, summary := extractUsageFromJSON(obj)
		if len(windows) > 0 {
			snap := &UsageSnapshot{Windows: windows, Plan: plan, Summary: summary, FetchedAtMs: nowMs}
			return UsageResult{OK: true, Snapshot: snap, Windows: windows, FetchedAtMs: nowMs}
		}
		if textSrc := firstStr(obj, "response", "text", "message", "output"); textSrc != "" {
			if tw := parseUsageFromText(textSrc); len(tw) > 0 {
				snap := &UsageSnapshot{Windows: tw, Summary: sanitizeMsg(textSrc, 160), FetchedAtMs: nowMs}
				return UsageResult{OK: true, Snapshot: snap, Windows: tw, FetchedAtMs: nowMs}
			}
		}
		if errText := firstStr(obj, "error", "message"); errText != "" {
			if antigravity.IsUnauthorizedError(errText) {
				return UsageResult{Error: "配额查询未认证，请先执行 agy acp --login 登录后重试。"}
			}
			return UsageResult{Error: sanitizeMsg(antigravity.RedactVerificationTokens(errText), 240)}
		}
	}

	if tw := parseUsageFromText(trimmed); len(tw) > 0 {
		snap := &UsageSnapshot{Windows: tw, FetchedAtMs: nowMs}
		return UsageResult{OK: true, Snapshot: snap, Windows: tw, FetchedAtMs: nowMs}
	}
	return UsageResult{Error: "未能从 /usage 输出解析出有效配额窗口。"}
}

func unmarshalUsageJSON(trimmed string) (map[string]any, bool) {
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err == nil && obj != nil {
		return obj, true
	}
	// 兼容 stdout 偶发夹带非 JSON 前缀提示行的情况，倒序提取最后一行 JSON 对象。
	lines := strings.Split(trimmed, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var candidate map[string]any
		if err := json.Unmarshal([]byte(line), &candidate); err == nil && candidate != nil {
			return candidate, true
		}
	}
	return nil, false
}

func detectUsageCircuitTrip(obj map[string]any) (bool, string) {
	checkMap := func(m map[string]any) (bool, string) {
		if m == nil {
			return false, ""
		}
		if n, ok := finiteNum(m["num_turns"]); ok && n != 0 {
			return true, "检测到 /usage 返回了非零 num_turns（疑似触发了模型对话），已熔断禁用后续查询。"
		}
		if n, ok := finiteNum(m["numTurns"]); ok && n != 0 {
			return true, "检测到 /usage 返回了非零 numTurns（疑似触发了模型对话），已熔断禁用后续查询。"
		}
		if cid := strings.TrimSpace(firstStr(m, "conversation_id", "conversationId")); cid != "" {
			return true, "检测到 /usage 创建了会话 conversation_id，已熔断禁用后续查询以防产生额外用量。"
		}
		return false, ""
	}
	if ok, reason := checkMap(obj); ok {
		return true, reason
	}
	for _, k := range []string{"meta", "metadata", "data", "result"} {
		if sub, ok := obj[k].(map[string]any); ok {
			if tripped, reason := checkMap(sub); tripped {
				return true, reason
			}
		}
	}
	return false, ""
}

func extractUsageFromJSON(obj map[string]any) ([]UsageWindow, string, string) {
	plan := firstStr(obj, "plan", "tier", "planName")
	summary := firstStr(obj, "summary")
	var windows []UsageWindow

	dataRoot := obj
	if cmd, ok := obj["command"].(map[string]any); ok {
		if d, ok := cmd["data"].(map[string]any); ok {
			dataRoot = d
		}
	} else if d, ok := obj["data"].(map[string]any); ok {
		dataRoot = d
	}
	if plan == "" {
		plan = firstStr(dataRoot, "plan", "tier", "planName")
	}

	if groups, ok := dataRoot["groups"].([]any); ok {
		for gi, rawG := range groups {
			gm, ok := rawG.(map[string]any)
			if !ok {
				continue
			}
			groupName := strings.TrimSpace(firstStr(gm, "label", "name", "title", "id"))
			if groupName == "" {
				groupName = fmt.Sprintf("分组 %d", gi+1)
			}
			buckets, _ := gm["buckets"].([]any)
			for bi, rawB := range buckets {
				bm, ok := rawB.(map[string]any)
				if !ok {
					continue
				}
				if w, ok := parseWindowMap(bm, groupName, fmt.Sprintf("g%d_b%d", gi, bi)); ok {
					windows = append(windows, w)
				}
			}
		}
	}
	if len(windows) == 0 {
		if arr, ok := dataRoot["windows"].([]any); ok {
			for i, rawW := range arr {
				if wm, ok := rawW.(map[string]any); ok {
					if w, ok := parseWindowMap(wm, firstStr(wm, "group"), fmt.Sprintf("w%d", i)); ok {
						windows = append(windows, w)
					}
				}
			}
		}
	}
	if len(windows) == 0 {
		for _, pair := range []struct {
			keys  []string
			label string
			hours int
		}{
			{[]string{"fiveHour", "five_hour", "5h"}, "5 小时配额", 5},
			{[]string{"weekly", "seven_day", "sevenDay", "7d"}, "每周配额", 168},
		} {
			for _, k := range pair.keys {
				if sub, ok := dataRoot[k].(map[string]any); ok {
					if w, ok := parseWindowMap(sub, "", k); ok {
						if w.Label == "" {
							w.Label = pair.label
						}
						if w.WindowHours == 0 {
							w.WindowHours = pair.hours
						}
						windows = append(windows, w)
						break
					}
				}
			}
		}
	}
	return windows, plan, summary
}

func parseWindowMap(m map[string]any, group, fallbackID string) (UsageWindow, bool) {
	remPct, hasRem := -1.0, false
	if v, ok := finiteNum(m["remainingFraction"]); ok {
		remPct, hasRem = clampPct(v*100), true
	} else if v, ok := finiteNum(m["remaining_fraction"]); ok {
		remPct, hasRem = clampPct(v*100), true
	} else if v, ok := finiteNum(m["remainingPercent"]); ok {
		remPct, hasRem = clampPct(v), true
	} else if v, ok := finiteNum(m["remaining_percent"]); ok {
		remPct, hasRem = clampPct(v), true
	} else if v, ok := finiteNum(m["usedPercent"]); ok {
		remPct, hasRem = clampPct(100-v), true
	} else if v, ok := finiteNum(m["used_percent"]); ok {
		remPct, hasRem = clampPct(100-v), true
	} else if v, ok := finiteNum(m["usedFraction"]); ok {
		remPct, hasRem = clampPct((1-v)*100), true
	}
	if !hasRem {
		return UsageWindow{}, false
	}
	label := strings.TrimSpace(firstStr(m, "label", "name", "title", "windowType", "period"))
	hours := inferWindowHours(m, label)
	if label == "" {
		if hours >= 168 {
			label = "每周配额"
		} else if hours == 5 {
			label = "5 小时配额"
		} else {
			label = "模型配额"
		}
	}
	id := strings.TrimSpace(firstStr(m, "id"))
	if id == "" {
		id = fallbackID
	}
	return UsageWindow{
		ID:               id,
		Label:            label,
		Group:            group,
		UsedPercent:      math.Round((100-remPct)*10) / 10,
		RemainingPercent: math.Round(remPct*10) / 10,
		ResetAt:          normalizeResetAt(firstStr(m, "resetAt", "reset_at", "resetTime", "reset_time")),
		WindowHours:      hours,
	}, true
}

func inferWindowHours(m map[string]any, label string) int {
	for _, k := range []string{"windowHours", "window_hours", "hours"} {
		if f, ok := finiteNum(m[k]); ok && f > 0 && f == math.Trunc(f) {
			return int(f)
		}
	}
	lower := strings.ToLower(label + " " + firstStr(m, "window", "windowType", "period", "id"))
	switch {
	case strings.Contains(lower, "week") || strings.Contains(lower, "7d") || strings.Contains(lower, "168") || strings.Contains(lower, "周"):
		return 168
	case strings.Contains(lower, "5h") || strings.Contains(lower, "5 h") || strings.Contains(lower, "five") || strings.Contains(lower, "5 小时"):
		return 5
	case strings.Contains(lower, "day") || strings.Contains(lower, "24h") || strings.Contains(lower, "日"):
		return 24
	default:
		return 0
	}
}

func normalizeResetAt(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" {
		return ""
	}
	parsed, err := time.Parse(time.RFC3339, t)
	if err != nil {
		parsed2, err2 := time.Parse(time.RFC3339Nano, t)
		if err2 != nil {
			return ""
		}
		parsed = parsed2
	}
	if parsed.Unix() <= 0 {
		return ""
	}
	return parsed.UTC().Format(time.RFC3339)
}

func parseUsageFromText(text string) []UsageWindow {
	matches := textUsagePctRe.FindAllStringSubmatch(text, 8)
	if len(matches) == 0 {
		return nil
	}
	out := make([]UsageWindow, 0, len(matches))
	for i, m := range matches {
		pct, err := strconv.ParseFloat(m[2], 64)
		if err != nil {
			continue
		}
		rem := clampPct(pct)
		lowerCtx := strings.ToLower(m[0])
		if strings.Contains(lowerCtx, "used") || strings.Contains(lowerCtx, "已用") {
			rem = clampPct(100 - pct)
		}
		hours := inferWindowHours(nil, m[1])
		label := strings.TrimSpace(m[1])
		if hours == 5 {
			label = "5 小时配额"
		} else if hours == 168 {
			label = "每周配额"
		}
		out = append(out, UsageWindow{
			ID:               fmt.Sprintf("text_%d", i),
			Label:            label,
			UsedPercent:      math.Round((100-rem)*10) / 10,
			RemainingPercent: math.Round(rem*10) / 10,
			WindowHours:      hours,
		})
	}
	return out
}

func clampPct(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func firstStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func finiteNum(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	default:
		return 0, false
	}
}

func sanitizeMsg(raw string, maxRunes int) string {
	s := strings.Join(strings.Fields(raw), " ")
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes-1]) + "…"
}
