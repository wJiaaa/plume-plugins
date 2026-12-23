// forge_gitlab.go 实现 GitLab（支持自建实例子路径与多级子组）合并请求客户端。
package pullrequests

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

type gitlabClient struct {
	account Account
	apiBase string
	http    *safeHTTP
}

func newGitLabClient(opts ClientOptions) *gitlabClient {
	trimmed := strings.TrimRight(opts.Account.BaseURL, "/")
	apiBase := trimmed + "/api/v4"
	if strings.HasSuffix(trimmed, "/api/v4") {
		apiBase = trimmed
	}
	return &gitlabClient{
		account: opts.Account,
		apiBase: apiBase,
		http:    newSafeHTTP(opts.Token, opts.Host, opts.Transport),
	}
}

func (c *gitlabClient) Platform() Platform { return PlatformGitLab }

func (c *gitlabClient) headers() map[string]string {
	h := map[string]string{"Accept": "application/json"}
	if tok := strings.TrimSpace(c.http.token); tok != "" {
		h["PRIVATE-TOKEN"] = tok
	}
	return h
}

func (c *gitlabClient) Verify(ctx context.Context) (Identity, error) {
	var u struct {
		Username  string `json:"username"`
		Name      string `json:"name"`
		AvatarURL string `json:"avatar_url"`
	}
	if _, err := c.http.doJSON(ctx, "GET", c.apiBase+"/user", c.headers(), nil, &u); err != nil {
		return Identity{}, err
	}
	if strings.TrimSpace(u.Username) == "" {
		return Identity{}, errors.New("GitLab 未返回有效用户名")
	}
	return Identity{
		Username:    u.Username,
		DisplayName: u.Name,
		AvatarURL:   u.AvatarURL,
	}, nil
}

type gitlabMRItem struct {
	IID                 int      `json:"iid"`
	Title               string   `json:"title"`
	Description         string   `json:"description"`
	State               string   `json:"state"`
	Draft               bool     `json:"draft"`
	WorkInProg          bool     `json:"work_in_progress"`
	SourceBranch        string   `json:"source_branch"`
	TargetBranch        string   `json:"target_branch"`
	SHA                 string   `json:"sha"`
	WebURL              string   `json:"web_url"`
	CreatedAt           string   `json:"created_at"`
	UpdatedAt           string   `json:"updated_at"`
	UserNotesCnt        int      `json:"user_notes_count"`
	ChangesCount        string   `json:"changes_count"`
	MergeStatus         string   `json:"merge_status"`
	DetailedMergeStatus string   `json:"detailed_merge_status"`
	HasConflicts        bool     `json:"has_conflicts"`
	Labels              []string `json:"labels"`
	References          struct {
		Full string `json:"full"`
	} `json:"references"`
	Author struct {
		Username  string `json:"username"`
		AvatarURL string `json:"avatar_url"`
	} `json:"author"`
	Reviewers []struct {
		Username string `json:"username"`
	} `json:"reviewers"`
	HeadPipeline *struct {
		Status string `json:"status"`
		WebURL string `json:"web_url"`
	} `json:"head_pipeline"`
}

