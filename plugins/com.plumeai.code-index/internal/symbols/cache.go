// cache.go 实现工作区符号单遍流式扫描、800KB/二进制/40000 上限守卫、纯磁盘索引持久化（零常驻符号堆）、
// 隔离式单飞与代际防旧覆写；无 CacheDir 的单测模式复用同一紧凑流式编码落内存字节切片。
package symbols

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	defaultScanTimeout = 2 * time.Minute
	maxMemFallbackKeys = 2
)

type memFallbackEntry struct {
	meta     diskMeta
	blob     []byte
	lastUsed time.Time
}

type inflightBuild struct {
	done  chan struct{}
	stats IndexStats
	err   error
}

// Indexer 管理多个工作区根目录的符号索引构建与纯磁盘流式索引存储。
// 当配置 CacheDir 时（生产默认），全部符号持久化在磁盘，进程内存不常驻任何工作区符号表。
type Indexer struct {
	mu          sync.RWMutex
	mem         map[string]memFallbackEntry // 仅在 CacheDir 为空的单测中保存紧凑编码字节流。
	inflight    map[string]*inflightBuild
	gen         map[string]uint64
	ttl         time.Duration
	scanTimeout time.Duration
	clock       Clock
	maxSyms     int
	cacheDir    string
	scanHook    func(ctx context.Context, root string)
}

// IndexerOptions 配置符号索引器的缓存周期、扫描超时、磁盘索引目录、时钟源与测试上限。
type IndexerOptions struct {
	CacheTTL    time.Duration
	ScanTimeout time.Duration
	Clock       Clock
	MaxSymbols  int
	CacheDir    string
}

// NewIndexer 创建一个带 10 分钟 TTL 的纯磁盘流式符号索引器。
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
		mem:         make(map[string]memFallbackEntry),
		inflight:    make(map[string]*inflightBuild),
		gen:         make(map[string]uint64),
		ttl:         ttl,
		scanTimeout: scanTimeout,
		clock:       clk,
		maxSyms:     maxSyms,
		cacheDir:    strings.TrimSpace(opts.CacheDir),
	}
}

// GetOrBuild 获取工作区完整符号索引：优先命中有效磁盘索引并按需解码，否则触发单飞扫描构建。
func (ix *Indexer) GetOrBuild(ctx context.Context, workspaceRoot string) (*WorkspaceIndex, error) {
	key, err := normalizeWorkspaceRoot(workspaceRoot)
	if err != nil {
		return nil, err
	}
	st, cacheHit, err := ix.ensureBuilt(ctx, key, false)
	if err != nil {
		return nil, err
	}
	idx, err := ix.loadWorkspaceIndex(key, st, cacheHit)
	if err == nil {
		return idx, nil
	}
	// 因为磁盘索引可能被并发清理或外部破坏，所以兜底强制重建一次。
	st, _, err = ix.ensureBuilt(ctx, key, true)
	if err != nil {
		return nil, err
	}
	return ix.loadWorkspaceIndex(key, st, false)
}

// Rebuild 忽略现有索引，强制重建指定工作区并返回完整符号快照。
func (ix *Indexer) Rebuild(ctx context.Context, workspaceRoot string) (*WorkspaceIndex, error) {
	key, err := normalizeWorkspaceRoot(workspaceRoot)
	if err != nil {
		return nil, err
	}
	st, _, err := ix.ensureBuilt(ctx, key, true)
	if err != nil {
		return nil, err
	}
	return ix.loadWorkspaceIndex(key, st, false)
}

// RebuildStats 忽略现有索引，流式重建并落盘指定工作区，仅返回统计元数据而不把符号加载进内存。
func (ix *Indexer) RebuildStats(ctx context.Context, workspaceRoot string) (IndexStats, error) {
	key, err := normalizeWorkspaceRoot(workspaceRoot)
	if err != nil {
		return IndexStats{}, err
	}
	st, _, err := ix.ensureBuilt(ctx, key, true)
	if err != nil {
		return IndexStats{}, err
	}
	return st, nil
}

