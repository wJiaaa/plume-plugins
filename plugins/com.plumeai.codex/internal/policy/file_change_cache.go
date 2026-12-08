// file_change_cache.go 提供回合级线程安全文件变更缓存，供 item/fileChange/requestApproval 水合真实路径、重命名目标与 diff 预览。
package policy

import (
	"strings"
	"sync"
)

const (
	maxCachedFileChangeItems    = 128
	maxCachedFilePathsPerItem   = 256
	maxCachedFileDiffsPerItem   = 16
	maxApprovalDiffPreviewBytes = 600
	maxApprovalDiffPreviewLines = 12
)

// FileChangeSummary 记录单条文件变更的路径、重命名目标、类型与截断预览，用于 item/fileChange/requestApproval 水合。
type FileChangeSummary struct {
	Path     string
	MovePath string
	Kind     string
	Diff     string
}

// FileChangeLookupResult 封装按 (threadId, itemId) 查到的文件变更摘要与超出路径上限的截断计数。
type FileChangeLookupResult struct {
	Items     []FileChangeSummary
	Truncated int
}

type cachedFileChangeEntry struct {
	items     []FileChangeSummary
	truncated int
}

// FileChangeCache 线程安全地按 (threadId, itemId) 缓存本回合已观测到的 fileChange 条目，消除与反向审批的时序竞态及父子线程碰撞。
type FileChangeCache struct {
	mu    sync.RWMutex
	items map[string]cachedFileChangeEntry
	order []string
}

// NewFileChangeCache 创建回合级文件变更缓存。
func NewFileChangeCache() *FileChangeCache {
	return &FileChangeCache{items: make(map[string]cachedFileChangeEntry)}
}

// Clear 清空缓存（用于回合自动续跑重置状态）。
func (c *FileChangeCache) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	clear(c.items)
	c.order = nil
	c.mu.Unlock()
}

// RecordFromNotification 从 item/started、item/updated 或 item/fileChange/patchUpdated 同步记录文件变更（含子代理线程）。
func (c *FileChangeCache) RecordFromNotification(method string, params map[string]any) {
	if c == nil || params == nil {
		return
	}
	threadID := nonEmptyStr(params["threadId"])
	switch method {
	case "item/started", "item/updated":
		item, _ := params["item"].(map[string]any)
		if item == nil || nonEmptyStr(item["type"]) != "fileChange" {
			return
		}
		itemID := firstNonEmpty(nonEmptyStr(item["id"]), nonEmptyStr(params["itemId"]))
		rawChanges, _ := item["changes"].([]any)
		c.RecordForThread(threadID, itemID, rawChanges)
	case "item/fileChange/patchUpdated":
		itemID := nonEmptyStr(params["itemId"])
		rawChanges, _ := params["changes"].([]any)
		c.RecordForThread(threadID, itemID, rawChanges)
	}
}

// Record 按 itemId 覆盖记录最新文件变更列表（兼容无 threadId 场景）。
func (c *FileChangeCache) Record(itemID string, rawChanges []any) {
	c.RecordForThread("", itemID, rawChanges)
}

// RecordForThread 按 (threadId, itemId) 覆盖记录最新文件变更列表，将路径安全扫描与 diff 预览上限解耦。
func (c *FileChangeCache) RecordForThread(threadID, itemID string, rawChanges []any) {
	if c == nil || itemID == "" || len(rawChanges) == 0 {
		return
	}
	entries := make([]FileChangeSummary, 0, min(len(rawChanges), maxCachedFilePathsPerItem))
	truncated := 0
	diffCount := 0
	for _, item := range rawChanges {
		rec, _ := item.(map[string]any)
		if rec == nil {
			continue
		}
		p := nonEmptyStr(rec["path"])
		kind, movePath := extractPatchChangeKind(rec["kind"])
		if movePath == "" {
			movePath = firstNonEmpty(nonEmptyStr(rec["move_path"]), nonEmptyStr(rec["movePath"]))
		}
		if p == "" && movePath == "" {
			continue
		}
		if len(entries) >= maxCachedFilePathsPerItem {
			truncated++
			continue
		}
		diff := ""
		if diffCount < maxCachedFileDiffsPerItem {
			if rawDiff := strings.Trim(nonEmptyStr(rec["diff"]), "\r\n"); rawDiff != "" {
				diff = truncatePreviewBytes(rawDiff, maxApprovalDiffPreviewBytes)
				diffCount++
			}
		}
		entries = append(entries, FileChangeSummary{Path: p, MovePath: movePath, Kind: kind, Diff: diff})
	}
	if len(entries) == 0 {
		return
	}
	entry := cachedFileChangeEntry{items: entries, truncated: truncated}
	c.mu.Lock()
	c.putLocked(fileChangeCacheKey(threadID, itemID), entry)
	if threadID != "" {
		c.putLocked(fileChangeCacheKey("", itemID), entry)
	}
	c.mu.Unlock()
}

func (c *FileChangeCache) putLocked(key string, entry cachedFileChangeEntry) {
	if _, exists := c.items[key]; !exists {
		if len(c.items) >= maxCachedFileChangeItems && len(c.order) > 0 {
			evict := c.order[0]
			c.order = c.order[1:]
			delete(c.items, evict)
		}
		c.order = append(c.order, key)
	}
	c.items[key] = entry
}

// Lookup 返回指定 itemId 的文件变更列表副本。
func (c *FileChangeCache) Lookup(itemID string) []FileChangeSummary {
	return c.LookupWithThread("", itemID).Items
}

// LookupWithThread 优先按 (threadId, itemId) 精确检索，缺失 threadId 时回落到 itemId 键，返回副本及截断计数。
func (c *FileChangeCache) LookupWithThread(threadID, itemID string) FileChangeLookupResult {
	if c == nil || itemID == "" {
		return FileChangeLookupResult{}
	}
	c.mu.RLock()
	entry, ok := c.items[fileChangeCacheKey(threadID, itemID)]
	if !ok && threadID != "" {
		entry, ok = c.items[fileChangeCacheKey("", itemID)]
	}
	c.mu.RUnlock()
	if !ok || len(entry.items) == 0 {
		return FileChangeLookupResult{}
	}
	return FileChangeLookupResult{
		Items:     append([]FileChangeSummary(nil), entry.items...),
		Truncated: entry.truncated,
	}
}

func fileChangeCacheKey(threadID, itemID string) string {
	return strings.TrimSpace(threadID) + "\x00" + strings.TrimSpace(itemID)
}

func extractPatchChangeKind(raw any) (kind, movePath string) {
	if s := nonEmptyStr(raw); s != "" {
		return s, ""
	}
	if km, ok := raw.(map[string]any); ok {
		kind = nonEmptyStr(km["type"])
		movePath = firstNonEmpty(nonEmptyStr(km["move_path"]), nonEmptyStr(km["movePath"]))
	}
	return kind, movePath
}

func truncatePreviewBytes(s string, limit int) string {
	if limit <= 0 || len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && (s[cut]&0xc0) == 0x80 {
		cut--
	}
	return s[:cut] + "\n..."
}
