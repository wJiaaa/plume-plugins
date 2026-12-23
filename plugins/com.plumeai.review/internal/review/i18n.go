// i18n.go 集中管理 com.plumeai.review 后端全部简体中文与英文界面词条、命令描述与阻断提示。
package review

import (
	"fmt"
	"strings"
)

const (
	manifestDisplayNameZH = "代码审阅"
	manifestDescriptionZH = "通过 /review 编排多路审阅子智能体检查本地改动、PR 与指定文件，沉淀审阅简报并汇总决策。"
	manifestCommandDescZH = "标准 — 审阅本地改动、PR、分支或指定文件（审阅/审查/评审/pr/diff/audit）"
	manifestBriefTitleZH  = "审阅简报"
	manifestBriefTitleEN  = "Review Brief"
	manifestBriefVerbZH   = "写入审阅简报"
	manifestBriefVerbEN   = "Write review brief"
	manifestPluginTitleEN = "Code Review"
	manifestDescEN        = "Orchestrate multi-pass review subagents via /review for local diffs, PRs, and files, saving a shared review brief."

	// 阻断提示默认中文回退（英文界面通过 textsForLocale 覆写）。
	defaultNoDelegateNoticeZH      = "当前会话未启用子智能体派发工具，无法发起代码审阅。请前往「设置 › 智能体」开启子智能体后再重试。"
	defaultSubagentSessionNoticeZH = "子智能体会话不支持用 /review 审阅自身改动，请回到主对话后再发起审阅。"

	// Prompt 中面向审阅结论处置的中英对照标签。
	promptDispositionVerdict = "**fix** (修), **won't fix** (不修), or **ask user** (问人)"
)

type reviewTexts struct {
	pluginName              string
	slashDesc               string
	effortLabel             string
	effortLow               string
	effortMedium            string
	effortHigh              string
	effortLowDesc           string
	effortMediumDesc        string
	effortHighDesc          string
	usageLabel              string
	usageHint               string
	briefTitle              string
	briefReady              string
	briefFailed             string
	briefTopLevelOnly       string
	briefInvalidArgs        string
	invalidArgsPrefix       string
	delegateRequiredNotice  string
	subagentSessionRejected string
	english                 bool
}

func textsForLocale(locale string) reviewTexts {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(locale)), "en") {
		return reviewTexts{
			pluginName:              manifestPluginTitleEN,
			slashDesc:               "Review local changes, PRs, refs, or specific files",
			effortLabel:             "Default Review Effort",
			effortLow:               "Low",
			effortMedium:            "Medium",
			effortHigh:              "High",
			effortLowDesc:           "Single fast pass focusing on clear bugs, broken invariants, and regressions.",
			effortMediumDesc:        "3 parallel review passes with consolidated rebuttal while preserving original findings (default).",
			effortHighDesc:          "4 specialized parallel passes with per-finding adversarial rebuttal covering concurrency, security, and architecture.",
			usageLabel:              "Slash Command",
			usageHint:               "/review [target] [--effort low|medium|high] [--comment]",
			briefTitle:              manifestBriefTitleEN,
			briefReady:              "Ready",
			briefFailed:             "Failed",
			briefTopLevelOnly:       "Only top-level sessions can write a review brief",
			briefInvalidArgs:        "Invalid review_brief arguments",
			invalidArgsPrefix:       "Invalid /review arguments: ",
			delegateRequiredNotice:  "Subagents are disabled. Enable subagents in Settings › Agents before running /review.",
			subagentSessionRejected: "Cannot run /review inside a subagent session to review its own changes. Return to the main conversation first.",
			english:                 true,
		}
	}
	return reviewTexts{
		pluginName:              manifestDisplayNameZH,
		slashDesc:               "审阅本地改动、PR、分支或指定文件",
		effortLabel:             "默认审阅力度",
		effortLow:               "轻量",
		effortMedium:            "标准",
		effortHigh:              "深度",
		effortLowDesc:           "单路快速扫描，聚焦明显缺陷、边界错误与回归风险。",
		effortMediumDesc:        "3 路并行审阅并做合并校验驳斥，保留原始发现并明确处置（默认）。",
		effortHighDesc:          "全面多路审阅（4 路专项并行加逐条独立对抗驳斥），深挖并发、生命周期、安全边界与架构测试缺口。",
		usageLabel:              "斜杠命令",
		usageHint:               "/review [目标] [--effort low|medium|high] [--comment]",
		briefTitle:              manifestBriefTitleZH,
		briefReady:              "已就绪",
		briefFailed:             "写入失败",
		briefTopLevelOnly:       "仅顶层会话可写入审阅简报",
		briefInvalidArgs:        "review_brief 参数无效",
		invalidArgsPrefix:       "/review 参数无效：",
		delegateRequiredNotice:  "当前未启用子智能体，请前往「设置 › 智能体」开启子智能体后再运行 /review。",
		subagentSessionRejected: "子智能体会话不支持审阅自身改动，请回到主对话后执行 /review。",
		english:                 false,
	}
}

func effortLabelForLocale(txt reviewTexts, eff Effort) string {
	switch NormalizeEffort(string(eff)) {
	case EffortLow:
		return txt.effortLow
	case EffortHigh:
		return txt.effortHigh
	default:
		return txt.effortMedium
	}
}

func effortDescForLocale(txt reviewTexts, eff Effort) string {
	switch NormalizeEffort(string(eff)) {
	case EffortLow:
		return txt.effortLowDesc
	case EffortHigh:
		return txt.effortHighDesc
	default:
		return txt.effortMediumDesc
	}
}

func formatCommandDesc(txt reviewTexts, effLabel string) string {
	if txt.english {
		return fmt.Sprintf("%s — %s (review/pr/diff/audit/审阅/审查/评审)", effLabel, txt.slashDesc)
	}
	return fmt.Sprintf("%s — %s（审阅/审查/评审/pr/diff/audit）", effLabel, txt.slashDesc)
}

func fileCountLabel(txt reviewTexts, n int) string {
	if txt.english {
		if n == 1 {
			return "1 file"
		}
		return fmt.Sprintf("%d files", n)
	}
	return fmt.Sprintf("%d 个文件", n)
}

func briefSummaryText(txt reviewTexts, fileCount int) string {
	if txt.english {
		if fileCount <= 0 {
			return "Review brief written"
		}
		return fmt.Sprintf("Review brief written (%s)", fileCountLabel(txt, fileCount))
	}
	if fileCount <= 0 {
		return "审阅简报已写入"
	}
	return fmt.Sprintf("审阅简报已写入 (%d 个文件)", fileCount)
}