// Search 直接在磁盘流式索引上执行过滤与打分，不把全量符号表加载到内存。
func (ix *Indexer) Search(ctx context.Context, workspaceRoot string, opts QueryOptions) (SearchResult, error) {
	query := strings.TrimSpace(opts.Query)
	if opts.Interactive && utf8.RuneCountInString(query) < MinInteractiveQueryRunes {
		return SearchResult{}, ErrQueryTooShort
	}
	if query == "" && NormalizeLanguage(opts.Language) == "" && NormalizeKind(opts.Kind) == "" && strings.TrimSpace(opts.PathPrefix) == "" {
		return SearchResult{}, ErrEmptyQuery
	}

	key, err := normalizeWorkspaceRoot(workspaceRoot)
	if err != nil {
		return SearchResult{}, err
	}
	st, cacheHit, err := ix.ensureBuilt(ctx, key, false)
	if err != nil {
		return SearchResult{}, err
	}
	res, err := ix.searchStored(key, st, cacheHit, opts)
	if err == nil {
		return res, nil
	}
	// 若磁盘索引文件在读取前被外部删除或损坏，触发一次自愈重建再检。
	st, _, err = ix.ensureBuilt(ctx, key, true)
	if err != nil {
		return SearchResult{}, err
	}
	return ix.searchStored(key, st, false, opts)
}

// Invalidate 清除指定工作区的磁盘索引文件（及单测内存兜底），并递增代际号防止在途旧扫描回写过期结果。
func (ix *Indexer) Invalidate(workspaceRoot string) {
	key, err := normalizeWorkspaceRoot(workspaceRoot)
	if err != nil {
		return
	}
	ix.mu.Lock()
	ix.gen[key]++
	delete(ix.mem, key)
	delete(ix.inflight, key)
	ix.removeDiskFilesLocked(key)
	ix.mu.Unlock()
}

// Stats 仅读取轻量元数据文件（< 1KB）返回工作区最近一次有效索引统计，不加载任何符号数据。
func (ix *Indexer) Stats(workspaceRoot string) (IndexStats, bool) {
	key, err := normalizeWorkspaceRoot(workspaceRoot)
	if err != nil {
		return IndexStats{}, false
	}
	meta, ok := ix.lookupMeta(key)
	if !ok {
		return IndexStats{}, false
	}
	st := meta.Stats.Clone()
	st.CacheHit = true
	return st, true
}

func (ix *Indexer) lookupMeta(key string) (diskMeta, bool) {
	now := ix.clock()
	ix.mu.RLock()
	defer ix.mu.RUnlock()

	if ix.cacheDir != "" {
		metaPath, idxPath := ix.diskPaths(key)
		meta, ok := readDiskMeta(metaPath, key, now)
		if !ok {
			return diskMeta{}, false
		}
		// 轻量 Stat 确认对应符号体文件存在，避免仅剩元数据文件时误报缓存命中。
		if info, err := os.Stat(idxPath); err != nil || !info.Mode().IsRegular() {
			return diskMeta{}, false
		}
		return meta, true
	}

	entry, ok := ix.mem[key]
	if !ok || !now.Before(entry.meta.ExpiresAt) {
		return diskMeta{}, false
	}
	return entry.meta, true
}

