// subagent.go 实现纯协议驱动的 ACP 子代理事件翻译器：
// 将标准子代理通知与 <childId>:<callId> 中继工具更新（兼容 v2 ToolCallUpdate 与 resource_link）
// 聚合为 Plume 标准 subagent 工具卡片事件，具备 250ms 增量合并、192 KiB 输出封顶、终态串行锁与零定时器泄漏，
// 严禁爬取任何第三方 CLI 磁盘目录。
package acpkit

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

const (
	// DefaultSubagentCoalesce 为子代理输出增量默认合并窗口（250ms）。
	DefaultSubagentCoalesce = 250 * time.Millisecond
	maxSubagentOutputBytes  = 192 * 1024
)

// SubagentEmitter 定义翻译器向外发射 Plume 标准 subagent 工具事件的回调集合。
type SubagentEmitter struct {
	OnStart       func(toolCallID, toolName string, toolInput map[string]any)
	OnUpdateStart func(toolCallID, toolName string, toolInput map[string]any)
	OnDelta       func(toolCallID, delta string)
	OnDone        func(toolCallID, toolName, output string, isError bool)
}

type subagentTrackState struct {
	childID        string
	toolCallID     string
	label          string
	agent          string
	description    string
	prompt         string
	model          string
	activity       string
	toolCalls      int
	seenTools      map[string]bool
	toolLineIdx    map[string]int
	toolPendingIdx map[string]int
	toolLastLine   map[string]string
	lines          []string
	linesBytes     int
	truncated      bool
	pending        []string
	status         string
	tokens         int
	finished       bool
	isError        bool
	flushTimer     *time.Timer
}

// SubagentTranslator 将协议层子代理活动翻译为标准 `subagent-<childId>` 工具事件流。
type SubagentTranslator struct {
	provider    string
	coalesce    time.Duration
	emitter     SubagentEmitter
	mu          sync.Mutex
	emitMu      sync.Mutex
	emittedDone map[string]bool
	children    map[string]*subagentTrackState
	disposed    bool
}

// NewSubagentTranslator 创建子代理事件翻译器。
func NewSubagentTranslator(provider string, coalesce time.Duration, emitter SubagentEmitter) *SubagentTranslator {
	if strings.TrimSpace(provider) == "" {
		provider = "acp"
	}
	if coalesce <= 0 {
		coalesce = DefaultSubagentCoalesce
	}
	return &SubagentTranslator{
		provider:    strings.TrimSpace(provider),
		coalesce:    coalesce,
		emitter:     emitter,
		emittedDone: make(map[string]bool),
		children:    make(map[string]*subagentTrackState),
	}
}

