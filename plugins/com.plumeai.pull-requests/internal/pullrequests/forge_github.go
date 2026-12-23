// forge_github.go 实现 GitHub 与 GitHub Enterprise（/api/v3）拉取请求客户端（三分组、检查状态、按需 Diff 与审查评论）。
package pullrequests

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

const (
	githubFilesPerPage       = 100
	githubMaxFilesPages      = 3
	githubFilesPreferMinFile = 12
)

type githubClient struct {
	account Account
	apiBase string
	http    *safeHTTP
}

func newGitHubClient(opts ClientOptions) *githubClient {
	return &githubClient{
		account: opts.Account,
		apiBase: githubAPIBase(opts.Account.BaseURL),
		http:    newSafeHTTP(opts.Token, opts.Host, opts.Transport),
	}
}

func githubAPIBase(baseURL string) string {
	u, err := url.Parse(baseURL)
	if err == nil && strings.EqualFold(u.Hostname(), "github.com") {
		return "https://api.github.com"
	}
	trimmed := strings.TrimRight(baseURL, "/")
	if strings.HasSuffix(trimmed, "/api/v3") {
		return trimmed
	}
	return trimmed + "/api/v3"
}

func (c *githubClient) Platform() Platform { return PlatformGitHub }

func (c *githubClient) headers(accept string) map[string]string {
	if accept == "" {
		accept = "application/vnd.github+json"
	}
	h := map[string]string{
		"Accept":               accept,
		"X-GitHub-Api-Version": "2022-11-28",
	}
	if tok := strings.TrimSpace(c.http.token); tok != "" {
		h["Authorization"] = "Bearer " + tok
	}
	return h
}

func (c *githubClient) repoURL(owner, repo string) string {
	return fmt.Sprintf("%s/repos/%s/%s", c.apiBase, url.PathEscape(owner), url.PathEscape(repo))
}

func (c *githubClient) Verify(ctx context.Context) (Identity, error) {
	var u struct {
		githubUser
		Name string `json:"name"`
	}
	if _, err := c.http.doJSON(ctx, "GET", c.apiBase+"/user", c.headers(""), nil, &u); err != nil {
		return Identity{}, err
	}
	if strings.TrimSpace(u.Login) == "" {
		return Identity{}, errors.New("GitHub 未返回有效用户名")
	}
	return Identity{
		Username:    u.Login,
		DisplayName: u.Name,
		AvatarURL:   u.AvatarURL,
	}, nil
}

type githubUser struct {
	Login     string `json:"login"`
	AvatarURL string `json:"avatar_url"`
}

type githubBranchRef struct {
	Ref string `json:"ref"`
	SHA string `json:"sha"`
}

type githubSearchIssueItem struct {
	Number        int        `json:"number"`
	Title         string     `json:"title"`
	State         string     `json:"state"`
	Draft         bool       `json:"draft"`
	HTMLURL       string     `json:"html_url"`
	RepositoryURL string     `json:"repository_url"`
	CreatedAt     string     `json:"created_at"`
	UpdatedAt     string     `json:"updated_at"`
	Comments      int        `json:"comments"`
	User          githubUser `json:"user"`
}