func (ix *Indexer) ensureBuilt(ctx context.Context, key string, force bool) (IndexStats, bool, error) {
	if !force {
		if meta, ok := ix.lookupMeta(key); ok {
			st := meta.Stats.Clone()
			st.CacheHit = true
			return st, true, nil
		}
	}

	ix.mu.Lock()
	if !force {
		if call, running := ix.inflight[key]; running {
			ix.mu.Unlock()
			st, err := waitInflightBuild(ctx, call)
			return st, false, err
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
		st, err := waitInflightBuild(ctx, call)
		return st, false, err
	}

	ix.runBuild(ctx, key, myGen, call)
	if call.err != nil {
		return IndexStats{}, false, call.err
	}
	st := call.stats.Clone()
	st.CacheHit = false
	return st, false, nil
}

func (ix *Indexer) runBuild(baseCtx context.Context, key string, myGen uint64, call *inflightBuild) {
	var (
		stats    IndexStats
		tmpIdx   string
		memBlob  []byte
		err      error
		keepPref string
	)
	scanCtx, cancel := context.WithTimeout(baseCtx, ix.scanTimeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("symbols scan panic: %v", r)
		}
		if tmpIdx != "" {
			_ = os.Remove(tmpIdx) // 未提交或异常路径尽力清理临时索引文件。
		}
		call.stats = stats.Clone()
		call.err = err
		ix.mu.Lock()
		if ix.inflight[key] == call {
			delete(ix.inflight, key)
		}
		ix.mu.Unlock()
		close(call.done)
	}()

	if ix.cacheDir != "" {
		if mkErr := os.MkdirAll(ix.cacheDir, 0o700); mkErr != nil {
			err = mkErr
			return
		}
		tmpFile, cErr := os.CreateTemp(ix.cacheDir, ".idx-*.tmp")
		if cErr != nil {
			err = cErr
			return
		}
		tmpIdx = tmpFile.Name()
		if chErr := tmpFile.Chmod(0o600); chErr != nil {
			_ = tmpFile.Close()
			err = chErr
			return
		}
		stats, err = ix.scanWorkspaceToWriter(scanCtx, key, tmpFile)
		if closeErr := tmpFile.Close(); err == nil && closeErr != nil {
			err = closeErr
		}
		if err != nil {
			return
		}
		if info, stErr := os.Stat(tmpIdx); stErr != nil || info.Size() > maxDiskSnapshotBytes {
			if stErr != nil {
				err = stErr
			} else {
				err = fmt.Errorf("symbol index exceeds %d-byte limit", maxDiskSnapshotBytes)
			}
			return
		}

		metaPath, idxPath := ix.diskPaths(key)
		keepPref = ix.diskPrefix(key)
		ix.mu.Lock()
		if myGen == ix.gen[key] {
			meta := diskMeta{
				Version:   diskCacheVersion,
				Root:      key,
				ExpiresAt: ix.clock().Add(ix.ttl),
				Stats:     stats.Clone(),
			}
			// 因为读取端先验元数据再开符号体，所以必须先原子落盘 .idx，再原子替换 .meta.json。
			if rErr := os.Rename(tmpIdx, idxPath); rErr != nil {
				err = rErr
			} else {
				tmpIdx = ""
				if mErr := writeDiskMetaAtomic(metaPath, meta); mErr != nil {
					_ = os.Remove(idxPath) // 元数据写入失败时回滚孤立符号体文件。
					err = mErr
				}
			}
		}
		ix.mu.Unlock()
		if err == nil && keepPref != "" {
			ix.pruneDiskCache(keepPref)
		}
		return
	}

	var buf bytes.Buffer
	stats, err = ix.scanWorkspaceToWriter(scanCtx, key, &buf)
	if err != nil {
		return
	}
	memBlob = buf.Bytes()
	now := ix.clock()
	ix.mu.Lock()
	if myGen == ix.gen[key] {
		ix.storeMemFallbackLocked(key, memFallbackEntry{
			meta: diskMeta{
				Version:   diskCacheVersion,
				Root:      key,
				ExpiresAt: now.Add(ix.ttl),
				Stats:     stats.Clone(),
			},
			blob:     memBlob,
			lastUsed: now,
		}, now)
	}
	ix.mu.Unlock()
}

func (ix *Indexer) storeMemFallbackLocked(key string, entry memFallbackEntry, now time.Time) {
	for k, e := range ix.mem {
		if k != key && !now.Before(e.meta.ExpiresAt) {
			delete(ix.mem, k)
		}
	}
	ix.mem[key] = entry
	for len(ix.mem) > maxMemFallbackKeys {
		var victim string
		var oldest time.Time
		for k, e := range ix.mem {
			if k == key {
				continue
			}
			if victim == "" || e.lastUsed.Before(oldest) {
				victim = k
				oldest = e.lastUsed
			}
		}
		if victim == "" {
			break
		}
		delete(ix.mem, victim)
	}
}

func waitInflightBuild(ctx context.Context, call *inflightBuild) (IndexStats, error) {
	select {
	case <-ctx.Done():
		return IndexStats{}, ctx.Err()
	case <-call.done:
		if call.err != nil {
			return IndexStats{}, call.err
		}
		st := call.stats.Clone()
		st.CacheHit = false
		return st, nil
	}
}

