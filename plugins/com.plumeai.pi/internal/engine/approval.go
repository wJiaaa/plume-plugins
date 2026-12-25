// approval.go 实现 Pi 桥接扩展 tool_call 到 Plume 宿主统一权限裁决的映射，以及第三方扩展 UI 对话框路由。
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
	"github.com/wJiaaa/plume/pkg/pluginapi"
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

// ExtensionUIRouterOptions 配置单回合 ExtensionUIRouter 所需的回调与工作目录。
type ExtensionUIRouterOptions struct {
	Run            TurnRun
	Client         *protocol.Client
	CWD            string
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
	cwd            string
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
		cwd:            strings.TrimSpace(opts.CWD),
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

// BuildBridgeApproveRequest 将桥接扩展上报的 Pi tool_call 结构化映射为宿主统一权限裁决请求。
// 插件侧不做本地自动放行或服务名免审，全部交由宿主按模式、路径与敏感红线统一裁决。
func BuildBridgeApproveRequest(appReq bridge.ApprovalRequest, defaultCWD string) pluginsdk.ApproveRequest {
	rawTool := strings.TrimSpace(appReq.ToolName)
	tool := strings.ToLower(rawTool)
	cwd := strings.TrimSpace(appReq.CWD)
	if cwd == "" {
		cwd = strings.TrimSpace(defaultCWD)
	}

	paths, pathsComplete := extractCandidatePaths(appReq.Input)
	cmd := extractCandidateCommandVerbatim(appReq.Input)
	op := classifyPiApprovalOp(tool)

	req := pluginsdk.ApproveRequest{
		Op:          op,
		Enforcement: pluginapi.EnforcementUnsandboxed,
		RequestID:   strings.TrimSpace(appReq.ToolCallID),
		Paths:       paths,
		Command:     cmd,
		CWD:         cwd,
		ToolName:    rawTool,
		Title:       formatApprovalSummary(rawTool, cmd, paths),
		Description: formatApprovalDetail(rawTool, cmd, paths),
		Action:      rawTool,
		AllowAlways: true,
		Subject:     rawTool,
	}
	if !pathsComplete {
		req.PathsComplete = pluginapi.BoolPtr(false)
	}
	return req
}

func classifyPiApprovalOp(lowerTool string) pluginapi.ApproveOpKind {
	switch {
	case piReadOnlyTools[lowerTool]:
		return pluginapi.ApproveOpRead
	case piWriteTools[lowerTool]:
		return pluginapi.ApproveOpWrite
	case piExecTools[lowerTool]:
		return pluginapi.ApproveOpBash
	default:
		return pluginapi.ApproveOpConfirm
	}
}

func (r *ExtensionUIRouter) handleBridgeApproval(ctx context.Context, uiReqID string, appReq bridge.ApprovalRequest) protocol.ExtensionUIResponse {
	if r.run == nil {
		return protocol.NewCancelUIResponse(uiReqID)
	}
	res, err := r.run.Approve(ctx, BuildBridgeApproveRequest(appReq, r.cwd))
	if err != nil {
		return protocol.NewCancelUIResponse(uiReqID)
	}
	return protocol.NewConfirmUIResponse(uiReqID, res.IsApproved())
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
		Op:          pluginapi.ApproveOpConfirm,
		Enforcement: pluginapi.EnforcementUnsandboxed,
		ForceHuman:  true,
		Title:       title,
		Description: strings.TrimSpace(req.Message),
		Action:      "pi_extension",
		ToolName:    "pi_extension",
	})
	if err != nil {
		return protocol.NewCancelUIResponse(req.ID)
	}
	return protocol.NewConfirmUIResponse(req.ID, res.IsApproved())
}

func (r *ExtensionUIRouter) handleGenericHumanInput(ctx context.Context, req protocol.ExtensionUIRequest) protocol.ExtensionUIResponse {
	if r.run == nil {
		return protocol.NewCancelUIResponse(req.ID)
	}
	question := strings.TrimSpace(req.Title)
	if question == "" {
		question = strings.TrimSpace(req.Message)
	}
	spec := enginekit.SingleAskHumanSpec{
		Question:    question,
		Placeholder: strings.TrimSpace(req.Placeholder),
	}
	if req.Method == protocol.UIMethodSelect && len(req.Options) > 0 {
		spec.Options = append([]string(nil), req.Options...)
	} else {
		spec.AllowCustomInput = true
	}
	if req.Method == protocol.UIMethodEditor && req.Prefill != "" {
		spec.Placeholder = req.Prefill
	}
	ask := enginekit.BuildSingleAskHumanRequest(spec)
	res, err := r.run.AskHuman(ctx, ask)
	parsed := enginekit.ParseSingleAskHumanResult(ask, res)
	if err != nil || !parsed.Answered || parsed.Dismissed || parsed.Skipped || parsed.Expired {
		return protocol.NewCancelUIResponse(req.ID)
	}
	if req.Method == protocol.UIMethodSelect && parsed.First == "" {
		return protocol.NewCancelUIResponse(req.ID)
	}
	return protocol.NewValueUIResponse(req.ID, parsed.First)
}

func extractCandidatePaths(input map[string]any) ([]string, bool) {
	if len(input) == 0 {
		return nil, true
	}
	var out []string
	seen := make(map[string]bool)
	complete := true
	for _, key := range []string{"path", "file_path", "filePath", "target", "target_path", "cwd", "dir", "directory"} {
		raw, exists := input[key]
		if !exists || raw == nil {
			continue
		}
		s, ok := raw.(string)
		if !ok {
			complete = false
			continue
		}
		if strings.ContainsRune(s, '\x00') {
			complete = false
			continue
		}
		t := strings.TrimSpace(s)
		if t != "" && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out, complete
}

// extractCandidateCommandVerbatim 原样提取命令字符串，不剥离尾随 \r 或控制空白，保证审批展示与执行字符一致。
func extractCandidateCommandVerbatim(input map[string]any) string {
	if len(input) == 0 {
		return ""
	}
	for _, key := range []string{"command", "cmd", "commandLine", "script", "code"} {
		if s, ok := input[key].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

func formatApprovalSummary(tool, cmd string, paths []string) string {
	if cmd != "" {
		preview := cmd
		if runes := []rune(preview); len(runes) > 120 {
			preview = string(runes[:120]) + "..."
		}
		return fmt.Sprintf("Pi %s: %s", tool, preview)
	}
	if len(paths) > 0 {
		return fmt.Sprintf("Pi %s: %s", tool, paths[0])
	}
	return fmt.Sprintf("Pi %s", tool)
}

func formatApprovalDetail(tool, cmd string, paths []string) string {
	var parts []string
	if cmd != "" {
		parts = append(parts, "Command: "+cmd)
	}
	if len(paths) > 0 {
		parts = append(parts, "Paths: "+strings.Join(paths, ", "))
	}
	if len(parts) == 0 {
		return "Tool: " + tool
	}
	return strings.Join(parts, "\n")
}
