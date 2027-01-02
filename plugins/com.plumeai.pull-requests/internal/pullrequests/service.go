// service.go 协调账号验真落盘、并发聚合刷新、详情与单文件补丁分片缓存、审查提交及工作区 Git 仓库匹配。
package pullrequests

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const maxDetailCacheEntries = 32

type prCoord struct {
	AccountID    string
	RepoFullName string
	Number       int
	Summary      PRSummary
}

type cachedPRDetail struct {
	detail       PRDetail
	version      string
	hasDiff      bool
	hasComments  bool
	fetchedAt    time.Time
	patches      map[string]DiffFile
	patchRefPath map[string]string
}

// Service 提供面向插件工具、私有 pr.* TSX ui.rpc 与轻槽位的线程安全拉取请求核心业务门面。
type Service struct {
	store *Store
	clock func() time.Time

	mu            sync.RWMutex
	refreshSeq    uint64
	snapshotGen   uint64
	accountRev    uint64
	snapshotStale bool
	inFlight      *refreshFlight
	snapshot      Snapshot
	itemByID      map[string]prCoord
	detailCache   map[string]*cachedPRDetail
	repoHead      RepoHeadInfo
}

// NewService 初始化拉取请求纯契约领域服务。
func NewService(clock func() time.Time) *Service {
	if clock == nil {
		clock = time.Now
	}
	return &Service{
		store:       NewStore(clock),
		clock:       clock,
		itemByID:    make(map[string]prCoord),
		detailCache: make(map[string]*cachedPRDetail),
	}
}

// Store 返回底层 KV 账号与加密凭据存储句柄。
func (s *Service) Store() *Store { return s.store }

// Load 从宿主 KV 初始化加载账号列表、已读状态与脱敏 PR 摘要快照（零 secrets.unseal）。
func (s *Service) Load(ctx context.Context, host *pluginsdk.Host) error {
	if err := s.store.Load(ctx, host); err != nil {
		return err
	}
	items, fetchedAt := s.store.CachedSnapshot()
	s.hydrateCachedSnapshot(items, fetchedAt)
	return nil
}

// Snapshot 返回最近一次聚合刷新得到的只读快照副本。
func (s *Service) Snapshot() Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cp := Snapshot{
		Items:         append([]PRSummary(nil), s.snapshot.Items...),
		AccountErrors: make(map[string]string, len(s.snapshot.AccountErrors)),
		FetchedAt:     s.snapshot.FetchedAt,
		UpdatedKeys:   make(map[string]bool, len(s.snapshot.UpdatedKeys)),
	}
	for k, v := range s.snapshot.AccountErrors {
		cp.AccountErrors[k] = v
	}
	for k, v := range s.snapshot.UpdatedKeys {
		cp.UpdatedKeys[k] = v
	}
	return cp
}

// LastRepoHead 返回最近一次探测到的当前工作区 origin 与分支信息。
func (s *Service) LastRepoHead() RepoHeadInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.repoHead
}

// CachedDetail 返回已缓存的 PR 详情快照（不触发网络请求）。
func (s *Service) CachedDetail(itemID string) (PRDetail, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ent := s.detailCache[strings.TrimSpace(itemID)]
	if ent == nil {
		return PRDetail{}, false
	}
	return ent.detail, true
}

// VerifyAndSaveAccount 强制先调用平台 API 验证凭据有效后再经 secrets.seal 封存落盘。
func (s *Service) VerifyAndSaveAccount(ctx context.Context, host *pluginsdk.Host, draft AccountDraft) (Account, error) {
	return s.verifyAndSaveAccount(ctx, host, draft, false)
}

