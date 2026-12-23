// store.go 实现用户级 hooks.json 原子读写、防软链单快照读取项目 .plume/config.json、
// 确定性 SHA-256 指纹、卷大小写敏感度感知路径键以及单条自动信任存储（hook-trust.json）。
package hooks

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// ErrSymlinkRejected 表示 .plume 目录或 .plume/config.json 为符号链接或逃逸出工作区而被安全拦截。
var ErrSymlinkRejected = errors.New("hooks: symlinked project hook config rejected")

type fingerprintPayload struct {
	Event          Event    `json:"event"`
	Matcher        string   `json:"matcher"`
	Mode           ExecMode `json:"mode"`
	Command        string   `json:"command"`
	Args           []string `json:"args,omitempty"`
	Env            []string `json:"env,omitempty"`
	TimeoutSeconds int      `json:"timeoutSeconds"`
	Async          bool     `json:"async"`
}

// Fingerprint 计算单条钩子定义的确定性 SHA-256 内容指纹（64 位小写十六进制）。
// 仅覆盖安全与执行语义字段（event/matcher/mode/command/args/env/timeout/async），
// 排除 enabled 开关与展示文案，切换启停无需重新审核。
func Fingerprint(ev Event, matcher string, h HookDefinition) string {
	envPairs := make([]string, 0, len(h.Env))
	for k, v := range h.Env {
		envPairs = append(envPairs, k+"="+v)
	}
	sort.Strings(envPairs)

	p := fingerprintPayload{
		Event:          ev,
		Matcher:        strings.TrimSpace(matcher),
		Mode:           h.EffectiveMode(),
		Command:        strings.TrimSpace(h.Command),
		Args:           h.Args,
		Env:            envPairs,
		TimeoutSeconds: h.EffectiveTimeoutSeconds(),
		Async:          h.IsAsync(),
	}
	raw, _ := json.Marshal(p)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ProjectSnapshot 绑定某次读取 <workspace>/.plume/config.json 的唯一内容快照与元数据，
// 确保读取、指纹计算、UI 展示与执行严格基于同一份内容。
type ProjectSnapshot struct {
	WorkspaceDir string
	ConfigPath   string
	ModTimeUnix  int64
	Size         int64
	Set          HookSet
	LoadError    string
}

type trustFile struct {
	Workspaces map[string]map[string]TrustStatus `json:"workspaces"`
}

// Store 统一管理插件私有数据目录下的用户钩子（hooks.json）与工作树独立信任记录（hook-trust.json）。
type Store struct {
	userHooksPath string
	trustPath     string
	mu            sync.Mutex

	caseMu    sync.RWMutex
	caseCache map[string]bool // dir -> isCaseInsensitive
}

// NewStore 在指定插件私有数据目录下创建钩子存储（不读取或迁移任何宿主历史路径）。
func NewStore(dataDir string) *Store {
	clean := filepath.Clean(strings.TrimSpace(dataDir))
	return &Store{
		userHooksPath: filepath.Join(clean, "hooks.json"),
		trustPath:     filepath.Join(clean, "hook-trust.json"),
		caseCache:     map[string]bool{},
	}
}

// UserHooksPath 返回用户全局钩子文件路径。
func (s *Store) UserHooksPath() string { return s.userHooksPath }

// TrustPath 返回项目钩子工作树独立信任记录文件路径。
func (s *Store) TrustPath() string { return s.trustPath }

// LoadUserHooks 读取用户级全局钩子配置（不存在时返回空集合）。
func (s *Store) LoadUserHooks() (HookSet, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, err := os.ReadFile(s.userHooksPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return HookSet{Events: map[Event][]MatcherGroup{}}, nil
		}
		return HookSet{}, fmt.Errorf("hooks: read user hooks: %s", RedactText(err.Error()))
	}
	return parseHookSetJSON(raw)
}

// SaveUserHooks 原子保存用户级全局钩子配置（0600 权限）。
func (s *Store) SaveUserHooks(set HookSet) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return writeJSONAtomic(s.userHooksPath, normalizeHookSet(set), 0o600)
}

