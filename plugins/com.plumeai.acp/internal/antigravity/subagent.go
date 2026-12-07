// subagent.go 实现子代理实时进度聚合器：
// 合并 antigravity/session/child_update 与 <child-uuid>:<call-id> 中继工具事件为单个 subagent 工具卡片，
// 250ms 合并输出增量并保证并发安全与零定时器泄漏。
package antigravity

import (
	"strings"
	"sync"
	"time"
)

const (
	DefaultSubagentCoalesce = 250 * time.Millisecond
	maxSubagentOutputBytes  = 192 * 1024
)

// SubagentEmitter 定义子代理追踪器向外发射父会话工具卡片事件的回调。
type SubagentEmitter struct {
	OnStart       func(toolCallID, toolName string, toolInput map[string]any)
	OnUpdateStart func(toolCallID, toolName string, toolInput map[string]any)
	OnDelta       func(toolCallID, delta string)
	OnDone        func(toolCallID, toolName, output string, isError bool)
}

type childTrackState struct {
	childID    string
	toolCallID string
	label      string
	lines      []string
	linesBytes int
	truncated  bool
	pending    []string
	status     string
	tokens     int
	finished   bool
	isError    bool
	flushTimer *time.Timer
}

// SubagentTracker 聚合当前回合内所有子代理的活动状态，映射为 `subagent-<childId>` 工具调用。
type SubagentTracker struct {
	mu          sync.Mutex
	emitMu      sync.Mutex
	emittedDone map[string]bool
	coalesce    time.Duration
	emitter     SubagentEmitter
	children    map[string]*childTrackState
	disposed    bool
}

// NewSubagentTracker 创建子代理追踪器。
func NewSubagentTracker(coalesce time.Duration, emitter SubagentEmitter) *SubagentTracker {
	if coalesce <= 0 {
		coalesce = DefaultSubagentCoalesce
	}
	return &SubagentTracker{
		coalesce:    coalesce,
		emitter:     emitter,
		children:    make(map[string]*childTrackState),
		emittedDone: make(map[string]bool),
	}
}

// HandleChildUpdate 处理 `antigravity/session/child_update` 通知载荷。
// 严格区分 `type=="update"`（嵌套 ACP SessionUpdate，绝不把内部工具 status 当作子代理终态）与 `type=="status"` / 扁平状态载荷。
func (t *SubagentTracker) HandleChildUpdate(payload map[string]any) {
	if len(payload) == 0 {
		return
	}
	upd, _ := payload["update"].(map[string]any)
	childID := strings.TrimSpace(firstString(payload, "childSessionId", "childId", "subagentId"))
	if childID == "" && upd != nil {
		childID = strings.TrimSpace(firstString(upd, "childSessionId", "childId", "subagentId"))
	}
	if childID == "" {
		childID = strings.TrimSpace(firstString(payload, "sessionId"))
	}
	if childID == "" {
		return
	}

	kind := strings.ToLower(strings.TrimSpace(firstString(payload, "type")))
	isSessionUpdate := kind == "update" || (kind == "" && upd != nil && strings.TrimSpace(firstString(upd, "sessionUpdate")) != "")
	label := strings.TrimSpace(firstString(payload, "label", "title", "name", "role"))
	if !isSessionUpdate && label == "" && upd != nil {
		label = strings.TrimSpace(firstString(upd, "label", "title", "name", "role"))
	}

	if isSessionUpdate {
		line := ""
		if upd != nil {
			sessUpd := strings.ToLower(strings.TrimSpace(firstString(upd, "sessionUpdate", "type")))
			switch sessUpd {
			case "tool_call", "tool_call_update":
				line = formatSubagentToolLine(upd)
			default:
				line = extractChildUpdateText(upd)
			}
		}
		t.recordActivity(childID, label, line, "", 0, false)
		return
	}

	status := strings.ToLower(strings.TrimSpace(firstString(payload, "state", "status")))
	if status == "" && kind == "" && upd != nil {
		status = strings.ToLower(strings.TrimSpace(firstString(upd, "state", "status")))
	}
	line := strings.TrimSpace(firstString(payload, "summary", "output", "message", "text", "delta", "detail"))
	if line == "" && upd != nil {
		line = strings.TrimSpace(firstString(upd, "summary", "output", "message", "text", "delta", "title"))
	}
	errText := strings.TrimSpace(firstString(payload, "error"))
	if errText != "" {
		if line == "" {
			line = "错误：" + errText
		} else if !strings.Contains(line, errText) {
			line = line + "（" + errText + "）"
		}
	}
	tokens := parsePositiveInt(payload["tokens"])
	isErr := payload["isError"] == true || (upd != nil && upd["isError"] == true) || errText != ""
	t.recordActivity(childID, label, line, status, tokens, isErr)
}

