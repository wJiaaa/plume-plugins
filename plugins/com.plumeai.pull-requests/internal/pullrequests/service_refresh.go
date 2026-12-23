// service_refresh.go 协调绑定插件生命周期的后台单飞聚合刷新、取消隔离、部分失败保旧与脱敏快照落盘。
package pullrequests

import (
	"context"
	"errors"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const backgroundRefreshTimeout = 45 * time.Second

type refreshFlight struct {
	accountRev uint64
	done       chan struct{}
	snap       Snapshot
	err        error
	mu         sync.Mutex
	detached   bool
}

// RefreshOptions 控制服务级单飞聚合刷新的并发合并与完成后钩子。
type RefreshOptions struct {
	// ForceNew 为 true 时跳过与旧刷新合并，强制启动新一轮远端拉取（用于手动刷新或账号变更）。
	ForceNew bool
	// OnComplete 在后台刷新成功提交新快照后异步执行（detached 表示期间曾有调用方因切页提前取消等待）。
	OnComplete func(ctx context.Context, snap Snapshot, detached bool)
}

// MarkSnapshotStale 标记当前内存快照已过期，确保下一次列表查询会触发远端刷新而不清空现有展示条目。
func (s *Service) MarkSnapshotStale() {
	s.mu.Lock()
	s.accountRev++
	s.snapshotStale = true
	s.mu.Unlock()
}

// NeedsInitialRefresh 报告当前是否需要阻塞或触发首次远端拉取（尚未成功拉过，或账号已变更且标记陈旧）。
func (s *Service) NeedsInitialRefresh() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snapshot.FetchedAt.IsZero() || s.snapshotStale
}

// RefreshOrJoin 发起或加入一个绑定插件生命周期 bgCtx 的单飞全账号刷新，并按 waitCtx 等待结果。
// 当调用方 UI 表面卸载取消 waitCtx 时，本次等待立即返回 waitCtx.Err()，但后台刷新继续跑完并更新快照，
// 避免用户切页反复掐断拉取或将内部取消写入 AccountErrors。
func (s *Service) RefreshOrJoin(
	waitCtx, bgCtx context.Context,
	host *pluginsdk.Host,
	opts RefreshOptions,
) (Snapshot, error) {
	if waitCtx == nil {
		waitCtx = context.Background()
	}
	if bgCtx == nil {
		bgCtx = context.Background()
	}
	if err := waitCtx.Err(); err != nil {
		return Snapshot{}, err
	}

	var flight *refreshFlight
	var startNew bool

	s.mu.Lock()
	curRev := s.accountRev
	if !opts.ForceNew && s.inFlight != nil && s.inFlight.accountRev == curRev {
		flight = s.inFlight
	} else {
		flight = &refreshFlight{
			accountRev: curRev,
			done:       make(chan struct{}),
		}
		s.inFlight = flight
		startNew = true
	}
	s.mu.Unlock()

	if startNew {
		// 因为后台刷新归属插件进程生命周期而非单个 UI 表面，所以基于 bgCtx 派生超时并在结束后按指针清理单飞槽位。
		go func(f *refreshFlight) {
			runCtx, cancel := context.WithTimeout(bgCtx, backgroundRefreshTimeout)
			defer cancel()

			snap, err := s.runRefresh(runCtx, host)

			s.mu.Lock()
			if s.inFlight == f {
				s.inFlight = nil
			}
			s.mu.Unlock()

			f.snap = snap
			f.err = err
			close(f.done)

			if err == nil && opts.OnComplete != nil && bgCtx.Err() == nil {
				f.mu.Lock()
				detached := f.detached
				f.mu.Unlock()
				opts.OnComplete(bgCtx, snap, detached)
			}
		}(flight)
	}

	select {
	case <-flight.done:
		return flight.snap, flight.err
	case <-waitCtx.Done():
		flight.mu.Lock()
		flight.detached = true
		flight.mu.Unlock()
		return Snapshot{}, waitCtx.Err()
	}
}

// RefreshAll 并发刷新全部已启用账号的 PR 列表（自动跳过已停用账号，取消绝不污染快照，单账号报错保留该账号旧条目）。
func (s *Service) RefreshAll(ctx context.Context, host *pluginsdk.Host) Snapshot {
	snap, err := s.runRefresh(ctx, host)
	if err != nil {
		return s.Snapshot()
	}
	return snap
}

