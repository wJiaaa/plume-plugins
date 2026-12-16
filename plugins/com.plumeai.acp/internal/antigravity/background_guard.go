// background_guard.go 实现按连接实例与会话隔离的后台/周期任务保护状态机（turn 与 transport 两级作用域），
// 防止 SSE 静默自动恢复误杀正在后台运行的子进程、子代理、一次性定时任务或常驻 daemon/cron 任务。
package antigravity

import (
	"regexp"
	"strings"
	"sync"
)

// BackgroundGuardScope 描述某个会话当前的后台任务保护级别。
type BackgroundGuardScope string

const (
	// BackgroundGuardNone 表示当前无活跃后台/周期任务保护。
	BackgroundGuardNone BackgroundGuardScope = "none"
	// BackgroundGuardTurn 表示回合级后台任务保护（保留至正常 end_turn 或干净取消后下一回合启动前）。
	BackgroundGuardTurn BackgroundGuardScope = "turn"
	// BackgroundGuardTransport 表示连接级常驻/周期任务保护（跨回合保留至显式数值 exit_code 或连接关闭）。
	BackgroundGuardTransport BackgroundGuardScope = "transport"

	// SSEStallResumePrompt 是 SSE 静默自动恢复续接时发往原会话的防重续跑指令。
	SSEStallResumePrompt = "The previous response stream stalled mid-turn and the connection was restored. Before continuing, review your prior tool outputs and partial response in this session. Do not repeat already completed file writes, commands, or paragraphs; continue cleanly from where you left off."
)

var backgroundTaskIDPattern = regexp.MustCompile(`(?i)\btask\s+id\s*:`)

// BackgroundGuardEvent 描述进入后台任务守卫的单条工具事件事实。
type BackgroundGuardEvent struct {
	ToolCallID         string
	RawToolName        string
	CanonicalToolName  string
	Kind               string
	Status             string
	RawInput           map[string]any
	OutputText         string
	HasNumericExitCode bool
	IsReplay           bool
}

type bgSessionState struct {
	turnCalls       map[string]struct{}
	transportCalls  map[string]struct{}
	turnArmed       bool
	clearOnNextTurn bool
}

// BackgroundTaskGuard 维护单条 ACP 连接上各原生会话的两级后台/周期任务保护状态。
type BackgroundTaskGuard struct {
	mu       sync.Mutex
	sessions map[string]*bgSessionState
}

// NewBackgroundTaskGuard 创建绑定到单个连接生命周期的后台任务保护状态机。
func NewBackgroundTaskGuard() *BackgroundTaskGuard {
	return &BackgroundTaskGuard{
		sessions: make(map[string]*bgSessionState),
	}
}

// ObserveToolEvent 消费单条实时工具事件并更新对应会话的 turn / transport 保护集合。
// 历史回放帧（IsReplay==true）一律忽略，绝不建立保护。
func (g *BackgroundTaskGuard) ObserveToolEvent(sessionID string, ev BackgroundGuardEvent) {
	if g == nil || ev.IsReplay {
		return
	}
	sid := strings.TrimSpace(sessionID)
	callID := strings.TrimSpace(ev.ToolCallID)
	if sid == "" || callID == "" {
		return
	}

	rawLower := normalizeGuardToolName(ev.RawToolName)
	canonLower := strings.ToLower(strings.TrimSpace(ev.CanonicalToolName))
	kindLower := strings.ToLower(strings.TrimSpace(ev.Kind))
	statusLower := strings.ToLower(strings.TrimSpace(ev.Status))

	isCmd := isCommandCapableGuardTool(rawLower, canonLower, kindLower)
	isSchedule := rawLower == "schedule" || canonLower == "schedule"
	isSubagent := rawLower == "invoke_subagent" || canonLower == "invoke_subagent" || rawLower == "spawn_agent" || canonLower == "spawn_agent"

	isDaemon := isCmd && boolFieldAny(ev.RawInput, "IsDaemon", "is_daemon", "isDaemon")
	hasCron := isSchedule && strings.TrimSpace(stringFieldAny(ev.RawInput, "CronExpression", "cron_expression", "cronExpression")) != ""
	isOneShotSchedule := isSchedule && !hasCron
	hasCmdBgMarker := isCmd && matchesBackgroundCommandOutput(ev.OutputText)

	isFailed := statusLower == "failed" || statusLower == "error" || statusLower == "cancelled" || statusLower == "canceled"

	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.ensureSessionLocked(sid)

	if isFailed {
		delete(st.transportCalls, callID)
		delete(st.turnCalls, callID)
		if len(st.turnCalls) == 0 {
			st.turnArmed = false
		}
		return
	}

	if ev.HasNumericExitCode {
		delete(st.transportCalls, callID)
		delete(st.turnCalls, callID)
		return
	}

	if isDaemon || hasCron {
		st.transportCalls[callID] = struct{}{}
		return
	}
	if isSubagent || isOneShotSchedule || hasCmdBgMarker {
		st.turnCalls[callID] = struct{}{}
		st.turnArmed = true
		st.clearOnNextTurn = false
	}
}

