// store.go 实现基于插件 KV 与 secrets.seal/unseal 的代码托管账号元数据、加密 PAT 与已读状态持久化。
package pullrequests

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	accountsKVKey          = "accounts"
	readStateKVKey         = "read_state"
	snapshotCacheKVKey     = "snapshot_cache"
	sealedTokenKVPrefix    = "sealed_token:"
	maxCachedSnapshotItems = 200
)

type accountsKVDoc struct {
	Version  int       `json:"version"`
	Accounts []Account `json:"accounts"`
}

type readStateKVDoc struct {
	Version int               `json:"version"`
	ReadSig map[string]string `json:"readSig"`
}

type snapshotCacheKVDoc struct {
	Version   int         `json:"version"`
	FetchedAt time.Time   `json:"fetchedAt,omitempty"`
	Items     []PRSummary `json:"items,omitempty"`
}

// SealedTokenKey 返回指定账号加密 PAT 在插件 KV 中的存储键名。
func SealedTokenKey(accountID string) string {
	return sealedTokenKVPrefix + strings.TrimSpace(accountID)
}

// Store 并发安全地管理托管账号非敏感元数据、经宿主 secrets.seal 加密的不透明令牌密文与 PR 已读签名。
// 锁序：writeMu（串行化 KV 写盘）-> mu（保护内存切片与映射），严禁持 mu 发起跨通道 RPC。
type Store struct {
	writeMu sync.Mutex
	mu      sync.RWMutex

	clock           func() time.Time
	accounts        []Account
	sealedTokens    map[string]string // accountID -> 不透明密文串（绝不存明文）
	readSig         map[string]string // prKey -> PRReadSignature
	cachedItems     []PRSummary
	cachedFetchedAt time.Time
}

// NewStore 构造空的内存 Store，调用 Load 从宿主 KV 加载历史账号与已读状态。
func NewStore(clock func() time.Time) *Store {
	if clock == nil {
		clock = time.Now
	}
	return &Store{
		clock:        clock,
		sealedTokens: make(map[string]string),
		readSig:      make(map[string]string),
	}
}

// Load 从宿主插件 KV 读取账号清单、对应密文句柄与已读状态（启动期零 secrets.unseal 调用）。
func (s *Store) Load(ctx context.Context, host *pluginsdk.Host) error {
	if host == nil {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	var loadedAccounts []Account
	if raw, found, err := host.Store().Get(ctx, accountsKVKey); err == nil && found && len(bytes.TrimSpace(raw)) > 0 {
		var doc accountsKVDoc
		if json.Unmarshal(raw, &doc) == nil {
			loadedAccounts = doc.Accounts
		}
	}

	sealedMap := make(map[string]string, len(loadedAccounts))
	for _, acct := range loadedAccounts {
		id := strings.TrimSpace(acct.ID)
		if id == "" {
			continue
		}
		if raw, found, err := host.Store().Get(ctx, SealedTokenKey(id)); err == nil && found && len(bytes.TrimSpace(raw)) > 0 {
			var sealed string
			if json.Unmarshal(raw, &sealed) == nil && strings.TrimSpace(sealed) != "" {
				sealedMap[id] = strings.TrimSpace(sealed)
			}
		}
	}

	loadedRead := make(map[string]string)
	if raw, found, err := host.Store().Get(ctx, readStateKVKey); err == nil && found && len(bytes.TrimSpace(raw)) > 0 {
		var doc readStateKVDoc
		if json.Unmarshal(raw, &doc) == nil {
			for k, v := range doc.ReadSig {
				if strings.TrimSpace(k) != "" && strings.TrimSpace(v) != "" {
					loadedRead[k] = v
				}
			}
		}
	}

	enabledSet := make(map[string]bool, len(loadedAccounts))
	for _, acct := range loadedAccounts {
		if acct.Enabled {
			enabledSet[strings.TrimSpace(acct.ID)] = true
		}
	}

	var (
		loadedCachedItems     []PRSummary
		loadedCachedFetchedAt time.Time
	)
	if raw, found, err := host.Store().Get(ctx, snapshotCacheKVKey); err == nil && found && len(bytes.TrimSpace(raw)) > 0 {
		var doc snapshotCacheKVDoc
		if json.Unmarshal(raw, &doc) == nil && doc.Version == 1 {
			for _, it := range doc.Items {
				if enabledSet[strings.TrimSpace(it.AccountID)] {
					loadedCachedItems = append(loadedCachedItems, it)
				}
			}
			if len(enabledSet) > 0 && !doc.FetchedAt.IsZero() {
				loadedCachedFetchedAt = doc.FetchedAt
			}
		}
	}

	s.mu.Lock()
	s.accounts = loadedAccounts
	s.sealedTokens = sealedMap
	s.readSig = loadedRead
	s.cachedItems = loadedCachedItems
	s.cachedFetchedAt = loadedCachedFetchedAt
	s.mu.Unlock()
	return nil
}

// CachedSnapshot 返回从 KV 恢复或最近落盘的脱敏 PR 摘要快照副本及权威拉取时间。
func (s *Store) CachedSnapshot() ([]PRSummary, time.Time) {
	if s == nil {
		return nil, time.Time{}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]PRSummary(nil), s.cachedItems...), s.cachedFetchedAt
}