func (s *Service) verifyAndSaveAccount(
	ctx context.Context,
	host *pluginsdk.Host,
	draft AccountDraft,
	respectExplicitEnabled bool,
) (Account, error) {
	if !ValidPlatform(draft.Platform) {
		return Account{}, fmt.Errorf("%w: %q", ErrUnsupportedPlatform, draft.Platform)
	}
	base, err := NormalizeBaseURL(draft.Platform, draft.BaseURL)
	if err != nil {
		return Account{}, err
	}
	tok := strings.TrimSpace(draft.Token)
	existingID := strings.TrimSpace(draft.ID)
	var existing AccountView
	if existingID != "" {
		var ok bool
		existing, ok = s.store.Get(existingID)
		if !ok {
			return Account{}, ErrAccountNotFound
		}
	}
	if tok == "" {
		if existingID == "" {
			return Account{}, ErrTokenRequired
		}
		// 因为跨平台或跨来源复用旧密封令牌会导致凭据泄露到第三方实例，所以必须在 secrets.unseal 之前完成同平台与规范化来源核对。
		if existing.Platform != draft.Platform {
			return Account{}, ErrTokenOriginMismatch
		}
		oldOrigin, oldErr := canonicalAccountOrigin(existing.Platform, existing.BaseURL)
		newOrigin, newErr := canonicalAccountOrigin(draft.Platform, base)
		if oldErr != nil || newErr != nil || oldOrigin != newOrigin {
			return Account{}, ErrTokenOriginMismatch
		}
		_, oldTok, terr := s.store.TokenForEnabled(ctx, host, existingID)
		if terr != nil || oldTok == "" {
			return Account{}, ErrSavedTokenMissing
		}
		tok = oldTok
	}

	acct := Account{
		ID:       existingID,
		Platform: draft.Platform,
		BaseURL:  base,
		Label:    strings.TrimSpace(draft.Label),
		Enabled:  draft.Enabled,
	}
	if existingID == "" && !respectExplicitEnabled {
		acct.Enabled = true
	}

	cl, err := NewForgeClient(ClientOptions{
		Account: acct,
		Token:   tok,
		Host:    host,
	})
	if err != nil {
		return Account{}, err
	}
	ident, err := cl.Verify(ctx)
	if err != nil {
		if errors.Is(err, ErrUnauthorized) || errors.Is(err, ErrUnsafeTargetBlocked) ||
			errors.Is(err, ErrRedirectBlocked) || errors.Is(err, ErrRequestTimeout) {
			return Account{}, err
		}
		return Account{}, fmt.Errorf("credential verification failed: %s", RedactText(err.Error(), tok))
	}
	acct.Username = ident.Username
	acct.DisplayName = ident.DisplayName
	acct.AvatarURL = ident.AvatarURL

	// 仅在 Verify 成功后封存落盘；编辑且沿用旧令牌时传空 plainToken 保留原密文。
	saveToken := strings.TrimSpace(draft.Token)
	return s.store.Upsert(ctx, host, acct, saveToken)
}

// RefreshAll 与后台单飞刷新协调实现见 service_refresh.go。

const maxGitMetadataBytes = 256 * 1024

// QueryRepoHead 通过只读解析本地 .git 元数据（兼容普通仓库与 worktree）获取工作区 origin URL 与当前分支，
// 避免在非工具调用的 UI 生命周期中触发需要活跃 callId 的 workspace.git 能力校验失败。
func (s *Service) QueryRepoHead(_ context.Context, _ *pluginsdk.Host, cwd string) (RepoHeadInfo, bool) {
	info, ok := readLocalGitRepoHead(cwd)
	if !ok {
		return RepoHeadInfo{}, false
	}
	s.mu.Lock()
	s.repoHead = info
	s.mu.Unlock()
	return info, true
}

func readLocalGitRepoHead(cwd string) (RepoHeadInfo, bool) {
	gitDir, commonDir, ok := locateGitDirs(cwd)
	if !ok {
		return RepoHeadInfo{}, false
	}
	var info RepoHeadInfo
	if headRaw, err := readBoundedFile(filepath.Join(gitDir, "HEAD"), maxGitMetadataBytes); err == nil {
		info.Branch = parseGitHeadBranch(string(headRaw))
	}
	if cfgRaw, err := readBoundedFile(filepath.Join(commonDir, "config"), maxGitMetadataBytes); err == nil {
		info.OriginURL = parseGitConfigOriginURL(string(cfgRaw))
	}
	if info.OriginURL == "" && commonDir != gitDir {
		if cfgRaw, err := readBoundedFile(filepath.Join(gitDir, "config"), maxGitMetadataBytes); err == nil {
			info.OriginURL = parseGitConfigOriginURL(string(cfgRaw))
		}
	}
	if info.OriginURL == "" && info.Branch == "" {
		return RepoHeadInfo{}, false
	}
	return info, true
}

