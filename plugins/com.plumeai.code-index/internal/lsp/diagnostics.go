// diagnostics.go 实现 publishDiagnostics 双向通知接收、写后实时诊断采集（≤2s / 仅 Error / ≤10 条）及诊断格式化。
package lsp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"
)

const maxPostWriteFileBytes int64 = 1024 * 1024

// PostWriteResult 描述一次写后实时诊断采集的结构化与格式化输出。
type PostWriteResult struct {
	Language    Language
	ServerName  string
	FilePath    string
	Errors      []Diagnostic
	TotalErrors int
	Truncated   int
	Formatted   string
	TimedOut    bool
}

// CachedDiagnostics 返回指定文件当前缓存的最新诊断列表及批次序号。
func (c *Client) CachedDiagnostics(absPath string) ([]Diagnostic, uint64) {
	key := diagKeyForPath(absPath)
	c.mu.Lock()
	defer c.mu.Unlock()
	st, ok := c.diags[key]
	if !ok {
		return nil, 0
	}
	out := make([]Diagnostic, len(st.items))
	copy(out, st.items)
	return out, st.seq
}

// SubscribeFileDiag 订阅指定文件的 publishDiagnostics 更新信号，返回当前批次号、事件通道与取消函数。
func (c *Client) SubscribeFileDiag(absPath string) (uint64, <-chan uint64, func()) {
	key := diagKeyForPath(absPath)
	ch := make(chan uint64, 4)
	c.mu.Lock()
	st, ok := c.diags[key]
	if !ok {
		st = &fileDiagState{waiters: make(map[int]chan uint64)}
		c.diags[key] = st
	}
	id := st.nextWaiter
	st.nextWaiter++
	st.waiters[id] = ch
	seq := st.seq
	c.mu.Unlock()

	return seq, ch, func() {
		c.mu.Lock()
		if cur, ok := c.diags[key]; ok {
			delete(cur.waiters, id)
		}
		c.mu.Unlock()
	}
}

// WaitDiagnostics 等待指定文件收到批次号大于 afterSeq 的新诊断，或在 maxWait / ctx 取消时返回最新快照。
func (c *Client) WaitDiagnostics(ctx context.Context, absPath string, afterSeq uint64, maxWait time.Duration) ([]Diagnostic, bool) {
	cur, seq := c.CachedDiagnostics(absPath)
	if seq > afterSeq {
		return cur, true
	}
	if maxWait <= 0 {
		return cur, false
	}
	curSeq, ch, unsub := c.SubscribeFileDiag(absPath)
	defer unsub()
	if curSeq > afterSeq {
		latest, _ := c.CachedDiagnostics(absPath)
		return latest, true
	}
	timer := time.NewTimer(maxWait)
	defer timer.Stop()
	for {
		select {
		case nextSeq := <-ch:
			if nextSeq > afterSeq {
				latest, _ := c.CachedDiagnostics(absPath)
				return latest, true
			}
		case <-timer.C:
			latest, s := c.CachedDiagnostics(absPath)
			return latest, s > afterSeq
		case <-ctx.Done():
			latest, s := c.CachedDiagnostics(absPath)
			return latest, s > afterSeq
		case <-c.doneCh:
			latest, s := c.CachedDiagnostics(absPath)
			return latest, s > afterSeq
		}
	}
}

func (c *Client) handleNotify(method string, params json.RawMessage) {
	if method != "textDocument/publishDiagnostics" || len(params) == 0 {
		return
	}
	var payload PublishDiagnosticsParams
	if err := json.Unmarshal(params, &payload); err != nil {
		return
	}
	absPath, err := URIToPath(payload.URI)
	if err != nil {
		absPath = payload.URI
	}
	key := diagKeyForPath(absPath)
	items := make([]Diagnostic, len(payload.Diagnostics))
	copy(items, payload.Diagnostics)

	c.mu.Lock()
	st, ok := c.diags[key]
	if !ok {
		st = &fileDiagState{waiters: make(map[int]chan uint64)}
		c.diags[key] = st
	}
	st.seq++
	st.items = items
	seq := st.seq
	waiters := make([]chan uint64, 0, len(st.waiters))
	for _, w := range st.waiters {
		waiters = append(waiters, w)
	}
	c.mu.Unlock()

	for _, w := range waiters {
		select {
		case w <- seq:
		default:
		}
	}
}

func diagKeyForPath(absPath string) string {
	return FileURI(canonicalPath(absPath))
}

