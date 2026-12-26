// briefing_budget_test.go 验证 BoundBriefing 与 AssembleTurnPrompt 在字节与 Token 双预算下优先保留最新轮次。
package enginekit

import (
	"strings"
	"testing"
)

func TestBoundBriefingKeepsNewestTurnsAndValidWrapper(t *testing.T) {
	briefing := strings.Join([]string{
		"<conversation_handoff_briefing>",
		"Prior conversation context carried into this session (oldest to newest excerpt):",
		"[User] Turn 1: old background question about legacy module alpha",
		"[Assistant] Turn 1: old reply discussing legacy module alpha in detail",
		"[User] Turn 2: middle question about database schema migration",
		"[Assistant] Turn 2: middle reply about database schema migration",
		"[User] Turn 3: latest critical decision about payment rollback",
		"[Assistant] Turn 3: latest confirmed fix for payment rollback",
		"</conversation_handoff_briefing>",
	}, "\n")

	bounded, changed := BoundBriefing(briefing, 320, 0)
	if !changed {
		t.Fatal("expected structured briefing to be trimmed under 320 byte budget")
	}
	if len(bounded) > 320 {
		t.Fatalf("len(bounded)=%d exceeds 320: %s", len(bounded), bounded)
	}
	if !strings.HasPrefix(bounded, "<conversation_handoff_briefing>") || !strings.HasSuffix(bounded, "</conversation_handoff_briefing>") {
		t.Fatalf("wrapper tags broken: %s", bounded)
	}
	if !strings.Contains(bounded, "Turn 3: latest confirmed fix") {
		t.Fatalf("newest turn must be preserved: %s", bounded)
	}
	if strings.Contains(bounded, "Turn 1: old background") {
		t.Fatalf("oldest turn should have been dropped first: %s", bounded)
	}

	// Token 预算裁剪（含中文多字节字符）同样优先保留尾部最新轮次。
	cjkBriefing := strings.Join([]string{
		"<conversation_handoff_briefing>",
		"Prior conversation context carried into this session (oldest to newest excerpt):",
		"[User] 第一轮旧问题：" + strings.Repeat("历史背景", 40),
		"[Assistant] 第一轮旧回复：" + strings.Repeat("旧方案说明", 40),
		"[User] 最新轮问题：请直接修复登录超时",
		"[Assistant] 最新轮结论：已定位到刷新令牌竞态",
		"</conversation_handoff_briefing>",
	}, "\n")
	tokBounded, tokChanged := BoundBriefing(cjkBriefing, 0, 90)
	if !tokChanged {
		t.Fatal("expected CJK briefing to be trimmed under 90 token budget")
	}
	if gotTok := EstimateTextTokens(tokBounded); gotTok > 90 {
		t.Fatalf("EstimateTextTokens=%d exceeds 90: %s", gotTok, tokBounded)
	}
	if !strings.Contains(tokBounded, "已定位到刷新令牌竞态") {
		t.Fatalf("newest CJK turn lost: %s", tokBounded)
	}
	if strings.Contains(tokBounded, "历史背景") {
		t.Fatalf("oldest CJK turn should be dropped: %s", tokBounded)
	}
}

func TestAssembleTurnPromptRespectsBriefingDualBudget(t *testing.T) {
	briefing := strings.Join([]string{
		"<conversation_handoff_briefing>",
		"Prior conversation context carried into this session (oldest to newest excerpt):",
		"[User] Old turn " + strings.Repeat("x", 400),
		"[Assistant] Latest turn answer: keep-me",
		"</conversation_handoff_briefing>",
	}, "\n")
	res := AssembleTurnPrompt(PromptAssemblyInput{
		UserText:          "continue",
		Briefing:          briefing,
		IsNewSession:      true,
		MaxBriefingBytes:  260,
		MaxBriefingTokens: 120,
	})
	if !res.DeliveredBriefing {
		t.Fatal("expected DeliveredBriefing=true")
	}
	if !strings.Contains(res.PrefixText, "keep-me") {
		t.Fatalf("expected newest briefing line to survive: %s", res.PrefixText)
	}
	if !strings.Contains(res.PrefixText, "</plume_context_briefing>") {
		t.Fatalf("expected intact outer briefing tag: %s", res.PrefixText)
	}
}