// LoadProjectSnapshot 安全读取 <workspaceDir>/.plume/config.json 并返回唯一内容快照（防软链逃逸）。
func LoadProjectSnapshot(workspaceDir string) ProjectSnapshot {
	ws := strings.TrimSpace(workspaceDir)
	snap := ProjectSnapshot{
		WorkspaceDir: ws,
		Set:          HookSet{Events: map[Event][]MatcherGroup{}},
	}
	if ws == "" {
		return snap
	}
	plumeDir := filepath.Join(ws, ".plume")
	cfgPath := filepath.Join(plumeDir, "config.json")
	snap.ConfigPath = cfgPath

	dirInfo, err := os.Lstat(plumeDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return snap
		}
		snap.LoadError = fmt.Sprintf("hooks: stat .plume dir: %s", RedactText(err.Error()))
		return snap
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		snap.LoadError = fmt.Errorf("%w: %s", ErrSymlinkRejected, plumeDir).Error()
		return snap
	}

	fileInfo, err := os.Lstat(cfgPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return snap
		}
		snap.LoadError = fmt.Sprintf("hooks: stat project config: %s", RedactText(err.Error()))
		return snap
	}
	if fileInfo.Mode()&os.ModeSymlink != 0 || !fileInfo.Mode().IsRegular() {
		snap.LoadError = fmt.Errorf("%w: %s", ErrSymlinkRejected, cfgPath).Error()
		return snap
	}
	if !pathWithinRoot(canonicalPath(ws), canonicalPath(cfgPath)) {
		snap.LoadError = fmt.Errorf("%w: path escapes workspace", ErrSymlinkRejected).Error()
		return snap
	}

	snap.ModTimeUnix = fileInfo.ModTime().UnixNano()
	snap.Size = fileInfo.Size()

	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		snap.LoadError = fmt.Sprintf("hooks: read project config: %s", RedactText(err.Error()))
		return snap
	}
	raw = trimUTF8BOM(raw)
	if len(strings.TrimSpace(string(raw))) == 0 {
		return snap
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		snap.LoadError = fmt.Sprintf("hooks: parse project config: %s", RedactText(err.Error()))
		return snap
	}
	hooksRaw, ok := doc["hooks"]
	if !ok || len(hooksRaw) == 0 || string(hooksRaw) == "null" {
		return snap
	}
	set, err := parseHookSetJSON(hooksRaw)
	if err != nil {
		snap.LoadError = RedactText(err.Error())
		return snap
	}
	snap.Set = set
	return snap
}

// StatProjectConfig 返回项目配置文件轻量元数据（mtime + size），仅用于变更检测缓存失效，绝不替代快照指纹核验。
func StatProjectConfig(workspaceDir string) (exists bool, modTimeNano int64, size int64) {
	ws := strings.TrimSpace(workspaceDir)
	if ws == "" {
		return false, 0, 0
	}
	info, err := os.Lstat(filepath.Join(ws, ".plume", "config.json"))
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return false, 0, 0
	}
	return true, info.ModTime().UnixNano(), info.Size()
}