// HandleActivity 吸收单条标准 ChildActivity 并按需发射 start/delta/done 事件。
func (t *SubagentTranslator) HandleActivity(act ChildActivity) {
	childID := strings.TrimSpace(act.ChildID)
	if childID == "" {
		return
	}
	t.mu.Lock()
	if t.disposed {
		t.mu.Unlock()
		return
	}
	st, exists := t.children[childID]
	var startInput, updateInput map[string]any
	metaChanged := false
	if !exists {
		lbl := strings.TrimSpace(act.Label)
		if lbl == "" {
			lbl = "Subagent " + shortSubagentID(childID)
		}
		st = &subagentTrackState{
			childID:    childID,
			toolCallID: buildSubagentToolCallID(childID),
			label:      lbl,
		}
		st.mergeMeta(act)
		t.children[childID] = st
	} else if st.finished {
		t.mu.Unlock()
		return
	} else {
		metaChanged = st.mergeMeta(act)
	}

	if act.IsToolCall {
		if act.ToolCallKey != "" {
			if st.seenTools == nil {
				st.seenTools = make(map[string]bool)
			}
			if !st.seenTools[act.ToolCallKey] {
				st.seenTools[act.ToolCallKey] = true
				st.toolCalls++
				metaChanged = true
			}
		} else {
			st.toolCalls++
			metaChanged = true
		}
	}
	if act.Tokens > st.tokens {
		st.tokens = act.Tokens
	}
	if line := strings.TrimSpace(enginekit.SanitizeUTF8(act.Line)); line != "" {
		if st.appendOrUpdateLine(strings.TrimSpace(act.ToolCallKey), line) {
			if cleanAct := stripSubagentStatusTag(line); cleanAct != "" {
				st.activity = cleanAct
			}
			if st.flushTimer == nil {
				cid := childID
				st.flushTimer = time.AfterFunc(t.coalesce, func() { t.flushChild(cid) })
			}
		}
	}
	if act.IsError {
		st.isError = true
	}
	if act.Status != "" && act.Status != st.status {
		st.status = act.Status
		metaChanged = true
	}
	if !exists {
		startInput = t.buildToolInput(st)
	} else if metaChanged {
		updateInput = t.buildToolInput(st)
	}

	var doneCallID, doneOut string
	doneErr := false
	emitDone := false
	if isTerminalSubagentStatus(act.Status) {
		if st.flushTimer != nil {
			st.flushTimer.Stop()
			st.flushTimer = nil
		}
		st.pending = nil
		st.toolPendingIdx = nil
		st.finished = true
		if isErrorSubagentStatus(act.Status) {
			st.isError = true
		}
		doneCallID = st.toolCallID
		doneOut = st.finalOutput()
		doneErr = st.isError
		emitDone = true
	}
	t.mu.Unlock()

	if startInput != nil && t.emitter.OnStart != nil {
		t.emitMu.Lock()
		t.emitter.OnStart(st.toolCallID, "subagent", startInput)
		t.emitMu.Unlock()
	}
	if updateInput != nil && t.emitter.OnUpdateStart != nil {
		t.emitMu.Lock()
		if !t.emittedDone[st.toolCallID] {
			t.emitter.OnUpdateStart(st.toolCallID, "subagent", updateInput)
		}
		t.emitMu.Unlock()
	}
	if emitDone {
		t.emitDoneOnce(doneCallID, doneOut, doneErr)
	}
}

// HandleRelayedToolUpdate 吸收被父时间线剥离的 `<childId>:<callId>` 原始中继工具更新事件。
func (t *SubagentTranslator) HandleRelayedToolUpdate(dialect Dialect, rawUpdate RawSessionUpdate) bool {
	if len(rawUpdate) == 0 {
		return false
	}
	if dialect == nil {
		dialect = BaseDialect{}
	}
	rawID := strings.TrimSpace(firstStringMap(rawUpdate, "toolCallId", "id"))
	childID, ok := dialect.IsSubagentToolCall(rawID)
	if !ok {
		return false
	}
	line := formatRelayedToolLine(rawUpdate)
	if extra := formatRelayedContentLinks(ExtractContentBlocks(rawUpdate)); extra != "" {
		line = line + " " + extra
	}
	t.HandleActivity(ChildActivity{
		ChildID:     childID,
		Line:        line,
		ToolCallKey: rawID,
		IsToolCall:  true,
	})
	return true
}

// HandleRelayedToolCallUpdate 吸收强类型 ACP v2 ToolCallUpdate 形式的中继子代理工具更新。
func (t *SubagentTranslator) HandleRelayedToolCallUpdate(dialect Dialect, upd ToolCallUpdate) bool {
	if strings.TrimSpace(upd.ToolCallID) == "" {
		return false
	}
	if dialect == nil {
		dialect = BaseDialect{}
	}
	childID, ok := dialect.IsSubagentToolCall(upd.ToolCallID)
	if !ok {
		return false
	}
	title := ""
	switch {
	case upd.Title != nil && strings.TrimSpace(*upd.Title) != "":
		title = strings.TrimSpace(*upd.Title)
	case upd.Name != nil && strings.TrimSpace(*upd.Name) != "":
		title = strings.TrimSpace(*upd.Name)
	case upd.Kind != nil && strings.TrimSpace(*upd.Kind) != "":
		title = strings.TrimSpace(*upd.Kind)
	default:
		title = "tool"
	}
	line := title
	if upd.Status != nil && strings.TrimSpace(*upd.Status) != "" {
		line = fmt.Sprintf("[%s] %s", strings.TrimSpace(*upd.Status), title)
	}
	if len(upd.Content) > 0 {
		if extra := formatRelayedContentLinks(ExtractContentBlocks(RawSessionUpdate{"content": upd.Content})); extra != "" {
			line = line + " " + extra
		}
	}
	t.HandleActivity(ChildActivity{
		ChildID:     childID,
		Line:        line,
		ToolCallKey: strings.TrimSpace(upd.ToolCallID),
		IsToolCall:  true,
	})
	return true
}

