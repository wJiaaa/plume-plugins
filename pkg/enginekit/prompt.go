// prompt.go 实现 ResetSession / Briefing / SystemPromptAppend 统一回合提示拼装与 UTF-8 安全切分工具。
package enginekit

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"unicode/utf8"
)

// PromptAssemblyInput 描述单回合组装系统指令、交接摘要与用户正文的全部上下文参数。
type PromptAssemblyInput struct {
	UserText                      string
	Briefing                      string
	SystemPromptAppend            string
	PreviousSystemPromptAppend    string // 可选：上一轮已投递的 SystemPromptAppend 原文，用于 Turn 2+ 计算动态变更增量
	PreviousSystemPromptHash      string // 可选：持久化存储的上一轮 SystemPromptAppend 摘要，无原文时用于检测跨重启变更
	TrackSystemPromptChanges      bool   // 设为 true 时，即便上一轮 SystemPromptAppend 为空（首轮为空或中途退出清空），后续新增/重进的动态指令也会自动注入
	ResetSession                  bool
	IsNewSession                  bool
	BriefingAlreadyDelivered      bool
	PendingSystemReinject         bool
	SystemPromptSupportedNatively bool
	MaxBriefingBytes              int // 可选：限制交接 Briefing 的字节预算（0 表示不额外裁剪）
	MaxBriefingTokens             int // 可选：限制交接 Briefing 的估算 Token 预算（0 表示不额外裁剪）
	DefuseSlash                   func(string) string
}

// PromptAssemblyResult 是 AssembleTurnPrompt 的统一拼装产物。
type PromptAssemblyResult struct {
	ShouldResetBinding     bool
	NativeSystemPrompt     string
	PrefixText             string
	CombinedText           string
	DeliveredBriefing      bool
	DeliveredSystemPrompt  bool
	SystemPromptDelta      string
	ConsumedReinject       bool
	NextBriefingDelivered  bool
	NextSystemPromptAppend string
	NextSystemPromptHash   string
	SkippedForSlashCommand bool
}

// AssembleTurnPrompt 统一处理 ResetSession、Briefing 与 SystemPromptAppend：
//   - 支持原生系统提示通道时输出 NativeSystemPrompt；
//   - 文本回退路径下：首轮或压缩重注时拼入完整 <plume_system_instructions>，
//     Turn 2+ 若 SystemPromptAppend 发生动态变更（如中途 /plan、<workspace_reverted_notice>、PanelContext、中断提示），
//     按段落增量注入当前轮消息前缀，不在 resume/load 后静默丢弃；
//   - ResetSession 或新建会话且尚未投递时拼入 <plume_context_briefing>；
//   - 用户输入以 "/" 开头时跳过前置包装，避免破坏外部 CLI 斜杠命令解析。
func AssembleTurnPrompt(in PromptAssemblyInput) PromptAssemblyResult {
	res := PromptAssemblyResult{
		ShouldResetBinding: in.ResetSession,
	}

	userText := SanitizeUTF8(in.UserText)
	sysPrompt := strings.TrimSpace(SanitizeUTF8(in.SystemPromptAppend))
	prevSysPrompt := strings.TrimSpace(SanitizeUTF8(in.PreviousSystemPromptAppend))
	prevSysHash := strings.TrimSpace(in.PreviousSystemPromptHash)
	briefing := strings.TrimSpace(SanitizeUTF8(in.Briefing))

	isFirstTurn := in.ResetSession || in.IsNewSession
	alreadyDelivered := in.BriefingAlreadyDelivered && !isFirstTurn
	res.NextBriefingDelivered = alreadyDelivered
	if isFirstTurn {
		prevSysPrompt = ""
		prevSysHash = ""
	}
	res.NextSystemPromptAppend = prevSysPrompt
	res.NextSystemPromptHash = prevSysHash

	var fallbackSysPrompt string
	if sysPrompt != "" {
		if in.SystemPromptSupportedNatively {
			res.NativeSystemPrompt = sysPrompt
			res.NextSystemPromptAppend = sysPrompt
			res.NextSystemPromptHash = ShortHash(sysPrompt)
		} else {
			fallbackSysPrompt = sysPrompt
		}
	}

	if strings.HasPrefix(strings.TrimSpace(userText), "/") {
		res.CombinedText = userText
		res.SkippedForSlashCommand = fallbackSysPrompt != "" || briefing != ""
		return res
	}

	if sysPrompt == "" {
		// 非斜杠命令回合且本轮动态系统提示已清空（例如退出 Plan 模式）：重置状态，确保后续重新进入时可再次注入。
		res.NextSystemPromptAppend = ""
		res.NextSystemPromptHash = ""
	}

	defuse := func(s string) string {
		if in.DefuseSlash != nil {
			return in.DefuseSlash(s)
		}
		return s
	}

	var parts []string
	if fallbackSysPrompt != "" {
		sysToInject := resolveFallbackSystemPromptInjection(
			fallbackSysPrompt, prevSysPrompt, prevSysHash,
			isFirstTurn, in.PendingSystemReinject, in.TrackSystemPromptChanges,
		)
		if sysToInject != "" {
			parts = append(parts, "<plume_system_instructions>\n"+defuse(sysToInject)+"\n</plume_system_instructions>")
			res.DeliveredSystemPrompt = true
			res.SystemPromptDelta = sysToInject
			res.NextSystemPromptAppend = fallbackSysPrompt
			res.NextSystemPromptHash = ShortHash(fallbackSysPrompt)
			if in.PendingSystemReinject {
				res.ConsumedReinject = true
			}
		} else if prevSysPrompt != "" || prevSysHash != "" || in.TrackSystemPromptChanges {
			res.NextSystemPromptAppend = fallbackSysPrompt
			res.NextSystemPromptHash = ShortHash(fallbackSysPrompt)
		}
	}
	if briefing != "" && (isFirstTurn || !alreadyDelivered) {
		if in.MaxBriefingBytes > 0 || in.MaxBriefingTokens > 0 {
			briefing, _ = BoundBriefing(briefing, in.MaxBriefingBytes, in.MaxBriefingTokens)
		}
		if briefing != "" {
			parts = append(parts, "<plume_context_briefing>\n"+defuse(briefing)+"\n</plume_context_briefing>")
			res.DeliveredBriefing = true
			res.NextBriefingDelivered = true
		}
	}

	if len(parts) == 0 {
		res.CombinedText = userText
		return res
	}
	res.PrefixText = strings.Join(parts, "\n\n")
	if strings.TrimSpace(userText) == "" {
		res.CombinedText = res.PrefixText
		return res
	}
	res.CombinedText = res.PrefixText + "\n\n" + userText
	return res
}

