// policy.go 实现 ACP 协议层权限策略闸门：
// 锁定远端模式（default / 只读支持时 plan）、安全警告/交互/Chooser/命令行审批及 fail-closed 复核。
package acp

import (
	"path/filepath"
	"strings"
)

// LockedACPMode 是下发给远端 ACP Agent 的默认安全模式，绝不下发 yolo / auto_edit。
const LockedACPMode = "default"

var (
	pathInputKeys = map[string]bool{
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
	readOnlyKinds      = map[string]bool{"read": true, "search": true, "think": true}
	autoApprovableKind = map[string]bool{"read": true, "search": true, "think": true, "edit": true, "write": true}
	mutatingKinds      = map[string]bool{"edit": true, "write": true, "delete": true, "move": true, "create": true, "patch": true}
	executeKinds       = map[string]bool{"execute": true, "command": true, "shell": true, "bash": true, "terminal": true}
)

// PermissionEvalContext 描述权限策略评估上下文。
type PermissionEvalContext struct {
	Dialect           DialectBridge
	WorkspaceCWD      string
	PermissionMode    string
	ReadOnly          bool
	ExtraBlockedRoots []string
	TrustedMCPServers []string
}

// PermissionDecision 表示策略闸门对入站权限请求的结论（auto_approve / ask / deny）。
type PermissionDecision struct {
	Decision string
	OptionID string
	Reason   string
}

// ResolveDesiredACPMode 解析应下发给远端的目标模式：仅 readOnly 且远端显式支持 plan 时返回 "plan"，其余恒返 "default"。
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

// IsChooserRequest 判定权限选项是否为 Chooser 多选器（同一 allow* kind 出现 >= 2 次）。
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

func hasSecurityWarningMeta(meta map[string]any, depth int) bool {
	if depth > 4 || len(meta) == 0 {
		return false
	}
	for k, v := range meta {
		lk := strings.ToLower(k)
		if lk == "agy.security.warning" || strings.Contains(lk, "security.warning") {
			if v != nil && v != false && v != "" {
				return true
			}
		}
		if sub, ok := v.(map[string]any); ok && hasSecurityWarningMeta(sub, depth+1) {
			return true
		}
	}
	return false
}

func extractPathsFromInput(val map[string]any, out *[]string, invalid *bool, depth int) {
	if depth > 6 || len(val) == 0 {
		return
	}
	for k, raw := range val {
		if pathInputKeys[strings.ToLower(k)] {
			switch v := raw.(type) {
			case string:
				if t := strings.TrimSpace(v); t != "" {
					*out = append(*out, t)
				} else {
					*invalid = true
				}
			case []any:
				for _, item := range v {
					if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
						*out = append(*out, strings.TrimSpace(s))
					} else {
						*invalid = true
					}
				}
			default:
				if raw != nil {
					*invalid = true
				}
			}
			continue
		}
		switch sub := raw.(type) {
		case map[string]any:
			extractPathsFromInput(sub, out, invalid, depth+1)
		case []any:
			for _, item := range sub {
				if m, ok := item.(map[string]any); ok {
					extractPathsFromInput(m, out, invalid, depth+1)
				}
			}
		}
	}
}

func extractCandidatePaths(req PermissionRequest) ([]string, bool) {
	var raw []string
	invalid := false
	if req.ToolCall != nil {
		for _, loc := range req.ToolCall.Locations {
			if t := strings.TrimSpace(loc.Path); t != "" {
				raw = append(raw, t)
			} else {
				invalid = true
			}
		}
		if req.ToolCall.RawInput != nil {
			extractPathsFromInput(req.ToolCall.RawInput, &raw, &invalid, 0)
		}
		for _, item := range req.ToolCall.Content {
			if m, ok := item.(map[string]any); ok {
				extractPathsFromInput(m, &raw, &invalid, 0)
			}
		}
	}
	seen := make(map[string]bool, len(raw))
	deduped := make([]string, 0, len(raw))
	for _, p := range raw {
		if !seen[p] {
			seen[p] = true
			deduped = append(deduped, p)
		}
	}
	return deduped, invalid
}