// HandleChildSessionUpdate 吸收外部子会话（childSessionId）发出的标准 ACP session/update 通知，
// 将其投影到对应子代理活动日志、工具计数与终态（供 OnChildSessionUpdate 回调直连，绝不污染父会话正文流）。
func (t *SubagentTranslator) HandleChildSessionUpdate(childSessionID, label string, rawUpdate RawSessionUpdate) bool {
	cid := strings.TrimSpace(childSessionID)
	if cid == "" || len(rawUpdate) == 0 {
		return false
	}
	kind := strings.ToLower(strings.TrimSpace(firstStringMap(rawUpdate, "sessionUpdate", "type")))
	act := ChildActivity{
		ChildID: cid,
		Label:   strings.TrimSpace(label),
	}
	switch kind {
	case "tool_call", "tool_call_update":
		line := formatRelayedToolLine(rawUpdate)
		if extra := formatRelayedContentLinks(ExtractContentBlocks(rawUpdate)); extra != "" {
			line = line + " " + extra
		}
		act.Line = line
		act.IsToolCall = true
		act.ToolCallKey = strings.TrimSpace(firstStringMap(rawUpdate, "toolCallId", "id"))
	case "state_update":
		upd, ok := ExtractStateUpdate(rawUpdate)
		if !ok {
			return false
		}
		if upd.Usage != nil && upd.Usage.TotalTokens > 0 {
			act.Tokens = upd.Usage.TotalTokens
		}
		if upd.State == SessionStateIdle {
			switch strings.ToLower(strings.TrimSpace(upd.StopReason)) {
			case "cancelled", "canceled":
				act.Status = "cancelled"
				act.IsError = true
			case "refusal":
				act.Status = "failed"
				act.IsError = true
			default:
				act.Status = "completed"
			}
		} else {
			act.Status = string(upd.State)
		}
	case "usage_update":
		u, ok := ExtractUsageUpdate(rawUpdate)
		if !ok {
			return false
		}
		act.Tokens = u.Used
	default:
		var parts []string
		for _, b := range ExtractContentBlocks(rawUpdate) {
			if txt := strings.TrimSpace(FormatContentBlockText(b)); txt != "" {
				parts = append(parts, txt)
			}
		}
		if len(parts) > 0 {
			act.Line = strings.Join(parts, " ")
		} else {
			act.Line = extractNestedChildText(rawUpdate)
		}
		if act.Line == "" && act.Label == "" {
			return false
		}
	}
	t.HandleActivity(act)
	return true
}

func formatRelayedContentLinks(blocks []ContentBlock) string {
	var parts []string
	for _, b := range blocks {
		if b.Type != ContentTypeResourceLink {
			continue
		}
		if txt := FormatContentBlockText(b); txt != "" {
			parts = append(parts, txt)
		}
	}
	return strings.Join(parts, ", ")
}

// ActiveCount 返回当前已追踪的子代理数量。
func (t *SubagentTranslator) ActiveCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.children)
}