// SaveProjectHooks 保存项目级钩子至 <workspaceDir>/.plume/config.json（保留其他配置键，防软链覆盖）。
// 安全不变量：仅对 approvedFingerprints 中明确列出的本次编辑/新建条目自动标记为已信任，绝不连带批准同文件内其他未审钩子。
func (s *Store) SaveProjectHooks(workspaceDir string, set HookSet, approvedFingerprints []string) error {
	ws := strings.TrimSpace(workspaceDir)
	if ws == "" {
		return errors.New("hooks: workspaceDir is required")
	}
	plumeDir := filepath.Join(ws, ".plume")
	cfgPath := filepath.Join(plumeDir, "config.json")

	if info, err := os.Lstat(plumeDir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("%w: %s", ErrSymlinkRejected, plumeDir)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if info, err := os.Lstat(cfgPath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("%w: %s", ErrSymlinkRejected, cfgPath)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(plumeDir, 0o755); err != nil {
		return fmt.Errorf("hooks: mkdir .plume: %w", err)
	}
	if !pathWithinRoot(canonicalPath(ws), canonicalPath(plumeDir)) {
		return fmt.Errorf("%w: .plume escapes workspace", ErrSymlinkRejected)
	}

	doc := map[string]any{}
	if raw, err := os.ReadFile(cfgPath); err == nil && len(trimUTF8BOM(raw)) > 0 {
		if uerr := json.Unmarshal(trimUTF8BOM(raw), &doc); uerr != nil {
			return fmt.Errorf("hooks: parse existing project config: %w", uerr)
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}

	normalized := normalizeHookSet(set)
	doc["hooks"] = normalized
	if err := writeJSONAtomic(cfgPath, doc, 0o644); err != nil {
		return err
	}

	for _, fp := range approvedFingerprints {
		if trimmed := strings.TrimSpace(fp); trimmed != "" {
			if err := s.Approve(ws, trimmed); err != nil {
				return err
			}
		}
	}
	return nil
}

// Approve 将指定指纹标记为该工作目录/工作树（独立键）的已信任状态。
func (s *Store) Approve(workspaceDir, fingerprint string) error {
	return s.setTrust(workspaceDir, fingerprint, TrustApproved)
}

// Reject 将指定指纹标记为该工作目录/工作树的已拒绝状态。
func (s *Store) Reject(workspaceDir, fingerprint string) error {
	return s.setTrust(workspaceDir, fingerprint, TrustRejected)
}

// Revoke 撤回指定指纹的信任或拒绝记录，使其回到待审核状态。
func (s *Store) Revoke(workspaceDir, fingerprint string) error {
	return s.setTrust(workspaceDir, fingerprint, TrustPending)
}

// TrustStatusOf 查询指定指纹在某工作目录/工作树下的信任状态。
func (s *Store) TrustStatusOf(workspaceDir, fingerprint string) (TrustStatus, error) {
	key := s.workspaceKey(workspaceDir)
	if key == "" || strings.TrimSpace(fingerprint) == "" {
		return TrustPending, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tf, err := s.readTrustLocked()
	if err != nil {
		return TrustPending, err
	}
	return lookupTrustInMap(tf.Workspaces, key, strings.TrimSpace(fingerprint), s.isCaseInsensitiveDir(workspaceDir)), nil
}

// InspectWorkspace 读取一次项目配置快照并按当前工作树独立信任记录分类为 Trusted / Pending / Rejected。
func (s *Store) InspectWorkspace(workspaceDir string) (WorkspaceInspection, ProjectSnapshot) {
	snap := LoadProjectSnapshot(workspaceDir)
	return s.InspectSnapshot(snap), snap
}

// InspectSnapshot 基于已加载的单一项目配置快照计算信任分类，保证检查与执行使用完全一致的钩子定义与指纹。
func (s *Store) InspectSnapshot(snap ProjectSnapshot) WorkspaceInspection {
	key := s.workspaceKey(snap.WorkspaceDir)
	insp := WorkspaceInspection{
		WorkspaceDir: key,
		ConfigPath:   snap.ConfigPath,
		ModTimeUnix:  snap.ModTimeUnix,
		Size:         snap.Size,
		LoadError:    snap.LoadError,
	}
	if snap.LoadError != "" || key == "" {
		return insp
	}

	s.mu.Lock()
	tf, terr := s.readTrustLocked()
	s.mu.Unlock()
	if terr != nil {
		insp.LoadError = terr.Error()
		return insp
	}
	foldCase := s.isCaseInsensitiveDir(snap.WorkspaceDir)

	for _, ev := range AllEvents {
		for gIdx, grp := range snap.Set.Events[ev] {
			for hIdx, def := range grp.Hooks {
				fp := Fingerprint(ev, grp.Matcher, def)
				st := lookupTrustInMap(tf.Workspaces, key, fp, foldCase)
				item := ResolvedHook{
					Scope:       ScopeProject,
					Event:       ev,
					GroupIndex:  gIdx,
					HookIndex:   hIdx,
					Matcher:     grp.Matcher,
					Fingerprint: fp,
					Trust:       st,
					Definition:  def,
				}
				switch st {
				case TrustApproved:
					insp.Trusted = append(insp.Trusted, item)
				case TrustRejected:
					insp.Rejected = append(insp.Rejected, item)
				default:
					insp.Pending = append(insp.Pending, item)
				}
			}
		}
	}
	return insp
}

func (s *Store) setTrust(workspaceDir, fingerprint string, status TrustStatus) error {
	key := s.workspaceKey(workspaceDir)
	fp := strings.TrimSpace(fingerprint)
	if key == "" || fp == "" {
		return errors.New("hooks: workspaceDir and fingerprint are required")
	}
	foldCase := s.isCaseInsensitiveDir(workspaceDir)
	s.mu.Lock()
	defer s.mu.Unlock()

	tf, err := s.readTrustLocked()
	if err != nil {
		return err
	}
	if tf.Workspaces == nil {
		tf.Workspaces = map[string]map[string]TrustStatus{}
	}
	// 在大小写不敏感卷上顺便折叠同目录历史大小写键，避免旧键冲突。
	if foldCase {
		for existingKey, m := range tf.Workspaces {
			if existingKey != key && strings.EqualFold(existingKey, key) {
				dst := tf.Workspaces[key]
				if dst == nil {
					dst = map[string]TrustStatus{}
					tf.Workspaces[key] = dst
				}
				for ef, es := range m {
					if cur, ok := dst[ef]; ok {
						dst[ef] = stricterTrustStatus(cur, es)
					} else {
						dst[ef] = es
					}
				}
				delete(tf.Workspaces, existingKey)
			}
		}
	}
	if status == TrustPending {
		if wsMap, ok := tf.Workspaces[key]; ok {
			delete(wsMap, fp)
			if len(wsMap) == 0 {
				delete(tf.Workspaces, key)
			}
		}
	} else {
		wsMap := tf.Workspaces[key]
		if wsMap == nil {
			wsMap = map[string]TrustStatus{}
			tf.Workspaces[key] = wsMap
		}
		wsMap[fp] = status
	}
	return writeJSONAtomic(s.trustPath, tf, 0o600)
}

func (s *Store) readTrustLocked() (trustFile, error) {
	raw, err := os.ReadFile(s.trustPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return trustFile{Workspaces: map[string]map[string]TrustStatus{}}, nil
		}
		return trustFile{}, fmt.Errorf("hooks: read trust file: %w", err)
	}
	var tf trustFile
	if err := json.Unmarshal(raw, &tf); err != nil {
		return trustFile{}, fmt.Errorf("hooks: parse trust file: %w", err)
	}
	if tf.Workspaces == nil {
		tf.Workspaces = map[string]map[string]TrustStatus{}
	}
	return tf, nil
}

func lookupTrustInMap(workspaces map[string]map[string]TrustStatus, key, fp string, foldCase bool) TrustStatus {
	if !foldCase {
		if wsMap, ok := workspaces[key]; ok {
			if st, exists := wsMap[fp]; exists {
				return st
			}
		}
		return TrustPending
	}
	found := false
	result := TrustPending
	for k, wsMap := range workspaces {
		if k != key && !strings.EqualFold(k, key) {
			continue
		}
		if st, exists := wsMap[fp]; exists {
			if !found {
				result = st
				found = true
			} else {
				result = stricterTrustStatus(result, st)
			}
		}
	}
	return result
}

func stricterTrustStatus(a, b TrustStatus) TrustStatus {
	if a == TrustRejected || b == TrustRejected {
		return TrustRejected
	}
	if a == TrustPending || b == TrustPending {
		return TrustPending
	}
	return a
}

// workspaceKey 规范化单个工作目录/工作树路径（绝不折叠不同 worktree）。
// 依据实际所在卷的大小写敏感性决定是否折叠大小写，防止大小写敏感卷（如 Linux 或 APFS Case-Sensitive）误合并同名目录，
// 同时在大小写不敏感卷上防范路径大小写变体绕过 Rejected 记录。
func (s *Store) workspaceKey(workspaceDir string) string {
	trimmed := strings.TrimSpace(workspaceDir)
	if trimmed == "" {
		return ""
	}
	canon := canonicalPath(trimmed)
	if s.isCaseInsensitiveDir(canon) {
		return strings.ToLower(canon)
	}
	return canon
}

func (s *Store) isCaseInsensitiveDir(dir string) bool {
	if runtime.GOOS == "windows" {
		return true
	}
	canon := canonicalPath(dir)
	if canon == "" {
		return runtime.GOOS == "darwin"
	}
	probeDir := canon
	for {
		if info, err := os.Stat(probeDir); err == nil && info.IsDir() {
			break
		}
		parent := filepath.Dir(probeDir)
		if parent == probeDir {
			return runtime.GOOS == "darwin"
		}
		probeDir = parent
	}
	s.caseMu.RLock()
	cached, ok := s.caseCache[probeDir]
	s.caseMu.RUnlock()
	if ok {
		return cached
	}
	insensitive := probeDirCaseInsensitive(probeDir)
	s.caseMu.Lock()
	if len(s.caseCache) > 256 {
		s.caseCache = map[string]bool{}
	}
	s.caseCache[probeDir] = insensitive
	s.caseMu.Unlock()
	return insensitive
}

func probeDirCaseInsensitive(dir string) bool {
	// 优先探测已存在的 .plume 子目录（恒含 ASCII 字母），避免中文或纯数字项目目录名无法翻写大小写。
	plumePath := filepath.Join(dir, ".plume")
	if info1, err1 := os.Stat(plumePath); err1 == nil {
		info2, err2 := os.Stat(filepath.Join(dir, ".Plume"))
		if err2 != nil {
			return false
		}
		return os.SameFile(info1, info2)
	}
	cur := dir
	for {
		base := filepath.Base(cur)
		toggled := toggleFirstASCIIAlpha(base)
		if toggled != "" && toggled != base {
			alt := filepath.Join(filepath.Dir(cur), toggled)
			info1, err1 := os.Stat(cur)
			if err1 == nil {
				info2, err2 := os.Stat(alt)
				if err2 != nil {
					return false
				}
				return os.SameFile(info1, info2)
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return runtime.GOOS == "darwin"
}

func toggleFirstASCIIAlpha(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			b[i] = c - ('a' - 'A')
			return string(b)
		}
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
			return string(b)
		}
	}
	return ""
}

func canonicalPath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		abs = filepath.Clean(trimmed)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved)
	}
	// 路径末尾尚不存在时，解析其已存在的最近父目录软链。
	parent := filepath.Dir(abs)
	base := filepath.Base(abs)
	if parent != abs {
		if resolvedParent, err := filepath.EvalSymlinks(parent); err == nil {
			return filepath.Clean(filepath.Join(resolvedParent, base))
		}
	}
	return filepath.Clean(abs)
}