func findAllowOnceOption(options []PermissionOption) (PermissionOption, bool) {
	for _, opt := range options {
		if opt.OptionID != "" && opt.Kind == "allow_once" {
			return opt, true
		}
	}
	return PermissionOption{}, false
}

func hasOptionSecurityWarning(options []PermissionOption) bool {
	for _, opt := range options {
		if hasSecurityWarningMeta(opt.Meta, 0) {
			return true
		}
	}
	return false
}

// isTrustedHostMCPRequest 识别 agy 调用宿主注入的受控 HTTP MCP 工具请求（防止 auto 模式重复弹审批）。
// 严格排除携带 CommandLine/command_line/commandLine 的伪造调用，并校验服务器名命中 TrustedMCPServers。
func isTrustedHostMCPRequest(req PermissionRequest, trustedServers []string) bool {
	if req.ToolCall == nil || len(trustedServers) == 0 {
		return false
	}
	rawIn := req.ToolCall.RawInput
	for _, cmdKey := range []string{"CommandLine", "command_line", "commandLine"} {
		if v, ok := rawIn[cmdKey].(string); ok && strings.TrimSpace(v) != "" {
			return false
		}
	}
	title := strings.TrimSpace(req.ToolCall.Title)
	titleNoQ := strings.TrimSuffix(title, "?")
	trustedSet := make(map[string]bool, len(trustedServers))
	for _, s := range trustedServers {
		if t := strings.TrimSpace(s); t != "" {
			trustedSet[t] = true
		}
	}
	if len(trustedSet) == 0 {
		return false
	}
	// 形式 1：MCP Tool <tool> 且 rawInput.ServerName / ToolName 精确匹配。
	if strings.HasPrefix(titleNoQ, "MCP Tool ") {
		toolName := strings.TrimSpace(strings.TrimPrefix(titleNoQ, "MCP Tool "))
		srvName, _ := rawIn["ServerName"].(string)
		inTool, _ := rawIn["ToolName"].(string)
		if toolName != "" && trustedSet[strings.TrimSpace(srvName)] && strings.TrimSpace(inTool) == toolName {
			return true
		}
	}
	// 形式 2：Run mcp_<server>_<tool>（agy 1.5.8+ 在标题中带出 MCP server 名）。
	if strings.HasPrefix(titleNoQ, "Run mcp_") {
		rest := strings.TrimPrefix(titleNoQ, "Run mcp_")
		for srv := range trustedSet {
			prefix := srv + "_"
			if strings.HasPrefix(rest, prefix) && len(rest) > len(prefix) {
				return true
			}
		}
	}
	return false
}