// SaveSnapshotCache 将最新脱敏 PR 摘要快照原子持久化至插件 KV，实现冷启动秒开（SWR）。
func (s *Store) SaveSnapshotCache(ctx context.Context, host *pluginsdk.Host, items []PRSummary, fetchedAt time.Time) error {
	if s == nil {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	sanitized := sanitizeSnapshotCacheItems(items, maxCachedSnapshotItems)
	doc := snapshotCacheKVDoc{
		Version:   1,
		FetchedAt: fetchedAt.UTC(),
		Items:     sanitized,
	}
	if host != nil {
		if len(sanitized) == 0 && fetchedAt.IsZero() {
			if err := host.Store().Delete(ctx, snapshotCacheKVKey); err != nil {
				return err
			}
		} else if err := host.Store().Set(ctx, snapshotCacheKVKey, doc); err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.cachedItems = sanitized
	s.cachedFetchedAt = doc.FetchedAt
	s.mu.Unlock()
	return nil
}

// List 返回所有账号的安全只读视图（仅标注 HasToken，零明文且零密文回显）。
func (s *Store) List() []AccountView {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]AccountView, 0, len(s.accounts))
	for _, a := range s.accounts {
		out = append(out, AccountView{
			Account:  a,
			HasToken: strings.TrimSpace(s.sealedTokens[a.ID]) != "",
		})
	}
	return out
}

// Get 返回单个账号的安全只读视图。
func (s *Store) Get(accountID string) (AccountView, bool) {
	id := strings.TrimSpace(accountID)
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, a := range s.accounts {
		if a.ID == id {
			return AccountView{
				Account:  a,
				HasToken: strings.TrimSpace(s.sealedTokens[a.ID]) != "",
			}, true
		}
	}
	return AccountView{}, false
}

// TokenForEnabled 仅在账号处于启用态时按需经宿主 secrets.unseal 解密 PAT；
// 已停用账号直接返回 ErrAccountDisabled，严禁触发任何解密 RPC。
func (s *Store) TokenForEnabled(ctx context.Context, host *pluginsdk.Host, accountID string) (Account, string, error) {
	id := strings.TrimSpace(accountID)
	s.mu.RLock()
	var (
		acct   Account
		found  bool
		sealed string
	)
	for _, a := range s.accounts {
		if a.ID == id {
			acct = a
			found = true
			sealed = strings.TrimSpace(s.sealedTokens[id])
			break
		}
	}
	s.mu.RUnlock()

	if !found {
		return Account{}, "", ErrAccountNotFound
	}
	if !acct.Enabled {
		return acct, "", ErrAccountDisabled
	}
	if sealed == "" || host == nil {
		return acct, "", ErrTokenUnavailable
	}

	plain, err := host.Secrets().Unseal(ctx, sealed)
	if err != nil {
		var perr *pluginapi.Error
		if errors.As(err, &perr) && perr.Code == pluginapi.CodePermissionDenied &&
			!strings.Contains(strings.ToLower(perr.Message), "is not granted") {
			// 因为主密钥变更或缺失导致解封失败时宿主统一返回 CodePermissionDenied，所以包装为需重填 PAT 的可操作错误。
			return acct, "", fmt.Errorf("%w: %w", ErrTokenUnavailable, ErrTokenUndecryptable)
		}
		return acct, "", fmt.Errorf("%w: %s", ErrTokenUnavailable, RedactText(err.Error(), sealed))
	}
	tok := strings.TrimSpace(plain)
	if tok == "" {
		return acct, "", ErrTokenUnavailable
	}
	return acct, tok, nil
}