// FinishAll 在父回合结束时统一刷出并收尾所有未终结子代理。
func (t *SubagentTranslator) FinishAll(isError bool, reason string) {
	type pendingDone struct {
		callID string
		out    string
		isErr  bool
	}
	var toEmit []pendingDone
	t.mu.Lock()
	for _, st := range t.children {
		if st.flushTimer != nil {
			st.flushTimer.Stop()
			st.flushTimer = nil
		}
		if st.finished {
			continue
		}
		st.pending = nil
		st.toolPendingIdx = nil
		st.finished = true
		if isError {
			st.isError = true
		}
		if r := strings.TrimSpace(reason); r != "" && len(st.lines) == 0 {
			st.appendOrUpdateLine("", r)
		}
		toEmit = append(toEmit, pendingDone{
			callID: st.toolCallID,
			out:    st.finalOutput(),
			isErr:  st.isError,
		})
	}
	t.mu.Unlock()
	for _, item := range toEmit {
		t.emitDoneOnce(item.callID, item.out, item.isErr)
	}
}

// Dispose 停止所有待触发的合并定时器并标记翻译器已销毁。
func (t *SubagentTranslator) Dispose() {
	t.mu.Lock()
	t.disposed = true
	for _, st := range t.children {
		if st.flushTimer != nil {
			st.flushTimer.Stop()
			st.flushTimer = nil
		}
		st.pending = nil
		st.toolPendingIdx = nil
	}
	t.mu.Unlock()
}

func (t *SubagentTranslator) flushChild(childID string) {
	t.mu.Lock()
	if t.disposed {
		t.mu.Unlock()
		return
	}
	st := t.children[childID]
	if st == nil || st.finished || len(st.pending) == 0 {
		if st != nil {
			st.flushTimer = nil
		}
		t.mu.Unlock()
		return
	}
	delta := strings.Join(st.pending, "\n") + "\n"
	st.pending = nil
	st.toolPendingIdx = nil
	st.flushTimer = nil
	callID := st.toolCallID
	t.mu.Unlock()

	if t.emitter.OnDelta != nil {
		t.emitMu.Lock()
		if !t.emittedDone[callID] {
			t.emitter.OnDelta(callID, delta)
		}
		t.emitMu.Unlock()
	}
}

func (t *SubagentTranslator) emitDoneOnce(callID, out string, isErr bool) {
	t.emitMu.Lock()
	defer t.emitMu.Unlock()
	if t.emittedDone[callID] {
		return
	}
	t.emittedDone[callID] = true
	if t.emitter.OnDone != nil {
		t.emitter.OnDone(callID, "subagent", out, isErr)
	}
}

func (t *SubagentTranslator) buildToolInput(st *subagentTrackState) map[string]any {
	in := map[string]any{
		"childId":        st.childID,
		"childSessionId": st.childID,
		"label":          st.label,
		"provider":       t.provider,
	}
	if st.agent != "" {
		in["agent"] = st.agent
	}
	if st.description != "" {
		in["description"] = st.description
	}
	if st.prompt != "" {
		in["prompt"] = st.prompt
	}
	if st.model != "" {
		in["model"] = st.model
	}
	if st.status != "" {
		in["status"] = st.status
	}
	if st.activity != "" {
		in["activity"] = st.activity
	}
	if st.toolCalls > 0 {
		in["toolCalls"] = st.toolCalls
	}
	return in
}

func (st *subagentTrackState) mergeMeta(act ChildActivity) bool {
	changed := false
	if lbl := strings.TrimSpace(act.Label); lbl != "" && lbl != st.label {
		if isPlaceholderSubagentLabel(st.label) || !isPlaceholderSubagentLabel(lbl) {
			st.label = lbl
			changed = true
		}
	}
	if a := strings.TrimSpace(act.Agent); a != "" && a != st.agent {
		st.agent = a
		changed = true
	}
	if d := strings.TrimSpace(act.Description); d != "" && d != st.description {
		st.description = d
		changed = true
	}
	if p := strings.TrimSpace(act.Prompt); p != "" && p != st.prompt {
		st.prompt = p
		changed = true
	}
	if st.description == "" && st.prompt != "" {
		if derived := summarizeSubagentPrompt(st.prompt, 72); derived != "" {
			st.description = derived
			changed = true
		}
	}
	if isPlaceholderSubagentLabel(st.label) {
		preferred := strings.TrimSpace(st.description)
		if preferred == "" {
			preferred = strings.TrimSpace(st.agent)
		}
		if preferred != "" && preferred != st.label {
			st.label = preferred
			changed = true
		}
	}
	if m := strings.TrimSpace(act.Model); m != "" && m != st.model {
		st.model = m
		changed = true
	}
	return changed
}

