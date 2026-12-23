// rpc_dto.go 提供私有 pr.* DTO 映射、read_pull_request 输出渲染、Agent 审查提示词与安全编码边界辅助。
package pullrequests

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	inlinePatchMaxFiles    = 12
	inlinePatchMaxSingle   = 8 * 1024
	inlinePatchTotalBudget = 48 * 1024
	maxOpaquePRItemIDLen   = 128
)

// MakePRItemID 将 (accountID, repo, number) 编码为稳定且有界（<= 128 字节、无控制字符）的条目 ID。
func MakePRItemID(accountID, repo string, number int) string {
	raw := fmt.Sprintf("%s::%s#%d", strings.TrimSpace(accountID), strings.ToLower(strings.TrimSpace(repo)), number)
	clean := stripControlChars(raw, false)
	if len(clean) > 0 && len(clean) <= maxOpaquePRItemIDLen {
		return clean
	}
	sum := sha256.Sum256([]byte(raw))
	suffix := "-" + hex.EncodeToString(sum[:6])
	prefix, _ := TruncateUTF8Bytes(clean, maxOpaquePRItemIDLen-len(suffix))
	if prefix == "" {
		prefix = "pr"
	}
	return prefix + suffix
}

func parseCanonicalPRItemID(id string) (accountID, repo string, number int, ok bool) {
	sep := strings.Index(id, "::")
	hash := strings.LastIndexByte(id, '#')
	if sep <= 0 || hash <= sep+2 || hash >= len(id)-1 {
		return "", "", 0, false
	}
	num, err := strconv.Atoi(id[hash+1:])
	if err != nil || num <= 0 {
		return "", "", 0, false
	}
	return id[:sep], id[sep+2 : hash], num, true
}

func detailVersionTag(pr PRSummary) string {
	sha := strings.TrimSpace(pr.HeadSHA)
	if len(sha) > 16 {
		sha = sha[:16]
	}
	if sha != "" {
		return stripControlChars("sha-"+sha, false)
	}
	if !pr.UpdatedAt.IsZero() {
		return fmt.Sprintf("ts-%d", pr.UpdatedAt.UTC().Unix())
	}
	return "v1"
}

func makePatchRef(idx int, filePath string) string {
	sum := sha256.Sum256([]byte(filePath))
	return fmt.Sprintf("f-%d-%s", idx, hex.EncodeToString(sum[:4]))
}

