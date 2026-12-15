// router.go 实现 Codex 反向 ServerRequest 路由与命令执行、文件修改、扩展权限审批处理（严格 fail-closed）。
package policy

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

// TurnActor 抽象单回合内可向宿主发起人工审批与提问的交互通道，由 pluginsdk.EngineTurnRun 直接满足。
type TurnActor interface {
	Approve(ctx context.Context, req pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error)
	AskHuman(ctx context.Context, req pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error)
}

// ServerRequestContext 保存单次反向请求路由所需的回合交互器与权限上下文。
type ServerRequestContext struct {
	Actor             TurnActor
	PermissionMode    string
	ReadOnly          bool
	CWD               string
	LookupFileChanges func(threadID, itemID string) FileChangeLookupResult
}

var supportedServerRequestMethods = map[string]bool{
	protocol.MethodCommandExecutionRequestApproval: true,
	protocol.MethodFileChangeRequestApproval:       true,
	protocol.MethodPermissionsRequestApproval:      true,
	protocol.MethodToolRequestUserInput:            true,
	protocol.MethodLegacyToolRequestUserInput:      true,
	protocol.MethodMcpServerElicitationRequest:     true,
}

// ServerRequestRouter 基于 enginekit.RequestTracker 管理单回合内挂起的反向审批/问答生命周期，确保异常或中止时严格 fail-closed。
type ServerRequestRouter struct {
	tracker *enginekit.RequestTracker
	nextSeq atomic.Uint64
}

// NewServerRequestRouter 创建新的反向请求安全路由器。
func NewServerRequestRouter() *ServerRequestRouter {
	return &ServerRequestRouter{tracker: enginekit.NewRequestTracker()}
}

// HandleRequest 分发 Codex app-server 发起的审批与问答请求，不支持的方法返回 -32601。
func (r *ServerRequestRouter) HandleRequest(
	ctx context.Context,
	method string,
	params map[string]any,
	reqID protocol.RPCID,
	rc ServerRequestContext,
) (any, error) {
	if !supportedServerRequestMethods[method] {
		return nil, &protocol.RPCError{
			Code:    protocol.CodeMethodNotFound,
			Message: "Unsupported Codex server request method: " + method,
			Method:  method,
		}
	}
	if ctx == nil {
		ctx = context.Background()
	}

	key := reqID.Key
	if key == "" {
		key = reqID.String()
	}
	if key == "" {
		key = "anon"
	}
	r.tracker.CancelSession(key)
	invID := fmt.Sprintf("%s#%d", key, r.nextSeq.Add(1))
	reqCtx, unregister, err := r.tracker.Register(ctx, invID, key)
	if err != nil {
		return nil, err
	}
	defer unregister()

	switch method {
	case protocol.MethodCommandExecutionRequestApproval:
		return r.handleCommandExecutionApproval(reqCtx, reqID, params, rc), nil
	case protocol.MethodFileChangeRequestApproval:
		return r.handleFileChangeApproval(reqCtx, reqID, params, rc), nil
	case protocol.MethodPermissionsRequestApproval:
		return r.handlePermissionsApproval(reqCtx, reqID, params, rc), nil
	case protocol.MethodToolRequestUserInput, protocol.MethodLegacyToolRequestUserInput:
		return r.handleToolRequestUserInput(reqCtx, params, rc), nil
	case protocol.MethodMcpServerElicitationRequest:
		return r.handleMcpElicitation(reqCtx, reqID, params, rc), nil
	default:
		return nil, &protocol.RPCError{
			Code:    protocol.CodeMethodNotFound,
			Message: "Unsupported Codex server request method: " + method,
			Method:  method,
		}
	}
}

// NotifyResolved 在收到 serverRequest/resolved 时立即取消对应挂起的交互。
func (r *ServerRequestRouter) NotifyResolved(reqID protocol.RPCID) {
	key := reqID.Key
	if key == "" {
		key = reqID.String()
	}
	r.tracker.CancelSession(key)
}

// AbortAll 在回合结束或连接断开时取消所有挂起的反向审批与提问。
func (r *ServerRequestRouter) AbortAll() {
	r.tracker.CancelAll()
}

