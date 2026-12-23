// store.go 实现基于 PLUME_PLUGIN_DATA_DIR/sessions/<safe>.jsonl 的按会话遥测追加存储、
// 有界内存 LRU 缓存、崩溃残行容错读取、单调序号丢帧统计、截断原子重写与磁盘配额自动清理。
package trace

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	envPluginDataDir       = "PLUME_PLUGIN_DATA_DIR"
	defaultMaxMemSessions  = 32
	defaultMaxDiskSessions = 200
	defaultMaxDiskBytes    = int64(50) << 20 // 50 MiB
	maxJSONLLineBytes      = 1 << 20         // 1 MiB 单行读取上限，防止畸形文件撑爆内存
	gcCheckWriteInterval   = 32
	traceMetaKindSeqFloor  = "seq_floor"
	maxReorderWindow       = 1024
)

type traceMetaLine struct {
	Meta string `json:"_traceMeta"`
	Seq  int64  `json:"seq"`
}

// seqFloorPoint 记录截断发生时在事件列表中的位置与已观测到的最高单调序号基线。
type seqFloorPoint struct {
	afterIndex int
	seq        int64
}

// StoreOptions 配置本地 JSONL 遥测存储目录与内存/磁盘配额边界。
type StoreOptions struct {
	DataDir         string
	MaxMemSessions  int
	MaxDiskSessions int
	MaxDiskBytes    int64
}

// SessionSnapshot 描述单个会话当前在本地存储中的遥测事件列表与统计元数据。
type SessionSnapshot struct {
	Events       []pluginapi.TelemetryEvent
	DroppedCount int64
	Version      uint64
	EngineID     string
}

type cachedSession struct {
	events         []pluginapi.TelemetryEvent
	markers        []seqFloorPoint
	lastSeq        int64
	epochFloor     int64
	epochMinSeq    int64
	epochStartIdx  int
	missingSeqs    map[int64]struct{}
	settledDropped int64
	droppedCount   int64
	version        uint64
	engineID       string
}

// Store 维护按会话隔离的 JSONL 遥测持久化存储与内存 LRU 缓存（并发安全）。
type Store struct {
	sessionsDir     string
	maxMemSessions  int
	maxDiskSessions int
	maxDiskBytes    int64

	mu              sync.Mutex
	cache           map[string]*cachedSession
	lruOrder        []string
	globalVer       uint64
	writesSinceGC   int
	approxDiskBytes int64
}

// NewStore 创建调用轨迹本地存储实例；未显式传入 DataDir 时读取 PLUME_PLUGIN_DATA_DIR。
func NewStore(opts StoreOptions) *Store {
	dataDir := strings.TrimSpace(opts.DataDir)
	if dataDir == "" {
		dataDir = strings.TrimSpace(os.Getenv(envPluginDataDir))
	}
	if dataDir == "" {
		dataDir = filepath.Join(os.TempDir(), "plume-trace-data")
	}
	maxMem := opts.MaxMemSessions
	if maxMem <= 0 {
		maxMem = defaultMaxMemSessions
	}
	maxDiskSess := opts.MaxDiskSessions
	if maxDiskSess <= 0 {
		maxDiskSess = defaultMaxDiskSessions
	}
	maxDiskBytes := opts.MaxDiskBytes
	if maxDiskBytes <= 0 {
		maxDiskBytes = defaultMaxDiskBytes
	}
	return &Store{
		sessionsDir:     filepath.Join(dataDir, "sessions"),
		maxMemSessions:  maxMem,
		maxDiskSessions: maxDiskSess,
		maxDiskBytes:    maxDiskBytes,
		cache:           make(map[string]*cachedSession),
	}
}

// SessionsDir 返回会话 JSONL 文件所在目录路径。
func (s *Store) SessionsDir() string {
	return s.sessionsDir
}