func (s *Service) runRefresh(ctx context.Context, host *pluginsdk.Host) (Snapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}

	s.mu.Lock()
	s.refreshSeq++
	gen := s.refreshSeq
	startAccountRev := s.accountRev
	s.mu.Unlock()

	views := s.store.List()
	enabledViews := make([]AccountView, 0, len(views))
	enabledSet := make(map[string]bool, len(views))
	for _, v := range views {
		if v.Enabled {
			enabledViews = append(enabledViews, v)
			enabledSet[v.ID] = true
		}
	}

	type resItem struct {
		accountID string
		items     []PRSummary
		errText   string
		canceled  bool
	}
	results := make([]resItem, len(enabledViews))
	var wg sync.WaitGroup
	for i, view := range enabledViews {
		i, view := i, view
		wg.Add(1)
		go func() {
			defer wg.Done()
			acct, tok, err := s.store.TokenForEnabled(ctx, host, view.ID)
			if err != nil {
				if isCanceledError(err) || ctx.Err() != nil {
					results[i] = resItem{accountID: view.ID, canceled: true}
					return
				}
				results[i] = resItem{accountID: view.ID, errText: formatSnapshotAccountError(err)}
				return
			}
			cl, err := NewForgeClient(ClientOptions{
				Account: acct,
				Token:   tok,
				Host:    host,
			})
			if err != nil {
				results[i] = resItem{accountID: view.ID, errText: formatSnapshotAccountError(err, tok)}
				return
			}
			list, err := cl.ListPRs(ctx, acct.Username)
			if err != nil {
				if isCanceledError(err) || ctx.Err() != nil {
					results[i] = resItem{accountID: view.ID, canceled: true}
					return
				}
				results[i] = resItem{accountID: view.ID, errText: formatSnapshotAccountError(err, tok)}
				return
			}
			results[i] = resItem{accountID: view.ID, items: list}
		}()
	}
	wg.Wait()

	// 因为上下文取消属于宿主切页或进程停机信号而非远端账号故障，所以被取消时严禁覆写快照或写入 AccountErrors。
	if ctx.Err() != nil {
		return Snapshot{}, ctx.Err()
	}

	var all []PRSummary
	errs := make(map[string]string)
	failedAccounts := make(map[string]bool)
	anyCanceledOnly := false
	for _, r := range results {
		if r.canceled {
			anyCanceledOnly = true
			failedAccounts[r.accountID] = true
			continue
		}
		if r.errText != "" {
			errs[r.accountID] = r.errText
			failedAccounts[r.accountID] = true
			continue
		}
		all = append(all, r.items...)
	}
	if anyCanceledOnly && len(all) == 0 && len(errs) == 0 && len(enabledViews) > 0 {
		return Snapshot{}, context.Canceled
	}

	var (
		committed    bool
		itemsToCache []PRSummary
		fetchedAt    time.Time
	)
	s.mu.Lock()
	if gen >= s.snapshotGen {
		// 对本次拉取临时报错的仍启用账号，保留其在旧快照中的已有条目，避免一次网络抖动把列表闪空。
		if len(failedAccounts) > 0 && len(s.snapshot.Items) > 0 {
			for _, old := range s.snapshot.Items {
				if failedAccounts[old.AccountID] && enabledSet[old.AccountID] {
					all = append(all, old)
				}
			}
		}
		updated := DiffUpdatedKeys(s.snapshot.Items, all)
		fetchedAt = s.clock()
		s.snapshot = Snapshot{
			Items:         all,
			AccountErrors: errs,
			FetchedAt:     fetchedAt,
			UpdatedKeys:   updated,
		}
		s.snapshotGen = gen
		if s.accountRev == startAccountRev {
			s.snapshotStale = false
		}
		for _, item := range all {
			id := MakePRItemID(item.AccountID, item.RepoFullName, item.Number)
			s.itemByID[id] = prCoord{
				AccountID:    item.AccountID,
				RepoFullName: item.RepoFullName,
				Number:       item.Number,
				Summary:      item,
			}
		}
		committed = true
		itemsToCache = append([]PRSummary(nil), all...)
	}
	s.mu.Unlock()

	if committed && ctx.Err() == nil {
		// 快照缓存写入失败不影响本次已成功刷新的内存结果。
		_ = s.store.SaveSnapshotCache(ctx, host, itemsToCache, fetchedAt)
	}

	if len(errs) == 0 && len(enabledViews) > 0 && ctx.Err() == nil {
		activeKeys := make(map[string]bool, len(all))
		for _, item := range all {
			activeKeys[item.Key()] = true
		}
		// 全账号刷新无报错时按最新全量快照剪枝过期已读键，剪枝失败不覆盖已刷新列表。
		_ = s.store.PruneReadState(ctx, host, activeKeys)
	}
	return s.Snapshot(), nil
}

