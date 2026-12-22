// store.go 实现基于宿主 secrets.seal/unseal 逐字段加密与原子私有落盘的 SSH 主机库与 KnownHosts 存储。
// 磁盘上绝不保存明文密码或私钥口令；文件损坏时改名 .bad-<ts> 挪旁并保留恢复提示。
package sshcore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const hostsStoreFilename = "hosts.json"

type persistedHost struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	Group            string   `json:"group,omitempty"`
	Address          string   `json:"address"`
	Port             int      `json:"port"`
	User             string   `json:"user"`
	AuthType         string   `json:"authType,omitempty"`
	SealedPassword   string   `json:"sealedPassword,omitempty"`
	KeyPath          string   `json:"keyPath,omitempty"`
	SealedPassphrase string   `json:"sealedPassphrase,omitempty"`
	ProxyJump        string   `json:"proxyJump,omitempty"`
	Tags             []string `json:"tags,omitempty"`
	Notes            string   `json:"notes,omitempty"`
	LastConnectedAt  int64    `json:"lastConnectedAt,omitempty"`
	CreatedAt        int64    `json:"createdAt"`
	UpdatedAt        int64    `json:"updatedAt"`
}

type hostDBFile struct {
	Version    int                  `json:"version"`
	Hosts      []persistedHost      `json:"hosts"`
	KnownHosts map[string]KnownHost `json:"knownHosts"`
}

type cachedSecrets struct {
	password   string
	passphrase string
	loaded     bool
}

// Store 线程安全地管理 SSH 主机库（密码/口令经 Sealer 加密落盘）与 TOFU KnownHosts 指纹。
type Store struct {
	mu            sync.RWMutex
	dir           string
	filePath      string
	sealer        Sealer
	hosts         []persistedHost
	secretCache   map[string]cachedSecrets
	knownHosts    map[string]KnownHost
	recoveredFrom string
	nowFn         func() time.Time
}

// OpenStore 打开指定数据目录下的 SSH 主机库；若 dir 为空则仅在内存运行（供单测使用）。
func OpenStore(dataDir string, sealer Sealer) (*Store, error) {
	return openStoreWithClock(dataDir, sealer, time.Now)
}

func openStoreWithClock(dataDir string, sealer Sealer, nowFn func() time.Time) (*Store, error) {
	if nowFn == nil {
		nowFn = time.Now
	}
	dir := strings.TrimSpace(dataDir)
	s := &Store{
		dir:         dir,
		sealer:      sealer,
		secretCache: map[string]cachedSecrets{},
		knownHosts:  map[string]KnownHost{},
		nowFn:       nowFn,
	}
	if dir == "" {
		return s, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("ssh: mkdir %s: %w", dir, err)
	}
	s.filePath = filepath.Join(dir, hostsStoreFilename)
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

// SetSealer 在宿主启动就绪后绑定 secrets.seal/unseal 实现。
func (s *Store) SetSealer(sealer Sealer) {
	s.mu.Lock()
	s.sealer = sealer
	s.mu.Unlock()
}

// WarmSecrets 尽力预热解密已保存主机密码至内存，以增强 RedactHostSecrets 对回显密码的即时替换能力。
func (s *Store) WarmSecrets(ctx context.Context) {
	s.mu.RLock()
	sealer := s.sealer
	ids := make([]string, 0, len(s.hosts))
	for _, h := range s.hosts {
		if h.SealedPassword != "" || h.SealedPassphrase != "" {
			ids = append(ids, h.ID)
		}
	}
	s.mu.RUnlock()
	if sealer == nil {
		return
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		_, _ = s.getSecretHost(ctx, id)
	}
}

// RecoveredNotice 返回不含本机绝对路径的损坏库挪旁提示（仅 basename）。
func (s *Store) RecoveredNotice() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.recoveredFrom == "" {
		return ""
	}
	return filepath.Base(s.recoveredFrom)
}

func (s *Store) load() error {
	raw, err := os.ReadFile(s.filePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("ssh: read hosts store: %w", err)
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return s.quarantineCorruptLocked()
	}
	var db hostDBFile
	if err := json.Unmarshal(raw, &db); err != nil {
		return s.quarantineCorruptLocked()
	}
	s.hosts = db.Hosts
	s.knownHosts = db.KnownHosts
	if s.knownHosts == nil {
		s.knownHosts = map[string]KnownHost{}
	}
	return nil
}