func (ix *Indexer) loadWorkspaceIndex(key string, stats IndexStats, cacheHit bool) (*WorkspaceIndex, error) {
	st := stats.Clone()
	st.CacheHit = cacheHit
	syms := make([]Symbol, 0, st.SymbolCount)

	err := ix.withStoredReader(key, func(r io.Reader) error {
		curFile := ""
		curLang := ""
		return streamIndex(r, func(fileBytes, langBytes []byte) bool {
			curFile = string(fileBytes)
			curLang = canonicalLangBytes(langBytes)
			return true
		}, func(_, _ []byte, line int, kindBytes, nameBytes, contBytes []byte) error {
			syms = append(syms, Symbol{
				Name:      string(nameBytes),
				Kind:      canonicalKindBytes(kindBytes),
				Language:  curLang,
				File:      curFile,
				Line:      line,
				Container: string(contBytes),
			})
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	return &WorkspaceIndex{
		Root:    key,
		Symbols: syms,
		Stats:   st,
	}, nil
}

func (ix *Indexer) searchStored(key string, stats IndexStats, cacheHit bool, opts QueryOptions) (SearchResult, error) {
	st := stats.Clone()
	st.CacheHit = cacheHit
	var res SearchResult
	err := ix.withStoredReader(key, func(r io.Reader) error {
		var sErr error
		res, sErr = searchIndexReader(r, st, opts)
		return sErr
	})
	return res, err
}

func (ix *Indexer) withStoredReader(key string, fn func(r io.Reader) error) error {
	// 持读锁保护磁盘文件原子替换（尤其适配 Windows 平台覆盖重命名），允许并发查询并行读取。
	ix.mu.RLock()
	defer ix.mu.RUnlock()

	if ix.cacheDir != "" {
		_, idxPath := ix.diskPaths(key)
		f, err := os.Open(idxPath)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }() // 只读索引文件关闭失败不影响已完成检索。
		return fn(f)
	}

	entry, ok := ix.mem[key]
	if !ok {
		return os.ErrNotExist
	}
	return fn(bytes.NewReader(entry.blob))
}

func (ix *Indexer) diskPrefix(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:12])
}

func (ix *Indexer) diskPaths(key string) (metaPath, idxPath string) {
	if ix.cacheDir == "" {
		return "", ""
	}
	pref := ix.diskPrefix(key)
	return filepath.Join(ix.cacheDir, pref+".meta.json"), filepath.Join(ix.cacheDir, pref+".idx")
}

func (ix *Indexer) removeDiskFilesLocked(key string) {
	metaPath, idxPath := ix.diskPaths(key)
	if metaPath != "" {
		_ = os.Remove(metaPath) // 删除不存在或已回收的缓存文件无害。
	}
	if idxPath != "" {
		_ = os.Remove(idxPath) // 删除不存在或已回收的缓存文件无害。
	}
}

func (ix *Indexer) pruneDiskCache(keepPrefix string) {
	if ix.cacheDir == "" {
		return
	}
	entries, err := os.ReadDir(ix.cacheDir)
	if err != nil {
		return
	}
	type pairMeta struct {
		prefix  string
		modTime time.Time
	}
	metaSet := make(map[string]struct{})
	var pairs []pairMeta
	var idxFiles []string

	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		switch {
		case strings.HasSuffix(name, ".meta.json"):
			pref := strings.TrimSuffix(name, ".meta.json")
			metaSet[pref] = struct{}{}
			info, iErr := de.Info()
			if iErr != nil {
				continue
			}
			pairs = append(pairs, pairMeta{prefix: pref, modTime: info.ModTime()})
		case strings.HasSuffix(name, ".idx"):
			idxFiles = append(idxFiles, name)
		case strings.HasSuffix(name, ".json"):
			// 清理旧 v1 整块 JSON 快照，释放历史残留磁盘空间。
			_ = os.Remove(filepath.Join(ix.cacheDir, name)) // 清理历史旧格式缓存失败不影响本次写入。
		}
	}

	ix.mu.Lock()
	defer ix.mu.Unlock()

	for _, name := range idxFiles {
		pref := strings.TrimSuffix(name, ".idx")
		if pref == keepPrefix {
			continue
		}
		if _, ok := metaSet[pref]; !ok {
			_ = os.Remove(filepath.Join(ix.cacheDir, name)) // 清理无配对元数据的孤立索引文件。
		}
	}

	if len(pairs) <= maxDiskSnapshotEntries {
		return
	}
	sort.Slice(pairs, func(i, j int) bool {
		return pairs[i].modTime.Before(pairs[j].modTime)
	})
	toRemove := len(pairs) - maxDiskSnapshotEntries
	for _, p := range pairs {
		if toRemove <= 0 {
			break
		}
		if p.prefix == keepPrefix {
			continue
		}
		_ = os.Remove(filepath.Join(ix.cacheDir, p.prefix+".meta.json")) // 淘汰超限旧缓存失败不影响当前查询。
		_ = os.Remove(filepath.Join(ix.cacheDir, p.prefix+".idx"))       // 淘汰超限旧缓存失败不影响当前查询。
		toRemove--
	}
}

