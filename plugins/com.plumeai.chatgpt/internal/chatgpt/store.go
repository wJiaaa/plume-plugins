// store.go 定义插件加密凭据存储抽象与基于 pluginsdk.Host（store.* + secrets.*）的默认实现，
// 提供 OAuth 状态与加密刷新检查点的互斥加载、原子落盘、v1 兼容归一化与按世代隔离的元数据更新。
package chatgpt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const defaultStoreTimeout = 10 * time.Second

// SecretStore 抽象插件私有 KV 存储与宿主隔离密钥库加解密能力。
type SecretStore interface {
	Get(ctx context.Context, key string) (json.RawMessage, bool, error)
	Set(ctx context.Context, key string, value any) error
	Delete(ctx context.Context, key string) error
	Seal(ctx context.Context, plaintext string) (string, error)
	Unseal(ctx context.Context, sealed string) (string, error)
}

type hostSecretStore struct {
	host *pluginsdk.Host
}

func newHostSecretStore(host *pluginsdk.Host) SecretStore {
	return &hostSecretStore{host: host}
}

func (s *hostSecretStore) Get(ctx context.Context, key string) (json.RawMessage, bool, error) {
	if s == nil || s.host == nil {
		return nil, false, errors.New("plugin host is not initialized")
	}
	return s.host.Store().Get(ctx, key)
}

func (s *hostSecretStore) Set(ctx context.Context, key string, value any) error {
	if s == nil || s.host == nil {
		return errors.New("plugin host is not initialized")
	}
	return s.host.Store().Set(ctx, key, value)
}

func (s *hostSecretStore) Delete(ctx context.Context, key string) error {
	if s == nil || s.host == nil {
		return errors.New("plugin host is not initialized")
	}
	return s.host.Store().Delete(ctx, key)
}

func (s *hostSecretStore) Seal(ctx context.Context, plaintext string) (string, error) {
	if s == nil || s.host == nil {
		return "", errors.New("plugin host is not initialized")
	}
	return s.host.Secrets().Seal(ctx, plaintext)
}

func (s *hostSecretStore) Unseal(ctx context.Context, sealed string) (string, error) {
	if s == nil || s.host == nil {
		return "", errors.New("plugin host is not initialized")
	}
	return s.host.Secrets().Unseal(ctx, sealed)
}

func ensureStoreCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, defaultStoreTimeout)
}

// SetStore 绑定运行期加密存储后端（通常在 pluginsdk OnStarted 收到 Host 后注入）。
func (m *OAuthManager) SetStore(store SecretStore) {
	m.stateMu.Lock()
	m.store = store
	m.stateMu.Unlock()
}

// AuthGen 返回当前连接世代号，用于异步模型同步提交前核对连接归属，防止换号后旧同步覆盖新目录。
func (m *OAuthManager) AuthGen() uint64 {
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	return m.authGen
}

// Load 读取并解密已持久化的 ChatGPT 凭据状态；未连接时返回当前元数据与 false。
func (m *OAuthManager) Load(ctx context.Context) (AuthState, bool, error) {
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	return m.loadLocked(ctx)
}

// SaveState 将状态中的敏感令牌加密后写入插件隔离存储并递增状态世代号。
func (m *OAuthManager) SaveState(ctx context.Context, st AuthState) error {
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	if st.Status == "" {
		if st.HasValidClientID() && (st.AccessToken != "" || st.RefreshToken != "" || st.PendingRefresh != nil) {
			st.Status = StatusConnected
		} else {
			st.Status = StatusDisconnected
		}
	}
	if err := m.saveStateLocked(ctx, st); err != nil {
		return err
	}
	m.authGen++
	return nil
}

// UpdateMetadata 在 stateMu 保护下原子更新非凭据元数据（名称、启停、模型列表），
// 绝不覆写并发单飞刷新或换号写入的最新令牌、client_id、状态机字段与账号声明。
func (m *OAuthManager) UpdateMetadata(ctx context.Context, mutate func(*AuthState) bool) (bool, error) {
	return m.updateMetadataWithGen(ctx, false, 0, mutate)
}