func (c *gitlabClient) ListPRs(ctx context.Context, username string) ([]PRSummary, error) {
	user := strings.TrimSpace(username)
	if user == "" {
		user = c.account.Username
	}
	specs := []struct {
		group PRGroup
		query string
	}{
		{GroupWaitingReview, "scope=all&state=opened&per_page=50&reviewer_username=" + url.QueryEscape(user)},
		{GroupAuthored, "scope=created_by_me&state=opened&per_page=50"},
		{GroupReviewed, "scope=all&state=opened&per_page=50&approved_by_usernames[]=" + url.QueryEscape(user)},
	}

	// 三组 MR 查询彼此独立，有界并发拉取后按 specs 顺序确定性合并，将列表延迟降至单次 RTT 量级。
	specLists := make([][]gitlabMRItem, len(specs))
	if err := runBoundedConcurrent(ctx, len(specs), len(specs), func(subCtx context.Context, i int) error {
		var list []gitlabMRItem
		if _, err := c.http.doJSON(subCtx, "GET", c.apiBase+"/merge_requests?"+specs[i].query, c.headers(), nil, &list); err != nil {
			return err
		}
		specLists[i] = list
		return nil
	}); err != nil {
		return nil, err
	}

	byKey := map[string]*PRSummary{}
	var order []string
	for i, sp := range specs {
		for _, it := range specLists[i] {
			repo := extractGitLabProjectPath(it, c.account.BaseURL)
			if repo == "" || it.IID <= 0 {
				continue
			}
			// 避免自己创建的 MR 混入「之前已审查」分组。
			if sp.group == GroupReviewed && strings.EqualFold(it.Author.Username, user) {
				continue
			}
			pr := c.toPRSummary(it, repo)
			key := pr.Key()
			if existing, ok := byKey[key]; ok {
				existing.Groups = MergePRGroups(existing.Groups, sp.group)
			} else {
				pr.Groups = []PRGroup{sp.group}
				cp := pr
				byKey[key] = &cp
				order = append(order, key)
			}
		}
	}

	out := make([]PRSummary, 0, len(order))
	for _, k := range order {
		out = append(out, *byKey[k])
	}
	return out, nil
}

func (c *gitlabClient) toPRSummary(it gitlabMRItem, repo string) PRSummary {
	chk := CheckNone
	if it.HeadPipeline != nil {
		chk = mapSimpleCheckState(it.HeadPipeline.Status)
	}
	state := it.State
	if state == "opened" {
		state = "open"
	}
	mergeable := ""
	switch {
	case it.HasConflicts:
		mergeable = "CONFLICTING"
	case it.DetailedMergeStatus == "mergeable" || it.MergeStatus == "can_be_merged":
		mergeable = "MERGEABLE"
	}
	return PRSummary{
		AccountID:    c.account.ID,
		AccountLabel: c.account.DisplayTitle(),
		Platform:     PlatformGitLab,
		BaseURL:      c.account.BaseURL,
		RepoFullName: repo,
		Number:       it.IID,
		Title:        it.Title,
		State:        state,
		Draft:        it.Draft || it.WorkInProg,
		Author:       it.Author.Username,
		AuthorAvatar: it.Author.AvatarURL,
		HeadBranch:   it.SourceBranch,
		BaseBranch:   it.TargetBranch,
		HeadSHA:      it.SHA,
		WebURL:       it.WebURL,
		CreatedAt:    parseTimeFlexible(it.CreatedAt),
		UpdatedAt:    parseTimeFlexible(it.UpdatedAt),
		Checks:       chk,
		Mergeable:    mergeable,
		Labels:       append([]string(nil), it.Labels...),
		CommentCount: it.UserNotesCnt,
	}
}

func (c *gitlabClient) GetPRDetail(
	ctx context.Context,
	repo string,
	number int,
	opts PRDetailOptions,
) (PRDetail, error) {
	cleanRepo := strings.Trim(strings.TrimSpace(repo), "/")
	if cleanRepo == "" || number <= 0 {
		return PRDetail{}, errors.New("GitLab 项目路径与合并请求编号无效")
	}
	mrBase := fmt.Sprintf("%s/projects/%s/merge_requests/%d", c.apiBase, url.PathEscape(cleanRepo), number)

	var it gitlabMRItem
	if _, err := c.http.doJSON(ctx, "GET", mrBase, c.headers(), nil, &it); err != nil {
		return PRDetail{}, err
	}
	var checks []CheckItem
	if it.HeadPipeline != nil {
		checks = append(checks, CheckItem{
			Name:       "Pipeline",
			Status:     it.HeadPipeline.Status,
			Conclusion: mapSimpleCheckState(it.HeadPipeline.Status),
			URL:        it.HeadPipeline.WebURL,
		})
	}

	det := PRDetail{
		Summary: c.toPRSummary(it, cleanRepo),
		Body:    c.http.sanitizeString(it.Description),
		Checks:  checks,
	}
	for _, r := range it.Reviewers {
		if u := strings.TrimSpace(r.Username); u != "" {
			det.Reviewers = append(det.Reviewers, PRReviewer{Login: u, State: "REQUESTED"})
		}
	}

	if opts.IncludeComments {
		c.fetchNotesApprovalsCommits(ctx, mrBase, &det)
	}
	if opts.IncludeDiff {
		diff, err := c.fetchDiff(ctx, mrBase)
		if err != nil {
			return PRDetail{}, err
		}
		det.Diff = diff
		det.Summary.ChangedFiles = diff.TotalFiles
		for _, f := range diff.Files {
			det.Summary.Additions += f.Added
			det.Summary.Deletions += f.Removed
		}
	}
	return det, nil
}