// HandleRelayedToolUpdate 吸收被父时间线过滤的 `<child-uuid>:<call-id>` 中继工具事件。
func (t *SubagentTracker) HandleRelayedToolUpdate(rawUpdate map[string]any) {
	rawID := strings.TrimSpace(firstString(rawUpdate, "toolCallId", "id"))
	colon := strings.IndexByte(rawID, ':')
	if colon <= 0 {
		return
	}
	childID := strings.TrimSpace(rawID[:colon])
	if childID == "" {
		return
	}
	t.recordActivity(childID, "", formatSubagentToolLine(rawUpdate), "", 0, false)
}

func (t *SubagentTracker) recordActivity(childID, label, line, status string, tokens int, isErr bool) {
	t.mu.Lock()
	if t.disposed {
		t.mu.Unlock()
		return
	}
	st, exists := t.children[childID]
	var (
		startInput  map[string]any
		updateInput map[string]any
	)
	if !exists {
		if label == "" {
			label = "Subagent " + shortChildID(childID)
		}
		st = &childTrackState{
			childID:    childID,
			toolCallID: "subagent-" + childID,
			label:      label,
		}
		t.children[childID] = st
		startInput = map[string]any{
			"label":          st.label,
			"childSessionId": childID,
		}
	} else if !st.finished && label != "" && label != st.label && (st.label == "Subagent" || strings.HasPrefix(st.label, "Subagent ")) {
		st.label = label
		updateInput = map[string]any{
			"label":          st.label,
			"childSessionId": childID,
		}
	}
	if st.finished {
		t.mu.Unlock()
		return
	}
	if tokens > st.tokens {
		st.tokens = tokens
	}
	if line != "" {
		st.appendLine(line)
		st.pending = append(st.pending, line)
	}
	if status != "" {
		st.status = status
	}
	if isErr || status == "failed" || status == "error" {
		st.isError = true
	}

	terminal := isTerminalChildStatus(status)
	var (
		doneOut  string
		doneErr  bool
		toolID   = st.toolCallID
		flushNow string
	)
	if terminal {
		st.finished = true
		if st.flushTimer != nil {
			st.flushTimer.Stop()
			st.flushTimer = nil
		}
		statusLine := formatChildTerminalStatus(status, st.isError)
		if statusLine != "" {
			st.appendLine(statusLine)
			st.pending = append(st.pending, statusLine)
		}
		if len(st.pending) > 0 {
			flushNow = strings.Join(st.pending, "\n") + "\n"
			st.pending = nil
		}
		doneOut = st.joinedOutput()
		doneErr = st.isError
	} else if len(st.pending) > 0 && st.flushTimer == nil {
		st.flushTimer = time.AfterFunc(t.coalesce, func() {
			t.flushChild(childID)
		})
	}
	t.mu.Unlock()

	t.emitMu.Lock()
	defer t.emitMu.Unlock()
	if startInput != nil && t.emitter.OnStart != nil {
		t.emitter.OnStart(toolID, "subagent", startInput)
	} else if updateInput != nil {
		if t.emitter.OnUpdateStart != nil {
			t.emitter.OnUpdateStart(toolID, "subagent", updateInput)
		} else if t.emitter.OnStart != nil {
			t.emitter.OnStart(toolID, "subagent", updateInput)
		}
	}
	if t.emittedDone[toolID] {
		return
	}
	if flushNow != "" && t.emitter.OnDelta != nil {
		t.emitter.OnDelta(toolID, flushNow)
	}
	if terminal {
		t.emittedDone[toolID] = true
		if t.emitter.OnDone != nil {
			t.emitter.OnDone(toolID, "subagent", doneOut, doneErr)
		}
	}
}

