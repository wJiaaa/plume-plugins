// types.go 定义 com.plumeai.pull-requests 契约插件的标识常量、哨兵错误、四平台领域模型、筛选聚合与远程仓匹配逻辑。
package pullrequests

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	// PluginID 为多平台拉取请求市场插件的唯一标识。
	PluginID = "com.plumeai.pull-requests"
	// RailPageID 为活动栏「拉取请求」独立页面的唯一槽位标识。
	RailPageID = "pull-requests"
	// PageSidebarSlotID 为「拉取请求」独立页专属侧栏的唯一槽位标识。
	PageSidebarSlotID = "pull-requests-sidebar"
	// ToolReadPullRequest 为注册给 Agent 的只读拉取请求详情工具名。
	ToolReadPullRequest = "read_pull_request"
)

// Platform 标识受支持的代码托管平台类型。
type Platform string

// PlatformGitHub 等常量枚举支持的四大代码托管平台。
const (
	PlatformGitHub Platform = "github"
	PlatformGitLab Platform = "gitlab"
	PlatformGitee  Platform = "gitee"
	PlatformGitea  Platform = "gitea"
)

// AllPlatforms 按界面展示顺序列出全部受支持的代码托管平台。
var AllPlatforms = []Platform{
	PlatformGitHub,
	PlatformGitLab,
	PlatformGitee,
	PlatformGitea,
}

// ValidPlatform 报告 p 是否为受支持的代码托管平台枚举值。
func ValidPlatform(p Platform) bool {
	switch p {
	case PlatformGitHub, PlatformGitLab, PlatformGitee, PlatformGitea:
		return true
	default:
		return false
	}
}

// PRGroup 标识拉取请求列表的三个业务分组。
type PRGroup string

// GroupWaitingReview 等常量定义拉取请求的三大业务分组。
const (
	GroupWaitingReview PRGroup = "waiting_review"
	GroupAuthored      PRGroup = "authored"
	GroupReviewed      PRGroup = "reviewed"
)

// CheckState 标识拉取请求关联 CI / 状态检查的聚合结论。
type CheckState string

// CheckNone 等常量定义状态检查聚合结果。
const (
	CheckNone    CheckState = "none"
	CheckPending CheckState = "pending"
	CheckSuccess CheckState = "success"
	CheckFailure CheckState = "failure"
)

// ReviewAction 标识用户在拉取请求详情可执行的三类审查写回动作。
type ReviewAction string

// ActionComment 等常量定义评论、批准与请求修改三类审查动作。
const (
	ActionComment        ReviewAction = "comment"
	ActionApprove        ReviewAction = "approve"
	ActionRequestChanges ReviewAction = "request_changes"
)

