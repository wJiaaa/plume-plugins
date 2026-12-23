// review_test.go 覆盖 /review 参数解析、三档编排提示与动态 delegate 发现/阻断、
// 审阅简报柔性入参解析、原话与已批准计划 Markdown 渲染以及 StartPaneItem ID 规整。
package review

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestParseCommandTargetsFlagsAndErrors(t *testing.T) {
	t.Run("empty defaults to local and configured effort", func(t *testing.T) {
		req, err := ParseCommand("   ", EffortHigh)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if req.TargetKind != TargetLocal || req.Target != "" || req.Effort != EffortHigh || req.EffortExplicit || req.PostComment {
			t.Fatalf("unexpected req: %+v", req)
		}
		reqDef, err := ParseCommand("", "")
		if err != nil || reqDef.Effort != EffortMedium {
			t.Fatalf("expected fallback medium effort, got %+v err=%v", reqDef, err)
		}
	})

	t.Run("pr refs and comment flag", func(t *testing.T) {
		for _, tc := range []struct {
			raw        string
			target     string
			wantEffort Effort
		}{
			{"123 --comment", "123", EffortHigh},
			{"1234567 --comment", "1234567", EffortHigh},
			{"42 --effort=low --comment", "42", EffortLow},
			{"#128 --comment --effort high", "#128", EffortHigh},
			{"PR #42 --effort=low --comment", "PR #42", EffortLow},
			{"https://github.com/org/repo/pull/99 --comment", "https://github.com/org/repo/pull/99", EffortHigh},
		} {
			req, err := ParseCommand(tc.raw, EffortMedium)
			if err != nil {
				t.Fatalf("ParseCommand(%q) failed: %v", tc.raw, err)
			}
			if req.TargetKind != TargetPR || req.Target != tc.target || !req.PostComment || req.Effort != tc.wantEffort {
				t.Fatalf("ParseCommand(%q) => %+v wantEffort=%s", tc.raw, req, tc.wantEffort)
			}
		}
	})

	t.Run("git ref and branch range", func(t *testing.T) {
		req, err := ParseCommand("origin/main...HEAD --effort medium", EffortLow)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if req.TargetKind != TargetRef || req.Target != "origin/main...HEAD" || req.Effort != EffortMedium || !req.EffortExplicit {
			t.Fatalf("unexpected ref req: %+v", req)
		}

		br, err := ParseCommand("feat/auth-refactor", EffortMedium)
		if err != nil {
			t.Fatalf("unexpected branch error: %v", err)
		}
		if br.TargetKind != TargetRef || br.Target != "feat/auth-refactor" {
			t.Fatalf("expected branch feat/auth-refactor to classify as TargetRef, got %+v", br)
		}
	})

	t.Run("explicit file list", func(t *testing.T) {
		req, err := ParseCommand("internal/a.go internal/b.go --effort low", EffortMedium)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if req.TargetKind != TargetFiles || !slices.Equal(req.Files, []string{"internal/a.go", "internal/b.go"}) || req.Effort != EffortLow {
			t.Fatalf("unexpected files req: %+v", req)
		}
	})

	t.Run("multi-word target and double-dash literal", func(t *testing.T) {
		req, err := ParseCommand("auth middleware retry flow --effort high --comment", EffortLow)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if req.TargetKind != TargetCustom || req.Target != "auth middleware retry flow" || req.Effort != EffortHigh || !req.PostComment {
			t.Fatalf("unexpected multi-word req: %+v", req)
		}

		lit, err := ParseCommand(`--effort low -- "custom --flag target"`, EffortMedium)
		if err != nil {
			t.Fatalf("unexpected literal error: %v", err)
		}
		if lit.Target != "custom --flag target" || lit.Effort != EffortLow {
			t.Fatalf("unexpected literal req: %+v", lit)
		}
	})

	t.Run("error cases", func(t *testing.T) {
		for _, bad := range []struct {
			raw     string
			wantErr error
		}{
			{"--effort ultra", ErrInvalidEffort},
			{"--effort=extreme", ErrInvalidEffort},
			{"--effort", ErrInvalidEffort},
			{"--unknown-opt", ErrInvalidFlag},
			{"--comment=maybe", ErrInvalidFlag},
			{`"unclosed quote`, ErrUnclosedQuote},
		} {
			_, err := ParseCommand(bad.raw, EffortMedium)
			if !errors.Is(err, bad.wantErr) {
				t.Fatalf("ParseCommand(%q): err=%v want %v", bad.raw, err, bad.wantErr)
			}
		}
	})
}