func stripControlChars(s string, allowMultiline bool) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			continue
		}
		if r < 0x20 {
			if allowMultiline && (r == '\n' || r == '\r' || r == '\t') {
				b.WriteRune(r)
			} else if !allowMultiline && (r == '\n' || r == '\r' || r == '\t') {
				b.WriteByte(' ')
			}
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func formatReadPRToolOutput(det PRDetail, opts PRDetailOptions) string {
	var body strings.Builder
	fmt.Fprintf(
		&body,
		"仓库：%s\n编号：#%d\n平台：%s\n标题：%s\n状态：%s (Draft=%v)\n作者：@%s\n分支：%s -> %s\n链接：%s\n检查：%s\n",
		RedactText(det.Summary.RepoFullName), det.Summary.Number, det.Summary.Platform,
		RedactText(det.Summary.Title), det.Summary.State, det.Summary.Draft,
		RedactText(det.Summary.Author), RedactText(det.Summary.HeadBranch), RedactText(det.Summary.BaseBranch),
		RedactText(det.Summary.WebURL), det.Summary.Checks,
	)
	if desc := strings.TrimSpace(det.Body); desc != "" {
		body.WriteString("\n--- 描述 ---\n")
		body.WriteString(RedactText(desc))
		body.WriteString("\n")
	}
	if len(det.Checks) > 0 {
		body.WriteString("\n--- 状态检查 ---\n")
		for _, c := range det.Checks {
			fmt.Fprintf(&body, "- %s: %s (%s)\n", RedactText(c.Name), RedactText(c.Status), RedactText(string(c.Conclusion)))
		}
	}
	if opts.IncludeComments && len(det.Comments) > 0 {
		body.WriteString("\n--- 评论与活动 ---\n")
		for _, cm := range det.Comments {
			fmt.Fprintf(&body, "[@%s]: %s\n", RedactText(cm.Author), RedactText(strings.TrimSpace(cm.Body)))
		}
	}
	if opts.IncludeDiff && len(det.Diff.Files) > 0 {
		fmt.Fprintf(&body, "\n--- 代码 Diff（共 %d 文件，已展示 %d 文件）---\n", det.Diff.TotalFiles, len(det.Diff.Files))
		for _, f := range det.Diff.Files {
			fmt.Fprintf(&body, "\n### %s [%c] (+%d/-%d)\n", RedactText(f.Path), f.Status, f.Added, f.Removed)
			if f.Binary {
				body.WriteString("(binary file)\n")
				continue
			}
			if f.Patch != "" {
				body.WriteString(RedactText(f.Patch))
				body.WriteString("\n")
			}
			if f.TruncatedLines {
				body.WriteString("[该文件 Diff 超过 4000 行上限已截断]\n")
			}
		}
	}
	return WrapUntrustedPRData(body.String(), maxToolOutputRunes, maxToolOutputBytes)
}

func buildAgentHandoffPrompt(pr PRSummary, askMode bool, userNote string) string {
	var untrustedBody strings.Builder
	fmt.Fprintf(
		&untrustedBody,
		"repo: %s\nnumber: #%d\nplatform: %s\ntitle: %s\nauthor: @%s\nbranches: %s -> %s\nurl: %s\n",
		RedactText(pr.RepoFullName), pr.Number, pr.Platform,
		RedactText(pr.Title), RedactText(pr.Author),
		RedactText(pr.HeadBranch), RedactText(pr.BaseBranch),
		RedactText(pr.WebURL),
	)
	fenced := WrapUntrustedPRData(untrustedBody.String(), 4000, 16*1024)

	var out strings.Builder
	if askMode {
		fmt.Fprintf(
			&out,
			"请结合只读工具 `read_pull_request`（参数：`account_id=%q, repo=%q, number=%d`）帮我理解该拉取请求（严禁合并、推送或修改本地仓库）。\n\n",
			pr.AccountID, RedactText(pr.RepoFullName), pr.Number,
		)
	} else {
		fmt.Fprintf(
			&out,
			"请调用只读工具 `read_pull_request`（参数：`account_id=%q, repo=%q, number=%d, include_diff=true, include_comments=true`）对该拉取请求做全面代码审查，按严重程度给出可执行建议（仅只读审查，严禁合并、推送或修改本地仓库）。\n\n",
			pr.AccountID, RedactText(pr.RepoFullName), pr.Number,
		)
	}
	out.WriteString(fenced)
	if note := strings.TrimSpace(RedactText(userNote)); note != "" {
		out.WriteString("\n\n补充关注点：\n")
		out.WriteString(note)
	}
	return sanitizeViewMultiline(out.String(), maxPRTextBytes)
}

func (s *pluginServer) toPRItem(txt prTexts, pr PRSummary, sameRepo bool) PRItem {
	title := sanitizeUILine(RedactText(pr.Title), maxPRTitleRunes)
	if title == "" {
		title = fmt.Sprintf("#%d", pr.Number)
	}
	subtitle := sanitizeUILine(
		RedactText(fmt.Sprintf("%s #%d · %s", pr.RepoFullName, pr.Number, MetaFor(pr.Platform).DisplayName)),
		maxPRShortTextRunes,
	)

	badges := make([]PRBadge, 0, 5)
	if sameRepo {
		badges = append(badges, PRBadge{Text: txt.badgeCurrentRepo, Tone: "info"})
	}
	if pr.HasGroup(GroupWaitingReview) {
		badges = append(badges, PRBadge{Text: txt.badgeWaiting, Tone: "warning"})
	}
	if pr.HasGroup(GroupAuthored) {
		badges = append(badges, PRBadge{Text: txt.badgeAuthored, Tone: "info"})
	}
	if pr.HasGroup(GroupReviewed) {
		badges = append(badges, PRBadge{Text: txt.badgeReviewed, Tone: "neutral"})
	}
	if pr.Checks != "" && pr.Checks != CheckNone {
		lbl, tone := checkLabelAndTone(txt, pr.Checks)
		badges = append(badges, PRBadge{Text: lbl, Tone: string(tone)})
	}

	groupStrs := make([]string, 0, len(pr.Groups))
	for _, g := range pr.Groups {
		groupStrs = append(groupStrs, string(g))
	}
	meta := map[string]string{
		"platform":     string(pr.Platform),
		"accountId":    sanitizeUILine(pr.AccountID, 64),
		"checks":       string(pr.Checks),
		"commentCount": strconv.Itoa(max(0, pr.CommentCount)),
	}
	if acctLabel := s.resolveAccountLabel(pr.AccountID, pr.AccountLabel); acctLabel != "" {
		meta["accountLabel"] = sanitizeUILine(RedactText(acctLabel), 128)
	}
	if rs := sanitizeUILine(pr.ReviewState, 64); rs != "" {
		meta["reviewState"] = rs
	}
	if mg := sanitizeUILine(pr.Mergeable, 64); mg != "" {
		meta["mergeable"] = mg
	}
	if !pr.CreatedAt.IsZero() && pr.CreatedAt.UTC().Unix() > 0 {
		meta["createdAtUnix"] = strconv.FormatInt(pr.CreatedAt.UTC().Unix(), 10)
	}
	if sha := sanitizeUILine(pr.HeadSHA, 64); sha != "" {
		meta["headSha"] = sha
	}
	if len(groupStrs) > 0 {
		meta["groups"] = strings.Join(groupStrs, ",")
	}
	if sameRepo {
		meta["currentRepo"] = "true"
	}

	var updatedUnix int64
	if !pr.UpdatedAt.IsZero() && pr.UpdatedAt.UTC().Unix() > 0 {
		updatedUnix = pr.UpdatedAt.UTC().Unix()
	}

	return PRItem{
		ID:            MakePRItemID(pr.AccountID, pr.RepoFullName, pr.Number),
		Title:         title,
		Subtitle:      subtitle,
		Repo:          sanitizeUILine(RedactText(pr.RepoFullName), maxPRShortTextRunes),
		Number:        max(0, pr.Number),
		State:         sanitizeUILine(pr.State, 32),
		Author:        sanitizeUILine(RedactText(pr.Author), 128),
		AvatarURL:     safeViewURL(pr.AuthorAvatar),
		BranchHead:    sanitizeUILine(RedactText(pr.HeadBranch), maxPRShortTextRunes),
		BranchBase:    sanitizeUILine(RedactText(pr.BaseBranch), maxPRShortTextRunes),
		Draft:         pr.Draft,
		Unread:        s.service.Store().IsUnread(pr),
		UpdatedAtUnix: updatedUnix,
		Added:         max(0, pr.Additions),
		Removed:       max(0, pr.Deletions),
		ChangedFiles:  max(0, pr.ChangedFiles),
		Badges:        badges,
		URL:           safeViewURL(pr.WebURL),
		Untrusted:     true,
		Meta:          meta,
	}
}

func buildPRFiles(files []DiffFile, version string) []PRFile {
	allowInline := len(files) <= inlinePatchMaxFiles
	inlineUsed := 0
	out := make([]PRFile, 0, min(len(files), maxPRFiles))
	for i, f := range files {
		if len(out) >= maxPRFiles {
			break
		}
		cleanPath := sanitizeViewFilePath(f.Path)
		if cleanPath == "" {
			continue
		}
		oldPath := sanitizeViewFilePath(f.OldPath)
		if oldPath == cleanPath {
			oldPath = ""
		}

		inline := ""
		if allowInline && !f.Binary && f.Patch != "" {
			cleaned := sanitizeViewMultiline(RedactText(f.Patch), inlinePatchMaxSingle)
			if len(cleaned) <= inlinePatchMaxSingle && inlineUsed+len(cleaned) <= inlinePatchTotalBudget {
				inline = cleaned
				inlineUsed += len(cleaned)
			}
		}
		out = append(out, PRFile{
			Path:        cleanPath,
			OldPath:     oldPath,
			Status:      statusWordFromByte(f.Status),
			Added:       max(0, f.Added),
			Removed:     max(0, f.Removed),
			Binary:      f.Binary,
			TooLarge:    f.TruncatedLines,
			PatchRef:    makePatchRef(i, cleanPath),
			Version:     version,
			InlinePatch: inline,
		})
	}
	return out
}

func (s *pluginServer) resolveAccountLabel(accountID, explicit string) string {
	if lbl := strings.TrimSpace(explicit); lbl != "" {
		return lbl
	}
	if s != nil && s.service != nil && s.service.Store() != nil {
		if acct, ok := s.service.Store().Get(accountID); ok {
			return strings.TrimSpace(acct.DisplayTitle())
		}
	}
	return ""
}

func canonicalCommentID(c PRComment, idx int) string {
	cid := sanitizeUILine(c.ID, 128)
	if cid == "" {
		return fmt.Sprintf("cmt-%d", idx+1)
	}
	return cid
}

func buildPRComments(comments []PRComment) []PRCommentItem {
	out := make([]PRCommentItem, 0, min(len(comments), maxPRFiles))
	for i, c := range comments {
		if len(out) >= maxPRFiles {
			break
		}
		if strings.EqualFold(strings.TrimSpace(c.Kind), "system") {
			continue
		}
		body := sanitizeViewMultiline(RedactText(c.Body), maxPRTextBytes)
		if body == "" {
			continue
		}
		cid := canonicalCommentID(c, i)
		var createdUnix int64
		if !c.CreatedAt.IsZero() && c.CreatedAt.UTC().Unix() > 0 {
			createdUnix = c.CreatedAt.UTC().Unix()
		}
		out = append(out, PRCommentItem{
			ID:            cid,
			Author:        sanitizeUILine(RedactText(c.Author), 128),
			AvatarURL:     safeViewURL(c.AuthorAvatar),
			Body:          body,
			Path:          sanitizeViewFilePath(c.Path),
			Line:          max(0, c.Line),
			CreatedAtUnix: createdUnix,
			Untrusted:     true,
		})
	}
	return out
}

func buildPRChecks(checks []CheckItem) []PRCheckItem {
	out := make([]PRCheckItem, 0, min(len(checks), maxPRListLimit))
	for _, ch := range checks {
		if len(out) >= maxPRListLimit {
			break
		}
		name := sanitizeUILine(RedactText(ch.Name), 128)
		if name == "" {
			continue
		}
		status := sanitizeUILine(ch.Status, 64)
		if status == "" {
			status = string(ch.Conclusion)
		}
		if status == "" {
			status = "unknown"
		}
		out = append(out, PRCheckItem{
			Name:       name,
			Status:     status,
			Conclusion: sanitizeUILine(string(ch.Conclusion), 64),
			URL:        safeViewURL(ch.URL),
		})
	}
	return out
}

type prActionState struct {
	Unread bool
	HasURL bool
}

func buildPRActions(txt prTexts, st prActionState) []PRActionSpec {
	readLabel := txt.actionMarkUnread
	if st.Unread {
		readLabel = txt.actionMarkRead
	}
	return []PRActionSpec{
		{ID: prActionReviewAgent, Label: txt.actionReviewAgent, Icon: "sparkles", Style: "primary"},
		{ID: prActionApprove, Label: txt.actionApprove, Icon: "check", Tone: "success", Style: "secondary"},
		{ID: prActionReqChanges, Label: txt.actionReqChanges, Icon: "alert-triangle", Tone: "warning", Style: "secondary", RequiresBody: true},
		{ID: prActionComment, Label: txt.actionComment, Icon: "message-square", Style: "secondary", RequiresBody: true},
		{ID: prActionToggleRead, Label: readLabel, Icon: "eye", Style: "ghost"},
		{ID: prActionOpenBrowser, Label: txt.actionOpenBrowser, Icon: "external-link", Style: "ghost", Disabled: !st.HasURL},
	}
}

func (s *pluginServer) formatAccountErrors(raw map[string]string, host *pluginsdk.Host) map[string]string {
	if len(raw) == 0 {
		return nil
	}
	txt := textsForLocale(s.currentLocale(host))
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		switch v {
		case ErrTokenUndecryptable.Error():
			v = txt.tokenUndecryptable
		case ErrRequestTimeout.Error():
			v = txt.requestTimedOut
		}
		if clean := sanitizeUILine(RedactText(v), 240); clean != "" {
			out[k] = clean
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func matchesListFilter(pr PRSummary, filter string, unread bool) bool {
	switch filter {
	case "", "all":
		return true
	case string(GroupWaitingReview):
		return pr.HasGroup(GroupWaitingReview)
	case string(GroupAuthored):
		return pr.HasGroup(GroupAuthored)
	case string(GroupReviewed):
		return pr.HasGroup(GroupReviewed)
	case "unread":
		return unread
	default:
		return strings.EqualFold(pr.AccountID, filter)
	}
}

func matchesStateFilter(pr PRSummary, stateFilter string) bool {
	switch stateFilter {
	case "", "all":
		return true
	case "draft":
		return pr.Draft
	default:
		return strings.EqualFold(pr.State, stateFilter)
	}
}

func safeViewURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if pluginapi.IsSafeHTTPURL(trimmed) {
		return trimmed
	}
	return ""
}

func sanitizeViewFilePath(raw string) string {
	p := strings.TrimPrefix(strings.TrimSpace(raw), "./")
	if pluginapi.IsSafeViewFilePath(p) {
		return p
	}
	return ""
}

func sanitizeViewMultiline(raw string, maxBytes int) string {
	clean := stripControlChars(raw, true)
	cut, _ := TruncateUTF8Bytes(clean, maxBytes)
	return cut
}

func enforcePatchPayloadBudget(patch, oldText, newText string, maxTotal int) (string, string, string, bool) {
	if len(patch)+len(oldText)+len(newText) <= maxTotal {
		return patch, oldText, newText, false
	}
	if len(patch) <= maxTotal {
		rem := maxTotal - len(patch)
		half := rem / 2
		oldCut, _ := TruncateUTF8Bytes(oldText, half)
		newCut, _ := TruncateUTF8Bytes(newText, rem-len(oldCut))
		return patch, oldCut, newCut, true
	}
	patchCut, _ := TruncateUTF8Bytes(patch, maxTotal)
	return patchCut, "", "", true
}

func mapDomainErrToPluginErr(locale string, err error) error {
	if err == nil {
		return nil
	}
	var perr *pluginapi.Error
	if errors.As(err, &perr) {
		return perr
	}
	switch {
	case isCanceledError(err):
		return pluginapi.NewError(pluginapi.CodeCancelled, "request cancelled")
	case errors.Is(err, ErrAccountNotFound):
		return pluginapi.NewError(pluginapi.CodeNotFound, err.Error())
	case errors.Is(err, ErrAccountDisabled):
		return pluginapi.NewError(pluginapi.CodePermissionDenied, err.Error())
	case errors.Is(err, ErrReasonRequired), errors.Is(err, ErrCommentRequired), errors.Is(err, ErrTokenOriginMismatch):
		return pluginapi.NewError(pluginapi.CodeInvalidArgument, err.Error())
	default:
		return pluginapi.NewError(pluginapi.CodeHandlerError, formatUserFacingError(locale, err))
	}
}

// PatchToOldNewTexts 将单文件 unified patch 拆解为旧/新两段近似文本，供差异工作台双栏高亮展示。
func PatchToOldNewTexts(patch string) (oldText, newText string) {
	if strings.TrimSpace(patch) == "" {
		return "", ""
	}
	var oldLines, newLines []string
	hunkCount := 0
	for _, line := range strings.Split(strings.ReplaceAll(patch, "\r\n", "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, "@@"):
			hunkCount++
			if hunkCount > 1 {
				oldLines = append(oldLines, line)
				newLines = append(newLines, line)
			}
		case strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++"):
			newLines = append(newLines, line[1:])
		case strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---"):
			oldLines = append(oldLines, line[1:])
		case strings.HasPrefix(line, " "):
			body := line[1:]
			oldLines = append(oldLines, body)
			newLines = append(newLines, body)
		case strings.HasPrefix(line, `\ No newline`):
			continue
		default:
			if line != "" {
				oldLines = append(oldLines, line)
				newLines = append(newLines, line)
			}
		}
	}
	if len(oldLines) > 0 {
		oldText = strings.Join(oldLines, "\n") + "\n"
	}
	if len(newLines) > 0 {
		newText = strings.Join(newLines, "\n") + "\n"
	}
	return oldText, newText
}

func findDiffFileByPath(files []DiffFile, targetPath string) (DiffFile, bool) {
	want := strings.TrimPrefix(strings.TrimSpace(targetPath), "./")
	for _, f := range files {
		if f.Path == want || f.OldPath == want {
			return f, true
		}
	}
	return DiffFile{}, false
}
