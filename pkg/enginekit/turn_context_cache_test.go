// turn_context_cache_test.go 验证 AssembleTurnPrompt 对原生系统前缀首轮冻结、续轮零覆写与 TurnContext append-only 投递的缓存保护契约。
package enginekit

import (
	"strings"
	"testing"
)

func TestAssembleTurnPromptFreezesNativeSystemPrefixAndRoutesTurnContext(t *testing.T) {
	// Turn 1（原生通道）：静态前缀写入 NativeSystemPrompt，动态 TurnContext 独立走 append-only 文本块，绝不混入系统前缀。
	t1 := AssembleTurnPrompt(PromptAssemblyInput{
		UserText:                      "analyze module A",
		SystemPromptAppend:            "STATIC_RULE_1",
		TurnContext:                   "<panel>file_a.go</panel>",
		IsNewSession:                  true,
		SystemPromptSupportedNatively: true,
		TrackSystemPromptChanges:      true,
	})
	if t1.NativeSystemPrompt != "STATIC_RULE_1" {
		t.Fatalf("turn 1 NativeSystemPrompt mismatch: got %q", t1.NativeSystemPrompt)
	}
	if strings.Contains(t1.NativeSystemPrompt, "file_a.go") {
		t.Fatalf("TurnContext must never leak into NativeSystemPrompt: %q", t1.NativeSystemPrompt)
	}
	if !t1.DeliveredTurnContext || !strings.Contains(t1.PrefixText, "<plume_turn_context>\n<panel>file_a.go</panel>\n</plume_turn_context>") {
		t.Fatalf("turn 1 missing <plume_turn_context>: %+v", t1)
	}
	if strings.Contains(t1.PrefixText, "STATIC_RULE_1") {
		t.Fatalf("turn 1 static prefix should not be duplicated into text PrefixText: %q", t1.PrefixText)
	}

	// Turn 2（静态未变、动态变化）：NativeSystemPrompt 必须为空以保 Prompt Cache，只追加新 TurnContext。
	t2 := AssembleTurnPrompt(PromptAssemblyInput{
		UserText:                      "now inspect B",
		SystemPromptAppend:            "STATIC_RULE_1",
		TurnContext:                   "<panel>file_b.go</panel>",
		PreviousSystemPromptAppend:    t1.NextSystemPromptAppend,
		PreviousSystemPromptHash:      t1.NextSystemPromptHash,
		BriefingAlreadyDelivered:      true,
		SystemPromptSupportedNatively: true,
		TrackSystemPromptChanges:      true,
	})
	if t2.NativeSystemPrompt != "" {
		t.Fatalf("turn 2 must freeze native system prompt and return empty NativeSystemPrompt, got %q", t2.NativeSystemPrompt)
	}
	if t2.DeliveredSystemPrompt || !t2.DeliveredTurnContext {
		t.Fatalf("turn 2 unexpected delivery flags: %+v", t2)
	}
	if strings.Contains(t2.PrefixText, "STATIC_RULE_1") || !strings.Contains(t2.PrefixText, "file_b.go") {
		t.Fatalf("turn 2 should deliver only new TurnContext without repeating static prefix: %q", t2.PrefixText)
	}

	// Turn 3（静态前缀罕见追加新段落 + 原生动态通道，如 Codex additionalContext）：
	// NativeSystemPrompt 仍保持空（不改冻结前缀），仅将静态增量与 TurnContext 合并至 NativeTurnContext。
	t3 := AssembleTurnPrompt(PromptAssemblyInput{
		UserText:                      "run check",
		SystemPromptAppend:            "STATIC_RULE_1\n\nNEW_MCP_TOOL_RULE",
		TurnContext:                   "<workspace_reverted_notice>x.go</workspace_reverted_notice>",
		PreviousSystemPromptAppend:    t2.NextSystemPromptAppend,
		PreviousSystemPromptHash:      t2.NextSystemPromptHash,
		BriefingAlreadyDelivered:      true,
		SystemPromptSupportedNatively: true,
		TurnContextSupportedNatively:  true,
		TrackSystemPromptChanges:      true,
	})
	if t3.NativeSystemPrompt != "" {
		t.Fatalf("turn 3 must not overwrite frozen native system prompt, got %q", t3.NativeSystemPrompt)
	}
	if t3.PrefixText != "" || t3.CombinedText != "run check" {
		t.Fatalf("TurnContextSupportedNatively=true should not duplicate context into text prefix: %+v", t3)
	}
	if strings.Contains(t3.NativeTurnContext, "STATIC_RULE_1") ||
		!strings.Contains(t3.NativeTurnContext, "NEW_MCP_TOOL_RULE") ||
		!strings.Contains(t3.NativeTurnContext, "<workspace_reverted_notice>x.go</workspace_reverted_notice>") {
		t.Fatalf("unexpected NativeTurnContext: %q", t3.NativeTurnContext)
	}

	// 斜杠命令必须跳过 TurnContext 包装。
	slash := AssembleTurnPrompt(PromptAssemblyInput{
		UserText:    "/compact",
		TurnContext: "<panel>ignored</panel>",
	})
	if !slash.SkippedForSlashCommand || slash.CombinedText != "/compact" {
		t.Fatalf("slash command must bypass TurnContext wrapper: %+v", slash)
	}
}