// Append 将单条校验通过的遥测事件追加到会话 JSONL 文件并同步更新内存缓存与丢帧计数。
func (s *Store) Append(ev pluginapi.TelemetryEvent) (uint64, error) {
	if err := ev.Validate(); err != nil {
		return 0, err
	}
	line, err := json.Marshal(ev)
	if err != nil {
		return 0, fmt.Errorf("marshal telemetry event: %w", err)
	}
	line = append(line, '\n')

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := os.MkdirAll(s.sessionsDir, 0o700); err != nil {
		return 0, fmt.Errorf("create sessions dir: %w", err)
	}
	path := s.sessionFilePath(ev.SessionID)
	_, statErr := os.Stat(path)
	isNewFile := os.IsNotExist(statErr)

	rec, _, err := s.loadIntoCacheLocked(ev.SessionID)
	if err != nil {
		return 0, err
	}
	if rec == nil {
		rec = &cachedSession{}
		s.cache[ev.SessionID] = rec
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, fmt.Errorf("open session trace file: %w", err)
	}
	_, writeErr := f.Write(line)
	closeErr := f.Close()
	if writeErr != nil {
		return 0, fmt.Errorf("append session trace line: %w", writeErr)
	}
	if closeErr != nil {
		return 0, fmt.Errorf("close session trace file: %w", closeErr)
	}

	applyEventToRecord(rec, ev)
	s.globalVer++
	rec.version = s.globalVer
	s.touchLRULocked(ev.SessionID)

	s.writesSinceGC++
	s.approxDiskBytes += int64(len(line))
	if isNewFile || s.writesSinceGC >= gcCheckWriteInterval || s.approxDiskBytes > s.maxDiskBytes {
		s.writesSinceGC = 0
		_ = s.gcDiskLocked(ev.SessionID)
	}
	return rec.version, nil
}

// Events 读取指定会话的全部有效遥测事件快照；本地无文件时返回 found=false。
func (s *Store) Events(sessionID string) (SessionSnapshot, bool, error) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return SessionSnapshot{}, false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, found, err := s.loadIntoCacheLocked(sid)
	if err != nil || !found || rec == nil || len(rec.events) == 0 {
		return SessionSnapshot{}, false, err
	}
	s.touchLRULocked(sid)
	out := make([]pluginapi.TelemetryEvent, len(rec.events))
	copy(out, rec.events)
	return SessionSnapshot{
		Events:       out,
		DroppedCount: rec.droppedCount,
		Version:      rec.version,
		EngineID:     rec.engineID,
	}, true, nil
}

// DeleteSession 删除指定会话的内存缓存与本地 JSONL 文件。
func (s *Store) DeleteSession(sessionID string) (uint64, error) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	s.evictKeyLocked(sid)
	path := s.sessionFilePath(sid)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return 0, fmt.Errorf("remove session trace file: %w", err)
	}
	s.globalVer++
	return s.globalVer, nil
}

// TruncateAfter 清除指定会话中时间戳 >= cutoffMs 的遥测事件，并以原子重写方式更新本地文件。
// 截断时保留已观测到的最高单调序号基线（seq_floor），防止宿主继续递增序号时误报丢帧。
func (s *Store) TruncateAfter(sessionID string, cutoffMs int64) (uint64, bool, error) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return 0, false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, found, err := s.loadIntoCacheLocked(sid)
	if err != nil || !found || rec == nil {
		return 0, false, err
	}

	floorSeq := rec.lastSeq
	kept := make([]pluginapi.TelemetryEvent, 0, len(rec.events))
	var keptMarkers []seqFloorPoint
	mIdx := 0
	removed := false
	for i, ev := range rec.events {
		for mIdx < len(rec.markers) && rec.markers[mIdx].afterIndex <= i {
			keptMarkers = appendSeqFloorPoint(keptMarkers, seqFloorPoint{
				afterIndex: len(kept),
				seq:        rec.markers[mIdx].seq,
			})
			if rec.markers[mIdx].seq > floorSeq {
				floorSeq = rec.markers[mIdx].seq
			}
			mIdx++
		}
		if ev.At < cutoffMs {
			kept = append(kept, ev)
		} else {
			removed = true
			if ev.Seq > floorSeq {
				floorSeq = ev.Seq
			}
		}
	}
	for ; mIdx < len(rec.markers); mIdx++ {
		if rec.markers[mIdx].seq > floorSeq {
			floorSeq = rec.markers[mIdx].seq
		}
	}
	if !removed {
		return rec.version, false, nil
	}

	var lastKeptSeq int64
	for _, ev := range kept {
		if ev.Seq > lastKeptSeq {
			lastKeptSeq = ev.Seq
		}
	}
	if floorSeq > lastKeptSeq {
		keptMarkers = appendSeqFloorPoint(keptMarkers, seqFloorPoint{
			afterIndex: len(kept),
			seq:        floorSeq,
		})
	}

	path := s.sessionFilePath(sid)
	if len(kept) == 0 && len(keptMarkers) == 0 {
		s.evictKeyLocked(sid)
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return 0, false, fmt.Errorf("remove truncated session trace file: %w", err)
		}
		s.globalVer++
		return s.globalVer, true, nil
	}

	if err := writeJSONLAtomic(s.sessionsDir, path, kept, keptMarkers); err != nil {
		return 0, false, err
	}
	rebuilt := rebuildCachedSession(kept, keptMarkers)
	s.globalVer++
	rebuilt.version = s.globalVer
	s.cache[sid] = rebuilt
	s.touchLRULocked(sid)
	return rebuilt.version, true, nil
}

