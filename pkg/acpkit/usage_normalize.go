// usage_normalize.go 实现 ACP 终态 PromptUsage 的缓存口径归一，
// 将不同 CLI 的 inputTokens（含缓存或不含缓存）统一对齐为 Plume 计费要求的不含缓存纯输入语义。
package acpkit

// NormalizedPromptUsage 描述已归整为不含缓存纯输入语义的终态 Token 统计。
type NormalizedPromptUsage struct {
	InputTokens      int
	OutputTokens     int
	CacheReadTokens  int
	CacheWriteTokens int
	TotalTokens      int
}

// NormalizePromptUsage 将 ACP PromptUsage 归整为不含缓存的纯输入 Token 口径。
// ACP 规范未限定 inputTokens 是否包含 cachedReadTokens 与 cachedWriteTokens：
//   - 当 totalTokens > 0 且恰好等于 input + output + thought（含独立思考 token）且 input >= cacheSum 时，
//     判定缓存计于 inputTokens 之内，剥离缓存；
//   - 当 totalTokens > 0 且 totalTokens >= input + output + cacheSum 时，
//     判定缓存独立于 inputTokens 之外，原样保留 inputTokens；
//   - 当 totalTokens > 0 且 totalTokens < input + output + cacheSum 且 input >= cacheSum 时，
//     判定缓存计于 inputTokens 之内，扣减缓存得到纯输入；
//   - 当 totalTokens == 0（未上报总计）或 input < cacheSum 时，保守保留 inputTokens，绝不误清零。
func NormalizePromptUsage(u *PromptUsage) NormalizedPromptUsage {
	if u == nil {
		return NormalizedPromptUsage{}
	}
	inTok := max(0, u.InputTokens)
	outTok := max(0, u.OutputTokens)
	thoughtTok := max(0, u.ThoughtTokens)
	cacheR := max(0, u.CachedReadTokens)
	cacheW := max(0, u.CachedWriteTokens)
	total := max(0, u.TotalTokens)

	uncachedIn := inTok
	cacheSum := cacheR + cacheW
	if cacheSum > 0 && total > 0 && inTok >= cacheSum {
		inclusiveWithThought := thoughtTok > 0 && total == inTok+outTok+thoughtTok
		cacheOutside := !inclusiveWithThought && total >= inTok+outTok+cacheSum
		if !cacheOutside {
			uncachedIn = inTok - cacheSum
		}
	}

	normTotal := uncachedIn + outTok + cacheSum
	if total > normTotal {
		normTotal = total
	}
	return NormalizedPromptUsage{
		InputTokens:      uncachedIn,
		OutputTokens:     outTok,
		CacheReadTokens:  cacheR,
		CacheWriteTokens: cacheW,
		TotalTokens:      normTotal,
	}
}
