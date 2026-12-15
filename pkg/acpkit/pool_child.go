// pool_child.go 实现共享连接池的子会话（childSessionId）父子路由表、父回合取消级联 session/close、
// 入队阶段回放过滤器（IsReplayFilteredUpdate）、动态会话模式协商（ResolveDesiredACPMode）、
// RouteContext 上下文传递与有界早期更新 FIFO 缓冲。
package acpkit

import (
	"context"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

const (
	cascadeChildCloseTimeout  = 2 * time.Second
	maxEarlyBufferedSessions  = 16
	maxEarlyUpdatesPerSession = 64

	// MetaKeySubagentID 与 MetaKeySubagentLabel 供路由层向父回调透传子会话归属元数据。
	MetaKeySubagentID    = "plume.subagentId"
	MetaKeySubagentLabel = "plume.subagentLabel"
)

// RouteContext 描述由 SharedServerPool 附着在父会话权限/征询回调 ctx 上的子会话归属信息。
type RouteContext struct {
	ParentSessionID string
	SubagentID      string
	SubagentLabel   string
}

type routeContextKey struct{}

// WithRouteContext 将子会话路由上下文附着到派生 ctx 上。
func WithRouteContext(ctx context.Context, rc RouteContext) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, routeContextKey{}, rc)
}

// RouteContextFrom 从父会话权限/征询回调的 ctx 提取子会话路由归属信息。
func RouteContextFrom(ctx context.Context) (RouteContext, bool) {
	if ctx == nil {
		return RouteContext{}, false
	}
	rc, ok := ctx.Value(routeContextKey{}).(RouteContext)
	return rc, ok
}