// EnforceQuota 立即执行磁盘配额 LRU 清理（文件数 ≤ MaxDiskSessions 且总字节 ≤ MaxDiskBytes）。
func (s *Store) EnforceQuota() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gcDiskLocked("")
}

func (s *Store) loadIntoCacheLocked(sessionID string) (*cachedSession, bool, error) {
	if rec, ok := s.cache[sessionID]; ok {
		return rec, true, nil
	}
	path := s.sessionFilePath(sessionID)
	events, markers, exists, err := readSessionJSONL(path)
	if err != nil || !exists {
		return nil, false, err
	}
	rec := rebuildCachedSession(events, markers)
	s.globalVer++
	rec.version = s.globalVer
	s.cache[sessionID] = rec
	s.touchLRULocked(sessionID)
	return rec, true, nil
}

func rebuildCachedSession(events []pluginapi.TelemetryEvent, markers []seqFloorPoint) *cachedSession {
	rec := &cachedSession{
		events:  make([]pluginapi.TelemetryEvent, 0, len(events)),
		markers: append([]seqFloorPoint(nil), markers...),
	}
	mIdx := 0
	for i, ev := range events {
		for mIdx < len(markers) && markers[mIdx].afterIndex <= i {
			applySeqFloorToRecord(rec, markers[mIdx].seq)
			mIdx++
		}
		applyEventToRecord(rec, ev)
	}
	for ; mIdx < len(markers); mIdx++ {
		applySeqFloorToRecord(rec, markers[mIdx].seq)
	}
	return rec
}

func applySeqFloorToRecord(rec *cachedSession, floorSeq int64) {
	if floorSeq <= rec.lastSeq {
		return
	}
	// 截断基线推进表示该位置之前（含 floorSeq）的事件属于有意裁除，不计入丢帧，同时收拢乱序重排窗口起点。
	rec.settledDropped += int64(len(rec.missingSeqs))
	clear(rec.missingSeqs)
	rec.lastSeq = floorSeq
	rec.epochFloor = floorSeq
	rec.epochMinSeq = 0
	rec.epochStartIdx = len(rec.events)
	rec.droppedCount = rec.settledDropped
}

func appendSeqFloorPoint(list []seqFloorPoint, pt seqFloorPoint) []seqFloorPoint {
	if pt.seq <= 0 {
		return list
	}
	if n := len(list); n > 0 && list[n-1].afterIndex == pt.afterIndex {
		if pt.seq > list[n-1].seq {
			list[n-1].seq = pt.seq
		}
		return list
	}
	return append(list, pt)
}