func resolveFallbackSystemPromptInjection(
	cur, prev, prevHash string,
	isFirstTurn, pendingReinject, trackChanges bool,
) string {
	if isFirstTurn || pendingReinject {
		return cur
	}
	if prev != "" {
		delta, _ := DiffSystemPromptAppend(prev, cur)
		return delta
	}
	if prevHash != "" {
		if ShortHash(cur) != prevHash {
			return cur
		}
		return ""
	}
	if trackChanges {
		return cur
	}
	return ""
}

// DiffSystemPromptAppend 按空行分段比较上一轮与本轮 SystemPromptAppend，
// 返回本轮新增或修改的动态段落文本（保持原顺序）及是否发生变化，避免 Turn 2+ 重复灌入静态指令或丢弃动态指令。
func DiffSystemPromptAppend(prev, current string) (delta string, changed bool) {
	prevNorm := normalizePromptNewlines(prev)
	curNorm := normalizePromptNewlines(current)
	if curNorm == "" {
		return "", prevNorm != ""
	}
	if prevNorm == "" {
		return curNorm, true
	}
	if prevNorm == curNorm {
		return "", false
	}

	prevParas := splitPromptParagraphs(prevNorm)
	curParas := splitPromptParagraphs(curNorm)
	prevCounts := make(map[string]int, len(prevParas))
	for _, p := range prevParas {
		prevCounts[p]++
	}
	var added []string
	for _, p := range curParas {
		if prevCounts[p] > 0 {
			prevCounts[p]--
			continue
		}
		added = append(added, p)
	}
	return strings.Join(added, "\n\n"), true
}

func normalizePromptNewlines(s string) string {
	s = strings.ReplaceAll(SanitizeUTF8(s), "\r\n", "\n")
	return strings.TrimSpace(s)
}

func splitPromptParagraphs(s string) []string {
	raw := strings.Split(s, "\n\n")
	out := make([]string, 0, len(raw))
	for _, part := range raw {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// SanitizeUTF8 将字符串中的非法 UTF-8 字节序列替换为 Unicode 替换符，确保 JSON/协议传输安全。
func SanitizeUTF8(s string) string {
	if s == "" || utf8.ValidString(s) {
		return s
	}
	return strings.ToValidUTF8(s, "\uFFFD")
}

// ShortHash 计算非空字符串去除首尾空白后的 16 字符 SHA-256 摘要，空串返回空串。
func ShortHash(s string) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(trimmed))
	return hex.EncodeToString(sum[:8])
}

// SplitUTF8ByMaxBytes 按 UTF-8 字符边界将文本切分为每片不超过 maxBytes 字节的切片。
func SplitUTF8ByMaxBytes(s string, maxBytes int) []string {
	if s == "" {
		return nil
	}
	s = SanitizeUTF8(s)
	if maxBytes <= 0 || len(s) <= maxBytes {
		return []string{s}
	}
	var chunks []string
	start := 0
	for start < len(s) {
		end := start + maxBytes
		if end >= len(s) {
			chunks = append(chunks, s[start:])
			break
		}
		for end > start && !utf8.RuneStart(s[end]) {
			end--
		}
		if end == start {
			_, size := utf8.DecodeRuneInString(s[start:])
			if size <= 0 {
				size = 1
			}
			end = start + size
		}
		chunks = append(chunks, s[start:end])
		start = end
	}
	return chunks
}
