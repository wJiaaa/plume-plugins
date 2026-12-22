// cache.go 实现工作区符号扫描、800KB/二进制/40000 上限守卫、10 分钟内存+原子磁盘快照缓存、
// 隔离式单飞、代际防旧覆写与深拷贝返回，消除 onDemand 空闲回收后的冷启动重扫。
package symbols

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	defaultScanTimeout     = 2 * time.Minute
	diskCacheVersion       = 1
	maxDiskSnapshotBytes   = 32 * 1024 * 1024
	maxDiskSnapshotEntries = 32
)

type cacheEntry struct {
	index     *WorkspaceIndex
	expiresAt time.Time
	gen       uint64
}

type diskSnapshot struct {
	Version   int             `json:"version"`
	Root      string          `json:"root"`
	ExpiresAt time.Time       `json:"expiresAt"`
	Index     *WorkspaceIndex `json:"index"`
}

type inflightBuild struct {
	done  chan struct{}
	index *WorkspaceIndex
	err   error
}

// Indexer 管理多个工作区根目录的符号索引构建、内存缓存与可选磁盘快照缓存。
type Indexer struct {
	mu          sync.RWMutex
	cache       map[string]cacheEntry
	inflight    map[string]*inflightBuild
	gen         map[string]uint64
	ttl         time.Duration
	scanTimeout time.Duration
	clock       Clock
	maxSyms     int
	cacheDir    string
	scanHook    func(ctx context.Context, root string)
}

// IndexerOptions 配置符号索引器的缓存周期、扫描超时、磁盘快照目录、时钟源与测试上限。
type IndexerOptions struct {
	CacheTTL    time.Duration
	ScanTimeout time.Duration
	Clock       Clock
	MaxSymbols  int
	CacheDir    string
}

// NewIndexer 创建一个带 10 分钟内存与可选磁盘快照缓存的符号索引器。
func NewIndexer(opts IndexerOptions) *Indexer {
	ttl := opts.CacheTTL
	if ttl <= 0 {
		ttl = DefaultCacheTTL
	}
	scanTimeout := opts.ScanTimeout
	if scanTimeout <= 0 {
		scanTimeout = defaultScanTimeout
	}
	clk := opts.Clock
	if clk == nil {
		clk = time.Now
	}
	maxSyms := opts.MaxSymbols
	if maxSyms <= 0 || maxSyms > MaxSymbols {
		maxSyms = MaxSymbols
	}
	return &Indexer{
		cache:       make(map[string]cacheEntry),
		inflight:    make(map[string]*inflightBuild),
		gen:         make(map[string]uint64),
		ttl:         ttl,
		scanTimeout: scanTimeout,
		clock:       clk,
		maxSyms:     maxSyms,
		cacheDir:    strings.TrimSpace(opts.CacheDir),
	}
}

// GetOrBuild 获取工作区符号索引：优先命中内存或磁盘有效快照，否则触发单飞扫描构建。
func (ix *Indexer) GetOrBuild(ctx context.Context, workspaceRoot string) (*WorkspaceIndex, error) {
	key, err := normalizeWorkspaceRoot(workspaceRoot)
	if err != nil {
		return nil, err
	}
	if entry, ok := ix.lookupCached(key); ok {
		return cloneWorkspaceIndex(entry.index, true), nil
	}
	return ix.buildCoalesced(ctx, key, false)
}

// Rebuild 忽略现有缓存，强制重建指定工作区的符号索引并刷新内存与磁盘快照。
func (ix *Indexer) Rebuild(ctx context.Context, workspaceRoot string) (*WorkspaceIndex, error) {
	key, err := normalizeWorkspaceRoot(workspaceRoot)
	if err != nil {
		return nil, err
	}
	return ix.buildCoalesced(ctx, key, true)
}