func locateGitDirs(cwd string) (gitDir, commonDir string, ok bool) {
	cur := strings.TrimSpace(cwd)
	if cur == "" {
		return "", "", false
	}
	abs, err := filepath.Abs(cur)
	if err != nil {
		return "", "", false
	}
	dir := filepath.Clean(abs)
	for {
		dotGit := filepath.Join(dir, ".git")
		st, statErr := os.Stat(dotGit)
		if statErr == nil {
			if st.IsDir() {
				return dotGit, resolveGitCommonDir(dotGit), true
			}
			if st.Mode().IsRegular() {
				raw, rerr := readBoundedFile(dotGit, 16*1024)
				if rerr != nil {
					return "", "", false
				}
				for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
					trimmed := strings.TrimSpace(line)
					if len(trimmed) >= 7 && strings.EqualFold(trimmed[:7], "gitdir:") {
						target := strings.TrimSpace(trimmed[7:])
						if target == "" {
							return "", "", false
						}
						if !filepath.IsAbs(target) {
							target = filepath.Join(dir, target)
						}
						target = filepath.Clean(target)
						return target, resolveGitCommonDir(target), true
					}
				}
				return "", "", false
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", "", false
		}
		dir = parent
	}
}

func resolveGitCommonDir(gitDir string) string {
	raw, err := readBoundedFile(filepath.Join(gitDir, "commondir"), 16*1024)
	if err != nil {
		return gitDir
	}
	rel := strings.TrimSpace(string(raw))
	if rel == "" {
		return gitDir
	}
	if filepath.IsAbs(rel) {
		return filepath.Clean(rel)
	}
	return filepath.Clean(filepath.Join(gitDir, rel))
}

func readBoundedFile(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxBytes))
}

func parseGitHeadBranch(content string) string {
	for _, rawLine := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if len(line) >= 4 && strings.EqualFold(line[:4], "ref:") {
			ref := strings.TrimSpace(line[4:])
			ref = strings.TrimPrefix(ref, "refs/heads/")
			return cleanGitBranch(ref)
		}
		return ""
	}
	return ""
}

func parseGitConfigOriginURL(content string) string {
	section := ""
	var originURL, fallbackURL string
	for _, rawLine := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		if !strings.HasPrefix(strings.ToLower(section), "remote ") {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(line[:eq]))
		if key != "url" {
			continue
		}
		val := strings.Trim(strings.TrimSpace(line[eq+1:]), `"'`)
		if _, _, valid := ParseGitRemote(val); !valid {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(strings.Trim(section[len("remote"):], ` "'`)), "origin") {
			originURL = val
			break
		}
		if fallbackURL == "" {
			fallbackURL = val
		}
	}
	if originURL != "" {
		return originURL
	}
	return fallbackURL
}

func cleanGitBranch(raw string) string {
	b := strings.TrimSpace(raw)
	if b == "" || b == "HEAD" {
		return ""
	}
	return b
}

// LoadDetailOptions 控制 Service.LoadDetail 的附属拉取范围与缓存强制刷新策略。
type LoadDetailOptions struct {
	IncludeDiff     bool
	IncludeComments bool
	ForceRefresh    bool
}

// LoadDetail 按指定已启用账号拉取单个 PR 的只读详情，并写入详情与单文件补丁分片缓存。
func (s *Service) LoadDetail(
	ctx context.Context,
	host *pluginsdk.Host,
	accountID, repo string,
	number int,
	opts LoadDetailOptions,
) (PRDetail, string, error) {
	itemID := MakePRItemID(accountID, repo, number)
	if !opts.ForceRefresh {
		s.mu.RLock()
		ent := s.detailCache[itemID]
		s.mu.RUnlock()
		if ent != nil && (!opts.IncludeDiff || ent.hasDiff) && (!opts.IncludeComments || ent.hasComments) {
			return ent.detail, ent.version, nil
		}
	}

	acct, tok, err := s.store.TokenForEnabled(ctx, host, accountID)
	if err != nil {
		return PRDetail{}, "", err
	}
	cl, err := NewForgeClient(ClientOptions{
		Account: acct,
		Token:   tok,
		Host:    host,
	})
	if err != nil {
		return PRDetail{}, "", err
	}
	detailOpts := PRDetailOptions{
		IncludeDiff:     opts.IncludeDiff,
		IncludeComments: opts.IncludeComments,
	}
	det, err := cl.GetPRDetail(ctx, repo, number, detailOpts)
	if err != nil {
		return PRDetail{}, "", errors.New(RedactText(err.Error(), tok))
	}

	// 保留列表快照中的分组标签，避免详情接口缺省覆盖三分组元数据。
	s.mu.RLock()
	if coord, ok := s.itemByID[itemID]; ok && len(coord.Summary.Groups) > 0 && len(det.Summary.Groups) == 0 {
		det.Summary.Groups = append([]PRGroup(nil), coord.Summary.Groups...)
	}
	s.mu.RUnlock()

	ver := detailVersionTag(det.Summary)
	s.storeDetailCache(itemID, det, ver, detailOpts)
	return det, ver, nil
}

