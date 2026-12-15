// wirelog.go 实现 4 MiB 硬上限的隐私安全 ACP 协议诊断环（WireLog）：
// 仅记录方向、方法、请求 ID、字节大小、耗时、结果类型与脱敏摘要，严禁落盘提示词、代码、文件内容、图片或明文 stderr；
// 对超过 4 MiB（最高 32 MiB）的超大单帧只复制极小头部元数据，彻底杜绝小切片钉死大底层数组。
package acpkit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

const (
	// DefaultWireLogMaxBytes 为 WireLog 内存占用的硬上限（4 MiB）。
	DefaultWireLogMaxBytes = 4 * 1024 * 1024
	// WireLogMaxSummaryBytes 为单条脱敏摘要字段的最大字节数。
	WireLogMaxSummaryBytes = 256

	// WireDirectionIn 与 WireDirectionOut 标识帧的传输方向。
	WireDirectionIn  = "in"
	WireDirectionOut = "out"

	wireLogOversizeInspectBytes = 4096
	wireLogMaxScalarBytes       = 128
	wireLogEntryBaseOverhead    = 128
)

var (
	wireBearerRe        = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[a-z0-9._~+/=-]{6,}`)
	wireSecretRe        = regexp.MustCompile(`\b(sk-[a-zA-Z0-9_-]{8,}|ghp_[a-zA-Z0-9]{8,}|glpat-[a-zA-Z0-9_-]{8,}|AIza[0-9A-Za-z_-]{16,})`)
	wireDataURIRe       = regexp.MustCompile(`(?i)data:[a-z0-9.+-]+/[a-z0-9.+-]+;base64,[a-z0-9+/=]{16,}`)
	wireKeyValRe        = regexp.MustCompile(`"([a-zA-Z0-9_]+)"\s*:\s*("([^"\\]{1,128})"|(-?\d+))`)
	stderrBearerRe      = regexp.MustCompile(`(?i)\b(bearer)\s+[^\s"',;)}\]]+`)
	stderrAuthBasicRe   = regexp.MustCompile(`(?i)((?:proxy-)?authorization["']?\s*[:=]\s*["']?basic\s+)[^\s"',;)}\]]+`)
	stderrPlainBasicRe  = regexp.MustCompile(`\b(Basic)\s+(?:[A-Za-z0-9+/]*[A-Z0-9+/][A-Za-z0-9+/=]{5,}|[A-Za-z0-9+/]{6,}=+)`)
	stderrAPIKeyHdrRe   = regexp.MustCompile(`(?i)(x-api-key["']?\s*[:=]\s*["']?)[^\s"',;)}\]]+`)
	stderrTokenSecretRe = regexp.MustCompile(`\b(sk-[A-Za-z0-9_-]{8,}|ghp_[A-Za-z0-9]{8,}|xox[A-Za-z]-[A-Za-z0-9-]{8,}|glpat-[A-Za-z0-9_-]{8,}|AIza[0-9A-Za-z_-]{16,})`)
	stderrPairHashRe    = regexp.MustCompile(`(/pair#)[^\s"',;)}\]]+`)
	stderrGoogleAuthRe  = regexp.MustCompile(`(?i)(accounts\.google\.com[^\s?"',;)}\]]*\?)[^\s"',;)}\]]+`)
)

// WireLogEntry 描述单条写入诊断环的脱敏协议帧元数据记录。
type WireLogEntry struct {
	Seq        uint64    `json:"seq"`
	Timestamp  time.Time `json:"timestamp"`
	Direction  string    `json:"direction"`
	Kind       string    `json:"kind"`
	Method     string    `json:"method,omitempty"`
	RequestID  string    `json:"requestId,omitempty"`
	SessionID  string    `json:"sessionId,omitempty"`
	Bytes      int       `json:"bytes"`
	DurationMs int64     `json:"durationMs,omitempty"`
	ResultType string    `json:"resultType,omitempty"`
	ErrorCode  int       `json:"errorCode,omitempty"`
	Summary    string    `json:"summary,omitempty"`
	Truncated  bool      `json:"truncated,omitempty"`
}

// WireLogStats 报告诊断环当前容量、占用与淘汰统计。
type WireLogStats struct {
	Entries       int    `json:"entries"`
	UsedBytes     int    `json:"usedBytes"`
	MaxBytes      int    `json:"maxBytes"`
	Dropped       uint64 `json:"dropped"`
	TotalRecorded uint64 `json:"totalRecorded"`
}

// WireLog 为并发安全、内存有界的隐私安全协议诊断环形缓冲区。
type WireLog struct {
	mu            sync.Mutex
	maxBytes      int
	usedBytes     int
	seq           uint64
	dropped       uint64
	totalRecorded uint64
	entries       []wireLogSlot
}