func (c *gitlabClient) fetchNotesApprovalsCommits(ctx context.Context, mrBase string, det *PRDetail) {
	var notes []struct {
		ID        int64  `json:"id"`
		Body      string `json:"body"`
		CreatedAt string `json:"created_at"`
		System    bool   `json:"system"`
		Author    struct {
			Username  string `json:"username"`
			AvatarURL string `json:"avatar_url"`
		} `json:"author"`
	}
	notesEP := mrBase + "/notes?per_page=100&sort=asc&order_by=created_at"
	if _, err := c.http.doJSON(ctx, "GET", notesEP, c.headers(), nil, &notes); err == nil {
		for _, n := range notes {
			// 过滤 GitLab system notes，避免原始 HTML 列表与内部 diff 比较链接混入评论流。
			if n.System {
				continue
			}
			det.Comments = append(det.Comments, PRComment{
				ID:           fmt.Sprintf("%d", n.ID),
				Author:       n.Author.Username,
				AuthorAvatar: n.Author.AvatarURL,
				Body:         c.http.sanitizeString(n.Body),
				CreatedAt:    parseTimeFlexible(n.CreatedAt),
				Kind:         "comment",
			})
		}
		det.Summary.CommentCount = len(det.Comments)
	}

	// 可选拉取审批人与提交列表（社区版或受限权限返回 404 时静默降级）。
	var approvals struct {
		Approved   bool `json:"approved"`
		ApprovedBy []struct {
			User struct {
				Username string `json:"username"`
			} `json:"user"`
		} `json:"approved_by"`
	}
	if _, err := c.http.doJSON(ctx, "GET", mrBase+"/approvals", c.headers(), nil, &approvals); err == nil {
		if approvals.Approved {
			det.Summary.ReviewState = "APPROVED"
		}
		for _, ab := range approvals.ApprovedBy {
			if u := strings.TrimSpace(ab.User.Username); u != "" {
				det.Reviewers = append(det.Reviewers, PRReviewer{Login: u, State: "APPROVED"})
			}
		}
	}

	var commits []struct {
		ID         string `json:"id"`
		ShortID    string `json:"short_id"`
		Title      string `json:"title"`
		AuthorName string `json:"author_name"`
		CreatedAt  string `json:"created_at"`
	}
	if _, err := c.http.doJSON(ctx, "GET", mrBase+"/commits?per_page=100", c.headers(), nil, &commits); err == nil {
		for _, cm := range commits {
			sha := strings.TrimSpace(cm.ShortID)
			if sha == "" {
				sha = strings.TrimSpace(cm.ID)
			}
			if len(sha) > 7 {
				sha = sha[:7]
			}
			det.Commits = append(det.Commits, PRCommit{
				SHA:       sha,
				Headline:  c.http.sanitizeString(cm.Title),
				Author:    cm.AuthorName,
				CreatedAt: parseTimeFlexible(cm.CreatedAt),
			})
		}
	}
}

func (c *gitlabClient) GetFilePatch(ctx context.Context, repo string, number int, filePath string) (DiffFile, error) {
	cleanRepo := strings.Trim(strings.TrimSpace(repo), "/")
	if cleanRepo == "" || number <= 0 {
		return DiffFile{}, errors.New("GitLab 项目路径与合并请求编号无效")
	}
	mrBase := fmt.Sprintf("%s/projects/%s/merge_requests/%d", c.apiBase, url.PathEscape(cleanRepo), number)
	diff, err := c.fetchDiff(ctx, mrBase)
	if err != nil {
		return DiffFile{}, err
	}
	if matched, found := findDiffFileByPath(diff.Files, filePath); found {
		return matched, nil
	}
	return DiffFile{}, fmt.Errorf("未找到变更文件 %q 的补丁", filePath)
}