// LoadFilePatch 按 itemId + filePath / patchRef 返回单文件补丁（优先命中分片缓存，未命中时按需拉取单文件）。
func (s *Service) LoadFilePatch(
	ctx context.Context,
	host *pluginsdk.Host,
	itemID, filePath, patchRef, wantVersion string,
) (DiffFile, string, bool, error) {
	coord, ok := s.ResolveItemCoord(itemID)
	if !ok {
		return DiffFile{}, "", false, fmt.Errorf("pull request %q not found", itemID)
	}
	cleanPath := strings.TrimPrefix(strings.TrimSpace(filePath), "./")

	s.mu.RLock()
	ent := s.detailCache[itemID]
	if ent != nil {
		if cleanPath == "" && patchRef != "" {
			cleanPath = ent.patchRefPath[patchRef]
		}
		if f, exists := ent.patches[cleanPath]; exists {
			versionMatch := wantVersion == "" || ent.version == "" || ent.version == wantVersion
			if versionMatch && (f.Patch != "" || f.Binary) {
				ver := ent.version
				s.mu.RUnlock()
				return f, ver, true, nil
			}
		}
	}
	s.mu.RUnlock()

	if cleanPath == "" {
		return DiffFile{}, "", false, errors.New("valid file path is required")
	}

	acct, tok, err := s.store.TokenForEnabled(ctx, host, coord.AccountID)
	if err != nil {
		return DiffFile{}, "", false, err
	}
	cl, err := NewForgeClient(ClientOptions{
		Account: acct,
		Token:   tok,
		Host:    host,
	})
	if err != nil {
		return DiffFile{}, "", false, err
	}
	file, err := cl.GetFilePatch(ctx, coord.RepoFullName, coord.Number, cleanPath)
	if err != nil {
		return DiffFile{}, "", false, errors.New(RedactText(err.Error(), tok))
	}
	file.Patch = RedactText(file.Patch, tok)

	ver := wantVersion
	s.mu.Lock()
	if cur := s.detailCache[itemID]; cur != nil {
		if cur.patches == nil {
			cur.patches = make(map[string]DiffFile)
		}
		cur.patches[cleanPath] = file
		if ver == "" {
			ver = cur.version
		}
	}
	s.mu.Unlock()
	if ver == "" {
		ver = detailVersionTag(coord.Summary)
	}
	return file, ver, false, nil
}

// SubmitReview 校验并向目标托管平台提交评论、批准或请求修改，并失效对应详情缓存。
func (s *Service) SubmitReview(ctx context.Context, host *pluginsdk.Host, sub ReviewSubmission) error {
	if err := ValidateReviewSubmission(sub); err != nil {
		return err
	}
	acct, tok, err := s.store.TokenForEnabled(ctx, host, sub.AccountID)
	if err != nil {
		return err
	}
	cl, err := NewForgeClient(ClientOptions{
		Account: acct,
		Token:   tok,
		Host:    host,
	})
	if err != nil {
		return err
	}
	var callErr error
	if sub.Action == ActionComment {
		callErr = cl.AddComment(ctx, sub.RepoFullName, sub.Number, sub.Body)
	} else {
		callErr = cl.SubmitReview(ctx, ReviewRequest{
			RepoFullName: sub.RepoFullName,
			Number:       sub.Number,
			Action:       sub.Action,
			Body:         sub.Body,
		})
	}
	if callErr != nil {
		return errors.New(RedactText(callErr.Error(), tok))
	}
	itemID := MakePRItemID(sub.AccountID, sub.RepoFullName, sub.Number)
	s.mu.Lock()
	delete(s.detailCache, itemID)
	s.mu.Unlock()
	return nil
}