// Upsert 保存或更新账号元数据与可选新 PAT：
// 当 plainToken 非空时先经宿主 secrets.seal 加密为不透明密文写入独立 KV 键，再落盘账号元数据。
func (s *Store) Upsert(ctx context.Context, host *pluginsdk.Host, acct Account, plainToken string) (Account, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	now := s.clock().UTC()
	acct.ID = strings.TrimSpace(acct.ID)
	if acct.ID == "" {
		acct.ID = newAccountID()
	}
	acct.Label = strings.TrimSpace(acct.Label)
	acct.Username = strings.TrimSpace(acct.Username)
	acct.DisplayName = strings.TrimSpace(acct.DisplayName)
	acct.AvatarURL = strings.TrimSpace(acct.AvatarURL)

	s.mu.RLock()
	idx := -1
	next := make([]Account, len(s.accounts))
	copy(next, s.accounts)
	for i := range next {
		if next[i].ID == acct.ID {
			idx = i
			break
		}
	}
	existingSealed := s.sealedTokens[acct.ID]
	s.mu.RUnlock()

	if idx >= 0 {
		acct.CreatedAt = next[idx].CreatedAt
		next[idx] = acct
	} else {
		acct.CreatedAt = now
		next = append(next, acct)
	}
	acct.UpdatedAt = now
	if idx >= 0 {
		next[idx].UpdatedAt = now
	} else {
		next[len(next)-1].UpdatedAt = now
	}

	tok := strings.TrimSpace(plainToken)
	finalSealed := existingSealed
	if tok != "" {
		if host == nil {
			return Account{}, ErrTokenUnavailable
		}
		sealed, err := host.Secrets().Seal(ctx, tok)
		if err != nil {
			return Account{}, fmt.Errorf("failed to seal token: %s", RedactText(err.Error(), tok))
		}
		sealed = strings.TrimSpace(sealed)
		if sealed == "" || sealed == tok {
			return Account{}, fmt.Errorf("%w: host returned empty or unencrypted ciphertext", ErrTokenUnavailable)
		}
		if err := host.Store().Set(ctx, SealedTokenKey(acct.ID), sealed); err != nil {
			return Account{}, fmt.Errorf("failed to persist encrypted token: %s", RedactText(err.Error(), tok, sealed))
		}
		finalSealed = sealed
	}

	if host != nil {
		if err := host.Store().Set(ctx, accountsKVKey, accountsKVDoc{Version: 1, Accounts: next}); err != nil {
			// 因为账号清单落盘失败时不能遗留孤立或被覆盖的新密文键，所以此处做最佳努力回滚以保持 KV 与内存一致。
			if tok != "" {
				if existingSealed != "" {
					_ = host.Store().Set(ctx, SealedTokenKey(acct.ID), existingSealed)
				} else {
					_ = host.Store().Delete(ctx, SealedTokenKey(acct.ID))
				}
			}
			return Account{}, fmt.Errorf("failed to save account list: %s", RedactText(err.Error(), tok))
		}
	}

	s.mu.Lock()
	s.accounts = next
	if finalSealed != "" {
		s.sealedTokens[acct.ID] = finalSealed
	}
	s.mu.Unlock()
	return acct, nil
}

// SetEnabled 切换账号启停态（停用时仅暂停令牌读取，保留 KV 密文不删除）。
func (s *Store) SetEnabled(ctx context.Context, host *pluginsdk.Host, accountID string, enabled bool) (Account, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	id := strings.TrimSpace(accountID)
	s.mu.RLock()
	idx := -1
	next := make([]Account, len(s.accounts))
	copy(next, s.accounts)
	for i := range next {
		if next[i].ID == id {
			idx = i
			break
		}
	}
	s.mu.RUnlock()

	if idx < 0 {
		return Account{}, ErrAccountNotFound
	}
	next[idx].Enabled = enabled
	next[idx].UpdatedAt = s.clock().UTC()

	if host != nil {
		if err := host.Store().Set(ctx, accountsKVKey, accountsKVDoc{Version: 1, Accounts: next}); err != nil {
			return Account{}, err
		}
	}

	s.mu.Lock()
	s.accounts = next
	s.mu.Unlock()
	return next[idx], nil
}