func (c *gitlabClient) fetchDiff(ctx context.Context, mrBase string) (PRDiff, error) {
	type glDiff struct {
		OldPath     string `json:"old_path"`
		NewPath     string `json:"new_path"`
		NewFile     bool   `json:"new_file"`
		RenamedFile bool   `json:"renamed_file"`
		DeletedFile bool   `json:"deleted_file"`
		Diff        string `json:"diff"`
	}
	var list []glDiff
	if _, err := c.http.doJSON(ctx, "GET", mrBase+"/diffs?per_page=100", c.headers(), nil, &list); err != nil {
		// 兼容旧版 GitLab /changes 端点。
		var ch struct {
			Changes []glDiff `json:"changes"`
		}
		if _, cerr := c.http.doJSON(ctx, "GET", mrBase+"/changes", c.headers(), nil, &ch); cerr != nil {
			return PRDiff{}, err
		}
		list = ch.Changes
	}
	files := make([]DiffFile, 0, len(list))
	for _, d := range list {
		st := byte('M')
		switch {
		case d.NewFile:
			st = 'A'
		case d.DeletedFile:
			st = 'D'
		case d.RenamedFile:
			st = 'R'
		}
		files = append(files, DiffFile{
			Path:    d.NewPath,
			OldPath: d.OldPath,
			Status:  st,
			Patch:   c.http.sanitizeString(d.Diff),
		})
	}
	return CapPRDiff(files), nil
}

func (c *gitlabClient) AddComment(ctx context.Context, repo string, number int, body string) error {
	return c.SubmitReview(ctx, ReviewRequest{
		RepoFullName: repo,
		Number:       number,
		Action:       ActionComment,
		Body:         body,
	})
}

func (c *gitlabClient) SubmitReview(ctx context.Context, req ReviewRequest) error {
	cleanRepo := strings.Trim(strings.TrimSpace(req.RepoFullName), "/")
	if cleanRepo == "" || req.Number <= 0 {
		return errors.New("无效的 GitLab 项目路径或 MR 编号")
	}
	body := strings.TrimSpace(req.Body)
	mrBase := fmt.Sprintf("%s/projects/%s/merge_requests/%d", c.apiBase, url.PathEscape(cleanRepo), req.Number)

	switch req.Action {
	case ActionComment:
		if body == "" {
			return errors.New("评论正文不能为空")
		}
		_, err := c.http.doJSON(ctx, "POST", mrBase+"/notes", c.headers(), map[string]string{"body": body}, nil)
		return err
	case ActionApprove:
		if _, err := c.http.doJSON(ctx, "POST", mrBase+"/approve", c.headers(), map[string]any{}, nil); err != nil {
			return err
		}
		if body != "" {
			_, err := c.http.doJSON(ctx, "POST", mrBase+"/notes", c.headers(), map[string]string{"body": body}, nil)
			return err
		}
		return nil
	case ActionRequestChanges:
		if body == "" {
			return errors.New("请求修改时必须填写理由")
		}
		payload := map[string]string{"body": "[Request Changes] " + body}
		_, err := c.http.doJSON(ctx, "POST", mrBase+"/notes", c.headers(), payload, nil)
		return err
	default:
		return fmt.Errorf("不支持的审查操作：%q", req.Action)
	}
}

func extractGitLabProjectPath(it gitlabMRItem, instanceBaseURL string) string {
	if ref := strings.TrimSpace(it.References.Full); ref != "" {
		if idx := strings.LastIndexByte(ref, '!'); idx > 0 {
			return strings.Trim(ref[:idx], "/")
		}
	}
	if u, err := url.Parse(it.WebURL); err == nil {
		p := u.Path
		if inst, ierr := url.Parse(instanceBaseURL); ierr == nil {
			sub := strings.TrimRight(inst.Path, "/")
			if sub != "" && strings.HasPrefix(p, sub+"/") {
				p = strings.TrimPrefix(p, sub)
			}
		}
		if idx := strings.Index(p, "/-/merge_requests/"); idx > 0 {
			return strings.Trim(p[:idx], "/")
		}
		if idx := strings.Index(p, "/merge_requests/"); idx > 0 {
			return strings.Trim(p[:idx], "/")
		}
	}
	return ""
}