// RegisterChildSession 将外部子代理会话 childSessionID 绑定至父会话，供子更新/权限/征询路由与级联关闭使用。
func (p *SharedServerPool) RegisterChildSession(profileKey, parentSessionID, childSessionID, label string) bool {
	parentID := strings.TrimSpace(parentSessionID)
	childID := strings.TrimSpace(childSessionID)
	if parentID == "" || childID == "" || parentID == childID {
		return false
	}
	_, st := p.activeState(profileKey)
	if st == nil {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.retired || st.sessions[parentID] == nil {
		return false
	}
	st.childToParent[childID] = childSessionRoute{
		parentSessionID: parentID,
		label:           strings.TrimSpace(label),
	}
	return true
}

// UnregisterChildSession 移除指定 childSessionID 的父子路由记录。
func (p *SharedServerPool) UnregisterChildSession(profileKey, childSessionID string) {
	childID := strings.TrimSpace(childSessionID)
	if childID == "" {
		return
	}
	_, st := p.activeState(profileKey)
	if st == nil {
		return
	}
	st.mu.Lock()
	delete(st.childToParent, childID)
	st.mu.Unlock()
}

// LiveChildSessions 返回指定父会话当前登记的所有存活子会话 ID 副本。
func (p *SharedServerPool) LiveChildSessions(profileKey, parentSessionID string) []string {
	parentID := strings.TrimSpace(parentSessionID)
	if parentID == "" {
		return nil
	}
	_, st := p.activeState(profileKey)
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []string
	for childID, route := range st.childToParent {
		if route.parentSessionID == parentID {
			out = append(out, childID)
		}
	}
	return out
}

// CancelSessionWithCascade 向父会话发送 session/cancel，并在对端支持 session/close 时
// 以 2s 独立短超时并发对所有存活子会话下发 session/close，防止孤儿子代理继续修改工作区。
func (p *SharedServerPool) CancelSessionWithCascade(
	ctx context.Context,
	profileKey, parentSessionID string,
	turnDone <-chan struct{},
	grace time.Duration,
) bool {
	_, st := p.activeState(profileKey)
	if st == nil || st.conn == nil {
		return false
	}
	var children []string
	if st.conn.SupportsSessionClose() {
		st.mu.Lock()
		for childID, route := range st.childToParent {
			if route.parentSessionID == parentSessionID {
				children = append(children, childID)
				delete(st.childToParent, childID)
			}
		}
		st.mu.Unlock()
	}

	var childWG sync.WaitGroup
	if len(children) > 0 {
		baseCtx := context.Background()
		if ctx != nil {
			baseCtx = context.WithoutCancel(ctx)
		}
		for _, cid := range children {
			childID := cid
			childWG.Add(1)
			go func() {
				defer childWG.Done()
				cctx, ccancel := context.WithTimeout(baseCtx, cascadeChildCloseTimeout)
				defer ccancel()
				// 子会话级联关闭属 best-effort，单子会话已提前结束时安全忽略错误。
				_ = st.conn.SessionClose(cctx, childID, cascadeChildCloseTimeout)
			}()
		}
	}

	converged := st.conn.CancelWithGrace(ctx, parentSessionID, turnDone, grace)
	childWG.Wait()
	return converged
}

// IsReplayFilteredUpdate 判断某条 session/update 在 replaying 阶段是否应被过滤，
// 防止恢复会话的历史文本/工具/差异事件污染当轮累加器，同时放行配置项/命令/模式/用量等当前态元数据。
func IsReplayFilteredUpdate(update RawSessionUpdate) bool {
	if len(update) == 0 {
		return false
	}
	kind := strings.ToLower(strings.TrimSpace(firstStringMap(update, "sessionUpdate", "type")))
	switch kind {
	case "config_option_update", "config_options_update",
		"available_commands_update", "current_mode_update",
		"session_info_update", "usage_update":
		return false
	case "user_message", "user_message_chunk",
		"agent_message", "agent_message_chunk",
		"agent_thought", "agent_thought_chunk",
		"tool_call", "tool_call_update", "tool_call_content_chunk",
		"terminal_update", "terminal_output_chunk",
		"plan", "plan_update", "plan_removed",
		"compaction_update", "compaction_summary_chunk",
		"state_update":
		return true
	default:
		return false
	}
}

func deliverTaggedSessionUpdate(fn func(RawSessionUpdate), item taggedSessionUpdate) {
	if fn == nil {
		return
	}
	if item.replaying && IsReplayFilteredUpdate(item.update) {
		return
	}
	fn(item.update)
}

func attachSubagentMeta(meta map[string]any, subagentID, label string) map[string]any {
	out := maps.Clone(meta)
	if out == nil {
		out = make(map[string]any, 2)
	}
	if subagentID != "" {
		out[MetaKeySubagentID] = subagentID
	}
	if label != "" {
		out[MetaKeySubagentLabel] = label
	}
	return out
}

type earlyUpdateBuffer struct {
	updates map[string][]taggedSessionUpdate
	order   []string
}

func (b *earlyUpdateBuffer) push(sessionID string, item taggedSessionUpdate) {
	if b.updates == nil {
		b.updates = make(map[string][]taggedSessionUpdate)
	}
	list, exists := b.updates[sessionID]
	if !exists {
		for len(b.order) >= maxEarlyBufferedSessions {
			delete(b.updates, b.order[0])
			b.order = b.order[1:]
		}
		b.order = append(b.order, sessionID)
	}
	if len(list) >= maxEarlyUpdatesPerSession {
		return
	}
	b.updates[sessionID] = append(list, item)
}

func (b *earlyUpdateBuffer) pop(sessionID string) []taggedSessionUpdate {
	list := b.updates[sessionID]
	if len(list) == 0 {
		return nil
	}
	delete(b.updates, sessionID)
	for i, id := range b.order {
		if id == sessionID {
			b.order = append(b.order[:i], b.order[i+1:]...)
			break
		}
	}
	return list
}

func (b *earlyUpdateBuffer) clear() {
	b.updates = nil
	b.order = nil
}

// ModeHintDialect 为 Dialect 的可选扩展接口，供具体 CLI 预设声明专属的 Plan 与默认非 Plan 模式 ID。
type ModeHintDialect interface {
	PlanModeID() string
	DefaultModeID() string
}

// ResolveModeOptions 描述动态解析目标 ACP 会话模式所需的权限档位、只读状态与方言提示。
type ResolveModeOptions struct {
	Dialect                Dialect
	PlanModeID             string
	DefaultModeID          string
	PreferredDefaultModeID string // 建连/恢复时记录的对端真实非 Plan 默认模式（退出 Plan 时优先切回）
	NativeAutoModeID       string // 可选：方言指定的原生 auto 模式 ID（默认匹配 "auto" / "#auto"）
	PermissionMode         string // Plume 权限档位："ask" / "auto" / "full"
	ReadOnly               bool
}

// DesiredModeResult 汇总动态模式协商结论。
type DesiredModeResult struct {
	ModeID           string // 应下发给远端的目标模式 ID（空表示对端未暴露可用模式，跳过下发）
	ConfigID         string // 若模式来自 ConfigOption，记录其 configId；否则为空（走 session/set_mode）
	DefaultModeID    string // 本次观测到的真实非 Plan 默认模式 ID，供会话态持久化记住
	PlanActive       bool   // 目标模式是否为 Plan 只读模式
	NativeAutoActive bool   // 目标模式是否为对端原生 auto（审批层须标 EnforcementNativeAutoEscalated）
	Changed          bool   // 目标模式是否与当前生效模式不同（false 时可跳过冗余 RPC）
}

// DetectDefaultNonPlanMode 从对端首次返回的 Modes / ConfigOptions 识别真实的非 Plan 默认模式（如 build/#agent/default），
// 绝不硬编码 "default"，防止在 OpenCode 等 CLI 上误发非法模式 ID。
func DetectDefaultNonPlanMode(sessionRes *SessionNewResult, dialect Dialect) string {
	candidates, current, _ := collectAvailableModes(sessionRes)
	hintPlan, hintDefault := extractModeHints(dialect, "", "")
	return pickNonPlanDefaultMode(candidates, current, "", hintDefault, hintPlan, "")
}

// ResolveDesiredACPMode 动态解析目标 ACP 模式：
// 1. ReadOnly 下优先切入方言声明的 PlanModeID / "plan" / "#plan" 后缀 URI；
// 2. 非 ReadOnly 且 PermissionMode=="auto" 且对端显式宣告原生 auto 时切入原生 auto 并标记 NativeAutoActive=true；
// 3. 其余场景切回对端真实非 Plan 默认模式（PreferredDefaultModeID -> Dialect -> 初始非 Plan -> 候选匹配），绝不写死 "default"。
func ResolveDesiredACPMode(sessionRes *SessionNewResult, opts ResolveModeOptions) DesiredModeResult {
	candidates, current, configID := collectAvailableModes(sessionRes)
	hintPlan, hintDefault := extractModeHints(opts.Dialect, opts.PlanModeID, opts.DefaultModeID)
	hintAuto := strings.TrimSpace(opts.NativeAutoModeID)
	defaultMode := pickNonPlanDefaultMode(candidates, current, opts.PreferredDefaultModeID, hintDefault, hintPlan, hintAuto)

	if opts.ReadOnly {
		if planID := matchPlanMode(candidates, hintPlan); planID != "" {
			return DesiredModeResult{
				ModeID:        planID,
				ConfigID:      configID,
				DefaultModeID: defaultMode,
				PlanActive:    true,
				Changed:       planID != current,
			}
		}
	} else if strings.EqualFold(strings.TrimSpace(opts.PermissionMode), "auto") {
		if autoID := matchNativeAutoMode(candidates, hintAuto); autoID != "" {
			return DesiredModeResult{
				ModeID:           autoID,
				ConfigID:         configID,
				DefaultModeID:    defaultMode,
				NativeAutoActive: true,
				Changed:          autoID != current,
			}
		}
	}

	return DesiredModeResult{
		ModeID:        defaultMode,
		ConfigID:      configID,
		DefaultModeID: defaultMode,
		Changed:       defaultMode != "" && defaultMode != current,
	}
}

func collectAvailableModes(sessionRes *SessionNewResult) (candidates []string, current string, configID string) {
	if sessionRes == nil {
		return nil, "", ""
	}
	seen := make(map[string]bool)
	add := func(id string) {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" || seen[trimmed] {
			return
		}
		seen[trimmed] = true
		candidates = append(candidates, trimmed)
	}
	if sessionRes.Modes != nil {
		current = strings.TrimSpace(sessionRes.Modes.CurrentModeID)
		for _, m := range sessionRes.Modes.AvailableModes {
			add(m.ID)
		}
	}
	for _, opt := range sessionRes.ConfigOptions {
		id := strings.ToLower(strings.TrimSpace(opt.ConfigID))
		cat := strings.ToLower(strings.TrimSpace(opt.Category))
		if id != "mode" && cat != "mode" {
			continue
		}
		configID = strings.TrimSpace(opt.ConfigID)
		if current == "" {
			current = strings.TrimSpace(opt.CurrentValue)
		}
		for _, item := range opt.Options {
			add(item.Value)
		}
		break
	}
	return candidates, current, configID
}