func (t *SubagentTracker) flushChild(childID string) {
	t.mu.Lock()
	if t.disposed {
		t.mu.Unlock()
		return
	}
	st := t.children[childID]
	if st == nil || st.finished {
		t.mu.Unlock()
		return
	}
	st.flushTimer = nil
	if len(st.pending) == 0 {
		t.mu.Unlock()
		return
	}
	delta := strings.Join(st.pending, "\n") + "\n"
	st.pending = nil
	toolID := st.toolCallID
	t.mu.Unlock()

	t.emitMu.Lock()
	defer t.emitMu.Unlock()
	if t.emittedDone[toolID] {
		return
	}
	if t.emitter.OnDelta != nil {
		t.emitter.OnDelta(toolID, delta)
	}
}

// FinishAll 在主回合结束时冲刷并收敛全部未终结的子代理卡片。
func (t *SubagentTracker) FinishAll() {
	type pendingDone struct {
		toolID  string
		delta   string
		output  string
		isError bool
	}
	t.mu.Lock()
	var finishes []pendingDone
	for _, st := range t.children {
		if st.flushTimer != nil {
			st.flushTimer.Stop()
			st.flushTimer = nil
		}
		if st.finished {
			continue
		}
		st.finished = true
		delta := ""
		if len(st.pending) > 0 {
			delta = strings.Join(st.pending, "\n") + "\n"
			st.pending = nil
		}
		finishes = append(finishes, pendingDone{
			toolID:  st.toolCallID,
			delta:   delta,
			output:  st.joinedOutput(),
			isError: st.isError,
		})
	}
	t.mu.Unlock()

	t.emitMu.Lock()
	defer t.emitMu.Unlock()
	for _, f := range finishes {
		if t.emittedDone[f.toolID] {
			continue
		}
		if f.delta != "" && t.emitter.OnDelta != nil {
			t.emitter.OnDelta(f.toolID, f.delta)
		}
		t.emittedDone[f.toolID] = true
		if t.emitter.OnDone != nil {
			t.emitter.OnDone(f.toolID, "subagent", f.output, f.isError)
		}
	}
}

func (st *childTrackState) appendLine(line string) {
	if len(line) > 8192 {
		line = sliceUTF8ByBytes(line, 8192) + "…"
	}
	st.lines = append(st.lines, line)
	st.linesBytes += len(line) + 1
	for st.linesBytes > maxSubagentOutputBytes && len(st.lines) > 1 {
		st.linesBytes -= len(st.lines[0]) + 1
		st.lines = st.lines[1:]
		st.truncated = true
	}
}

func (st *childTrackState) joinedOutput() string {
	body := strings.Join(st.lines, "\n")
	if st.truncated {
		return "[...早期子代理日志已截断]\n" + body
	}
	return body
}

// Dispose 停止全部合并定时器并禁止后续事件发射。
func (t *SubagentTracker) Dispose() {
	t.mu.Lock()
	t.disposed = true
	for _, st := range t.children {
		if st.flushTimer != nil {
			st.flushTimer.Stop()
			st.flushTimer = nil
		}
	}
	t.mu.Unlock()
}

func formatChildTerminalStatus(status string, isErr bool) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "failed", "error":
		return "状态：执行失败"
	case "cancelled", "canceled", "aborted":
		return "状态：已取消"
	default:
		if isErr {
			return "状态：执行失败"
		}
		return "状态：已完成"
	}
}

func isTerminalChildStatus(status string) bool {
	switch status {
	case "completed", "done", "finished", "failed", "error", "stopped", "cancelled", "canceled":
		return true
	default:
		return false
	}
}

func shortChildID(id string) string {
	if len(id) <= 8 {
		return id
	}
	return id[:8]
}