func (s *Store) quarantineCorruptLocked() error {
	ts := s.nowFn().Unix()
	badPath := fmt.Sprintf("%s.bad-%d", s.filePath, ts)
	if _, err := os.Stat(badPath); err == nil {
		badPath = fmt.Sprintf("%s.bad-%d-%s", s.filePath, ts, randomShortHex())
	}
	if err := renameWithRetryPath(s.filePath, badPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("ssh: quarantine corrupt store: %w", err)
	}
	s.hosts = nil
	s.knownHosts = map[string]KnownHost{}
	s.recoveredFrom = badPath
	return nil
}

func (s *Store) persistLocked() error {
	if s.filePath == "" {
		return nil
	}
	db := hostDBFile{
		Version:    1,
		Hosts:      s.hosts,
		KnownHosts: s.knownHosts,
	}
	raw, err := json.MarshalIndent(db, "", "  ")
	if err != nil {
		return err
	}
	return writePrivateFile(s.filePath, raw)
}

// ListPublic 返回按最近连接时间降序、名称升序排列的脱敏主机列表。
func (s *Store) ListPublic(groupFilter, query string) []PublicHost {
	s.mu.RLock()
	defer s.mu.RUnlock()
	grp := strings.TrimSpace(groupFilter)
	q := strings.ToLower(strings.TrimSpace(query))
	out := make([]PublicHost, 0, len(s.hosts))
	for _, h := range s.hosts {
		if grp != "" && !strings.EqualFold(strings.TrimSpace(h.Group), grp) {
			continue
		}
		if q != "" && !matchHostQuery(h, q) {
			continue
		}
		out = append(out, s.toPublicLocked(h))
	}
	sortPublicHosts(out)
	return out
}

// Groups 返回去重排序后的全部主机分组名称。
func (s *Store) Groups() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	seen := map[string]bool{}
	var out []string
	for _, h := range s.hosts {
		g := strings.TrimSpace(h.Group)
		if g != "" && !seen[g] {
			seen[g] = true
			out = append(out, g)
		}
	}
	slices.Sort(out)
	return out
}

// GetPublic 按 ID 查询单台主机的脱敏视图。
func (s *Store) GetPublic(id string) (PublicHost, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, h := range s.hosts {
		if h.ID == id {
			return s.toPublicLocked(h), true
		}
	}
	return PublicHost{}, false
}

func (s *Store) getSecretHost(ctx context.Context, id string) (Host, bool) {
	s.mu.RLock()
	var rec persistedHost
	found := false
	for _, h := range s.hosts {
		if h.ID == id {
			rec = h
			found = true
			break
		}
	}
	cached := s.secretCache[id]
	sealer := s.sealer
	s.mu.RUnlock()
	if !found {
		return Host{}, false
	}
	pwd, pass := cached.password, cached.passphrase
	if !cached.loaded && sealer != nil && (rec.SealedPassword != "" || rec.SealedPassphrase != "") {
		if rec.SealedPassword != "" {
			if plain, err := sealer.Unseal(ctx, rec.SealedPassword); err == nil {
				pwd = plain
			} else {
				return Host{ID: rec.ID, Name: rec.Name, Group: rec.Group, Address: rec.Address, Port: rec.Port, User: rec.User, AuthType: rec.AuthType, KeyPath: rec.KeyPath, ProxyJump: rec.ProxyJump, Tags: slices.Clone(rec.Tags), Notes: rec.Notes, LastConnectedAt: rec.LastConnectedAt, CreatedAt: rec.CreatedAt, UpdatedAt: rec.UpdatedAt}, true
			}
		}
		if rec.SealedPassphrase != "" {
			if plain, err := sealer.Unseal(ctx, rec.SealedPassphrase); err == nil {
				pass = plain
			}
		}
		s.mu.Lock()
		s.secretCache[id] = cachedSecrets{password: pwd, passphrase: pass, loaded: true}
		s.mu.Unlock()
	}
	return Host{
		ID: rec.ID, Name: rec.Name, Group: rec.Group, Address: rec.Address, Port: rec.Port,
		User: rec.User, AuthType: rec.AuthType, Password: pwd, KeyPath: rec.KeyPath, Passphrase: pass,
		ProxyJump: rec.ProxyJump, Tags: slices.Clone(rec.Tags), Notes: rec.Notes,
		LastConnectedAt: rec.LastConnectedAt, CreatedAt: rec.CreatedAt, UpdatedAt: rec.UpdatedAt,
	}, true
}

