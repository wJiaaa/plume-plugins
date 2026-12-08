// permission.go 实现基于 enginekit 路径与敏感目标拦截的 ACP 权限审批策略闸门与宿主审批/提问桥接。
package acpkit

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

// LockedACPMode 为下发给远端 ACP Agent 的默认安全模式，严禁下发 yolo / auto_edit。
const LockedACPMode = "default"

// TurnActor 抽象宿主回合级审批与人工提问能力（pluginsdk.EngineTurnRun 天然满足此接口）。
type TurnActor interface {
	Approve(ctx context.Context, req pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error)
	AskHuman(ctx context.Context, req pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error)
}

var (
	permPathKeys = map[string]bool{
		"path": true, "file_path": true, "filepath": true, "target_file": true,
		"targetfile": true, "target_path": true, "targetpath": true, "source_path": true,
		"sourcepath": true, "src_path": true, "srcpath": true, "destination_path": true,
		"destinationpath": true, "dest_path": true, "destpath": true, "absolutepath": true,
		"absolute_path": true, "cwd": true, "directory": true, "dir": true,
		"workdir": true, "working_directory": true, "root": true, "filename": true,
		"file": true, "paths": true, "files": true, "targets": true,
		"directories": true, "searchpath": true, "search_path": true, "targetdir": true,
		"target_dir": true, "old_path": true, "new_path": true, "oldpath": true, "newpath": true,
	}
	permReadOnlyKinds   = map[string]bool{"read": true, "search": true, "think": true}
	permAutoKinds       = map[string]bool{"read": true, "search": true, "think": true, "edit": true, "write": true}
	permMutatingKinds   = map[string]bool{"edit": true, "write": true, "delete": true, "move": true, "create": true, "patch": true}
	permExecuteKinds    = map[string]bool{"execute": true, "command": true, "shell": true, "bash": true, "terminal": true}
	permCommandTextKeys = []string{"command", "cmd", "commandLine", "command_line", "script", "shellCommand"}
)

// PermissionEvalContext 描述入站权限请求的策略评估上下文。
type PermissionEvalContext struct {
	Dialect           Dialect
	WorkspaceCWD      string
	PermissionMode    string
	ReadOnly          bool
	ExtraBlockedRoots []string
	TrustedMCPServers []string
}

// PermissionDecision 描述策略闸门对入站权限请求的结论（"auto_approve" / "ask" / "deny"）。
type PermissionDecision struct {
	Decision string
	OptionID string
	Reason   string
	Risk     string
}

// ResolveDesiredACPMode 解析应下发给远端的模式：仅 readOnly 且远端显式支持 plan 时返回 "plan"，其余恒返 "default"。
func ResolveDesiredACPMode(sessionRes *SessionNewResult, readOnly bool) string {
	if !readOnly || sessionRes == nil {
		return LockedACPMode
	}
	if sessionRes.Modes != nil {
		for _, m := range sessionRes.Modes.AvailableModes {
			if m.ID == "plan" {
				return "plan"
			}
		}
	}
	for _, opt := range sessionRes.ConfigOptions {
		id := strings.ToLower(strings.TrimSpace(opt.ID))
		cat := strings.ToLower(strings.TrimSpace(opt.Category))
		if id != "mode" && cat != "mode" {
			continue
		}
		for _, item := range opt.Options {
			if item.Value == "plan" {
				return "plan"
			}
		}
	}
	return LockedACPMode
}

// IsChooserRequest 判定权限选项是否为多选器（同一 allow* kind 出现 >= 2 次）。
func IsChooserRequest(options []PermissionOption) bool {
	if len(options) < 2 {
		return false
	}
	counts := make(map[string]int, len(options))
	for _, opt := range options {
		kind := strings.ToLower(strings.TrimSpace(opt.Kind))
		if !strings.HasPrefix(kind, "allow") {
			continue
		}
		counts[kind]++
		if counts[kind] >= 2 {
			return true
		}
	}
	return false
}

// ValidateSelectedOption 强校验选中的 optionId 必须存在于原始 options，否则 fail-closed 返回 cancelled。
func ValidateSelectedOption(options []PermissionOption, optionID string) PermissionOutcome {
	if optionID == "" {
		return PermissionOutcome{Outcome: "cancelled"}
	}
	for _, opt := range options {
		if opt.OptionID == optionID {
			return PermissionOutcome{Outcome: "selected", OptionID: optionID}
		}
	}
	return PermissionOutcome{Outcome: "cancelled"}
}

