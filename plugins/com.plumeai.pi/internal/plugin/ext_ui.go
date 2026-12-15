// ext_ui.go 将 Pi 第三方扩展发出的 setStatus / setWidget 映射为按会话隔离的 Plume 原生轻槽位（composer_chip / composer_above）。
package plugin

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	// ExtStatusSlotID 是 manifest.json 声明的 composer_chip 槽位 ID，用于承接 Pi 扩展 setStatus。
	ExtStatusSlotID = "pi-ext-status"
	// ExtWidgetSlotID 是 manifest.json 声明的 composer_above 槽位 ID，用于承接 Pi 扩展 setWidget。
	ExtWidgetSlotID = "pi-ext-widget"

	defaultExtUIDebounce   = 60 * time.Millisecond
	maxTrackedExtSessions  = 3 // 最多 3 会话 × 2 槽位 + 1 settings = 7 <= 宿主 8 文档配额上限
	maxStatusItemsShown    = 6
	maxStatusTextRunes     = 64
	maxWidgetsShown        = 4
	maxWidgetLinesPerEntry = 6
	maxWidgetLineRunes     = 200
)

type extWidgetEntry struct {
	lines     []string
	placement string
}

type sessionExtUIState struct {
	statuses        map[string]string
	widgets         map[string]extWidgetEntry
	statusRev       uint64
	widgetRev       uint64
	statusPublished bool
	widgetPublished bool
	statusDirty     bool
	widgetDirty     bool
	lastUsedSeq     uint64
}

type extUIPublishJob struct {
	surfaceID string
	slotID    string
	revision  uint64
	doc       uischema.Document
}

// extUIStateManager 按 sessionID 隔离管理第三方 Pi 扩展的 setStatus / setWidget 快照并节流发布到 Plume 轻槽位。
type extUIStateManager struct {
	getHost  func() *pluginsdk.Host
	logger   protocol.Logger
	debounce time.Duration

	mu       sync.Mutex
	closed   bool
	seq      uint64
	sessions map[string]*sessionExtUIState
	timer    *time.Timer
}

func newExtUIStateManager(getHost func() *pluginsdk.Host, logger protocol.Logger, debounce time.Duration) *extUIStateManager {
	if debounce < 0 {
		debounce = defaultExtUIDebounce
	}
	return &extUIStateManager{
		getHost:  getHost,
		logger:   logger,
		debounce: debounce,
		sessions: make(map[string]*sessionExtUIState),
	}
}

// SessionSurfaceID 构造 Plume 宿主可识别的会话级轻槽位 SurfaceID（session:<sessionID>:<slotID>）。
func SessionSurfaceID(sessionID, slotID string) string {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return slotID
	}
	return "session:" + sid + ":" + slotID
}

// SetStatus 更新或清除指定会话中某个 Pi 扩展的 statusKey 文本。
func (m *extUIStateManager) SetStatus(sessionID, key, text string) {
	sid := strings.TrimSpace(sessionID)
	k := strings.TrimSpace(key)
	if m == nil || sid == "" || k == "" {
		return
	}
	val := strings.TrimSpace(enginekit.SanitizeUTF8(text))

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	st := m.ensureSessionLocked(sid)
	if val == "" {
		if _, exists := st.statuses[k]; !exists {
			m.mu.Unlock()
			return
		}
		delete(st.statuses, k)
	} else {
		if prev, exists := st.statuses[k]; exists && prev == val {
			m.mu.Unlock()
			return
		}
		st.statuses[k] = val
	}
	st.statusDirty = true
	evicted := m.evictExcessSessionsLocked(sid)
	jobs := m.scheduleOrCollectLocked(evicted)
	m.mu.Unlock()

	m.deliverJobs(jobs)
}

// SetWidget 更新或清除指定会话中某个 Pi 扩展的 widgetKey 多行微件。
func (m *extUIStateManager) SetWidget(sessionID, key string, lines []string, placement string) {
	sid := strings.TrimSpace(sessionID)
	k := strings.TrimSpace(key)
	if m == nil || sid == "" || k == "" {
		return
	}
	cleaned := sanitizeWidgetLines(lines)
	normPlacement := normalizeWidgetPlacement(placement)

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	st := m.ensureSessionLocked(sid)
	if len(cleaned) == 0 {
		if _, exists := st.widgets[k]; !exists {
			m.mu.Unlock()
			return
		}
		delete(st.widgets, k)
	} else {
		st.widgets[k] = extWidgetEntry{lines: cleaned, placement: normPlacement}
	}
	st.widgetDirty = true
	evicted := m.evictExcessSessionsLocked(sid)
	jobs := m.scheduleOrCollectLocked(evicted)
	m.mu.Unlock()

	m.deliverJobs(jobs)
}

