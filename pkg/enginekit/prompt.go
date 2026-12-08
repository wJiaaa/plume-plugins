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
	ResetSession                  bool
	IsNewSession                  bool
	BriefingAlreadyDelivered      bool
	PendingSystemReinject         bool
	SystemPromptSupportedNatively bool
	DefuseSlash                   func(string) string
}

// PromptAssemblyResult 是 AssembleTurnPrompt 的统一拼装产物。
type PromptAssemblyResult struct {
	ShouldResetBinding     bool
	NativeSystemPrompt     string
	PrefixText             string
	CombinedText           string
	DeliveredBriefing      bool
	ConsumedReinject       bool
	NextBriefingDelivered  bool
	SkippedForSlashCommand bool
}

// AssembleTurnPrompt 统一处理 ResetSession、Briefing 与 SystemPromptAppend：
// - 支持原生系统提示通道时输出 NativeSystemPrompt，否则在首轮或压缩重注时拼入 <plume_system_instructions>；
// - ResetSession 或新建会话且尚未投递时拼入 <plume_context_briefing>；
// - 用户输入以 "/" 开头时跳过前置包装，避免破坏外部 CLI 斜杠命令解析。
func AssembleTurnPrompt(in PromptAssemblyInput) PromptAssemblyResult {
	res := PromptAssemblyResult{
		ShouldResetBinding: in.ResetSession,
	}

	userText := SanitizeUTF8(in.UserText)
	sysPrompt := strings.TrimSpace(SanitizeUTF8(in.SystemPromptAppend))
	briefing := strings.TrimSpace(SanitizeUTF8(in.Briefing))

	isFirstTurn := in.ResetSession || in.IsNewSession
	alreadyDelivered := in.BriefingAlreadyDelivered && !isFirstTurn
	res.NextBriefingDelivered = alreadyDelivered

	var fallbackSysPrompt string
	if sysPrompt != "" {
		if in.SystemPromptSupportedNatively {
			res.NativeSystemPrompt = sysPrompt
		} else {
			fallbackSysPrompt = sysPrompt
		}
	}

	if strings.HasPrefix(strings.TrimSpace(userText), "/") {
		res.CombinedText = userText
		res.SkippedForSlashCommand = fallbackSysPrompt != "" || briefing != ""
		return res
	}

	defuse := func(s string) string {
		if in.DefuseSlash != nil {
			return in.DefuseSlash(s)
		}
		return s
	}

	var parts []string
	if fallbackSysPrompt != "" && (isFirstTurn || in.PendingSystemReinject) {
		parts = append(parts, "<plume_system_instructions>\n"+defuse(fallbackSysPrompt)+"\n</plume_system_instructions>")
		if in.PendingSystemReinject {
			res.ConsumedReinject = true
		}
	}
	if briefing != "" && (isFirstTurn || !alreadyDelivered) {
		parts = append(parts, "<plume_context_briefing>\n"+defuse(briefing)+"\n</plume_context_briefing>")
		res.DeliveredBriefing = true
		res.NextBriefingDelivered = true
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