func (c *githubClient) ListPRs(ctx context.Context, _ string) ([]PRSummary, error) {
	queries := []struct {
		group PRGroup
		q     string
	}{
		{GroupWaitingReview, "is:pr is:open review-requested:@me"},
		{GroupAuthored, "is:pr is:open author:@me"},
		{GroupReviewed, "is:pr is:open reviewed-by:@me -author:@me"},
	}

	// 三组 Search API 查询彼此独立，并发请求后按 queries 顺序确定性合并。
	specItems := make([][]githubSearchIssueItem, len(queries))
	if err := runBoundedConcurrent(ctx, len(queries), len(queries), func(subCtx context.Context, i int) error {
		var res struct {
			Items []githubSearchIssueItem `json:"items"`
		}
		ep := fmt.Sprintf("%s/search/issues?q=%s&sort=updated&order=desc&per_page=50", c.apiBase, url.QueryEscape(queries[i].q))
		if _, err := c.http.doJSON(subCtx, "GET", ep, c.headers(""), nil, &res); err != nil {
			return err
		}
		specItems[i] = res.Items
		return nil
	}); err != nil {
		return nil, err
	}

	byKey := map[string]*PRSummary{}
	var order []string
	for i, spec := range queries {
		for _, item := range specItems[i] {
			repo := parseGitHubRepoFromAPIURL(item.RepositoryURL)
			if repo == "" || item.Number <= 0 {
				continue
			}
			pr := PRSummary{
				AccountID:    c.account.ID,
				AccountLabel: c.account.DisplayTitle(),
				Platform:     PlatformGitHub,
				BaseURL:      c.account.BaseURL,
				RepoFullName: repo,
				Number:       item.Number,
				Title:        item.Title,
				State:        item.State,
				Draft:        item.Draft,
				Author:       item.User.Login,
				AuthorAvatar: item.User.AvatarURL,
				WebURL:       item.HTMLURL,
				CreatedAt:    parseTimeFlexible(item.CreatedAt),
				UpdatedAt:    parseTimeFlexible(item.UpdatedAt),
				Checks:       CheckNone,
				CommentCount: item.Comments,
			}
			key := pr.Key()
			if existing, ok := byKey[key]; ok {
				existing.Groups = MergePRGroups(existing.Groups, spec.group)
			} else {
				pr.Groups = []PRGroup{spec.group}
				cp := pr
				byKey[key] = &cp
				order = append(order, key)
			}
		}
	}

	// 为由我创建的 PR（最多前 12 条）以有界并发度 4 补充 head 分支与检查状态，供环境卡片精准匹配且避免触发次级限流。
	toEnrich := make([]*PRSummary, 0, 12)
	for _, k := range order {
		pr := byKey[k]
		if !pr.HasGroup(GroupAuthored) || len(toEnrich) >= 12 {
			continue
		}
		toEnrich = append(toEnrich, pr)
	}
	if len(toEnrich) > 0 {
		if err := runBoundedConcurrent(ctx, 4, len(toEnrich), func(subCtx context.Context, i int) error {
			c.enrichPRBranchAndChecks(subCtx, toEnrich[i])
			return subCtx.Err()
		}); err != nil && (isCanceledError(err) || ctx.Err() != nil) {
			return nil, err
		}
	}

	out := make([]PRSummary, 0, len(order))
	for _, k := range order {
		out = append(out, *byKey[k])
	}
	return out, nil
}

func (c *githubClient) enrichPRBranchAndChecks(ctx context.Context, pr *PRSummary) {
	owner, repo, ok := splitTwoPartRepo(pr.RepoFullName)
	if !ok {
		return
	}
	var raw struct {
		Head         githubBranchRef `json:"head"`
		Base         githubBranchRef `json:"base"`
		Additions    int             `json:"additions"`
		Deletions    int             `json:"deletions"`
		ChangedFiles int             `json:"changed_files"`
	}
	ep := fmt.Sprintf("%s/pulls/%d", c.repoURL(owner, repo), pr.Number)
	if _, err := c.http.doJSON(ctx, "GET", ep, c.headers(""), nil, &raw); err != nil {
		return
	}
	pr.HeadBranch = raw.Head.Ref
	pr.BaseBranch = raw.Base.Ref
	pr.HeadSHA = raw.Head.SHA
	pr.Additions = raw.Additions
	pr.Deletions = raw.Deletions
	pr.ChangedFiles = raw.ChangedFiles
	if pr.HeadSHA != "" {
		pr.Checks = aggregateCheckState(c.fetchChecks(ctx, owner, repo, pr.HeadSHA))
	}
}

func parseGitHubRepoFromAPIURL(raw string) string {
	idx := strings.Index(raw, "/repos/")
	if idx < 0 {
		return ""
	}
	return strings.Trim(raw[idx+len("/repos/"):], "/")
}