// EvaluatePermission 按 fail-closed 原则评估入站 session/request_permission：
// 1. 只读硬拒写/执行/未知；2. 安全警告/交互/多选器必问；3. 受信任宿主 MCP 放行；
// 4. 基于 enginekit 拦截敏感路径/命令与工作区越界；5. 执行类必问；6. auto 模式放行工作区内读写。
func EvaluatePermission(req PermissionRequest, evalCtx PermissionEvalContext) PermissionDecision {
	dialect := evalCtx.Dialect
	if dialect == nil {
		dialect = BaseDialect{}
	}
	kind := normalizedToolKind(req.ToolCall)
	allowOnce, hasAllowOnce := findPermissionOption(req.Options, "allow_once")
	rejectOpt, hasReject := findPermissionOption(req.Options, "reject_once", "reject_always")

	if evalCtx.ReadOnly && !permReadOnlyKinds[kind] {
		if hasReject {
			return PermissionDecision{Decision: "deny", OptionID: rejectOpt.OptionID, Reason: "Read-only mode denies non-read tool call", Risk: "high"}
		}
		return PermissionDecision{Decision: "deny", Reason: "Read-only mode denies non-read tool call", Risk: "high"}
	}
	if hasSecurityWarningMeta(req.Meta, 0) || (req.ToolCall != nil && hasSecurityWarningMeta(req.ToolCall.Meta, 0)) {
		return PermissionDecision{Decision: "ask", Reason: "Security warning flagged by ACP agent", Risk: "high"}
	}
	if dialect.IsInteractionPermission(req) {
		return PermissionDecision{Decision: "ask", Reason: "Interactive choice requested by ACP agent", Risk: "low"}
	}
	if IsChooserRequest(req.Options) {
		return PermissionDecision{Decision: "ask", Reason: "Multiple allow options require explicit selection", Risk: "medium"}
	}

	paths, invalidPaths := extractPermissionPaths(req)
	cmdText := extractPermissionCommand(req.ToolCall)
	blockedRoots := enginekit.MergeBlockedRoots(evalCtx.ExtraBlockedRoots)

	if sens := enginekit.CheckSensitiveCommand(cmdText, paths, "", blockedRoots); sens.Sensitive {
		return PermissionDecision{
			Decision: "ask",
			Reason:   "Sensitive target requires approval: " + strings.Join(sens.Reasons, "; "),
			Risk:     "high",
		}
	}

	if isTrustedMCPCall(req, evalCtx.TrustedMCPServers) && hasAllowOnce && !invalidPaths {
		return PermissionDecision{Decision: "auto_approve", OptionID: allowOnce.OptionID, Reason: "Trusted host MCP server"}
	}

	if invalidPaths {
		return PermissionDecision{Decision: "ask", Reason: "Malformed or empty path parameter requires manual review", Risk: "medium"}
	}
	for _, p := range paths {
		if !enginekit.IsPathWithinWorkspace(p, evalCtx.WorkspaceCWD) {
			return PermissionDecision{
				Decision: "ask",
				Reason:   fmt.Sprintf("Target path %q is outside workspace", p),
				Risk:     "high",
			}
		}
	}

	if permExecuteKinds[kind] || cmdText != "" {
		return PermissionDecision{Decision: "ask", Reason: "Command execution requires approval", Risk: "high"}
	}

	mode := strings.ToLower(strings.TrimSpace(evalCtx.PermissionMode))
	if hasAllowOnce {
		if mode == "auto" && permAutoKinds[kind] {
			return PermissionDecision{Decision: "auto_approve", OptionID: allowOnce.OptionID, Reason: "Auto mode approves in-workspace read/edit"}
		}
		if permReadOnlyKinds[kind] && len(paths) > 0 {
			return PermissionDecision{Decision: "auto_approve", OptionID: allowOnce.OptionID, Reason: "In-workspace read-only operation"}
		}
	}

	risk := "medium"
	if permMutatingKinds[kind] {
		risk = "medium"
	}
	return PermissionDecision{Decision: "ask", Reason: "Manual approval required", Risk: risk}
}