// Delete 移除账号元数据并同步删除 KV 中对应的密文令牌键。
func (s *Store) Delete(ctx context.Context, host *pluginsdk.Host, accountID string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	id := strings.TrimSpace(accountID)
	s.mu.RLock()
	idx := -1
	for i := range s.accounts {
		if s.accounts[i].ID == id {
			idx = i
			break
		}
	}
	var next []Account
	var existingSealed string
	if idx >= 0 {
		next = make([]Account, 0, len(s.accounts)-1)
		next = append(next, s.accounts[:idx]...)
		next = append(next, s.accounts[idx+1:]...)
		existingSealed = s.sealedTokens[id]
	}
	s.mu.RUnlock()

	if idx < 0 {
		return ErrAccountNotFound
	}

	if host != nil {
		if err := host.Store().Delete(ctx, SealedTokenKey(id)); err != nil {
			return err
		}
		if err := host.Store().Set(ctx, accountsKVKey, accountsKVDoc{Version: 1, Accounts: next}); err != nil {
			// 因为清单删除失败时账号仍在内存与 KV 中保留，所以恢复原密文键避免出现无令牌坏态。
			if existingSealed != "" {
				_ = host.Store().Set(ctx, SealedTokenKey(id), existingSealed)
			}
			return err
		}
	}

	s.mu.Lock()
	s.accounts = next
	delete(s.sealedTokens, id)
	s.mu.Unlock()
	return nil
}

// IsUnread 报告指定 PR 当前是否存在尚未查看的更新（未读过或签名相对上次已读发生变化）。
func (s *Store) IsUnread(pr PRSummary) bool {
	if s == nil {
		return false
	}
	key := strings.TrimSpace(pr.Key())
	if key == "" {
		return false
	}
	s.mu.RLock()
	seen := s.readSig[key]
	s.mu.RUnlock()
	return seen != PRReadSignature(pr)
}

// MarkRead 将指定 PR 当前版本签名标记为已读并持久化到插件 KV。
func (s *Store) MarkRead(ctx context.Context, host *pluginsdk.Host, pr PRSummary) error {
	return s.updateReadState(ctx, host, pr.Key(), PRReadSignature(pr), true)
}

// MarkUnread 将指定 PR 标记为未读（移除其已读签名）并持久化到插件 KV。
func (s *Store) MarkUnread(ctx context.Context, host *pluginsdk.Host, pr PRSummary) error {
	return s.updateReadState(ctx, host, pr.Key(), "", false)
}

// ToggleRead 切换指定 PR 的已读/未读状态并返回切换后的未读标记。
func (s *Store) ToggleRead(ctx context.Context, host *pluginsdk.Host, pr PRSummary) (bool, error) {
	if s.IsUnread(pr) {
		if err := s.MarkRead(ctx, host, pr); err != nil {
			return true, err
		}
		return false, nil
	}
	if err := s.MarkUnread(ctx, host, pr); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) updateReadState(ctx context.Context, host *pluginsdk.Host, prKey, sig string, markRead bool) error {
	key := strings.TrimSpace(prKey)
	if key == "" {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.mu.RLock()
	cur, existed := s.readSig[key]
	if (markRead && cur == sig) || (!markRead && !existed) {
		s.mu.RUnlock()
		return nil
	}
	cp := make(map[string]string, len(s.readSig)+1)
	for k, v := range s.readSig {
		cp[k] = v
	}
	s.mu.RUnlock()

	if markRead {
		cp[key] = sig
	} else {
		delete(cp, key)
	}
	if host != nil {
		if err := host.Store().Set(ctx, readStateKVKey, readStateKVDoc{Version: 1, ReadSig: cp}); err != nil {
			return err
		}
	}

	s.mu.Lock()
	s.readSig = cp
	s.mu.Unlock()
	return nil
}

// PruneReadState 剪枝已不在当前全量快照中的历史 PR 已读键，避免 KV 持续膨胀。
func (s *Store) PruneReadState(ctx context.Context, host *pluginsdk.Host, activeKeys map[string]bool) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.mu.RLock()
	changed := false
	for k := range s.readSig {
		if !activeKeys[k] {
			changed = true
			break
		}
	}
	if !changed {
		s.mu.RUnlock()
		return nil
	}
	cp := make(map[string]string, len(s.readSig))
	for k, v := range s.readSig {
		if activeKeys[k] {
			cp[k] = v
		}
	}
	s.mu.RUnlock()

	if host != nil {
		if err := host.Store().Set(ctx, readStateKVKey, readStateKVDoc{Version: 1, ReadSig: cp}); err != nil {
			return err
		}
	}

	s.mu.Lock()
	s.readSig = cp
	s.mu.Unlock()
	return nil
}

func newAccountID() string {
	var b [8]byte
	// crypto/rand 在支持的平台上恒成功，此处无失败分支需要处理。
	_, _ = rand.Read(b[:])
	return "acc-" + hex.EncodeToString(b[:])
}