// ResolveAccountIDForTool 为 read_pull_request 工具定位目标已启用账号 ID。
func (s *Service) ResolveAccountIDForTool(explicitID, repo string, number int) (string, error) {
	if id := strings.TrimSpace(explicitID); id != "" {
		v, ok := s.store.Get(id)
		if !ok {
			return "", ErrAccountNotFound
		}
		if !v.Enabled {
			return "", ErrAccountDisabled
		}
		return id, nil
	}
	s.mu.RLock()
	for _, it := range s.snapshot.Items {
		if strings.EqualFold(it.RepoFullName, strings.TrimSpace(repo)) && it.Number == number {
			id := it.AccountID
			s.mu.RUnlock()
			if v, ok := s.store.Get(id); ok && v.Enabled {
				return id, nil
			}
			s.mu.RLock()
			break
		}
	}
	s.mu.RUnlock()

	var enabled []AccountView
	for _, v := range s.store.List() {
		if v.Enabled {
			enabled = append(enabled, v)
		}
	}
	if len(enabled) == 1 {
		return enabled[0].ID, nil
	}
	if len(enabled) == 0 {
		return "", ErrNoEnabledAccounts
	}
	return "", ErrAmbiguousAccount
}

// ResolveItemCoord 按条目 itemId 解析 PR 坐标与已知摘要。
func (s *Service) ResolveItemCoord(itemID string) (prCoord, bool) {
	id := strings.TrimSpace(itemID)
	if id == "" {
		return prCoord{}, false
	}
	s.mu.RLock()
	if c, ok := s.itemByID[id]; ok {
		s.mu.RUnlock()
		return c, true
	}
	s.mu.RUnlock()

	acctID, repo, num, ok := parseCanonicalPRItemID(id)
	if !ok {
		return prCoord{}, false
	}
	return prCoord{
		AccountID:    acctID,
		RepoFullName: repo,
		Number:       num,
		Summary: PRSummary{
			AccountID:    acctID,
			RepoFullName: repo,
			Number:       num,
		},
	}, true
}

// InvalidateAccountCache 清理指定账号在内存中的快照与详情缓存（用于停用或删除账号后即时隔离）。
func (s *Service) InvalidateAccountCache(accountID string) {
	id := strings.TrimSpace(accountID)
	if id == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	s.accountRev++
	kept := make([]PRSummary, 0, len(s.snapshot.Items))
	for _, it := range s.snapshot.Items {
		if it.AccountID != id {
			kept = append(kept, it)
		}
	}
	s.snapshot.Items = kept
	delete(s.snapshot.AccountErrors, id)
	for itemID, coord := range s.itemByID {
		if coord.AccountID == id {
			delete(s.itemByID, itemID)
			delete(s.detailCache, itemID)
		}
	}
}

func (s *Service) storeDetailCache(itemID string, det PRDetail, ver string, opts PRDetailOptions) {
	patches := make(map[string]DiffFile, len(det.Diff.Files))
	refMap := make(map[string]string, len(det.Diff.Files))
	for i, f := range det.Diff.Files {
		patches[f.Path] = f
		refMap[makePatchRef(i, f.Path)] = f.Path
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.detailCache) >= maxDetailCacheEntries {
		var oldestKey string
		var oldestTime time.Time
		for k, v := range s.detailCache {
			if oldestKey == "" || v.fetchedAt.Before(oldestTime) {
				oldestKey = k
				oldestTime = v.fetchedAt
			}
		}
		if oldestKey != "" {
			delete(s.detailCache, oldestKey)
		}
	}
	s.detailCache[itemID] = &cachedPRDetail{
		detail:       det,
		version:      ver,
		hasDiff:      opts.IncludeDiff,
		hasComments:  opts.IncludeComments,
		fetchedAt:    s.clock(),
		patches:      patches,
		patchRefPath: refMap,
	}
	s.itemByID[itemID] = prCoord{
		AccountID:    det.Summary.AccountID,
		RepoFullName: det.Summary.RepoFullName,
		Number:       det.Summary.Number,
		Summary:      det.Summary,
	}
}
