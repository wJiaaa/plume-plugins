// budget.go 实现工具入参脱敏裁剪与 EngineTurnResult 256 KiB JSON 载荷预算硬限制。
package translator

import (
	"encoding/json"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	maxToolOutputChunkBytes  = 64 * 1024
	maxTextChunkBytes        = 64 * 1024
	maxEventTextBytes        = 240 * 1024
	maxPayloadBytes          = 256 * 1024
	maxResultJSONBytes       = 248 * 1024
	maxToolInputPreviewBytes = 64 * 1024
	toolOutputTruncSuffix    = "\n... (output truncated)"
	textTruncSuffix          = "\n... (truncated)"
	errorTruncSuffix         = "... (truncated)"
	oversizedResultOmitted   = "Result omitted: too large to display."
)

func truncateJSONSafeUTF8(text string, maxRawBytes int, suffix string, maxJSONBytes int) string {
	if maxJSONBytes <= 0 {
		maxJSONBytes = maxResultJSONBytes
	}
	out := TruncateUTF8Bytes(text, maxRawBytes, suffix)
	for {
		encoded, err := json.Marshal(out)
		if err != nil || len(encoded) <= maxJSONBytes {
			return out
		}
		rawBytes := len(out)
		if rawBytes <= len(suffix) {
			budget := maxJSONBytes / 4
			if budget < 1 {
				budget = 1
			}
			return TruncateUTF8Bytes(suffix, budget, "")
		}
		nextBudget := (rawBytes*maxJSONBytes)/len(encoded) - 64
		if nextBudget < len(suffix) {
			nextBudget = len(suffix)
		}
		if nextBudget >= rawBytes {
			nextBudget = rawBytes - 1
		}
		next := TruncateUTF8Bytes(text, nextBudget, suffix)
		if next == out {
			return out
		}
		out = next
	}
}

func sanitizeFileChangesForToolInput(changes []any) []any {
	raw, err := json.Marshal(map[string]any{"changes": changes})
	if err == nil && len(raw) <= maxEventTextBytes {
		return changes
	}
	out := make([]any, 0, len(changes))
	for _, entry := range changes {
		rec, ok := entry.(map[string]any)
		if !ok || rec == nil {
			out = append(out, entry)
			continue
		}
		compact := map[string]any{"diffTruncated": true}
		if p, exists := rec["path"]; exists {
			compact["path"] = p
		}
		if k, exists := rec["kind"]; exists {
			compact["kind"] = k
		}
		out = append(out, compact)
	}
	return out
}

func sanitizeToolInput(toolInput map[string]any) json.RawMessage {
	if toolInput == nil {
		toolInput = map[string]any{}
	}
	raw, err := json.Marshal(toolInput)
	if err == nil && len(raw) <= maxEventTextBytes {
		return raw
	}
	preview := truncateJSONSafeUTF8(
		SanitizeUTF8(string(raw)),
		maxToolInputPreviewBytes,
		textTruncSuffix,
		maxEventTextBytes-1024,
	)
	wrapped, _ := json.Marshal(map[string]any{
		"truncated": true,
		"preview":   preview,
	})
	return wrapped
}

func enforceTurnResultPayloadBudget(res pluginapi.EngineTurnResult) pluginapi.EngineTurnResult {
	measure := func(cand pluginapi.EngineTurnResult) int {
		b, err := json.Marshal(cand)
		if err != nil {
			return 0
		}
		return len(b)
	}
	if measure(res) <= maxPayloadBytes {
		return res
	}

	bounded := res
	if len(bounded.ErrorMessage) > 16*1024 {
		bounded.ErrorMessage = truncateJSONSafeUTF8(bounded.ErrorMessage, 16*1024, errorTruncSuffix, 16*1024)
	}
	if measure(bounded) > maxPayloadBytes && bounded.Thinking != "" {
		target := 220 * 1024
		if bounded.Text != "" {
			target = 64 * 1024
		}
		bounded.Thinking = truncateJSONSafeUTF8(bounded.Thinking, target, textTruncSuffix, target)
	}
	if measure(bounded) > maxPayloadBytes && bounded.Text != "" {
		probe := bounded
		probe.Text = ""
		rem := maxResultJSONBytes - measure(probe)
		if rem < 1024 {
			rem = 1024
		}
		bounded.Text = truncateJSONSafeUTF8(bounded.Text, rem, textTruncSuffix, rem)
	}
	if measure(bounded) > maxPayloadBytes && bounded.Thinking != "" {
		probe := bounded
		probe.Thinking = ""
		rem := maxResultJSONBytes - measure(probe)
		if rem < 1024 {
			rem = 1024
		}
		bounded.Thinking = truncateJSONSafeUTF8(bounded.Thinking, rem, textTruncSuffix, rem)
	}
	return bounded
}
