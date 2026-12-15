// approval.go 实现 Pi 桥接扩展 tool_call 审批评估、敏感路径硬拦截以及第三方扩展 UI 对话框路由。
package engine

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/bridge"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

var (
	piReadOnlyTools = map[string]bool{
		"read":        true,
		"grep":        true,
		"find":        true,
		"ls":          true,
		"tool_search": true,
	}
	piWriteTools = map[string]bool{
		"edit":  true,
		"write": true,
	}
	piExecTools = map[string]bool{
		"bash":       true,
		"powershell": true,
		"codemode":   true,
	}
)

// ApprovalDecision 表示桥接扩展 tool_call 审批预评估结论。
type ApprovalDecision struct {
	Action  string // "allow" | "deny" | "ask"
	Risk    string // "low" | "medium" | "high"
	Reason  string
	Summary string
	Detail  string
}

// ApprovalPolicyContext 封装评估一次工具调用所需的权限模式、工作区、额外根目录、受保护目录与宿主回环 MCP 服务名列表。
type ApprovalPolicyContext struct {
	PermissionMode string
	ReadOnly       bool
	CWD            string
	ExtraRoots     []string
	ProtectedDirs  []string
	HostMCPServers []string
}

// EvaluateToolApproval 按 Plume 统一安全不变量评估一次 Pi 工具调用请求：
// 1. 只读模式下任何写/执行工具直接拒绝；
// 2. 命中敏感凭证路径/受保护目录（含 ~/.pi/agent/auth.json）时，即便 full 模式也强制人工审批；
// 3. 工作区内无敏感命中的只读内置工具自动放行；
// 4. auto 模式自动放行工作区（及 ExtraRoots）内的常规 edit/write，bash/越界操作需人工审批；
// 5. full 模式自动放行非敏感操作。
func EvaluateToolApproval(req bridge.ApprovalRequest, pctx ApprovalPolicyContext) ApprovalDecision {
	tool := strings.ToLower(strings.TrimSpace(req.ToolName))
	cwd := strings.TrimSpace(pctx.CWD)
	if cwd == "" {
		cwd = strings.TrimSpace(req.CWD)
	}
	mode := strings.ToLower(strings.TrimSpace(pctx.PermissionMode))
	if mode == "" {
		mode = "ask"
	}

	paths := extractCandidatePaths(req.Input)
	cmd := extractCandidateCommand(req.Input)
	blockedRoots := enginekit.MergeBlockedRoots(pctx.ProtectedDirs, []string{"~/.pi/agent/auth.json"})

	pathAudit := enginekit.CheckApprovalPaths(cwd, paths, blockedRoots)
	withinAllowedRoots := allPathsWithinRoots(paths, cwd, pctx.ExtraRoots)
	cmdSens := enginekit.CheckSensitiveCommand(cmd, paths, cwd, blockedRoots)
	hasSensitive := pathAudit.HasSensitive || cmdSens.Sensitive
	sensReasons := mergeReasons(pathAudit.Reasons, cmdSens.Reasons)

	summary := formatApprovalSummary(tool, cmd, paths)
	detail := formatApprovalDetail(tool, cmd, paths, sensReasons)

	// 宿主动态注入的 Plume 回环 MCP 桥工具由 Plume MCP 后端自行执行只读过滤、路径守卫与原生审批，绝不二次弹窗。
	if isHostManagedMCPTool(tool, pctx.HostMCPServers) {
		return ApprovalDecision{Action: "allow", Risk: "low", Reason: "delegated_to_host_mcp_bridge", Summary: summary}
	}

	if pctx.ReadOnly {
		if !piReadOnlyTools[tool] {
			return ApprovalDecision{
				Action:  "deny",
				Risk:    "high",
				Reason:  "read_only_blocked",
				Summary: summary,
				Detail:  detail,
			}
		}
		if hasSensitive {
			return ApprovalDecision{
				Action:  "ask",
				Risk:    "high",
				Reason:  "sensitive_read",
				Summary: summary,
				Detail:  detail,
			}
		}
		if withinAllowedRoots {
			return ApprovalDecision{Action: "allow", Risk: "low", Reason: "readonly_within_workspace", Summary: summary}
		}
		return ApprovalDecision{Action: "ask", Risk: "medium", Reason: "outside_workspace_read", Summary: summary, Detail: detail}
	}

	// 敏感凭证与受保护目录在任何模式（含 full）下均不可自动放行。
	if hasSensitive {
		return ApprovalDecision{
			Action:  "ask",
			Risk:    "high",
			Reason:  "sensitive_target",
			Summary: summary,
			Detail:  detail,
		}
	}

	if piReadOnlyTools[tool] {
		if withinAllowedRoots || mode == "full" {
			return ApprovalDecision{Action: "allow", Risk: "low", Reason: "readonly_safe", Summary: summary}
		}
		return ApprovalDecision{Action: "ask", Risk: "medium", Reason: "outside_workspace_read", Summary: summary, Detail: detail}
	}

	if mode == "full" {
		return ApprovalDecision{Action: "allow", Risk: "medium", Reason: "full_mode_non_sensitive", Summary: summary}
	}

	if piWriteTools[tool] {
		if mode == "auto" && withinAllowedRoots {
			return ApprovalDecision{Action: "allow", Risk: "low", Reason: "auto_edit_in_workspace", Summary: summary}
		}
		risk := "medium"
		if !withinAllowedRoots {
			risk = "high"
		}
		return ApprovalDecision{Action: "ask", Risk: risk, Reason: "file_write_approval", Summary: summary, Detail: detail}
	}

	if piExecTools[tool] {
		return ApprovalDecision{Action: "ask", Risk: "high", Reason: "command_execution_approval", Summary: summary, Detail: detail}
	}

	return ApprovalDecision{Action: "ask", Risk: "medium", Reason: "tool_approval", Summary: summary, Detail: detail}
}

