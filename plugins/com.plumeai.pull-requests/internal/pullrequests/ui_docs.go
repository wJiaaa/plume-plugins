// ui_docs.go 构造 environment_section、start_pane_item 声明式轻槽位文档与用户可见错误格式化辅助。
package pullrequests

import (
	"errors"
	"fmt"

	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	startPaneMaxSub  = 140
	actionOpenPRPage = "open_pull_requests"
	actionOpenEnvPR  = "open_pr_page"
)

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
	return localizeDomainError(locale, err)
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
		badge = formatEnvMultiPRBadge(txt, repoMatchedCount, checkText)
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
