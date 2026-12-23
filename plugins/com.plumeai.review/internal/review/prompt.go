// prompt.go 负责按 ToolMetaLite.Kind=="delegate" 动态发现派发工具、区分会话类型（主会话/侧边聊天/子智能体）并生成审阅编排提示词。
package review

import (
	"fmt"
	"path/filepath"
	"strings"
)

const (
	// BlockReasonNoDelegate 表示主会话未启用可用的 delegate 子智能体工具。
	BlockReasonNoDelegate = "no_delegate"
	// BlockReasonSubagentSession 表示禁止在子智能体会话内执行 /review 审阅自身改动。
	BlockReasonSubagentSession = "subagent_session"
)

// PromptOptions 是生成审阅编排提示词的输入参数。
type PromptOptions struct {
	Request       ReviewRequest
	Tools         []ToolMetaLite
	ScratchDir    string
	SessionRole   SessionRole
	BriefToolName string
}

// ReviewPlan 描述一次 /review 编排的结果：可投递提示词或明确拒绝/引导用户的阻断信息。
type ReviewPlan struct {
	Prompt  string
	Blocked bool
	Reason  string
	Notice  string
}

// FindDelegateTools 从当前会话可用的工具元数据中动态发现全部 Kind=="delegate" 的子智能体派发工具名称。
// 按输入顺序去重返回，严禁硬编码具体工具名或插件名。
func FindDelegateTools(metas []ToolMetaLite) []string {
	if len(metas) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, 2)
	var out []string
	for _, m := range metas {
		if !strings.EqualFold(strings.TrimSpace(m.Kind), DelegateToolKind) {
			continue
		}
		name := strings.TrimSpace(m.Name)
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	return out
}

// PrimaryDelegateTool 返回当前会话可用的首个 delegate 工具名；若未启用子智能体派发则返回 false。
func PrimaryDelegateTool(metas []ToolMetaLite) (string, bool) {
	names := FindDelegateTools(metas)
	if len(names) == 0 {
		return "", false
	}
	return names[0], true
}

// PlanReview 按会话类型、目标类型、审阅力度及动态发现的 delegate 工具生成编排计划或阻断提示。
func PlanReview(opts PromptOptions) ReviewPlan {
	role := opts.SessionRole
	if role == "" {
		role = SessionRoleMain
	}
	if role == SessionRoleSubagent {
		return ReviewPlan{
			Blocked: true,
			Reason:  BlockReasonSubagentSession,
			Notice:  defaultSubagentSessionNoticeZH,
		}
	}
	if role == SessionRoleSideChat {
		return ReviewPlan{
			Prompt: buildSideChatReviewPrompt(opts.Request),
		}
	}

	delegates := FindDelegateTools(opts.Tools)
	if len(delegates) == 0 {
		return ReviewPlan{
			Blocked: true,
			Reason:  BlockReasonNoDelegate,
			Notice:  defaultNoDelegateNoticeZH,
		}
	}
	return ReviewPlan{
		Prompt: buildMainDelegatedPrompt(opts, delegates),
	}
}

// BuildReviewPrompt 按审阅目标、三档力度、会话类型及动态发现的 delegate 工具生成结构化审阅编排提示词；
// 当命中阻断规则（如无 delegate 工具或在子智能体会话内）时返回明确的引导/拒绝提示文本。
func BuildReviewPrompt(opts PromptOptions) string {
	plan := PlanReview(opts)
	if plan.Blocked {
		return plan.Notice
	}
	return plan.Prompt
}

func buildSideChatReviewPrompt(req ReviewRequest) string {
	var b strings.Builder
	b.WriteString("Perform a concise read-only code review of the main conversation's changes from this side-chat session.\n\n")
	b.WriteString("## Review Parameters\n")
	b.WriteString("- Session Mode: side-chat (reviewing main conversation changes directly)\n")
	b.WriteString("- Scope: " + describeTarget(req) + "\n")
	b.WriteString("- Effort: `low` (single self-read pass)\n")
	b.WriteString("- Remediation: **report only — do NOT modify or fix files**.\n\n")
	b.WriteString("## Instructions\n")
	b.WriteString("1. Read the main conversation context (via `read_main_chat` if needed) and inspect the diff/changed files directly in a single focused `low`-effort pass.\n")
	b.WriteString("2. Focus on clear bugs, broken invariants, edge cases, and regressions with exact `file:line` references.\n")
	b.WriteString("3. Present a concise report ranked by severity (`Critical` / `High` / `Medium` / `Low`) and stop without editing any files.\n")
	return b.String()
}