func isHostManagedMCPTool(tool string, hostServers []string) bool {
	if !strings.HasPrefix(tool, "mcp__") {
		return false
	}
	rest := tool[len("mcp__"):]
	sep := strings.Index(rest, "__")
	if sep <= 0 || sep >= len(rest)-2 {
		return false
	}
	server := strings.ToLower(strings.TrimSpace(rest[:sep]))
	if len(hostServers) == 0 {
		return server == "plume" || server == "plume_direct"
	}
	for _, s := range hostServers {
		if strings.EqualFold(strings.TrimSpace(s), server) {
			return true
		}
	}
	return false
}

// ExtensionUIRouterOptions 配置单回合 ExtensionUIRouter 所需的回调与审批策略。
type ExtensionUIRouterOptions struct {
	Run            TurnRun
	Client         *protocol.Client
	Policy         ApprovalPolicyContext
	OnFileEvent    func(bridge.FileEvent)
	OnAck          func(bridge.Ack)
	OnWarning      func(string)
	OnInfo         func(string)
	OnSessionTitle func(string)
	OnStatus       func(key, text string)
	OnWidget       func(key string, lines []string, placement string)
}

// ExtensionUIRouter 负责在单回合内路由所有 Pi extension_ui_request（审批、问答卡、文件事件、桥接回执、标题、通知与扩展状态/微件）。
type ExtensionUIRouter struct {
	run            TurnRun
	client         *protocol.Client
	policy         ApprovalPolicyContext
	onFileEvent    func(bridge.FileEvent)
	onAck          func(bridge.Ack)
	onWarning      func(string)
	onInfo         func(string)
	onSessionTitle func(string)
	onStatus       func(key, text string)
	onWidget       func(key string, lines []string, placement string)

	mu      sync.Mutex
	aborted bool
	cancels map[string]context.CancelFunc
}

// NewExtensionUIRouter 创建绑定单回合上下文的 Extension UI 路由器。
func NewExtensionUIRouter(opts ExtensionUIRouterOptions) *ExtensionUIRouter {
	return &ExtensionUIRouter{
		run:            opts.Run,
		client:         opts.Client,
		policy:         opts.Policy,
		onFileEvent:    opts.OnFileEvent,
		onAck:          opts.OnAck,
		onWarning:      opts.OnWarning,
		onInfo:         opts.OnInfo,
		onSessionTitle: opts.OnSessionTitle,
		onStatus:       opts.OnStatus,
		onWidget:       opts.OnWidget,
		cancels:        make(map[string]context.CancelFunc),
	}
}

// AbortAll 立即取消所有挂起中的审批卡/提问卡并防止后续新请求继续阻塞。
func (r *ExtensionUIRouter) AbortAll() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.aborted = true
	cancels := make([]context.CancelFunc, 0, len(r.cancels))
	for id, fn := range r.cancels {
		cancels = append(cancels, fn)
		delete(r.cancels, id)
	}
	r.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
}