var (
	// ErrAccountNotFound 表示请求的托管账号不存在。
	ErrAccountNotFound = errors.New("pullrequests: account not found")
	// ErrAccountDisabled 表示账号处于停用状态，已暂停令牌读取与远程拉取。
	ErrAccountDisabled = errors.New("pullrequests: account disabled")
	// ErrTokenUnavailable 表示未找到可用个人访问令牌或凭据解密失败。
	ErrTokenUnavailable = errors.New("pullrequests: token unavailable")
	// ErrTokenUndecryptable 表示已保存的个人访问令牌无法用当前主密钥解密（如主密钥变更），需重新填写。
	ErrTokenUndecryptable = errors.New("pullrequests: saved token cannot be decrypted")
	// ErrTokenOriginMismatch 表示编辑账号省略令牌时平台或规范化来源不一致，严禁跨源复用旧令牌。
	ErrTokenOriginMismatch = errors.New("pullrequests: token reuse requires matching platform and origin")
	// ErrReasonRequired 表示请求修改操作缺少必填理由。
	ErrReasonRequired = errors.New("pullrequests: review reason required")
	// ErrCommentRequired 表示评论操作缺少必填正文。
	ErrCommentRequired = errors.New("pullrequests: comment body required")
	// ErrRedirectBlocked 表示服务端试图返回 3xx 重定向且已被强制阻断。
	ErrRedirectBlocked = errors.New("pullrequests: redirect blocked")
	// ErrResponseTooLarge 表示服务端响应超过安全体积上限。
	ErrResponseTooLarge = errors.New("pullrequests: response body exceeds limit")
	// ErrUnauthorized 表示个人访问令牌无效或已过期。
	ErrUnauthorized = errors.New("pullrequests: authentication failed")
	// ErrRequestTimeout 表示远端代码托管平台接口在超时窗口内未响应。
	ErrRequestTimeout = errors.New("pullrequests: request timed out")
	// ErrInvalidBaseURL 表示实例基础地址格式、协议或主机名不合法。
	ErrInvalidBaseURL = errors.New("pullrequests: invalid instance base url")
	// ErrUnsafeTargetBlocked 表示目标地址命中链路本地、云元数据、未指定或多播等高危禁段。
	ErrUnsafeTargetBlocked = errors.New("pullrequests: unsafe network target blocked")
	// ErrUnsupportedPlatform 表示托管平台枚举不受支持。
	ErrUnsupportedPlatform = errors.New("pullrequests: unsupported platform")
	// ErrTokenRequired 表示新建或更新账号时缺少必填的个人访问令牌。
	ErrTokenRequired = errors.New("pullrequests: personal access token required")
	// ErrSavedTokenMissing 表示编辑账号沿用旧令牌时未能读取到有效已存令牌。
	ErrSavedTokenMissing = errors.New("pullrequests: saved token missing")
	// ErrInvalidRepoOrNumber 表示仓库路径（含空段或 ./.. 穿越段）或 PR/MR 编号无效。
	ErrInvalidRepoOrNumber = errors.New("pullrequests: invalid repository path or pull request number")
	// ErrNoEnabledAccounts 表示当前没有处于启用态的代码托管账号。
	ErrNoEnabledAccounts = errors.New("pullrequests: no enabled hosting accounts")
	// ErrAmbiguousAccount 表示存在多个已启用账号但调用未显式指定 account_id。
	ErrAmbiguousAccount = errors.New("pullrequests: multiple enabled accounts require explicit account_id")
)

// PlatformMeta 描述代码托管平台的展示名称、默认实例地址、所需 PAT 权限与令牌创建链接。
type PlatformMeta struct {
	Platform         Platform
	DisplayName      string
	DefaultBaseURL   string
	ScopesZH         string
	ScopesEN         string
	TokenCreatePath  string
	SupportsReviewed bool
}

