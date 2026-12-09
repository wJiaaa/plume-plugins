// router.go 实现 Codex 反向 ServerRequest 路由与命令执行、文件修改、扩展权限审批处理（严格 fail-closed）。
package policy

import (
	"context"
	"encoding/json"
	"fmt"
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
	ProtectedDirs     []string
	TrustedMCPServers []string
	LookupFileChanges func(threadID, itemID string) FileChangeLookupResult
}

func isFullAccessAutoApprove(rc ServerRequestContext, sensitive bool) bool {
	return !rc.ReadOnly && !sensitive && strings.EqualFold(strings.TrimSpace(rc.PermissionMode), "full")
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
		return r.handleCommandExecutionApproval(reqCtx, params, rc), nil
	case protocol.MethodFileChangeRequestApproval:
		return r.handleFileChangeApproval(reqCtx, params, rc), nil
	case protocol.MethodPermissionsRequestApproval:
		return r.handlePermissionsApproval(reqCtx, params, rc), nil
	case protocol.MethodToolRequestUserInput, protocol.MethodLegacyToolRequestUserInput:
		return r.handleToolRequestUserInput(reqCtx, params, rc), nil
	case protocol.MethodMcpServerElicitationRequest:
		return r.handleMcpElicitation(reqCtx, params, rc), nil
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

func (r *ServerRequestRouter) handleCommandExecutionApproval(ctx context.Context, params map[string]any, rc ServerRequestContext) map[string]any {
	if ctx.Err() != nil {
		return map[string]any{"decision": "cancel"}
	}
	kind := normalizeCommandApprovalKind(params["kind"])
	allowSession := kind != "humanCommand" && allowsAcceptForSession(params["availableDecisions"])
	commandText := extractCommandText(params["command"])
	cwd := nonEmptyStr(params["cwd"])
	if cwd == "" {
		cwd = strings.TrimSpace(rc.CWD)
	}
	reason := nonEmptyStr(params["reason"])
	sens := IsSensitiveTargetWithProtected(commandText, nil, cwd, rc.ProtectedDirs)
	if sens.Sensitive {
		allowSession = false
	}
	if kind != "humanCommand" && isFullAccessAutoApprove(rc, sens.Sensitive) {
		return map[string]any{"decision": "accept"}
	}

	var lines []string
	if sens.Sensitive {
		lines = append(lines, fmt.Sprintf("⚠️ 高风险警示：该命令涉及敏感目标（%s），请确认不会泄露或破坏凭据后再批准。", strings.Join(sens.Reasons, "、")))
	}
	switch kind {
	case "humanCommand":
		lines = append(lines, "操作类型：需要人工单次确认的受管检查点（仅支持单次批准，不记录会话级授权）。")
	case "writeStdin":
		lines = append(lines, "操作类型：向运行中终端写入标准输入（writeStdin）。")
	}
	if rc.ReadOnly {
		lines = append(lines, "当前处于只读模式（read-only），请谨慎确认是否允许执行。")
	}
	if commandText != "" {
		lines = append(lines, "命令："+commandText)
	}
	if cwd != "" {
		lines = append(lines, "目录："+cwd)
	}
	if reason != "" {
		lines = append(lines, "原因："+reason)
	}
	if netCtx, ok := params["networkApprovalContext"].(map[string]any); ok {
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
		if sens.Sensitive {
			title = "高风险终端输入审批（涉及敏感目标）"
		} else {
			title = "终端输入审批"
		}
	case "humanCommand":
		if sens.Sensitive {
			title = "高风险人工确认命令审批（涉及敏感目标）"
		} else {
			title = "人工确认命令执行审批"
		}
	default:
		if sens.Sensitive {
			title = "高风险命令执行审批（涉及敏感目标）"
		}
	}

	desc := strings.Join(lines, "\n")
	if desc == "" {
		desc = "Codex 请求执行一条终端命令。"
	}
	action := "command_execution"
	if kind == "writeStdin" {
		action = "command_write_stdin"
	}
	risk := "medium"
	if sens.Sensitive || kind == "humanCommand" {
		risk = "high"
	}
	details, _ := json.Marshal(map[string]any{
		"method":           protocol.MethodCommandExecutionRequestApproval,
		"kind":             kind,
		"command":          commandText,
		"cwd":              cwd,
		"reason":           reason,
		"sensitive":        sens.Sensitive,
		"sensitiveReasons": sens.Reasons,
	})

	subject := buildApprovalSubject(action, firstNonEmpty(commandText, cwd))
	reasonText := buildApprovalReason(sens, reason, "Codex 请求执行终端命令")
	decision := requestApprovalDecision(ctx, rc.Actor, pluginsdk.ApproveRequest{
		Title:       title,
		Description: desc,
		Reason:      reasonText,
		Action:      action,
		Risk:        risk,
		AllowAlways: allowSession,
		Subject:     subject,
		Details:     details,
	})
	if decision == "acceptForSession" && !allowSession {
		decision = "accept"
	}
	return map[string]any{"decision": decision}
}

func (r *ServerRequestRouter) handleFileChangeApproval(ctx context.Context, params map[string]any, rc ServerRequestContext) map[string]any {
	if ctx.Err() != nil {
		return map[string]any{"decision": "cancel"}
	}
	threadID := nonEmptyStr(params["threadId"])
	itemID := nonEmptyStr(params["itemId"])
	grantRoot := nonEmptyStr(params["grantRoot"])
	reason := nonEmptyStr(params["reason"])
	var lookup FileChangeLookupResult
	if rc.LookupFileChanges != nil && itemID != "" {
		lookup = rc.LookupFileChanges(threadID, itemID)
	}
	candidates, extraPaths, diffPreview := extractFileChangeApprovalCandidates(params, grantRoot, lookup.Items)

	audit := enginekit.CheckApprovalPaths(rc.CWD, candidates, enginekit.MergeBlockedRoots(rc.ProtectedDirs))
	if len(audit.InvalidPaths) > 0 {
		// 非法审批路径（含 NUL 或不受支持 URL scheme）严格按 fail-closed 硬拒绝。
		return map[string]any{"decision": "decline"}
	}
	sens := IsSensitiveTargetWithProtected("", candidates, rc.CWD, rc.ProtectedDirs)
	unknownTargets := len(candidates) == 0 && grantRoot == ""
	if !unknownTargets && lookup.Truncated == 0 && isFullAccessAutoApprove(rc, sens.Sensitive) {
		return map[string]any{"decision": "accept"}
	}
	var lines []string
	if sens.Sensitive {
		lines = append(lines, fmt.Sprintf("⚠️ 高风险警示：该文件变更涉及敏感目录或文件（%s），请仔细核实。", strings.Join(sens.Reasons, "、")))
	}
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
	risk := "medium"
	if sens.Sensitive {
		title = "高风险文件修改审批（涉及敏感路径）"
		risk = "high"
	} else if lookup.Truncated > 0 || unknownTargets {
		title = "高风险文件修改审批（路径不完整）"
		risk = "high"
	}
	desc := strings.Join(lines, "\n")
	if desc == "" {
		desc = "Codex 请求修改工作区文件。"
	}
	details, _ := json.Marshal(map[string]any{
		"method":           protocol.MethodFileChangeRequestApproval,
		"itemId":           itemID,
		"grantRoot":        grantRoot,
		"paths":            extraPaths,
		"reason":           reason,
		"sensitive":        sens.Sensitive,
		"sensitiveReasons": sens.Reasons,
	})

	allowSession := allowsAcceptForSession(params["availableDecisions"]) && !sens.Sensitive && !unknownTargets && lookup.Truncated == 0
	primaryTarget := firstNonEmpty(grantRoot, strings.Join(extraPaths, ","), rc.CWD, "workspace")
	diffPath := ""
	if len(extraPaths) > 0 {
		diffPath = extraPaths[0]
	} else if grantRoot != "" {
		diffPath = grantRoot
	}
	decision := requestApprovalDecision(ctx, rc.Actor, pluginsdk.ApproveRequest{
		Title:       title,
		Description: desc,
		Reason:      buildApprovalReason(sens, reason, "Codex 请求修改工作区文件"),
		Action:      "file_change",
		Risk:        risk,
		AllowAlways: allowSession,
		Subject:     buildApprovalSubject("file_change", primaryTarget),
		DiffPath:    diffPath,
		Details:     details,
	})
	if decision == "acceptForSession" && !allowSession {
		decision = "accept"
	}
	return map[string]any{"decision": decision}
}

func (r *ServerRequestRouter) handlePermissionsApproval(ctx context.Context, params map[string]any, rc ServerRequestContext) map[string]any {
	deny := map[string]any{"permissions": map[string]any{}, "scope": "turn"}
	if ctx.Err() != nil {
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

	sens := IsSensitiveTargetWithProtected("", collectStringLeaves(granted, 4), cwd, rc.ProtectedDirs)
	if isFullAccessAutoApprove(rc, sens.Sensitive) {
		return map[string]any{"permissions": granted, "scope": "turn"}
	}
	var lines []string
	if sens.Sensitive {
		lines = append(lines, fmt.Sprintf("⚠️ 高风险警示：请求的额外权限涉及敏感路径（%s）。", strings.Join(sens.Reasons, "、")))
	}
	if reason != "" {
		lines = append(lines, "原因："+reason)
	}
	lines = append(lines, "请求权限：\n"+safeJSONSummary(granted, 2000))

	title := "扩展权限审批"
	risk := "medium"
	if sens.Sensitive {
		title = "高风险扩展权限审批（涉及敏感路径）"
		risk = "high"
	}
	details, _ := json.Marshal(map[string]any{
		"method":           protocol.MethodPermissionsRequestApproval,
		"permissions":      granted,
		"reason":           reason,
		"sensitive":        sens.Sensitive,
		"sensitiveReasons": sens.Reasons,
	})
	allowSession := allowsScopeSession(params) && !sens.Sensitive
	permKeys := strings.Join(sortedMapKeys(granted), ",")
	res, err := rc.Actor.Approve(ctx, pluginsdk.ApproveRequest{
		Title:       title,
		Description: strings.Join(lines, "\n"),
		Reason:      buildApprovalReason(sens, reason, "Codex 请求扩展会话权限"),
		Action:      "permissions_request",
		Risk:        risk,
		AllowAlways: allowSession,
		Subject:     buildApprovalSubject("permissions_request", firstNonEmpty(permKeys, cwd, "session")),
		Details:     details,
	})
	if err != nil || ctx.Err() != nil || !res.Approved {
		return deny
	}
	scope := "turn"
	if res.Always && allowSession {
		scope = "session"
	}
	return map[string]any{"permissions": granted, "scope": scope}
}