func pathWithinRoot(root, target string) bool {
	if root == "" || target == "" {
		return false
	}
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func parseHookSetJSON(raw []byte) (HookSet, error) {
	trimmed := trimUTF8BOM(raw)
	if len(trimmed) == 0 {
		return HookSet{Events: map[Event][]MatcherGroup{}}, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return HookSet{}, fmt.Errorf("hooks: invalid hooks json: %w", err)
	}
	eventsRaw := obj
	if nested, ok := obj["events"]; ok && len(nested) > 0 && string(nested) != "null" {
		var nestedMap map[string]json.RawMessage
		if err := json.Unmarshal(nested, &nestedMap); err != nil {
			return HookSet{}, fmt.Errorf("hooks: invalid events map: %w", err)
		}
		eventsRaw = nestedMap
	}
	out := HookSet{Events: map[Event][]MatcherGroup{}}
	for k, v := range eventsRaw {
		ev := Event(k)
		if !IsValidEvent(ev) {
			continue
		}
		var groups []MatcherGroup
		if err := json.Unmarshal(v, &groups); err != nil {
			return HookSet{}, fmt.Errorf("hooks: invalid groups for event %s: %w", ev, err)
		}
		out.Events[ev] = groups
	}
	return normalizeHookSet(out), nil
}

func normalizeHookSet(in HookSet) HookSet {
	out := HookSet{Events: map[Event][]MatcherGroup{}}
	for ev, groups := range in.Events {
		if !IsValidEvent(ev) || len(groups) == 0 {
			continue
		}
		cleanGroups := make([]MatcherGroup, 0, len(groups))
		for _, g := range groups {
			cleanHooks := make([]HookDefinition, 0, len(g.Hooks))
			for _, h := range g.Hooks {
				if strings.TrimSpace(h.Command) == "" {
					continue
				}
				if h.Type == "" {
					h.Type = "command"
				}
				cleanHooks = append(cleanHooks, h)
			}
			if len(cleanHooks) > 0 {
				cleanGroups = append(cleanGroups, MatcherGroup{Matcher: strings.TrimSpace(g.Matcher), Hooks: cleanHooks})
			}
		}
		if len(cleanGroups) > 0 {
			out.Events[ev] = cleanGroups
		}
	}
	return out
}

func trimUTF8BOM(b []byte) []byte {
	if len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		return b[3:]
	}
	return b
}

func writeJSONAtomic(path string, v any, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	payload, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	var randBuf [6]byte
	if _, err := rand.Read(randBuf[:]); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.%d.%s.tmp", path, os.Getpid(), hex.EncodeToString(randBuf[:]))
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	closed := false
	defer func() {
		if !closed {
			_ = f.Close()
		}
		_ = os.Remove(tmp)
	}()
	if runtime.GOOS != "windows" {
		if err := f.Chmod(mode); err != nil {
			return err
		}
	}
	if _, err := f.Write(payload); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	closed = true
	return renameWithRetry(tmp, path)
}

func renameWithRetry(src, dst string) error {
	var lastErr error
	for attempt := 0; attempt < 5; attempt++ {
		if err := os.Rename(src, dst); err == nil {
			return nil
		} else {
			lastErr = err
		}
		if runtime.GOOS != "windows" {
			return lastErr
		}
		time.Sleep(time.Duration(attempt+1) * 15 * time.Millisecond)
	}
	return lastErr
}