func (s *Store) findSecretHostByNameOrID(ctx context.Context, nameOrID string) (Host, bool) {
	key := strings.TrimSpace(nameOrID)
	if key == "" {
		return Host{}, false
	}
	s.mu.RLock()
	id := ""
	for _, h := range s.hosts {
		if h.ID == key || strings.EqualFold(strings.TrimSpace(h.Name), key) {
			id = h.ID
			break
		}
	}
	s.mu.RUnlock()
	if id == "" {
		return Host{}, false
	}
	return s.getSecretHost(ctx, id)
}

// Upsert 新建或更新主机；非空 Password/Passphrase 强制经宿主 Sealer 加密后再原子落盘。
func (s *Store) Upsert(ctx context.Context, in HostInput) (PublicHost, error) {
	name := strings.TrimSpace(in.Name)
	addr := strings.TrimSpace(in.Address)
	user := strings.TrimSpace(in.User)
	port := in.Port
	if port == 0 {
		port = DefaultSSHPort
	}
	if name == "" || addr == "" || user == "" || port < 1 || port > 65535 {
		return PublicHost{}, ErrInvalidHost
	}
	authType := NormalizeAuthType(in.AuthType)
	keyPath := strings.TrimSpace(in.KeyPath)
	proxyJump := strings.TrimSpace(in.ProxyJump)
	tags := normalizeTags(in.Tags)

	s.mu.RLock()
	sealer := s.sealer
	s.mu.RUnlock()

	var sealedPwd, sealedPass string
	if in.Password != "" {
		if sealer == nil {
			return PublicHost{}, ErrSealerUnavailable
		}
		var err error
		sealedPwd, err = sealer.Seal(ctx, in.Password)
		if err != nil {
			return PublicHost{}, fmt.Errorf("ssh: seal password: %w", err)
		}
	}
	if in.Passphrase != "" {
		if sealer == nil {
			return PublicHost{}, ErrSealerUnavailable
		}
		var err error
		sealedPass, err = sealer.Seal(ctx, in.Passphrase)
		if err != nil {
			return PublicHost{}, fmt.Errorf("ssh: seal passphrase: %w", err)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	nowMs := s.nowFn().UnixMilli()

	if id := strings.TrimSpace(in.ID); id != "" {
		for i := range s.hosts {
			if s.hosts[i].ID != id {
				continue
			}
			prev := s.hosts[i]
			nextSealedPwd := prev.SealedPassword
			nextPlainPwd := s.secretCache[id].password
			if in.Password != "" {
				nextSealedPwd = sealedPwd
				nextPlainPwd = in.Password
			}
			nextSealedPass := prev.SealedPassphrase
			nextPlainPass := s.secretCache[id].passphrase
			if in.Passphrase != "" {
				nextSealedPass = sealedPass
				nextPlainPass = in.Passphrase
			}
			if strings.TrimSpace(in.AuthType) == "" && prev.AuthType != "" {
				authType = NormalizeAuthType(prev.AuthType)
			}
			if authType == AuthTypePassword && nextSealedPwd == "" {
				return PublicHost{}, fmt.Errorf("%w: password required", ErrInvalidHost)
			}
			s.hosts[i] = persistedHost{
				ID: prev.ID, Name: name, Group: strings.TrimSpace(in.Group),
				Address: addr, Port: port, User: user, AuthType: authType,
				SealedPassword: nextSealedPwd, KeyPath: keyPath, SealedPassphrase: nextSealedPass,
				ProxyJump: proxyJump, Tags: tags, Notes: strings.TrimSpace(in.Notes),
				LastConnectedAt: prev.LastConnectedAt, CreatedAt: prev.CreatedAt, UpdatedAt: nowMs,
			}
			if err := s.persistLocked(); err != nil {
				s.hosts[i] = prev
				return PublicHost{}, err
			}
			s.secretCache[id] = cachedSecrets{
				password:   nextPlainPwd,
				passphrase: nextPlainPass,
				loaded:     in.Password != "" && in.Passphrase != "" || s.secretCache[id].loaded,
			}
			return s.toPublicLocked(s.hosts[i]), nil
		}
	}

	if authType == AuthTypePassword && sealedPwd == "" {
		return PublicHost{}, fmt.Errorf("%w: password required", ErrInvalidHost)
	}
	if strings.TrimSpace(in.AuthType) == "" && sealedPwd == "" && keyPath == "" && proxyJump == "" {
		authType = AuthTypeAuto
	}
	h := persistedHost{
		ID: "host-" + randomShortHex(), Name: name, Group: strings.TrimSpace(in.Group),
		Address: addr, Port: port, User: user, AuthType: authType,
		SealedPassword: sealedPwd, KeyPath: keyPath, SealedPassphrase: sealedPass,
		ProxyJump: proxyJump, Tags: tags, Notes: strings.TrimSpace(in.Notes),
		CreatedAt: nowMs, UpdatedAt: nowMs,
	}
	s.hosts = append(s.hosts, h)
	if err := s.persistLocked(); err != nil {
		s.hosts = s.hosts[:len(s.hosts)-1]
		return PublicHost{}, err
	}
	s.secretCache[h.ID] = cachedSecrets{password: in.Password, passphrase: in.Passphrase, loaded: true}
	return s.toPublicLocked(h), nil
}

// Delete 删除指定主机及缓存密钥。
func (s *Store) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := -1
	for i, h := range s.hosts {
		if h.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return ErrHostNotFound
	}
	prev := slices.Clone(s.hosts)
	s.hosts = append(s.hosts[:idx], s.hosts[idx+1:]...)
	if err := s.persistLocked(); err != nil {
		s.hosts = prev
		return err
	}
	delete(s.secretCache, id)
	return nil
}

// TouchConnected 更新主机最近连接时间戳。
func (s *Store) TouchConnected(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.hosts {
		if s.hosts[i].ID == id {
			prev := s.hosts[i].LastConnectedAt
			s.hosts[i].LastConnectedAt = s.nowFn().UnixMilli()
			if err := s.persistLocked(); err != nil {
				s.hosts[i].LastConnectedAt = prev
				return err
			}
			return nil
		}
	}
	return ErrHostNotFound
}

// KnownHost 查询指定 host:port 的已信任指纹（域名大小写不敏感）。
func (s *Store) KnownHost(addr string) (KnownHost, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	raw := strings.TrimSpace(addr)
	if kh, ok := s.knownHosts[strings.ToLower(raw)]; ok {
		return kh, true
	}
	if kh, ok := s.knownHosts[raw]; ok {
		return kh, true
	}
	return KnownHost{}, false
}

// TrustHostKey 显式保存或覆盖经操作员核对的主机公钥指纹。
func (s *Store) TrustHostKey(addr, keyType, fingerprint string) error {
	key := strings.ToLower(strings.TrimSpace(addr))
	fp := strings.TrimSpace(fingerprint)
	if key == "" || fp == "" {
		return errors.New("ssh: addr and fingerprint required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, had := s.knownHosts[key]
	s.knownHosts[key] = KnownHost{
		Addr: key, KeyType: strings.TrimSpace(keyType), Fingerprint: fp, AddedAt: s.nowFn().UnixMilli(),
	}
	if err := s.persistLocked(); err != nil {
		if had {
			s.knownHosts[key] = prev
		} else {
			delete(s.knownHosts, key)
		}
		return err
	}
	return nil
}

// TrustHostKeyIfAbsent 仅在不存在或指纹一致时写入信任记录，防止竞态覆盖。
func (s *Store) TrustHostKeyIfAbsent(addr, keyType, fingerprint string) error {
	key := strings.ToLower(strings.TrimSpace(addr))
	fp := strings.TrimSpace(fingerprint)
	if key == "" || fp == "" {
		return errors.New("ssh: addr and fingerprint required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.knownHosts[key]; ok {
		if existing.Fingerprint != fp {
			return &HostKeyMismatchError{Addr: key, KeyType: strings.TrimSpace(keyType), ExpectedFP: existing.Fingerprint, ActualFP: fp}
		}
		return nil
	}
	s.knownHosts[key] = KnownHost{
		Addr: key, KeyType: strings.TrimSpace(keyType), Fingerprint: fp, AddedAt: s.nowFn().UnixMilli(),
	}
	if err := s.persistLocked(); err != nil {
		delete(s.knownHosts, key)
		return err
	}
	return nil
}

// HasDuplicateEndpoint 检查是否存在相同 user@address:port 主机。
func (s *Store) HasDuplicateEndpoint(user, address string, port int) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	want := duplicateKey(user, address, port)
	for _, h := range s.hosts {
		if duplicateKey(h.User, h.Address, h.Port) == want {
			return true
		}
	}
	return false
}

// RedactHostSecrets 按长度降序单遍替换已加载进内存的 SSH 主机明文密码与私钥口令。
func (s *Store) RedactHostSecrets(text string) string {
	if s == nil || text == "" {
		return text
	}
	s.mu.RLock()
	seen := make(map[string]struct{}, len(s.secretCache))
	var secrets []string
	for _, sec := range s.secretCache {
		for _, v := range []string{sec.password, sec.passphrase} {
			if len(v) < 3 {
				continue
			}
			if _, dup := seen[v]; dup {
				continue
			}
			seen[v] = struct{}{}
			secrets = append(secrets, v)
		}
	}
	s.mu.RUnlock()
	if len(secrets) == 0 {
		return text
	}
	slices.SortFunc(secrets, func(a, b string) int {
		if len(a) != len(b) {
			if len(a) > len(b) {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	pairs := make([]string, 0, len(secrets)*2)
	for _, sec := range secrets {
		pairs = append(pairs, sec, "[REDACTED]")
	}
	return strings.NewReplacer(pairs...).Replace(text)
}

func (s *Store) toPublicLocked(h persistedHost) PublicHost {
	fp := ""
	ep := JoinEndpoint(h.Address, h.Port)
	if kh, ok := s.knownHosts[ep]; ok {
		fp = kh.Fingerprint
	}
	return PublicHost{
		ID: h.ID, Name: h.Name, Group: h.Group, Address: h.Address, Port: h.Port, User: h.User,
		AuthType: NormalizeAuthType(h.AuthType), KeyPath: h.KeyPath,
		HasPassphrase: h.SealedPassphrase != "", ProxyJump: h.ProxyJump,
		HasPassword: h.SealedPassword != "", Tags: slices.Clone(h.Tags), Notes: h.Notes,
		LastConnectedAt: h.LastConnectedAt, Fingerprint: fp,
	}
}

func duplicateKey(user, addr string, port int) string {
	return fmt.Sprintf("%s@%s", strings.ToLower(strings.TrimSpace(user)), strings.ToLower(JoinEndpoint(addr, port)))
}

func matchHostQuery(h persistedHost, q string) bool {
	if strings.Contains(strings.ToLower(h.Name), q) ||
		strings.Contains(strings.ToLower(h.Address), q) ||
		strings.Contains(strings.ToLower(h.User), q) ||
		strings.Contains(strings.ToLower(h.Group), q) ||
		strings.Contains(strings.ToLower(h.Notes), q) {
		return true
	}
	for _, tag := range h.Tags {
		if strings.Contains(strings.ToLower(tag), q) {
			return true
		}
	}
	return false
}

func sortPublicHosts(list []PublicHost) {
	slices.SortStableFunc(list, func(a, b PublicHost) int {
		if a.LastConnectedAt != b.LastConnectedAt {
			if a.LastConnectedAt > b.LastConnectedAt {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
}

func normalizeTags(tags []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, raw := range tags {
		for _, part := range strings.Split(raw, ",") {
			t := strings.TrimSpace(part)
			if t != "" && !seen[t] {
				seen[t] = true
				out = append(out, t)
			}
		}
	}
	return out
}

func randomShortHex() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