func applyEventToRecord(rec *cachedSession, ev pluginapi.TelemetryEvent) {
	if strings.TrimSpace(ev.EngineID) != "" {
		rec.engineID = strings.TrimSpace(ev.EngineID)
	}
	if ev.Seq <= 0 {
		rec.events = append(rec.events, ev)
		return
	}
	if rec.lastSeq == 0 {
		rec.lastSeq = ev.Seq
		rec.epochMinSeq = ev.Seq
		rec.events = append(rec.events, ev)
		return
	}
	if ev.Seq > rec.lastSeq {
		if ev.Seq > rec.lastSeq+1 {
			recordMissingGap(rec, rec.lastSeq+1, ev.Seq-1)
		}
		rec.lastSeq = ev.Seq
		if rec.epochMinSeq == 0 {
			rec.epochMinSeq = ev.Seq
		}
		rec.droppedCount = rec.settledDropped + int64(len(rec.missingSeqs))
		rec.events = append(rec.events, ev)
		return
	}
	// 迟到的小序号正好补齐当前纪元的跳号空洞（并发乱序或历史乱序 JSONL），回补丢帧计数并按 Seq 归位。
	if _, isMissing := rec.missingSeqs[ev.Seq]; isMissing {
		delete(rec.missingSeqs, ev.Seq)
		rec.droppedCount = rec.settledDropped + int64(len(rec.missingSeqs))
		insertEventOrderedInEpoch(rec, ev)
		return
	}
	// 会话起跑阶段可能出现 seq=2 抢先于 seq=1 落盘；若落在截断基线之上且早于当前纪元最小序号，则归位补齐而非误判重启。
	if rec.epochMinSeq > 0 && ev.Seq > rec.epochFloor && ev.Seq < rec.epochMinSeq && rec.epochMinSeq-ev.Seq <= maxReorderWindow {
		if ev.Seq+1 < rec.epochMinSeq {
			recordMissingGap(rec, ev.Seq+1, rec.epochMinSeq-1)
		}
		rec.epochMinSeq = ev.Seq
		rec.droppedCount = rec.settledDropped + int64(len(rec.missingSeqs))
		insertEventOrderedInEpoch(rec, ev)
		return
	}
	// 命中已见序号或低于截断基线说明宿主重启开启了新的 seq 纪元：结算旧纪元未补齐缺口后从新起点追踪。
	rec.settledDropped += int64(len(rec.missingSeqs))
	clear(rec.missingSeqs)
	rec.epochFloor = 0
	rec.epochMinSeq = ev.Seq
	rec.lastSeq = ev.Seq
	rec.epochStartIdx = len(rec.events)
	rec.droppedCount = rec.settledDropped
	rec.events = append(rec.events, ev)
}

func recordMissingGap(rec *cachedSession, from, to int64) {
	gap := to - from + 1
	if gap <= 0 {
		return
	}
	if gap > maxReorderWindow {
		rec.settledDropped += gap
		return
	}
	if rec.missingSeqs == nil {
		rec.missingSeqs = make(map[int64]struct{}, min(int(gap), 16))
	}
	for seq := from; seq <= to; seq++ {
		rec.missingSeqs[seq] = struct{}{}
	}
	if len(rec.missingSeqs) > maxReorderWindow {
		evictOldestMissingSeqs(rec, len(rec.missingSeqs)-maxReorderWindow)
	}
}

func evictOldestMissingSeqs(rec *cachedSession, excess int) {
	if excess <= 0 || len(rec.missingSeqs) == 0 {
		return
	}
	seqs := make([]int64, 0, len(rec.missingSeqs))
	for seq := range rec.missingSeqs {
		seqs = append(seqs, seq)
	}
	sort.Slice(seqs, func(i, j int) bool { return seqs[i] < seqs[j] })
	if excess > len(seqs) {
		excess = len(seqs)
	}
	for _, seq := range seqs[:excess] {
		delete(rec.missingSeqs, seq)
	}
	rec.settledDropped += int64(excess)
}

func insertEventOrderedInEpoch(rec *cachedSession, ev pluginapi.TelemetryEvent) {
	start := rec.epochStartIdx
	if start < 0 || start > len(rec.events) {
		start = len(rec.events)
	}
	insertAt := len(rec.events)
	for i := start; i < len(rec.events); i++ {
		if rec.events[i].Seq > ev.Seq {
			insertAt = i
			break
		}
	}
	rec.events = append(rec.events, pluginapi.TelemetryEvent{})
	copy(rec.events[insertAt+1:], rec.events[insertAt:])
	rec.events[insertAt] = ev
}