func extractModeHints(dialect Dialect, explicitPlan, explicitDefault string) (planID, defaultID string) {
	planID = strings.TrimSpace(explicitPlan)
	defaultID = strings.TrimSpace(explicitDefault)
	if mh, ok := dialect.(ModeHintDialect); ok && mh != nil {
		if planID == "" {
			planID = strings.TrimSpace(mh.PlanModeID())
		}
		if defaultID == "" {
			defaultID = strings.TrimSpace(mh.DefaultModeID())
		}
	}
	return planID, defaultID
}

func isPlanModeID(id, hintPlan string) bool {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" {
		return false
	}
	if hintPlan != "" && strings.EqualFold(trimmed, hintPlan) {
		return true
	}
	low := strings.ToLower(trimmed)
	return low == "plan" || strings.HasSuffix(low, "#plan")
}

func isDangerousBypassModeID(id string) bool {
	low := strings.ToLower(strings.TrimSpace(id))
	return low == "yolo" || low == "auto_edit" || low == "bypass" ||
		strings.Contains(low, "yolo") || strings.Contains(low, "bypass") ||
		strings.Contains(low, "allow-all") || strings.Contains(low, "allow_all") ||
		strings.Contains(low, "autopilot") || strings.Contains(low, "danger")
}

func isNativeAutoModeID(id, hintAuto string) bool {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" || isDangerousBypassModeID(trimmed) {
		return false
	}
	if hintAuto != "" && !isDangerousBypassModeID(hintAuto) && strings.EqualFold(trimmed, hintAuto) {
		return true
	}
	low := strings.ToLower(trimmed)
	return low == "auto" || strings.HasSuffix(low, "#auto")
}

