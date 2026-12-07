// usage.go 实现 thread/tokenUsage/updated 增量去重、未命中缓存纯输入计算、context_estimate 与通用字段解析。
package translator

import (
	"fmt"
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func (t *TurnTranslator) accumulateTokenStep(rawInput, output, cacheRead, cacheWrite int) {
	// 宿主 turnctl 会累加 input + output + cacheRead + cacheWrite，因此此处只上报未命中缓存纯输入防双重计费。
	uncached := rawInput - cacheRead - cacheWrite
	if uncached < 0 {
		uncached = 0
	}
	t.hasTokenUsage = true
	t.inputTokens += uncached
	t.outputTokens += maxZero(output)
	t.cacheReadTokens += maxZero(cacheRead)
	t.cacheWriteTokens += maxZero(cacheWrite)
}

func (t *TurnTranslator) handleTokenUsageUpdated(rec map[string]any) error {
	if rec == nil {
		return nil
	}
	usageRec, _ := rec["tokenUsage"].(map[string]any)
	if usageRec == nil {
		usageRec = rec
	}
	totalRec, _ := usageRec["total"].(map[string]any)
	lastRec, _ := usageRec["last"].(map[string]any)
	windowFloat, hasWindow := asFiniteFloat(usageRec["modelContextWindow"])

	parsedTotal := parseTokenBreakdown(totalRec)
	parsedLast := parseTokenBreakdown(lastRec)
	lastKey := ""
	if parsedLast != nil {
		lastKey = makeLastTokenSignature(*parsedLast)
	}

	if parsedTotal != nil {
		if t.prevTotalUsage != nil {
			dIn := maxZero(parsedTotal.inputTokens - t.prevTotalUsage.inputTokens)
			dOut := maxZero(parsedTotal.outputTokens - t.prevTotalUsage.outputTokens)
			dCacheRead := maxZero(parsedTotal.cachedInputTokens - t.prevTotalUsage.cachedInputTokens)
			dCacheWrite := maxZero(parsedTotal.cacheWriteInputTokens - t.prevTotalUsage.cacheWriteInputTokens)
			subChanged := dIn > 0 || dOut > 0 || dCacheRead > 0 || dCacheWrite > 0
			switch {
			case parsedTotal.totalTokens > t.prevTotalUsage.totalTokens:
				t.accumulateTokenStep(dIn, dOut, dCacheRead, dCacheWrite)
				cp := *parsedTotal
				t.prevTotalUsage = &cp
				if lastKey != "" {
					t.lastTokenUsageKey = lastKey
				}
			case parsedTotal.totalTokens == t.prevTotalUsage.totalTokens && subChanged:
				if dIn > 0 || dOut > 0 {
					t.accumulateTokenStep(dIn, dOut, dCacheRead, dCacheWrite)
				} else if dCacheRead > 0 || dCacheWrite > 0 {
					t.hasTokenUsage = true
					t.inputTokens = maxZero(t.inputTokens - dCacheRead - dCacheWrite)
					t.cacheReadTokens += dCacheRead
					t.cacheWriteTokens += dCacheWrite
				}
				cp := *parsedTotal
				t.prevTotalUsage = &cp
				if lastKey != "" {
					t.lastTokenUsageKey = lastKey
				}
			case parsedTotal.totalTokens < t.prevTotalUsage.totalTokens:
				// total 回落（如压缩/重置）时重锚基线，并按去重后的 last 补计。
				cp := *parsedTotal
				t.prevTotalUsage = &cp
				if parsedLast != nil && lastKey != "" && lastKey != t.lastTokenUsageKey {
					if hasPositiveTokenUsage(*parsedLast) {
						t.accumulateTokenStep(parsedLast.inputTokens, parsedLast.outputTokens, parsedLast.cachedInputTokens, parsedLast.cacheWriteInputTokens)
					}
					t.lastTokenUsageKey = lastKey
				}
			case !hasPositiveTokenUsage(*parsedTotal) && parsedLast != nil && lastKey != "" && lastKey != t.lastTokenUsageKey && hasPositiveTokenUsage(*parsedLast):
				t.accumulateTokenStep(parsedLast.inputTokens, parsedLast.outputTokens, parsedLast.cachedInputTokens, parsedLast.cacheWriteInputTokens)
				t.lastTokenUsageKey = lastKey
			}
		} else {
			// 首条 total 始终作为线程累计基线；缺失 last 时仅锚定基线，避免把历史线程总用量误算为本轮消耗。
			cp := *parsedTotal
			t.prevTotalUsage = &cp
			if parsedLast != nil {
				if hasPositiveTokenUsage(*parsedLast) {
					t.accumulateTokenStep(parsedLast.inputTokens, parsedLast.outputTokens, parsedLast.cachedInputTokens, parsedLast.cacheWriteInputTokens)
				}
				if lastKey != "" {
					t.lastTokenUsageKey = lastKey
				}
			}
		}
	} else if parsedLast != nil && lastKey != "" && lastKey != t.lastTokenUsageKey {
		if hasPositiveTokenUsage(*parsedLast) {
			t.accumulateTokenStep(parsedLast.inputTokens, parsedLast.outputTokens, parsedLast.cachedInputTokens, parsedLast.cacheWriteInputTokens)
		}
		t.lastTokenUsageKey = lastKey
	}

	if hasWindow && windowFloat > 0 && lastRec != nil {
		lastTotal, _ := asFiniteFloat(lastRec["totalTokens"])
		lastInput, _ := asFiniteFloat(lastRec["inputTokens"])
		used := int(lastTotal)
		if used <= 0 {
			used = int(lastInput)
		}
		if used > 0 {
			return t.emit(pluginapi.EngineTurnEvent{
				Kind:         "context_estimate",
				UsedTokens:   used,
				WindowTokens: int(windowFloat),
			})
		}
	}
	return nil
}

func (t *TurnTranslator) resolveStopReason(override string) string {
	if override != "" {
		return override
	}
	switch t.CompletionStatus {
	case "failed":
		return "error"
	case "interrupted":
		return "aborted"
	case "completed":
		return "done"
	}
	if t.CompletionError != nil || t.LastError != nil {
		return "error"
	}
	return "done"
}

func (t *TurnTranslator) resolveErrorMessage(stopReason, override string) string {
	if override != "" {
		return SanitizeUTF8(override)
	}
	if t.CompletionError != nil {
		return FormatCodexError(t.CompletionError).Message
	}
	if stopReason == "error" && t.LastError != nil {
		return FormatCodexError(t.LastError).Message
	}
	return ""
}

func parseTokenBreakdown(rec map[string]any) *parsedTokenBreakdown {
	if rec == nil {
		return nil
	}
	rawTotal, okTotal := asFiniteFloat(rec["totalTokens"])
	rawInput, okInput := asFiniteFloat(rec["inputTokens"])
	rawOutput, okOutput := asFiniteFloat(rec["outputTokens"])
	rawCacheRead, okCacheRead := asFiniteFloat(rec["cachedInputTokens"])
	if !okCacheRead {
		rawCacheRead, okCacheRead = asFiniteFloat(rec["cacheReadTokens"])
	}
	rawCacheWrite, okCacheWrite := asFiniteFloat(rec["cacheWriteInputTokens"])
	if !okCacheWrite {
		rawCacheWrite, okCacheWrite = asFiniteFloat(rec["cacheWriteTokens"])
	}
	rawReasoning, okReasoning := asFiniteFloat(rec["reasoningOutputTokens"])
	if !okTotal && !okInput && !okOutput && !okCacheRead && !okCacheWrite && !okReasoning {
		return nil
	}
	inTok := maxZero(int(rawInput))
	outTok := maxZero(int(rawOutput))
	reasoningTok := maxZero(int(rawReasoning))
	if outTok == 0 && reasoningTok > 0 {
		outTok = reasoningTok
	}
	readTok := maxZero(int(rawCacheRead))
	writeTok := maxZero(int(rawCacheWrite))
	totTok := inTok + outTok
	if okTotal {
		totTok = maxZero(int(rawTotal))
	}
	return &parsedTokenBreakdown{
		totalTokens:           totTok,
		inputTokens:           inTok,
		cachedInputTokens:     readTok,
		cacheWriteInputTokens: writeTok,
		outputTokens:          outTok,
		reasoningOutputTokens: reasoningTok,
	}
}

func hasPositiveTokenUsage(u parsedTokenBreakdown) bool {
	return u.totalTokens > 0 || u.inputTokens > 0 || u.outputTokens > 0 || u.cachedInputTokens > 0 || u.cacheWriteInputTokens > 0 || u.reasoningOutputTokens > 0
}

func makeLastTokenSignature(u parsedTokenBreakdown) string {
	return fmt.Sprintf("%d:%d:%d:%d:%d:%d", u.totalTokens, u.inputTokens, u.outputTokens, u.cachedInputTokens, u.cacheWriteInputTokens, u.reasoningOutputTokens)
}

func extractNotificationTurnID(rec map[string]any) string {
	if rec == nil {
		return ""
	}
	if s := strings.TrimSpace(asString(rec["turnId"])); s != "" {
		return s
	}
	if turn, ok := rec["turn"].(map[string]any); ok {
		return strings.TrimSpace(asString(turn["id"]))
	}
	return ""
}

func toTurnError(raw any) *TurnError {
	if s, ok := raw.(string); ok {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			return &TurnError{Message: trimmed}
		}
		return nil
	}
	rec, ok := raw.(map[string]any)
	if !ok || rec == nil {
		return nil
	}
	msg := asString(rec["message"])
	info := rec["codexErrorInfo"]
	details := asString(rec["additionalDetails"])
	if msg == "" && info == nil && details == "" {
		return nil
	}
	return &TurnError{Message: msg, CodexErrorInfo: info, AdditionalDetails: details}
}