// Handle 分发单条 Pi extension_ui_request 记录。
func (r *ExtensionUIRouter) Handle(baseCtx context.Context, req protocol.ExtensionUIRequest) {
	if r == nil {
		return
	}
	switch req.Method {
	case protocol.UIMethodSetStatus:
		if ack, ok := bridge.ParseAck(req.StatusKey, req.StatusText); ok {
			if r.onAck != nil {
				r.onAck(ack)
			}
			return
		}
		if fev, ok := bridge.ParseFileEvent(req.StatusKey, req.StatusText); ok {
			if r.onFileEvent != nil {
				r.onFileEvent(fev)
			}
			return
		}
		if key := strings.TrimSpace(req.StatusKey); key != "" && r.onStatus != nil {
			r.onStatus(key, req.StatusText)
		}
		return

	case protocol.UIMethodNotify:
		msg := strings.TrimSpace(enginekit.SanitizeUTF8(req.Message))
		if msg == "" {
			return
		}
		switch strings.ToLower(strings.TrimSpace(req.NotifyType)) {
		case "warning", "error":
			if r.onWarning != nil {
				r.onWarning(msg)
			}
		default:
			if r.onInfo != nil {
				r.onInfo(msg)
			}
		}
		return

	case protocol.UIMethodSetTitle:
		title := enginekit.CleanSessionTitle(req.Title, maxTitleRunes)
		if title != "" && r.onSessionTitle != nil {
			r.onSessionTitle(title)
		}
		return

	case protocol.UIMethodSetWidget:
		if key := strings.TrimSpace(req.WidgetKey); key != "" && r.onWidget != nil {
			r.onWidget(key, append([]string(nil), req.WidgetLines...), strings.TrimSpace(req.WidgetPlacement))
		}
		return

	case protocol.UIMethodSetEditorText:
		return
	}

	if !req.IsDialog() {
		return
	}
	resp := r.handleDialog(baseCtx, req)
	if r.client != nil && !r.client.IsClosed() {
		_ = r.client.RespondExtensionUI(context.Background(), resp)
	}
}

func (r *ExtensionUIRouter) handleDialog(baseCtx context.Context, req protocol.ExtensionUIRequest) protocol.ExtensionUIResponse {
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	r.mu.Lock()
	if r.aborted {
		r.mu.Unlock()
		return protocol.NewCancelUIResponse(req.ID)
	}
	var (
		callCtx context.Context
		cancel  context.CancelFunc
	)
	if req.Timeout > 0 {
		callCtx, cancel = context.WithTimeout(baseCtx, time.Duration(req.Timeout)*time.Millisecond)
	} else {
		callCtx, cancel = context.WithCancel(baseCtx)
	}
	r.cancels[req.ID] = cancel
	r.mu.Unlock()
	defer func() {
		cancel()
		r.mu.Lock()
		delete(r.cancels, req.ID)
		r.mu.Unlock()
	}()

	if req.Method == protocol.UIMethodConfirm {
		if appReq, ok := bridge.ParseApprovalTitle(req.Title); ok {
			return r.handleBridgeApproval(callCtx, req.ID, appReq)
		}
		return r.handleGenericConfirm(callCtx, req)
	}
	return r.handleGenericHumanInput(callCtx, req)
}

func (r *ExtensionUIRouter) handleBridgeApproval(ctx context.Context, uiReqID string, appReq bridge.ApprovalRequest) protocol.ExtensionUIResponse {
	dec := EvaluateToolApproval(appReq, r.policy)
	switch dec.Action {
	case "allow":
		return protocol.NewConfirmUIResponse(uiReqID, true)
	case "deny":
		return protocol.NewConfirmUIResponse(uiReqID, false)
	}
	if r.run == nil {
		return protocol.NewCancelUIResponse(uiReqID)
	}
	res, err := r.run.Approve(ctx, pluginsdk.ApproveRequest{
		Title:       dec.Summary,
		Description: dec.Detail,
		Reason:      dec.Reason,
		Action:      appReq.ToolName,
		Risk:        dec.Risk,
		Subject:     appReq.ToolName,
	})
	if err != nil {
		return protocol.NewCancelUIResponse(uiReqID)
	}
	return protocol.NewConfirmUIResponse(uiReqID, res.Approved)
}