func matchCandidateByHint(candidates []string, hint string, fallback func(string) bool) string {
	if h := strings.TrimSpace(hint); h != "" {
		for _, c := range candidates {
			if strings.EqualFold(c, h) {
				return c
			}
		}
	}
	for _, c := range candidates {
		if fallback(c) {
			return c
		}
	}
	return ""
}

func matchPlanMode(candidates []string, hintPlan string) string {
	return matchCandidateByHint(candidates, hintPlan, func(c string) bool { return isPlanModeID(c, "") })
}

func matchNativeAutoMode(candidates []string, hintAuto string) string {
	hint := strings.TrimSpace(hintAuto)
	if isDangerousBypassModeID(hint) {
		hint = ""
	}
	return matchCandidateByHint(candidates, hint, func(c string) bool { return isNativeAutoModeID(c, "") })
}

func pickNonPlanDefaultMode(candidates []string, current, preferred, hintDefault, hintPlan, hintAuto string) string {
	findExact := func(target string) string {
		if target == "" || isPlanModeID(target, hintPlan) || isDangerousBypassModeID(target) {
			return ""
		}
		if len(candidates) == 0 {
			return target
		}
		for _, c := range candidates {
			if strings.EqualFold(c, target) {
				return c
			}
		}
		return ""
	}
	if m := findExact(strings.TrimSpace(preferred)); m != "" {
		return m
	}
	if m := findExact(strings.TrimSpace(hintDefault)); m != "" {
		return m
	}
	if cur := strings.TrimSpace(current); cur != "" &&
		!isPlanModeID(cur, hintPlan) && !isNativeAutoModeID(cur, hintAuto) && !isDangerousBypassModeID(cur) {
		return cur
	}
	for _, wellKnown := range []string{"default", "build", "agent"} {
		for _, c := range candidates {
			low := strings.ToLower(c)
			if low == wellKnown || strings.HasSuffix(low, "#"+wellKnown) {
				return c
			}
		}
	}
	for _, c := range candidates {
		if !isPlanModeID(c, hintPlan) && !isNativeAutoModeID(c, hintAuto) && !isDangerousBypassModeID(c) {
			return c
		}
	}
	return ""
}

// NormalizeAdditionalDirectories 对额外工作区目录逐一规范化路径、去重并排序，供持久化与复用比对使用。
func NormalizeAdditionalDirectories(dirs []string) []string {
	if len(dirs) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(dirs))
	out := make([]string, 0, len(dirs))
	for _, raw := range dirs {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		norm := enginekit.CanonicalizeWorkspacePath(trimmed)
		if norm == "" {
			continue
		}
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return out
}

func canReusePersistedSession(in EstablishSessionInput, canonicalCWD, prevCWD string) bool {
	if in.ResetSession || in.PrevState == nil {
		return false
	}
	if strings.TrimSpace(in.PrevState.NativeSessionID) == "" || in.PrevState.Poisoned {
		return false
	}
	if strings.TrimSpace(in.PrevState.EngineID) != strings.TrimSpace(in.EngineID) {
		return false
	}
	if strings.TrimSpace(in.PrevState.LaunchConfigFingerprint) != strings.TrimSpace(in.LaunchConfigFingerprint) {
		return false
	}
	if prevCWD != "" && prevCWD != canonicalCWD {
		return false
	}
	if !slices.Equal(NormalizeAdditionalDirectories(in.PrevState.AdditionalDirectories), NormalizeAdditionalDirectories(in.AdditionalDirectories)) {
		return false
	}
	return CanReuseMCPServers(in.PrevState.MCPServerKeys, in.PrevState.MCPFingerprint, in.MCPServerKeys, in.MCPFingerprint)
}