// UpdateModelsIfGen 仅在连接世代仍等于 expectedGen 且归属同一账号主体时提交模型目录变更，
// 防止后台自动同步或慢速手动同步在换号/断开后覆写新连接的模型列表。
func (m *OAuthManager) UpdateModelsIfGen(ctx context.Context, expectedGen uint64, mutate func(*AuthState) bool) (bool, error) {
	return m.updateMetadataWithGen(ctx, true, expectedGen, mutate)
}

func (m *OAuthManager) updateMetadataWithGen(
	ctx context.Context,
	checkGen bool,
	expectedGen uint64,
	mutate func(*AuthState) bool,
) (bool, error) {
	m.stateMu.Lock()
	defer m.stateMu.Unlock()

	if checkGen && m.authGen != expectedGen {
		return false, nil
	}
	st, connected, err := m.loadLocked(ctx)
	if err != nil {
		return false, err
	}
	if !connected {
		return false, ErrOAuthInvalidToken
	}

	origStatus := st.Status
	origHost, origClient := st.AgentHostID, st.ClientID
	origPendingClient, origPendingMode, origPendingHost := st.PendingClientID, st.PendingAuthMode, st.PendingHostID
	origAccess, origRefresh := st.AccessToken, st.RefreshToken
	origExp, origTTL, origEarliest := st.ExpiresAt, st.TTLSeconds, st.EarliestRefreshAt
	origScopes := slices.Clone(st.Scopes)
	origSub, origName, origEmail, origWS := st.AccountSub, st.AccountName, st.AccountEmail, st.WorkspaceID
	origRevoke, origTokenURL := st.RevokeURL, st.TokenURL
	origPendingRefresh := clonePendingRefresh(st.PendingRefresh)

	if !mutate(&st) {
		return false, nil
	}

	st.Status = origStatus
	st.AgentHostID, st.ClientID = origHost, origClient
	st.PendingClientID, st.PendingAuthMode, st.PendingHostID = origPendingClient, origPendingMode, origPendingHost
	st.AccessToken, st.RefreshToken = origAccess, origRefresh
	st.ExpiresAt, st.TTLSeconds, st.EarliestRefreshAt = origExp, origTTL, origEarliest
	st.Scopes = origScopes
	st.AccountSub, st.AccountName, st.AccountEmail, st.WorkspaceID = origSub, origName, origEmail, origWS
	st.RevokeURL, st.TokenURL = origRevoke, origTokenURL
	st.PendingRefresh = origPendingRefresh

	if err := m.saveStateLocked(ctx, st); err != nil {
		return false, err
	}
	return true, nil
}

func (m *OAuthManager) loadLocked(ctx context.Context) (AuthState, bool, error) {
	if m.store == nil {
		return AuthState{}, false, errors.New("oauth secret store is not configured")
	}
	sctx, cancel := ensureStoreCtx(ctx)
	defer cancel()

	raw, found, err := m.store.Get(sctx, authStoreKey)
	if err != nil {
		return AuthState{}, false, err
	}
	if !found || len(bytes.TrimSpace(raw)) == 0 {
		return AuthState{Status: StatusDisconnected}, false, nil
	}

	var disk authDisk
	if err := json.Unmarshal(raw, &disk); err != nil {
		return AuthState{}, false, err
	}
	st := AuthState{
		Status:            disk.Status,
		AgentHostID:       strings.TrimSpace(disk.AgentHostID),
		ClientID:          strings.TrimSpace(disk.ClientID),
		PendingClientID:   strings.TrimSpace(disk.PendingClientID),
		PendingAuthMode:   disk.PendingAuthMode,
		PendingHostID:     strings.TrimSpace(disk.PendingHostID),
		ExpiresAt:         disk.ExpiresAt,
		TTLSeconds:        disk.TTLSeconds,
		EarliestRefreshAt: disk.EarliestRefreshAt,
		Scopes:            slices.Clone(disk.Scopes),
		AccountSub:        strings.TrimSpace(disk.AccountSub),
		AccountName:       strings.TrimSpace(disk.AccountName),
		AccountEmail:      strings.TrimSpace(disk.AccountEmail),
		WorkspaceID:       strings.TrimSpace(disk.WorkspaceID),
		RevokeURL:         strings.TrimSpace(disk.RevokeURL),
		TokenURL:          strings.TrimSpace(disk.TokenURL),
		Name:              disk.Name,
		Enabled:           disk.Enabled,
		Models:            disk.Models,
		ModelsInitialized: disk.ModelsInitialized || len(disk.Models) > 0,
	}
	if disk.SealedAccessToken != "" {
		plain, uerr := m.store.Unseal(sctx, disk.SealedAccessToken)
		if uerr != nil {
			return AuthState{}, false, uerr
		}
		st.AccessToken = plain
	}
	if disk.SealedRefreshToken != "" {
		plain, uerr := m.store.Unseal(sctx, disk.SealedRefreshToken)
		if uerr != nil {
			return AuthState{}, false, uerr
		}
		st.RefreshToken = plain
	}
	if disk.PendingRefresh != nil {
		pr, perr := m.unsealPendingRefreshLocked(sctx, disk.PendingRefresh)
		if perr != nil {
			return AuthState{}, false, perr
		}
		st.PendingRefresh = pr
	}

	// 读取边界单次归一化 v1 旧盘面与缺失状态字段，确保内存态全程满足状态机约束。
	if disk.Version <= 1 {
		if st.HasValidClientID() && (st.AccessToken != "" || st.RefreshToken != "") {
			st.Status = StatusConnected
			if len(st.Scopes) == 0 {
				st.Scopes = []string{chatGPTSharingScope}
			}
		} else {
			st.Status = StatusDisconnected
		}
	} else {
		switch st.Status {
		case StatusConnected, StatusDisconnected, StatusReauthRequired:
		default:
			st.Status = StatusDisconnected
		}
	}
	if !isValidIssuedClientID(st.PendingClientID) {
		st.PendingClientID = ""
		st.PendingAuthMode = ""
		st.PendingHostID = ""
	}
	return st, st.IsConnected(), nil
}