func (r *ExtensionUIRouter) handleGenericConfirm(ctx context.Context, req protocol.ExtensionUIRequest) protocol.ExtensionUIResponse {
	if r.run == nil {
		return protocol.NewCancelUIResponse(req.ID)
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = strings.TrimSpace(req.Message)
	}
	res, err := r.run.Approve(ctx, pluginsdk.ApproveRequest{
		Title:       title,
		Description: strings.TrimSpace(req.Message),
		Action:      "pi_extension",
		Risk:        "medium",
	})
	if err != nil {
		return protocol.NewCancelUIResponse(req.ID)
	}
	return protocol.NewConfirmUIResponse(req.ID, res.Approved)
}

func (r *ExtensionUIRouter) handleGenericHumanInput(ctx context.Context, req protocol.ExtensionUIRequest) protocol.ExtensionUIResponse {
	if r.run == nil {
		return protocol.NewCancelUIResponse(req.ID)
	}
	question := strings.TrimSpace(req.Title)
	if question == "" {
		question = strings.TrimSpace(req.Message)
	}
	ask := pluginsdk.AskHumanRequest{
		Question:    question,
		Placeholder: strings.TrimSpace(req.Placeholder),
		Multiline:   req.Method == protocol.UIMethodEditor,
	}
	if req.Method == protocol.UIMethodSelect && len(req.Options) > 0 {
		ask.Options = append([]string(nil), req.Options...)
	}
	if req.Method == protocol.UIMethodEditor && req.Prefill != "" {
		ask.Placeholder = req.Prefill
	}
	res, err := r.run.AskHuman(ctx, ask)
	if err != nil || res.Declined || res.Skipped {
		return protocol.NewCancelUIResponse(req.ID)
	}
	if req.Method == protocol.UIMethodSelect && strings.TrimSpace(res.Answer) == "" {
		return protocol.NewCancelUIResponse(req.ID)
	}
	return protocol.NewValueUIResponse(req.ID, res.Answer)
}

func extractCandidatePaths(input map[string]any) []string {
	if len(input) == 0 {
		return nil
	}
	var out []string
	seen := make(map[string]bool)
	add := func(v any) {
		if s, ok := v.(string); ok {
			t := strings.TrimSpace(s)
			if t != "" && !seen[t] {
				seen[t] = true
				out = append(out, t)
			}
		}
	}
	for _, key := range []string{"path", "file_path", "filePath", "target", "target_path", "cwd", "dir", "directory"} {
		add(input[key])
	}
	return out
}

func extractCandidateCommand(input map[string]any) string {
	if len(input) == 0 {
		return ""
	}
	for _, key := range []string{"command", "cmd", "commandLine", "script", "code"} {
		if s, ok := input[key].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func allPathsWithinRoots(paths []string, cwd string, extraRoots []string) bool {
	if len(paths) == 0 {
		return true
	}
	roots := make([]string, 0, 1+len(extraRoots))
	if strings.TrimSpace(cwd) != "" {
		roots = append(roots, cwd)
	}
	for _, er := range extraRoots {
		if t := strings.TrimSpace(er); t != "" {
			roots = append(roots, t)
		}
	}
	if len(roots) == 0 {
		return false
	}
	for _, p := range paths {
		matched := false
		for _, root := range roots {
			if enginekit.IsPathWithinWorkspace(p, root) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func mergeReasons(a, b []string) []string {
	seen := make(map[string]bool, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, list := range [][]string{a, b} {
		for _, item := range list {
			if item != "" && !seen[item] {
				seen[item] = true
				out = append(out, item)
			}
		}
	}
	return out
}

func formatApprovalSummary(tool, cmd string, paths []string) string {
	if cmd != "" {
		preview := cmd
		if len(preview) > 120 {
			preview = preview[:120] + "..."
		}
		return fmt.Sprintf("Pi %s: %s", tool, preview)
	}
	if len(paths) > 0 {
		return fmt.Sprintf("Pi %s: %s", tool, paths[0])
	}
	return fmt.Sprintf("Pi %s", tool)
}

func formatApprovalDetail(tool, cmd string, paths, reasons []string) string {
	var parts []string
	if cmd != "" {
		parts = append(parts, "Command: "+cmd)
	}
	if len(paths) > 0 {
		parts = append(parts, "Paths: "+strings.Join(paths, ", "))
	}
	if len(reasons) > 0 {
		parts = append(parts, "Security notice: "+strings.Join(reasons, "; "))
	}
	if len(parts) == 0 {
		return "Tool: " + tool
	}
	return strings.Join(parts, "\n")
}