func buildMainDelegatedPrompt(opts PromptOptions, delegates []string) string {
	req := opts.Request
	eff := NormalizeEffort(string(req.Effort))
	if req.TargetKind == TargetPR && !req.EffortExplicit {
		eff = EffortHigh
	}
	isPR := req.TargetKind == TargetPR

	briefTool := strings.TrimSpace(opts.BriefToolName)
	if briefTool == "" {
		briefTool = QualifiedBriefToolName
	}

	intentHint := "`<scratchDir>/review/intent.md`"
	if sd := strings.TrimSpace(opts.ScratchDir); sd != "" {
		intentHint = fmt.Sprintf("`%s`", filepath.ToSlash(filepath.Join(sd, IntentRelPath)))
	}

	var b strings.Builder
	b.WriteString("Perform a structured code review.\n\n")
	b.WriteString("## Review Parameters\n")
	b.WriteString("- Scope: " + describeTarget(req) + "\n")
	b.WriteString("- Effort: `" + string(eff) + "`\n")
	if req.PostComment {
		b.WriteString("- Comment mode: enabled (`--comment`) — format verified findings as review-ready inline/summary comments (file, line range, severity, rationale, concrete fix) and ask for confirmation before posting externally.\n")
	}

	b.WriteString("\n## Phase 1: Establish Context\n")
	b.WriteString("1. Inspect the diff, changed files, surrounding callers, and relevant tests for the scope above.\n")
	if !isPR {
		b.WriteString(fmt.Sprintf("2. Call `%s` before deep review to persist the review context to %s (covering `background`, `decisions`, `implementation`, `files`, `out_of_scope`, `unverified`, and `focus`). User utterances and any approved plan in this session are appended automatically.\n", briefTool, intentHint))
	}

	primary := delegates[0]
	b.WriteString(fmt.Sprintf("\n## Phase 2: Execute Review (Delegated via `%s`", primary))
	if len(delegates) > 1 {
		b.WriteString(" / available: `" + strings.Join(delegates, "`, `") + "`")
	}
	b.WriteString(")\n")
	b.WriteString(buildDelegatedGuidance(eff, primary, intentHint, isPR))

	b.WriteString("\n## Phase 3: Synthesize, Decide & Remediate\n")
	if eff == EffortMedium || eff == EffortHigh {
		b.WriteString("- Preserve the subagents' original findings verbatim (do not rewrite away their evidence), label every kept finding as `CONFIRMED` or `PLAUSIBLE` based on the rebuttal pass, and state an explicit disposition for each: " + promptDispositionVerdict + ".\n")
	} else {
		b.WriteString("- Deduplicate findings, discard unverified claims or style nitpicks, and rank confirmed issues by severity (`Critical` / `High` / `Medium` / `Low`) with exact `file:line` references.\n")
	}
	b.WriteString("- Summarize key architectural trade-offs and any remaining `unverified` verification gaps.\n")
	if req.PostComment {
		b.WriteString("- Produce ready-to-post review comments for each confirmed finding, and clearly separate optional suggestions from blocking defects.\n")
	} else {
		b.WriteString("- Fix confirmed defects directly when the resolution is clear and within scope, re-run targeted verification, or present concise options where product/design decisions are required.\n")
	}
	return b.String()
}

func describeTarget(req ReviewRequest) string {
	switch req.TargetKind {
	case TargetPR:
		return fmt.Sprintf("Pull Request `%s` (inspect PR metadata, commits, and full diff)", req.Target)
	case TargetRef:
		return fmt.Sprintf("Git ref / range `%s` (inspect commits and diff against base)", req.Target)
	case TargetFiles:
		quoted := make([]string, len(req.Files))
		for i, f := range req.Files {
			quoted[i] = "`" + f + "`"
		}
		return fmt.Sprintf("Specified files: %s (inspect these files, callers, and tests)", strings.Join(quoted, ", "))
	case TargetCustom:
		return fmt.Sprintf("Targeted focus: %s (identify matching changes and related code)", req.Target)
	default:
		return "Local uncommitted changes (staged, unstaged, and untracked files in working tree)"
	}
}

func buildDelegatedGuidance(eff Effort, delegateTool, intentHint string, isPR bool) string {
	briefClause := fmt.Sprintf(" (each reading %s first)", intentHint)
	briefSingle := fmt.Sprintf(", instructing it to read %s first and", intentHint)
	if isPR {
		briefClause = " (anchored directly on the PR metadata, commits, and diff)"
		briefSingle = " to"
	}
	switch eff {
	case EffortLow:
		return fmt.Sprintf(
			"- Dispatch 1 `review` subagent using `%s`%s run a fast, high-signal pass focused on clear bugs, broken invariants, and regressions.\n"+
				"- Skip cross-rebuttal passes; verify any reported issue directly in code before reporting or fixing.\n",
			delegateTool, briefSingle,
		)
	case EffortHigh:
		return fmt.Sprintf(
			"- Dispatch 4 parallel specialized `review` subagents using `%s`%s: (1) correctness, edge cases & regressions; (2) concurrency, state lifecycle & error handling; (3) security boundaries, path/input validation & contracts; (4) architecture coupling, performance & test coverage.\n"+
				"- After initial findings return, for **each** candidate finding dispatch an independent `review` subagent via `%s` to adversarially challenge and attempt to rebut it against actual source code, callers, and targeted checks; classify surviving findings as `CONFIRMED` or `PLAUSIBLE` and keep the subagents' original findings verbatim in the report with a clear disposition (fix / won't fix / ask user).\n",
			delegateTool, briefClause, delegateTool,
		)
	default:
		return fmt.Sprintf(
			"- Dispatch 3 parallel specialized `review` subagents using `%s`%s: (1) functional correctness, edge cases & regressions; (2) concurrency, lifecycle & error handling; (3) architecture boundaries, contracts & test coverage.\n"+
				"- After initial findings return, dispatch a consolidated `review` rebuttal subagent via `%s` to challenge candidate findings against source code and callers, filter out false positives, classify surviving findings as `CONFIRMED` or `PLAUSIBLE`, and preserve the subagents' original findings verbatim with a clear disposition (fix / won't fix / ask user).\n",
			delegateTool, briefClause, delegateTool,
		)
	}
}
