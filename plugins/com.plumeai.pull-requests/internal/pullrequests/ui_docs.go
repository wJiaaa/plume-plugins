// ui_docs.go 构造双语界面文案以及 environment_section、start_pane_item 声明式轻槽位文档。
package pullrequests

import (
	"errors"
	"fmt"
	"strings"

	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	startPaneMaxSub  = 140
	actionOpenPRPage = "open_pull_requests"
	actionOpenEnvPR  = "open_pr_page"
)

type prTexts struct {
	english            bool
	envTitle           string
	startPaneTitle     string
	noAccountsHint     string
	noPRsHint          string
	openPageBtn        string
	actionReviewAgent  string
	actionApprove      string
	actionReqChanges   string
	actionComment      string
	actionMarkRead     string
	actionMarkUnread   string
	actionOpenBrowser  string
	checkPassed        string
	checkFailed        string
	checkPending       string
	checkNone          string
	badgeWaiting       string
	badgeAuthored      string
	badgeReviewed      string
	badgeCurrentRepo   string
	tokenUndecryptable string
	requestTimedOut    string
}

func textsForLocale(locale string) prTexts {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(locale)), "en") {
		return prTexts{
			english:            true,
			envTitle:           "Pull Requests",
			startPaneTitle:     "Pull Requests",
			noAccountsHint:     "No code hosting accounts connected yet. Add an account in Settings > Plugins > Pull Requests.",
			noPRsHint:          "No pull requests match the current filter.",
			openPageBtn:        "Open Pull Requests",
			actionReviewAgent:  "Review with Agent",
			actionApprove:      "Approve",
			actionReqChanges:   "Request Changes",
			actionComment:      "Add Comment",
			actionMarkRead:     "Mark as Read",
			actionMarkUnread:   "Mark as Unread",
			actionOpenBrowser:  "Open in Browser",
			checkPassed:        "Checks Passed",
			checkFailed:        "Checks Failed",
			checkPending:       "Checks Running",
			checkNone:          "No Checks",
			badgeWaiting:       "Review Requested",
			badgeAuthored:      "Authored",
			badgeReviewed:      "Reviewed",
			badgeCurrentRepo:   "Current Repo",
			tokenUndecryptable: "Saved personal access token cannot be decrypted (the master key may have changed). Re-enter it in Settings > Plugins > Pull Requests.",
			requestTimedOut:    "Request timed out. Check your network connection or try again.",
		}
	}
	return prTexts{
		english:            false,
		envTitle:           "拉取请求",
		startPaneTitle:     "拉取请求",
		noAccountsHint:     "尚未连接代码托管账号，请在「设置 › 插件 › 拉取请求」中添加账号。",
		noPRsHint:          "当前筛选条件下没有匹配的拉取请求。",
		openPageBtn:        "打开拉取请求",
		actionReviewAgent:  "交给 Agent 审查",
		actionApprove:      "批准",
		actionReqChanges:   "请求修改",
		actionComment:      "发表评论",
		actionMarkRead:     "标为已读",
		actionMarkUnread:   "标为未读",
		actionOpenBrowser:  "在浏览器打开",
		checkPassed:        "检查通过",
		checkFailed:        "检查失败",
		checkPending:       "检查进行中",
		checkNone:          "无检查",
		badgeWaiting:       "等你审查",
		badgeAuthored:      "由我创建",
		badgeReviewed:      "已审查",
		badgeCurrentRepo:   "当前仓库",
		tokenUndecryptable: "已保存的个人访问令牌无法解密（可能因主密钥变更），请在「设置 › 插件 › 拉取请求」中编辑账号重新填写",
		requestTimedOut:    "请求超时，请检查网络连接或稍后重试",
	}
}

func formatSnapshotAccountError(err error, secrets ...string) string {
	if err == nil || isCanceledError(err) {
		return ""
	}
	if errors.Is(err, ErrTokenUndecryptable) {
		return ErrTokenUndecryptable.Error()
	}
	if errors.Is(err, ErrRequestTimeout) || isDeadlineError(err) {
		return ErrRequestTimeout.Error()
	}
	return RedactText(err.Error(), secrets...)
}

func formatUserFacingError(locale string, err error) string {
	if err == nil {
		return ""
	}
	txt := textsForLocale(locale)
	if errors.Is(err, ErrTokenUndecryptable) {
		return txt.tokenUndecryptable
	}
	if errors.Is(err, ErrRequestTimeout) || isDeadlineError(err) {
		return txt.requestTimedOut
	}
	return RedactText(err.Error())
}