func normalizeToolInput(raw any) map[string]any {
	if rec, ok := raw.(map[string]any); ok && rec != nil {
		return rec
	}
	if raw == nil {
		return map[string]any{}
	}
	return map[string]any{"arguments": raw}
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func firstNonEmptyStr(vals ...string) string {
	for _, s := range vals {
		if s != "" {
			return s
		}
	}
	return ""
}

func turnErrorFromRPCError(rpcErr *protocol.RPCError) *TurnError {
	te := &TurnError{Message: strings.TrimSpace(rpcErr.Message)}
	if te.Message == "" {
		te.Message = rpcErr.Error()
	}
	if s, ok := rpcErr.Data.(string); ok {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			te.AdditionalDetails = trimmed
		}
		return te
	}
	rec, ok := rpcErr.Data.(map[string]any)
	if !ok || rec == nil {
		return te
	}
	if msg := strings.TrimSpace(asString(rec["message"])); msg != "" && rpcErr.Message == "" {
		te.Message = msg
	}
	if det := strings.TrimSpace(asString(rec["additionalDetails"])); det != "" {
		te.AdditionalDetails = det
	}
	info := rec["codexErrorInfo"]
	if info == nil {
		if rec["httpStatusCode"] != nil || rec["turnKind"] != nil || rec["error"] != nil || rec["code"] != nil || rec["type"] != nil {
			info = rec
		}
	} else if tag, ok := info.(string); ok && tag != "" && (rec["httpStatusCode"] != nil || rec["turnKind"] != nil) {
		wrapped := map[string]any{"type": tag}
		if rec["httpStatusCode"] != nil {
			wrapped["httpStatusCode"] = rec["httpStatusCode"]
		}
		if rec["turnKind"] != nil {
			wrapped["turnKind"] = rec["turnKind"]
		}
		info = wrapped
	}
	te.CodexErrorInfo = info
	return te
}

func maxZero(v int) int {
	if v < 0 {
		return 0
	}
	return v
}