func (r *ServerRequestRouter) handleCommandExecutionApproval(ctx context.Context, reqID protocol.RPCID, params map[string]any, rc ServerRequestContext) map[string]any {
	if ctx.Err() != nil {
		return map[string]any{"decision": "cancel"}
	}
	kind := normalizeCommandApprovalKind(params["kind"])
	availableDecisions := extractAvailableDecisions(params["availableDecisions"])
	commandText := extractCommandText(params["command"])
	cwd := nonEmptyStr(params["cwd"])
	if cwd == "" {
		cwd = strings.TrimSpace(rc.CWD)
	}
	reason := nonEmptyStr(params["reason"])

	var lines []string
	switch kind {
	case "humanCommand":
		lines = append(lines, "操作类型：需要人工单次确认的受管检查点（仅支持单次批准，不记录会话级授权）。")
	case "writeStdin":
		lines = append(lines, "操作类型：向运行中终端写入标准输入（writeStdin）。")
	}
	if rc.ReadOnly {
		lines = append(lines, "当前处于只读模式（read-only），请谨慎确认是否允许执行。")
	}
	if strings.TrimSpace(commandText) != "" {
		lines = append(lines, "命令："+commandText)
	}
	if cwd != "" {
		lines = append(lines, "目录："+cwd)
	}
	if reason != "" {
		lines = append(lines, "原因："+reason)
	}
	var netCtxMap map[string]any
	if netCtx, ok := params["networkApprovalContext"].(map[string]any); ok {
		netCtxMap = netCtx
		if host := nonEmptyStr(netCtx["host"]); host != "" {
			proto := nonEmptyStr(netCtx["protocol"])
			if proto != "" {
				lines = append(lines, fmt.Sprintf("网络访问：%s://%s", proto, host))
			} else {
				lines = append(lines, "网络访问："+host)
			}
		}
	}

	title := "命令执行审批"
	switch kind {
	case "writeStdin":
		title = "终端输入审批"
	case "humanCommand":
		title = "人工确认命令执行审批"
	}

	desc := strings.Join(lines, "\n")
	if desc == "" {
		desc = "Codex 请求执行一条终端命令。"
	}
	action := "command_execution"
	if kind == "writeStdin" {
		action = "command_write_stdin"
	}
	detailPayload := map[string]any{
		"method":  protocol.MethodCommandExecutionRequestApproval,
		"kind":    kind,
		"command": commandText,
		"cwd":     cwd,
		"reason":  reason,
	}
	if netCtxMap != nil {
		detailPayload["networkApprovalContext"] = netCtxMap
	}
	if len(availableDecisions) > 0 {
		detailPayload["availableDecisions"] = availableDecisions
	}
	details, _ := json.Marshal(detailPayload)

	forceHuman := kind == "humanCommand"
	subject := buildApprovalSubject(action, firstNonEmpty(strings.TrimSpace(commandText), cwd))
	decision := requestApprovalDecision(ctx, rc.Actor, pluginsdk.ApproveRequest{
		Op:          pluginsdk.ApproveOpBash,
		Enforcement: pluginsdk.EnforcementSandboxed,
		RequestID:   reqID.String(),
		Command:     commandText,
		CWD:         cwd,
		ForceHuman:  forceHuman,
		Title:       title,
		Description: desc,
		Reason:      buildApprovalReason(reason, "Codex 请求执行终端命令"),
		Action:      action,
		ToolName:    action,
		AllowAlways: !forceHuman,
		Subject:     subject,
		Details:     details,
	})
	if decision == "accept" && len(availableDecisions) > 0 && !slices.Contains(availableDecisions, "accept") {
		decision = "decline"
	}
	return map[string]any{"decision": decision}
}