type wireLogSlot struct {
	entry WireLogEntry
	size  int
}

// NewWireLog 创建内存占用严格不超过 DefaultWireLogMaxBytes（4 MiB）的 WireLog 实例。
func NewWireLog(maxBytes int) *WireLog {
	if maxBytes <= 0 || maxBytes > DefaultWireLogMaxBytes {
		maxBytes = DefaultWireLogMaxBytes
	}
	return &WireLog{maxBytes: maxBytes}
}

// RecordFrame 从原始 JSON-RPC 帧提取非敏感元数据并写入诊断环。
// 对大于 4 KiB 的帧仅复制极小前缀做元数据扫描，对超大帧（最高 32 MiB）标记 Truncated 且绝不保留原切片引用。
func (w *WireLog) RecordFrame(direction string, rawFrame []byte, duration time.Duration) {
	if w == nil {
		return
	}
	totalBytes := len(rawFrame)
	entry := WireLogEntry{
		Timestamp:  time.Now().UTC(),
		Direction:  normalizeWireDirection(direction),
		Bytes:      totalBytes,
		DurationMs: duration.Milliseconds(),
	}
	if totalBytes == 0 {
		entry.Kind = "empty"
		w.RecordEntry(entry)
		return
	}

	if totalBytes > wireLogOversizeInspectBytes {
		// 仅复制固定 4 KiB 头部到独立短生命周期缓冲，彻底避免引用 32 MiB 原始帧底层数组。
		head := make([]byte, wireLogOversizeInspectBytes)
		copy(head, rawFrame[:wireLogOversizeInspectBytes])
		populateMetadataFromPrefix(&entry, head)
		entry.Truncated = totalBytes > w.maxBytes
		if entry.Truncated {
			entry.Summary = "oversized frame metadata only (" + strconv.Itoa(totalBytes) + " bytes)"
		} else {
			entry.Summary = "large frame metadata only (" + strconv.Itoa(totalBytes) + " bytes)"
		}
		w.RecordEntry(entry)
		return
	}

	// 小帧同样仅解析结构元数据字段，绝不读取 prompt/text/content/data/rawInput/rawOutput/stderr。
	populateMetadataFromJSON(&entry, rawFrame)
	w.RecordEntry(entry)
}

// RecordEntry 写入一条已构造的脱敏元数据记录，自动执行字符串复制、脱敏截断与 FIFO 容量淘汰。
func (w *WireLog) RecordEntry(entry WireLogEntry) {
	if w == nil {
		return
	}
	clean := sanitizeWireEntry(entry)
	slotSize := estimateWireEntrySize(clean)

	w.mu.Lock()
	defer w.mu.Unlock()

	w.seq++
	w.totalRecorded++
	clean.Seq = w.seq
	if clean.Timestamp.IsZero() {
		clean.Timestamp = time.Now().UTC()
	}

	// 若单条元数据本身仍超过极小测试预算，则截断摘要并记录为单条淘汰兜底。
	if slotSize > w.maxBytes {
		clean.Summary = ""
		clean.Truncated = true
		slotSize = estimateWireEntrySize(clean)
		if slotSize > w.maxBytes {
			w.dropped++
			return
		}
	}

	for len(w.entries) > 0 && w.usedBytes+slotSize > w.maxBytes {
		w.usedBytes -= w.entries[0].size
		w.entries[0] = wireLogSlot{}
		w.entries = w.entries[1:]
		w.dropped++
	}
	// 当底层数组前方空洞较多时紧缩迁移，避免长期运行导致过期条目被底层切片滞留。
	if cap(w.entries) > 64 && len(w.entries)*2 < cap(w.entries) {
		compacted := make([]wireLogSlot, len(w.entries))
		copy(compacted, w.entries)
		w.entries = compacted
	}
	w.entries = append(w.entries, wireLogSlot{entry: clean, size: slotSize})
	w.usedBytes += slotSize
}

// Snapshot 返回诊断环中所有记录的独立快照副本，供并发导出而互不干扰。
func (w *WireLog) Snapshot() []WireLogEntry {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.entries) == 0 {
		return nil
	}
	out := make([]WireLogEntry, len(w.entries))
	for i, s := range w.entries {
		out[i] = s.entry
	}
	return out
}