// appendOrUpdateLine 按 toolCallKey 原地更新同一条中继工具的状态跃迁（如 pending -> in_progress -> completed），
// 并在 250ms 合并窗口内折叠重复行，避免单次调用膨胀为多条重复记录。
func (st *subagentTrackState) appendOrUpdateLine(toolCallKey, line string) bool {
	if toolCallKey != "" {
		if st.toolLastLine == nil {
			st.toolLastLine = make(map[string]string)
		}
		if st.toolLastLine[toolCallKey] == line {
			return false
		}
		if st.toolLineIdx == nil {
			st.toolLineIdx = make(map[string]int)
		}
		if idx, exists := st.toolLineIdx[toolCallKey]; exists && idx >= 0 && idx < len(st.lines) {
			deltaBytes := len(line) - len(st.lines[idx])
			if st.linesBytes+deltaBytes > maxSubagentOutputBytes {
				st.truncated = true
				return false
			}
			st.lines[idx] = line
			st.linesBytes += deltaBytes
			st.toolLastLine[toolCallKey] = line
			if st.toolPendingIdx == nil {
				st.toolPendingIdx = make(map[string]int)
			}
			if pIdx, pOK := st.toolPendingIdx[toolCallKey]; pOK && pIdx >= 0 && pIdx < len(st.pending) {
				st.pending[pIdx] = line
			} else {
				st.pending = append(st.pending, line)
				st.toolPendingIdx[toolCallKey] = len(st.pending) - 1
			}
			return true
		}
	}
	if st.linesBytes+len(line)+1 > maxSubagentOutputBytes {
		st.truncated = true
		return false
	}
	st.lines = append(st.lines, line)
	st.linesBytes += len(line) + 1
	st.pending = append(st.pending, line)
	if toolCallKey != "" {
		st.toolLastLine[toolCallKey] = line
		st.toolLineIdx[toolCallKey] = len(st.lines) - 1
		if st.toolPendingIdx == nil {
			st.toolPendingIdx = make(map[string]int)
		}
		st.toolPendingIdx[toolCallKey] = len(st.pending) - 1
	}
	return true
}

func isPlaceholderSubagentLabel(label string) bool {
	trimmed := strings.TrimSpace(label)
	return trimmed == "" || trimmed == "Subagent" || strings.HasPrefix(trimmed, "Subagent ")
}

func summarizeSubagentPrompt(prompt string, maxRunes int) string {
	for _, rawLine := range strings.Split(strings.ReplaceAll(strings.TrimSpace(prompt), "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		runes := []rune(line)
		if len(runes) > maxRunes {
			return string(runes[:maxRunes-1]) + "…"
		}
		return line
	}
	return ""
}

func stripSubagentStatusTag(line string) string {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "[") {
		return trimmed
	}
	closeIdx := strings.IndexByte(trimmed, ']')
	if closeIdx <= 1 || closeIdx > 24 {
		return trimmed
	}
	tag := strings.ToLower(strings.TrimSpace(trimmed[1:closeIdx]))
	switch tag {
	case "pending", "queued", "in_progress", "in-progress", "running", "working",
		"completed", "done", "succeeded", "success",
		"failed", "error", "errored", "cancelled", "canceled", "stopped":
		if body := strings.TrimSpace(trimmed[closeIdx+1:]); body != "" {
			return body
		}
	}
	return trimmed
}

func (st *subagentTrackState) finalOutput() string {
	out := strings.Join(st.lines, "\n")
	if st.truncated {
		if out != "" {
			out += "\n"
		}
		out += "...[output truncated]"
	}
	return out
}