// Account 存储单个已连接的代码托管账号非敏感元数据（绝不包含明文或密文 PAT）。
type Account struct {
	ID          string    `json:"id"`
	Platform    Platform  `json:"platform"`
	BaseURL     string    `json:"baseUrl"`
	Label       string    `json:"label,omitempty"`
	Username    string    `json:"username"`
	DisplayName string    `json:"displayName,omitempty"`
	AvatarURL   string    `json:"avatarUrl,omitempty"`
	Enabled     bool      `json:"enabled"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// DisplayTitle 返回账号在设置页与筛选列表中的友好展示名。
func (a Account) DisplayTitle() string {
	if s := strings.TrimSpace(a.Label); s != "" {
		return s
	}
	if s := strings.TrimSpace(a.Username); s != "" {
		return fmt.Sprintf("%s (@%s)", MetaFor(a.Platform).DisplayName, s)
	}
	return MetaFor(a.Platform).DisplayName
}

// AccountView 是面向界面与日志的安全只读账号视图，严禁包含任何明文或密文 PAT。
type AccountView struct {
	Account
	HasToken bool `json:"hasToken"`
}

// AccountDraft 描述添加或编辑代码托管账号时待验证保存的表单输入。
type AccountDraft struct {
	ID       string
	Platform Platform
	BaseURL  string
	Token    string
	Label    string
	Enabled  bool
}

// Identity 表示平台验证凭据后返回的当前登录用户信息。
type Identity struct {
	Username    string
	DisplayName string
	AvatarURL   string
}

// CheckItem 表示单条 CI / 流水线 / Commit Status 检查记录。
type CheckItem struct {
	Name       string
	Status     string
	Conclusion CheckState
	URL        string
}

// PRSummary 是跨平台归一化的拉取请求列表摘要项。
type PRSummary struct {
	AccountID    string
	AccountLabel string
	Platform     Platform
	BaseURL      string
	RepoFullName string
	Number       int
	Title        string
	State        string
	Draft        bool
	Author       string
	AuthorAvatar string
	HeadBranch   string
	BaseBranch   string
	HeadSHA      string
	WebURL       string
	CreatedAt    time.Time
	UpdatedAt    time.Time
	Groups       []PRGroup
	Checks       CheckState
	ReviewState  string
	Mergeable    string
	Labels       []string
	Additions    int
	Deletions    int
	ChangedFiles int
	CommentCount int
}

// Key 返回跨账号全局唯一的拉取请求键，用于已读追踪、缓存与更新高亮。
func (p PRSummary) Key() string {
	return fmt.Sprintf(
		"%s::%s#%d",
		strings.TrimSpace(p.AccountID),
		strings.ToLower(strings.TrimSpace(p.RepoFullName)),
		p.Number,
	)
}

// HasGroup 报告该 PR 是否归属指定分组。
func (p PRSummary) HasGroup(g PRGroup) bool {
	for _, x := range p.Groups {
		if x == g {
			return true
		}
	}
	return false
}

// PRReviewer 表示拉取请求上的审查人及其当前评审结论。
type PRReviewer struct {
	Login string
	State string
}

// PRCommit 表示拉取请求活动时间线中的单条提交摘要。
type PRCommit struct {
	SHA       string
	Headline  string
	Author    string
	CreatedAt time.Time
}

// PRComment 表示拉取请求上的单条普通评论、审查意见或行级评注。
type PRComment struct {
	ID           string
	Author       string
	AuthorAvatar string
	Body         string
	CreatedAt    time.Time
	Path         string
	Line         int
	Kind         string
	ReviewState  string
}

// DiffFile 表示拉取请求变更中的单个文件 Diff 元数据与可选补丁内容。
type DiffFile struct {
	Path           string
	OldPath        string
	Status         byte
	Added          int
	Removed        int
	Binary         bool
	Patch          string
	TruncatedLines bool
}

// PRDiff 表示受 300 文件 × 4000 行/文件硬限约束的 PR Diff 集合。
type PRDiff struct {
	Files          []DiffFile
	TotalFiles     int
	TruncatedFiles bool
}

// PRDetail 聚合单个拉取请求的完整只读详情（正文、检查明细、审查者、提交、评论活动与受限代码变更）。
type PRDetail struct {
	Summary   PRSummary
	Body      string
	Checks    []CheckItem
	Reviewers []PRReviewer
	Commits   []PRCommit
	Comments  []PRComment
	Diff      PRDiff
}

// ReviewRequest 描述提交评论、批准或请求修改的参数载荷。
type ReviewRequest struct {
	RepoFullName string
	Number       int
	Action       ReviewAction
	Body         string
}

// ReviewSubmission 冻结一次审查提交的完整目标坐标，防止异步提交期间串发。
type ReviewSubmission struct {
	AccountID    string
	AccountLabel string
	RepoFullName string
	Number       int
	Action       ReviewAction
	Body         string
}

// PRKey 返回本次提交绑定的唯一 PR 键。
func (r ReviewSubmission) PRKey() string {
	return (PRSummary{
		AccountID:    r.AccountID,
		RepoFullName: r.RepoFullName,
		Number:       r.Number,
	}).Key()
}

// ValidateReviewSubmission 校验审查提交的必填字段（请求修改强制非空理由，评论强制非空正文）。
func ValidateReviewSubmission(sub ReviewSubmission) error {
	if strings.TrimSpace(sub.AccountID) == "" || strings.TrimSpace(sub.RepoFullName) == "" || sub.Number <= 0 {
		return ErrAccountNotFound
	}
	body := strings.TrimSpace(sub.Body)
	switch sub.Action {
	case ActionComment:
		if body == "" {
			return ErrCommentRequired
		}
	case ActionRequestChanges:
		if body == "" {
			return ErrReasonRequired
		}
	case ActionApprove:
		// 批准允许留空正文或附带意见。
	default:
		return ErrCommentRequired
	}
	return nil
}

// RepoHeadInfo 记录本地 Git 工作区的 origin 远端地址与当前检出分支。
type RepoHeadInfo struct {
	OriginURL string
	Branch    string
}

// PRDetailOptions 控制拉取单个 PR 详情时包含的附属数据范围。
type PRDetailOptions struct {
	IncludeDiff     bool
	IncludeComments bool
}

// ForgeClient 定义四大代码托管平台统一实现的网络访问契约（仅只读查询与审查评论写回，严禁合并/推送）。
type ForgeClient interface {
	Platform() Platform
	Verify(ctx context.Context) (Identity, error)
	ListPRs(ctx context.Context, username string) ([]PRSummary, error)
	GetPRDetail(ctx context.Context, repo string, number int, opts PRDetailOptions) (PRDetail, error)
	GetFilePatch(ctx context.Context, repo string, number int, filePath string) (DiffFile, error)
	SubmitReview(ctx context.Context, req ReviewRequest) error
	AddComment(ctx context.Context, repo string, number int, body string) error
}

// ClientOptions 配置构造平台客户端所需的账号元数据、解密后的 PAT、宿主能力通道或测试传输层。
type ClientOptions struct {
	Account   Account
	Token     string
	Host      *pluginsdk.Host
	Transport http.RoundTripper
}

// FilterOptions 描述 PR 列表的筛选条件。
type FilterOptions struct {
	AccountID string
	Query     string
}

// GroupedPRs 汇总按三分组归类且按更新时间降序排列后的 PR 切片。
type GroupedPRs struct {
	WaitingReview []PRSummary
	Authored      []PRSummary
	Reviewed      []PRSummary
}

// Total 返回三分组去重前的条目总数。
func (g GroupedPRs) Total() int {
	return len(g.WaitingReview) + len(g.Authored) + len(g.Reviewed)
}

// Snapshot 表示一次全量刷新后的跨账号 PR 聚合快照。
type Snapshot struct {
	Items         []PRSummary
	AccountErrors map[string]string
	FetchedAt     time.Time
	UpdatedKeys   map[string]bool
}

// WaitingReviewCount 返回待当前用户审查的 PR 数量。
func (s Snapshot) WaitingReviewCount() int {
	n := 0
	for _, item := range s.Items {
		if item.HasGroup(GroupWaitingReview) {
			n++
		}
	}
	return n
}

// PRReadSignature 生成用于判定 PR 是否出现新改动的稳定已读版本签名。
func PRReadSignature(pr PRSummary) string {
	var b strings.Builder
	b.WriteString(strconv.FormatInt(pr.UpdatedAt.UTC().UnixNano(), 10))
	b.WriteByte('|')
	b.WriteString(strings.TrimSpace(pr.HeadSHA))
	b.WriteByte('|')
	b.WriteString(strconv.Itoa(pr.CommentCount))
	return b.String()
}

// MergePRGroups 按确定顺序合并去重分组（waiting_review -> authored -> reviewed）。
func MergePRGroups(existing []PRGroup, add PRGroup) []PRGroup {
	for _, g := range existing {
		if g == add {
			return existing
		}
	}
	out := append(append([]PRGroup(nil), existing...), add)
	order := map[PRGroup]int{
		GroupWaitingReview: 0,
		GroupAuthored:      1,
		GroupReviewed:      2,
	}
	sort.Slice(out, func(i, j int) bool {
		return order[out[i]] < order[out[j]]
	})
	return out
}

// FilterAndGroup 对 PR 列表执行账号与关键字筛选，并按 UpdatedAt 降序、Key 升序稳定归入三分组。
func FilterAndGroup(items []PRSummary, opts FilterOptions) GroupedPRs {
	acctFilter := strings.TrimSpace(opts.AccountID)
	query := strings.ToLower(strings.TrimSpace(opts.Query))
	queryNum := strings.TrimPrefix(query, "#")

	filtered := make([]PRSummary, 0, len(items))
	for _, pr := range items {
		if acctFilter != "" && pr.AccountID != acctFilter {
			continue
		}
		if query != "" && !matchesPRQuery(pr, query, queryNum) {
			continue
		}
		filtered = append(filtered, pr)
	}

	sort.SliceStable(filtered, func(i, j int) bool {
		if !filtered[i].UpdatedAt.Equal(filtered[j].UpdatedAt) {
			return filtered[i].UpdatedAt.After(filtered[j].UpdatedAt)
		}
		return filtered[i].Key() < filtered[j].Key()
	})

	var res GroupedPRs
	for _, pr := range filtered {
		if pr.HasGroup(GroupWaitingReview) {
			res.WaitingReview = append(res.WaitingReview, pr)
		}
		if pr.HasGroup(GroupAuthored) {
			res.Authored = append(res.Authored, pr)
		}
		if pr.HasGroup(GroupReviewed) {
			res.Reviewed = append(res.Reviewed, pr)
		}
	}
	return res
}

func matchesPRQuery(pr PRSummary, query, queryNum string) bool {
	if strings.Contains(strings.ToLower(pr.Title), query) {
		return true
	}
	if strings.Contains(strings.ToLower(pr.RepoFullName), query) {
		return true
	}
	if strings.Contains(strings.ToLower(pr.HeadBranch), query) ||
		strings.Contains(strings.ToLower(pr.BaseBranch), query) {
		return true
	}
	if strings.Contains(strings.ToLower(pr.Author), query) ||
		strings.Contains(strings.ToLower(pr.AccountLabel), query) {
		return true
	}
	numStr := strconv.Itoa(pr.Number)
	return queryNum != "" && (numStr == queryNum || strings.Contains("#"+numStr, query))
}

// DiffUpdatedKeys 比较两次刷新快照，识别新增或发生实质变更的 PR 键集合（首次冷加载返回空集）。
func DiffUpdatedKeys(prev, next []PRSummary) map[string]bool {
	if len(prev) == 0 || len(next) == 0 {
		return nil
	}
	prevByKey := make(map[string]PRSummary, len(prev))
	for _, p := range prev {
		prevByKey[p.Key()] = p
	}
	changed := map[string]bool{}
	for _, n := range next {
		k := n.Key()
		old, exists := prevByKey[k]
		if !exists {
			changed[k] = true
			continue
		}
		if !old.UpdatedAt.Equal(n.UpdatedAt) ||
			old.HeadSHA != n.HeadSHA ||
			old.CommentCount != n.CommentCount ||
			old.Checks != n.Checks ||
			old.Title != n.Title {
			changed[k] = true
		}
	}
	if len(changed) == 0 {
		return nil
	}
	return changed
}

// ParseGitRemote 将 SSH / HTTPS 形式的 Git origin URL 规范化为 (host, repoPath)。
func ParseGitRemote(raw string) (host, repoPath string, ok bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", false
	}
	// 兼容 SCP 风格：git@github.com:owner/repo.git
	if !strings.Contains(s, "://") {
		if at := strings.IndexByte(s, '@'); at >= 0 {
			rest := s[at+1:]
			if colon := strings.IndexByte(rest, ':'); colon > 0 {
				h := strings.ToLower(strings.TrimSpace(rest[:colon]))
				p := normalizeRepoPath(rest[colon+1:])
				return h, p, h != "" && p != ""
			}
		}
		return "", "", false
	}
	u, err := url.Parse(s)
	if err != nil || strings.TrimSpace(u.Host) == "" {
		return "", "", false
	}
	h := strings.ToLower(u.Hostname())
	p := normalizeRepoPath(u.Path)
	return h, p, h != "" && p != ""
}

// MatchRemoteToPR 判断本地 Git origin URL 是否指向目标 PR 所在实例与仓库（兼容子路径与 .git 后缀）。
func MatchRemoteToPR(originURL, instanceBaseURL, prRepoFullName string) bool {
	rHost, rPath, ok := ParseGitRemote(originURL)
	if !ok {
		return false
	}
	inst, err := url.Parse(strings.TrimSpace(instanceBaseURL))
	if err != nil || inst.Host == "" {
		return false
	}
	if rHost != strings.ToLower(inst.Hostname()) {
		return false
	}
	subPath := normalizeRepoPath(inst.Path)
	want := normalizeRepoPath(prRepoFullName)
	if want == "" {
		return false
	}
	if subPath != "" && strings.EqualFold(rPath, subPath+"/"+want) {
		return true
	}
	return strings.EqualFold(rPath, want)
}

// MatchAuthoredPRForRepo 在 PR 列表中查找与本地 origin 和当前分支匹配且属于「由我创建」分组的 PR。
func MatchAuthoredPRForRepo(items []PRSummary, originURL, branch string) (PRSummary, bool) {
	b := strings.TrimSpace(branch)
	if strings.TrimSpace(originURL) == "" || b == "" {
		return PRSummary{}, false
	}
	for _, pr := range items {
		if !pr.HasGroup(GroupAuthored) {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(pr.HeadBranch), b) {
			continue
		}
		if MatchRemoteToPR(originURL, pr.BaseURL, pr.RepoFullName) {
			return pr, true
		}
	}
	return PRSummary{}, false
}

func normalizeRepoPath(p string) string {
	s := strings.TrimSpace(p)
	s = strings.TrimPrefix(s, "/")
	s = strings.TrimSuffix(s, "/")
	s = strings.TrimSuffix(s, ".git")
	return strings.ToLower(s)
}
