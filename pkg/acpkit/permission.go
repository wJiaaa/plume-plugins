// permission.go 实现 ACP 权限线协议类型、基于 enginekit 路径与敏感目标拦截的策略闸门，
// 以及路径提取、命令行抽取、安全警告检测与可信 MCP 匹配辅助。
package acpkit

import (
	"fmt"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

// LockedACPMode 为下发给远端 ACP Agent 的默认安全模式，严禁下发 yolo / auto_edit。
const LockedACPMode = "default"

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
	permCommandKeyLower = map[string]bool{
		"command": true, "cmd": true, "commandline": true,
		"command_line": true, "script": true, "shellcommand": true,
	}
)

// PermissionEvalContext 描述入站权限请求的策略评估上下文（支持方言注入自定义评估与警告文本提取）。
type PermissionEvalContext struct {
	Dialect           Dialect
	WorkspaceCWD      string
	PermissionMode    string
	ReadOnly          bool
	ExtraBlockedRoots []string
	TrustedMCPServers []string
	Evaluate          func(PermissionRequest, PermissionEvalContext) PermissionDecision
	WarningText       func(PermissionRequest) string
}

// PermissionDecision 描述策略闸门对入站权限请求的结论（"auto_approve" / "ask" / "deny"）。
type PermissionDecision struct {
	Decision string
	OptionID string
	Reason   string
	Risk     string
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
// 4. 基于 enginekit 拦截敏感路径/命令与非法路径；5. full 模式放行非敏感操作（含命令与工作区外读写）；
// 6. auto/ask 下拦截工作区越界与执行类，auto 放行工作区内读写。
func EvaluatePermission(req PermissionRequest, evalCtx PermissionEvalContext) PermissionDecision {
	dialect := evalCtx.Dialect
	if dialect == nil {
		dialect = BaseDialect{}
	}
	kind := normalizedToolKind(req.ToolCall)
	allowOnce, hasAllowOnce := findPermissionOption(req.Options, "allow_once", "allow")
	rejectOpt, hasReject := findPermissionOption(req.Options, "reject_once", "reject_always")

	if evalCtx.ReadOnly && !permReadOnlyKinds[kind] {
		if hasReject {
			return PermissionDecision{Decision: "deny", OptionID: rejectOpt.OptionID, Reason: "Read-only mode denies non-read tool call", Risk: "high"}
		}
		return PermissionDecision{Decision: "deny", Reason: "Read-only mode denies non-read tool call", Risk: "high"}
	}
	if hasRequestSecurityWarning(req) {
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

	if cmdText == "" && isTrustedMCPCall(req, evalCtx.TrustedMCPServers) && hasAllowOnce && !invalidPaths {
		return PermissionDecision{Decision: "auto_approve", OptionID: allowOnce.OptionID, Reason: "Trusted host MCP server"}
	}

	if invalidPaths {
		return PermissionDecision{Decision: "ask", Reason: "Malformed or empty path parameter requires manual review", Risk: "medium"}
	}

	mode := strings.ToLower(strings.TrimSpace(evalCtx.PermissionMode))
	if mode == "full" && hasAllowOnce {
		return PermissionDecision{
			Decision: "auto_approve",
			OptionID: allowOnce.OptionID,
			Reason:   "Full access mode approves non-sensitive operation",
		}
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

// ExtractSecurityWarningText 提取 req / toolCall / options 元数据中携带的安全警告文本。
func ExtractSecurityWarningText(req PermissionRequest) string {
	var parts []string
	seen := map[string]bool{}
	collect := func(meta map[string]any) {
		for _, s := range extractWarningStrings(meta, 0) {
			if !seen[s] {
				seen[s] = true
				parts = append(parts, s)
			}
		}
	}
	collect(req.Meta)
	if req.ToolCall != nil {
		collect(req.ToolCall.Meta)
	}
	for _, opt := range req.Options {
		collect(opt.Meta)
	}
	return strings.Join(parts, "\n")
}

func hasRequestSecurityWarning(req PermissionRequest) bool {
	if hasSecurityWarningMeta(req.Meta, 0) || (req.ToolCall != nil && hasSecurityWarningMeta(req.ToolCall.Meta, 0)) {
		return true
	}
	for _, opt := range req.Options {
		if hasSecurityWarningMeta(opt.Meta, 0) {
			return true
		}
	}
	return false
}

func hasSecurityWarningMeta(meta map[string]any, depth int) bool {
	if depth > 4 || len(meta) == 0 {
		return false
	}
	for k, v := range meta {
		lk := strings.ToLower(k)
		if (lk == "agy.security.warning" || strings.Contains(lk, "security.warning")) && v != nil && v != false && v != "" {
			return true
		}
		if sub, ok := v.(map[string]any); ok && hasSecurityWarningMeta(sub, depth+1) {
			return true
		}
	}
	return false
}

func extractWarningStrings(meta map[string]any, depth int) []string {
	if depth > 4 || len(meta) == 0 {
		return nil
	}
	var out []string
	for k, v := range meta {
		lk := strings.ToLower(k)
		if lk == "agy.security.warning" || strings.Contains(lk, "security.warning") {
			switch x := v.(type) {
			case string:
				if t := strings.TrimSpace(x); t != "" {
					out = append(out, t)
				}
			case map[string]any:
				title := strings.TrimSpace(firstStringMap(x, "title"))
				msg := strings.TrimSpace(firstStringMap(x, "message", "detail", "reason"))
				if title != "" && msg != "" {
					out = append(out, title+": "+msg)
				} else if msg != "" {
					out = append(out, msg)
				} else if title != "" {
					out = append(out, title)
				}
			}
			continue
		}
		if sub, ok := v.(map[string]any); ok {
			out = append(out, extractWarningStrings(sub, depth+1)...)
		}
	}
	return out
}

func extractPermissionPaths(req PermissionRequest) ([]string, bool) {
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
			collectMapPaths(req.ToolCall.RawInput, &raw, &invalid, 0)
		}
		for _, item := range req.ToolCall.Content {
			if m, ok := item.(map[string]any); ok {
				collectMapPaths(m, &raw, &invalid, 0)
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

func collectMapPaths(val map[string]any, out *[]string, invalid *bool, depth int) {
	if depth > 6 || len(val) == 0 {
		return
	}
	for k, raw := range val {
		if permPathKeys[strings.ToLower(k)] {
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
			collectMapPaths(sub, out, invalid, depth+1)
		case []any:
			for _, item := range sub {
				if m, ok := item.(map[string]any); ok {
					collectMapPaths(m, out, invalid, depth+1)
				}
			}
		}
	}
}

func extractPermissionCommand(tc *PermissionToolCall) string {
	if tc == nil || len(tc.RawInput) == 0 {
		return ""
	}
	for k, v := range tc.RawInput {
		if permCommandKeyLower[strings.ToLower(strings.TrimSpace(k))] {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func isTrustedMCPCall(req PermissionRequest, trusted []string) bool {
	if len(trusted) == 0 || req.ToolCall == nil {
		return false
	}
	candidates := []string{strings.TrimSpace(req.ToolCall.Title)}
	if req.ToolCall.Meta != nil {
		for _, k := range []string{"mcpServer", "serverName"} {
			if s, ok := req.ToolCall.Meta[k].(string); ok {
				candidates = append(candidates, strings.TrimSpace(s))
			}
		}
	}
	for _, server := range trusted {
		ts := strings.ToLower(strings.TrimSpace(server))
		if ts == "" {
			continue
		}
		for _, cand := range candidates {
			lc := strings.ToLower(cand)
			if lc == ts || strings.HasPrefix(lc, "mcp__"+ts+"__") || strings.HasPrefix(lc, ts+":") || strings.HasPrefix(lc, ts+"/") {
				return true
			}
		}
	}
	return false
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
			if opt.OptionID == "" {
				continue
			}
			ok := strings.EqualFold(strings.TrimSpace(opt.Kind), wanted) ||
				(wanted == "allow" && strings.HasPrefix(strings.ToLower(strings.TrimSpace(opt.Kind)), "allow")) ||
				(wanted == "reject" && strings.HasPrefix(strings.ToLower(strings.TrimSpace(opt.Kind)), "reject"))
			if ok {
				return opt, true
			}
		}
	}
	return PermissionOption{}, false
}