func (c *githubClient) GetPRDetail(
	ctx context.Context,
	repoFull string,
	number int,
	opts PRDetailOptions,
) (PRDetail, error) {
	owner, repo, ok := splitTwoPartRepo(repoFull)
	if !ok || number <= 0 {
		return PRDetail{}, errors.New("GitHub 仓库名格式应为 owner/repo 且 PR 编号须大于 0")
	}
	var raw struct {
		Number       int    `json:"number"`
		Title        string `json:"title"`
		Body         string `json:"body"`
		State        string `json:"state"`
		Draft        bool   `json:"draft"`
		HTMLURL      string `json:"html_url"`
		CreatedAt    string `json:"created_at"`
		UpdatedAt    string `json:"updated_at"`
		Additions    int    `json:"additions"`
		Deletions    int    `json:"deletions"`
		ChangedFiles int    `json:"changed_files"`
		Comments     int    `json:"comments"`
		Mergeable    *bool  `json:"mergeable"`
		Labels       []struct {
			Name string `json:"name"`
		} `json:"labels"`
		RequestedReviewers []struct {
			Login string `json:"login"`
		} `json:"requested_reviewers"`
		User githubUser      `json:"user"`
		Head githubBranchRef `json:"head"`
		Base githubBranchRef `json:"base"`
	}
	baseRepoURL := c.repoURL(owner, repo)
	if _, err := c.http.doJSON(ctx, "GET", fmt.Sprintf("%s/pulls/%d", baseRepoURL, number), c.headers(""), nil, &raw); err != nil {
		return PRDetail{}, err
	}

	checks := c.fetchChecks(ctx, owner, repo, raw.Head.SHA)
	labels := make([]string, 0, len(raw.Labels))
	for _, lb := range raw.Labels {
		if lb.Name != "" {
			labels = append(labels, lb.Name)
		}
	}
	mergeable := ""
	if raw.Mergeable != nil {
		if *raw.Mergeable {
			mergeable = "MERGEABLE"
		} else {
			mergeable = "CONFLICTING"
		}
	}

	det := PRDetail{
		Summary: PRSummary{
			AccountID:    c.account.ID,
			AccountLabel: c.account.DisplayTitle(),
			Platform:     PlatformGitHub,
			BaseURL:      c.account.BaseURL,
			RepoFullName: owner + "/" + repo,
			Number:       raw.Number,
			Title:        raw.Title,
			State:        raw.State,
			Draft:        raw.Draft,
			Author:       raw.User.Login,
			AuthorAvatar: raw.User.AvatarURL,
			HeadBranch:   raw.Head.Ref,
			BaseBranch:   raw.Base.Ref,
			HeadSHA:      raw.Head.SHA,
			WebURL:       raw.HTMLURL,
			CreatedAt:    parseTimeFlexible(raw.CreatedAt),
			UpdatedAt:    parseTimeFlexible(raw.UpdatedAt),
			Checks:       aggregateCheckState(checks),
			Mergeable:    mergeable,
			Labels:       labels,
			Additions:    raw.Additions,
			Deletions:    raw.Deletions,
			ChangedFiles: raw.ChangedFiles,
			CommentCount: raw.Comments,
		},
		Body:   c.http.sanitizeString(raw.Body),
		Checks: checks,
	}
	for _, rr := range raw.RequestedReviewers {
		if rr.Login != "" {
			det.Reviewers = append(det.Reviewers, PRReviewer{Login: rr.Login, State: "REQUESTED"})
		}
	}
	if opts.IncludeComments {
		det.Comments = c.fetchComments(ctx, baseRepoURL, number)
		c.fetchReviewsAndCommits(ctx, baseRepoURL, number, &det)
	}
	if opts.IncludeDiff {
		diff, err := c.fetchDiff(ctx, baseRepoURL, number, raw.ChangedFiles)
		if err != nil {
			return PRDetail{}, err
		}
		det.Diff = diff
		if det.Summary.ChangedFiles == 0 {
			det.Summary.ChangedFiles = diff.TotalFiles
		}
	}
	return det, nil
}