// Scope 返回指定会话当前生效的最高保护级别（transport > turn > none）。
func (g *BackgroundTaskGuard) Scope(sessionID string) BackgroundGuardScope {
	if g == nil {
		return BackgroundGuardNone
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return BackgroundGuardNone
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.sessions[sid]
	if st == nil {
		return BackgroundGuardNone
	}
	if len(st.transportCalls) > 0 {
		return BackgroundGuardTransport
	}
	if len(st.turnCalls) > 0 || st.turnArmed {
		return BackgroundGuardTurn
	}
	return BackgroundGuardNone
}

// OnCleanTurnEnd 在会话收到正常 end_turn 时释放回合级保护，同时跨回合保留 transport 级保护。
func (g *BackgroundTaskGuard) OnCleanTurnEnd(sessionID string) {
	if g == nil {
		return
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.sessions[sid]
	if st == nil {
		return
	}
	clear(st.turnCalls)
	st.turnArmed = false
	st.clearOnNextTurn = false
	if len(st.transportCalls) == 0 {
		delete(g.sessions, sid)
	}
}

// MarkTurnClearOnNextStart 在用户主动 Stop 并干净收敛后做标记，待下一回合启动前释放旧回合级保护。
func (g *BackgroundTaskGuard) MarkTurnClearOnNextStart(sessionID string) {
	if g == nil {
		return
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if st := g.sessions[sid]; st != nil {
		st.clearOnNextTurn = true
	}
}

// OnTurnStart 在新回合启动前清理已标记待释放的旧回合级保护（始终保留 transport 级保护）。
func (g *BackgroundTaskGuard) OnTurnStart(sessionID string) {
	if g == nil {
		return
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.sessions[sid]
	if st == nil || !st.clearOnNextTurn {
		return
	}
	clear(st.turnCalls)
	st.turnArmed = false
	st.clearOnNextTurn = false
	if len(st.transportCalls) == 0 {
		delete(g.sessions, sid)
	}
}

// ClearSession 在会话关闭或删除时移除其全部保护状态。
func (g *BackgroundTaskGuard) ClearSession(sessionID string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	delete(g.sessions, strings.TrimSpace(sessionID))
	g.mu.Unlock()
}

// ResetAll 在连接关闭或退休时清空全部会话（含 transport 级）保护状态。
func (g *BackgroundTaskGuard) ResetAll() {
	if g == nil {
		return
	}
	g.mu.Lock()
	clear(g.sessions)
	g.mu.Unlock()
}

func (g *BackgroundTaskGuard) ensureSessionLocked(sid string) *bgSessionState {
	st := g.sessions[sid]
	if st == nil {
		st = &bgSessionState{
			turnCalls:      make(map[string]struct{}),
			transportCalls: make(map[string]struct{}),
		}
		g.sessions[sid] = st
	}
	return st
}

func normalizeGuardToolName(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if stripped, ok := stripRunToolPrefix(trimmed); ok {
		trimmed = stripped
	}
	return strings.ToLower(strings.TrimSpace(trimmed))
}

// isCommandCapableGuardTool 严格限制仅命令类工具或未命名 execute/other 工具能通过输出文案触发后台保护，
// 防止 read/edit/write/grep/glob/mcp__* 读取包含该文案的文档或代码时产生误报。
func isCommandCapableGuardTool(rawLower, canonLower, kindLower string) bool {
	if canonLower == "bash" {
		return true
	}
	switch rawLower {
	case "run_command", "bash", "execute_command", "exec_command", "exec", "shell", "run_shell_command", "execute_bash", "terminal":
		return true
	}
	if strings.HasPrefix(canonLower, "mcp__") || canonLower == "mcp_call" {
		return false
	}
	if (rawLower == "" || rawLower == "tool" || rawLower == "other") &&
		(canonLower == "" || canonLower == "tool" || canonLower == "other") &&
		(kindLower == "execute" || kindLower == "other") {
		return true
	}
	return false
}

func matchesBackgroundCommandOutput(output string) bool {
	if strings.TrimSpace(output) == "" {
		return false
	}
	if strings.Contains(strings.ToLower(output), "tool is running as a background task") {
		return true
	}
	return backgroundTaskIDPattern.MatchString(output)
}

func boolFieldAny(m map[string]any, keys ...string) bool {
	if len(m) == 0 {
		return false
	}
	for _, k := range keys {
		if b, ok := m[k].(bool); ok && b {
			return true
		}
	}
	return false
}

func stringFieldAny(m map[string]any, keys ...string) string {
	if len(m) == 0 {
		return ""
	}
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}