// Stats 返回诊断环当前的条目数、内存估算占用、硬上限与淘汰计数。
func (w *WireLog) Stats() WireLogStats {
	if w == nil {
		return WireLogStats{}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return WireLogStats{
		Entries:       len(w.entries),
		UsedBytes:     w.usedBytes,
		MaxBytes:      w.maxBytes,
		Dropped:       w.dropped,
		TotalRecorded: w.totalRecorded,
	}
}

// Clear 清空环内所有记录并释放底层数组。
func (w *WireLog) Clear() {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.entries = nil
	w.usedBytes = 0
	w.mu.Unlock()
}

// SanitizeWireSummary 脱敏并截断单行诊断摘要（剥离认证令牌、常见 API 密钥、Base64 Data URI 与控制字符）。
func SanitizeWireSummary(s string) string {
	if s == "" {
		return ""
	}
	cleaned := strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' {
			return ' '
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	cleaned = strings.TrimSpace(cleaned)
	cleaned = wireBearerRe.ReplaceAllString(cleaned, "$1 [REDACTED]")
	cleaned = wireSecretRe.ReplaceAllString(cleaned, "[REDACTED]")
	cleaned = wireDataURIRe.ReplaceAllString(cleaned, "data:[REDACTED]")
	if len(cleaned) <= WireLogMaxSummaryBytes {
		return strings.Clone(cleaned)
	}
	return strings.Clone(truncateUTF8(cleaned, WireLogMaxSummaryBytes-3) + "...")
}

func populateMetadataFromJSON(entry *WireLogEntry, raw []byte) {
	var env struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		entry.Kind = "malformed"
		entry.ResultType = "parse_error"
		entry.Summary = "malformed json frame"
		return
	}

	entry.RequestID = clampScalar(decodeScalarID(env.ID))
	entry.Method = clampScalar(strings.TrimSpace(env.Method))

	switch {
	case env.Method != "" && entry.RequestID != "":
		entry.Kind = "request"
	case env.Method != "":
		entry.Kind = "notification"
	case env.Error != nil:
		entry.Kind = "error"
		entry.ErrorCode = env.Error.Code
		entry.ResultType = "rpc_error"
		entry.Summary = "rpc_error code=" + strconv.Itoa(env.Error.Code)
	case isNonNullJSON(env.Result):
		entry.Kind = "response"
		entry.ResultType = classifyWireResult(env.Result)
		entry.Summary = "result=" + entry.ResultType
	default:
		entry.Kind = "response"
		entry.ResultType = "empty"
	}

	if isNonNullJSON(env.Params) {
		var pMeta struct {
			SessionID string `json:"sessionId"`
			Mode      string `json:"mode"`
			Update    *struct {
				SessionUpdate string `json:"sessionUpdate"`
				State         string `json:"state"`
				StopReason    string `json:"stopReason"`
			} `json:"update"`
		}
		if json.Unmarshal(env.Params, &pMeta) == nil {
			entry.SessionID = clampScalar(strings.TrimSpace(pMeta.SessionID))
			if pMeta.Update != nil && strings.TrimSpace(pMeta.Update.SessionUpdate) != "" {
				updKind := strings.TrimSpace(pMeta.Update.SessionUpdate)
				if updKind == "state_update" && strings.TrimSpace(pMeta.Update.State) != "" {
					rt := "state_update:" + strings.TrimSpace(pMeta.Update.State)
					if sr := strings.TrimSpace(pMeta.Update.StopReason); sr != "" {
						rt += "(" + sr + ")"
					}
					entry.ResultType = clampScalar(rt)
				} else {
					entry.ResultType = clampScalar(updKind)
				}
				entry.Summary = "update=" + entry.ResultType
			} else if entry.Method == "elicitation/create" && strings.TrimSpace(pMeta.Mode) != "" {
				entry.ResultType = clampScalar("elicitation:" + strings.TrimSpace(pMeta.Mode))
				entry.Summary = entry.ResultType
			}
		}
	}
	if entry.Summary == "" && entry.Method != "" {
		entry.Summary = entry.Kind + ":" + entry.Method
	}
}

func populateMetadataFromPrefix(entry *WireLogEntry, head []byte) {
	matches := wireKeyValRe.FindAllStringSubmatch(string(head), 32)
	for _, m := range matches {
		if len(m) < 5 {
			continue
		}
		key := m[1]
		val := m[3]
		if val == "" {
			val = m[4]
		}
		switch key {
		case "method":
			if entry.Method == "" {
				entry.Method = clampScalar(val)
			}
		case "id":
			if entry.RequestID == "" {
				entry.RequestID = clampScalar(val)
			}
		case "sessionId":
			if entry.SessionID == "" {
				entry.SessionID = clampScalar(val)
			}
		case "sessionUpdate":
			if entry.ResultType == "" {
				entry.ResultType = clampScalar(val)
			}
		case "code":
			if entry.ErrorCode == 0 {
				if n, err := strconv.Atoi(val); err == nil {
					entry.ErrorCode = n
				}
			}
		}
	}
	switch {
	case entry.Method != "" && entry.RequestID != "":
		entry.Kind = "request"
	case entry.Method != "":
		entry.Kind = "notification"
	case entry.ErrorCode != 0:
		entry.Kind = "error"
		entry.ResultType = "rpc_error"
	default:
		entry.Kind = "frame_oversize"
		if entry.ResultType == "" {
			entry.ResultType = "oversized"
		}
	}
}