func (c *githubClient) GetFilePatch(ctx context.Context, repoFull string, number int, filePath string) (DiffFile, error) {
	owner, repo, ok := splitTwoPartRepo(repoFull)
	if !ok || number <= 0 {
		return DiffFile{}, errors.New("GitHub 仓库名格式应为 owner/repo 且 PR 编号须大于 0")
	}
	baseRepoURL := c.repoURL(owner, repo)

	// 先查分页文件接口，避免大 PR 重复下载全量 diff；若未含 patch 再回落 unified diff。
	if files, err := c.fetchFilesList(ctx, baseRepoURL, number, 0); err == nil {
		if matched, found := findDiffFileByPath(files, filePath); found && (matched.Patch != "" || matched.Binary) {
			capped := CapPRDiff([]DiffFile{matched})
			return capped.Files[0], nil
		}
	}

	raw, err := c.fetchRawDiff(ctx, baseRepoURL, number)
	if err != nil {
		return DiffFile{}, err
	}
	diff := ParseUnifiedDiff(c.http.sanitizeString(string(raw)))
	if matched, found := findDiffFileByPath(diff.Files, filePath); found {
		return matched, nil
	}
	return DiffFile{}, fmt.Errorf("未找到变更文件 %q 的补丁", filePath)
}

func (c *githubClient) fetchChecks(ctx context.Context, owner, repo, sha string) []CheckItem {
	if sha == "" {
		return nil
	}
	var cr struct {
		CheckRuns []struct {
			Name       string `json:"name"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
			HTMLURL    string `json:"html_url"`
		} `json:"check_runs"`
	}
	repoBase := c.repoURL(owner, repo)
	ep := fmt.Sprintf("%s/commits/%s/check-runs?per_page=50", repoBase, url.PathEscape(sha))
	if _, err := c.http.doJSON(ctx, "GET", ep, c.headers(""), nil, &cr); err == nil && len(cr.CheckRuns) > 0 {
		items := make([]CheckItem, 0, len(cr.CheckRuns))
		for _, r := range cr.CheckRuns {
			items = append(items, CheckItem{
				Name:       r.Name,
				Status:     r.Status,
				Conclusion: mapGitHubCheckConclusion(r.Status, r.Conclusion),
				URL:        r.HTMLURL,
			})
		}
		return items
	}
	var st struct {
		Statuses []struct {
			Context   string `json:"context"`
			State     string `json:"state"`
			TargetURL string `json:"target_url"`
		} `json:"statuses"`
	}
	sep := fmt.Sprintf("%s/commits/%s/status", repoBase, url.PathEscape(sha))
	if _, err := c.http.doJSON(ctx, "GET", sep, c.headers(""), nil, &st); err == nil {
		items := make([]CheckItem, 0, len(st.Statuses))
		for _, s := range st.Statuses {
			items = append(items, CheckItem{
				Name:       s.Context,
				Status:     s.State,
				Conclusion: mapSimpleCheckState(s.State),
				URL:        s.TargetURL,
			})
		}
		return items
	}
	return nil
}

func (c *githubClient) fetchComments(ctx context.Context, baseRepoURL string, number int) []PRComment {
	var raw []struct {
		ID        int64      `json:"id"`
		Body      string     `json:"body"`
		CreatedAt string     `json:"created_at"`
		User      githubUser `json:"user"`
	}
	ep := fmt.Sprintf("%s/issues/%d/comments?per_page=100", baseRepoURL, number)
	if _, err := c.http.doJSON(ctx, "GET", ep, c.headers(""), nil, &raw); err != nil {
		return nil
	}
	out := make([]PRComment, 0, len(raw))
	for _, it := range raw {
		out = append(out, PRComment{
			ID:           fmt.Sprintf("%d", it.ID),
			Author:       it.User.Login,
			AuthorAvatar: it.User.AvatarURL,
			Body:         c.http.sanitizeString(it.Body),
			CreatedAt:    parseTimeFlexible(it.CreatedAt),
			Kind:         "comment",
		})
	}
	return out
}

func (c *githubClient) fetchReviewsAndCommits(ctx context.Context, baseRepoURL string, number int, det *PRDetail) {
	var revs []struct {
		ID          int64      `json:"id"`
		State       string     `json:"state"`
		Body        string     `json:"body"`
		SubmittedAt string     `json:"submitted_at"`
		User        githubUser `json:"user"`
	}
	revEP := fmt.Sprintf("%s/pulls/%d/reviews?per_page=100", baseRepoURL, number)
	if _, err := c.http.doJSON(ctx, "GET", revEP, c.headers(""), nil, &revs); err == nil {
		byLogin := make(map[string]int, len(det.Reviewers))
		for i, rv := range det.Reviewers {
			byLogin[strings.ToLower(rv.Login)] = i
		}
		for _, rv := range revs {
			state := strings.ToUpper(strings.TrimSpace(rv.State))
			if login := strings.TrimSpace(rv.User.Login); login != "" && state != "" {
				key := strings.ToLower(login)
				if idx, ok := byLogin[key]; ok {
					det.Reviewers[idx].State = state
				} else {
					byLogin[key] = len(det.Reviewers)
					det.Reviewers = append(det.Reviewers, PRReviewer{Login: login, State: state})
				}
			}
			if state == "CHANGES_REQUESTED" || (state == "APPROVED" && det.Summary.ReviewState != "CHANGES_REQUESTED") {
				det.Summary.ReviewState = state
			}
			if body := strings.TrimSpace(rv.Body); body != "" {
				det.Comments = append(det.Comments, PRComment{
					ID:           fmt.Sprintf("review-%d", rv.ID),
					Author:       rv.User.Login,
					AuthorAvatar: rv.User.AvatarURL,
					Body:         c.http.sanitizeString(body),
					CreatedAt:    parseTimeFlexible(rv.SubmittedAt),
					Kind:         "review",
					ReviewState:  state,
				})
			}
		}
	}

	var commits []struct {
		SHA    string `json:"sha"`
		Commit struct {
			Message string `json:"message"`
			Author  struct {
				Name string `json:"name"`
				Date string `json:"date"`
			} `json:"author"`
		} `json:"commit"`
		Author struct {
			Login string `json:"login"`
		} `json:"author"`
	}
	cmtEP := fmt.Sprintf("%s/pulls/%d/commits?per_page=50", baseRepoURL, number)
	if _, err := c.http.doJSON(ctx, "GET", cmtEP, c.headers(""), nil, &commits); err == nil {
		for _, cm := range commits {
			headline, _, _ := strings.Cut(strings.TrimSpace(cm.Commit.Message), "\n")
			author := strings.TrimSpace(cm.Author.Login)
			if author == "" {
				author = strings.TrimSpace(cm.Commit.Author.Name)
			}
			det.Commits = append(det.Commits, PRCommit{
				SHA:       cm.SHA,
				Headline:  c.http.sanitizeString(headline),
				Author:    c.http.sanitizeString(author),
				CreatedAt: parseTimeFlexible(cm.Commit.Author.Date),
			})
		}
	}
}

func (c *githubClient) fetchDiff(ctx context.Context, baseRepoURL string, number, changedFilesHint int) (PRDiff, error) {
	// 大 PR 优先分页拉取文件清单元数据，避免一次性下载巨型 unified diff 触发带宽/载荷超限。
	if changedFilesHint > githubFilesPreferMinFile {
		if files, err := c.fetchFilesList(ctx, baseRepoURL, number, changedFilesHint); err == nil && len(files) > 0 {
			diff := CapPRDiff(files)
			if changedFilesHint > diff.TotalFiles {
				diff.TotalFiles = changedFilesHint
				if diff.TotalFiles > len(diff.Files) {
					diff.TruncatedFiles = true
				}
			}
			return diff, nil
		}
	}

	raw, err := c.fetchRawDiff(ctx, baseRepoURL, number)
	if err == nil && len(raw) > 0 {
		return ParseUnifiedDiff(c.http.sanitizeString(string(raw))), nil
	}

	files, ferr := c.fetchFilesList(ctx, baseRepoURL, number, changedFilesHint)
	if ferr != nil {
		if err != nil {
			return PRDiff{}, err
		}
		return PRDiff{}, ferr
	}
	return CapPRDiff(files), nil
}

func (c *githubClient) fetchFilesList(ctx context.Context, baseRepoURL string, number, expectedFiles int) ([]DiffFile, error) {
	type ghFile struct {
		Filename         string `json:"filename"`
		PreviousFilename string `json:"previous_filename"`
		Status           string `json:"status"`
		Additions        int    `json:"additions"`
		Deletions        int    `json:"deletions"`
		Patch            string `json:"patch"`
	}
	maxTarget := MaxDiffFiles
	if expectedFiles > 0 && expectedFiles < maxTarget {
		maxTarget = expectedFiles
	}
	var all []DiffFile
	for page := 1; page <= githubMaxFilesPages; page++ {
		var files []ghFile
		ep := fmt.Sprintf("%s/pulls/%d/files?per_page=%d&page=%d", baseRepoURL, number, githubFilesPerPage, page)
		if _, err := c.http.doJSON(ctx, "GET", ep, c.headers(""), nil, &files); err != nil {
			if page == 1 {
				return nil, err
			}
			break
		}
		for _, f := range files {
			all = append(all, DiffFile{
				Path:    f.Filename,
				OldPath: f.PreviousFilename,
				Status:  statusByteFromWord(f.Status),
				Added:   f.Additions,
				Removed: f.Deletions,
				Binary:  f.Patch == "" && f.Additions == 0 && f.Deletions == 0,
				Patch:   c.http.sanitizeString(f.Patch),
			})
		}
		if len(files) < githubFilesPerPage || len(all) >= maxTarget {
			break
		}
	}
	return all, nil
}

func (c *githubClient) AddComment(ctx context.Context, repoFull string, number int, body string) error {
	return c.SubmitReview(ctx, ReviewRequest{
		RepoFullName: repoFull,
		Number:       number,
		Action:       ActionComment,
		Body:         body,
	})
}

func (c *githubClient) SubmitReview(ctx context.Context, req ReviewRequest) error {
	owner, repo, ok := splitTwoPartRepo(req.RepoFullName)
	if !ok || req.Number <= 0 {
		return errors.New("无效的仓库名或 PR 编号")
	}
	body := strings.TrimSpace(req.Body)
	baseRepoURL := c.repoURL(owner, repo)
	switch req.Action {
	case ActionComment:
		if body == "" {
			return errors.New("评论正文不能为空")
		}
		ep := fmt.Sprintf("%s/issues/%d/comments", baseRepoURL, req.Number)
		_, err := c.http.doJSON(ctx, "POST", ep, c.headers(""), map[string]string{"body": body}, nil)
		return err
	case ActionApprove:
		payload := map[string]string{"event": "APPROVE"}
		if body != "" {
			payload["body"] = body
		}
		ep := fmt.Sprintf("%s/pulls/%d/reviews", baseRepoURL, req.Number)
		_, err := c.http.doJSON(ctx, "POST", ep, c.headers(""), payload, nil)
		return err
	case ActionRequestChanges:
		if body == "" {
			return errors.New("请求修改时必须填写理由")
		}
		payload := map[string]string{"event": "REQUEST_CHANGES", "body": body}
		ep := fmt.Sprintf("%s/pulls/%d/reviews", baseRepoURL, req.Number)
		_, err := c.http.doJSON(ctx, "POST", ep, c.headers(""), payload, nil)
		return err
	default:
		return fmt.Errorf("不支持的审查操作：%q", req.Action)
	}
}

func (c *githubClient) fetchRawDiff(ctx context.Context, baseRepoURL string, number int) ([]byte, error) {
	raw, _, _, err := c.http.doBytes(
		ctx,
		"GET",
		fmt.Sprintf("%s/pulls/%d", baseRepoURL, number),
		c.headers("application/vnd.github.v3.diff"),
		nil,
		true,
	)
	return raw, err
}

func mapGitHubCheckConclusion(status, conclusion string) CheckState {
	if status != "" && !strings.EqualFold(status, "completed") {
		return CheckPending
	}
	switch strings.ToLower(conclusion) {
	case "success", "neutral", "skipped":
		return CheckSuccess
	case "failure", "timed_out", "cancelled", "action_required", "startup_failure":
		return CheckFailure
	default:
		return CheckPending
	}
}