// Invalidate 清除指定工作区的内存与磁盘缓存，并递增代际号防止在途旧扫描回写过期结果。
func (ix *Indexer) Invalidate(workspaceRoot string) {
	key, err := normalizeWorkspaceRoot(workspaceRoot)
	if err != nil {
		return
	}
	ix.mu.Lock()
	ix.gen[key]++
	delete(ix.cache, key)
	delete(ix.inflight, key)
	ix.mu.Unlock()
	ix.removeDiskSnapshot(key)
}

// Stats 返回工作区最近一次有效缓存索引的统计快照（未构建或已过期时返回 ok=false）。
func (ix *Indexer) Stats(workspaceRoot string) (IndexStats, bool) {
	key, err := normalizeWorkspaceRoot(workspaceRoot)
	if err != nil {
		return IndexStats{}, false
	}
	entry, ok := ix.lookupCached(key)
	if !ok {
		return IndexStats{}, false
	}
	st := entry.index.Stats.Clone()
	st.CacheHit = true
	return st, true
}

func (ix *Indexer) lookupCached(key string) (cacheEntry, bool) {
	now := ix.clock()
	ix.mu.RLock()
	entry, ok := ix.cache[key]
	ix.mu.RUnlock()
	if ok && now.Before(entry.expiresAt) {
		return entry, true
	}
	snap, ok := ix.loadDiskSnapshot(key, now)
	if !ok {
		return cacheEntry{}, false
	}
	ix.mu.Lock()
	// 因为在读盘期间可能已完成更新的扫描或失效，所以仅当内存仍无有效条目时水合磁盘快照。
	if cur, exists := ix.cache[key]; exists && now.Before(cur.expiresAt) {
		ix.mu.Unlock()
		return cur, true
	}
	hydrated := cacheEntry{
		index:     snap.Index,
		expiresAt: snap.ExpiresAt,
		gen:       ix.gen[key],
	}
	ix.cache[key] = hydrated
	ix.mu.Unlock()
	return hydrated, true
}

func (ix *Indexer) buildCoalesced(ctx context.Context, key string, force bool) (*WorkspaceIndex, error) {
	ix.mu.Lock()
	if !force {
		if entry, ok := ix.cache[key]; ok && ix.clock().Before(entry.expiresAt) {
			ix.mu.Unlock()
			return cloneWorkspaceIndex(entry.index, true), nil
		}
		if call, running := ix.inflight[key]; running {
			ix.mu.Unlock()
			return waitInflightBuild(ctx, call)
		}
	}

	ix.gen[key]++
	myGen := ix.gen[key]
	call := &inflightBuild{done: make(chan struct{})}
	if force {
		delete(ix.inflight, key)
	} else {
		ix.inflight[key] = call
	}
	ix.mu.Unlock()

	if !force {
		go ix.runBuild(context.Background(), key, myGen, call)
		return waitInflightBuild(ctx, call)
	}

	ix.runBuild(ctx, key, myGen, call)
	if call.err != nil {
		return nil, call.err
	}
	return cloneWorkspaceIndex(call.index, false), nil
}

func (ix *Indexer) runBuild(baseCtx context.Context, key string, myGen uint64, call *inflightBuild) {
	var (
		idx *WorkspaceIndex
		err error
	)
	scanCtx, cancel := context.WithTimeout(baseCtx, ix.scanTimeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("symbols scan panic: %v", r)
		}
		call.index = idx
		call.err = err
		var diskSnap *diskSnapshot
		ix.mu.Lock()
		if err == nil && myGen == ix.gen[key] {
			exp := ix.clock().Add(ix.ttl)
			ix.cache[key] = cacheEntry{
				index:     idx,
				expiresAt: exp,
				gen:       myGen,
			}
			diskSnap = &diskSnapshot{
				Version:   diskCacheVersion,
				Root:      key,
				ExpiresAt: exp,
				Index:     cloneWorkspaceIndex(idx, false),
			}
		}
		if ix.inflight[key] == call {
			delete(ix.inflight, key)
		}
		ix.mu.Unlock()
		if diskSnap != nil {
			ix.saveDiskSnapshot(key, diskSnap)
		}
		close(call.done)
	}()

	idx, err = ix.scanWorkspace(scanCtx, key)
}