func (r *ServerRequestRouter) handleFileChangeApproval(ctx context.Context, reqID protocol.RPCID, params map[string]any, rc ServerRequestContext) map[string]any {
	if ctx.Err() != nil {
		return map[string]any{"decision": "cancel"}
	}
	threadID := nonEmptyStr(params["threadId"])
	itemID := nonEmptyStr(params["itemId"])
	grantRoot := nonEmptyStr(params["grantRoot"])
	reason := nonEmptyStr(params["reason"])
	availableDecisions := extractAvailableDecisions(params["availableDecisions"])
	var lookup FileChangeLookupResult
	if rc.LookupFileChanges != nil && itemID != "" {
		lookup = rc.LookupFileChanges(threadID, itemID)
	}
	candidates, extraPaths, diffPreview := extractFileChangeApprovalCandidates(params, grantRoot, lookup.Items)
	for _, p := range candidates {
		if strings.ContainsRune(p, '\x00') {
			return map[string]any{"decision": "decline"}
		}
	}

	unknownTargets := len(candidates) == 0 && grantRoot == ""
	pathsComplete := !unknownTargets && lookup.Truncated == 0
	var lines []string
	if lookup.Truncated > 0 {
		lines = append(lines, fmt.Sprintf("⚠️ 高风险警示：本次变更超出展示上限，另有 %d 个文件路径未展示，请谨慎确认。", lookup.Truncated))
	}
	if unknownTargets {
		lines = append(lines, "⚠️ 高风险警示：未能获取本次文件变更的具体路径列表，请谨慎确认。")
	}
	if grantRoot != "" {
		lines = append(lines, "授权根目录："+grantRoot)
	}
	if len(extraPaths) > 0 {
		shown := extraPaths
		if len(shown) > 8 {
			shown = shown[:8]
		}
		lines = append(lines, "涉及路径："+strings.Join(shown, "、"))
	}
	if diffPreview != "" {
		lines = append(lines, "变更预览：\n"+diffPreview)
	}
	if reason != "" {
		lines = append(lines, "原因："+reason)
	}
	if grantRoot == "" && rc.CWD != "" {
		lines = append(lines, "工作目录："+rc.CWD)
	}

	title := "文件修改审批"
	if !pathsComplete {
		title = "高风险文件修改审批（路径不完整）"
	}
	desc := strings.Join(lines, "\n")
	if desc == "" {
		desc = "Codex 请求修改工作区文件。"
	}
	detailPayload := map[string]any{
		"method":         protocol.MethodFileChangeRequestApproval,
		"itemId":         itemID,
		"grantRoot":      grantRoot,
		"paths":          extraPaths,
		"pathsTruncated": lookup.Truncated,
		"reason":         reason,
	}
	if len(availableDecisions) > 0 {
		detailPayload["availableDecisions"] = availableDecisions
	}
	details, _ := json.Marshal(detailPayload)

	primaryTarget := firstNonEmpty(grantRoot, strings.Join(extraPaths, ","), rc.CWD, "workspace")
	diffPath := ""
	if len(extraPaths) > 0 {
		diffPath = extraPaths[0]
	} else if grantRoot != "" {
		diffPath = grantRoot
	}
	decision := requestApprovalDecision(ctx, rc.Actor, pluginsdk.ApproveRequest{
		Op:             pluginsdk.ApproveOpWrite,
		Enforcement:    pluginsdk.EnforcementSandboxed,
		RequestID:      reqID.String(),
		Paths:          candidates,
		PathsTruncated: lookup.Truncated,
		PathsComplete:  &pathsComplete,
		CWD:            rc.CWD,
		ForceHuman:     !pathsComplete,
		Title:          title,
		Description:    desc,
		Reason:         buildApprovalReason(reason, "Codex 请求修改工作区文件"),
		Action:         "file_change",
		ToolName:       "edit",
		AllowAlways:    pathsComplete,
		Subject:        buildApprovalSubject("file_change", primaryTarget),
		DiffPath:       diffPath,
		Details:        details,
	})
	if decision == "accept" && len(availableDecisions) > 0 && !slices.Contains(availableDecisions, "accept") {
		decision = "decline"
	}
	return map[string]any{"decision": decision}
}

func (r *ServerRequestRouter) handlePermissionsApproval(ctx context.Context, reqID protocol.RPCID, params map[string]any, rc ServerRequestContext) map[string]any {
	deny := map[string]any{"permissions": map[string]any{}, "scope": "turn"}
	if ctx.Err() != nil || rc.Actor == nil {
		return deny
	}
	reqPerms, _ := params["permissions"].(map[string]any)
	if reqPerms == nil {
		reqPerms, _ = params["requestedPermissions"].(map[string]any)
	}
	granted := toGrantedPermissionProfile(reqPerms)
	reason := nonEmptyStr(params["reason"])
	cwd := nonEmptyStr(params["cwd"])
	if cwd == "" {
		cwd = rc.CWD
	}

	var lines []string
	if reason != "" {
		lines = append(lines, "原因："+reason)
	}
	lines = append(lines, "请求权限：\n"+safeJSONSummary(granted, 2000))

	details, _ := json.Marshal(map[string]any{
		"method":      protocol.MethodPermissionsRequestApproval,
		"permissions": granted,
		"reason":      reason,
	})
	allowAlways := allowsScopeSession(params)
	permKeys := strings.Join(sortedMapKeys(granted), ",")
	res, err := rc.Actor.Approve(ctx, pluginsdk.ApproveRequest{
		Op:          pluginsdk.ApproveOpConfirm,
		Enforcement: pluginsdk.EnforcementSandboxed,
		RequestID:   reqID.String(),
		Paths:       collectStringLeaves(granted, 4),
		CWD:         cwd,
		Title:       "扩展权限审批",
		Description: strings.Join(lines, "\n"),
		Reason:      buildApprovalReason(reason, "Codex 请求扩展会话权限"),
		Action:      "permissions_request",
		ToolName:    "permissions_request",
		AllowAlways: allowAlways,
		Subject:     buildApprovalSubject("permissions_request", firstNonEmpty(permKeys, cwd, "session")),
		Details:     details,
	})
	if err != nil || ctx.Err() != nil || !res.IsApproved() {
		return deny
	}
	// Plume 独占永久授权，扩展权限仅按单回合授予 Codex，避免 CLI 侧残留不可撤销的会话级授权。
	return map[string]any{"permissions": granted, "scope": "turn"}
}