func buildEnvSectionDocument(locale string, matched *PRSummary, repoMatchedCount int) uischema.Document {
	txt := textsForLocale(locale)
	if matched == nil {
		return uischema.Document{
			SchemaVersion: uischema.SchemaVersion,
			Slot:          uischema.SlotEnvSection,
			ID:            envSlotID,
			Title:         txt.envTitle,
			Priority:      envSlotOrder,
			Position:      uischema.EnvPositionAfterTools,
			Icon:          prIconName,
			Disabled:      true,
		}
	}
	checkText, checkTone := checkLabelAndTone(txt, matched.Checks)
	rowTitle := sanitizeUILine(fmt.Sprintf("#%d %s", matched.Number, RedactText(matched.Title)), uischema.MaxLabelRunes)
	badge := checkText
	if repoMatchedCount > 1 {
		if txt.english {
			badge = fmt.Sprintf("%d PRs · %s", repoMatchedCount, checkText)
		} else {
			badge = fmt.Sprintf("%d 个 PR · %s", repoMatchedCount, checkText)
		}
	}
	return uischema.Document{
		SchemaVersion: uischema.SchemaVersion,
		Slot:          uischema.SlotEnvSection,
		ID:            envSlotID,
		Title:         txt.envTitle,
		Priority:      envSlotOrder,
		Position:      uischema.EnvPositionAfterTools,
		Badge:         sanitizeUILine(badge, uischema.MaxLabelRunes),
		Icon:          prIconName,
		Nodes: []uischema.Node{
			{
				Kind:  uischema.NodeRow,
				Gap:   8,
				Align: "center",
				Wrap:  true,
				Children: []uischema.Node{
					{Kind: uischema.NodeText, Text: rowTitle},
					{Kind: uischema.NodeBadge, Text: checkText, Tone: checkTone},
					{
						Kind:            uischema.NodeButton,
						ID:              actionOpenEnvPR,
						Label:           txt.openPageBtn,
						Style:           uischema.StyleGhost,
						RequiresGesture: true,
					},
				},
			},
		},
	}
}

func buildStartPaneItem(locale string, items []PRSummary, unreadCount int, repoHead RepoHeadInfo) (uischema.StartPaneItem, bool) {
	if len(items) == 0 {
		return uischema.StartPaneItem{}, false
	}
	txt := textsForLocale(locale)
	waitingCount := 0
	var featured *PRSummary
	var maxUpdated int64
	for i := range items {
		pr := &items[i]
		if pr.HasGroup(GroupWaitingReview) {
			waitingCount++
		}
		if ts := pr.UpdatedAt.UTC().Unix(); ts > maxUpdated {
			maxUpdated = ts
		}
		if featured == nil {
			featured = pr
			continue
		}
		curRepoMatch := repoHead.OriginURL != "" && MatchRemoteToPR(repoHead.OriginURL, pr.BaseURL, pr.RepoFullName)
		featRepoMatch := repoHead.OriginURL != "" && MatchRemoteToPR(repoHead.OriginURL, featured.BaseURL, featured.RepoFullName)
		if curRepoMatch && !featRepoMatch {
			featured = pr
		} else if curRepoMatch == featRepoMatch && pr.HasGroup(GroupWaitingReview) && !featured.HasGroup(GroupWaitingReview) {
			featured = pr
		}
	}

	badge := formatStartPaneBadge(txt, waitingCount, unreadCount, len(items))
	tone := uischema.ToneInfo
	if waitingCount > 0 || unreadCount > 0 {
		tone = uischema.ToneWarning
	}
	subtitle := sanitizeUILine(
		fmt.Sprintf("%s #%d %s", RedactText(featured.RepoFullName), featured.Number, RedactText(featured.Title)),
		startPaneMaxSub,
	)
	if maxUpdated < 0 {
		maxUpdated = 0
	}
	return uischema.StartPaneItem{
		ID:           startPaneSlotID,
		Kind:         startPaneKindPR,
		Title:        txt.startPaneTitle,
		Subtitle:     subtitle,
		Badge:        badge,
		Icon:         prIconName,
		Tone:         tone,
		TargetSlotID: RailPageID,
		ActionID:     actionOpenPRPage,
		Order:        startPaneSlotOrder,
		UpdatedAt:    maxUpdated,
	}, true
}

func formatStartPaneBadge(txt prTexts, waiting, unread, total int) string {
	if txt.english {
		if waiting > 0 {
			return fmt.Sprintf("%d to review", waiting)
		}
		if unread > 0 {
			return fmt.Sprintf("%d unread", unread)
		}
		return fmt.Sprintf("%d open", total)
	}
	if waiting > 0 {
		return fmt.Sprintf("%d 待审查", waiting)
	}
	if unread > 0 {
		return fmt.Sprintf("%d 未读", unread)
	}
	return fmt.Sprintf("%d 个 PR", total)
}

func checkLabelAndTone(txt prTexts, st CheckState) (string, uischema.Tone) {
	switch st {
	case CheckSuccess:
		return txt.checkPassed, uischema.ToneSuccess
	case CheckFailure:
		return txt.checkFailed, uischema.ToneDanger
	case CheckPending:
		return txt.checkPending, uischema.ToneWarning
	default:
		return txt.checkNone, uischema.ToneNeutral
	}
}

func sanitizeUILine(raw string, maxRunes int) string {
	clean := stripControlChars(raw, false)
	if clean == "" {
		return ""
	}
	cut, _ := TruncateUTF8Runes(clean, maxRunes)
	return cut
}
