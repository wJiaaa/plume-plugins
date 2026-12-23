// records.go 实现纯内存每会话 500 条 + 全局上限的脱敏环形运行记录缓冲、按时间戳精确截断与有界分页查询。
package hooks

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"
)

const (
	defaultRunsPageLimit = 60
	maxRunsPageLimit     = 100
	maxRunCommandBytes   = 600
	maxRunSummaryBytes   = 900
	maxRunErrorBytes     = 900
)

// RecordQuery 描述 hooks.runs 分页与过滤查询参数。
type RecordQuery struct {
	SessionID string
	Query     string
	Status    RunStatus
	Event     Event
	Offset    int
	Limit     int
}

// RecordPage 是单次 hooks.runs 分页查询返回的有界结果（确保单帧 JSON 远小于 256 KiB）。
type RecordPage struct {
	SessionID   string      `json:"sessionId,omitempty"`
	Items       []RunRecord `json:"items"`
	Total       int         `json:"total"`
	ScopedTotal int         `json:"scopedTotal"`
	Offset      int         `json:"offset"`
	Limit       int         `json:"limit"`
	HasMore     bool        `json:"hasMore"`
	HasDanger   bool        `json:"hasDanger"`
	HasWarning  bool        `json:"hasWarning"`
}

// RecordBuffer 维护纯内存环形运行记录（零磁盘 runs/ 落盘），支持按会话截断与并发读写。
type RecordBuffer struct {
	perSessionLimit int
	globalLimit     int
	seq             atomic.Uint64

	mu        sync.RWMutex
	bySession map[string][]RunRecord
	all       []RunRecord
}

// NewRecordBuffer 创建内存运行记录缓冲区。
func NewRecordBuffer(perSessionLimit, globalLimit int) *RecordBuffer {
	if perSessionLimit <= 0 {
		perSessionLimit = MaxRunRecordsPerSession
	}
	if globalLimit <= 0 {
		globalLimit = MaxGlobalRunRecords
	}
	return &RecordBuffer{
		perSessionLimit: perSessionLimit,
		globalLimit:     globalLimit,
		bySession:       map[string][]RunRecord{},
	}
}

// Append 脱敏、截断超长展示字段并追加一条钩子运行记录到内存环形缓冲。
func (b *RecordBuffer) Append(rec RunRecord) RunRecord {
	if rec.ID == "" {
		rec.ID = fmt.Sprintf("hk-%d", b.seq.Add(1))
	}
	rec.Command = truncateUTF8(RedactText(rec.Command), maxRunCommandBytes)
	rec.Summary = truncateUTF8(RedactText(rec.Summary), maxRunSummaryBytes)
	rec.Error = truncateUTF8(RedactText(rec.Error), maxRunErrorBytes)

	b.mu.Lock()
	defer b.mu.Unlock()

	b.all = appendRing(b.all, rec, b.globalLimit)
	if rec.SessionID != "" {
		b.bySession[rec.SessionID] = appendRing(b.bySession[rec.SessionID], rec, b.perSessionLimit)
	}
	return rec
}

// RecentBySession 返回指定会话按时间升序排列的最近运行记录拷贝。
func (b *RecordBuffer) RecentBySession(sessionID string) []RunRecord {
	b.mu.RLock()
	defer b.mu.RUnlock()
	src := b.bySession[sessionID]
	if len(src) == 0 {
		return nil
	}
	out := make([]RunRecord, len(src))
	copy(out, src)
	return out
}

// SessionSummaryStatus 返回指定会话内存记录总数以及是否含错误/超时（danger）或拦截/未信任（warning）。
func (b *RecordBuffer) SessionSummaryStatus(sessionID string) (count int, hasDanger bool, hasWarning bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	list := b.bySession[sessionID]
	count = len(list)
	for _, rec := range list {
		switch rec.Status {
		case RunStatusFailed, RunStatusTimeout:
			hasDanger = true
		case RunStatusBlocked, RunStatusUntrusted:
			hasWarning = true
		}
	}
	return count, hasDanger, hasWarning
}

// ClearSession 清理指定会话在内存中的全部运行记录（同步清理全局缓冲中的同会话条目）。
func (b *RecordBuffer) ClearSession(sessionID string) {
	if strings.TrimSpace(sessionID) == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.bySession, sessionID)
	kept := b.all[:0]
	for _, rec := range b.all {
		if rec.SessionID != sessionID {
			kept = append(kept, rec)
		}
	}
	b.all = append([]RunRecord(nil), kept...)
}