func TestDynamicDelegateDiscoveryAndThreeTierPrompts(t *testing.T) {
	metas := []ToolMetaLite{
		{Name: "read", Kind: "view", Builtin: true},
		{Name: "custom_orchestrator", Kind: DelegateToolKind, Plugin: "plume.custom", Builtin: true},
		{Name: "custom_orchestrator", Kind: DelegateToolKind, Plugin: "plume.custom", Builtin: true},
		{Name: "secondary_runner", Kind: "Delegate", Plugin: "plume.other", Builtin: true},
		{Name: "", Kind: DelegateToolKind},
	}
	found := FindDelegateTools(metas)
	if !slices.Equal(found, []string{"custom_orchestrator", "secondary_runner"}) {
		t.Fatalf("FindDelegateTools mismatch: got %v", found)
	}
	primary, ok := PrimaryDelegateTool(metas)
	if !ok || primary != "custom_orchestrator" {
		t.Fatalf("PrimaryDelegateTool mismatch: primary=%q ok=%v", primary, ok)
	}

	reqLow, _ := ParseCommand("main..HEAD --effort low", EffortMedium)
	pLow := BuildReviewPrompt(PromptOptions{Request: reqLow, Tools: metas, ScratchDir: "/tmp/s1"})
	if !strings.Contains(pLow, "`custom_orchestrator`") || strings.Contains(pLow, "`task`") {
		t.Fatalf("low prompt must dynamically use custom_orchestrator without hardcoding task:\n%s", pLow)
	}
	if !strings.Contains(pLow, "Dispatch 1 `review` subagent") || !strings.Contains(pLow, "`"+QualifiedBriefToolName+"`") {
		t.Fatalf("low prompt missing expected fast-pass guidance:\n%s", pLow)
	}

	reqMed, _ := ParseCommand("--effort medium", EffortMedium)
	pMed := BuildReviewPrompt(PromptOptions{Request: reqMed, Tools: metas})
	for _, want := range []string{"Dispatch 3 parallel specialized `review` subagents", "consolidated `review` rebuttal", "CONFIRMED", "PLAUSIBLE", "Preserve the subagents' original findings verbatim", "修", "不修", "问人"} {
		if !strings.Contains(pMed, want) {
			t.Fatalf("medium prompt missing %q:\n%s", want, pMed)
		}
	}

	reqHigh, _ := ParseCommand("77 --comment", EffortMedium)
	if reqHigh.TargetKind != TargetPR || reqHigh.Effort != EffortHigh {
		t.Fatalf("pure numeric PR review without explicit --effort must classify as TargetPR and default to high, got %+v", reqHigh)
	}
	pHigh := BuildReviewPrompt(PromptOptions{Request: reqHigh, Tools: metas})
	for _, want := range []string{"Dispatch 4 parallel specialized `review` subagents", "independent `review` subagent", "adversarially challenge", "rebut", "CONFIRMED", "PLAUSIBLE", "Preserve the subagents' original findings verbatim", "Comment mode: enabled", "`77`", "修", "不修", "问人"} {
		if !strings.Contains(pHigh, want) {
			t.Fatalf("high PR prompt missing %q:\n%s", want, pHigh)
		}
	}
	if strings.Contains(pHigh, BriefToolName) {
		t.Fatalf("PR review prompt must NOT ask to call review_brief:\n%s", pHigh)
	}

	noDelegate := []ToolMetaLite{
		{Name: "read", Kind: "view", Builtin: true},
		{Name: QualifiedBriefToolName, Plugin: PluginID},
	}
	if _, ok := PrimaryDelegateTool(noDelegate); ok {
		t.Fatal("expected no delegate tool found")
	}
	for _, eff := range []Effort{EffortLow, EffortMedium, EffortHigh} {
		req := ReviewRequest{TargetKind: TargetLocal, Effort: eff}
		plan := PlanReview(PromptOptions{Request: req, Tools: noDelegate})
		if !plan.Blocked || plan.Reason != BlockReasonNoDelegate || !strings.Contains(plan.Notice, "设置 › 智能体") {
			t.Fatalf("missing delegate for %s must block with Settings › Agents notice, got %+v", eff, plan)
		}
	}

	subPlan := PlanReview(PromptOptions{Request: ReviewRequest{TargetKind: TargetLocal, Effort: EffortHigh}, Tools: metas, SessionRole: SessionRoleSubagent})
	if !subPlan.Blocked || subPlan.Reason != BlockReasonSubagentSession || !strings.Contains(subPlan.Notice, "主对话") {
		t.Fatalf("subagent session must block /review, got %+v", subPlan)
	}
	sidePlan := PlanReview(PromptOptions{Request: ReviewRequest{TargetKind: TargetLocal, Effort: EffortHigh}, Tools: noDelegate, SessionRole: SessionRoleSideChat})
	if sidePlan.Blocked || !strings.Contains(sidePlan.Prompt, "side-chat") || !strings.Contains(sidePlan.Prompt, "`low`") || !strings.Contains(sidePlan.Prompt, "report only") || strings.Contains(sidePlan.Prompt, BriefToolName) {
		t.Fatalf("side-chat /review must generate low-effort read-only main review prompt, got %+v", sidePlan)
	}
}