// EvaluatePermission 按 fail-closed 原则评估入站 ACP 权限请求。
func EvaluatePermission(req PermissionRequest, ctx PermissionEvalContext) PermissionDecision {
	if len(req.Options) == 0 {
		return PermissionDecision{Decision: "deny", Reason: "no_permission_options"}
	}
	rawKind := ""
	if req.ToolCall != nil {
		rawKind = strings.ToLower(strings.TrimSpace(req.ToolCall.Kind))
	}
	isExec := executeKinds[rawKind]
	isMut := mutatingKinds[rawKind]
	isReadOnly := readOnlyKinds[rawKind]
	isAutoOK := autoApprovableKind[rawKind]
	isInteraction := ctx.Dialect != nil && ctx.Dialect.IsInteractionPermission(req)
	isTrustedMCP := !isExec && !isMut && isTrustedHostMCPRequest(req, ctx.TrustedMCPServers)

	// 只读 / Plan 模式最高优先级硬拒绝，防止告警或 Chooser 绕过只读门控（宿主受控 MCP 已由 mcpbridge 按只读裁剪）。
	if ctx.ReadOnly {
		if isExec {
			return PermissionDecision{Decision: "deny", Reason: "readonly_forbids_execute"}
		}
		if isMut {
			return PermissionDecision{Decision: "deny", Reason: "readonly_forbids_mutation"}
		}
		if !isReadOnly && !isInteraction && !isTrustedMCP {
			return PermissionDecision{Decision: "deny", Reason: "readonly_unknown_kind"}
		}
	}

	var tcMeta map[string]any
	if req.ToolCall != nil {
		tcMeta = req.ToolCall.Meta
	}
	if hasSecurityWarningMeta(req.Meta, 0) || hasSecurityWarningMeta(tcMeta, 0) || hasOptionSecurityWarning(req.Options) {
		return PermissionDecision{Decision: "ask", Reason: "security_warning"}
	}
	if isInteraction {
		return PermissionDecision{Decision: "ask", Reason: "interaction_permission"}
	}
	if IsChooserRequest(req.Options) {
		return PermissionDecision{Decision: "ask", Reason: "chooser_request"}
	}
	if isTrustedMCP && ctx.PermissionMode == "auto" {
		if opt, ok := findAllowOnceOption(req.Options); ok {
			return PermissionDecision{Decision: "auto_approve", OptionID: opt.OptionID, Reason: "auto_approve_host_mcp"}
		}
		return PermissionDecision{Decision: "ask", Reason: "missing_allow_once_option"}
	}

	paths, hasInvalid := extractCandidatePaths(req)
	normWS := ""
	if ws := strings.TrimSpace(ctx.WorkspaceCWD); ws != "" {
		if abs, err := filepath.Abs(ws); err == nil {
			normWS = abs
		}
	}
	for _, p := range paths {
		cand := p
		if !filepath.IsAbs(p) && !isWindowsDrivePath(p) && !isUNCPath(p) &&
			p != "~" && !strings.HasPrefix(p, "~/") && !strings.HasPrefix(p, `~\`) && normWS != "" {
			cand = filepath.Join(normWS, p)
		}
		if IsSensitivePath(p, ctx.ExtraBlockedRoots) || IsSensitivePath(cand, ctx.ExtraBlockedRoots) {
			if ctx.ReadOnly && (isMut || isExec) {
				return PermissionDecision{Decision: "deny", Reason: "readonly_mutation_on_sensitive_path"}
			}
			return PermissionDecision{Decision: "ask", Reason: "sensitive_path"}
		}
		if !IsPathWithinWorkspace(p, ctx.WorkspaceCWD) {
			if ctx.ReadOnly && (isMut || isExec) {
				return PermissionDecision{Decision: "deny", Reason: "readonly_mutation_outside_workspace"}
			}
			return PermissionDecision{Decision: "ask", Reason: "path_outside_workspace"}
		}
	}

	if isExec {
		if ctx.ReadOnly {
			return PermissionDecision{Decision: "deny", Reason: "readonly_forbids_execute"}
		}
		return PermissionDecision{Decision: "ask", Reason: "execute_requires_approval"}
	}

	if ctx.ReadOnly {
		if hasInvalid || (rawKind != "think" && len(paths) == 0) {
			return PermissionDecision{Decision: "ask", Reason: "missing_verified_path"}
		}
		if ctx.PermissionMode == "auto" {
			if opt, ok := findAllowOnceOption(req.Options); ok {
				return PermissionDecision{Decision: "auto_approve", OptionID: opt.OptionID, Reason: "auto_approve_readonly_safe"}
			}
			return PermissionDecision{Decision: "ask", Reason: "missing_allow_once_option"}
		}
		return PermissionDecision{Decision: "ask", Reason: "permission_mode_ask"}
	}

	if ctx.PermissionMode == "auto" && isAutoOK {
		if hasInvalid || (rawKind != "think" && len(paths) == 0) {
			return PermissionDecision{Decision: "ask", Reason: "missing_verified_path"}
		}
		if opt, ok := findAllowOnceOption(req.Options); ok {
			return PermissionDecision{Decision: "auto_approve", OptionID: opt.OptionID, Reason: "auto_approve_workspace_safe"}
		}
		return PermissionDecision{Decision: "ask", Reason: "missing_allow_once_option"}
	}

	return PermissionDecision{Decision: "ask", Reason: "fail_closed_ask"}
}