func (m *OAuthManager) unsealPendingRefreshLocked(ctx context.Context, pd *pendingRefreshDisk) (*PendingRefresh, error) {
	if pd == nil {
		return nil, nil
	}
	if err := validatePendingReceivedAt(pd.ReceivedAt, m.cfg.Now()); err != nil {
		return nil, err
	}
	pr := &PendingRefresh{
		ExpiresAt:         pd.ExpiresAt,
		TTLSeconds:        pd.TTLSeconds,
		EarliestRefreshAt: pd.EarliestRefreshAt,
		Scopes:            slices.Clone(pd.Scopes),
		ReceivedAt:        pd.ReceivedAt,
	}
	if pd.SealedAccessToken != "" {
		plain, err := m.store.Unseal(ctx, pd.SealedAccessToken)
		if err != nil {
			return nil, err
		}
		pr.AccessToken = plain
	}
	if pd.SealedRefreshToken != "" {
		plain, err := m.store.Unseal(ctx, pd.SealedRefreshToken)
		if err != nil {
			return nil, err
		}
		pr.RefreshToken = plain
	}
	if pd.SealedIDToken != "" {
		plain, err := m.store.Unseal(ctx, pd.SealedIDToken)
		if err != nil {
			return nil, err
		}
		pr.IDToken = plain
	}
	if pr.AccessToken == "" || pr.RefreshToken == "" || pr.IDToken == "" || pr.ExpiresAt <= 0 {
		return nil, fmt.Errorf("%w: incomplete pending refresh checkpoint", ErrOAuthInvalidToken)
	}
	return pr, nil
}

func (m *OAuthManager) ensureHostIDPersistedLocked(ctx context.Context, hostID string) error {
	if strings.TrimSpace(hostID) == "" {
		return nil
	}
	cur, _, err := m.loadLocked(ctx)
	if err != nil {
		return err
	}
	if cur.AgentHostID != "" {
		return nil
	}
	cur.AgentHostID = hostID
	return m.saveStateLocked(ctx, cur)
}

func (m *OAuthManager) savePendingClientIDLocked(ctx context.Context, hostID, clientID string, mode AuthMode) error {
	if !isValidIssuedClientID(clientID) {
		return nil
	}
	cur, _, err := m.loadLocked(ctx)
	if err != nil {
		return err
	}
	if cur.ClientID == clientID && cur.PendingClientID == "" {
		return nil
	}
	if cur.AgentHostID == "" && hostID != "" {
		cur.AgentHostID = hostID
	}
	cur.PendingClientID = clientID
	cur.PendingAuthMode = mode
	cur.PendingHostID = hostID
	return m.saveStateLocked(ctx, cur)
}