// CollectPostWriteDiagnostics 在 write / edit 完成后触发：
// 推送文件变更至已就绪的对应语言服务器，最多等待 ≤2s 收集 publishDiagnostics 更新，
// 仅筛选 Error 级别诊断并最多附加 10 条格式化输出；若该语言未装或未启动服务器则零阻塞快速返回空。
func (m *Manager) CollectPostWriteDiagnostics(ctx context.Context, workspaceRoot, filePath, locale string) (PostWriteResult, error) {
	if m == nil || strings.TrimSpace(workspaceRoot) == "" || strings.TrimSpace(filePath) == "" {
		return PostWriteResult{}, nil
	}
	absPath := expandAndAbs(workspaceRoot, filePath)
	if !withinOrIs(workspaceRoot, absPath) || isSecretPath(absPath) {
		return PostWriteResult{}, nil
	}
	lang, _, ok := DetectLanguage(absPath)
	if !ok {
		return PostWriteResult{}, nil
	}
	cli := m.GetReadyClient(workspaceRoot, lang)
	if cli == nil {
		return PostWriteResult{}, nil
	}
	raw, skipped, err := readPostWriteFileBounded(absPath, maxPostWriteFileBytes)
	if err != nil {
		return PostWriteResult{}, fmt.Errorf("read file for post-write diagnostics: %w", err)
	}
	if skipped {
		return PostWriteResult{}, nil
	}

	budget := m.opts.PostWriteTimeout
	if budget <= 0 || budget > DefaultPostWriteTimeout {
		budget = DefaultPostWriteTimeout
	}
	waitCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()

	_, prevSeq := cli.CachedDiagnostics(absPath)
	if _, err := cli.SyncDocument(waitCtx, absPath, string(raw), true); err != nil {
		return PostWriteResult{}, fmt.Errorf("sync document for post-write diagnostics: %w", err)
	}

	diags, updated := cli.WaitDiagnostics(waitCtx, absPath, prevSeq, budget)
	if !updated {
		return PostWriteResult{
			Language:   lang,
			ServerName: cli.Spec().Name,
			FilePath:   absPath,
			TimedOut:   true,
		}, nil
	}
	shownPath := displayPath(workspaceRoot, absPath)
	formatted, kept, total := FormatDiagnosticsForFile(shownPath, diags, true, MaxPostWriteErrors, locale)
	return PostWriteResult{
		Language:    lang,
		ServerName:  cli.Spec().Name,
		FilePath:    absPath,
		Errors:      kept,
		TotalErrors: total,
		Truncated:   max(total-len(kept), 0),
		Formatted:   formatted,
		TimedOut:    false,
	}, nil
}

func readPostWriteFileBounded(absPath string, maxBytes int64) (raw []byte, skipped bool, err error) {
	linfo, lerr := os.Lstat(absPath)
	if lerr != nil {
		return nil, false, lerr
	}
	if !linfo.Mode().IsRegular() || linfo.Size() > maxBytes {
		return nil, true, nil
	}
	f, oerr := os.Open(absPath)
	if oerr != nil {
		return nil, false, oerr
	}
	defer func() { _ = f.Close() }() // 只读文件关闭失败不影响已读内容。
	st, serr := f.Stat()
	if serr != nil {
		return nil, false, serr
	}
	if !st.Mode().IsRegular() || st.Size() > maxBytes {
		return nil, true, nil
	}
	data, rerr := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if rerr != nil {
		return nil, false, rerr
	}
	if int64(len(data)) > maxBytes {
		return nil, true, nil
	}
	return data, false, nil
}

// FormatDiagnosticsForFile 将单文件诊断按级别与行列排序并格式化为清晰行号提示。
func FormatDiagnosticsForFile(displayFile string, diags []Diagnostic, errorsOnly bool, maxItems int, locale string) (string, []Diagnostic, int) {
	filtered := make([]Diagnostic, 0, len(diags))
	for _, d := range diags {
		if errorsOnly && d.Severity != SeverityError {
			continue
		}
		filtered = append(filtered, d)
	}
	if len(filtered) == 0 {
		return "", nil, 0
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		a, b := filtered[i], filtered[j]
		if a.Severity != b.Severity {
			return severityRank(a.Severity) < severityRank(b.Severity)
		}
		if a.Range.Start.Line != b.Range.Start.Line {
			return a.Range.Start.Line < b.Range.Start.Line
		}
		if a.Range.Start.Character != b.Range.Start.Character {
			return a.Range.Start.Character < b.Range.Start.Character
		}
		return a.Message < b.Message
	})
	total := len(filtered)
	kept := filtered
	if maxItems > 0 && len(kept) > maxItems {
		kept = filtered[:maxItems]
	}

	c := copyForLocale(locale)
	var b strings.Builder
	if errorsOnly {
		fmt.Fprintf(&b, c.diagErrorsHeaderFmt, displayFile, total)
	} else {
		fmt.Fprintf(&b, c.diagAllHeaderFmt, displayFile, total)
	}
	for _, d := range kept {
		line, col := d.Range.Start.Line+1, d.Range.Start.Character+1
		meta := formatDiagnosticMeta(d)
		msg := strings.ReplaceAll(strings.TrimSpace(strings.ReplaceAll(d.Message, "\r\n", "\n")), "\n", " ")
		if errorsOnly {
			fmt.Fprintf(&b, "\n  - %s:%d:%d %s%s", displayFile, line, col, meta, msg)
		} else {
			fmt.Fprintf(&b, "\n  - [%s] %s:%d:%d %s%s", d.Severity.String(), displayFile, line, col, meta, msg)
		}
	}
	if total > len(kept) {
		fmt.Fprintf(&b, c.diagMoreOmittedFmt, total-len(kept), maxItems)
	}
	return b.String(), kept, total
}

func severityRank(s DiagnosticSeverity) int {
	if s <= 0 {
		return 99
	}
	return int(s)
}

func formatDiagnosticMeta(d Diagnostic) string {
	src := strings.TrimSpace(d.Source)
	code := formatDiagnosticCode(d.Code)
	switch {
	case src != "" && code != "":
		return fmt.Sprintf("[%s(%s)] ", src, code)
	case src != "":
		return fmt.Sprintf("[%s] ", src)
	case code != "":
		return fmt.Sprintf("[%s] ", code)
	default:
		return ""
	}
}

func formatDiagnosticCode(code any) string {
	switch v := code.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(v)
	case float64:
		if v == float64(int64(v)) {
			return fmt.Sprintf("%d", int64(v))
		}
		return fmt.Sprintf("%v", v)
	default:
		return strings.TrimSpace(fmt.Sprintf("%v", v))
	}
}