func classifyWireResult(raw json.RawMessage) string {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return "scalar"
	}
	if len(obj) == 0 {
		return "ack"
	}
	if len(obj) == 1 {
		if _, onlyMeta := obj["_meta"]; onlyMeta {
			return "ack"
		}
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		if k == "_meta" {
			continue
		}
		keys = append(keys, k)
	}
	if len(keys) == 0 {
		return "ack"
	}
	sort.Strings(keys)
	if len(keys) > 4 {
		keys = append(keys[:4], "...")
	}
	return clampScalar("keys:" + strings.Join(keys, ","))
}

func sanitizeWireEntry(e WireLogEntry) WireLogEntry {
	summary := SanitizeWireSummary(e.Summary)
	truncated := e.Truncated || len(e.Summary) > WireLogMaxSummaryBytes
	return WireLogEntry{
		Seq:        e.Seq,
		Timestamp:  e.Timestamp,
		Direction:  normalizeWireDirection(e.Direction),
		Kind:       clampScalar(e.Kind),
		Method:     clampScalar(e.Method),
		RequestID:  clampScalar(e.RequestID),
		SessionID:  clampScalar(e.SessionID),
		Bytes:      e.Bytes,
		DurationMs: e.DurationMs,
		ResultType: clampScalar(e.ResultType),
		ErrorCode:  e.ErrorCode,
		Summary:    summary,
		Truncated:  truncated,
	}
}

func normalizeWireDirection(dir string) string {
	if strings.EqualFold(strings.TrimSpace(dir), WireDirectionOut) {
		return WireDirectionOut
	}
	return WireDirectionIn
}

func clampScalar(s string) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return ""
	}
	if len(trimmed) > wireLogMaxScalarBytes {
		trimmed = truncateUTF8(trimmed, wireLogMaxScalarBytes)
	}
	return strings.Clone(trimmed)
}

func estimateWireEntrySize(e WireLogEntry) int {
	return wireLogEntryBaseOverhead +
		len(e.Direction) +
		len(e.Kind) +
		len(e.Method) +
		len(e.RequestID) +
		len(e.SessionID) +
		len(e.ResultType) +
		len(e.Summary)
}

func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// SanitizeStderrExcerpt 对进程退出诊断 stderr 执行完整脱敏并按 UTF-8 字符边界安全截取末尾最多 4 KiB：
// 替换本机 HOME/USERPROFILE 为 ~，并打码 Bearer/Basic/x-api-key/sk-/ghp_/xox*/glpat-/AIza//pair#/accounts.google.com 凭据。
func SanitizeStderrExcerpt(text string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	clean := enginekit.SanitizeUTF8(text)
	clean = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r == '\r' {
			return -1
		}
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, clean)
	for _, home := range collectUserHomePrefixes() {
		clean = strings.ReplaceAll(clean, home, "~")
	}
	clean = stderrBearerRe.ReplaceAllString(clean, "$1 [REDACTED]")
	clean = stderrAuthBasicRe.ReplaceAllString(clean, "${1}[REDACTED]")
	clean = stderrPlainBasicRe.ReplaceAllString(clean, "$1 [REDACTED]")
	clean = stderrAPIKeyHdrRe.ReplaceAllString(clean, "${1}[REDACTED]")
	clean = stderrTokenSecretRe.ReplaceAllString(clean, "[REDACTED]")
	clean = stderrPairHashRe.ReplaceAllString(clean, "${1}[REDACTED]")
	clean = stderrGoogleAuthRe.ReplaceAllString(clean, "${1}[REDACTED]")
	clean = strings.TrimSpace(clean)
	return strings.TrimSpace(tailUTF8(clean, maxExitStderrBytes))
}

func collectUserHomePrefixes() []string {
	candidates := []string{os.Getenv("HOME"), os.Getenv("USERPROFILE")}
	if h, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, h)
	}
	seen := make(map[string]struct{}, len(candidates)*2)
	var out []string
	add := func(raw string) {
		trimmed := strings.TrimRight(strings.TrimSpace(raw), `/\`)
		if len(trimmed) <= 1 {
			return
		}
		if _, dup := seen[trimmed]; !dup {
			seen[trimmed] = struct{}{}
			out = append(out, trimmed)
		}
		slashed := filepath.ToSlash(trimmed)
		if len(slashed) > 1 {
			if _, dup := seen[slashed]; !dup {
				seen[slashed] = struct{}{}
				out = append(out, slashed)
			}
		}
	}
	for _, c := range candidates {
		add(c)
	}
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

func tailUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	start := len(s) - maxBytes
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}