func (m *OAuthManager) saveStateLocked(ctx context.Context, st AuthState) error {
	if m.store == nil {
		return errors.New("oauth secret store is not configured")
	}
	sctx, cancel := ensureStoreCtx(ctx)
	defer cancel()

	if strings.TrimSpace(st.AgentHostID) == "" {
		st.AgentHostID = newAgentHostUUID()
	}
	status := st.Status
	if status == "" {
		status = StatusDisconnected
	}
	disk := authDisk{
		Version:           authDiskVersion,
		Status:            status,
		AgentHostID:       st.AgentHostID,
		ClientID:          strings.TrimSpace(st.ClientID),
		PendingClientID:   strings.TrimSpace(st.PendingClientID),
		PendingAuthMode:   st.PendingAuthMode,
		PendingHostID:     strings.TrimSpace(st.PendingHostID),
		ExpiresAt:         st.ExpiresAt,
		TTLSeconds:        st.TTLSeconds,
		EarliestRefreshAt: st.EarliestRefreshAt,
		Scopes:            slices.Clone(st.Scopes),
		AccountSub:        strings.TrimSpace(st.AccountSub),
		AccountName:       strings.TrimSpace(st.AccountName),
		AccountEmail:      strings.TrimSpace(st.AccountEmail),
		WorkspaceID:       strings.TrimSpace(st.WorkspaceID),
		RevokeURL:         strings.TrimSpace(st.RevokeURL),
		TokenURL:          strings.TrimSpace(st.TokenURL),
		Name:              st.Name,
		Enabled:           st.Enabled,
		Models:            st.Models,
		ModelsInitialized: st.ModelsInitialized,
	}
	if disk.ClientID == chatGPTDynamicClientID {
		disk.ClientID = ""
	}
	if !isValidIssuedClientID(disk.PendingClientID) {
		disk.PendingClientID = ""
		disk.PendingAuthMode = ""
		disk.PendingHostID = ""
	}
	if st.AccessToken != "" {
		sealed, err := m.store.Seal(sctx, st.AccessToken)
		if err != nil {
			return err
		}
		disk.SealedAccessToken = sealed
	}
	if st.RefreshToken != "" {
		sealed, err := m.store.Seal(sctx, st.RefreshToken)
		if err != nil {
			return err
		}
		disk.SealedRefreshToken = sealed
	}
	if st.PendingRefresh != nil {
		if err := validatePendingReceivedAt(st.PendingRefresh.ReceivedAt, m.cfg.Now()); err != nil {
			return err
		}
		pd := &pendingRefreshDisk{
			ExpiresAt:         st.PendingRefresh.ExpiresAt,
			TTLSeconds:        st.PendingRefresh.TTLSeconds,
			EarliestRefreshAt: st.PendingRefresh.EarliestRefreshAt,
			Scopes:            slices.Clone(st.PendingRefresh.Scopes),
			ReceivedAt:        st.PendingRefresh.ReceivedAt,
		}
		if st.PendingRefresh.AccessToken != "" {
			sealed, err := m.store.Seal(sctx, st.PendingRefresh.AccessToken)
			if err != nil {
				return err
			}
			pd.SealedAccessToken = sealed
		}
		if st.PendingRefresh.RefreshToken != "" {
			sealed, err := m.store.Seal(sctx, st.PendingRefresh.RefreshToken)
			if err != nil {
				return err
			}
			pd.SealedRefreshToken = sealed
		}
		if st.PendingRefresh.IDToken != "" {
			sealed, err := m.store.Seal(sctx, st.PendingRefresh.IDToken)
			if err != nil {
				return err
			}
			pd.SealedIDToken = sealed
		}
		disk.PendingRefresh = pd
	}
	return m.store.Set(sctx, authStoreKey, disk)
}

func validatePendingReceivedAt(receivedAt int64, now time.Time) error {
	if receivedAt <= 0 || receivedAt > now.UnixMilli()+5000 {
		return fmt.Errorf("%w: invalid pending refresh receipt timestamp", ErrOAuthInvalidToken)
	}
	return nil
}

func clonePendingRefresh(pr *PendingRefresh) *PendingRefresh {
	if pr == nil {
		return nil
	}
	cp := *pr
	cp.Scopes = slices.Clone(pr.Scopes)
	return &cp
}