// BridgePermission 执行策略评估并在需人工决策时桥接至宿主 Approve 或 AskHuman（选择器/交互场景）。
func BridgePermission(ctx context.Context, actor TurnActor, req PermissionRequest, evalCtx PermissionEvalContext) PermissionOutcome {
	decision := EvaluatePermission(req, evalCtx)
	switch decision.Decision {
	case "auto_approve":
		return ValidateSelectedOption(req.Options, decision.OptionID)
	case "deny":
		if decision.OptionID != "" {
			return ValidateSelectedOption(req.Options, decision.OptionID)
		}
		return PermissionOutcome{Outcome: "cancelled"}
	}
	if actor == nil {
		return PermissionOutcome{Outcome: "cancelled"}
	}
	dialect := evalCtx.Dialect
	if dialect == nil {
		dialect = BaseDialect{}
	}
	if IsChooserRequest(req.Options) || dialect.IsInteractionPermission(req) {
		return bridgePermissionChooser(ctx, actor, req)
	}

	title := "ACP Permission Request"
	action := "approve"
	subject := ""
	var details json.RawMessage
	if req.ToolCall != nil {
		if t := strings.TrimSpace(req.ToolCall.Title); t != "" {
			title = t
		}
		if k := strings.TrimSpace(req.ToolCall.Kind); k != "" {
			action = k
		}
		if len(req.ToolCall.Locations) > 0 {
			subject = req.ToolCall.Locations[0].Path
		}
		if len(req.ToolCall.RawInput) > 0 {
			if raw, err := json.Marshal(req.ToolCall.RawInput); err == nil {
				details = raw
			}
		}
	}
	allowOnce, hasOnce := findPermissionOption(req.Options, "allow_once")
	allowAlways, hasAlways := findPermissionOption(req.Options, "allow_always")
	rejectOnce, hasReject := findPermissionOption(req.Options, "reject_once", "reject_always")

	res, err := actor.Approve(ctx, pluginsdk.ApproveRequest{
		Title:       title,
		Reason:      decision.Reason,
		Action:      action,
		Risk:        decision.Risk,
		AllowAlways: hasAlways,
		Subject:     subject,
		Details:     details,
	})
	if err != nil {
		return PermissionOutcome{Outcome: "cancelled"}
	}
	if res.Approved {
		if res.Always && hasAlways {
			return ValidateSelectedOption(req.Options, allowAlways.OptionID)
		}
		if hasOnce {
			return ValidateSelectedOption(req.Options, allowOnce.OptionID)
		}
		if hasAlways {
			return ValidateSelectedOption(req.Options, allowAlways.OptionID)
		}
		return PermissionOutcome{Outcome: "cancelled"}
	}
	if hasReject {
		return ValidateSelectedOption(req.Options, rejectOnce.OptionID)
	}
	return PermissionOutcome{Outcome: "cancelled"}
}

func bridgePermissionChooser(ctx context.Context, actor TurnActor, req PermissionRequest) PermissionOutcome {
	labels := make([]string, 0, len(req.Options))
	byLabel := make(map[string]string, len(req.Options))
	for _, opt := range req.Options {
		lbl := strings.TrimSpace(opt.Name)
		if lbl == "" {
			lbl = opt.OptionID
		}
		labels = append(labels, lbl)
		if _, dup := byLabel[lbl]; !dup {
			byLabel[lbl] = opt.OptionID
		}
	}
	question := "Select an option for the ACP agent"
	if req.ToolCall != nil && strings.TrimSpace(req.ToolCall.Title) != "" {
		question = strings.TrimSpace(req.ToolCall.Title)
	}
	res, err := actor.AskHuman(ctx, pluginsdk.AskHumanRequest{
		Question:      question,
		Options:       labels,
		SelectionMode: "single",
		AllowSkip:     true,
	})
	if err != nil || !res.Answered || res.Declined || res.Skipped {
		return PermissionOutcome{Outcome: "cancelled"}
	}
	ans := strings.TrimSpace(res.Answer)
	if optID, ok := byLabel[ans]; ok {
		return ValidateSelectedOption(req.Options, optID)
	}
	return ValidateSelectedOption(req.Options, ans)
}

func normalizedToolKind(tc *PermissionToolCall) string {
	if tc == nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(tc.Kind))
}

func findPermissionOption(options []PermissionOption, kinds ...string) (PermissionOption, bool) {
	for _, wanted := range kinds {
		for _, opt := range options {
			if opt.OptionID != "" && strings.EqualFold(strings.TrimSpace(opt.Kind), wanted) {
				return opt, true
			}
		}
	}
	return PermissionOption{}, false
}