func (s *Store) touchLRULocked(sessionID string) {
	for i, id := range s.lruOrder {
		if id == sessionID {
			s.lruOrder = append(s.lruOrder[:i], s.lruOrder[i+1:]...)
			break
		}
	}
	s.lruOrder = append(s.lruOrder, sessionID)
	for len(s.lruOrder) > s.maxMemSessions {
		oldest := s.lruOrder[0]
		s.lruOrder = s.lruOrder[1:]
		delete(s.cache, oldest)
	}
}

func (s *Store) evictKeyLocked(sessionID string) {
	delete(s.cache, sessionID)
	for i, id := range s.lruOrder {
		if id == sessionID {
			s.lruOrder = append(s.lruOrder[:i], s.lruOrder[i+1:]...)
			break
		}
	}
}

func (s *Store) gcDiskLocked(protectSessionID string) error {
	entries, err := os.ReadDir(s.sessionsDir)
	if err != nil {
		if os.IsNotExist(err) {
			s.approxDiskBytes = 0
			return nil
		}
		return err
	}

	type fileMeta struct {
		name    string
		path    string
		size    int64
		modNano int64
	}
	protectName := ""
	if protectSessionID != "" {
		protectName = filepath.Base(s.sessionFilePath(protectSessionID))
	}

	var files []fileMeta
	var totalBytes int64
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".jsonl") {
			continue
		}
		info, err := de.Info()
		if err != nil {
			continue
		}
		sz := info.Size()
		totalBytes += sz
		files = append(files, fileMeta{
			name:    de.Name(),
			path:    filepath.Join(s.sessionsDir, de.Name()),
			size:    sz,
			modNano: info.ModTime().UnixNano(),
		})
	}
	s.approxDiskBytes = totalBytes

	if len(files) <= s.maxDiskSessions && totalBytes <= s.maxDiskBytes {
		return nil
	}

	// 按修改时间从旧到新排序，淘汰最久未写入的会话文件（保留当前正在写入的会话）。
	sort.Slice(files, func(i, j int) bool {
		if files[i].modNano != files[j].modNano {
			return files[i].modNano < files[j].modNano
		}
		return files[i].name < files[j].name
	})

	remainingCount := len(files)
	removedPaths := make(map[string]bool)
	for _, fm := range files {
		if remainingCount <= s.maxDiskSessions && totalBytes <= s.maxDiskBytes {
			break
		}
		if fm.name == protectName {
			continue
		}
		if err := os.Remove(fm.path); err == nil || os.IsNotExist(err) {
			remainingCount--
			totalBytes -= fm.size
			removedPaths[fm.name] = true
		}
	}
	if totalBytes < 0 {
		totalBytes = 0
	}
	s.approxDiskBytes = totalBytes

	// 同步剔除已被磁盘 GC 回收会话的内存缓存，保持内存与磁盘一致。
	if len(removedPaths) > 0 {
		for sid := range s.cache {
			if removedPaths[filepath.Base(s.sessionFilePath(sid))] {
				s.evictKeyLocked(sid)
			}
		}
	}
	return nil
}

func (s *Store) sessionFilePath(sessionID string) string {
	return filepath.Join(s.sessionsDir, safeSessionFilename(sessionID))
}

// safeSessionFilename 将任意会话 ID 确定性映射为跨平台无碰撞、零路径穿越的安全文件名。
func safeSessionFilename(sessionID string) string {
	sum := sha256.Sum256([]byte(sessionID))
	hashHex := hex.EncodeToString(sum[:8])
	var prefix strings.Builder
	prefix.Grow(32)
	for i := 0; i < len(sessionID) && prefix.Len() < 32; i++ {
		c := sessionID[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			prefix.WriteByte(c)
		} else {
			prefix.WriteByte('_')
		}
	}
	clean := strings.Trim(prefix.String(), "_")
	if clean == "" {
		clean = "sess"
	}
	return clean + "_" + hashHex + ".jsonl"
}