// TruncateSession 按撤回/分叉截断点清理指定会话中 Timestamp >= cutoffMs 的记录（cutoffMs <= 0 清空全部）。
func (b *RecordBuffer) TruncateSession(sessionID string, cutoffMs int64) {
	if strings.TrimSpace(sessionID) == "" {
		return
	}
	if cutoffMs <= 0 {
		b.ClearSession(sessionID)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	if list := b.bySession[sessionID]; len(list) > 0 {
		kept := make([]RunRecord, 0, len(list))
		for _, rec := range list {
			if rec.Timestamp < cutoffMs {
				kept = append(kept, rec)
			}
		}
		if len(kept) == 0 {
			delete(b.bySession, sessionID)
		} else {
			b.bySession[sessionID] = kept
		}
	}
	if len(b.all) > 0 {
		keptAll := make([]RunRecord, 0, len(b.all))
		for _, rec := range b.all {
			if rec.SessionID == sessionID && rec.Timestamp >= cutoffMs {
				continue
			}
			keptAll = append(keptAll, rec)
		}
		b.all = keptAll
	}
}

// Query 按会话作用域、关键词、状态与事件倒序（最新在前）筛选并返回有界分页结果。
func (b *RecordBuffer) Query(q RecordQuery) RecordPage {
	limit := q.Limit
	if limit <= 0 {
		limit = defaultRunsPageLimit
	}
	if limit > maxRunsPageLimit {
		limit = maxRunsPageLimit
	}
	offset := q.Offset
	if offset < 0 {
		offset = 0
	}

	b.mu.RLock()
	var src []RunRecord
	if strings.TrimSpace(q.SessionID) != "" {
		src = b.bySession[strings.TrimSpace(q.SessionID)]
	} else {
		src = b.all
	}
	scopedTotal := len(src)
	var hasDanger, hasWarning bool
	needle := strings.ToLower(strings.TrimSpace(q.Query))

	matched := make([]RunRecord, 0, min(scopedTotal, limit+offset))
	// 最新记录在前，与原版运行记录弹窗排序一致。
	for i := len(src) - 1; i >= 0; i-- {
		rec := src[i]
		switch rec.Status {
		case RunStatusFailed, RunStatusTimeout:
			hasDanger = true
		case RunStatusBlocked, RunStatusUntrusted:
			hasWarning = true
		}
		if q.Status != "" && rec.Status != q.Status {
			continue
		}
		if q.Event != "" && rec.Event != q.Event {
			continue
		}
		if needle != "" && !recordMatchesQuery(rec, needle) {
			continue
		}
		matched = append(matched, rec)
	}
	b.mu.RUnlock()

	total := len(matched)
	resolvedSID := strings.TrimSpace(q.SessionID)
	if offset >= total {
		return RecordPage{
			SessionID:   resolvedSID,
			Items:       []RunRecord{},
			Total:       total,
			ScopedTotal: scopedTotal,
			Offset:      offset,
			Limit:       limit,
			HasMore:     false,
			HasDanger:   hasDanger,
			HasWarning:  hasWarning,
		}
	}
	end := min(offset+limit, total)
	items := make([]RunRecord, end-offset)
	copy(items, matched[offset:end])
	return RecordPage{
		SessionID:   resolvedSID,
		Items:       items,
		Total:       total,
		ScopedTotal: scopedTotal,
		Offset:      offset,
		Limit:       limit,
		HasMore:     end < total,
		HasDanger:   hasDanger,
		HasWarning:  hasWarning,
	}
}

func recordMatchesQuery(rec RunRecord, needle string) bool {
	return strings.Contains(strings.ToLower(rec.Command), needle) ||
		strings.Contains(strings.ToLower(string(rec.Event)), needle) ||
		strings.Contains(strings.ToLower(rec.HookName), needle) ||
		strings.Contains(strings.ToLower(rec.Matcher), needle) ||
		strings.Contains(strings.ToLower(rec.Summary), needle) ||
		strings.Contains(strings.ToLower(rec.Error), needle)
}

func appendRing(dst []RunRecord, item RunRecord, limit int) []RunRecord {
	if limit <= 0 {
		limit = MaxRunRecordsPerSession
	}
	dst = append(dst, item)
	if len(dst) > limit {
		drop := len(dst) - limit
		trimmed := make([]RunRecord, limit)
		copy(trimmed, dst[drop:])
		return trimmed
	}
	return dst
}

func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}