func waitInflightBuild(ctx context.Context, call *inflightBuild) (*WorkspaceIndex, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-call.done:
		if call.err != nil {
			return nil, call.err
		}
		return cloneWorkspaceIndex(call.index, false), nil
	}
}

func cloneWorkspaceIndex(src *WorkspaceIndex, cacheHit bool) *WorkspaceIndex {
	if src == nil {
		return nil
	}
	syms := append([]Symbol(nil), src.Symbols...)
	st := src.Stats.Clone()
	st.CacheHit = cacheHit
	return &WorkspaceIndex{Root: src.Root, Symbols: syms, Stats: st}
}

func (ix *Indexer) diskSnapshotPath(key string) string {
	if ix.cacheDir == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(key))
	name := hex.EncodeToString(sum[:12]) + ".json"
	return filepath.Join(ix.cacheDir, name)
}

func (ix *Indexer) loadDiskSnapshot(key string, now time.Time) (diskSnapshot, bool) {
	p := ix.diskSnapshotPath(key)
	if p == "" {
		return diskSnapshot{}, false
	}
	raw, tooLarge, ok := readRegularFileBounded(p, maxDiskSnapshotBytes)
	if !ok || tooLarge {
		return diskSnapshot{}, false
	}
	var snap diskSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return diskSnapshot{}, false
	}
	if snap.Version != diskCacheVersion || snap.Root != key || snap.Index == nil || !now.Before(snap.ExpiresAt) {
		return diskSnapshot{}, false
	}
	return snap, true
}

func (ix *Indexer) saveDiskSnapshot(key string, snap *diskSnapshot) {
	p := ix.diskSnapshotPath(key)
	if p == "" || snap == nil {
		return
	}
	if err := os.MkdirAll(ix.cacheDir, 0o700); err != nil {
		return
	}
	raw, err := json.Marshal(snap)
	if err != nil || len(raw) > maxDiskSnapshotBytes {
		return
	}
	tmp, err := os.CreateTemp(ix.cacheDir, ".idx-*.tmp")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName) // 失败路径尽力清理临时快照文件。
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return
	}
	if err := tmp.Close(); err != nil {
		return
	}
	if err := os.Rename(tmpName, p); err != nil {
		return
	}
	cleanup = false
	ix.pruneDiskCache()
}

func (ix *Indexer) removeDiskSnapshot(key string) {
	if p := ix.diskSnapshotPath(key); p != "" {
		_ = os.Remove(p) // 删除不存在或已回收的缓存文件无害。
	}
}

func (ix *Indexer) pruneDiskCache() {
	if ix.cacheDir == "" {
		return
	}
	entries, err := os.ReadDir(ix.cacheDir)
	if err != nil {
		return
	}
	type fileMeta struct {
		path    string
		modTime time.Time
	}
	var files []fileMeta
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".json") {
			continue
		}
		info, iErr := de.Info()
		if iErr != nil {
			continue
		}
		files = append(files, fileMeta{
			path:    filepath.Join(ix.cacheDir, de.Name()),
			modTime: info.ModTime(),
		})
	}
	if len(files) <= maxDiskSnapshotEntries {
		return
	}
	sort.Slice(files, func(i, j int) bool {
		return files[i].modTime.Before(files[j].modTime)
	})
	for _, f := range files[:len(files)-maxDiskSnapshotEntries] {
		_ = os.Remove(f.path) // 淘汰超限旧缓存失败不影响当前查询。
	}
}