func readSessionJSONL(path string) ([]pluginapi.TelemetryEvent, []seqFloorPoint, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, false, nil
		}
		return nil, nil, false, fmt.Errorf("open session trace file: %w", err)
	}
	defer f.Close()

	reader := bufio.NewReaderSize(f, 32*1024)
	var (
		events  []pluginapi.TelemetryEvent
		markers []seqFloorPoint
	)
	for {
		line, rerr := readBoundedJSONLLine(reader, maxJSONLLineBytes)
		if len(line) > 0 {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				if bytes.Contains(trimmed, []byte(`"_traceMeta"`)) {
					var meta traceMetaLine
					if uerr := json.Unmarshal(trimmed, &meta); uerr == nil && meta.Meta == traceMetaKindSeqFloor && meta.Seq > 0 {
						markers = appendSeqFloorPoint(markers, seqFloorPoint{
							afterIndex: len(events),
							seq:        meta.Seq,
						})
						goto nextLine
					}
				}
				var ev pluginapi.TelemetryEvent
				if uerr := json.Unmarshal(trimmed, &ev); uerr == nil && ev.Validate() == nil {
					events = append(events, ev)
				}
			}
		}
	nextLine:
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			// 遇到超长损坏残行跳过继续读取，避免崩溃残留阻塞整个会话回放。
			if errors.Is(rerr, errLineTooLong) {
				continue
			}
			return nil, nil, true, fmt.Errorf("read session trace file: %w", rerr)
		}
	}
	return events, markers, true, nil
}

var errLineTooLong = errors.New("jsonl line exceeds limit")

func readBoundedJSONLLine(r *bufio.Reader, maxBytes int) ([]byte, error) {
	var buf []byte
	overflow := false
	for {
		chunk, err := r.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			if !overflow {
				if len(buf)+len(chunk) > maxBytes {
					overflow = true
					buf = nil
				} else {
					buf = append(buf, chunk...)
				}
			}
			continue
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if overflow {
			if errors.Is(err, io.EOF) {
				return nil, io.EOF
			}
			return nil, errLineTooLong
		}
		if len(buf)+len(chunk) > maxBytes {
			if errors.Is(err, io.EOF) {
				return nil, io.EOF
			}
			return nil, errLineTooLong
		}
		if len(buf) == 0 {
			if len(chunk) == 0 && errors.Is(err, io.EOF) {
				return nil, io.EOF
			}
			out := make([]byte, len(chunk))
			copy(out, chunk)
			return out, err
		}
		buf = append(buf, chunk...)
		return buf, err
	}
}

func writeJSONLAtomic(dir, dst string, events []pluginapi.TelemetryEvent, markers []seqFloorPoint) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create sessions dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".trace-rewrite-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp trace file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	bw := bufio.NewWriterSize(tmp, 32*1024)
	writeLine := func(v any) error {
		line, merr := json.Marshal(v)
		if merr != nil {
			return fmt.Errorf("marshal telemetry record: %w", merr)
		}
		if _, werr := bw.Write(line); werr != nil {
			return fmt.Errorf("write temp trace file: %w", werr)
		}
		if werr := bw.WriteByte('\n'); werr != nil {
			return fmt.Errorf("write temp trace newline: %w", werr)
		}
		return nil
	}
	mIdx := 0
	for i, ev := range events {
		for mIdx < len(markers) && markers[mIdx].afterIndex <= i {
			if werr := writeLine(traceMetaLine{Meta: traceMetaKindSeqFloor, Seq: markers[mIdx].seq}); werr != nil {
				_ = tmp.Close()
				return werr
			}
			mIdx++
		}
		if werr := writeLine(ev); werr != nil {
			_ = tmp.Close()
			return werr
		}
	}
	for ; mIdx < len(markers); mIdx++ {
		if werr := writeLine(traceMetaLine{Meta: traceMetaKindSeqFloor, Seq: markers[mIdx].seq}); werr != nil {
			_ = tmp.Close()
			return werr
		}
	}
	if err := bw.Flush(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("flush temp trace file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp trace file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp trace file: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		return fmt.Errorf("chmod temp trace file: %w", err)
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		return fmt.Errorf("rename temp trace file: %w", err)
	}
	cleanup = false
	return nil
}