func TestParseBriefInputFlexibleFormatsAndRenderMarkdown(t *testing.T) {
	raw := json.RawMessage(`{
		"background": ["Eliminate refresh race", "Keep token cache bounded"],
		"decisions": ["Use per-provider singleflight"],
		"implementation": "Added tokenGroup deduplication",
		"files": "internal/auth/refresh.go, internal/auth/refresh_test.go\ninternal/auth/refresh.go",
		"outOfScope": "Database schema",
		"unverified": ["Multi-process lock contention"],
		"focus": "Goroutine leak on canceled context"
	}`)
	in, err := ParseBriefInput(raw)
	if err != nil {
		t.Fatalf("ParseBriefInput failed: %v", err)
	}
	if !strings.Contains(in.Background, "- Eliminate refresh race") || !strings.Contains(in.Decisions, "- Use per-provider singleflight") {
		t.Fatalf("expected flexible array fields joined as bullet lines, got %+v", in)
	}
	if !slices.Equal(in.Files, []string{"internal/auth/refresh.go", "internal/auth/refresh_test.go"}) {
		t.Fatalf("expected deduped file list, got %v", in.Files)
	}
	if in.OutOfScope != "Database schema" {
		t.Fatalf("expected camelCase outOfScope fallback, got %q", in.OutOfScope)
	}

	if _, err := ParseBriefInput(json.RawMessage(`{}`)); err == nil {
		t.Fatal("expected error for empty brief input")
	}

	utts := NormalizeUtterances([]string{"  ", "请检查锁顺序", "再确认一下超时取消"})
	if len(utts) != 2 {
		t.Fatalf("expected 2 normalized utterances, got %v", utts)
	}

	md := RenderIntentMarkdown(in, utts, &ApprovedPlanSummary{
		Title: "Auth Middleware Refactor Plan",
		File:  "plans/plan-auth.md",
	})
	for _, want := range []string{
		"# Review Brief",
		"Eliminate refresh race",
		"Use per-provider singleflight",
		"`internal/auth/refresh.go`",
		"Database schema",
		"Goroutine leak on canceled context",
		"1. 请检查锁顺序",
		"2. 再确认一下超时取消",
		"## Approved Plan Summary",
		"- Title: Auth Middleware Refactor Plan",
		"- File: `plans/plan-auth.md`",
	} {
		if !strings.Contains(md, want) {
			t.Fatalf("rendered markdown missing %q:\n%s", want, md)
		}
	}
}

func TestStartPaneItemIDAndSingleLineSanitization(t *testing.T) {
	if got := startPaneItemID("sess-1"); got != "review-intent-sess-1" {
		t.Fatalf("expected direct review-intent-<sid>, got %q", got)
	}
	complexID := startPaneItemID("Sess:ABC/" + strings.Repeat("x", 80))
	if !isValidUIID(complexID) {
		t.Fatalf("sanitized startPaneItemID must satisfy uischema ID rules: %q", complexID)
	}

	item := buildStartPaneItem("zh-Hans", "Sess:ABC", BriefDetails{
		Background: "第一行背景\n第二行补充\t细节",
		FileCount:  3,
	})
	if err := item.Validate(); err != nil {
		t.Fatalf("buildStartPaneItem produced invalid StartPaneItem: %v (%+v)", err, item)
	}
	if strings.ContainsAny(item.Subtitle, "\n\r\t") {
		t.Fatalf("StartPaneItem subtitle must be single-line: %q", item.Subtitle)
	}
}