func (ix *Indexer) scanWorkspace(ctx context.Context, root string) (*WorkspaceIndex, error) {
	if ix.scanHook != nil {
		ix.scanHook(ctx, root)
	}
	startWall := time.Now()
	builtAt := ix.clock()

	stats := IndexStats{
		WorkspaceRoot: root,
		BuiltAt:       builtAt,
		ByLanguage:    make(map[string]int),
	}
	var allSymbols []Symbol
	matcher := newIgnoreMatcher(root)

	var walk func(absDir, relDir string, m *ignoreMatcher) error
	walk = func(absDir, relDir string, m *ignoreMatcher) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(allSymbols) >= ix.maxSyms {
			stats.Truncated = true
			return nil
		}

		entries, err := os.ReadDir(absDir)
		if err != nil {
			return nil
		}
		sort.Slice(entries, func(i, j int) bool {
			return entries[i].Name() < entries[j].Name()
		})

		curMatcher := m
		if relDir != "" {
			curMatcher = m.withDir(absDir, relDir)
		}

		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			if len(allSymbols) >= ix.maxSyms {
				stats.Truncated = true
				return nil
			}
			name := entry.Name()
			absPath := filepath.Join(absDir, name)
			relPOSIX := name
			if relDir != "" {
				relPOSIX = path.Join(relDir, name)
			}

			// 先 Lstat 跳过符号链接，防止循环软链与目录外越界扫描。
			info, lErr := os.Lstat(absPath)
			if lErr != nil || info.Mode()&os.ModeSymlink != 0 {
				continue
			}
			if info.IsDir() {
				if curMatcher.isIgnored(relPOSIX, true) {
					continue
				}
				if err := walk(absPath, relPOSIX, curMatcher); err != nil {
					return err
				}
				continue
			}
			if !info.Mode().IsRegular() {
				continue
			}
			if curMatcher.isIgnored(relPOSIX, false) {
				continue
			}
			if specForFile(relPOSIX) == nil {
				continue
			}
			if info.Size() > MaxFileBytes {
				stats.SkippedLarge++
				continue
			}

			raw, tooLarge, ok := readRegularFileBounded(absPath, MaxFileBytes)
			if tooLarge {
				stats.SkippedLarge++
				continue
			}
			if !ok {
				continue
			}
			if IsBinaryContent(raw) {
				stats.SkippedBinary++
				continue
			}

			stats.FileCount++
			remain := ix.maxSyms - len(allSymbols)
			extracted, hitCap := ExtractFileSymbols(relPOSIX, raw, remain)
			for _, sym := range extracted {
				allSymbols = append(allSymbols, sym)
				stats.ByLanguage[sym.Language]++
				stats.IndexBytes += estimateSymbolBytes(sym)
			}
			if hitCap || len(allSymbols) >= ix.maxSyms {
				stats.Truncated = true
				return nil
			}
		}
		return nil
	}

	if err := walk(root, "", matcher); err != nil {
		return nil, err
	}
	stats.SymbolCount = len(allSymbols)
	stats.BuildDuration = time.Since(startWall)

	return &WorkspaceIndex{
		Root:    root,
		Symbols: allSymbols,
		Stats:   stats,
	}, nil
}

func readRegularFileBounded(absPath string, maxBytes int64) (raw []byte, tooLarge bool, ok bool) {
	f, err := os.Open(absPath)
	if err != nil {
		return nil, false, false
	}
	defer func() { _ = f.Close() }() // 只读文件关闭失败不影响已读结果。
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, false, false
	}
	if st.Size() > maxBytes {
		return nil, true, false
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, false, false
	}
	if int64(len(data)) > maxBytes {
		return nil, true, false
	}
	return data, false, true
}

func normalizeWorkspaceRoot(root string) (string, error) {
	trimmed := strings.TrimSpace(root)
	if trimmed == "" {
		return "", ErrWorkspaceRequired
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("stat workspace %s: %w", abs, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("workspace path is not a directory: %s", abs)
	}
	if real, rErr := filepath.EvalSymlinks(abs); rErr == nil {
		abs = real
	}
	return filepath.Clean(abs), nil
}