func (ix *Indexer) scanWorkspaceToWriter(ctx context.Context, root string, out io.Writer) (IndexStats, error) {
	if ix.scanHook != nil {
		ix.scanHook(ctx, root)
	}
	startWall := time.Now()
	builtAt := ix.clock()

	iw, err := newIndexWriter(out)
	if err != nil {
		return IndexStats{}, err
	}

	stats := IndexStats{
		WorkspaceRoot: root,
		BuiltAt:       builtAt,
		ByLanguage:    make(map[string]int),
	}
	symbolCount := 0
	matcher := newIgnoreMatcher(root)
	// 单线程顺序遍历全程复用同一读文件缓冲（最大 800KB），消除数千文件反复分配与倍增。
	readBuf := make([]byte, 0, 32*1024)

	var walk func(absDir, relDir string, m *ignoreMatcher) error
	walk = func(absDir, relDir string, m *ignoreMatcher) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if symbolCount >= ix.maxSyms {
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
			if symbolCount >= ix.maxSyms {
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
			spec := specForFile(relPOSIX)
			if spec == nil {
				continue
			}
			if info.Size() > MaxFileBytes {
				stats.SkippedLarge++
				continue
			}

			var raw []byte
			var tooLarge, ok bool
			raw, readBuf, tooLarge, ok = readRegularFileInto(absPath, MaxFileBytes, readBuf)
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
			remain := ix.maxSyms - symbolCount
			wroteFileHeader := false
			var writeErr error
			hitCap := scanFileSymbols(relPOSIX, raw, remain, func(sym extractedSymbol) {
				if writeErr != nil {
					return
				}
				if !wroteFileHeader {
					if err := iw.WriteFile(relPOSIX, sym.Language); err != nil {
						writeErr = err
						return
					}
					wroteFileHeader = true
					stats.IndexBytes += int64(len(relPOSIX))
				}
				if err := iw.WriteSymbol(sym.Line, sym.Kind, sym.Name, sym.Container); err != nil {
					writeErr = err
					return
				}
				symbolCount++
				stats.ByLanguage[sym.Language]++
				stats.IndexBytes += estimateCompactSymbolBytes(sym.Name, sym.Container)
			})
			if writeErr != nil {
				return writeErr
			}
			if hitCap || symbolCount >= ix.maxSyms {
				stats.Truncated = true
				return nil
			}
		}
		return nil
	}

	if err := walk(root, "", matcher); err != nil {
		return IndexStats{}, err
	}
	if err := iw.Flush(); err != nil {
		return IndexStats{}, err
	}
	stats.SymbolCount = symbolCount
	stats.BuildDuration = time.Since(startWall)
	return stats, nil
}

// readRegularFileInto 复用调用方提供的字节切片读取受限常规文件，避免 io.ReadAll 反复扩容。
func readRegularFileInto(absPath string, maxBytes int64, buf []byte) (data []byte, nextBuf []byte, tooLarge bool, ok bool) {
	f, err := os.Open(absPath)
	if err != nil {
		return nil, buf, false, false
	}
	defer func() { _ = f.Close() }() // 只读文件关闭失败不影响已读结果。
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, buf, false, false
	}
	size := st.Size()
	if size > maxBytes {
		return nil, buf, true, false
	}

	wantCap := int(size) + 1
	if wantCap < 512 {
		wantCap = 512
	}
	if int64(wantCap) > maxBytes+1 {
		wantCap = int(maxBytes) + 1
	}
	if cap(buf) < wantCap {
		buf = make([]byte, 0, wantCap)
	}
	buf = buf[:0]

	limit := int(maxBytes) + 1
	for len(buf) < limit {
		if len(buf) == cap(buf) {
			grow := cap(buf) * 2
			if grow > limit {
				grow = limit
			}
			expanded := make([]byte, len(buf), grow)
			copy(expanded, buf)
			buf = expanded
		}
		n, rErr := f.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if rErr != nil {
			if errors.Is(rErr, io.EOF) {
				break
			}
			return nil, buf[:0], false, false
		}
	}
	if int64(len(buf)) > maxBytes {
		return nil, buf[:0], true, false
	}
	return buf, buf, false, true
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