// ClearSession 立即清空指定会话已发布的全部 Pi 扩展轻槽位（会话关闭/删除/重置时调用）。
func (m *extUIStateManager) ClearSession(sessionID string) {
	if m == nil {
		return
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		m.ClearAll()
		return
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	st := m.sessions[sid]
	if st == nil {
		m.mu.Unlock()
		return
	}
	delete(m.sessions, sid)
	jobs := buildClearJobsForSession(sid, st)
	m.mu.Unlock()

	m.deliverJobs(jobs)
}

// ClearAll 立即清空全部会话的 Pi 扩展轻槽位。
func (m *extUIStateManager) ClearAll() {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.timer != nil {
		m.timer.Stop()
		m.timer = nil
	}
	var jobs []extUIPublishJob
	for sid, st := range m.sessions {
		jobs = append(jobs, buildClearJobsForSession(sid, st)...)
	}
	clear(m.sessions)
	m.mu.Unlock()

	m.deliverJobs(jobs)
}

// Close 停止节流定时器并清空所有已发布的扩展轻槽位。
func (m *extUIStateManager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.closed = true
	if m.timer != nil {
		m.timer.Stop()
		m.timer = nil
	}
	var jobs []extUIPublishJob
	for sid, st := range m.sessions {
		jobs = append(jobs, buildClearJobsForSession(sid, st)...)
	}
	clear(m.sessions)
	m.mu.Unlock()

	m.deliverJobs(jobs)
}

func (m *extUIStateManager) ensureSessionLocked(sid string) *sessionExtUIState {
	m.seq++
	st := m.sessions[sid]
	if st == nil {
		st = &sessionExtUIState{
			statuses: make(map[string]string),
			widgets:  make(map[string]extWidgetEntry),
		}
		m.sessions[sid] = st
	}
	st.lastUsedSeq = m.seq
	return st
}

func (m *extUIStateManager) evictExcessSessionsLocked(keepSID string) []extUIPublishJob {
	if len(m.sessions) <= maxTrackedExtSessions {
		return nil
	}
	var jobs []extUIPublishJob
	for len(m.sessions) > maxTrackedExtSessions {
		var oldestSID string
		var oldestSeq uint64
		for sid, st := range m.sessions {
			if sid == keepSID {
				continue
			}
			if oldestSID == "" || st.lastUsedSeq < oldestSeq {
				oldestSID = sid
				oldestSeq = st.lastUsedSeq
			}
		}
		if oldestSID == "" {
			break
		}
		st := m.sessions[oldestSID]
		delete(m.sessions, oldestSID)
		jobs = append(jobs, buildClearJobsForSession(oldestSID, st)...)
	}
	return jobs
}

func (m *extUIStateManager) scheduleOrCollectLocked(immediate []extUIPublishJob) []extUIPublishJob {
	if m.debounce == 0 {
		return append(immediate, m.collectDirtyJobsLocked()...)
	}
	if m.timer == nil {
		m.timer = time.AfterFunc(m.debounce, m.flushScheduled)
	}
	return immediate
}

func (m *extUIStateManager) flushScheduled() {
	m.mu.Lock()
	m.timer = nil
	if m.closed {
		m.mu.Unlock()
		return
	}
	jobs := m.collectDirtyJobsLocked()
	m.mu.Unlock()
	m.deliverJobs(jobs)
}

func (m *extUIStateManager) collectDirtyJobsLocked() []extUIPublishJob {
	var jobs []extUIPublishJob
	var emptySIDs []string
	for sid, st := range m.sessions {
		if st.statusDirty {
			st.statusDirty = false
			if len(st.statuses) == 0 {
				if st.statusPublished {
					st.statusRev++
					st.statusPublished = false
					jobs = append(jobs, buildClearedJob(sid, ExtStatusSlotID, uischema.SlotComposerChip, st.statusRev))
				}
			} else {
				st.statusRev++
				st.statusPublished = true
				jobs = append(jobs, extUIPublishJob{
					surfaceID: SessionSurfaceID(sid, ExtStatusSlotID),
					slotID:    string(uischema.SlotComposerChip),
					revision:  st.statusRev,
					doc:       BuildExtStatusDocument(st.statuses),
				})
			}
		}
		if st.widgetDirty {
			st.widgetDirty = false
			if len(st.widgets) == 0 {
				if st.widgetPublished {
					st.widgetRev++
					st.widgetPublished = false
					jobs = append(jobs, buildClearedJob(sid, ExtWidgetSlotID, uischema.SlotComposerAbove, st.widgetRev))
				}
			} else {
				st.widgetRev++
				st.widgetPublished = true
				jobs = append(jobs, extUIPublishJob{
					surfaceID: SessionSurfaceID(sid, ExtWidgetSlotID),
					slotID:    string(uischema.SlotComposerAbove),
					revision:  st.widgetRev,
					doc:       BuildExtWidgetDocument(st.widgets),
				})
			}
		}
		if len(st.statuses) == 0 && len(st.widgets) == 0 && !st.statusPublished && !st.widgetPublished {
			emptySIDs = append(emptySIDs, sid)
		}
	}
	for _, sid := range emptySIDs {
		delete(m.sessions, sid)
	}
	return jobs
}

func (m *extUIStateManager) deliverJobs(jobs []extUIPublishJob) {
	if len(jobs) == 0 || m.getHost == nil {
		return
	}
	h := m.getHost()
	if h == nil {
		return
	}
	for _, job := range jobs {
		if err := enginekit.PublishDocumentExplicit(h, job.surfaceID, job.slotID, job.revision, job.doc); err != nil && m.logger != nil {
			m.logger.Warn("Failed to publish Pi extension UI slot", "surfaceId", job.surfaceID, "error", err.Error())
		}
	}
}

func buildClearJobsForSession(sid string, st *sessionExtUIState) []extUIPublishJob {
	var jobs []extUIPublishJob
	if st.statusPublished {
		st.statusRev++
		st.statusPublished = false
		jobs = append(jobs, buildClearedJob(sid, ExtStatusSlotID, uischema.SlotComposerChip, st.statusRev))
	}
	if st.widgetPublished {
		st.widgetRev++
		st.widgetPublished = false
		jobs = append(jobs, buildClearedJob(sid, ExtWidgetSlotID, uischema.SlotComposerAbove, st.widgetRev))
	}
	return jobs
}

func buildClearedJob(sid, docID string, slot uischema.SlotKind, rev uint64) extUIPublishJob {
	return extUIPublishJob{
		surfaceID: SessionSurfaceID(sid, docID),
		slotID:    string(slot),
		revision:  rev,
		doc: uischema.Document{
			SchemaVersion: uischema.SchemaVersion,
			Slot:          slot,
			ID:            docID,
			Title:         "Pi",
			Disabled:      true,
		},
	}
}

// BuildExtStatusDocument 将当前会话的 Pi 扩展 status 集合构造为紧凑的 composer_chip 原生文档。
func BuildExtStatusDocument(statuses map[string]string) uischema.Document {
	keys := make([]string, 0, len(statuses))
	for k := range statuses {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) > maxStatusItemsShown {
		keys = keys[:maxStatusItemsShown]
	}

	nodes := make([]uischema.Node, 0, len(keys))
	for _, k := range keys {
		text := formatStatusChipText(k, statuses[k])
		nodes = append(nodes, uischema.Node{
			Kind: uischema.NodeBadge,
			Text: enginekit.SanitizeUILabel(text, k),
			Tone: uischema.ToneInfo,
		})
	}
	return uischema.Document{
		SchemaVersion: uischema.SchemaVersion,
		Slot:          uischema.SlotComposerChip,
		ID:            ExtStatusSlotID,
		Icon:          "terminal",
		Nodes:         nodes,
	}
}

// BuildExtWidgetDocument 将当前会话的 Pi 扩展 widget 集合构造为 composer_above 原生文档。
func BuildExtWidgetDocument(widgets map[string]extWidgetEntry) uischema.Document {
	type keyedWidget struct {
		key   string
		entry extWidgetEntry
	}
	items := make([]keyedWidget, 0, len(widgets))
	for k, e := range widgets {
		items = append(items, keyedWidget{key: k, entry: e})
	}
	sort.Slice(items, func(i, j int) bool {
		pi := widgetPlacementOrder(items[i].entry.placement)
		pj := widgetPlacementOrder(items[j].entry.placement)
		if pi != pj {
			return pi < pj
		}
		return items[i].key < items[j].key
	})
	if len(items) > maxWidgetsShown {
		items = items[:maxWidgetsShown]
	}

	nodes := make([]uischema.Node, 0, len(items)*3)
	for idx, item := range items {
		if idx > 0 {
			nodes = append(nodes, uischema.Node{Kind: uischema.NodeDivider})
		}
		nodes = append(nodes, uischema.Node{
			Kind: uischema.NodeBadge,
			Text: enginekit.SanitizeUILabel(item.key, "widget"),
			Tone: uischema.ToneNeutral,
		})
		for _, line := range item.entry.lines {
			nodes = append(nodes, uischema.Node{
				Kind: uischema.NodeText,
				Text: enginekit.SanitizeUIText(line, "-"),
			})
		}
	}
	return uischema.Document{
		SchemaVersion: uischema.SchemaVersion,
		Slot:          uischema.SlotComposerAbove,
		ID:            ExtWidgetSlotID,
		Title:         "Pi",
		Icon:          "terminal",
		Nodes:         nodes,
	}
}

func formatStatusChipText(key, text string) string {
	lowText := strings.ToLower(text)
	lowKey := strings.ToLower(key)
	combined := text
	if !strings.Contains(lowText, lowKey) {
		combined = fmt.Sprintf("%s: %s", key, text)
	}
	return truncateRunes(combined, maxStatusTextRunes)
}

func sanitizeWidgetLines(lines []string) []string {
	if len(lines) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(lines), maxWidgetLinesPerEntry))
	for _, raw := range lines {
		clean := strings.TrimSpace(enginekit.SanitizeUTF8(raw))
		if clean == "" {
			continue
		}
		out = append(out, truncateRunes(clean, maxWidgetLineRunes))
		if len(out) >= maxWidgetLinesPerEntry {
			break
		}
	}
	return out
}

func normalizeWidgetPlacement(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), "belowEditor") {
		return "belowEditor"
	}
	return "aboveEditor"
}

func widgetPlacementOrder(placement string) int {
	if placement == "belowEditor" {
		return 1
	}
	return 0
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:maxRunes-1])) + "…"
}