// hydrateCachedSnapshot 在插件启动加载 Store 后把 KV 中持久化且仍属启用账号的 PR 摘要注入内存快照。
func (s *Service) hydrateCachedSnapshot(items []PRSummary, fetchedAt time.Time) {
	if len(items) == 0 && fetchedAt.IsZero() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.snapshot.FetchedAt.IsZero() || len(s.snapshot.Items) > 0 {
		return
	}
	s.snapshot = Snapshot{
		Items:         append([]PRSummary(nil), items...),
		AccountErrors: map[string]string{},
		FetchedAt:     fetchedAt,
		UpdatedKeys:   map[string]bool{},
	}
	for _, item := range items {
		id := MakePRItemID(item.AccountID, item.RepoFullName, item.Number)
		s.itemByID[id] = prCoord{
			AccountID:    item.AccountID,
			RepoFullName: item.RepoFullName,
			Number:       item.Number,
			Summary:      item,
		}
	}
}

// PersistSnapshotCache 将当前内存快照中的剩余有效条目同步回写到 KV 缓存（用于账号停用或删除后清除旧缓存）。
func (s *Service) PersistSnapshotCache(ctx context.Context, host *pluginsdk.Host) {
	snap := s.Snapshot()
	// 停用/删除账号后清理持久化快照缓存属于最佳努力同步，不影响已完成的主账号变更。
	_ = s.store.SaveSnapshotCache(ctx, host, snap.Items, snap.FetchedAt)
}

func isCanceledError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return true
	}
	var perr *pluginapi.Error
	if errors.As(err, &perr) && perr.Code == pluginapi.CodeCancelled {
		return true
	}
	var uerr *url.Error
	if errors.As(err, &uerr) && uerr.Err != nil {
		return isCanceledError(uerr.Err)
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "context canceled") || strings.Contains(low, "request cancelled")
}

func isDeadlineError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var perr *pluginapi.Error
	if errors.As(err, &perr) && perr.Code == pluginapi.CodeDeadlineExceeded {
		return true
	}
	var uerr *url.Error
	if errors.As(err, &uerr) && uerr.Err != nil {
		return isDeadlineError(uerr.Err)
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "deadline exceeded") || strings.Contains(low, "timed out")
}

func sanitizeSnapshotCacheItems(items []PRSummary, maxItems int) []PRSummary {
	if len(items) == 0 {
		return nil
	}
	cp := make([]PRSummary, len(items))
	copy(cp, items)
	sort.SliceStable(cp, func(i, j int) bool {
		if !cp[i].UpdatedAt.Equal(cp[j].UpdatedAt) {
			return cp[i].UpdatedAt.After(cp[j].UpdatedAt)
		}
		return cp[i].Key() < cp[j].Key()
	})
	if maxItems > 0 && len(cp) > maxItems {
		cp = cp[:maxItems]
	}
	for i := range cp {
		cp[i].Title = RedactText(cp[i].Title)
		cp[i].RepoFullName = RedactText(cp[i].RepoFullName)
		cp[i].Author = RedactText(cp[i].Author)
		cp[i].HeadBranch = RedactText(cp[i].HeadBranch)
		cp[i].BaseBranch = RedactText(cp[i].BaseBranch)
		cp[i].AccountLabel = RedactText(cp[i].AccountLabel)
	}
	return cp
}
